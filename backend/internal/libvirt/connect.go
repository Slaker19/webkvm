package libvirt

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"libvirt.org/go/libvirt"
	"webkvm/internal/config"
	"webkvm/internal/netfile"
	"webkvm/internal/safego"
)

// ErrDomainNotRunning is returned when an operation (e.g. serial console)
// requires a running domain but the target is shut off. Handlers map it
// to HTTP 409 with a friendly message instead of a raw virError.
var ErrDomainNotRunning = errors.New("the VM is not running")

// ErrNoSerialDevice is returned when the domain has no serial or console
// device at all. Unlike a console that is merely busy or still booting,
// this cannot resolve on its own, so callers must not retry it.
var ErrNoSerialDevice = errors.New("this VM has no serial console device; add one to its hardware to use the text console")

type Connector struct {
	uri         string
	cfg         *config.Config
	conn        *libvirt.Connect
	storageConn *libvirt.Connect // see storage()
	mu          sync.RWMutex
	opening     safego.Group[struct{}]
	purposes    *PoolPurposeStore
	abandoned   bool     // see abandon
	known       sync.Map // uuid -> models.VM, see stalled.go
	disks       sync.Map // uuid -> *sync.RWMutex, see disk_lock.go
	rootNames   sync.Map // path -> rootName, see domain_xml.go
	forcedOff   sync.Map // uuid -> time.Time of the last ForceOffDomain
	starts      sync.Map // uuid -> *atomic.Int32, see startsOf
	ramUsed     sync.Map // uuid -> int64, MB in the last sample of MetricsCollector

	// What pool_down.go keeps.
	askPools safego.Group[[]poolRef]
	askPool  safego.Group[poolRef]
	askSize  safego.Group[int64]
	askUsage safego.Group[int64]
	starting safego.Group[struct{}]
	removing safego.Group[struct{}]
	deleting sync.Map // name -> nil, while DeletePool works
	// stoppedPools has the names of the pools that libvirt stopped by itself.
	stoppedPools sync.Map
	lastPools    atomic.Pointer[poolList]
	poolChanges  atomic.Uint64
	lastUsage    sync.Map // pool -> int64

	// keepAlive makes Open arm libvirt's client keepalive (pooled remote
	// connections) so a silently dead SSH link is noticed in seconds.
	keepAlive bool
}

var (
	eventsOnce sync.Once
	eventsErr  error
)

// ensureEventLoop registers libvirt's default event implementation and
// runs its event loop in a background goroutine. Without this, domain
// event callbacks cannot be registered ("could not initialize domain
// event timer") and the backend falls back to polling forever.
func ensureEventLoop(logger *slog.Logger) {
	eventsOnce.Do(func() {
		if err := libvirt.EventRegisterDefaultImpl(); err != nil {
			eventsErr = err
			logger.Warn("libvirt_event_register_failed", "err", err)
			return
		}
		go func() {
			defer safego.Recover("libvirt_event_loop")
			// libvirt keeps per-thread C state: the event loop MUST own
			// its OS thread forever, otherwise the connection is flagged
			// as lost within seconds.
			runtime.LockOSThread()
			for {
				if err := libvirt.EventRunDefaultImpl(); err != nil {
					logger.Warn("libvirt_event_loop_restart", "err", err)
				}
			}
		}()
		logger.Info("libvirt_event_loop_ready")
	})
}

func NewConnector(uri string, cfg *config.Config) *Connector {
	c := &Connector{uri: uri, cfg: cfg}
	if cfg != nil {
		c.purposes = NewPoolPurposeStore(cfg.DataDir)
	}
	return c
}

// IsConnected reports whether the libvirt connection is currently alive.
// Safe to call from any goroutine.
func (c *Connector) IsConnected() bool { return isAlive(c.Get()) }

func isAlive(conn *libvirt.Connect) bool {
	if conn == nil {
		return false
	}
	alive, err := conn.IsAlive()
	return err == nil && alive
}

