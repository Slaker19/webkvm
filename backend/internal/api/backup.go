package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"webkvm/internal/audit"
	"webkvm/internal/backupstore"
	"webkvm/internal/compute"
	"webkvm/internal/config"
	"webkvm/internal/diskstate"
	"webkvm/internal/models"
	"webkvm/internal/safego"
	"webkvm/internal/vzdump"

	"github.com/go-chi/chi/v5"
)

// --- Targets ---

type backupTargetCreateRequest struct {
	ID            string   `json:"id"` // only to test a target that exists
	Mode          string   `json:"mode"`
	Repository    string   `json:"repository"`
	Namespace     string   `json:"namespace"`
	Fingerprint   string   `json:"fingerprint"`
	AuthID        string   `json:"auth_id"`
	BackupID      string   `json:"backup_id"`
	EncryptionKey string   `json:"encryption_key"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Path          string   `json:"path"`
	VMFilter      string   `json:"vm_filter"`
	VMIDs         []string `json:"vm_ids"`
	VMTags        []string `json:"vm_tags"` // V13-D-01
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	Username      string   `json:"username"`
	Password      string   `json:"password"`
	SSHKeyPath    string   `json:"ssh_key_path"`
	// SourceDir is the remote NFS export path or SMB share name, for
	// nfs/smb targets where Host is set (WebKVM mounts the share
	// itself — see backupstore/net_mount.go).
	SourceDir string `json:"source_dir"`
	// S3 (TargetS3, V13-BCK-06).
	Bucket    string `json:"bucket"`
	Region    string `json:"region"`
	Endpoint  string `json:"endpoint"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	// KnownHosts is the SFTP host-key allowlist (V13-BCK-05).
	KnownHosts []string `json:"known_hosts"`
	// VerifyOnWrite (V13-BCK-04): verify the uploaded archive after a
	// successful upload; the job fails and the corrupt copy is purged
	// on a checksum mismatch.
	VolumeUUID    *string                     `json:"volume_uuid"`
	VerifyOnWrite bool                        `json:"verify_on_write"`
	Retention     backupstore.RetentionPolicy `json:"retention"`
	// Compression ("zstd"/"gzip") and ZstdLevel (1..22, 0=default)
	// select the archive codec for KVM VM data archives.
	Compression string `json:"compression"`
	ZstdLevel   int    `json:"zstd_level"`
}

func (h *Handler) ListBackupTargets(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"targets": h.backupStore.ListTargets()})
}

func (h *Handler) CreateBackupTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	var req backupTargetCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if req.Type == string(backupstore.TargetPBS) && req.Mode == "incremental" {
		jsonErr(w, http.StatusBadRequest, "incremental mode is not supported for PBS")
		return
	}
	t, err := h.backupStore.CreateTargetOpts(req.Name, req.Path,
		backupstore.TargetType(req.Type), req.VMFilter, req.VMIDs,
		backupstore.TargetOptions{
			Repository:    req.Repository,
			Namespace:     req.Namespace,
			Fingerprint:   req.Fingerprint,
			AuthID:        req.AuthID,
			BackupID:      req.BackupID,
			EncryptionKey: strings.TrimSpace(req.EncryptionKey),
			VMTags:        req.VMTags,
			Host:          req.Host,
			Port:          req.Port,
			Username:      req.Username,
			Password:      req.Password,
			SSHKeyPath:    req.SSHKeyPath,
			SourceDir:     req.SourceDir,
			Bucket:        req.Bucket,
			Region:        req.Region,
			Endpoint:      req.Endpoint,
			AccessKey:     req.AccessKey,
			SecretKey:     req.SecretKey,
			KnownHosts:    &req.KnownHosts,
			VolumeUUID:    req.VolumeUUID, VerifyOnWrite: &req.VerifyOnWrite,
			Retention:   req.Retention,
			Compression: req.Compression,
			ZstdLevel:   req.ZstdLevel,
		})
	if errors.Is(err, diskstate.ErrMountExists) {
		jsonErrCode(w, http.StatusConflict, "mount_exists", err.Error())
		return
	}
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.target.create", t.ID, map[string]any{"name": t.Name}))
	}
	jsonResp(w, http.StatusCreated, t)
}

