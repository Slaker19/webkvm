#!/usr/bin/env bash
set -euo pipefail

W="$(cd "$(dirname "$0")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
cp "$W/install-incus-sysext.sh" "$TMP/"
printf 'test image\n' > "$TMP/webkvm_incus.raw"
export WEBKVM_INCUS_VERIFY_ONLY=1

if "$TMP/install-incus-sysext.sh" >/dev/null 2>&1; then
  echo "installer accepted an image without SHA256SUMS" >&2
  exit 1
fi
printf '%064d  webkvm_incus.raw\n' 0 > "$TMP/SHA256SUMS"
if "$TMP/install-incus-sysext.sh" >/dev/null 2>&1; then
  echo "installer accepted a checksum mismatch" >&2
  exit 1
fi
(cd "$TMP" && sha256sum webkvm_incus.raw > SHA256SUMS)
out="$("$TMP/install-incus-sysext.sh")"
[ "$out" = 'OK: sysext checksum verified' ]
printf 'tampered\n' >> "$TMP/webkvm_incus.raw"
if "$TMP/install-incus-sysext.sh" >/dev/null 2>&1; then
  echo "installer accepted a tampered image" >&2
  exit 1
fi

grep -q 'WEBKVM_DISABLE_APPARMOR: "false"' "$W/docker-compose.yml"
grep -q 'apparmor_parser -r -W' "$W/build-sysext.sh"
if grep -q 'apparmor_parser.*|| true' "$W/build-sysext.sh"; then
  echo "AppArmor profile loading still fails open" >&2
  exit 1
fi
bash -n "$W/build-sysext.sh" "$W/install-incus-sysext.sh"
echo "OK: sysext integrity tests passed"