// openWait is how long libvirt may take to accept a connection. It does not
// while it starts, and then it may be waiting for the server of a pool.
const openWait = 20 * time.Second

// closeWait is how long to wait for libvirt to say goodbye.
const closeWait = 2 * time.Second

// Open establishes the libvirt connection, in place of the one there is. When
// it takes too long it returns an error and goes on in the background.
func (c *Connector) Open() error {
	return c.replace(c.Get())
}

// replace opens a connection unless old is no longer the current one: somebody
// else has already opened another.
func (c *Connector) replace(old *libvirt.Connect) error {
	_, err := c.opening.Ask("", openWait, func() (struct{}, error) {
		if c.Get() != old {
			return struct{}{}, nil
		}
		return struct{}{}, c.open()
	})
	if errors.Is(err, safego.ErrNoAnswer) {
		return errors.New("libvirt connect: libvirt does not answer")
	}
	return err
}

func (c *Connector) open() error {
	// The event loop must exist BEFORE the first connection so domain
	// event callbacks can register against it. ensureEventLoop is a
	// sync.Once, so re-running this after a later drop is a no-op here.
	ensureEventLoop(slog.Default())

	conn, err := libvirt.NewConnect(c.uri)
	if err != nil {
		return fmt.Errorf("libvirt connect: %w", err)
	}
	if alive, err := conn.IsAlive(); err != nil || !alive {
		if conn != nil {
			conn.Close()
		}
		return fmt.Errorf("libvirt connection not alive: %w", err)
	}
	if c.keepAlive {
		// Needs the default event loop, started by ensureEventLoop above;
		// failure (unsupported by the server) is not fatal.
		if eventsErr == nil {
			if err := conn.SetKeepAlive(5, 3); err != nil {
				slog.Debug("libvirt_keepalive_unavailable", "err", err)
			}
		}
	}
	var storageConn *libvirt.Connect
	if !c.isRemote() {
		if storageConn, err = libvirt.NewConnect(c.uri); err != nil {
			slog.Warn("libvirt_storage_connection_failed", "err", err)
			storageConn = nil
		}
	}
	old, ok := c.swap(conn, storageConn)
	for _, o := range old {
		// Somebody may be in the middle of a call.
		time.AfterFunc(time.Minute, func() { _, _ = o.Close() })
	}
	if !ok {
		return errors.New("libvirt connect: too late")
	}
	return nil
}

// swap puts others in the place of the connections in use, and returns those that
// nobody will use from now on: the new ones, and false, if c is abandoned.
func (c *Connector) swap(conn, storageConn *libvirt.Connect) (old []*libvirt.Connect, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.abandoned && conn != nil {
		return slices.DeleteFunc([]*libvirt.Connect{conn, storageConn}, func(o *libvirt.Connect) bool { return o == nil }), false
	}
	for _, o := range []*libvirt.Connect{c.conn, c.storageConn} {
		if o != nil {
			old = append(old, o)
		}
	}
	c.conn, c.storageConn = conn, storageConn
	return old, true
}

// storage returns the connection to use for pools and volumes. When it is
// blocked by a server that is off, those that ask about VMs do not notice.
func (c *Connector) storage() *libvirt.Connect {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.storageConn != nil {
		return c.storageConn
	}
	return c.conn
}

func (c *Connector) DiskPoolName() string {
	return config.DiskPoolName
}

func (c *Connector) ISOPoolName() string {
	return config.ISOPoolName
}

// abandon is Close after an Open that failed. It may be still waiting for
// libvirt, and nobody would close the connection that it gets.
func (c *Connector) abandon() {
	c.mu.Lock()
	c.abandoned = true
	c.mu.Unlock()
	c.Close()
}

func (c *Connector) Close() {
	done := make(chan struct{})
	go func() {
		defer close(done)
		old, _ := c.swap(nil, nil)
		for _, o := range old {
			_, _ = o.Close()
		}
	}()
	select {
	case <-done:
	case <-time.After(closeWait): // calls that wait for a server that is off
	}
}

