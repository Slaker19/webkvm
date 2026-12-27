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
grep -q 'usr/sbin/apparmor_parser' "$W/build-sysext.sh"
grep -q -- '-comp gzip' "$W/build-sysext.sh"

# Both the sysext image and the optional /etc installer must ship identical
# unit definitions so /etc overrides never diverge from /usr/lib/systemd after
# an OS update, rollback or /etc reset.
for svc in webkvm-incus-lxcfs.service webkvm-incus.service; do
  u_build="$(awk -v s="$svc" '$0 ~ "cat > .*" s ".*<<.UNIT." {f=1; next} f && /^UNIT$/ {exit} f {print}' "$W/build-sysext.sh")"
  u_inst="$(awk -v s="$svc" '$0 ~ "cat > .*" s ".*<<.UNIT." {f=1; next} f && /^UNIT$/ {exit} f {print}' "$W/install-incus-sysext.sh")"
  [ -n "$u_build" ] || { echo "missing unit $svc in build-sysext.sh" >&2; exit 1; }
  if [ "$u_build" != "$u_inst" ]; then
    echo "unit $svc differs between build-sysext.sh and install-incus-sysext.sh" >&2
    exit 1
  fi
done


# The pinned prebuilt image shipped by release packaging must carry the same
# unit definitions and pass its SHA256SUMS.
if [ -f "$W/validated/webkvm_incus.raw" ]; then
  (cd "$W/validated" && sha256sum -c SHA256SUMS >/dev/null)
  if command -v unsquashfs >/dev/null 2>&1; then
    for svc in webkvm-incus-lxcfs.service webkvm-incus.service; do
      u_img="$(unsquashfs -cat "$W/validated/webkvm_incus.raw" "usr/lib/systemd/system/$svc" 2>/dev/null)"
      u_inst="$(awk -v s="$svc" '$0 ~ "cat > .*" s ".*<<.UNIT." {f=1; next} f && /^UNIT$/ {exit} f {print}' "$W/install-incus-sysext.sh")"
      if [ "$u_img" != "$u_inst" ]; then
        echo "unit $svc inside validated/webkvm_incus.raw differs from install-incus-sysext.sh" >&2
        exit 1
      fi
    done
  fi
fi

if grep -q 'cat > /etc/systemd/system/webkvm-incus' "$W/build-sysext.sh"; then
  echo "build-sysext.sh writes units into host /etc" >&2
  exit 1
fi

bash -n "$W/build-sysext.sh" "$W/install-incus-sysext.sh"
echo "OK: sysext integrity tests passed"
