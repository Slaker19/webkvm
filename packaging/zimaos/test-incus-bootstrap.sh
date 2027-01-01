#!/usr/bin/env bash
# Offline bootstrap regression tests. No host namespaces or real downloads.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
cd "$(dirname "$0")"
mkdir -p "$tmp"/{bin,assets,data/.webkvm/incus-bootstrap}
sed -e "s|/DATA|$tmp/data|g" -e "s|/usr/share/webkvm-incus|$tmp/src|g" incus-bootstrap.sh >"$tmp/bootstrap"
export PATH="$tmp/bin:$PATH" FIXTURE="$tmp"
cat >"$tmp/bin/curl" <<'STUB'
#!/usr/bin/env bash
set -eu
cp "$FIXTURE/assets/$(basename "${@: -3:1}")" "${@: -1}"
STUB
cat >"$tmp/bin/nsenter" <<'STUB'
#!/usr/bin/env bash
set -eu
case "$*" in
  *"incus network list managed=true"*) exit "${WAIT_RESULT:-0}" ;;
  *waitready*) exit 1 ;;
  *is-active*) exit 1 ;;
  *webkvm-install-incus-sysext.sh*) printf '%s\n' "$*" >"$FIXTURE/installed" ;;
esac
STUB
printf '#!/bin/sh\nexit 0\n' >"$tmp/bin/sleep"
chmod +x "$tmp"/bin/*
cd "$tmp/assets"
echo disk >webkvm_incus.raw
echo script >webkvm-install-incus-sysext.sh
sha256sum webkvm_incus.raw >SHA256SUMS
reject() {
  if bash "$tmp/bootstrap" >/dev/null 2>&1 || test -e "$tmp/installed"; then
    echo "unsafe installation: $1" >&2
    exit 1
  fi
  grep -q '"state":"error"' "$tmp/data/.webkvm/incus-bootstrap/status.json"
}
reject 'missing installer hash'
sha256sum webkvm-install-incus-sysext.sh >>SHA256SUMS
echo changed >>webkvm-install-incus-sysext.sh
reject 'changed installer'
echo script >webkvm-install-incus-sysext.sh
echo changed >>webkvm_incus.raw
reject 'changed image'
echo disk >webkvm_incus.raw
bash "$tmp/bootstrap"
grep -Fq "$tmp/data/.webkvm-bootstrap." "$tmp/installed"
test -f "$tmp/data/.webkvm/incus-bootstrap/ready"
if compgen -G "$tmp/data/.webkvm-bootstrap.*" >/dev/null; then exit 1; fi
# The image contains the installer itself and only the disk checksum.
mkdir "$tmp/src"
cp webkvm_incus.raw "$tmp/src/"
cp webkvm-install-incus-sysext.sh "$tmp/src/install-incus-sysext.sh"
sha256sum webkvm_incus.raw >"$tmp/src/SHA256SUMS"
rm "$tmp/installed"
echo changed >>"$tmp/src/webkvm_incus.raw"
reject 'changed embedded image'
cp webkvm_incus.raw "$tmp/src/"
bash "$tmp/bootstrap"
test -s "$tmp/installed"
# A failed daemon must clear an earlier success, including the health marker.
rm "$tmp/installed"
if WAIT_RESULT=1 bash "$tmp/bootstrap"; then
  echo "bootstrap succeeded without a ready daemon" >&2
  exit 1
fi
test -s "$tmp/installed"
test ! -e "$tmp/data/.webkvm/incus-bootstrap/ready"
grep -q '"state":"error"' "$tmp/data/.webkvm/incus-bootstrap/status.json"
bash "$tmp/bootstrap"
test -f "$tmp/data/.webkvm/incus-bootstrap/ready"
