// Package backupstore is the v2 backup system: a registry of
// targets (local dir / NFS / SMB / S3-like) and a registry of
// schedules (cron expressions) that fire jobs against a target.
//
// The original backup feature (Phase 1.3) was a single hardcoded
// SMB mount and a single on-demand "Backup now" button. Backup
// v2 replaces that with a configurable multi-target, scheduled,
// retainable, restorable system. The Phase 1.3 endpoints remain
// for backward compatibility but now use a "default" target
// (auto-created from BACKUP_DEFAULT_TARGET setting or
// /mnt/webkvm-backup if nothing is set).
package backupstore

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/robfig/cron/v3"

	"webkvm/internal/backupcrypt"
	"webkvm/internal/diskstate"
)

// TargetType categorizes a backup destination.
type TargetType string

const (
	TargetLocal TargetType = "local" // a local directory
	TargetNFS   TargetType = "nfs"   // NFS mount, path is the local mountpoint
	TargetSMB   TargetType = "smb"   // SMB/CIFS mount, path is the local mountpoint
	TargetSFTP  TargetType = "sftp"  // remote SFTP upload; host/username + secrets
	// TargetS3 is any S3-compatible object store (AWS S3, MinIO, Cloudflare
	// R2, Backblaze B2). Bucket is required; Endpoint selects a compatible
	// store (empty = AWS). Path is the object-key prefix ("directory").
	TargetS3  TargetType = "s3"
	TargetPBS TargetType = "pbs"
)

// TargetOptions carries the connection details for remote targets
// (SFTP and S3). Passwords/keys never live here — they are stored in
// the Store's secrets file keyed by target ID. The API request model
// maps onto this before calling the store.
type TargetOptions struct {
	VolumeUUID    *string
	Repository    string
	Namespace     string
	Fingerprint   string
	AuthID        string
	BackupID      string
	EncryptionKey string
	// ClearEncryption stops encrypting new archives; the passphrase stays
	// available to open the existing ones.
	ClearEncryption bool
	Host            string
	Port            int
	Username        string
	Password        string // stored in the secrets file, never serialized
	SSHKeyPath      string // optional absolute path to an SSH private key on the host
	ClearSecret     bool   // when true, removes the stored secret (explicit clear)
	// SourceDir, for TargetNFS/TargetSMB, is the REMOTE export path
	// (NFS) or share name (SMB) on Host — Path stays the local
	// mountpoint. When Host is set for these types, WebKVM mounts the
	// share itself (see net_mount.go) rather than assuming the
	// operator already mounted it via fstab/systemd.
	SourceDir string
	// S3 (TargetS3).
	Bucket    string // required for s3 targets
	Region    string // required when Endpoint is empty (native AWS)
	Endpoint  string // S3-compatible endpoint (MinIO/R2/B2); empty = AWS
	AccessKey string // stored in the secrets file, never serialized
	SecretKey string // stored in the secrets file, never serialized
	// KnownHosts is the strict SFTP host-key allowlist (V13-BCK-05):
	// bare "SHA256:..." fingerprints or full "ssh-ed25519 SHA256:..."
	// lines, as pasted from ssh-keyscan or a dial error. Empty list =
	// refuse every connection (no blind trust-on-first-use).
	KnownHosts *[]string
	// VMTags (V13-D-01) is the tag allowlist for VMFilter=="tags".
	VMTags []string
	// VerifyOnWrite (V13-BCK-04): when true, the runner re-reads the
	// uploaded primary archive (streamed, never in RAM) and compares
	// its sha256 against the local copy; a mismatch fails the job and
	// purges the corrupt remote file. Pointer: nil = don't change on
	// update, non-nil = set explicitly (false is a real value).
	VerifyOnWrite *bool
	// Retention sets the automatic cleanup policy. Zero value (both
	// fields 0) means "keep everything" (manual cleanup).
	Retention RetentionPolicy
	// Compression ("zstd"/"gzip") and ZstdLevel (1..22, 0 = default)
	// select the archive codec for KVM VM data archives.
	Compression string
	ZstdLevel   int
}

// Compression codecs supported for VM data archives.
const (
	CompressionZstd = "zstd"
	CompressionGzip = "gzip"
)

// normalizeCompression maps free-form input to a supported codec,
// defaulting to zstd.
func normalizeCompression(c string) string {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case CompressionGzip:
		return CompressionGzip
	default:
		return CompressionZstd
	}
}

// normalizeZstdLevel clamps the codec level to the valid zstd range.
// 0 means "codec default".
func normalizeZstdLevel(n int) int {
	if n < 0 {
		return 0
	}
	if n > 22 {
		return 22
	}
	return n
}

// archiveExt returns the filename extension for a compression choice.
func archiveExt(compression string) string {
	if normalizeCompression(compression) == CompressionGzip {
		return ".tar.gz"
	}
	return ".tar.zst"
}

// TargetSecret is the credential material for a remote target,
// persisted separately from targets.json (0600) so the password/keys
// are never written into the config backup tar. The whole struct is
// serialized ONLY to the secrets file; Target.Secret is json:"-" so it
// never reaches the API responses, memory dumps or request logs.
type TargetSecret struct {
	Password      string `json:"password,omitempty"`
	EncryptionKey string `json:"encryption_key,omitempty"`
	SSHKeyPath    string `json:"ssh_key_path,omitempty"`
	// S3 credential material.
	AccessKey string `json:"access_key,omitempty"`
	SecretKey string `json:"secret_key,omitempty"`
	// PreviousKeys are the passphrases this target used before, newest
	// first: archives written with them must stay restorable.
	PreviousKeys []string `json:"previous_encryption_keys,omitempty"`
}

func (s TargetSecret) empty() bool {
	return s.Password == "" && s.EncryptionKey == "" && s.SSHKeyPath == "" &&
		s.AccessKey == "" && s.SecretKey == "" && len(s.PreviousKeys) == 0
}

// withEncryption carries the passphrases of prev over to s and applies the
// requested change. For PBS, which encrypts by itself, they are key files.
func (s TargetSecret) withEncryption(prev TargetSecret, passphrase string, clear bool) TargetSecret {
	s.EncryptionKey, s.PreviousKeys = prev.EncryptionKey, prev.PreviousKeys
	next := firstNonEmpty(passphrase, prev.EncryptionKey)
	if clear {
		next = ""
	}
	if next != prev.EncryptionKey {
		s.EncryptionKey = next
		old := make([]string, 0, len(prev.PreviousKeys)+1)
		for _, k := range append([]string{prev.EncryptionKey}, prev.PreviousKeys...) {
			if k != "" && k != next {
				old = append(old, k)
			}
		}
		s.PreviousKeys = old
	}
	return s
}

func validatePassphrase(t TargetType, passphrase string) error {
	if t != TargetPBS && passphrase != "" && len(passphrase) < backupcrypt.MinPassphrase {
		return fmt.Errorf("the encryption passphrase needs at least %d characters", backupcrypt.MinPassphrase)
	}
	return nil
}