func (h *Handler) UpdateBackupTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	// All fields are pointers: nil = "don't change", *x = "set to x".
	// The A4 fix for bug #7: the previous code used "" for "don't
	// change" on Name/Path/Type, which made it impossible to set
	// Enabled=false explicitly — the API would silently treat it as
	// "leave alone". With pointers, false is a real value.
	//
	// V13-BCK-06 secret handling: credentials (password / ssh key /
	// access key / secret key) are never sent back to the frontend, so
	// an Edit form cannot know the stored value. A credential sent as
	// an empty string or a mask ("••••", "****") PRESERVES the stored
	// secret; only a non-empty, unmasked value overwrites it. Clearing
	// a credential is an explicit ClearSecret=true decision.
	var req struct {
		Mode            *string                      `json:"mode"`
		Repository      *string                      `json:"repository"`
		Namespace       *string                      `json:"namespace"`
		Fingerprint     *string                      `json:"fingerprint"`
		AuthID          *string                      `json:"auth_id"`
		BackupID        *string                      `json:"backup_id"`
		EncryptionKey   *string                      `json:"encryption_key"`
		ClearEncryption *bool                        `json:"clear_encryption"`
		Name            *string                      `json:"name"`
		Path            *string                      `json:"path"`
		Type            *string                      `json:"type"`
		VMFilter        *string                      `json:"vm_filter"`
		VMIDs           *[]string                    `json:"vm_ids"`
		VMTags          *[]string                    `json:"vm_tags"`
		Enabled         *bool                        `json:"enabled"`
		Host            *string                      `json:"host"`
		SourceDir       *string                      `json:"source_dir"`
		Port            *int                         `json:"port"`
		Username        *string                      `json:"username"`
		Password        *string                      `json:"password"`
		SSHKeyPath      *string                      `json:"ssh_key_path"`
		Bucket          *string                      `json:"bucket"`
		Region          *string                      `json:"region"`
		Endpoint        *string                      `json:"endpoint"`
		AccessKey       *string                      `json:"access_key"`
		SecretKey       *string                      `json:"secret_key"`
		KnownHosts      *[]string                    `json:"known_hosts"`
		VolumeUUID      *string                      `json:"volume_uuid"`
		VerifyOnWrite   *bool                        `json:"verify_on_write"`
		ClearSecret     *bool                        `json:"clear_secret"`
		Retention       *backupstore.RetentionPolicy `json:"retention"`
		Compression     *string                      `json:"compression"`
		ZstdLevel       *int                         `json:"zstd_level"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	var ttype *backupstore.TargetType
	if req.Type != nil {
		tt := backupstore.TargetType(*req.Type)
		ttype = &tt
	}
	// Load the existing secret + retention so a partial update (only a
	// name change, no credentials in the body) keeps them intact.
	existing := backupstore.TargetSecret{}
	var existingRetention backupstore.RetentionPolicy
	var current backupstore.Target
	if cur, ok := h.backupStore.GetTarget(id); ok {
		current = cur
		existing = cur.Secret
		existingRetention = cur.Retention
	}
	if req.Mode != nil && *req.Mode == "incremental" && ((req.Type != nil && *req.Type == string(backupstore.TargetPBS)) || (req.Type == nil && current.Type == backupstore.TargetPBS)) {
		jsonErr(w, http.StatusBadRequest, "incremental mode is not supported for PBS")
		return
	}
	clearSecret := req.ClearSecret != nil && *req.ClearSecret
	var opts *backupstore.TargetOptions
	if req.Host != nil || req.SourceDir != nil || req.Port != nil || req.Username != nil || req.Password != nil || req.SSHKeyPath != nil ||
		req.Bucket != nil || req.Region != nil || req.Endpoint != nil || req.AccessKey != nil || req.SecretKey != nil ||
		req.VolumeUUID != nil || req.KnownHosts != nil || req.VerifyOnWrite != nil || req.Retention != nil || clearSecret || req.VMTags != nil ||
		req.Compression != nil || req.ZstdLevel != nil || req.Repository != nil || req.Namespace != nil ||
		req.Fingerprint != nil || req.AuthID != nil || req.BackupID != nil || req.EncryptionKey != nil || req.ClearEncryption != nil {
		o := backupstore.TargetOptions{VolumeUUID: req.VolumeUUID, ClearSecret: clearSecret}
		o.Repository, o.Namespace, o.Fingerprint, o.AuthID, o.BackupID = current.Repository, current.Namespace, current.Fingerprint, current.AuthID, current.BackupID
		if req.Repository != nil {
			o.Repository = *req.Repository
		}
		if req.Namespace != nil {
			o.Namespace = *req.Namespace
		}
		if req.Fingerprint != nil {
			o.Fingerprint = *req.Fingerprint
		}
		if req.AuthID != nil {
			o.AuthID = *req.AuthID
		}
		if req.BackupID != nil {
			o.BackupID = *req.BackupID
		}
		o.EncryptionKey = resolvedSecret(req.EncryptionKey, existing.EncryptionKey)
		o.ClearEncryption = req.ClearEncryption != nil && *req.ClearEncryption
		if req.Host != nil {
			o.Host = strings.TrimSpace(*req.Host)
		}
		if req.SourceDir != nil {
			o.SourceDir = strings.TrimSpace(*req.SourceDir)
		}
		if req.Port != nil {
			o.Port = *req.Port
		}
		if req.Username != nil {
			o.Username = *req.Username
		}
		// Credential resolution: blank or masked → keep stored value.
		o.Password = resolvedSecret(req.Password, existing.Password)
		o.SSHKeyPath = resolvedSecret(req.SSHKeyPath, existing.SSHKeyPath)
		o.AccessKey = resolvedSecret(req.AccessKey, existing.AccessKey)
		o.SecretKey = resolvedSecret(req.SecretKey, existing.SecretKey)
		if req.Bucket != nil {
			o.Bucket = *req.Bucket
		}
		if req.Region != nil {
			o.Region = *req.Region
		}
		if req.Endpoint != nil {
			o.Endpoint = *req.Endpoint
		}
		if req.KnownHosts != nil {
			o.KnownHosts = req.KnownHosts
		}
		if req.VerifyOnWrite != nil {
			o.VerifyOnWrite = req.VerifyOnWrite
		}
		if req.Retention != nil {
			o.Retention = *req.Retention
		} else {
			o.Retention = existingRetention // partial update keeps retention
		}
		if req.VMTags != nil {
			o.VMTags = *req.VMTags
		}
		if req.Compression != nil {
			o.Compression = *req.Compression
		}
		if req.ZstdLevel != nil {
			o.ZstdLevel = *req.ZstdLevel
		}
		opts = &o
	}
	if h.browse != nil && opts != nil {
		h.browse.closeTarget(id)
	}
	t, err := h.backupStore.UpdateTarget(id, req.Name, req.Path, ttype, req.VMFilter, req.VMIDs, req.Enabled, opts)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonResp(w, status, map[string]any{"error": err.Error(), "code": code})
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.target.update", id, map[string]any{"encrypted": t.Encrypted}))
	}
	jsonResp(w, http.StatusOK, t)
}

// resolvedSecret applies V13-BCK-06 secret preservation to a single
// credential field. A nil pointer (field omitted) or a blank/masked
// value ("", "••••", "****", …) keeps the stored value; any other
// value is a real replacement. Masks are never stored.
func resolvedSecret(v *string, existing string) string {
	if v == nil {
		return existing
	}
	s := strings.TrimSpace(*v)
	if s == "" {
		return existing
	}
	if isSecretMask(s) {
		return existing
	}
	return s
}

// isSecretMask reports whether s looks like a masked credential
// placeholder rather than a real value.
func isSecretMask(s string) bool {
	for _, r := range s {
		if r != '•' && r != '*' {
			return false
		}
	}
	return len(s) > 0
}

func (h *Handler) DeleteBackupTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	if h.browse != nil {
		h.browse.closeTarget(id)
	}
	if err := h.backupStore.DeleteTarget(id); errors.Is(err, backupstore.ErrTargetBusy) {
		jsonErrCode(w, http.StatusConflict, "target_busy", err.Error())
		return
	} else if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.target.delete", id, nil))
	}
	jsonResp(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Schedules ---

type backupScheduleCreateRequest struct {
	Name     string `json:"name"`
	Cron     string `json:"cron"`
	TargetID string `json:"target_id"`
	Mode     string `json:"mode,omitempty"`
	// Verify restores each successful run once and boots it.
	Verify bool `json:"verify,omitempty"`
	// Enabled false leaves the schedule made and off.
	Enabled *bool `json:"enabled,omitempty"`
}

func (h *Handler) ListBackupSchedules(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"schedules": h.backupStore.ListSchedules()})
}

func (h *Handler) CreateBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	var req backupScheduleCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	sc, err := h.backupStore.CreateSchedule(req.Name, req.Cron, req.TargetID, req.Mode)
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Verify {
		if sc2, verr := h.backupStore.SetScheduleVerify(sc.ID, true); verr == nil {
			sc = sc2
		}
	}
	if req.Enabled != nil && !*req.Enabled {
		off, err := h.backupStore.UpdateSchedule(sc.ID, nil, nil, nil, req.Enabled, nil)
		if err != nil {
			_ = h.backupStore.DeleteSchedule(sc.ID)
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		sc = off
	}
	if h.backupRunner != nil {
		h.backupRunner.Reload()
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.schedule.create", sc.ID, map[string]any{"name": sc.Name, "mode": sc.Mode, "verify": sc.Verify}))
	}
	jsonResp(w, http.StatusCreated, sc)
}

func (h *Handler) UpdateBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	// All fields are pointers: nil = "don't change", *x = "set to x".
	// A4 fix for bug #4: matches the new UpdateTarget convention
	// so a future "edit schedule" UI doesn't have to special-case
	// boolean/zero values.
	var req struct {
		Name     *string `json:"name"`
		Cron     *string `json:"cron"`
		TargetID *string `json:"target_id"`
		Mode     *string `json:"mode"`
		Enabled  *bool   `json:"enabled"`
		Verify   *bool   `json:"verify"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	sc, err := h.backupStore.UpdateSchedule(id, req.Name, req.Cron, req.TargetID, req.Enabled, req.Mode)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonResp(w, status, map[string]any{"error": err.Error(), "code": code})
		return
	}
	if req.Verify != nil {
		sc, _ = h.backupStore.SetScheduleVerify(id, *req.Verify)
	}
	if h.backupRunner != nil {
		h.backupRunner.Reload()
	}
	jsonResp(w, http.StatusOK, sc)
}

