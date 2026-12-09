# RUNBOOK: Security Model and Auditing

[**English**](SECURITY-MODEL.md) • [**Español**](SECURITY-MODEL.es.md)

Purpose: Document the security architecture of WebKVM, where operational activities are recorded, and how administrators audit the system. Complements [SECURITY.md](../../SECURITY.md).

---

## 1. Authentication and Authorization

- **Sessions**: Signed JWT (`JWT_SECRET`). Roles: `admin`, `operator`, `viewer`. Protected by `RequireRole`/`RequireAtLeast` middleware in `internal/api`.
- **Live role**: the JWT middleware re-reads the caller's role from the user store on every request (and for console tickets), so demoting an administrator, deactivating an account or deleting it applies to the next request instead of waiting for the token to expire. `X-User`/`X-Role` are set only by that middleware; client-supplied values are dropped. A role that cannot be resolved is rejected with 401.
- **Administrators**: Exempt from resource quotas and storage pool ACLs by design.
- **API Tokens**: Long-lived Bearer tokens for automation; revocable instantly. Their role is the owner's live role, not the role at mint time; a failed user lookup denies the request.
- **Fail closed**: pool visibility and volume ownership deny when the user store, the user record or the volume registry entry cannot be read.
- **Teams**: groups are stored in `DATA_DIR/teams.json` and managed by administrators (`/api/teams`). VM access by group resolves a real membership; the legacy free-form `AllowedGroups` lists are migrated once on first start. For a name that exists as a team, the team is authoritative (removing a member revokes access, and a restart does not restore it). Teams do not carry quotas.
<!-- coderabbit-ai-generated:v1 -->

<!-- coderabbit-ai-generated-section:v1:44ad71c7e2359f528ff94fc87e613ea02909e24be7455e6c0e236bceb1425815 -->

- **Persistent Token Blacklist**: Revocations survive restarts. The backend reads any legacy `revoked.json` and stores new revocations as private files (0600) in `revoked.json.d/` (0700). Each record is written atomically and corrupt records are quarantined individually. Keep both paths in data directory backups. Before rolling back to a version that only reads `revoked.json`, rotate the JWT signing secret to prevent previously revoked sessions from becoming valid again.
- **Session refresh limit**: One refresh per minute per account, regardless of credential or client IP. A rejected refresh returns HTTP 429 with `Retry-After` and leaves the current session unchanged.

<!-- /coderabbit-ai-generated:v1 -->
- **Login Rate Limiting**: Enforced by IP; trusted CIDRs configurable via `WEBKVM_TRUSTED_RATELIMIT_CIDRS`.

## 2. Password Policy

- Minimum 12 characters; at least 3 of 4 character classes; checks against an embedded list of ~1,100 common passwords; rejects trivial character substitutions (e.g. `p@ss`).
- Bcrypt hash storage (`password_hash`).
- Initial credential files `admin-password.*` (0600) are removed transactionally only after hashes are saved to disk.

## 3. Virtual Machine and Container Controls

- **Resource Quotas**: vCPU/RAM applied to **running** VMs and containers; disk is checked **globally** across all pools. Instantiating a template charges the quota to the **instantiating user**. Disk is reserved in-process for the duration of a VM creation, so concurrent creations cannot both pass the same check; the quota report also exposes a read-only `unassigned` bucket for instances and disks that belong to no account.
- **Storage Pool ACLs** (`AllowedPools`): Users receive 403 Forbidden on unassigned pools; administrators are exempt.
- **Volume Ownership**: `DATA_DIR/volumes.json` records the owner and groups of each `pool/name` volume. Resizing, moving, attaching an existing disk and the delete-time disk sweep require the caller to own the volume or share one of its groups. Unregistered volumes fall back to the attachment rule; an unregistered detached volume is admin-only. Administrators assign owners with `PUT /api/storage/volumes/{pool}/{name}/owner`. The first start migrates ownership from VM attachments and logs how many volumes it could not attribute.
- **Storage Pools**: Creation and deletion restricted to `admin`.
- **Appliance Deployments**:
  - Target network is pre-validated against available bridges and networks before creating background jobs.
  - Cloud-Init payloads are validated prior to queueing.
  - Failed initializations mark the job as `error` and audit `appliance.deploy_cloudinit_failed` without exposing incomplete credentials.
  - Automatic cleanup (`removePoolImage`) purges orphan volumes on failures.
- **XML Sanitization**: Names and parameters validated with strict regex patterns; OVA descriptors XML-escaped.

## 4. Audit Trail

Append-only JSONL log stored at `/opt/webkvm/audit.log` (0600). Each entry includes:
`time, user, role, action, resource, ip, detail, error`.

| Action | Example |
|---|---|
| Login / Logout | `auth.login`, `auth.logout` |
| Users Management | `user.create`, `user.update`, `user.delete` |
| VM / Container Lifecycle | `vm.create`, `vm.start`, `vm.stop`, `vm.delete` |
| System Settings | `system.update`, `settings.change` |
| Appliances | `vm.appliance_deploy`, `appliance.deploy_cleanup`, `appliance.deploy_cloudinit_failed` |
| Storage & ISOs | `iso.download`, `storage.pool.create` |