// Target describes one backup destination.
type Target struct {
	VolumeUUID  string     `json:"volume_uuid,omitempty"`
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Type        TargetType `json:"type"`
	Repository  string     `json:"repository,omitempty"`
	Namespace   string     `json:"namespace,omitempty"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	AuthID      string     `json:"auth_id,omitempty"`
	BackupID    string     `json:"backup_id,omitempty"`
	// Path is the local directory under which backups are written.
	// For NFS/SMB the operator is expected to have the mount set
	// up in /etc/fstab (e.g. via the storage netfs pool); the
	// scheduler writes to this path and lets the kernel's mount
	// do the work. For SFTP it is the remote directory. For S3 it is the
	// object-key prefix (optional; empty = bucket root).
	Path string `json:"path"`
	// Host/Port/Username are meaningful for TargetSFTP, and Host/Username
	// (no Port) for TargetNFS/TargetSMB when WebKVM mounts the share
	// itself (see net_mount.go) rather than assuming a pre-existing
	// fstab/systemd mount.
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
	// SourceDir, for TargetNFS/TargetSMB with Host set, is the remote
	// export path (NFS) or share name (SMB) that got mounted at Path.
	SourceDir string `json:"source_dir,omitempty"`
	// Bucket/Region/Endpoint are only meaningful for TargetS3.
	// Region is required for native AWS (Endpoint empty); compatible
	// stores (MinIO/R2/B2) may set Endpoint and leave Region empty.
	Bucket   string `json:"bucket,omitempty"`
	Region   string `json:"region,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	// Secret holds the credentials for remote targets. It is
	// populated from the Store's secrets file and is never
	// serialized to the API (json:"-").
	Secret TargetSecret `json:"-"`
	// Encrypted tells the API whether new archives are encrypted. Computed
	// from Secret on every read.
	Encrypted bool `json:"encrypted,omitempty"`
	// KnownHosts is the strict SFTP host-key allowlist (V13-BCK-05).
	// When empty, every SFTP connection to this target is refused and
	// the dial error surfaces the presented fingerprint so the operator
	// can copy it here to authorize the host explicitly. Not a secret —
	// it travels in targets.json (and thus the config backup tar).
	KnownHosts []string `json:"known_hosts,omitempty"`
	// VerifyOnWrite (V13-BCK-04): per-target toggle to re-read the
	// uploaded archive and verify its checksum after a successful
	// upload, failing the job and purging the corrupt remote file on
	// mismatch.
	VerifyOnWrite bool `json:"verify_on_write,omitempty"`
	// VMFilter selects which VMs are included in the backup.
	//   "all"     → back up every VM on the host (default).
	//   "include" → back up only the VMs in VMIDs.
	//   "exclude" → back up every VM except the ones in VMIDs.
	//   "tags"    → back up every VM carrying one of VMTags (V13-D-01).
	// Empty string is treated as "all" for backward compatibility
	// with targets written before this field existed.
	VMFilter string `json:"vm_filter"`
	// VMIDs is the list referenced by VMFilter. Ignored when
	// VMFilter is "all", "tags" or empty.
	VMIDs []string `json:"vm_ids,omitempty"`
	// VMTags (V13-D-01) is the tag allowlist referenced by
	// VMFilter=="tags". A VM whose metadata carries any of these tags
	// is included in the run. This turns tags into real backup policy
	// ("any VM tagged prod goes to this S3 target").
	VMTags []string `json:"vm_tags,omitempty"`
	// Enabled lets the operator pause a target without removing
	// it. Disabled targets still appear in the UI but neither
	// manual backups nor scheduled runs touch them.
	Enabled bool `json:"enabled"`
	// Retention controls automatic cleanup of old runs after a
	// successful backup. Both fields are optional:
	//   - KeepLast: keep only the N most recent runs (0 = unlimited).
	//   - KeepDays: keep runs newer than N days (0 = unlimited).
	// When both are set, a run is kept if it satisfies either rule.
	// Disabled (both zero) keeps everything (manual cleanup only),
	// which is the current default.
	Retention RetentionPolicy `json:"retention,omitempty"`
	// Compression selects the archive codec for KVM VM data archives:
	// "zstd" (default) or "gzip". Incus containers always export as
	// tar.gz natively and ignore this. ZstdLevel (1..22, 0 = codec
	// default) only applies when Compression is "zstd".
	Compression string    `json:"compression,omitempty"`
	ZstdLevel   int       `json:"zstd_level,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// RetentionPolicy controls automatic cleanup of old backup runs
// (V13-BCK-03). All time bucketing is done in UTC consistently.
type RetentionPolicy struct {
	// KeepLast keeps the N most recent runs (0 = unlimited).
	KeepLast int `json:"keep_last,omitempty"`
	// KeepDays keeps runs newer than N days (0 = unlimited).
	KeepDays int `json:"keep_days,omitempty"`
	// KeepDaily keeps the newest N runs within each UTC day.
	KeepDaily int `json:"keep_daily,omitempty"`
	// KeepWeekly keeps the newest N runs within each UTC ISO week.
	KeepWeekly int `json:"keep_weekly,omitempty"`
	// KeepMonthly keeps the newest N runs within each UTC calendar month.
	KeepMonthly int `json:"keep_monthly,omitempty"`
}

// Enabled reports whether any retention rule is configured.
func (r RetentionPolicy) Enabled() bool {
	return r.KeepLast > 0 || r.KeepDays > 0 ||
		r.KeepDaily > 0 || r.KeepWeekly > 0 || r.KeepMonthly > 0
}

// Schedule fires a backup against a target on a cron expression.
type Schedule struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Cron     string `json:"cron"` // standard 5-field cron
	TargetID string `json:"target_id"`
	Mode     string `json:"mode,omitempty"` // "full" (default) or "incremental"
	Enabled  bool   `json:"enabled"`
	// Verify restores every successful run of this schedule and boots it once,
	// so "the backup is correct" also means "the machine comes up".
	Verify     bool      `json:"verify,omitempty"`
	LastRunAt  time.Time `json:"last_run_at,omitempty"`
	LastStatus string    `json:"last_status,omitempty"` // success | error
	LastError  string    `json:"last_error,omitempty"`
	NextRunAt  time.Time `json:"next_run_at,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Job records a single backup execution.
type Job struct {
	ID           string    `json:"id"`
	ScheduleID   string    `json:"schedule_id,omitempty"` // empty for manual
	TargetID     string    `json:"target_id"`
	Mode         string    `json:"mode,omitempty"` // "full" or "incremental"
	CheckpointID string    `json:"checkpoint_id,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	EndedAt      time.Time `json:"ended_at,omitempty"`
	// Filename is the primary archive for this run. In Phase II
	// it points at the config tar (the one file that always
	// exists). Kept as a string (singular) for backward compat
	// with the Jobs tab UI that already renders "filename".
	Filename string `json:"filename,omitempty"`
	// Size is the total bytes written across all files in
	// this run, not just the primary one. The UI's "size"
	// column sums the per-file sizes; the Job-level value is
	// for the audit log and for ad-hoc operators.
	Size int64 `json:"size,omitempty"`
	// Filenames lists every archive written by this run. For
	// Phase II this is at least one entry (the config tar)
	// plus one per in-scope VM. The Files field carries the
	// per-file kind/size/vm_id detail.
	Filenames []string  `json:"filenames,omitempty"`
	Files     []JobFile `json:"files,omitempty"`
	Status    string    `json:"status"` // running | success | error
	// Refine error without breaking clients that poll for success or error.
	Outcome string `json:"outcome,omitempty"` // partial | cancelled
	Error   string `json:"error,omitempty"`
	// Progress 0-100 and a human-readable Message are updated
	// while the job runs so the UI can render a live progress bar.
	Progress int    `json:"progress,omitempty"`
	Message  string `json:"message,omitempty"`
	// Notes are facts about the run that hold after it ends, such as what a
	// successful backup does not include. The UI translates Code.
	Notes []JobNote `json:"notes,omitempty"`
	// Stage is a stable phase code (preparing, compress_vm, config,
	// uploading, restore_copying, done, failed...) the UI translates
	// into the active locale instead of showing backend text. StageVars
	// carries the interpolation values (VM name, counters, path).
	Stage     string         `json:"stage,omitempty"`
	StageVars map[string]any `json:"stage_vars,omitempty"`
	// VMID / VMName carry the result of a restore-as-VM job so the
	// UI can navigate to the freshly imported VM on completion.
	VMID   string `json:"vm_id,omitempty"`
	VMName string `json:"vm_name,omitempty"`
	// Destination is where a bulk restore (run / config / files)
	// extracted the archives to, e.g. dataDir/restore-<ts>. Shown
	// in the notification when the job completes.
	Destination string `json:"destination,omitempty"`
	// ScopeVMID is set on an ad-hoc single-VM run (RunOnceForVM, the
	// per-VM "Backup now"). Retention groups such runs per VM and never
	// counts them against the target's fleet-wide runs, so backing up
	// one VM can never prune another VM's backups.
	ScopeVMID string `json:"scope_vm_id,omitempty"`
	RunSuffix string `json:"run_suffix,omitempty"`
}

// JobFile is one archive in a multi-file backup run. The Kind
// tells the restore UI which kind of archive this is: "config"
// for the app-state tar, "vm" for a per-VM WebKVM archive.
type JobFile struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	Kind     string `json:"kind"`            // "config" | "vm"
	VMID     string `json:"vm_id,omitempty"` // empty for Kind=="config"
}

// Store is the on-disk + in-memory registry for targets, schedules, and jobs.
type Store struct {
	mu        sync.RWMutex
	targetIO  sync.Map   // target ID -> *sync.Mutex, serializes writes, restores and pruning
	targetUse sync.Map   // target ID -> *sync.RWMutex, held while anything uses the target
	mountMu   sync.Mutex // one share is mounted or unmounted at a time
	runUseMu  sync.Mutex
	runUse    map[string]int // target ID/run suffix -> how many read it, or -1 while it is deleted
	dataDir   string
	targets   map[string]*Target
	schedules map[string]*Schedule
	jobs      map[string]*Job
	runScopes map[string]map[string]string // target ID -> run suffix -> VM ID (empty for fleet)
	secrets   map[string]TargetSecret
	// verified maps "<targetID>/<filename>" to the most recent
	// sha256 verification outcome (V13-BCK-04), persisted to
	// verified.json. Own mutex: RecordVerification is called from
	// background verify goroutines and must not contend with the
	// target/schedule/job mutex.
	verifiedMu sync.RWMutex
	verified   map[string]verifiedInfo
}

func (s *Store) RemoveBackupRun(tgt Target, suffix string) (int, error) {
	unlock, err := s.TryLockTarget(tgt.ID)
	if err != nil {
		return 0, err
	}
	defer unlock()
	if err := s.checkBackupRunUnused(tgt, suffix); err != nil {
		return 0, err
	}
	done, err := s.claimRun(tgt.ID, suffix)
	if err != nil {
		return 0, err
	}
	defer done()
	removed, err := DeleteBackupRun(tgt, suffix)
	if err == nil && removed > 0 {
		err = s.forgetRunScopes(tgt.ID, []string{suffix})
	}
	return removed, err
}

func (s *Store) RemoveBackupFile(tgt Target, filename string) error {
	unlock, err := s.TryLockTarget(tgt.ID)
	if err != nil {
		return err
	}
	defer unlock()
	if suffix := runSuffixFromFilename(filename); suffix != "" {
		if err := s.checkBackupRunUnused(tgt, suffix); err != nil {
			return err
		}
		done, err := s.claimRun(tgt.ID, suffix)
		if err != nil {
			return err
		}
		defer done()
	}
	return DeleteBackupFile(tgt, filename)
}

func (s *Store) checkBackupRunUnused(tgt Target, suffix string) error {
	chains, err := s.backupChainRuns(NewChainStore(s.dataDir, tgt.ID))
	if err != nil {
		return fmt.Errorf("cannot verify backup chain dependencies: %w", err)
	}
	for _, runs := range chains {
		if runs[suffix] {
			return fmt.Errorf("backup run %s belongs to an incremental chain", suffix)
		}
	}
	return nil
}

// File is the on-disk shape. The store is split into three files so
// we don't have to rewrite the job log on every target mutation.
type fileTargets struct {
	Version int       `json:"version"`
	Targets []*Target `json:"targets"`
}
type fileSchedules struct {
	Version   int         `json:"version"`
	Schedules []*Schedule `json:"schedules"`
}
type fileJobs struct {
	Version int    `json:"version"`
	Jobs    []*Job `json:"jobs"`
}

// New loads (or creates) the backup store at {dataDir}/backup/.
// Creates a "default" local target at {dataDir}/backups/ if missing.
func New(dataDir string) (*Store, error) {
	dir := filepath.Join(dataDir, "backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		dataDir:   dir,
		targets:   map[string]*Target{},
		schedules: map[string]*Schedule{},
		jobs:      map[string]*Job{},
		secrets:   map[string]TargetSecret{},
		verified:  map[string]verifiedInfo{},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	if err := s.loadRunScopes(); err != nil {
		return nil, err
	}
	sweepStuckJobs(s)
	s.ensureDefault()
	if err := s.loadSecrets(); err != nil {
		return nil, err
	}
	if err := s.loadVerified(); err != nil {
		return nil, err
	}
	if err := s.saveTargets(); err != nil {
		return nil, err
	}
	if err := s.saveSchedules(); err != nil {
		return nil, err
	}
	return s, nil
}

// sweepStuckJobs marks every job left in "running" state on disk
// as errored. The runner records the job as "running" before
// kicking off tar and updates it to "success" / "error" once the
// command returns. A process crash, OOM kill, or `kill -9` between
// those two updates leaves the job stuck — and the UI shows it as
// "Running" forever. We sweep those on every New() so the next
// restart recovers automatically.
//
// A defensive sub-case is also swept: a job with status="running"
// AND a non-zero EndedAt is contradictory (EndedAt is set on
// terminal status only). The previous code `continue`d on this
// case, leaving the contradictory record in place forever — a
// silent failure. We now treat it as stuck and normalise it.
func sweepStuckJobs(s *Store) {
	var swept int
	for id, j := range s.jobs {
		if j.Status != "running" {
			continue
		}
		j.Status = "error"
		if j.EndedAt.IsZero() {
			j.EndedAt = time.Now().UTC()
		}
		if j.Error == "" {
			j.Error = "aborted_by_restart: job was running when the backend stopped"
		}
		s.jobs[id] = j
		swept++
	}
	if swept == 0 {
		return
	}
	if err := s.saveJobs(); err != nil {
		// In-memory state is already fixed; the next restart
		// will retry the sweep. Log so the operator knows
		// disk and memory are out of sync.
		slog.Default().Warn("backup_sweep_persist_failed", "err", err, "swept", swept)
	}
}

func (s *Store) load() error {
	for name, ptr := range map[string]any{
		"targets.json":   &fileTargets{},
		"schedules.json": &fileSchedules{},
		"jobs.json":      &fileJobs{},
	} {
		path := filepath.Join(s.dataDir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, ptr); err != nil {
			err = fmt.Errorf("parse %s: %w", path, err)
			if name != "jobs.json" {
				return err
			}
			// Only the history. The panel starts without it rather than not at all.
			aside := fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
			if rerr := os.Rename(path, aside); rerr != nil {
				return errors.Join(err, rerr)
			}
			slog.Default().Error("backup_history_unreadable", "err", err, "kept_as", aside)
			continue
		}
		switch v := ptr.(type) {
		case *fileTargets:
			for _, t := range v.Targets {
				if t.Type == TargetPBS {
					if err := validatePBS(t); err != nil {
						return fmt.Errorf("invalid PBS target: %w", err)
					}
				}
				s.targets[t.ID] = t
			}
		case *fileSchedules:
			for _, sc := range v.Schedules {
				s.schedules[sc.ID] = sc
			}
		case *fileJobs:
			for _, j := range v.Jobs {
				s.jobs[j.ID] = j
			}
		}
	}
	for _, sc := range s.schedules {
		if t := s.targets[sc.TargetID]; t != nil && t.Type == TargetPBS && sc.Mode == "incremental" {
			return fmt.Errorf("%w: incremental mode is not supported", ErrInvalidPBS)
		}
	}
	return nil
}

var pbsBackupID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var pbsFingerprint = regexp.MustCompile(`^(?:[0-9a-fA-F]{64}|[0-9a-fA-F]{2}(?::[0-9a-fA-F]{2}){31})$`)
var ErrInvalidPBS = errors.New("invalid PBS configuration")

func validatePBS(t *Target) error {
	if t.Repository == "" || strings.IndexFunc(t.Repository, unicode.IsSpace) >= 0 {
		return fmt.Errorf("%w: repository is required and must not contain whitespace", ErrInvalidPBS)
	}
	if t.BackupID == "" {
		t.BackupID = "webkvm"
	}
	if !pbsBackupID.MatchString(t.BackupID) {
		return fmt.Errorf("%w: invalid backup ID", ErrInvalidPBS)
	}
	if t.Fingerprint != "" && !pbsFingerprint.MatchString(t.Fingerprint) {
		return fmt.Errorf("%w: invalid fingerprint", ErrInvalidPBS)
	}
	return nil
}

func (s *Store) ensureDefault() {
	for _, t := range s.targets {
		if t.Name == "default" {
			return
		}
	}
	// Auto-create a local default at {dataDir}/default/. This is
	// the same path the Phase 1.3 /mnt/webkvm-backup used to write
	// to, so existing manual backups remain visible in the UI.
	defaultPath := filepath.Join(s.dataDir, "default")
	_ = os.MkdirAll(defaultPath, 0o755)
	s.targets["default"] = &Target{
		ID:        "default",
		Name:      "default",
		Type:      TargetLocal,
		Path:      defaultPath,
		Enabled:   true,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
}

func (s *Store) saveTargets() error {
	list := make([]*Target, 0, len(s.targets))
	for _, t := range s.targets {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return saveJSON(filepath.Join(s.dataDir, "targets.json"), fileTargets{Version: 1, Targets: list})
}

func (s *Store) saveSchedules() error {
	list := make([]*Schedule, 0, len(s.schedules))
	for _, sc := range s.schedules {
		list = append(list, sc)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	return saveJSON(filepath.Join(s.dataDir, "schedules.json"), fileSchedules{Version: 1, Schedules: list})
}

func (s *Store) saveJobs() error {
	// Cap the jobs log at 200 entries (newest first) to keep the
	// file bounded. The user can look at backups.json on disk for
	// the full history.
	all := make([]*Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		all = append(all, j)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].StartedAt.After(all[j].StartedAt) })
	if len(all) > 200 {
		all = all[:200]
	}
	return saveJSON(filepath.Join(s.dataDir, "jobs.json"), fileJobs{Version: 1, Jobs: all})
}

func saveJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, data)
}

// replaceFile puts data in the place of a file. After a power cut there is the old
// one or the new one, never an empty one.
func replaceFile(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// --- Remote-target secrets ---

// secretsPath is the on-disk credentials file for remote backup
// targets. Kept separate from targets.json (which is included in
// the config backup tar) so passwords never end up inside a
// backup archive. Mode 0600.
func (s *Store) secretsPath() string {
	return filepath.Join(s.dataDir, "sftp-secrets.json")
}

func (s *Store) loadSecrets() error {
	data, err := os.ReadFile(s.secretsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file struct {
		Version int                     `json:"version"`
		Secrets map[string]TargetSecret `json:"secrets"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("parse sftp-secrets.json: %w", err)
	}
	for id, sec := range file.Secrets {
		s.secrets[id] = sec
	}
	return nil
}

