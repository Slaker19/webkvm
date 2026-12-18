package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"syscall"
	"time"

	"webkvm/internal/api"
	"webkvm/internal/audit"
	"webkvm/internal/auth"
	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/compute/incus"
	"webkvm/internal/config"
	"webkvm/internal/configstore"
	"webkvm/internal/events"
	"webkvm/internal/firewall"
	"webkvm/internal/ha"
	"webkvm/internal/hostsched"
	"webkvm/internal/incusremote"
	"webkvm/internal/libvirt"
	"webkvm/internal/libvirtbackup"
	"webkvm/internal/logging"
	metrics2 "webkvm/internal/metrics"
	"webkvm/internal/models"
	"webkvm/internal/netguard"
	"webkvm/internal/netstore"
	"webkvm/internal/nodes"
	"webkvm/internal/notify"
	"webkvm/internal/oidc"
	"webkvm/internal/smart"
	"webkvm/internal/tokens"
	"webkvm/internal/user"
	"webkvm/internal/vmsched"
	"webkvm/internal/webpush"
	"webkvm/internal/zvol"
)

// Set by -ldflags at build time. Defaults are used for `go run`.
var (
	Version   = "0.1.23-fix01"
	BuildTime = "unknown"
	Commit    = ""
)

// mustContainerVersion returns the container daemon version ("" on error)
func mustContainerVersion(b *incus.IncusBackend) string {
	v, err := b.ServerInfo()
	if err != nil {
		return ""
	}
	return v
}

// tuneRuntimeMemory tightens Go's GC and soft memory limit when the
// operator hasn't overridden GOGC / GOMEMLIMIT via environment variables,
// keeping idle RSS low without sacrificing peak burst capacity.
func tuneRuntimeMemory() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(40)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(48 << 20)
	}
}