// RunBackupSchedule runs one schedule now, with the same effects as a cron tick
// (including restore verification when the schedule asks for it).
func (h *Handler) RunBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil || h.backupRunner == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup subsystem not initialized")
		return
	}
	id := chiURLParam(r, "id")
	sc, ok := h.backupStore.GetSchedule(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "schedule not found")
		return
	}
	job, err := h.backupRunner.RunOnceAsync(sc.TargetID, sc.ID)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonResp(w, status, map[string]any{"job": job, "error": err.Error(), "code": code})
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.schedule.run", sc.ID, map[string]any{"job_id": job.ID}))
	}
	jsonResp(w, http.StatusAccepted, map[string]any{"job": job})
}

func (h *Handler) DeleteBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	if err := h.backupStore.DeleteSchedule(id); err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.backupRunner != nil {
		h.backupRunner.Reload()
	}
	jsonResp(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Jobs ---

func (h *Handler) ListBackupJobs(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"jobs": h.backupStore.ListJobs(50)})
}

// --- Backups (files on disk) ---

func (h *Handler) ListBackupsOnTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	defer release()
	files, err := backupstore.ListBackupsOnTarget(t)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// V13-BCK-04: attach the persisted last-verification outcome
	// (last_verified + sha256 / last_verify_error) to every file so
	// the Files tab renders verification state without a second call.
	files = h.backupStore.AttachVerified(files)
	// Include the stable "latest configuration" snapshot, if any,
	// so the UI can show it separately from per-VM archives.
	config, hasConfig, err := backupstore.LatestConfigInfo(t)
	if err != nil {
		// Non-fatal: the backups list is the important part.
		config = backupstore.BackupFile{}
		hasConfig = false
	} else if hasConfig {
		attached := h.backupStore.AttachVerified([]backupstore.BackupFile{config})
		config = attached[0]
	}
	resp := map[string]any{"backups": files}
	if hasConfig {
		resp["config"] = config
	}
	jsonResp(w, http.StatusOK, resp)
}

// BackupNowRequest is the body for POST /api/backup/targets/{id}/run.
type BackupNowRequest struct{}

// BackupNow triggers a manual backup. The target may be the URL
// param id; if empty, the default target is used.
//
// The HTTP status is mapped from the runner's sentinel errors:
//
//	ErrTargetNotFound        → 404
//	ErrTargetDisabled        → 409
//	ErrTargetPathUnwritable  → 400
//	anything else            → 500
//
// The job is returned in the body on every error path so the UI
// can still render what was attempted.
func (h *Handler) BackupNow(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil || h.backupRunner == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup subsystem not initialized")
		return
	}
	id := chiURLParam(r, "id")
	if id == "" {
		id = "default"
	}
	job, err := h.backupRunner.RunOnceAsync(id, "")
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonResp(w, status, map[string]any{"job": job, "error": err.Error(), "code": code})
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.run_started", id, map[string]any{"job_id": job.ID}))
	}
	jsonResp(w, http.StatusAccepted, map[string]any{"job": job})
}

// useTarget returns a target that nobody can edit or delete until release is
// called. When ok is false the request has been answered.
func (h *Handler) useTarget(w http.ResponseWriter, id string) (t backupstore.Target, release func(), ok bool) {
	t, release, err := h.backupStore.UseTarget(id)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonErrCode(w, status, code, err.Error())
		return t, nil, false
	}
	return t, release, true
}

// backupErrorStatus turns a runner/store error into the right
// HTTP status and a stable "code" string the UI can switch on.
// Centralised so every backup endpoint (BackupNow, RestoreBackup,
// future) maps errors identically.
func backupErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, backupstore.ErrTargetNotFound):
		return http.StatusNotFound, "target_not_found"
	case errors.Is(err, backupstore.ErrTargetDisabled):
		return http.StatusConflict, "target_disabled"
	case errors.Is(err, backupstore.ErrTargetBusy):
		return http.StatusConflict, "target_busy"
	case errors.Is(err, diskstate.ErrMountExists):
		return http.StatusConflict, "mount_exists"
	case errors.Is(err, backupstore.ErrShareDown):
		return http.StatusServiceUnavailable, "share_down"
	case errors.Is(err, backupstore.ErrScheduleNotFound):
		return http.StatusNotFound, "schedule_not_found"
	case errors.Is(err, backupstore.ErrInvalidCron):
		return http.StatusBadRequest, "invalid_cron"
	case errors.Is(err, backupstore.ErrInvalidPBS):
		return http.StatusBadRequest, "invalid_pbs"
	case errors.Is(err, backupstore.ErrTargetPathUnwritable):
		return http.StatusBadRequest, "target_path_unwritable"
	case errors.Is(err, backupstore.ErrDiskFull):
		return http.StatusInsufficientStorage, "disk_full"
	default:
		return http.StatusInternalServerError, "internal_error"
	}
}