func (s *Store) saveSecrets() error {
	return saveJSON(s.secretsPath(), struct {
		Version int                     `json:"version"`
		Secrets map[string]TargetSecret `json:"secrets"`
	}{Version: 1, Secrets: s.secrets})
}

// SetTargetSecret stores (or clears) the credentials for a remote
// target. An empty TargetSecret removes the entry.
func (s *Store) SetTargetSecret(id string, sec TargetSecret) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sec.Password == "" && sec.SSHKeyPath == "" {
		delete(s.secrets, id)
	} else {
		s.secrets[id] = sec
	}
	return s.saveSecrets()
}

// firstNonEmpty returns a when non-empty, otherwise b. Used by
// UpdateTarget's credential merge so a blank incoming field
// preserves the stored secret (V13-BCK-06).
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// --- Verification records (V13-BCK-04) ---
//
// Every sha256 verification (on-write and on-demand) records its
// outcome here, persisted to {dataDir}/backup/verified.json so
// LastVerified survives restarts and shows up in the Files tab.

// verifiedInfo is one archive's most recent verification outcome.
type verifiedInfo struct {
	At     time.Time `json:"at,omitempty"`
	Sha256 string    `json:"sha256,omitempty"`
	Ok     bool      `json:"ok"`
	Error  string    `json:"error,omitempty"`
}