func (c *Connector) Get() *libvirt.Connect {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.conn
}

// EnsureConnected re-establishes the libvirt connection if needed.
// Exported alias for the private ensureConnected used by callers in
// other packages (api, events) that need to touch the connection but
// not hold the lock.
func (c *Connector) EnsureConnected() error {
	return c.ensureConnected()
}

func (c *Connector) EnsureDefaults() {
	if err := c.ensureConnected(); err != nil {
		// libvirtd is unreachable at boot. The default pools
		// (webkvm-disks, ISOS) won't be created this time around;
		// the next start (or a manual libvirtd restart) will retry.
		// Log a warning so the operator doesn't spend an hour
		// hunting a "missing pool" bug that's really a libvirtd
		// connectivity issue.
		slog.Warn("ensure_defaults_skipped_libvirt_unreachable",
			"err", err.Error())
		return
	}

	if c.cfg == nil {
		slog.Warn("no_config_skipping_default_pools")
		return
	}

	if c.purposes != nil {
		if err := c.purposes.Load(); err != nil {
			slog.Warn("pool_purposes_load_failed", "err", err)
		}
	}

	if err := os.MkdirAll(c.cfg.DataDir, 0755); err != nil {
		slog.Warn("data_dir_create_failed", "path", c.cfg.DataDir, "err", err)
		return
	}
	if err := os.MkdirAll(c.cfg.PoolsDir(), 0755); err != nil {
		slog.Warn("pools_dir_create_failed", "path", c.cfg.PoolsDir(), "err", err)
		return
	}

	// v2.4: no libvirt virtual networks are created or managed — KVM
	// attaches to real OS-level Linux bridges (vmbr0, vmbr1, …) with
	// <interface type='bridge'>, so there is no "default"/"webkvm-bridge"
	// libvirt network to ensure.

	// Before ensureAppPool: otherwise the new ISO pool is created empty
	// beside the legacy one and the operator ends up with two ISO
	// libraries, their media in the wrong one.
	c.migrateLegacyISOPool()

	c.ensureAppPool(config.DiskPoolName, c.cfg.DiskPoolPath())
	c.ensureAppPool(config.ISOPoolName, c.cfg.ISOPoolPath())
	c.setDefaultPoolPurposes()
	c.WarnUnreadableDisks()
}

func (c *Connector) setDefaultPoolPurposes() {
	if c.purposes == nil {
		return
	}
	if c.purposes.Get(config.DiskPoolName) == "" {
		if err := c.purposes.Set(config.DiskPoolName, PoolPurposeDisk); err != nil {
			slog.Warn("pool_purpose_save_failed", "pool", config.DiskPoolName, "err", err)
		}
	}
	if c.purposes.Get(config.ISOPoolName) == "" {
		if err := c.purposes.Set(config.ISOPoolName, PoolPurposeISO); err != nil {
			slog.Warn("pool_purpose_save_failed", "pool", config.ISOPoolName, "err", err)
		}
	}
}