// VerifyBackup kicks off an ASYNC sha256 verification of a backup
// file and returns 202 immediately (V13-BCK-04). Re-reading a
// multi-GB archive must never block the API request goroutine, so the
// hash is computed in a background goroutine and the outcome is
// persisted to the store's verified.json — it surfaces on the next
// files listing as last_verified / sha256 / last_verify_error, which
// the frontend polls to close the loop.
func (h *Handler) VerifyBackup(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		jsonErr(w, http.StatusBadRequest, "filename query param required")
		return
	}
	// Light traversal guard (the config snapshot lives under a
	// "config/" prefix, so the strict archive-name validator does not
	// apply here).
	if !filepath.IsLocal(filename) {
		jsonErr(w, http.StatusBadRequest, "invalid filename")
		return
	}
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	go func() {
		defer safego.Recover("backup_verify")
		defer release()
		if err := h.backupStore.VerifyAndRecordBackup(t, filename); err != nil {
			slog.Warn("backup verification failed", "target", t.ID, "filename", filename, "err", err)
		}
	}()
	jsonResp(w, http.StatusAccepted, map[string]any{"status": "verifying", "filename": filename})
}

// ReconcileBackupTarget compares the files on disk/storage against the store's jobs index.
// If query param ?apply=true, it adopts orphans and cleans ghost records.
func (h *Handler) ReconcileBackupTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	tgt, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	defer release()
	apply := r.URL.Query().Get("apply") == "true" || r.URL.Query().Get("apply") == "1"
	report, err := h.backupStore.Reconcile(tgt, apply)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "reconcile failed: "+err.Error())
		return
	}
	jsonResp(w, http.StatusOK, report)
}

// PruneBackupTarget runs the retention engine immediately on a target,
// deleting old runs according to the target's RetentionPolicy.
func (h *Handler) PruneBackupTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	tgt, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	defer release()
	if !tgt.Retention.Enabled() {
		jsonErr(w, http.StatusBadRequest, "no retention policy configured on this target")
		return
	}
	removed, err := backupstore.ApplyRetention(h.backupStore, tgt)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "retention error: "+err.Error())
		return
	}
	h.audit.Log(auditFor(r, "backup.prune", id, map[string]interface{}{
		"target":  tgt.Name,
		"removed": removed,
	}))
	jsonResp(w, http.StatusOK, map[string]interface{}{
		"status":  "pruned",
		"removed": removed,
	})
}

// ListBackupChains returns the incremental backup chains for a target.
func (h *Handler) ListBackupChains(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	tgt, ok := h.backupStore.GetTarget(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "target not found")
		return
	}
	cs := backupstore.NewChainStore(h.cfg.DataDir, tgt.ID)
	chains, err := cs.Load()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "load chains: "+err.Error())
		return
	}
	if chains == nil {
		chains = []*backupstore.Chain{}
	}
	backupstore.SortChainsByUpdatedAt(chains)
	jsonResp(w, http.StatusOK, map[string]any{"chains": chains})
}

// DeleteBackupChain removes an entire incremental chain for a VM.
// It first deletes the libvirt checkpoints (and their dirty bitmaps)
// to prevent orphan bitmaps from accumulating in QEMU, then removes
// the local chain record. Checkpoint deletion failures are logged but
// do not abort the operation: the local record is the source of truth
// for retention, and orphan bitmaps can be detected in a future audit.
func (h *Handler) DeleteBackupChain(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chi.URLParam(r, "id")
	vmID := chi.URLParam(r, "vmid")
	tgt, ok := h.backupStore.GetTarget(id)
	if !ok {
		jsonErr(w, http.StatusNotFound, "target not found")
		return
	}
	unlock, err := h.backupStore.TryLockTarget(tgt.ID)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonErrCode(w, status, code, err.Error())
		return
	}
	defer unlock()
	cs := backupstore.NewChainStore(h.cfg.DataDir, tgt.ID)

	// Delete libvirt checkpoints first to release dirty bitmaps.
	chain, err := cs.GetChain(vmID)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "load chain: "+err.Error())
		return
	}
	if chain != nil {
		for _, entry := range chain.Entries {
			if entry.Name == "" {
				continue
			}
			if derr := h.backupRunner.DeleteCheckpoint(vmID, entry.Name); derr != nil {
				// Log but do not abort: the local record is the source
				// of truth for retention; orphan bitmaps are detectable.
				slog.Warn("checkpoint_delete_failed", "vm", vmID, "checkpoint", entry.Name, "err", derr)
			}
		}
	}

	deleted, err := cs.DeleteChain(vmID)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "delete chain: "+err.Error())
		return
	}
	if !deleted {
		jsonErr(w, http.StatusNotFound, "chain not found")
		return
	}
	jsonResp(w, http.StatusOK, map[string]any{"deleted": true})
}

// ListCheckpoints returns the libvirt checkpoint names for a VM.
// This is the source of truth from libvirt itself, complementing
// the local chains.json which tracks backup file lineage.
func (h *Handler) ListCheckpoints(w http.ResponseWriter, r *http.Request) {
	if h.backupRunner == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup runner not initialized")
		return
	}
	vmID := chi.URLParam(r, "vmid")
	// A missing VM would otherwise surface as a raw virsh failure below.
	if _, err := h.compute.GetDomain(vmID); err != nil {
		if isNotFoundError(err) {
			jsonErr(w, http.StatusNotFound, err.Error())
			return
		}
		jsonErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	names, err := h.backupRunner.ListCheckpoints(vmID)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "list checkpoints: "+err.Error())
		return
	}
	if names == nil {
		names = []string{}
	}
	jsonResp(w, http.StatusOK, map[string]any{"checkpoints": names})
}