func (s *Store) verifiedKey(targetID, filename string) string {
	return targetID + "/" + filename
}

func (s *Store) verifiedPath() string {
	return filepath.Join(s.dataDir, "verified.json")
}

func (s *Store) loadVerified() error {
	data, err := os.ReadFile(s.verifiedPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var file struct {
		Version int `json:"version"`
		// map serializes as {"id/filename": {at, sha256, ok, error}}
		Verified map[string]verifiedInfo `json:"verified"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return fmt.Errorf("parse verified.json: %w", err)
	}
	s.verifiedMu.Lock()
	defer s.verifiedMu.Unlock()
	for k, v := range file.Verified {
		s.verified[k] = v
	}
	return nil
}

// RecordVerification persists the result without replacing the last known
// good checksum on failure.
func (s *Store) RecordVerification(targetID, filename, sha string, ok bool, errMsg string) error {
	return s.recordVerification(targetID, filename, sha, ok, errMsg, false)
}

func (s *Store) recordVerification(targetID, filename, sha string, ok bool, errMsg string, compare bool) error {
	s.verifiedMu.Lock()
	defer s.verifiedMu.Unlock()
	key := s.verifiedKey(targetID, filename)
	previous := s.verified[key]
	var mismatch error
	if compare && ok && previous.Sha256 != "" && previous.Sha256 != sha {
		mismatch = fmt.Errorf("checksum mismatch for %s", filename)
		ok = false
		errMsg = mismatch.Error()
	}
	if !ok {
		sha = previous.Sha256
	}
	s.verified[key] = verifiedInfo{At: time.Now().UTC(), Sha256: sha, Ok: ok, Error: errMsg}
	file := struct {
		Version  int                     `json:"version"`
		Verified map[string]verifiedInfo `json:"verified"`
	}{Version: 1, Verified: s.verified}
	if err := saveJSON(s.verifiedPath(), file); err != nil {
		if previous == (verifiedInfo{}) {
			delete(s.verified, key)
		} else {
			s.verified[key] = previous
		}
		return errors.Join(mismatch, err)
	}
	return mismatch
}

// VerifyAndRecordBackup compares a fresh digest with the saved baseline,
// or records the first digest when the archive has no baseline yet.
func (s *Store) VerifyAndRecordBackup(tgt Target, filename string) error {
	file, err := VerifyBackup(tgt, filename)
	if err != nil {
		return errors.Join(err, s.RecordVerification(tgt.ID, filename, "", false, err.Error()))
	}
	// This alias deliberately points at a different archive after each run.
	compare := filepath.Clean(filename) != configGlobalRel && filename != filepath.Base(configGlobalRel)
	return s.recordVerification(tgt.ID, filename, file.Sha256, true, "", compare)
}

// CheckRestoreChecksum checks the actual file that will be imported, which
// may be a staged copy. Older unverified archives have no saved baseline.
func (s *Store) CheckRestoreChecksum(targetID, filename, localPath string) error {
	s.verifiedMu.RLock()
	expected := s.verified[s.verifiedKey(targetID, filename)].Sha256
	s.verifiedMu.RUnlock()
	if expected == "" {
		return nil
	}
	actual, err := sha256LocalFile(localPath)
	if err != nil {
		return fmt.Errorf("read checksum for %s: %w", filename, err)
	}
	if actual != expected {
		return fmt.Errorf("checksum mismatch for %s", filename)
	}
	return nil
}

// AttachVerified copies each archive's most recent verification
// outcome onto its BackupFile so the Files API response carries
// last_verified / sha256 / last_verify_error without a second lookup
// round-trip per file.
func (s *Store) AttachVerified(files []BackupFile) []BackupFile {
	if s == nil || len(files) == 0 {
		return files
	}
	s.verifiedMu.RLock()
	defer s.verifiedMu.RUnlock()
	out := make([]BackupFile, len(files))
	for i, f := range files {
		out[i] = f
		if info, ok := s.verified[s.verifiedKey(f.TargetID, f.Filename)]; ok {
			out[i].LastVerified = info.At
			if info.Ok {
				out[i].Sha256 = info.Sha256
			} else {
				out[i].Sha256 = ""
				out[i].LastVerifyError = info.Error
			}
		}
	}
	return out
}

// --- Targets ---

func (s *Store) ListTargets() []Target {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Target, 0, len(s.targets))
	for _, t := range s.targets {
		c := *t
		if sec, ok := s.secrets[t.ID]; ok {
			c.Secret, c.Encrypted = sec, sec.EncryptionKey != ""
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (s *Store) GetTarget(id string) (Target, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.targets[id]
	if !ok {
		return Target{}, false
	}
	c := *t
	if sec, ok := s.secrets[id]; ok {
		c.Secret, c.Encrypted = sec, sec.EncryptionKey != ""
	}
	return c, true
}

// CreateTarget registers a new backup destination. vmFilter must be
// one of "all", "include", or "exclude"; an empty string is treated
// as "all". When vmFilter is "include", vmIDs must contain at least
// one VM ID. When vmFilter is "exclude", an empty vmIDs list is
// equivalent to "all".
//
// The path is validated against the deny-list in path_safety.go
// (rejects /etc, /usr, /boot, /proc, /sys, etc.). This is the A2
// fix for bug #6: the previous code did os.MkdirAll(path, 0755)
// without any check, so a target pointing at a system directory
// would happily try to write into it. Validation now happens
// before any I/O so a bad path is rejected with 400.
func (s *Store) CreateTarget(name, path string, ttype TargetType, vmFilter string, vmIDs []string) (Target, error) {
	return s.CreateTargetOpts(name, path, ttype, vmFilter, vmIDs, TargetOptions{})
}

// CreateTargetOpts is CreateTarget plus remote-target connection
// options. For TargetSFTP the opts carry host/port/username and any
// credential material; the path is the remote directory.
func (s *Store) CreateTargetOpts(name, path string, ttype TargetType, vmFilter string, vmIDs []string, opts TargetOptions) (Target, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Target{}, errors.New("name is required")
	}
	if path == "" && ttype != TargetS3 && ttype != TargetPBS {
		// S3 treats Path as an optional object-key prefix; every other
		// type requires a real location.
		return Target{}, errors.New("path is required")
	}
	switch ttype {
	case "", TargetLocal, TargetNFS, TargetSMB:
		if err := pathAnswers(path); err != nil {
			return Target{}, err
		}
	}
	switch ttype {
	case TargetPBS:
		check := Target{Repository: opts.Repository, BackupID: opts.BackupID, Fingerprint: opts.Fingerprint}
		if err := validatePBS(&check); err != nil {
			return Target{}, err
		}
		opts.BackupID = check.BackupID
	case TargetSFTP:
		// The path for an SFTP target is a remote directory, not a
		// local one — skip the local deny-list/creation checks.
		if opts.Host == "" {
			return Target{}, errors.New("host is required for sftp targets")
		}
		if opts.Username == "" {
			return Target{}, errors.New("username is required for sftp targets")
		}
		if opts.Password == "" && opts.SSHKeyPath == "" {
			return Target{}, errors.New("a password or ssh key path is required for sftp targets")
		}
	case TargetS3:
		// V13-BCK-01: strict S3 validation. Bucket is mandatory. Native
		// AWS (no custom Endpoint) needs a Region; a compatible endpoint
		// (MinIO/R2/B2) does not. Credentials are mandatory — a target
		// without them can never upload.
		if opts.Bucket == "" {
			return Target{}, errors.New("bucket is required for s3 targets")
		}
		if opts.Endpoint == "" && opts.Region == "" {
			return Target{}, errors.New("region is required for s3 targets without a custom endpoint")
		}
		if opts.AccessKey == "" || opts.SecretKey == "" {
			return Target{}, errors.New("access key and secret key are required for s3 targets")
		}
	case TargetLocal:
		if err := ValidateTargetPath(path, s.dataDir); err != nil {
			return Target{}, err
		}
	case TargetNFS, TargetSMB:
		if err := ValidateTargetPath(path, s.dataDir); err != nil {
			return Target{}, err
		}
		// Host set = WebKVM mounts the share itself (net_mount.go).
		// Host empty = the legacy assumption that the operator already
		// has it mounted via fstab/systemd — kept for backward
		// compatibility with targets set up before this existed.
		if opts.Host != "" {
			if opts.SourceDir == "" {
				return Target{}, fmt.Errorf("%s targets require a source directory/share when host is set", ttype)
			}
			if ttype == TargetSMB && (opts.Username != "") != (opts.Password != "") {
				return Target{}, errors.New("smb auth requires both username and password")
			}
		}
	case "":
		ttype = TargetLocal
		if err := ValidateTargetPath(path, s.dataDir); err != nil {
			return Target{}, err
		}
	default:
		return Target{}, fmt.Errorf("unsupported target type %q", ttype)
	}
	filter, err := normalizeVMFilter(vmFilter)
	if err != nil {
		return Target{}, err
	}
	if filter == "include" && len(vmIDs) == 0 {
		return Target{}, errors.New("vm_filter=include requires at least one vm_id")
	}
	if filter == "tags" && len(opts.VMTags) == 0 {
		return Target{}, errors.New("vm_filter=tags requires at least one vm_tag")
	}

	if err := validatePassphrase(ttype, opts.EncryptionKey); err != nil {
		return Target{}, err
	}

	// Self-managed NFS/SMB mount, done OUTSIDE the store lock: a slow or
	// unreachable remote server must not block every other backup
	// operation while systemd attempts the mount. The ID is generated
	// here (rather than after acquiring the lock, as elsewhere) only so
	// the SMB credentials file / systemd unit have a stable name;
	// name-uniqueness is still re-checked under the lock below, and a
	// late collision unwinds the mount.
	var selfManagedID string
	if (ttype == TargetNFS || ttype == TargetSMB) && opts.Host != "" {
		s.mountMu.Lock()
		defer s.mountMu.Unlock()
		if err := s.nameFree(name); err != nil {
			return Target{}, err
		}
		if err := pathFree(path); err != nil {
			return Target{}, err
		}
		selfManagedID = newID("t")
		share := Target{ID: selfManagedID, Type: ttype, Path: path, Host: opts.Host, SourceDir: opts.SourceDir, Username: opts.Username}
		if err := mountShare(share, opts.Password); err != nil {
			return Target{}, fmt.Errorf("%s mount: %w", ttype, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.targets {
		if t.Name == name {
			if selfManagedID != "" {
				_ = unmountTarget(selfManagedID, path)
			}
			return Target{}, fmt.Errorf("target %q already exists", name)
		}
	}
	id := selfManagedID
	if id == "" {
		id = newID("t")
	}
	port := opts.Port
	if port == 0 {
		port = 22
	}
	t := &Target{
		ID:          id,
		Name:        name,
		Type:        ttype,
		Path:        path,
		VMFilter:    filter,
		VMIDs:       vmIDs,
		VMTags:      opts.VMTags,
		Enabled:     true,
		Host:        opts.Host,
		Port:        port,
		Username:    opts.Username,
		SourceDir:   opts.SourceDir,
		Bucket:      opts.Bucket,
		Region:      opts.Region,
		Endpoint:    opts.Endpoint,
		Repository:  opts.Repository,
		Namespace:   opts.Namespace,
		Fingerprint: opts.Fingerprint,
		AuthID:      opts.AuthID,
		BackupID:    opts.BackupID,
		Retention:   opts.Retention,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	t.Compression = normalizeCompression(opts.Compression)
	t.ZstdLevel = normalizeZstdLevel(opts.ZstdLevel)
	if opts.KnownHosts != nil {
		t.KnownHosts = append([]string(nil), (*opts.KnownHosts)...)
	}
	if opts.VolumeUUID != nil {
		t.VolumeUUID = *opts.VolumeUUID
		if err := t.checkVolume(nil); err != nil {
			return Target{}, err
		}
	}
	if opts.VerifyOnWrite != nil {
		t.VerifyOnWrite = *opts.VerifyOnWrite
	}
	if t.Type == TargetPBS && t.VerifyOnWrite {
		slog.Warn("pbs_verify_on_write_unsupported", "target", t.ID)
		t.VerifyOnWrite = false
	}
	// unwindMount cleans up a self-managed NFS/SMB mount on any failure
	// path from here on, so a broken create never leaves an orphaned
	// mount/credentials-file/systemd-unit behind.
	unwindMount := func() {
		if selfManagedID != "" {
			_ = unmountTarget(selfManagedID, path)
		}
	}
	s.targets[id] = t
	switch ttype {
	case TargetPBS:
		s.secrets[id] = TargetSecret{Password: opts.Password, EncryptionKey: opts.EncryptionKey}
		if err := s.saveSecrets(); err != nil {
			delete(s.targets, id)
			return Target{}, err
		}
	case TargetSFTP:
		if opts.Password != "" || opts.SSHKeyPath != "" || opts.EncryptionKey != "" {
			s.secrets[id] = TargetSecret{Password: opts.Password, SSHKeyPath: opts.SSHKeyPath, EncryptionKey: opts.EncryptionKey}
			if err := s.saveSecrets(); err != nil {
				delete(s.targets, id)
				return Target{}, err
			}
		}
	case TargetS3:
		s.secrets[id] = TargetSecret{AccessKey: opts.AccessKey, SecretKey: opts.SecretKey, EncryptionKey: opts.EncryptionKey}
		if err := s.saveSecrets(); err != nil {
			delete(s.targets, id)
			return Target{}, err
		}
	case TargetSMB:
		if opts.Username != "" {
			// The live credential the mount actually uses lives in the
			// root-only file net_mount.go wrote; this copy in the
			// secrets store just keeps this target consistent with how
			// every other credentialed target type is represented.
			s.secrets[id] = TargetSecret{Password: opts.Password}
		}
		if opts.EncryptionKey != "" {
			sec := s.secrets[id]
			sec.EncryptionKey = opts.EncryptionKey
			s.secrets[id] = sec
		}
		if !s.secrets[id].empty() {
			if err := s.saveSecrets(); err != nil {
				delete(s.targets, id)
				unwindMount()
				return Target{}, err
			}
		}
		if strings.Contains(path, "..") {
			delete(s.targets, id)
			unwindMount()
			return Target{}, fmt.Errorf("invalid path: traversal not allowed")
		}
		if err := os.MkdirAll(path, 0o755); err != nil { // lgtm[go/path-injection] - path validated via ValidateTargetPath above
			delete(s.targets, id)
			unwindMount()
			return Target{}, fmt.Errorf("create path: %w", err)
		}
	default:
		if opts.EncryptionKey != "" {
			s.secrets[id] = TargetSecret{EncryptionKey: opts.EncryptionKey}
			if err := s.saveSecrets(); err != nil {
				delete(s.targets, id)
				unwindMount()
				return Target{}, err
			}
		}
		if strings.Contains(path, "..") {
			delete(s.targets, id)
			unwindMount()
			return Target{}, fmt.Errorf("invalid path: traversal not allowed")
		}
		if err := os.MkdirAll(path, 0o755); err != nil { // lgtm[go/path-injection] - path validated via ValidateTargetPath above
			delete(s.targets, id)
			unwindMount()
			return Target{}, fmt.Errorf("create path: %w", err)
		}
	}
	if err := s.saveTargets(); err != nil {
		delete(s.targets, id)
		unwindMount()
		return Target{}, err
	}
	created := *t
	created.Encrypted = s.secrets[id].EncryptionKey != ""
	return created, nil
}

// normalizeVMFilter canonicalizes the filter string. Empty maps to
// "all"; anything else must be one of the three known values.
func normalizeVMFilter(f string) (string, error) {
	switch strings.TrimSpace(f) {
	case "", "all", "include", "exclude", "tags", "groups":
		return f, nil
	default:
		return "", fmt.Errorf("vm_filter must be one of all|include|exclude|groups|tags, got %q", f)
	}
}

// UpdateTarget patches an existing target. Every field is a
// pointer so the caller distinguishes "don't change" (nil)
// from "set to the zero value" (*x). This is the A4 fix for
// bug #7 — the previous code mixed two conventions:
//
//   - empty string / nil pointer  → "don't change"
//   - non-empty / non-nil         → "set to this"
//
// A future "edit target" UI building on the same pattern would
// have to choose between "send a partial update" and "send
// every field" and would inevitably get it wrong on the
// boolean/zero-value fields (Enabled=false is a legitimate
// value, but indistinguishable from "don't change" under the
// old convention).
//
// The handler always uses pointers; the JSON omits a field by
// leaving it nil. Setting it to "" or false is explicit. The
// "default" target's Path is still pinned, matching the
// CreateTarget auto-bootstrap behaviour.
func (s *Store) UpdateTarget(
	id string,
	name, path *string,
	ttype *TargetType,
	vmFilter *string,
	vmIDs *[]string,
	enabled *bool,
	opts *TargetOptions,
) (Target, error) {
	// The web sends every field. A path that stays must not be looked at: the
	// edit may be because its server is off.
	if now, ok := s.GetTarget(id); ok {
		if ttype != nil && *ttype == now.Type {
			ttype = nil
		}
		if path != nil && *path == now.Path && ttype == nil {
			path = nil
		}
	}
	done, err := s.remountShare(id, path, ttype, opts)
	if err != nil {
		return Target{}, err
	}
	if t, ok := s.GetTarget(id); ok && path != nil {
		if ttype != nil {
			t.Type = *ttype
		}
		if !t.isRemote() {
			if err := pathAnswers(*path); err != nil {
				done(err)
				return Target{}, err
			}
		}
	}
	t, err := s.updateTarget(id, name, path, ttype, vmFilter, vmIDs, enabled, opts)
	done(err)
	return t, err
}

func (s *Store) updateTarget(
	id string,
	name, path *string,
	ttype *TargetType,
	vmFilter *string,
	vmIDs *[]string,
	enabled *bool,
	opts *TargetOptions,
) (_ Target, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.targets[id]
	if !ok {
		return Target{}, ErrTargetNotFound
	}
	// A change that is refused halfway leaves nothing behind.
	before := *t
	secret, hadSecret := s.secrets[id]
	defer func() {
		if err == nil {
			return
		}
		*t = before
		if delete(s.secrets, id); hadSecret {
			s.secrets[id] = secret
		}
		if saveErr := s.saveSecrets(); saveErr != nil {
			slog.Error("backup_target_secrets_restore_failed", "target", id, "err", saveErr)
		}
	}()
	candidate := *t
	if opts != nil && opts.VolumeUUID != nil {
		candidate.VolumeUUID = *opts.VolumeUUID
	}
	if path != nil {
		candidate.Path = *path
	}
	if ttype != nil {
		candidate.Type = *ttype
	}
	if candidate.VolumeUUID != t.VolumeUUID || path != nil || ttype != nil {
		if err := candidate.checkVolume(nil); err != nil {
			return Target{}, err
		}
	}
	if id == "default" && path != nil && *path != t.Path {
		return Target{}, errors.New("cannot change the path of the default target")
	}
	next := *t
	if ttype != nil {
		next.Type = *ttype
	}
	if opts != nil {
		if err := validatePassphrase(next.Type, opts.EncryptionKey); err != nil {
			return Target{}, err
		}
	}
	if next.Type == TargetPBS {
		if opts != nil {
			next.Repository, next.Namespace, next.Fingerprint, next.AuthID, next.BackupID = opts.Repository, opts.Namespace, opts.Fingerprint, opts.AuthID, opts.BackupID
		}
		if err := validatePBS(&next); err != nil {
			return Target{}, err
		}
		for _, sc := range s.schedules {
			if sc.TargetID == id && sc.Mode == "incremental" {
				return Target{}, fmt.Errorf("%w: incremental mode is not supported", ErrInvalidPBS)
			}
		}
		t.Repository, t.Namespace, t.Fingerprint, t.AuthID, t.BackupID = next.Repository, next.Namespace, next.Fingerprint, next.AuthID, next.BackupID
	}
	if name != nil {
		t.Name = strings.TrimSpace(*name)
	}
	if path != nil {
		if t.Type == TargetSFTP || t.Type == TargetS3 || next.Type == TargetPBS {
			// Remote targets: the path is a remote dir / object prefix,
			// never a local path to validate or create.
			t.Path = *path
		} else {
			if err := ValidateTargetPath(*path, s.dataDir); err != nil {
				return Target{}, err
			}
			t.Path = *path
		}
	}
	// A passphrase is no key for PBS, nor the other way round.
	newKeys := (t.Type == TargetPBS) != (next.Type == TargetPBS)
	if ttype != nil {
		t.Type = *ttype
	}
	if opts != nil {
		if opts.Host != "" {
			t.Host = opts.Host
		}
		if opts.Port != 0 {
			t.Port = opts.Port
		}
		if opts.Username != "" {
			t.Username = opts.Username
		}
		if opts.SourceDir != "" {
			t.SourceDir = opts.SourceDir
		}
		if opts.Compression != "" {
			t.Compression = normalizeCompression(opts.Compression)
		}
		if opts.ZstdLevel != 0 {
			t.ZstdLevel = normalizeZstdLevel(opts.ZstdLevel)
		}
		// S3 connection fields (V13-BCK-01).
		if opts.Bucket != "" {
			t.Bucket = opts.Bucket
		}
		if opts.Region != "" {
			t.Region = opts.Region
		}
		if opts.Endpoint != "" {
			t.Endpoint = opts.Endpoint
		}
		// V13-BCK-06 (secret preservation): credential updates now
		// MERGE with the stored secret instead of replacing it. A
		// blank/masked incoming field (the API layer resolves masks to
		// the existing value, or leaves the field empty) PRESERVES the
		// existing secret; only a non-empty field overwrites. Clearing
		// is an explicit ClearSecret decision, never implied by an
		// empty string. This is what lets the Edit form send an
		// unchanged (masked) password without nuking the stored one.
		existing := s.secrets[id]
		var secret TargetSecret
		switch t.Type {
		case TargetPBS:
			secret.Password = firstNonEmpty(opts.Password, existing.Password)
		case TargetSFTP:
			secret = TargetSecret{
				Password:   firstNonEmpty(opts.Password, existing.Password),
				SSHKeyPath: firstNonEmpty(opts.SSHKeyPath, existing.SSHKeyPath),
			}
		case TargetS3:
			secret = TargetSecret{
				AccessKey: firstNonEmpty(opts.AccessKey, existing.AccessKey),
				SecretKey: firstNonEmpty(opts.SecretKey, existing.SecretKey),
			}
		case TargetSMB:
			secret.Password = firstNonEmpty(opts.Password, existing.Password)
		default:
			secret.Password = existing.Password
		}
		if opts.ClearSecret {
			secret = TargetSecret{} // the credentials, never the passphrases
		}
		secret = secret.withEncryption(existing, opts.EncryptionKey, opts.ClearEncryption || newKeys && opts.EncryptionKey == "")
		if opts.ClearSecret && secret.empty() {
			delete(s.secrets, id)
			if err := s.saveSecrets(); err != nil {
				return Target{}, err
			}
		} else if !secret.empty() {
			s.secrets[id] = secret
			if err := s.saveSecrets(); err != nil {
				return Target{}, err
			}
		}
		// V13-BCK-05: strict SFTP host-key allowlist.
		if opts.KnownHosts != nil {
			t.KnownHosts = append([]string(nil), (*opts.KnownHosts)...)
		}
		// V13-BCK-04: per-target verify-on-write toggle.
		if opts.VerifyOnWrite != nil {
			t.VerifyOnWrite = *opts.VerifyOnWrite
		}
		if t.Type == TargetPBS && t.VerifyOnWrite {
			slog.Warn("pbs_verify_on_write_unsupported", "target", t.ID)
			t.VerifyOnWrite = false
		}
		t.Retention = opts.Retention
	}
	if vmFilter != nil {
		filter, err := normalizeVMFilter(*vmFilter)
		if err != nil {
			return Target{}, err
		}
		// "include" with an empty list would silently demote the
		// target to "all", which is misleading. Refuse it.
		if filter == "include" && (vmIDs == nil || len(*vmIDs) == 0) {
			return Target{}, errors.New("vm_filter=include requires at least one vm_id")
		}
		// "tags" with an empty allowlist would back up nothing (or,
		// worse, be treated as "all"). Refuse it.
		if filter == "tags" && len(t.VMTags) == 0 {
			return Target{}, errors.New("vm_filter=tags requires at least one vm_tag")
		}
		t.VMFilter = filter
	}
	if vmIDs != nil {
		t.VMIDs = *vmIDs
	}
	if opts != nil && opts.VMTags != nil {
		t.VMTags = opts.VMTags
	}
	if enabled != nil {
		t.Enabled = *enabled
	}
	t.VolumeUUID = candidate.VolumeUUID
	t.UpdatedAt = time.Now().UTC()
	if err := s.saveTargets(); err != nil {
		return Target{}, err
	}
	updated := *t
	updated.Encrypted = s.secrets[id].EncryptionKey != ""
	return updated, nil
}

func (s *Store) nameFree(name string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.targets {
		if t.Name == name {
			return fmt.Errorf("target %q already exists", name)
		}
	}
	return nil
}

// pathFree refuses to mount a share where something else is mounted. The unit
// is named after the path: it would replace the one of what is there, and
// undoing it would unmount that.
func pathFree(path string) error {
	path = filepath.Clean(path)
	if _, unit := mountUnitFile(path); unit || hostMounts.Mounted(path) {
		return fmt.Errorf("%w: %s", diskstate.ErrMountExists, path)
	}
	return nil
}

// remountShare applies the changes to a share that WebKVM mounts, which live
// in its systemd unit and not in the store. If the new one cannot be mounted
// the old one comes back. The caller ends with done, which also undoes the
// change after an error.
func (s *Store) remountShare(id string, path *string, ttype *TargetType, opts *TargetOptions) (done func(error), err error) {
	done = func(error) {}
	s.mu.RLock()
	t, ok := s.targets[id]
	if !ok {
		s.mu.RUnlock()
		return done, ErrTargetNotFound
	}
	old, oldPassword := *t, s.secrets[id].Password
	s.mu.RUnlock()

	next, password := old, oldPassword
	if path != nil {
		next.Path = *path
	}
	if ttype != nil {
		next.Type = *ttype
	}
	if opts != nil {
		next.Host = cmp.Or(opts.Host, old.Host)
		next.SourceDir = cmp.Or(opts.SourceDir, old.SourceDir)
		next.Username = cmp.Or(opts.Username, old.Username)
		password = cmp.Or(opts.Password, oldPassword)
	}
	same := next.Type == old.Type && filepath.Clean(next.Path) == filepath.Clean(old.Path) && next.Host == old.Host &&
		next.SourceDir == old.SourceDir && next.Username == old.Username && password == oldPassword
	if same || !old.isShare() && !next.isShare() {
		return done, nil
	}

	unlock, ok := s.tryChangeTarget(id)
	if !ok {
		return done, ErrTargetBusy
	}
	s.mountMu.Lock()
	release := func() { s.mountMu.Unlock(); unlock() }
	defer func() {
		if err != nil {
			release()
		}
	}()
	if next.isShare() && (!old.isShare() || filepath.Clean(next.Path) != filepath.Clean(old.Path)) {
		if err := pathAnswers(next.Path); err != nil {
			return done, err
		}
		if err := ValidateTargetPath(next.Path, s.dataDir); err != nil {
			return done, err
		}
		if err := pathFree(next.Path); err != nil {
			return done, err
		}
	}
	swap := func(from, to Target, password string) error {
		if from.isShare() {
			if err := unmountShare(from); err != nil {
				return err
			}
		}
		if !to.isShare() {
			return nil
		}
		if err := mountShare(to, password); err != nil {
			return fmt.Errorf("%s mount: %w", to.Type, err)
		}
		return nil
	}
	if err := swap(old, next, password); err != nil {
		if old.isShare() && !hostMounts.Mounted(filepath.Clean(old.Path)) {
			if back := mountShare(old, oldPassword); back != nil {
				return done, fmt.Errorf("%w; the previous share could not be mounted again either: %v", err, back)
			}
		}
		return done, err
	}
	return func(failed error) {
		defer release()
		if failed != nil {
			if err := swap(next, old, oldPassword); err != nil {
				slog.Error("backup_target_remount_failed", "target", id, "err", err)
			}
		}
	}, nil
}

func (s *Store) DeleteTarget(id string) error {
	if id == "default" {
		return errors.New("cannot delete the default target")
	}
	unlock, ok := s.tryChangeTarget(id)
	if !ok {
		return ErrTargetBusy
	}
	defer unlock()
	// Outside the store lock: it takes a moment.
	if t, ok := s.GetTarget(id); ok && t.isShare() {
		s.mountMu.Lock()
		err := unmountShare(t)
		s.mountMu.Unlock()
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.targets[id]; !ok {
		return nil
	}
	delete(s.targets, id)
	delete(s.secrets, id)
	if err := s.saveTargets(); err != nil {
		return err
	}
	return s.saveSecrets()
}

// ForgetVM takes a deleted VM out of the targets that name it. A target that
// chose no other VM keeps it: it would copy none, and say that all went well.
func (s *Store) ForgetVM(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, t := range s.targets {
		if !slices.Contains(t.VMIDs, id) || t.VMFilter == "include" && len(t.VMIDs) == 1 {
			continue
		}
		t.VMIDs = slices.DeleteFunc(slices.Clone(t.VMIDs), func(v string) bool { return v == id })
		changed = true
	}
	if !changed {
		return nil
	}
	return s.saveTargets()
}

// RenameVM keeps the targets that name an instance on it when its ID, which
// for a container is its name, changes.
func (s *Store) RenameVM(oldID, newID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, t := range s.targets {
		if i := slices.Index(t.VMIDs, oldID); i >= 0 {
			t.VMIDs = slices.Clone(t.VMIDs)
			t.VMIDs[i] = newID
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveTargets()
}

// DeleteBackupFile removes a single archive from the target's path.
// The filename is matched against a strict pattern (webkvm-<host>-
// <UTC timestamp>.tar.gz) to prevent path traversal — without this
// guard a caller could pass "../../etc/passwd" and we'd happily
// delete whatever the backend user can reach.
func DeleteBackupFile(tgt Target, filename string) error {
	if err := tgt.checkVolume(nil); err != nil {
		return err
	}
	if !ValidBackupFilename(filename) {
		return fmt.Errorf("invalid filename %q: expected webkvm-<host>-<UTC>.tar.gz", filename)
	}
	switch tgt.Type {
	case TargetPBS:
		return errors.New("delete PBS backups by run")
	case TargetSFTP:
		return sftpDelete(tgt, filename)
	case TargetS3:
		return s3Delete(tgt, filename)
	}
	root, err := os.OpenRoot(tgt.Path)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(filename)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("backup %q is not a regular file", filename)
	}
	return root.Remove(filename)
}

// DeleteBackupRun removes every archive in a single backup run from
// a target. The run is identified by its "<ts26>-<randHex>" suffix
// (shared by every file in the run). Returns the number of files
// removed. For SFTP targets the removal happens on the remote host.
func DeleteBackupRun(tgt Target, runSuffix string) (int, error) {
	if err := tgt.checkVolume(nil); err != nil {
		return 0, err
	}
	if !isRunSuffix(runSuffix) {
		return 0, fmt.Errorf("invalid run suffix %q", runSuffix)
	}
	switch tgt.Type {
	case TargetPBS:
		return pbsDeleteRun(tgt, runSuffix)
	case TargetSFTP:
		return sftpDeleteRun(tgt, runSuffix)
	case TargetS3:
		return s3DeleteRun(tgt, runSuffix)
	}
	entries, err := os.ReadDir(tgt.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	var deleteErr error
	for _, e := range entries {
		if e.IsDir() || runSuffixFromFilename(e.Name()) != runSuffix {
			continue
		}
		if err := DeleteBackupFile(tgt, e.Name()); err == nil {
			removed++
		} else if !os.IsNotExist(err) {
			deleteErr = errors.Join(deleteErr, fmt.Errorf("delete %s: %w", e.Name(), err))
		}
	}
	return removed, deleteErr
}

// ValidBackupFilename enforces the shape used by Runner.writeBackup.
// Three formats are accepted so files written by previous versions
// of the binary remain deletable from the Files tab:
//
//  1. Legacy: webkvm-<host>-<UTC>.tar.gz where UTC is 16 chars
//     (YYYYMMDDTHHMMSSZ). Produced by writeBackup before the
//     A3 commit.
//  2. Phase I: webkvm-<host>-<UTC-nano>-<randHex>.tar.gz where
//     UTC-nano is 26 chars (YYYYMMDDTHHMMSS.NNNNNNNNNZ) and
//     randHex is 6 or 12 lowercase hex chars (the runner
//     calls randHex(n) and hex-encodes, so n=3 → 6 chars,
//     n=6 → 12 chars; both have shipped over time).
//  3. Current (Phase II): webkvm-<host>-<UTC-nano>-<randHex>-
//     <name>.tar.zst where <name> is the VM name (or "config"
//     for the app-state tar). The producer output is zstd-
//     compressed; the runner produces one per in-scope VM plus
//     one config tar per backup run.
//
// The validator is regex-based so the <name> in Phase II can
// contain dashes (libvirt allows "ubuntu-22-04"). All three
// patterns share the leading "webkvm-" prefix and a known
// extension; the middle is matched structurally.
func ValidBackupFilename(name string) bool {
	for _, re := range validFilenameRegexes {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// validFilenameRegexes is the ordered list of patterns the
// validator accepts. Compiled once at package init; the
// patterns are stable across releases.
//
// Phase II: webkvm-<host>-<ts26>-<randHex>-<name>.tar.zst
//
//	<name> matches [A-Za-z0-9._-]+ so a hand-crafted ".."
//	or path-traversal in the runner-supplied VM id is
//	rejected by the validator.
//
// randHex is 6 or 12 hex chars. The original 6-char
// design was the v2 plan; an early A3 commit accidentally
// bumped randHex from 3 bytes to 6 bytes (12 hex) without
// updating this regex, which made every Phase II archive
// written since fail validation. The v8 release fixes
// the regex to accept both, with the randHex(6) format
// (12 hex) being the common case in production.
var validFilenameRegexes = []*regexp.Regexp{
	// Stable "latest configuration" snapshot (config/webkvm-config-latest.tar.zst).
	// Kept in the list so Verify/Restore can target it by basename.
	regexp.MustCompile(`^webkvm-config-latest\.tar\.zst$`),
	// Phase II: webkvm-<host>-<ts26>-<randHex>-<name>.tar.zst (or .tar.gz)
	// The <name> is constrained to a libvirt-safe character
	// set (which the runner also enforces via sanitizeVMName
	// before it lands on disk). Containers use .tar.gz; VMs use .tar.zst.
	regexp.MustCompile(`^webkvm-[A-Za-z0-9._-]+-\d{8}T\d{6}\.\d{9}Z-[0-9a-f]{6,12}-[A-Za-z0-9._-]+\.tar\.(zst|gz)$`),
	// Phase I: webkvm-<host>-<ts26>-<randHex>.tar.gz
	regexp.MustCompile(`^webkvm-[A-Za-z0-9._-]+-\d{8}T\d{6}\.\d{9}Z-[0-9a-f]{6,12}\.tar\.gz$`),
	// Legacy: webkvm-<host>-<ts16>.tar.gz
	regexp.MustCompile(`^webkvm-[A-Za-z0-9._-]+-\d{8}T\d{6}Z\.tar\.gz$`),
	// Phase 5: incremental per-disk qcow2 — webkvm-<host>-<ts26>-<randHex>-<name>-<device>.qcow2
	regexp.MustCompile(`^webkvm-[A-Za-z0-9._-]+-\d{8}T\d{6}\.\d{9}Z-[0-9a-f]{6,12}-[A-Za-z0-9._-]+-[A-Za-z0-9._-]+\.qcow2$`),
	// Phase 5: restored qcow2 image from incremental checkpoint restore — webkvm-restore-<ts>-[<device>.]qcow2
	regexp.MustCompile(`^webkvm-restore-\d{8}T\d{6}(\.\d{9})?Z-[0-9a-f]{4,12}(-[A-Za-z0-9._-]+)?\.qcow2$`),
}

func isRandomSuffix(s string) bool {
	if len(s) != 6 && len(s) != 12 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isNanoTimestamp(s string) bool {
	// YYYYMMDDTHHMMSS.NNNNNNNNNZ is 26 chars: 8 + 1 + 6 + 1 + 9 + 1.
	if len(s) != 26 || !strings.Contains(s, "T") || !strings.Contains(s, ".") {
		return false
	}
	for i, c := range s {
		switch i {
		case 8:
			if c != 'T' {
				return false
			}
		case 15:
			if c != '.' {
				return false
			}
		case 25:
			if c != 'Z' {
				return false
			}
		default:
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

// --- Schedules ---

func (s *Store) ListSchedules() []Schedule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Schedule, 0, len(s.schedules))
	for _, sc := range s.schedules {
		out = append(out, *sc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// SetScheduleVerify turns restore verification on or off for a schedule.
func (s *Store) SetScheduleVerify(id string, verify bool) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.schedules[id]
	if !ok {
		return Schedule{}, errors.New("schedule not found")
	}
	sc.Verify = verify
	sc.UpdatedAt = time.Now().UTC()
	if err := s.saveSchedules(); err != nil {
		return Schedule{}, err
	}
	return *sc, nil
}

func (s *Store) GetSchedule(id string) (Schedule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sc, ok := s.schedules[id]
	if !ok {
		return Schedule{}, false
	}
	return *sc, true
}

func (s *Store) CreateSchedule(name, cronExpr, targetID string, mode ...string) (Schedule, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Schedule{}, errors.New("name is required")
	}
	if cronExpr == "" {
		return Schedule{}, errors.New("cron is required")
	}
	if err := validateCron(cronExpr); err != nil {
		return Schedule{}, err
	}
	schedMode := "full"
	if len(mode) > 0 && mode[0] != "" {
		if mode[0] == "incremental" {
			schedMode = "incremental"
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.targets[targetID]; !ok {
		return Schedule{}, ErrTargetNotFound
	}
	if s.targets[targetID].Type == TargetPBS && schedMode == "incremental" {
		return Schedule{}, fmt.Errorf("%w: incremental mode is not supported", ErrInvalidPBS)
	}
	for _, sc := range s.schedules {
		if sc.Name == name {
			return Schedule{}, fmt.Errorf("schedule %q already exists", name)
		}
	}
	id := newID("s")
	sc := &Schedule{
		ID:        id,
		Name:      name,
		Cron:      cronExpr,
		TargetID:  targetID,
		Mode:      schedMode,
		Enabled:   true,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	s.schedules[id] = sc
	if err := s.saveSchedules(); err != nil {
		delete(s.schedules, id)
		return Schedule{}, err
	}
	return *sc, nil
}

// UpdateSchedule patches a schedule. Every field is a pointer
// so the caller distinguishes "don't change" (nil) from "set
// to the zero value" (*x). This is the A4 fix for bug #4 —
// the previous code mixed two conventions: empty string /
// nil pointer meant "don't change", and a future edit-schedule
// UI would have hit the same Enabled=false ambiguity the
// A4 commit fixes for UpdateTarget.
func (s *Store) UpdateSchedule(
	id string,
	name, cronExpr, targetID *string,
	enabled *bool,
	mode ...*string,
) (Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.schedules[id]
	if !ok {
		return Schedule{}, ErrScheduleNotFound
	}
	nextTarget, nextMode := sc.TargetID, sc.Mode
	if targetID != nil {
		nextTarget = *targetID
	}
	if len(mode) > 0 && mode[0] != nil {
		nextMode = *mode[0]
	}
	if target := s.targets[nextTarget]; target != nil && target.Type == TargetPBS && nextMode == "incremental" {
		return Schedule{}, fmt.Errorf("%w: incremental mode is not supported", ErrInvalidPBS)
	}
	if name != nil {
		sc.Name = strings.TrimSpace(*name)
	}
	if cronExpr != nil {
		if err := validateCron(*cronExpr); err != nil {
			return Schedule{}, err
		}
		sc.Cron = *cronExpr
	}
	if len(mode) > 0 && mode[0] != nil {
		if *mode[0] == "incremental" {
			sc.Mode = "incremental"
		} else {
			sc.Mode = "full"
		}
	}
	if targetID != nil {
		if _, ok := s.targets[*targetID]; !ok {
			return Schedule{}, ErrTargetNotFound
		}
		sc.TargetID = *targetID
	}
	if enabled != nil {
		sc.Enabled = *enabled
	}
	sc.UpdatedAt = time.Now().UTC()
	if err := s.saveSchedules(); err != nil {
		return Schedule{}, err
	}
	return *sc, nil
}

// validateCron parses expr with cron.ParseStandard (the same
// parser the runner uses). Before this check, a garbage
// expression was accepted by CreateSchedule, persisted to disk,
// and then silently dropped by Runner.addSchedule — the user
// saw a "schedule added" toast and a row in the table, but the
// schedule never fired. This is the "fail in silence" pattern
// (bug #2 in the A1 batch). Validate at write time so the
// user gets a 400 with a clear message.
func validateCron(expr string) error {
	if _, err := cron.ParseStandard(expr); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidCron, err)
	}
	return nil
}

func (s *Store) DeleteSchedule(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.schedules, id)
	return s.saveSchedules()
}

// SetScheduleLastRun updates the LastRunAt / LastStatus / NextRunAt
// after a fire. Caller is expected to have a parsed cron schedule
// for the NextRunAt. Returns an error if the schedule isn't in
// the registry or if persisting the update fails — the previous
// signature silently swallowed both, leaving the operator's UI
// showing the previous run's status after a disk-full incident.
func (s *Store) SetScheduleLastRun(id string, status, errMsg string, nextRun time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.schedules[id]
	if !ok {
		return ErrScheduleNotFound
	}
	sc.LastRunAt = time.Now().UTC()
	sc.LastStatus = status
	sc.LastError = errMsg
	sc.NextRunAt = nextRun.UTC()
	if err := s.saveSchedules(); err != nil {
		return err
	}
	return nil
}

// --- Jobs ---

func (s *Store) ListJobs(limit int) []Job {
	s.mu.RLock()
	defer s.mu.RUnlock()
	all := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		all = append(all, *j)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].StartedAt.After(all[j].StartedAt) })
	if limit > 0 && len(all) > limit {
		all = all[:limit]
	}
	return all
}

func (s *Store) FailJobOnPanic(id string) {
	if v := recover(); v != nil {
		if job, ok := s.GetJob(id); ok {
			job.Status = "error"
			job.Error = fmt.Sprintf("job panicked: %v", v)
			job.Progress = 100
			job.Stage = "failed"
			job.StageVars = nil
			job.EndedAt = time.Now().UTC()
			if err := s.UpdateJob(job); err != nil {
				slog.Error("backup_panic_update_failed", "job", id, "err", err)
			}
		}
		panic(v)
	}
}

func (s *Store) GetJob(id string) (Job, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	j, ok := s.jobs[id]
	if !ok || j == nil {
		return Job{}, false
	}
	return *j, true
}

func (s *Store) RecordJob(j Job) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.ID == "" {
		j.ID = newID("j")
	}
	if j.StartedAt.IsZero() {
		j.StartedAt = time.Now().UTC()
	}
	s.jobs[j.ID] = &j
	if err := s.saveJobs(); err != nil {
		return j, err
	}
	// Return the canonical job (with the generated ID) so the
	// caller can later call UpdateJob on the same Job value.
	// Without this the caller's local copy still has ID == "" and
	// UpdateJob returns "job not found", leaving the job stuck
	// at status="running" on disk.
	return j, nil
}

func (s *Store) UpdateJob(j Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.jobs[j.ID]
	if !ok {
		return errors.New("job not found")
	}
	if len(j.Notes) < len(old.Notes) { // added by addJobNote since j was read
		j.Notes = old.Notes
	}
	s.jobs[j.ID] = &j
	return s.saveJobs()
}

// JobNote is one entry of Job.Notes.
type JobNote struct {
	Code   string `json:"code"`
	VMID   string `json:"vm_id,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (s *Store) addJobNote(id string, n JobNote) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[id]; j != nil {
		c := *j
		c.Notes = append(slices.Clone(c.Notes), n)
		s.jobs[id] = &c // saved with the next update
	}
}

func (s *Store) jobNotes(id string) []JobNote {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[id]; j != nil {
		return slices.Clone(j.Notes)
	}
	return nil
}

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