func main() {
	// version / --version: print the build-time -ldflags version (the
	// binary is distributed pre-built, not compiled by the installer —
	// see install.sh) and exit immediately, before any config/libvirt
	// setup. update.sh relies on this to report what it's upgrading
	// from/to; without it, "webkvm version" would fall through to a
	// full second server instance that just fails to bind the port
	// already held by the running one.
	if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version" || os.Args[1] == "-v") {
		version, buildTime := Version, BuildTime
		if version == "dev" {
			if v := os.Getenv("WEBKVM_VERSION"); v != "" {
				version = v
			}
		}
		if buildTime == "unknown" {
			if v := os.Getenv("WEBKVM_BUILD_TIME"); v != "" {
				buildTime = v
			}
		}
		fmt.Printf("webkvm %s (built %s)\n", version, buildTime)
		return
	}

	// --fix-perms: one-shot CLI helper that chmod 0644 every disk
	// file in every active storage pool so a non-root backend can
	// read them. Requires root (the binary is invoked via sudo).
	// Exits 0 on success, 1 if any file couldn't be changed.
	if len(os.Args) > 1 && os.Args[1] == "--fix-perms" {
		if os.Geteuid() != 0 {
			fmt.Fprintln(os.Stderr, "webkvm --fix-perms must be run as root (try: sudo webkvm --fix-perms)")
			os.Exit(1)
		}
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			os.Exit(1)
		}
		lv := libvirt.NewConnector("qemu:///system", cfg)
		if err := lv.Open(); err != nil {
			fmt.Fprintln(os.Stderr, "connect to libvirt:", err)
			os.Exit(1)
		}
		defer lv.Close()
		if err := lv.FixDiskPermissions(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	// Set up structured logging early so even pre-config errors
	// (e.g. invalid .env) land in the right format. Defaults: json+info.
	logFormat := os.Getenv("WEBKVM_LOG_FORMAT")
	if logFormat == "" {
		logFormat = "json"
	}
	logLevel := os.Getenv("WEBKVM_LOG_LEVEL")
	if logLevel == "" {
		logLevel = "info"
	}
	logging.Init(logFormat, logLevel)
	logger := slog.Default().With("component", "main")
	slog.SetDefault(logger)
	tuneRuntimeMemory()

	cfg, err := config.Load()
	if err != nil {
		logger.Error("config_load_failed", "err", err)
		os.Exit(1)
	}
	if cfg.DisableAppArmor && libvirt.AppArmorActive() {
		logger.Warn("apparmor_disabled_for_webkvm_domains",
			"reason", "libvirt marks external snapshot backing files read-only under AppArmor",
			"reenable_with", "WEBKVM_DISABLE_APPARMOR=0")
	}
	// Build-time -ldflags Version takes precedence; only fall back to the
	// env var if the binary was built without one.
	if Version != "dev" {
		cfg.Version = Version
	}
	if BuildTime != "unknown" {
		cfg.BuildTime = BuildTime
	}
	if Commit != "" {
		cfg.Commit = Commit
	}
	// If WEBKVM_LOG_FILE is set (typically via a systemd drop-in),
	// re-init logging so the same records are also written to that
	// file. This is the path /api/system/logs reads back. This has
	// to happen here and not before config.Load because config.Load()
	// reads .env as a fallback.
	if cfg.LogFile != "" {
		logging.InitWithFile(logFormat, logLevel, cfg.LogFile)
		logger = slog.Default().With(
			"component", "main",
			"version", cfg.Version,
			"build_time", cfg.BuildTime,
		)
		slog.SetDefault(logger)
		logger.Info("log_file_enabled", "path", cfg.LogFile)
	} else {
		// No file tee: enrich the default with version/build_time
		// the same way we would inside the if branch above.
		logger = slog.Default().With(
			"version", cfg.Version,
			"build_time", cfg.BuildTime,
		)
		slog.SetDefault(logger)
	}

	// Shutdown context for background goroutines (libvirt reconnection,
	// event loop, backup runner, metrics). Created early so it can be
	// wired into the libvirt retry loop before the event loop is set up.
	eventCtx, cancelEvents := context.WithCancel(context.Background())
	defer cancelEvents()

	// --- Settings store: MUST be initialized before anything that
	// reads from it. Phase 1.7-bis wired 12 of the 30+ schema fields
	// to live code paths, so the order below matters.
	//
	// server.incus_enabled needs special handling other restart-required
	// settings don't: unlike server.bind_addr (whose schema default
	// already matches config.Config's own default, so the two silently
	// agree until an operator picks a value in the UI), Incus has been
	// env-var-only until now. If we let a fresh install of THIS schema
	// seed the key with a fixed `false` default, an existing install
	// that has always run with WEBKVM_INCUS_ENABLED=true would lose its
	// containers the moment it upgrades — the settings store bakes its
	// default into config.json on first load, silently overriding the
	// env var from then on. Patching the schema's own Default from
	// cfg.IncusEnabled BEFORE the store is created means the store's
	// first-ever value for this key is whatever the env var already
	// said; only once an operator explicitly changes it in the UI does
	// the stored value (correctly) start overriding the env var.
	schema := configstore.DefaultSchema()
	for i := range schema.Fields {
		if schema.Fields[i].Key == "server.incus_enabled" {
			schema.Fields[i].Default = cfg.IncusEnabled
		}
	}
	settingsStore, err := configstore.New(cfg.DataDir, schema)
	if err != nil {
		logger.Error("configstore_init_failed", "err", err)
		os.Exit(1)
	}
	logger.Info("configstore_loaded", "path", settingsStore.Path(), "pending_restart", settingsStore.PendingRestart())

	// SEG-2: the audit log, request log and jail must resolve the client IP
	// exactly like the rate limiters (live settings, not env vars). Without
	// this, a proxied request is attributed to NPM's IP and never banned.
	logging.SetClientIPResolver(func(r *http.Request) (net.IP, bool) {
		return auth.ResolveClientIP(r, settingsStore)
	})

	// Apply server.bind_addr / server.port from the settings store. NOTE:
	// the store always answers (its schema defaults are 0.0.0.0 and 8080),
	// so these values WIN over the BIND_ADDR and PORT environment variables,
	// even on the very first start; the env vars only matter when the store
	// returns nothing. Change the address/port in Settings (or config.json),
	// not in the unit file. The override is logged below; see docs/DOCKER.md
	// ("Environment variables") and docs/runbooks/HA-CLUSTER.md (Section 10).
	bindAddr := cfg.BindAddr
	if v := settingsStore.GetString("server.bind_addr"); v != "" {
		bindAddr = v
	}
	port := cfg.Port
	if v := settingsStore.GetInt("server.port"); v > 0 {
		port = v
	}
	if bindAddr != cfg.BindAddr || port != cfg.Port {
		logAddrOverride := logger.Info
		if bindAddr != cfg.BindAddr {
			// config.json silently beats the BIND_ADDR env var of the unit;
			// make it visible, since an operator who sets BIND_ADDR=127.0.0.1
			// would otherwise be surprised by a LAN-facing listener.
			logAddrOverride = logger.Warn
		}
		logAddrOverride("settings_overrode_addr",
			"bind_addr_from", cfg.BindAddr, "bind_addr_to", bindAddr,
			"port_from", cfg.Port, "port_to", port,
			"msg", "server.bind_addr in config.json overrides the BIND_ADDR environment variable")
	}
	cfg.BindAddr = bindAddr
	cfg.Port = port
	if v := settingsStore.GetString("server.public_host"); v != "" {
		cfg.PublicHost = v
	}
	// The store's value is authoritative from here on (its Default was
	// already seeded from cfg.IncusEnabled above on first ever load, so
	// this is never a silent downgrade of an existing env-var setup).
	cfg.IncusEnabled = settingsStore.GetBool("server.incus_enabled")

	// TLS: serve HTTPS directly with a self-signed cert and/or automatic
	// Let's Encrypt. Wired from the same settings store as bind_addr/port
	// so the installer (or the Settings page) can persist it and the
	// backend picks it up on the next restart.
	tlsConfig, tlsMode := configureTLS(settingsStore, cfg.DataDir, logger)
	if tlsConfig == nil {
		allowInsecure := os.Getenv("WEBKVM_ALLOW_INSECURE_HTTP") == "1"
		if effective := effectiveBindAddr(cfg.BindAddr, false, allowInsecure); effective != cfg.BindAddr {
			logger.Error("insecure_listener_refused",
				"bind_addr", cfg.BindAddr,
				"fallback", effective,
				"msg", "refusing a plaintext listener on a non-loopback address; set WEBKVM_ALLOW_INSECURE_HTTP=1 to override in a lab")
			cfg.BindAddr = effective
		} else if !isLoopbackBind(cfg.BindAddr) {
			logger.Warn("insecure_listener",
				"bind_addr", cfg.BindAddr,
				"msg", "listening on a non-loopback address without TLS: passwords and session cookies travel in clear text; enable server.tls_cert/tls_key or put a TLS reverse proxy in front")
		}
	}

	// Also re-apply the log level from the store so the operator's
	// Settings page choice takes precedence over the env-var. The
	// env-var is just a first-boot default.
	if v := settingsStore.GetString("logging.level"); v != "" {
		logging.SetLevel(v)
	}
	if v := settingsStore.GetString("logging.format"); v != "" && cfg.LogFile == "" {
		logging.SetFormat(v)
	}

	lv := libvirt.NewConnector(cfg.LibvirtURI, cfg)

	libvirtStartDelay := cfg.LibvirtStartDelaySec
	if v := settingsStore.GetInt("server.libvirt_start_delay_sec"); v > 0 {
		libvirtStartDelay = v
	}

	if libvirtStartDelay > 0 {
		logger.Info("libvirt_startup_delay_enabled", "delay_sec", libvirtStartDelay)
		waitDeadline := time.Now().Add(time.Duration(libvirtStartDelay) * time.Second)
		for {
			if err := lv.Open(); err == nil {
				break
			}
			if time.Now().After(waitDeadline) {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
	} else {
		_ = lv.Open()
	}

	if !lv.IsConnected() {
		logger.Warn("libvirt_connect_failed", "uri", cfg.LibvirtURI)
		logger.Warn("running_in_offline_mode", "note", "VM operations will fail until libvirt is available")
		// Retry in background with exponential backoff so the backend
		// recovers automatically when libvirtd becomes available.
		go retryLibvirtConnect(eventCtx, logger, lv, cfg)
	} else {
		logger.Info("libvirt_connected", "uri", cfg.LibvirtURI)
		defer lv.Close()
		if libvirtStartDelay > 0 {
			waitCtx, waitCancel := context.WithTimeout(eventCtx, time.Duration(libvirtStartDelay)*time.Second)
			_ = lv.WaitForPools(waitCtx, time.Duration(libvirtStartDelay)*time.Second)
			waitCancel()
		}
		lv.EnsureDefaults()
		// Sweep stale import leftovers (orphan .tmp uploads and OVA
		// work dirs) from previous runs. The normal import path
		// cleans up after itself via defer, but a crash or OOM kill
		// leaves files behind. Anything older than 1 hour is safe
		// to remove because a successful import finishes in
		// minutes and any retry would create a new temp file.
		stats, err := lv.CleanupStaleImports(1 * time.Hour)
		if err != nil {
			logger.Warn("stale_import_cleanup_failed", "err", err)
		} else if stats.TmpFiles > 0 || stats.OvaDirs > 0 {
			logger.Info("janitor_cleanup_done",
				"tmp_files", stats.TmpFiles,
				"ova_dirs", stats.OvaDirs,
				"bytes_freed", stats.BytesFree,
				"mb_freed", stats.BytesFree/1024/1024)
		}

		// CIFS and iSCSI CHAP secret mappings: hydrate the in-memory map from disk
		// and warn about any secret we know about that's no longer
		// in libvirt (e.g. after a libvirtd reinstall). Neither
		// step is fatal — operators can recover via the API.
		if err := libvirt.LoadCIFSSecrets(lv); err != nil {
			logger.Warn("cifs_secrets_load_failed", "err", err.Error())
		}
		if err := libvirt.VerifyCIFSSecretsConsistency(eventCtx, lv); err != nil {
			logger.Warn("cifs_secrets_inconsistent", "err", err.Error())
		}
		if err := libvirt.LoadCHAPSecrets(lv); err != nil {
			logger.Warn("chap_secrets_load_failed", "err", err.Error())
		}
		if err := libvirt.VerifyCHAPSecretsConsistency(eventCtx, lv); err != nil {
			logger.Warn("chap_secrets_inconsistent", "err", err.Error())
		}
	}

	// Auth manager with the settings store wired in. The store is
	// consulted on every GenerateToken (TTL) and every Middleware
	// invocation (allow_api_tokens), so a Settings page change takes
	// effect on the next request — no restart.
	authMgr := auth.NewManagerWithPath(cfg.JWTSecret, settingsStore, cfg.RevokedFile())

	// Cookie security: without TLS the Secure flag makes browsers drop the
	// session cookie on plain HTTP and logins bounce straight back to the
	// login page (GitHub issue #5) — see cookiesSecure.
	effectiveSecureCookies := cookiesSecure(cfg.SecureCookies, tlsMode, cfg.SecureCookiesSet)
	if !effectiveSecureCookies && cfg.SecureCookies {
		logger.Info("plain_http_cookies",
			"secure", false,
			"msg", "Backend TLS is off; cookies omit the Secure flag for direct HTTP login. Set WEBKVM_COOKIE_SECURE=true if a proxy serves WebKVM over HTTPS.")
	}
	authMgr.SetSecureCookies(effectiveSecureCookies)

	// V13-SEC-02: global per-IP rate limiter (token bucket + sweeper).
	// settingsStore implements auth.RateLimitSettings, so enabled/rps/
	// burst/trusted_cidrs reload live from the Settings page.
	globalRateLimiter := auth.NewGlobalRateLimiter(settingsStore)
	defer globalRateLimiter.Close()
	loginLimiter := auth.NewLoginRateLimiterWithSettings(settingsStore)
	// F-B: login counters live on the shared DRBD volume (DATADIR) so a
	// control-plane failover does not hand an attacker a clean slate.
	if err := loginLimiter.EnablePersistence(filepath.Join(cfg.DataDir, "ratelimit.json")); err != nil {
		logger.Warn("ratelimit_persistence_load_failed", "err", err)
	}

	// Created before the tokens store because the API-token validator
	// below reads the owner's live role and session epoch from it.
	userStore, err := user.NewStore(cfg.DataDir)
	if err != nil {
		logger.Error("user_store_init_failed", "err", err)
		os.Exit(1)
	}
	if userStore == nil {
		logger.Error("user_store_nil")
		os.Exit(1)
	}
	authMgr.SetRoleLookup(func(username string) (string, error) {
		u, err := userStore.Get(username)
		if err != nil {
			return "", err
		}
		return u.Role, nil
	})

	// API tokens: long-lived Bearer tokens for scripting. The store
	// is consulted by the auth middleware as a fallback after JWT
	// validation, so session cookies and API tokens share the same
	// Authorization header.
	tokensStore, err := tokens.New(cfg.DataDir)
	if err != nil {
		logger.Error("tokens_store_init_failed", "err", err)
		os.Exit(1)
	}
	authMgr.SetTokenValidator(func(plain string) (string, string, int, error) {
		t, err := tokensStore.Validate(plain)
		if err != nil {
			return "", "", 0, err
		}
		// The live role from the user store is mandatory: a token minted
		// while its owner was an admin must not keep admin powers after a
		// demotion, and lookup failures must fail closed rather than falling
		// back to the stored role.
		u, uErr := userStore.Get(t.Username)
		if uErr != nil {
			return "", "", 0, uErr
		}
		return t.Username, u.Role, t.SessionEpoch, nil
	})
	// Sweep expired tokens every hour. Best-effort.
	go func() {
		t := time.NewTicker(1 * time.Hour)
		defer t.Stop()
		for range t.C {
			func() {
				defer func() {
					if r := recover(); r != nil {
						logger.Error("tokens_purge_panicked", "recover", r)
					}
				}()
				if n, _ := tokensStore.PurgeExpired(); n > 0 {
					logger.Info("tokens_purged", "count", n)
				}
			}()
		}
	}()

	auditLogger, err := audit.New(cfg.AuditLogFile())
	if err != nil {
		logger.Error("audit_log_init_failed", "err", err)
		os.Exit(1)
	}
	// Durability contract: flush + fsync + close the audit
	// log on shutdown so the last acknowledged entries are never lost to
	// a buffered write.
	defer auditLogger.Close()

	// Job sweeper: purge finished ISO/appliance jobs older
	// than 24h on a 5-minute ticker. queued/running jobs are never
	// removed, regardless of age.
	api.StartJobSweeper(eventCtx, 5*time.Minute, 24*time.Hour, logger.Info)
	logger.Info("job_sweeper_started", "interval", "5m", "ttl", "24h")

	// Nodes registry: every libvirt host the backend knows about.
	// The local node is auto-created from cfg.LibvirtURI; remote
	// nodes are added via /api/nodes (admin only).
	nodesReg, err := nodes.New(cfg.DataDir, cfg.LibvirtURI)
	if err != nil {
		logger.Error("nodes_registry_init_failed", "err", err)
		os.Exit(1)
	}
	logger.Info("nodes_loaded", "path", nodesReg.Path(), "count", len(nodesReg.List()))

	// Managed cluster SSH key + pooled connections to remote libvirt nodes.
	// The URI-based federation wrappers (HostResources, ListRemoteDomains...)
	// use this pool once registered.
	sshKeyStore := nodes.SharedSSHKeyStore(cfg.DataDir)
	libvirtPool := libvirt.NewPool(api.ClusterSSHConnURI(sshKeyStore, func() nodes.Transport {
		return nodes.ParseTransport(settingsStore.GetString("cluster.libvirt_transport"))
	}))
	libvirt.SetDefaultPool(libvirtPool)
	defer libvirtPool.Close()

	nodesReg.SetLocalProber(func() (string, string, int64, int64, int64, string, error) {
		status := "online"
		lvStatus := "ok"
		if lv == nil || lv.Get() == nil {
			lvStatus = "down"
			status = "degraded"
		}
		var stat syscall.Statfs_t
		var free, total int64
		if err := syscall.Statfs(cfg.DataDir, &stat); err == nil {
			free = int64(stat.Bavail) * int64(stat.Bsize)
			total = int64(stat.Blocks) * int64(stat.Bsize)
		}
		uptime := nodes.HostUptimeSec()
		return status, cfg.Version, uptime, free, total, lvStatus, nil
	})
	nodesReg.SetRemoteProber(func(uri string) (int, int64, int64, error) {
		cpus, free, total, err := libvirt.HostResources(uri)
		// Typed error so the registry can tell "SSH access not set up"
		// (no key, host key unpinned, key rejected) from a down host.
		return cpus, free, total, libvirt.ClassifyNodeError(err)
	})
	// This host's CPUs/RAM come from a local read (never the SSH pool, and
	// never the values a previous control-plane host persisted).
	nodesReg.SetLocalCapacityReader(nodes.ReadLocalCapacity)
	nodesReg.SetIncusProber(func(node nodes.Node) (string, error) {
		credentials, err := nodesReg.IncusCredentials().Load(node.CredentialID)
		if err != nil {
			return "", err
		}
		probeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		backend, err := incus.NewRemoteIncusBackend(probeCtx, node.URI, incusremote.Credentials{
			ClientCertificate: credentials.ClientCertificate,
			ClientKey:         credentials.ClientKey,
			ServerCertificate: credentials.ServerCertificate,
		}, node.Project)
		if err != nil {
			return "", err
		}
		defer backend.Close()
		return backend.ServerInfo()
	})
	go nodesReg.StartHealthMonitor(eventCtx, 30*time.Second)

	// Event hub for SSE broadcasts (VM state changes)
	hub := events.NewHub()

	// Start the libvirt event loop (with polling fallback) so the SSE
	// channel receives VM state changes in realtime.
	stopEventLoop := lv.StartEventLoop(eventCtx, hub, 4*time.Second)
	defer stopEventLoop()

	// Backup v2: multi-target / schedule / retention system.
	// The runner is wired with the same dataDir the rest of the
	// backend uses, so a backup of {DataDir} covers every file
	// the running server depends on (users.json, audit.log,
	// backup/, nodes.json, api-tokens.json, jwt.key, etc.).
	//
	// computeBackend is declared here (assigned once the KVM connector
	// and optional LXD backend are built below) so the runner's VMSource
	// / XML / snapshot / export closures see the FINAL combined backend:
	// containers from LXD are backed up via their native export stream.
	var computeBackend compute.Backend
	backupStore, err := backupstore.New(cfg.DataDir)
	if err != nil {
		logger.Error("backupstore_init_failed", "err", err)
		os.Exit(1)
	}
	backupRunner := backupstore.NewRunnerWithIncremental(
		backupStore,
		cfg.DataDir,
		func() backupstore.BackupConfig {
			return backupstore.BackupConfig{
				MaxFileSizeMB: settingsStore.GetInt("backup.max_file_size_mb"),
				VerifyOnWrite: settingsStore.GetBool("backup.verify_on_write"),
			}
		},
		// VMSource lets the runner honour per-target VMFilter
		// (all / include / exclude) and per-target VMIDs at
		// backup time. A failure here aborts the run rather
		// than silently writing an empty archive. The combined
		// backend merges KVM VMs and LXD containers (v1.4).
		func() ([]models.VM, error) {
			if inventory, ok := any(computeBackend).(interface{ ListBackupDomains() ([]models.VM, error) }); ok {
				return inventory.ListBackupDomains()
			}
			return computeBackend.ListDomains()
		},
		// VMXMLSource returns the libvirt <domain> XML for
		// each in-scope VM, used to populate domain.xml in
		// the per-VM archive. Without this the per-VM tars
		// would be missing the XML and a restore would be
		// incomplete. main.go is the only production caller;
		// tests can pass nil.
		func(id string) (string, error) { return computeBackend.GetDomainXML(id) },
		// VMSnapshotSource returns snapshot metadata and
		// overlay volumes for each in-scope VM, used to
		// populate the snapshots/ entries in the per-VM
		// archive. Optional; nil skips snapshot data.
		func(id string) ([]backupstore.SnapshotBackup, error) {
			return computeBackend.ExportSnapshots(id)
		},
		// VMExportSource streams the native LXD export for
		// containers straight into the per-VM archive
		// (io.Copy from /1.0/instances/<name>/export — no
		// double buffering). KVM VMs never take this path.
		func(ctx context.Context, vm models.VM, w io.Writer) (int64, error) {
			if vm.Hypervisor != "incus" {
				return 0, fmt.Errorf("instance %q is not an LXD container", vm.ID)
			}
			res, xerr := computeBackend.ExportDomain(ctx, vm.ID, compute.ExportBackupOptions{Compress: "gzip"}, w)
			return res.TotalBytes, xerr
		},
		// VMBeginBackup starts a push-mode libvirt backup
		// (incremental). Wired to libvirtbackup.BeginBackup.
		libvirtbackup.BeginBackup,
		// VMListCheckpoints returns checkpoint names for a domain.
		libvirtbackup.ListCheckpoints,
		// VMDeleteCheckpoint removes a checkpoint and its bitmap.
		libvirtbackup.DeleteCheckpoint,
		logger,
	)
	backupRunner.SetGuestFSFreeze(func(id string, freeze bool) (int, error) {
		return lv.FSFreeze(id, freeze)
	})
	go backupRunner.Start(eventCtx)
	logger.Info("backupstore_loaded", "targets", len(backupStore.ListTargets()), "schedules", len(backupStore.ListSchedules()))
	// V13-BCK-03: retention janitor — a dedicated 6h goroutine, decoupled
	// from the cron ticker that fires backup jobs. A failing target is
	// logged and skipped; it never aborts the cycle.
	backupstore.StartRetentionJanitor(eventCtx, 6*time.Hour, backupStore, logger)
	logger.Info("retention_janitor_started", "interval", "6h")

	// Metrics collector: 5s sampling, in-memory ring buffer per VM.
	metrics := libvirt.NewMetricsCollector(lv, hub)
	go metrics.Run(eventCtx)

	// V13-C-03/04: metric history (bucketed time series -> JSONL files)
	// and the alert state machine. The collector feeds both via its sink;
	// the history store flushes completed buckets to disk every minute.
	metricHist := metrics2.NewWorkloadTimeSeriesStore(cfg.DataDir)
	if mErr := metricHist.Load(); mErr != nil {
		logger.Warn("metrics_history_load_failed", "err", mErr)
	}
	go metricHist.Run(eventCtx)

	// Host metrics collector: 5s sampling, in-memory ring buffer.
	hostMetrics := libvirt.NewHostMetricsCollector(hub)
	go hostMetrics.Run(eventCtx)

	// Notification/alert subsystem. The notifier stores its secrets
	// in {dataDir}/notify-secrets.json (0600), kept separate from the
	// config backup. Defaults: alerts disabled until the operator
	// enables a channel.
	notifier, nerr := notify.New(cfg.DataDir, notify.Config{
		Enabled:          false,
		CheckIntervalSec: 60,
	}, logger)
	if nerr != nil {
		logger.Warn("notify_init_failed", "err", nerr)
	} else {
		// Alert engine: evaluates VM downtime, low disk and backup
		// failures on an interval. Sources wired to live runtime
		// state; a nil notifier or failed init just disables alerts.
		sources := notify.Sources{
			VMState: func() (map[string]bool, error) {
				out := map[string]bool{}
				if lv == nil {
					return out, nil
				}
				vms, err := lv.ListDomains()
				if err != nil {
					return nil, err
				}
				for _, vm := range vms {
					// Only VMs flagged to autostart count as
					// "unexpectedly down" — reporting every stopped VM
					// meant a machine deliberately shut off fired a
					// warning on every evaluation tick, which is noise
					// that trains operators to ignore the channel.
					// A VM the admin asked to come up on boot but that
					// isn't running is a genuine incident.
					autostart, aerr := lv.GetDomainAutostart(vm.ID)
					if aerr != nil || !autostart {
						continue
					}
					out[vm.Name] = vm.State == models.VMStateRunning
				}
				return out, nil
			},
			DiskFreePercent: func() (int, error) {
				var st syscall.Statfs_t
				if err := syscall.Statfs(cfg.DataDir, &st); err != nil {
					return 0, err
				}
				total := st.Blocks * uint64(st.Bsize)
				if total == 0 {
					return 100, nil
				}
				free := st.Bavail * uint64(st.Bsize)
				return int(free * 100 / total), nil
			},
			LastBackupResult: func() map[string]string {
				out := map[string]string{}
				for _, j := range backupStore.ListJobs(5) {
					if _, ok := out[j.TargetID]; ok {
						continue
					}
					out[j.TargetID] = j.Status
				}
				return out
			},
			StorageHealth: func() []notify.StorageAlert {
				var alerts []notify.StorageAlert
				// 1. Check SMART status of physical block devices
				if smart.IsAvailable() {
					for _, dev := range smart.ListPhysicalDisks() {
						info, err := smart.Probe(eventCtx, dev)
						if err == nil && info.Available {
							if info.Status == "FAILED" {
								alerts = append(alerts, notify.StorageAlert{
									Level:   "critical",
									Subject: "SMART Failure on " + dev,
									Message: fmt.Sprintf("Disk %s (%s) reported SMART status FAILED. Imminent hardware failure!", dev, info.Model),
								})
							} else if info.CriticalWarning > 0 {
								alerts = append(alerts, notify.StorageAlert{
									Level:   "critical",
									Subject: "NVMe Critical Warning on " + dev,
									Message: fmt.Sprintf("NVMe drive %s reported critical hardware warning flags (0x%x).", dev, info.CriticalWarning),
								})
							} else if info.TemperatureC >= 60 {
								alerts = append(alerts, notify.StorageAlert{
									Level:   "warning",
									Subject: "High Temperature on " + dev,
									Message: fmt.Sprintf("Disk %s (%s) temperature reached %d°C.", dev, info.Model, info.TemperatureC),
								})
							} else if info.ReallocatedSectors > 50 {
								alerts = append(alerts, notify.StorageAlert{
									Level:   "warning",
									Subject: "Reallocated Sectors on " + dev,
									Message: fmt.Sprintf("Disk %s has %d reallocated sectors.", dev, info.ReallocatedSectors),
								})
							} else if info.PendingSectors > 0 {
								alerts = append(alerts, notify.StorageAlert{
									Level:   "warning",
									Subject: "Pending Sectors on " + dev,
									Message: fmt.Sprintf("Disk %s has %d uncorrectable pending sectors waiting for reallocation.", dev, info.PendingSectors),
								})
							}
						}
					}
				}

				// 2. Check ZFS pool health (DEGRADED, FAULTED)
				if zvol.IsPoolAvailable() {
					if pools, err := zvol.ListPools(eventCtx); err == nil {
						for _, p := range pools {
							h := strings.ToUpper(strings.TrimSpace(p.Health))
							if h == "DEGRADED" || h == "FAULTED" || h == "UNAVAIL" {
								alerts = append(alerts, notify.StorageAlert{
									Level:   "critical",
									Subject: fmt.Sprintf("ZFS Pool %s is %s", p.Name, h),
									Message: fmt.Sprintf("ZFS Pool %q is in %s state! One or more vdev devices have failed or degraded.", p.Name, h),
								})
							}
						}
					}
				}

				// 3. Check MDADM software RAID degradation via /proc/mdstat
				if mdstatBytes, err := os.ReadFile("/proc/mdstat"); err == nil {
					mdstatStr := string(mdstatBytes)
					if strings.Contains(mdstatStr, "[U_") || strings.Contains(mdstatStr, "_U]") || strings.Contains(mdstatStr, "degraded") {
						alerts = append(alerts, notify.StorageAlert{
							Level:   "critical",
							Subject: "Software RAID Array Degraded",
							Message: "One or more mdadm software RAID arrays are running in a degraded state with missing member disks.",
						})
					}
				}

				return alerts
			},
		}
		engine := notify.NewEngine(notifier, sources, time.Duration(60)*time.Second, time.Hour, logger)
		go engine.Run(eventCtx)
		logger.Info("notify_ready")
	}

	// V13-C-04: metric alert state machine (PENDING -> FIRING with
	// cooldown). Fed by the collector sink, evaluates every sample.
	alerter := metrics2.NewAlertEngine(cfg.DataDir, notifier, hub)
	if aErr := alerter.Load(); aErr != nil {
		logger.Warn("alerts_load_failed", "err", aErr)
	}
	metrics.SetSink(func(vmID string, at time.Time, m models.VMMetrics) {
		metricHist.RecordWorkload("kvm", vmID, at, m)
		alerter.Evaluate(vmID, at, m)
	})

	// Firewall subsystem: per-VM rules + port forwards via nftables.
	// Rules are rebuilt and applied at startup so they survive service
	// restarts. Failures are logged but never fatal — the backend still
	// serves; the operator sees the error via the UI.
	fwStore := firewall.NewStore(cfg.DataDir)
	if ferr := fwStore.Load(); ferr != nil {
		logger.Warn("firewall_load_failed", "err", ferr)
	}
	var ipResolver firewall.IPResolver
	if lv != nil {
		ipResolver = lv.GetDomainIP
	}
	fwMgr := firewall.NewManager(fwStore, ipResolver, cfg.Port, logger)
	// The reverse proxy lives in server.trusted_cidrs; merge it into the
	// management networks so 22/8080 stay reachable through NPM.
	fwMgr.SetManagementCIDRs(settingsStore.GetList("server.trusted_cidrs"))
	// V13-C-01: host firewall store + Safe Apply. The confirmed host
	// ruleset is loaded and applied at startup so it survives restarts
	// and never drifts.
	fwHostStore := firewall.NewHostStore(cfg.DataDir)
	if ferr := fwHostStore.Load(); ferr != nil {
		logger.Warn("firewall_host_load_failed", "err", ferr)
	}
	fwMgr.SetHostStore(fwHostStore)
	// Safe-Apply window follows the firewall.confirm_window_secs
	// setting live (clamped server-side even though the schema
	// validates the range too).
	fwMgr.SetConfirmWindowProvider(func() time.Duration {
		secs := settingsStore.GetInt("firewall.confirm_window_secs")
		if secs < 10 || secs > 300 {
			secs = 30
		}
		return time.Duration(secs) * time.Second
	})

	// Networking (nat/isolated/direct): persisted record of which kind
	// each WebKVM-created bridge is, and the wiring so a "nat" bridge's
	// masquerade rule is rendered by the firewall package from that
	// store (kernel state alone can't tell "isolated" apart from "nat
	// with the rule removed by hand").
	netStore, nerr := netstore.Open(cfg.DataDir)
	if nerr != nil {
		logger.Warn("netstore_load_failed", "err", nerr)
		netStore = nil
	}
	libvirt.SetNetStore(netStore)
	libvirt.SetNATChecker(firewall.HasNATRuleForBridge)
	libvirt.SetFirewallReapply(func() error {
		_, err := fwMgr.Apply()
		return err
	})
	if netStore != nil {
		fwMgr.SetNATProvider(func() []firewall.NATBridge {
			var out []firewall.NATBridge
			for _, rec := range netStore.All() {
				if rec.Kind == "nat" && rec.CIDR != "" {
					out = append(out, firewall.NATBridge{Name: rec.Name, CIDR: rec.CIDR})
				}
			}
			return out
		})
	}

	if _, ferr := fwMgr.Apply(); ferr != nil {
		logger.Warn("firewall_apply_failed", "err", ferr)
	} else {
		logger.Info("firewall_ready")
	}

	// V1.4-Fase 0: the ComputeBackend seam. KVM is the only backend; the
	// adapter wraps the existing connector so api handlers never touch
	// libvirt types. Bind the managed-bridge/network predicates too.
	computeBackend = compute.NewKVMBackend(lv)
	compute.BindHelpers(libvirt.IsManagedBridge, libvirt.IsManagedNetwork)
	compute.BindInferPoolPurpose(libvirt.InferPoolPurpose)

	// V1.4-Fase 1: optional LXD container backend. Fail-safe: when
	// disabled or when the daemon socket is unreachable, the backend
	// degrades to KVM-only with zero regression.
	// v2.4: the backend uses ONE network model — real OS-level Linux
	// bridges (vmbr0, vmbr1, …). No libvirt network-name resolver is
	// needed: the network IS the bridge. A per-container metrics collector
	// shares the KVM sink.
	var incusMetrics *incus.MetricsCollector
	if cfg.IncusEnabled {
		incusSocket := cfg.IncusSocket
		if incusBackend, lerr := incus.NewIncusBackend(incusSocket, incus.WithAllowedProfiles(func() []string {
			return settingsStore.GetList("incus.allowed_profiles")
		}), incus.WithInstanceAudit(func(event incus.InstanceAuditEvent) {
			auditLogger.Log(audit.Entry{
				Time: event.At.UTC().Format(time.RFC3339Nano),
				User: "incus", Role: "system", IP: "local",
				Action: "incus.external." + event.Action, Resource: event.Name,
				Detail: map[string]any{"project": event.Project, "type": event.Type, "source": "external"},
			})
		})); lerr != nil {
			logger.Warn("incus_disabled", "err", lerr, "socket", incusSocket)
		} else {
			computeBackend = compute.NewCombined(computeBackend, incusBackend)
			auditCtx, stopIncusAudit := context.WithCancel(eventCtx)
			auditDone := make(chan struct{})
			go func() {
				defer close(auditDone)
				incusBackend.RunInstanceAudit(auditCtx)
			}()
			defer func() {
				stopIncusAudit()
				<-auditDone
			}()
			logger.Info("incus_connected", "socket", incusSocket, "server_version", mustContainerVersion(incusBackend))
			// Container metrics feed the same history store + alert
			// engine as KVM, so charts and alerts just work for LXC.
			incusMetrics = incusBackend.NewMetricsCollector(hub)
			go incusMetrics.Run(eventCtx)
			incusMetrics.SetSink(func(vmID string, at time.Time, m models.VMMetrics) {
				metricHist.RecordWorkload("incus", vmID, at, m)
				alerter.Evaluate(vmID, at, m)
			})
			// Ensure dedicated Incus container pool exists.
			if err := incusBackend.EnsureIncusPool(context.Background(), cfg); err != nil {
				logger.Warn("incus_pool_ensure_failed", "err", err)
			}
		}
	}

	// VM power scheduler: automatic start/stop via cron and automatic
	// snapshot retention. Operates through computeBackend so both KVM VMs
	// and Incus containers benefit identically.
	vmSchedStore := vmsched.NewStore(cfg.DataDir)
	if serr := vmSchedStore.Load(); serr != nil {
		logger.Warn("vmsched_load_failed", "err", serr)
	}
	// Node-scoped schedules: the local node's VMs run on the local
	// compute backend; a remote node's schedule resolves through the
	// libvirt pool (see schedCompute). Legacy bare keys are re-keyed to
	// the local node.
	var localNodeID string
	for _, n := range nodesReg.List() {
		if n.IsLocal() {
			localNodeID = n.ID
		}
	}
	vmSchedStore.MigrateLegacy(localNodeID)
	schedCompute := func(nodeID string) (compute.Backend, error) {
		if nodeID == localNodeID || nodeID == "" {
			if computeBackend == nil {
				return nil, fmt.Errorf("compute backend not connected")
			}
			return computeBackend, nil
		}
		node, ok := nodesReg.Get(nodeID)
		if !ok || !node.Enabled {
			return nil, fmt.Errorf("scheduled node %q is not registered or disabled", nodeID)
		}
		if node.Driver() != nodes.BackendLibvirt {
			return nil, fmt.Errorf("scheduled actions are only supported for libvirt nodes, not %q", nodeID)
		}
		conn, err := libvirtPool.Connector(context.Background(), node)
		if err != nil {
			return nil, err
		}
		return compute.NewKVMBackend(conn), nil
	}
	workloadStarter := api.NewWorkloadStarter(computeBackend, userStore)
	vmScheduler := vmsched.NewScheduler(vmSchedStore, func(nodeID, vmID, action string) error {
		if action == "start" && (nodeID == localNodeID || nodeID == "") {
			return workloadStarter.Start(vmID)
		}
		be, err := schedCompute(nodeID)
		if err != nil {
			return err
		}
		switch action {
		case "start":
			// The API only accepts local schedules. Keep the existing
			// behavior for persisted remote entries.
			return be.StartDomain(vmID)
		case "stop":
			return be.ShutdownDomain(vmID)
		}
		return fmt.Errorf("unknown action %q", action)
	}, func(nodeID, vmID string, maxKeep int) error {
		be, err := schedCompute(nodeID)
		if err != nil {
			return err
		}
		snapName := "auto-" + time.Now().Format("20060102-150405")
		_, err = be.CreateSnapshot(vmID, models.CreateSnapshotRequest{
			Name:        snapName,
			Description: "Automated snapshot by scheduler",
		})
		if err != nil {
			return err
		}
		if maxKeep > 0 {
			snaps, err := be.ListSnapshots(vmID)
			if err == nil {
				var autoSnaps []models.Snapshot
				for _, s := range snaps {
					if strings.HasPrefix(s.Name, "auto-") {
						autoSnaps = append(autoSnaps, s)
					}
				}
				sort.Slice(autoSnaps, func(i, j int) bool {
					return autoSnaps[i].CreationTime < autoSnaps[j].CreationTime
				})
				if len(autoSnaps) > maxKeep {
					toDelete := len(autoSnaps) - maxKeep
					warned := false
					for i := 0; i < toDelete; i++ {
						targetID := autoSnaps[i].ID
						if targetID == "" {
							targetID = autoSnaps[i].Name
						}
						if _, err := be.DeleteSnapshot(vmID, targetID); err != nil {
							if errors.Is(err, compute.ErrSnapshotHasChildren) {
								if !warned {
									logger.Warn("auto_snapshot_retention_blocked", "vm", vmID, "reason", "external chain cannot be trimmed without blockcommit")
									warned = true
								}
							} else {
								logger.Warn("auto_snapshot_delete_failed", "vm", vmID, "snapshot", targetID, "err", err)
							}
						}
					}
				}
			}
		}
		return nil
	}, logger)
	vmScheduler.Start()
	logger.Info("vmsched_ready")

	// Host package-update scheduler: automatic upgrades via cron. The run
	// callback is wired in NewRouter once the Handler exists.
	hostSchedStore := hostsched.NewStore(cfg.DataDir)
	if herr := hostSchedStore.Load(); herr != nil {
		logger.Warn("hostsched_load_failed", "err", herr)
	}
	hostScheduler := hostsched.NewScheduler(hostSchedStore, nil, logger)
	hostScheduler.Start()
	logger.Info("hostsched_ready")

	jail, err := netguard.New(cfg.DataDir, logger)
	if err != nil {
		logger.Warn("jail_init_failed", "err", err)
	}
	// The ban list came from the shared volume; the nft set is node-local,
	// so this node must rebuild it after a failover.
	if err == nil && jail != nil {
		if err := ha.ProtectClusterJail(eventCtx, "/etc/corosync/corosync.conf", jail); err != nil {
			logger.Warn("jail_cluster_sync_failed", "err", err)
		}
		if n := jail.ReapplyBans(); n > 0 {
			logger.Info("jail_bans_restored", "count", n)
		}
		go ha.WatchClusterJail(eventCtx, "/etc/corosync/corosync.conf", jail, func(err error) {
			logger.Warn("jail_cluster_sync_failed", "err", err)
		})
	}
	if notifier != nil {
		jail.SetAlertFunc(func(level, subject, msg string) {
			notifier.Record(level, subject, msg)
		})
	}
	// Background feed of the HA fencing evidence ledger (only probes while
	// modules.cluster_ha is on).
	(&ha.FencingCollector{DataDir: cfg.DataDir, Logger: logger,
		Enabled: func() bool { return settingsStore.GetBool("modules.cluster_ha") }}).Start(eventCtx)

	go jail.Janitor(eventCtx)
	go jail.StartSSHWatcher(eventCtx)

	// S.M.A.R.T. background health watcher
	var smartAlertFn smart.AlertFunc
	if notifier != nil {
		smartAlertFn = func(level, subject, msg string) {
			notifier.Record(level, subject, msg)
		}
	}
	smartWatcher := smart.NewWatcher(24*time.Hour, smartAlertFn, logger)
	smartWatcher.Start(eventCtx)

	// Backup completion → notification channels (success/failure).
	if notifier != nil {
		backupRunner.SetAlertFunc(func(level, subject, msg string) {
			notifier.Record(level, subject, msg)
		})
	}

	if oc, err := oidc.FromEnv(); err != nil {
		logger.Warn("oidc_config_invalid", "err", err)
	} else if oc.Enabled {
		client, err := oidc.New(context.Background(), oc, []byte(cfg.JWTSecret))
		if err != nil {
			logger.Error("oidc_init_failed", "err", err)
		} else {
			api.SetOIDCProvider(client)
		}
	}

	if wp, err := webpush.New(cfg.DataDir); err != nil {
		logger.Warn("webpush_init_failed", "err", err)
	} else {
		api.SetWebPushManager(wp)
		api.SetJobNotifier(wp.NotifyJob)
	}
	api.SetJobsHistoryDir(cfg.DataDir)

	// Repair installs that still carry the issue #14 broken mount/automount
	// units: the templates are only regenerated on disk re-init, so the
	// upgrade itself must rewrite them once at daemon startup.
	if changed, err := api.ReconcileGeneratedMountUnits(context.Background()); err != nil {
		logger.Warn("mount_unit_reconcile_failed", "err", err, "units", changed)
	} else if len(changed) > 0 {
		logger.Info("mount_units_reconciled", "units", changed)
	}

	router := api.NewRouter(cfg, lv, computeBackend, authMgr, globalRateLimiter, loginLimiter, jail, userStore, hub, metrics, hostMetrics, auditLogger, settingsStore, tokensStore, nodesReg, backupStore, backupRunner, notifier, fwStore, fwMgr, vmSchedStore, vmScheduler, workloadStarter, hostSchedStore, hostScheduler, metricHist, alerter, incusMetrics)

	srv := &http.Server{
		Addr:    net.JoinHostPort(cfg.BindAddr, fmt.Sprintf("%d", cfg.Port)),
		Handler: router,
		// ReadHeaderTimeout caps how long the client may take to send
		// the request headers (slowloris protection). 30s is
		// generous for browsers and proxies on a LAN.
		ReadHeaderTimeout: 30 * time.Second,
		// ReadTimeout bounds an ordinary request body; bulk upload handlers
		// extend the deadline per read (see uploadBody).
		ReadTimeout: 60 * time.Second,
		// WriteTimeout is the upper bound for the full request →
		// response cycle. We allow 30 minutes so a 5 GB import
		// (upload + extract + libvirt define) can finish without
		// the server preemptively closing the connection.
		WriteTimeout: 30 * time.Minute,
		// IdleTimeout kills keep-alive sockets that go silent for
		// too long; protects against leaked goroutines on dropped
		// clients.
		IdleTimeout: 120 * time.Second,
	}
	if tlsConfig != nil {
		srv.TLSConfig = tlsConfig
	}

	// Connection-level hardening.
	//
	// net/http logs one line per failed TLS handshake. A client that
	// rejects our certificate and retries without backoff (a browser
	// left open on a self-signed cert does exactly this, at ~80
	// attempts/second) therefore turns an unauthenticated peer into an
	// unbounded log writer — measured at ~2 GB of journal per day, with
	// the process pinned at 25% CPU. Collapse repeats into a periodic
	// summary so the signal survives but the volume does not.
	tlsErrLog := netguard.NewAggregatingWriter(nil, func(msg string, count int, first, last time.Time) {
		logger.Warn("listener_errors_suppressed",
			"sample", msg,
			"suppressed", count,
			"window_s", int(last.Sub(first).Seconds()),
		)
	}, netguard.DefaultFlushInterval)
	defer tlsErrLog.Close()
	srv.ErrorLog = netguard.NewErrorLog(tlsErrLog)

	// Suppressing the log bounds disk use but not CPU: the handshake is
	// already paid for by the time anything is logged. The cooldown
	// refuses a looping peer at accept() time, before any crypto runs,
	// which is what actually reclaims the CPU. A client that trusts the
	// certificate never fails a handshake and so can never be throttled.
	handshakeCooldown := netguard.NewCooldown(netguard.DefaultFailureThreshold, netguard.DefaultCooldown)
	handshakeCooldown.OnTrip = func(ip string, failures int, until time.Time) {
		logger.Warn("tls_handshake_cooldown",
			"peer", ip,
			"failures", failures,
			"until", until.Format(time.RFC3339),
			"hint", "peer is rejecting the server certificate in a retry loop; trust /api/system/cert on that host",
		)
	}
	tlsErrLog.Observer = handshakeCooldown.Observe
	// Drop expired entries so a scan from many distinct source IPs
	// cannot grow the tracking map without bound.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-eventCtx.Done():
				return
			case <-t.C:
				handshakeCooldown.Sweep()
			}
		}
	}()

	go func() {
		logger.Info("server_starting",
			"addr", srv.Addr,
			"data_dir", cfg.DataDir,
			"public_host", cfg.PublicHost,
			"tls_mode", string(tlsMode),
			"per_ip_conn_limit", netguard.DefaultPerIPLimit,
		)

		ln, lerr := net.Listen("tcp", srv.Addr)
		if lerr != nil {
			logger.Error("server_failed", "err", lerr)
			os.Exit(1)
		}
		// Cap simultaneous connections per source IP so one runaway
		// client cannot exhaust file descriptors or crowd out other
		// users. The cap is per IP, not global: a single global limit
		// would let one abusive peer deny service to everyone.
		limited := netguard.NewLimitListener(ln, netguard.DefaultPerIPLimit)
		limited.Cooldown = handshakeCooldown
		// Loopback and trusted reverse proxies carry every user's
		// traffic from a single IP; capping them would make SSE and
		// console streams starve everyone behind the proxy (502s).
		limited.Exempt = perIPLimitExempt(settingsStore)
		limited.OnReject = func(ip string, active int) {
			// Routed through the same aggregator: a peer hitting the
			// cap is by definition looping, so per-event logging here
			// would recreate the amplification we just fixed.
			fmt.Fprintf(tlsErrLog, "conn limit reached for %s: %d active\n", ip, active)
		}

		// Return temporary startup allocations to the OS before serving.
		debug.FreeOSMemory()

		var serveErr error
		if tlsConfig != nil {
			// With TLSConfig.GetCertificate or Certificates set, the
			// certificate is resolved from the config, not from disk,
			// so ServeTLS needs no file arguments.
			serveErr = srv.ServeTLS(limited, "", "")
		} else {
			serveErr = srv.Serve(limited)
		}
		if serveErr != nil && serveErr != http.ErrServerClosed {
			logger.Error("server_failed", "err", serveErr)
			os.Exit(1)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	// SIGHUP is intentionally ignored. The service unit uses it for
	// `systemctl reload`, and the config is loaded once at startup
	// (not re-read), so there is nothing to do. Without this, Go's
	// default behavior would exit on SIGHUP, which combined with
	// Restart=always would make every reload silently restart the
	// process.
	signal.Ignore(syscall.SIGHUP)
	<-quit

	logger.Info("shutting_down")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Stop the background collectors FIRST, and persist what they hold.
	//
	// cancelEvents used to be a bare `defer` at the top of main, so it
	// fired as the process was already exiting: TimeSeriesStore.Run
	// reacted by flushing the whole fleet's metrics, but nothing ever
	// waited for that write to finish. Up to a full minute of history
	// for every VM was lost on every restart and every upgrade.
	cancelEvents()
	metricHist.FlushAndWait()

	// Release the auth Manager's background GC goroutine (token blacklist).
	authMgr.Close()

	// Disconnect SSE clients BEFORE waiting on the server.
	//
	// srv.Shutdown waits for in-flight requests to return, and an SSE
	// stream never returns on its own — /api/events blocks until the
	// client disconnects or its channel closes. With a browser tab open
	// on the UI, every single shutdown therefore burned the full 10s
	// timeout and exited 1, which systemd logged as
	// "webkvm.service: Failed with result 'exit-code'" on every restart
	// and upgrade. Closing the hub ends those handlers immediately, so
	// Shutdown completes in milliseconds and the exit status is clean.
	hub.Close()

	if err := srv.Shutdown(ctx); err != nil {
		logger.Error("forced_shutdown", "err", err)
		os.Exit(1)
	}
	// F-B: the counters are written at most once per second; flush the
	// remaining window so a graceful failover keeps the lockouts.
	if err := loginLimiter.Flush(); err != nil {
		logger.Warn("ratelimit_flush_failed", "err", err)
	}
	logger.Info("server_stopped")
}

// retryLibvirtConnect attempts to establish the libvirt connection in the
// background with exponential backoff (10s → 20s → 40s → 60s cap). Once
// connected it runs EnsureDefaults, stale-import cleanup, and CIFS secret
// loading — the same initialisation the main path performs when the initial
// lv.Open() succeeds. Stops when ctx is cancelled (server shutdown).
func retryLibvirtConnect(ctx context.Context, logger *slog.Logger, lv *libvirt.Connector, cfg *config.Config) {
	backoff := 10 * time.Second
	maxBackoff := 60 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			if err := lv.Open(); err != nil {
				logger.Warn("libvirt_retry_failed", "backoff", backoff.String(), "err", err)
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
				continue
			}
			logger.Info("libvirt_reconnected", "uri", cfg.LibvirtURI)
			lv.EnsureDefaults()

			stats, err := lv.CleanupStaleImports(1 * time.Hour)
			if err != nil {
				logger.Warn("stale_import_cleanup_failed", "err", err)
			} else if stats.TmpFiles > 0 || stats.OvaDirs > 0 {
				logger.Info("janitor_cleanup_done",
					"tmp_files", stats.TmpFiles,
					"ova_dirs", stats.OvaDirs,
					"bytes_freed", stats.BytesFree,
					"mb_freed", stats.BytesFree/1024/1024)
			}
			if err := libvirt.LoadCIFSSecrets(lv); err != nil {
				logger.Warn("cifs_secrets_load_failed", "err", err.Error())
			}
			if err := libvirt.VerifyCIFSSecretsConsistency(ctx, lv); err != nil {
				logger.Warn("cifs_secrets_inconsistent", "err", err.Error())
			}
			if err := libvirt.LoadCHAPSecrets(lv); err != nil {
				logger.Warn("chap_secrets_load_failed", "err", err.Error())
			}
			if err := libvirt.VerifyCHAPSecretsConsistency(ctx, lv); err != nil {
				logger.Warn("chap_secrets_inconsistent", "err", err.Error())
			}
			return
		}
	}
}

