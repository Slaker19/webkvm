#!/usr/bin/env bash
# nfpm postremove — remove (keep data) vs purge (delete the settings).
# deb calls us with: remove | purge | upgrade | ... ; rpm with 0 | 1.
# NOTE: rpm has no purge concept, so rpm -e deliberately KEEPS
# /opt/webkvm (like deb remove) — delete it by hand if wanted.
set -e
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl daemon-reload 2>/dev/null || true
fi

# remove_backup_mounts unmounts the NFS and SMB backup targets, and deletes their
# units and passwords. The files on the server are not touched. The same function
# is in packaging/nfpm/postremove.sh and packaging/standalone/uninstall.sh.
remove_backup_mounts() {
  for unit in "${UNIT_DIR:-/etc/systemd/system}"/*.mount; do
    grep -qs '^Description=WebKVM ' "${unit}" || continue
    where="$(sed -n 's/^Where=//p' "${unit}")"
    systemctl disable --now "$(basename "${unit%.mount}").automount" >/dev/null 2>&1 || true
    systemctl disable "$(basename "${unit}")" >/dev/null 2>&1 || true
    # Lazy: the server can be off.
    umount -l "${where}" >/dev/null 2>&1 || true
    rm -f "${unit}" "${unit%.mount}.automount"
    echo "  - the backup target ${where} is no longer mounted; its files are still on the server"
  done
  rm -f "${CREDENTIALS_DIR:-/etc/webkvm}"/backup-smb-creds-*
  systemctl daemon-reload >/dev/null 2>&1 || true
}

# mounts_in <dir>: what is mounted below it, such as the share of a NAS.
mounts_in() {
  awk '{print $5}' "${WEBKVM_MOUNTINFO:-/proc/self/mountinfo}" 2>/dev/null | while IFS= read -r m; do
    m="$(printf '%b' "${m}")"
    case "${m}" in "$1"/*) printf '%s\n' "${m}" ;; esac
  done
}

# purge_data <dir>: users, keys, settings and logs. What the VMs need (their
# disks, base images and cloud-init), the backups (backup/default) and any other
# folder stay: a purge is about the package, and nobody expects it to erase
# machines, or the files of a NAS mounted here.
purge_data() {
  if [ -L "$1" ] || [ ! -d "$1" ]; then return 0; fi
  if [ -z "$(mounts_in "$1")" ]; then
    for name in appliances backup/remote-runs backup-staging backup-verify certs cluster-ssh covers logs media metrics revoked.json.d; do
      rm -rf --one-file-system -- "$1/${name:?}"
    done
    find "$1" -mindepth 1 -maxdepth 1 ! -type d -delete
    [ ! -d "$1/backup" ] || find "$1/backup" -mindepth 1 -maxdepth 1 ! -type d -delete
    # Empty folders. The ones with something in them stay.
    find "$1" -depth -type d -empty -delete 2>/dev/null || true
    [ -d "$1" ] || return 0
    echo "webkvm: the settings are deleted. Kept in $1 (disks of the VMs, backups): $(ls -A "$1" | tr '\n' ' ')"
  else
    echo "webkvm: nothing deleted in $1, because this is mounted in it and its files would go too:"
    mounts_in "$1" | sed 's/^/  /'
  fi
  echo "  To delete it all, unmount what is mounted in it and run: rm -rf $1"
}

case "${1:-}" in
  purge)
    # Only /opt/webkvm (or its documented override) — never anything else.
    DATA_DIR="${WEBKVM_DATA_DIR:-/opt/webkvm}"
    remove_backup_mounts
    case "${DATA_DIR}" in
      *..*) echo "refusing unsafe purge of ${DATA_DIR}" >&2 ;;
      /opt/webkvm|/opt/webkvm/*) purge_data "${DATA_DIR}" || true ;;
      *) echo "refusing unsafe purge of ${DATA_DIR}" >&2 ;;
    esac
    ;;
esac
