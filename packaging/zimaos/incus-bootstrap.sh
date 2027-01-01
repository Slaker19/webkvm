#!/usr/bin/env bash
# One-shot bootstrap for the optional Incus systemd-sysext on ZimaOS.
# Runs in a small privileged sidecar with host PID/namespaces and /DATA mounted.
# Uses the sysext embedded in the WebKVM image when present; otherwise downloads
# the latest release assets (verified with SHA256SUMS) for custom deployments.
set -euo pipefail

BOOT=/DATA/.webkvm/incus-bootstrap
SRC=/usr/share/webkvm-incus
REL="${WEBKVM_RELEASE_URL:-https://github.com/Slaker19/webkvm/releases/latest/download}"
STATUS="$BOOT/status.json"
READY="$BOOT/ready"

STAGE=""
umask 077
[[ ! -L /DATA/.webkvm && ! -L "$BOOT" ]] || exit 1
mkdir -p "$BOOT"
rm -f "$READY"

write_status() {
  local state="$1" msg="$2"
  local esc tmp
  tmp="$(mktemp "$BOOT/.status.XXXXXXXX")"
  esc="$(printf '%s' "$msg" | sed 's/\\/\\\\/g; s/"/\\"/g' | tr '\n' ' ')"
  printf '{"state":"%s","message":"%s","updated_at":"%s"}\n' \
    "$state" "$esc" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$tmp"
  mv -fT "$tmp" "$STATUS"
}
ERROR_REPORTED=0
log() {
  printf '[incus-bootstrap] %s\n' "$1"
  write_status preparing "$1" || true
}
fail() {
  printf '[incus-bootstrap] ERROR: %s\n' "$1" >&2
  write_status error "$1" || true
  ERROR_REPORTED=1
  exit 1
}
on_exit() {
  local rc=$?
  if [ -n "${STAGE:-}" ]; then rm -rf -- "$STAGE"; fi
  if [ "$rc" -ne 0 ] && [ "$ERROR_REPORTED" = 0 ]; then
    write_status error "bootstrap failed (exit $rc)" || true
  fi
}
trap on_exit EXIT

write_status preparing "starting"
# Only status crosses into the web container. Never execute files from its writable volume.
STAGE="$(mktemp -d /DATA/.webkvm-bootstrap.XXXXXXXX)"
LOCAL=0
if [ -f "$SRC/webkvm_incus.raw" ] && [ -f "$SRC/SHA256SUMS" ] && [ -f "$SRC/install-incus-sysext.sh" ]; then
  LOCAL=1
  cp "$SRC/SHA256SUMS" "$STAGE/SHA256SUMS"
  cp "$SRC/install-incus-sysext.sh" "$STAGE/webkvm-install-incus-sysext.sh"
else
  curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 --connect-timeout 10 -m 120 "$REL/SHA256SUMS" -o "$STAGE/SHA256SUMS.tmp"
  mv "$STAGE/SHA256SUMS.tmp" "$STAGE/SHA256SUMS"
fi
EXPECTED="$(awk '$2=="webkvm_incus.raw"{print $1}' "$STAGE/SHA256SUMS")"
if ! [[ "$EXPECTED" =~ ^[0-9a-f]{64}$ ]]; then
  fail "SHA256SUMS has no webkvm_incus.raw entry"
fi
CURRENT=""
if [ -f /DATA/.extensions/webkvm_incus.raw ]; then
  CURRENT="$(sha256sum /DATA/.extensions/webkvm_incus.raw | awk '{print $1}')"
fi
ACTIVE=0
if nsenter -t 1 -m -u -i -n -p -- /bin/bash -c 'systemctl is-active --quiet webkvm-incus-lxcfs.service && systemctl is-active --quiet webkvm-incus.service' >/dev/null 2>&1; then
  ACTIVE=1
fi

if [ "$EXPECTED" = "$CURRENT" ] && [ "$ACTIVE" = 1 ]; then
  log "Incus sysext already up to date (${EXPECTED:0:12})"
else
  log "Installing/updating Incus sysext (${EXPECTED:0:12})..."
  if [ "$LOCAL" = 1 ]; then
    cp "$SRC/webkvm_incus.raw" "$STAGE/webkvm_incus.raw"
  else
    for f in webkvm_incus.raw webkvm-install-incus-sysext.sh; do
      curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 --connect-timeout 10 -m 600 "$REL/$f" -o "$STAGE/$f.tmp"
      mv "$STAGE/$f.tmp" "$STAGE/$f"
    done
  fi
  # The embedded installer is covered by the image digest. Require both
  # exact entries for a download. Never interpret arbitrary manifest paths.
  if [ "$LOCAL" = 0 ]; then
    INSTALLER="$(awk '$2=="webkvm-install-incus-sysext.sh"{print $1}' "$STAGE/SHA256SUMS")"
    [[ "$INSTALLER" =~ ^[0-9a-f]{64}$ ]] || fail "Missing or invalid installer checksum"
    (cd "$STAGE" && echo "$INSTALLER  webkvm-install-incus-sysext.sh" | sha256sum -c -)
  fi
  (cd "$STAGE" && echo "$EXPECTED  webkvm_incus.raw" | sha256sum -c -)
  nsenter -t 1 -m -u -i -n -p -- /bin/bash "$STAGE/webkvm-install-incus-sysext.sh" "$STAGE/webkvm_incus.raw"
  nsenter -t 1 -m -u -i -n -p -- /bin/bash -c 'systemctl restart webkvm-incus-lxcfs.service webkvm-incus.service'
  log "Incus sysext active"
fi

# shellcheck disable=SC2016 # Expand variables in the host shell.
nsenter -t 1 -m -u -i -n -p -- /bin/bash -c '
  export HOME=/DATA PATH=/usr/lib/webkvm-incus/bin:$PATH
  /usr/lib/webkvm-incus/bin/incusd waitready --timeout=120 >/dev/null 2>&1 || exit 1
  nets="$(/usr/lib/webkvm-incus/bin/incus network list managed=true -f csv -c n 2>/dev/null)" || exit 1
  if [ -z "$nets" ]; then
    /usr/lib/webkvm-incus/bin/incus network create incusbr0 --type=bridge ipv4.address=10.188.0.1/24 ipv4.nat=true ipv6.address=none >/dev/null
  fi
' || fail "Incus startup or network initialization failed"

rm -rf -- "$STAGE"
STAGE=""
marker="$(mktemp "$BOOT/.ready.XXXXXXXX")"
date -u +%Y-%m-%dT%H:%M:%SZ >"$marker"
mv -fT "$marker" "$READY"
printf '[incus-bootstrap] Ready\n'
write_status ready "Incus is ready"
exec sleep infinity