// RestoreBackup extracts a backup archive into a fresh directory.
// Phase II accepts two request shapes:
//
//	{"filename": "webkvm-...-vm-1.tar.zst"}    — single file
//	{"run": "20260625T120000.000000000Z-aabbcc"} — every file in
//	                                               that backup run
//
// The handler passes the request's context so a client disconnect
// aborts the tar. Sentinel errors from the runner are mapped to
// the right HTTP status (see backupErrorStatus).
func (h *Handler) RestoreBackup(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	var req struct {
		Filename string `json:"filename"`
		Run      string `json:"run"`
		// Config restores the stable "latest configuration"
		// snapshot (config/webkvm-config-latest.tar.zst).
		Config bool `json:"config"`
		// Files is accepted in addition to Filename/Run
		// so future clients can pass an explicit list. For
		// now, only the first entry is used; the others
		// are ignored. This is here so a Phase III UI
		// that wants a checkbox list doesn't need a
		// breaking change.
		Files []string `json:"files"`
		// Checkpoint restores an incremental backup chain to a
		// specific libvirt checkpoint (point-in-time restore).
		Checkpoint string `json:"checkpoint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if req.Filename == "" && req.Run == "" && len(req.Files) == 0 && !req.Config && req.Checkpoint == "" {
		jsonErr(w, http.StatusBadRequest, "filename, run, files, config, or checkpoint is required")
		return
	}
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()

	// op runs the restore with a progress callback. Bulk restores
	// (a whole run, the config snapshot, explicit files) can take
	// minutes on multi-GB archives, so the actual work happens in
	// a background job and the handler returns 202 immediately —
	// the UI polls /api/backup/jobs and renders a live bar.
	op := func(onProg func(int, string, map[string]any)) (backupstore.RestoreResult, error) {
		if req.Checkpoint == "" {
			defer h.backupStore.LockTarget(t.ID)()
		}
		switch {
		case req.Checkpoint != "":
			// Point-in-time restore: flatten the incremental chain
			// to the specified checkpoint. The runner handles the
			// full qemu-img sequence (staging → rebase → convert →
			// verify → publish) and returns the final flat image path.
			// We need the VM ID from the chain store to locate the chain.
			cs := backupstore.NewChainStore(h.cfg.DataDir, t.ID)
			chains, err := cs.Load()
			if err != nil {
				return backupstore.RestoreResult{}, fmt.Errorf("load chains: %w", err)
			}
			// Find which VM owns this checkpoint.
			var vmID string
			for _, c := range chains {
				for _, e := range c.Entries {
					if e.Name == req.Checkpoint {
						vmID = c.VMID
						break
					}
				}
				if vmID != "" {
					break
				}
			}
			if vmID == "" {
				return backupstore.RestoreResult{}, fmt.Errorf("checkpoint %q not found in any chain", req.Checkpoint)
			}
			// Progress callback is a no-op for now; the runner logs internally.
			_ = onProg
			restoredPath, rerr := h.backupRunner.RestoreCheckpoint(context.Background(), t, vmID, req.Checkpoint)
			if rerr != nil {
				return backupstore.RestoreResult{}, rerr
			}
			return backupstore.RestoreResult{Destination: restoredPath}, nil
		case req.Run != "":
			return h.backupStore.RestoreIndexedRun(context.Background(), t, req.Run, h.cfg.DataDir, onProg)
		case req.Config:
			// Restore the stable config snapshot: extract from
			// the config/ subdirectory using its basename.
			cfgTarget := t
			cfgTarget.Path = filepath.Join(t.Path, "config")
			return h.backupStore.RestoreFiles(context.Background(), cfgTarget, "", h.cfg.DataDir,
				[]string{"webkvm-config-latest.tar.zst"}, onProg)
		case req.Filename != "":
			return h.backupStore.RestoreFiles(context.Background(), t, "", h.cfg.DataDir,
				[]string{req.Filename}, onProg)
		default:
			return h.backupStore.RestoreFiles(context.Background(), t, "", h.cfg.DataDir, req.Files, onProg)
		}
	}

	job := backupstore.Job{
		TargetID:  id,
		Filename:  req.Filename,
		StartedAt: time.Now().UTC(),
		Status:    "running",
		Progress:  1,
		Stage:     "restore_preparing",
	}
	job, err := h.backupStore.RecordJob(job)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "record job: "+err.Error())
		return
	}

	started = true
	go func() {
		defer safego.Recover("backup_op")
		defer release()
		defer h.backupStore.FailJobOnPanic(job.ID)
		// j is a copy so the response's serialization of `job`
		// doesn't race with the goroutine's mutations.
		j := job
		res, rerr := op(func(pct int, stage string, vars map[string]any) {
			j.Progress = pct
			j.Stage = stage
			j.StageVars = vars
			_ = h.backupStore.UpdateJob(j)
		})
		if rerr != nil {
			j.Status = "error"
			j.Error = rerr.Error()
			j.Progress = 100
			j.Stage = "failed"
			j.StageVars = nil
			j.EndedAt = time.Now().UTC()
			_ = h.backupStore.UpdateJob(j)
			if h.audit != nil {
				h.audit.Log(auditFor(r, "backup.restore_failed", "unknown", map[string]any{
					"target": id,
					"error":  rerr.Error(),
				}))
			}
			return
		}
		j.Status = "success"
		j.Progress = 100
		j.Stage = "done"
		j.StageVars = nil
		j.Destination = res.Destination
		j.EndedAt = time.Now().UTC()
		_ = h.backupStore.UpdateJob(j)
		if h.audit != nil {
			h.audit.Log(auditFor(r, "backup.restore", id, map[string]any{
				"to":         res.Destination,
				"file_count": len(res.Files),
			}))
		}
	}()

	jsonResp(w, http.StatusAccepted, map[string]any{
		"status": "restoring",
		"job_id": job.ID,
	})
}

// RestoreAsVM is the operator-friendly restore: it takes a backup
// archive already on the target's directory and creates a new VM
// in libvirt from it — exactly what POST /api/vms/import does for
// a freshly uploaded archive, but without the re-upload round-trip.
//
// Request body:
//
//	{
//	  "filename": "webkvm-host-20260626T152618-...-7be64cc4-....tar.zst",
//	  "vm":       "7be64cc4-...",         // only PBS: which VM of the run
//	  "name":     "ubuntu-1-restored",   // optional; default derived
//	  "pool":     "webkvm-disks"          // optional; default config.DiskPoolName
//	}
//
// The new VM is registered in libvirt with the domain XML and
// disk from the archive. The response includes the new VM's uuid
// and resolved name. The source archive is NOT deleted; the
// operator can keep it as an additional safety copy or remove it
// from the Files tab when ready.
//
// This handler is the fix for the "Restore button just extracts
// to a dir, doesn't actually restore" UX bug surfaced in the v4
// release: the old POST /restore endpoint kept its extract-only
// semantics (moved to the legacy code path) and a new endpoint
// with import-like semantics was added.
func selectPBSVMArchive(files []string, suffix, name string) (string, error) {
	var candidates, names []string
	for _, file := range files {
		if !backupstore.ValidBackupFilename(file) || backupstore.RunSuffixFromFilename(file) != suffix {
			continue
		}
		_, vm, ok := strings.Cut(file, "-"+suffix+"-")
		if !ok {
			continue
		}
		switch {
		case strings.HasSuffix(vm, ".tar.zst"):
			vm = strings.TrimSuffix(vm, ".tar.zst")
		case strings.HasSuffix(vm, ".tar.gz"):
			vm = strings.TrimSuffix(vm, ".tar.gz")
		default:
			continue
		}
		if vm == "config" || (name != "" && vm != name) {
			continue
		}
		candidates, names = append(candidates, file), append(names, vm)
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	if len(candidates) == 0 {
		return "", errors.New("no matching VM archive in PBS run")
	}
	return "", &pbsSeveralVMsError{names}
}

// restorePBSArchive picks the instance to restore. Its new name also selects it
// when a run holds several, as it did before the vm field existed.
func restorePBSArchive(files []string, suffix, vm, newName string) (string, error) {
	file, err := selectPBSVMArchive(files, suffix, vm)
	var several *pbsSeveralVMsError
	if errors.As(err, &several) && slices.Contains(several.names, newName) {
		return selectPBSVMArchive(files, suffix, newName)
	}
	return file, err
}

func pbsPickErr(w http.ResponseWriter, err error) {
	var several *pbsSeveralVMsError
	if errors.As(err, &several) {
		jsonResp(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "restore_pick_vm", "choices": several.names})
		return
	}
	jsonErr(w, http.StatusBadRequest, err.Error())
}

// pbsSeveralVMsError lists the instances of a PBS run that holds more than one.
type pbsSeveralVMsError struct{ names []string }

func (e *pbsSeveralVMsError) Error() string {
	return "multiple VM archives in PBS run; specify the VM name"
}

func (h *Handler) RestoreAsVM(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	if h.compute == nil {
		jsonErr(w, http.StatusServiceUnavailable, "compute backend not initialized")
		return
	}
	id := chiURLParam(r, "id")
	var req struct {
		Filename  string `json:"filename"`
		VM        string `json:"vm"` // which one, when the backup holds several
		Name      string `json:"name"`
		Pool      string `json:"pool"`
		Network   string `json:"network"`
		VCPUs     int    `json:"vcpus"`
		RAMMB     int    `json:"ram_mb"`
		Autostart *bool  `json:"autostart"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if req.Filename == "" {
		jsonErr(w, http.StatusBadRequest, "filename is required")
		return
	}
	// req.Name and req.Network are spliced into the restored domain's
	// XML by the importer, so they must be constrained to the same
	// libvirt-safe charset as a normal VM name to prevent XML/QEMU-arg
	// injection (an unescaped value could break out of a <name> or
	// <source network='...'/> element).
	req.Name = strings.TrimSpace(req.Name)
	if req.Name != "" {
		if err := validateVMName(req.Name); err != nil {
			jsonErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	req.Network = strings.TrimSpace(req.Network)
	if req.Network != "" {
		if err := validateVMName(req.Network); err != nil {
			jsonErr(w, http.StatusBadRequest, "invalid network: "+err.Error())
			return
		}
	}
	poolExplicit := strings.TrimSpace(req.Pool) != ""
	if req.Pool == "" {
		req.Pool = config.DiskPoolName
	}
	purpose, found := h.lookupPoolPurpose(req.Pool)
	containerPool := found && compute.HasPurpose(purpose, compute.PoolPurposeContainer)
	if !found || (!containerPool && !compute.HasPurpose(purpose, compute.PoolPurposeDisk)) {
		jsonErr(w, http.StatusBadRequest, fmt.Sprintf("pool %q cannot store virtual machines or containers", req.Pool))
		return
	}
	importOpts := compute.ImportOpts{
		Admin:     h.mediaScope(r).Admin,
		Network:   req.Network,
		VCPUs:     req.VCPUs,
		RAMMB:     req.RAMMB,
		Autostart: req.Autostart,
	}
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	cleanup := release
	cleanupInHandler := true
	defer func() {
		if cleanupInHandler {
			cleanup()
		}
	}()
	// ValidBackupFilename also enforces the regex shape, so a
	// caller can't pass "../../etc/passwd" and have us open
	// something outside the target's directory.
	if t.Type != backupstore.TargetPBS && !backupstore.ValidBackupFilename(req.Filename) {
		jsonErr(w, http.StatusBadRequest, "invalid filename format")
		return
	}
	doneRun, err := h.backupStore.UseRun(t.ID, req.Filename)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonErrCode(w, status, code, err.Error())
		return
	}
	releaseTarget := release
	release = func() { doneRun(); releaseTarget() }
	cleanup = release
	withoutWriteTimeout(w) // a remote backup is downloaded before answering
	sourcePath := filepath.Join(t.Path, req.Filename)
	sourceFilename := req.Filename
	staged := func(remove func()) func() { return func() { remove(); release() } }
	if t.Type == backupstore.TargetPBS {
		suffix := backupstore.RunSuffixFromFilename(req.Filename)
		if suffix == "" {
			jsonErr(w, http.StatusBadRequest, "invalid PBS backup filename")
			return
		}
		// Ask which VM before downloading the run, if its job is still known.
		for _, j := range h.backupStore.ListJobs(0) {
			if j.TargetID == t.ID && j.RunSuffix == suffix && len(j.Filenames) > 0 {
				if _, err := restorePBSArchive(j.Filenames, suffix, req.VM, req.Name); err != nil {
					pbsPickErr(w, err)
					return
				}
			}
		}
		dir, picks, remove, err := backupstore.StagePBSRun(t, suffix, h.cfg.DataDir)
		if err != nil {
			jsonErr(w, http.StatusInternalServerError, "stage PBS backup: "+err.Error())
			return
		}
		sourceFilename, err = restorePBSArchive(picks, suffix, req.VM, req.Name)
		if err != nil {
			remove()
			pbsPickErr(w, err)
			return
		}
		sourcePath = filepath.Join(dir, sourceFilename)
		cleanup = staged(remove)
	} else if t.Type == backupstore.TargetSFTP || t.Type == backupstore.TargetS3 {
		local, _, remove, err := backupstore.StageFileForRestore(t, req.Filename, h.cfg.DataDir)
		if err != nil {
			jsonErr(w, http.StatusInternalServerError, "stage remote backup: "+err.Error())
			return
		}
		sourcePath = local
		cleanup = staged(remove)
	}
	fi, err := os.Stat(sourcePath)
	if err != nil {
		if os.IsNotExist(err) {
			jsonErr(w, http.StatusNotFound, "backup file not found on target")
			return
		}
		jsonErr(w, http.StatusInternalServerError, "stat backup: "+err.Error())
		return
	}

	// Pre-flight free-space check: the disk inside the archive is
	// at least as large as the compressed file we're about to
	// stream into the destination pool. Fail fast with a clear
	// message instead of a half-written qcow2.
	if poolPath, perr := h.compute.GetPoolPath(req.Pool); perr == nil {
		var st syscall.Statfs_t
		if serr := syscall.Statfs(poolPath, &st); serr == nil {
			free := int64(st.Bavail) * int64(st.Bsize)
			if fi.Size() > free {
				jsonErr(w, http.StatusInsufficientStorage,
					fmt.Sprintf("not enough free space in pool %s: need ~%d bytes, have %d", req.Pool, fi.Size(), free))
				return
			}
		}
	}

	// Quota check: a restore-as-VM creates a new VM for the calling
	// user (admins exempt). Estimate resources from the request / file.
	if owner, role, _ := audit.FromRequest(r); role != models.RoleAdmin {
		vcpus := req.VCPUs
		if vcpus == 0 {
			vcpus = 2
		}
		ram := req.RAMMB
		if ram == 0 {
			ram = 2048
		}
		diskGB := bytesToGB(fi.Size())
		u, uerr := h.userStore.Get(owner)
		if uerr != nil {
			jsonErr(w, http.StatusUnauthorized, "user not found")
			return
		}
		if err := assertPoolAllowed(u, req.Pool); err != nil {
			jsonErr(w, http.StatusForbidden, err.Error())
			return
		}
		if req.Network != "" {
			if err := assertNetworkAllowed(u, req.Network); err != nil {
				jsonErr(w, http.StatusForbidden, err.Error())
				return
			}
		}
		if err := h.checkQuota(owner, 1, int64(vcpus), int64(ram), diskGB); err != nil {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
		if err := h.checkDiskQuota(owner, map[string]int64{req.Pool: diskGB}); err != nil {
			jsonErr(w, http.StatusConflict, err.Error())
			return
		}
	}

	job := backupstore.Job{
		TargetID:  id,
		Filename:  req.Filename,
		StartedAt: time.Now().UTC(),
		Status:    "running",
		Progress:  1,
		Stage:     "restore_preparing",
	}
	job, err = h.backupStore.RecordJob(job)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, "record job: "+err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "vm.restore", "pending", map[string]any{
			"action":   "start",
			"target":   id,
			"filename": req.Filename,
			"size":     fi.Size(),
			"pool":     req.Pool,
			"name":     req.Name,
		}))
	}

	cleanupInHandler = false
	go func() {
		defer safego.Recover("backup_import")
		defer h.backupStore.FailJobOnPanic(job.ID)
		defer cleanup()
		// j is a copy so the response's serialization of `job`
		// doesn't race with the goroutine's mutations.
		j := job
		opts := importOpts
		opts.SourceSize = fi.Size()
		opts.OnProgress = func(pct int, stage string, vars map[string]any) {
			j.Progress = pct
			j.Stage = stage
			j.StageVars = vars
			_ = h.backupStore.UpdateJob(j)
		}
		var uuid, resolvedName string
		var warnings []string
		ierr := h.backupStore.CheckRestoreChecksum(t.ID, sourceFilename, sourcePath)
		if ierr == nil {
			var removePlain func()
			sourcePath, removePlain, ierr = backupstore.PlainArchive(t, sourcePath, h.dataDir())
			defer removePlain()
		}
		if ierr == nil {
			ierr = backupstore.CheckRestoreArchive(sourcePath, sourceFilename)
		}
		// Only the verified, decrypted archive identifies the backend reliably.
		pool := req.Pool
		poolIsContainer := containerPool
		if ierr == nil {
			isIncusArchive := compute.IsIncusBackupArchive(sourcePath)
			if !poolExplicit && isIncusArchive && !poolIsContainer {
				if cp := h.firstContainerPoolName(); cp != "" {
					pool, poolIsContainer = cp, true
				}
			}
			if poolIsContainer && !isIncusArchive {
				ierr = fmt.Errorf("pool %q requires an Incus backup", pool)
			} else if !poolIsContainer && isIncusArchive {
				ierr = fmt.Errorf("pool %q stores virtual machine disks; choose a container pool for this Incus backup", pool)
			}
		}
		if ierr == nil {
			uuid, resolvedName, warnings, _, ierr = h.importLocalArchive(
				sourcePath, sourceFilename, fi.Size(),
				strings.TrimSpace(req.Name), pool, false, opts, vzdump.NetPlan{},
			)
		}
		if ierr != nil {
			j.Status = "error"
			j.Error = ierr.Error()
			j.Progress = 100
			j.Stage = "failed"
			j.StageVars = nil
			j.EndedAt = time.Now().UTC()
			_ = h.backupStore.UpdateJob(j)
			if h.audit != nil {
				h.audit.Log(auditFor(r, "vm.restore_failed", "unknown", map[string]any{
					"target":   id,
					"filename": req.Filename,
					"error":    ierr.Error(),
				}))
			}
			return
		}
		// The archive's metadata is kept verbatim: never let it carry
		// the admin-only Shared flag into the restored VM.
		_, _ = h.compute.UpdateVMMeta(uuid, importedMetaUpdate(""))
		j.Status = "success"
		j.Progress = 100
		j.Stage = "done"
		j.StageVars = nil
		j.VMID = uuid
		j.VMName = resolvedName
		for _, warning := range warnings {
			j.Notes = append(j.Notes, backupstore.JobNote{Code: "restore_warning", VMID: uuid, Detail: warning})
		}
		j.EndedAt = time.Now().UTC()
		_ = h.backupStore.UpdateJob(j)
		if h.audit != nil {
			h.audit.Log(auditFor(r, "vm.restore", uuid, map[string]any{
				"action":   "done",
				"target":   id,
				"filename": req.Filename,
				"name":     resolvedName,
				"size":     fi.Size(),
				"warnings": len(warnings),
			}))
		}
	}()

	jsonResp(w, http.StatusAccepted, map[string]any{
		"status":   "restoring",
		"job_id":   job.ID,
		"target":   id,
		"filename": req.Filename,
	})
}