// perIPLimitExempt returns the netguard exemption for the per-IP
// connection cap: loopback, WEBKVM_TRUSTED_PROXY_CIDRS (the same env
// list the request/audit logger trusts for X-Forwarded-For) and the
// live server.trusted_cidrs setting.
func perIPLimitExempt(settings interface{ GetList(string) []string }) func(string) bool {
	envCIDRs := parseCIDRList(strings.Split(os.Getenv("WEBKVM_TRUSTED_PROXY_CIDRS"), ","))
	return func(host string) bool {
		ip := net.ParseIP(host)
		if ip == nil {
			return false
		}
		if ip.IsLoopback() {
			return true
		}
		for _, n := range envCIDRs {
			if n.Contains(ip) {
				return true
			}
		}
		if settings != nil {
			for _, n := range parseCIDRList(settings.GetList("server.trusted_cidrs")) {
				if n.Contains(ip) {
					return true
				}
			}
		}
		return false
	}
}

func parseCIDRList(items []string) []*net.IPNet {
	var out []*net.IPNet
	for _, c := range items {
		if _, n, err := net.ParseCIDR(strings.TrimSpace(c)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// effectiveBindAddr refuses a plaintext non-loopback listener unless the
// operator explicitly opted into it. TLS-fronted installs and loopback keep
// the requested address.
func effectiveBindAddr(bind string, tlsEnabled, allowInsecure bool) string {
	if tlsEnabled || allowInsecure || isLoopbackBind(bind) {
		return bind
	}
	return "127.0.0.1"
}

// isLoopbackBind reports whether a listen host is loopback-only. An empty
// host or an unspecified address (0.0.0.0, ::) listens on every interface.
func isLoopbackBind(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