## 5. Audit Log Rotation and Durability

- Rotates at 10 MB with **up to 7 backup files** (`audit.log.1` … `.7`), with total size capped at ~80 MB.
- **fsync** after each flush and before close ensures zero log loss during unexpected system crashes.
- `Logger.Close()` executed during graceful daemon shutdown.
- API queries inspect active and rotated logs, returning newest-first paginated records.

### Useful Audit Queries

```bash
AUDIT=/opt/webkvm/audit.log

# Last 20 audit events
tail -20 "$AUDIT" | jq -r '.time + " " + .user + " " + .action'

# Failed login attempts
grep '"action":"auth.login"' "$AUDIT" | jq -r 'select(.error) | .time + " " + .ip'

# User management changes
grep -E '"action":"user\.' "$AUDIT" | jq -r '.time + " " + .user + " " + .action + " " + (.resource // "")'

# Lifecycle events for a specific instance
grep '"resource":"<vm-id-or-name>"' "$AUDIT" | jq -r '.time + " " + .action'

# Appliance deployments and results
grep -E '"action":"(vm.appliance_deploy|appliance.deploy_cleanup|appliance.deploy_cloudinit_failed)"' \
  "$AUDIT" | jq -r '.time + " " + .action + " " + (.detail.error // .error // "")'
```

> Without `jq` installed, `grep '"action":"..."' "$AUDIT"` is still readable —
> one JSON line per event.

---

## 6. Background Jobs

- Long-running operations (image downloads, backups, imports) execute through an asynchronous worker pool.
- Completed or failed jobs older than 24 hours are automatically purged every 5 minutes; `queued`/`running` jobs are never purged.
- Contention is handled with a `sync.RWMutex`; `UpdatedAt` (unix seconds) is refreshed on every create and update.

## 7. Monthly Audit Checklist

- [ ] Review failed logins and rate-limit trips.
- [ ] Review role and user account changes.
- [ ] Verify rotation: `ls -la /opt/webkvm/audit.log*`.
- [ ] Confirm no `error` jobs have accumulated in the ISO/task UI.
- [ ] Confirm recent datadir backups exist.
- [ ] Review failed appliance deployments and their cleanup.

## 8. Responding to a Security Incident

1. **Revoke access**: change the admin password, revoke API tokens, rotate
   `JWT_SECRET` (rotating it invalidates every active session token).
2. **Export the audit log** before deleting anything.
3. **Isolate the host** (firewall/network) if you suspect host compromise.
4. See [DISASTER-RECOVERY.md](DISASTER-RECOVERY.md) to restore.

## 9. Fail-Closed Destructive Guards & Input Hardening

- **Host-disk guards fail closed**: `WipeHostDisk` / `InitHostDiskDirectory` refuse with `503` when the `lsblk` safety probe cannot run or be parsed (a failed probe must never read as "nothing is mounted"). A failed `wipefs` step aborts the format path instead of continuing onto `sgdisk`/`mkfs`.
- **Mount-point sanitization**: persistent mounts are restricted to `/mnt/` and `/srv/` (no `..`, no control/newline characters, never a bare root), since the value is written verbatim into a systemd `.mount` unit.
- **Terminal tickets are endpoint-scoped**: `?ticket=` is accepted only on `/api/host/terminal`, `/api/events` and `/api/vms/{id}/serial`; anywhere else it returns `403`. The host PTY still requires `/bin/login` — there is no root-shell fallback — and re-checks the ticket's admin role.
- **Domain XML injection surface**: `SetBootDevice` accepts only `disk`/`cdrom`/`network` (same set as `UpdateDomain`); `ImportDomain` validates the archive's `<name>` against the volume-name pattern before it reaches NVRAM path rewriting.
- **Firewall applies are serialized** with a per-apply temp file; `flushTable` only ignores "table does not exist" and surfaces permission/binary errors.
- **Disk attach policy**: one image may be attached to at most one VM (`409`), and a non-empty image requires explicit `force: true` (`409` otherwise) — enforced in `CreateDisk`, not just in the UI.
- **Pool ACL coverage**: ISO upload/download, volume and ISO listings, and the fleet snapshot list are all scoped to `AllowedPools` / VM ACLs; `requirePermission` denies when the user store is unavailable instead of allowing.

## 10. AppArmor and snapshot isolation

On Debian/Ubuntu, libvirt's generated AppArmor profile marks the backing file
of an external snapshot read-only and adds an explicit `deny ... w` rule. The
offline block-commit used to delete or revert such a snapshot therefore fails
with `EACCES`, silently. WebKVM disables the **AppArmor label only** for the
domains it defines when AppArmor is active; QEMU remains the unprivileged
`libvirt-qemu` user with DAC, seccomp and cgroups. SELinux is never disabled.

Set `WEBKVM_DISABLE_APPARMOR=0` to keep the label and accept that those
snapshot operations may fail until libvirt ships the upstream fix. Existing
domains are migrated on the next start, revert or snapshot delete. See
[SECURITY.md](../../SECURITY.md) section 7 for the full rationale.