// TestBackupTarget verifies that a target's destination is
// reachable and writable WITHOUT saving it. The body is the same as
// CreateBackupTarget. For local/NFS/SMB targets it probes the path;
// for SFTP it actually dials the remote host. Used by the "Test"
// button in the Add Target dialog. A share that WebKVM mounts is mounted
// somewhere else for a moment.
func (h *Handler) TestBackupTarget(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	var req backupTargetCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	// The form of an existing target does not know its secrets.
	if cur, ok := h.backupStore.GetTarget(req.ID); ok {
		req.Password = resolvedSecret(&req.Password, cur.Secret.Password)
		req.SSHKeyPath = resolvedSecret(&req.SSHKeyPath, cur.Secret.SSHKeyPath)
		req.AccessKey = resolvedSecret(&req.AccessKey, cur.Secret.AccessKey)
		req.SecretKey = resolvedSecret(&req.SecretKey, cur.Secret.SecretKey)
		req.EncryptionKey = resolvedSecret(&req.EncryptionKey, cur.Secret.EncryptionKey)
	}
	ttype := backupstore.TargetType(req.Type)
	if share := ttype == backupstore.TargetNFS || ttype == backupstore.TargetSMB; share && strings.TrimSpace(req.Host) != "" {
		msg, err := backupstore.TestShare(backupstore.Target{
			Type: ttype, Host: strings.TrimSpace(req.Host), SourceDir: strings.TrimSpace(req.SourceDir),
			Username: req.Username, Secret: backupstore.TargetSecret{Password: req.Password},
		})
		if err != nil {
			msg = err.Error()
		}
		jsonResp(w, http.StatusOK, map[string]any{"ok": err == nil, "message": msg})
		return
	}
	if ttype == backupstore.TargetPBS {
		t := backupstore.Target{Repository: req.Repository, Namespace: req.Namespace, Fingerprint: req.Fingerprint, AuthID: req.AuthID, BackupID: req.BackupID, Secret: backupstore.TargetSecret{Password: req.Password, EncryptionKey: req.EncryptionKey}}
		msg, err := backupstore.TestPBS(t)
		if err != nil {
			jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		jsonResp(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	if ttype == backupstore.TargetSFTP {
		if req.Host == "" {
			jsonErr(w, http.StatusBadRequest, "host is required")
			return
		}
		if req.Username == "" {
			jsonErr(w, http.StatusBadRequest, "username is required")
			return
		}
		msg, err := backupstore.TestSFTP(req.Host, req.Port, req.Username, req.Password, req.SSHKeyPath, req.Path, req.KnownHosts)
		if err != nil {
			jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		jsonResp(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	if ttype == backupstore.TargetS3 {
		if req.Bucket == "" {
			jsonErr(w, http.StatusBadRequest, "bucket is required")
			return
		}
		msg, err := backupstore.TestS3(req.Endpoint, req.Region, req.Bucket, req.AccessKey, req.SecretKey, req.Path)
		if err != nil {
			jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		jsonResp(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
		return
	}
	if req.Path == "" {
		jsonErr(w, http.StatusBadRequest, "path is required")
		return
	}
	if strings.Contains(req.Path, "..") {
		jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": "invalid path: traversal not allowed"})
		return
	}
	if err := backupstore.ValidateTargetPath(req.Path, h.cfg.DataDir); err != nil {
		jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	// Local/NFS/SMB: probe the path for existence + writability.
	if err := os.MkdirAll(req.Path, 0o755); err != nil { // lgtm[go/path-injection] - validated above
		jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": "cannot create path: " + err.Error()})
		return
	}
	probe := filepath.Join(req.Path, ".webkvm-test") // lgtm[go/path-injection] - req.Path validated above
	if rel, rerr := filepath.Rel(req.Path, probe); rerr != nil || strings.HasPrefix(rel, "..") || rel == ".." {
		jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": "invalid probe path"})
		return
	}
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil { // lgtm[go/path-injection]
		jsonResp(w, http.StatusOK, map[string]any{"ok": false, "message": "path not writable: " + err.Error()})
		return
	}
	_ = os.Remove(probe) // lgtm[go/path-injection]
	jsonResp(w, http.StatusOK, map[string]any{"ok": true, "message": "path exists and is writable"})
}

// DeleteBackupRun removes every archive in a single run from a
// target. The run suffix is the "<ts26>-<randHex>" portion shared by
// all files in a backup run.
func (h *Handler) DeleteBackupRun(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	suffix := chiURLParam(r, "suffix")
	if suffix == "" {
		jsonErr(w, http.StatusBadRequest, "run suffix is required")
		return
	}
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	defer release()
	removed, err := h.backupStore.RemoveBackupRun(t, suffix)
	if errors.Is(err, backupstore.ErrTargetBusy) {
		jsonErrCode(w, http.StatusConflict, "target_busy", err.Error())
		return
	}
	if err != nil {
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.run.delete", id, map[string]any{"run": suffix, "removed": removed}))
	}
	jsonResp(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

// DeleteBackupConfig removes the stable "latest configuration"
// snapshot for a target. The per-run config tars are untouched.
func (h *Handler) DeleteBackupConfig(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	defer release()
	unlock, err := h.backupStore.TryLockTarget(t.ID)
	if err != nil {
		status, code := backupErrorStatus(err)
		jsonErrCode(w, status, code, err.Error())
		return
	}
	defer unlock()
	if err := backupstore.DeleteBackupConfig(t); err != nil {
		if os.IsNotExist(err) {
			jsonErr(w, http.StatusNotFound, "config snapshot not found")
			return
		}
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.config.delete", id, nil))
	}
	jsonResp(w, http.StatusOK, map[string]bool{"ok": true})
}

// DeleteBackupFile removes one archive that is not part of an incremental chain.
func (h *Handler) DeleteBackupFile(w http.ResponseWriter, r *http.Request) {
	if h.backupStore == nil {
		jsonErr(w, http.StatusServiceUnavailable, "backup store not initialized")
		return
	}
	id := chiURLParam(r, "id")
	filename := chiURLParam(r, "filename")
	if filename == "" {
		jsonErr(w, http.StatusBadRequest, "filename is required")
		return
	}
	t, release, ok := h.useTarget(w, id)
	if !ok {
		return
	}
	defer release()
	if err := h.backupStore.RemoveBackupFile(t, filename); err != nil {
		if errors.Is(err, backupstore.ErrTargetBusy) {
			jsonErrCode(w, http.StatusConflict, "target_busy", err.Error())
			return
		}
		// 404 for missing file is more useful to the UI than 500:
		// the file may have been deleted from another tab, and
		// the user just wants a quiet refresh.
		if os.IsNotExist(err) {
			jsonErr(w, http.StatusNotFound, "file not found")
			return
		}
		jsonErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.audit != nil {
		h.audit.Log(auditFor(r, "backup.file.delete", id, map[string]any{"filename": filename}))
	}
	jsonResp(w, http.StatusOK, map[string]bool{"ok": true})
}