func (c *Connector) ensureAppPool(name, path string) {
	if err := os.MkdirAll(path, 0755); err != nil {
		slog.Warn("pool_dir_create_failed", "path", path, "err", err)
		return
	}

	cleanPath := filepath.Clean(path)

	ref, err := c.poolNow(name)
	if isNoPool(err) {
		c.defineAndStartAppPool(name, cleanPath)
		return
	}
	if err != nil {
		slog.Warn("pool_lookup_failed", "pool", name, "err", err)
		return
	}
	// If the pool already exists but points to a different path (e.g. after
	// changing DATA_DIR), undefine it and recreate it at the new location.
	moved := ref.path != "" && filepath.Clean(ref.path) != cleanPath
	// A running pool whose directory still exists belongs to the
	// instance serving it. Repointing it from here would move another
	// instance's storage to this DATA_DIR: a rollback run did exactly
	// that and left the live host's pools on a deleted directory.
	if moved && poolPathConflict(ref.active, pathExists(ref.path)) {
		slog.Warn("pool_path_conflict",
			"pool", name, "running_path", ref.path, "configured_path", cleanPath,
			"hint", "another WebKVM instance owns this pool; destroy the pool before changing DATA_DIR")
		return
	}
	if !moved && ref.active {
		return
	}
	pool, err := c.pool(name)
	if err != nil {
		slog.Warn("pool_lookup_failed", "pool", name, "err", err)
		return
	}
	defer pool.Free()
	defer c.poolsChanged()
	if !moved {
		if err := pool.Create(0); err != nil {
			slog.Warn("pool_start_failed", "pool", name, "err", err)
			return
		}
		slog.Info("pool_started", "pool", name)
		return
	}
	slog.Info("pool_path_changed_recreating", "pool", name, "old_path", ref.path, "new_path", cleanPath)
	if ref.active {
		if err := pool.Destroy(); err != nil {
			slog.Warn("pool_stop_failed", "pool", name, "err", err)
			return
		}
	}
	if err := pool.Undefine(); err != nil {
		slog.Warn("pool_undefine_failed", "pool", name, "err", err)
		return
	}
	c.defineAndStartAppPool(name, cleanPath)
}

// poolPathConflict reports whether a pool belongs to another instance: it is
// running and its directory still exists on disk.
func poolPathConflict(running, pathExists bool) bool {
	return running && pathExists
}

// pathExists also says yes when it cannot be known: the server of the path is off.
func pathExists(path string) bool {
	_, err := statPath(path, poolWait)
	return err == nil || !netfile.Answered(err)
}

func (c *Connector) defineAndStartAppPool(name, cleanPath string) {
	xmlStr := fmt.Sprintf(`<pool type='dir'>
  <name>%s</name>
  <target>
    <path>%s</path>
    <permissions>
      <mode>0755</mode>
    </permissions>
  </target>
</pool>`, xmlEscape(name), xmlEscape(cleanPath))
	conn := c.storage()
	if conn == nil {
		return
	}
	defer c.poolsChanged()
	p, err := conn.StoragePoolDefineXML(xmlStr, 0)
	if err != nil {
		slog.Warn("pool_define_failed", "pool", name, "err", err)
		return
	}
	defer p.Free()
	if err := p.Build(0); err != nil {
		slog.Warn("pool_build_failed", "pool", name, "err", err)
		return
	}
	if err := p.SetAutostart(true); err != nil {
		slog.Warn("pool_autostart_failed", "pool", name, "err", err)
	}
	if err := p.Create(0); err != nil {
		slog.Warn("pool_start_failed", "pool", name, "err", err)
		return
	}
	slog.Info("pool_created", "pool", name, "path", cleanPath)
	if c.purposes != nil && c.purposes.Get(name) == "" {
		purpose := InferPoolPurpose(name)
		if err := c.purposes.Set(name, purpose); err != nil {
			slog.Warn("pool_purpose_save_failed", "pool", name, "err", err)
		}
	}
}

// ensureConnected reports whether the connection is usable, reconnecting
// first if it isn't. Before this, a connection that dropped *after* a
// successful initial connect (libvirtd restarted/crashed, a remote URI's
// network blipped, ...) was permanent: nothing ever called Open() again
// outside of server startup, so every request failed with "libvirt
// connection lost" until the whole webkvm process was restarted. Now
// any call site that already invokes ensureConnected/EnsureConnected
// (i.e. nearly every VM/pool/network handler) doubles as a retry point.
func (c *Connector) ensureConnected() error {
	conn := c.Get()
	if isAlive(conn) && isAlive(c.storage()) {
		return nil
	}

	if err := c.replace(conn); err != nil {
		return fmt.Errorf("libvirt connection lost: %w", err)
	}
	slog.Info("libvirt_reconnected")
	return nil
}
