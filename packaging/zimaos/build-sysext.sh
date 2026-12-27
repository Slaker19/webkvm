#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

W="$(cd "$(dirname "$0")" && pwd)"
EXT="$W/extract"
STAGE="$W/stage"
PATCHELF="$W/tools/usr/bin/patchelf"
OUT="$W/webkvm_incus.raw"

# Expected workspace layout:
#   $EXT/   unpacked Incus 6.0.5-8 and dependency .debs PLUS the `apparmor` package
#           matching the bundled `libapparmor1` (validated with
#           apparmor/libapparmor1 5.0.2-0ubuntu1~26.04.1 from Ubuntu 26.04).
#   $PATCHELF  patchelf binary used to point ELF binaries/libs at our private libdir.
# Ship the matching `apparmor` copyright file inside webkvm-incus-notices.tar.gz.
for f in "$PATCHELF" "$EXT/usr/sbin/apparmor_parser" "$EXT/usr/libexec/incus/incusd"; do
  if [ ! -e "$f" ]; then
    echo "build-sysext: missing required input $f (prepare extract/ and tools/ first; see header)" >&2
    exit 1
  fi
done

rm -rf "$STAGE" "$OUT"
rm -f "$W/SHA256SUMS"
mkdir -p \
  "$STAGE/usr/lib/extension-release.d" \
  "$STAGE/usr/lib/webkvm-incus/bin" \
  "$STAGE/usr/lib/webkvm-incus/lib" \
  "$STAGE/usr/lib/webkvm-incus/libexec" \
  "$STAGE/usr/lib/webkvm-incus/apparmor.d" \
  "$STAGE/usr/lib/x86_64-linux-gnu/lxcfs" \
  "$STAGE/usr/lib/x86_64-linux-gnu/lxc/rootfs" \
  "$STAGE/usr/libexec/lxc/hooks" \
  "$STAGE/usr/share/lxc" \
  "$STAGE/usr/share/lxcfs" \
  "$STAGE/usr/lib/systemd/system/multi-user.target.wants"

# 1) extension-release with ID=_any so RAUC VERSION_ID bumps keep loading it.
printf 'ID=_any\n' > "$STAGE/usr/lib/extension-release.d/extension-release.webkvm_incus"

# 2) Copy executables (note: newuidmap/newgidmap/lxc-user-nic run 0755; incusd runs as root).
cp -a "$EXT/usr/libexec/incus/incusd" "$STAGE/usr/lib/webkvm-incus/bin/incusd"
cp -a "$EXT/usr/bin/incus" "$STAGE/usr/lib/webkvm-incus/bin/incus"
cp -a "$EXT/usr/bin/lxcfs" "$STAGE/usr/lib/webkvm-incus/bin/lxcfs"
cp -a "$EXT/usr/bin/newuidmap" "$STAGE/usr/lib/webkvm-incus/bin/newuidmap"
cp -a "$EXT/usr/bin/newgidmap" "$STAGE/usr/lib/webkvm-incus/bin/newgidmap"
cp -a "$EXT/usr/sbin/nft" "$STAGE/usr/lib/webkvm-incus/bin/nft"
cp -a "$EXT/usr/sbin/init.lxc" "$STAGE/usr/lib/webkvm-incus/bin/init.lxc"
# Bundle apparmor_parser (5.x) so profiles from Incus 6 work even on hosts
# shipping AppArmor 3.x parsers (e.g. ZimaOS 1.5.x).
cp -a "$EXT/usr/sbin/apparmor_parser" "$STAGE/usr/lib/webkvm-incus/bin/apparmor_parser"
cp -a "$EXT/usr/libexec/lxc/lxc-monitord" "$STAGE/usr/libexec/lxc/lxc-monitord"
cp -a "$EXT/usr/libexec/lxc/lxc-user-nic" "$STAGE/usr/libexec/lxc/lxc-user-nic"
cp -a "$EXT/usr/libexec/lxc/hooks/unmount-namespace" "$STAGE/usr/libexec/lxc/hooks/unmount-namespace"
chmod 0755 \
  "$STAGE/usr/lib/webkvm-incus/bin/"* \
  "$STAGE/usr/libexec/lxc/lxc-monitord" \
  "$STAGE/usr/libexec/lxc/lxc-user-nic" \
  "$STAGE/usr/libexec/lxc/hooks/unmount-namespace"

# 3) Copy liblxcfs.so and LXC data/hooks/apparmor templates.
cp -a "$EXT/usr/lib/x86_64-linux-gnu/lxcfs/liblxcfs.so" "$STAGE/usr/lib/x86_64-linux-gnu/lxcfs/liblxcfs.so"
chmod 0755 "$STAGE/usr/lib/x86_64-linux-gnu/lxcfs/liblxcfs.so"
cp -a "$EXT/usr/lib/x86_64-linux-gnu/lxc/rootfs/." "$STAGE/usr/lib/x86_64-linux-gnu/lxc/rootfs/"
cp -a "$EXT/usr/share/lxc/." "$STAGE/usr/share/lxc/"
cp -a "$EXT/usr/share/lxcfs/." "$STAGE/usr/share/lxcfs/"
cp -a "$EXT/etc/apparmor.d/." "$STAGE/usr/lib/webkvm-incus/apparmor.d/"

# 4) Resolve full ELF shared library closure + dynamic loader into private lib/.
python3 - "$EXT" "$STAGE" <<'PY'
import os, re, shutil, sys, subprocess
ext, stage = sys.argv[1], sys.argv[2]
libdir_out = os.path.join(stage, 'usr/lib/webkvm-incus/lib')
search = [
    os.path.join(ext, 'usr/lib/x86_64-linux-gnu'),
    os.path.join(ext, 'lib/x86_64-linux-gnu'),
    os.path.join(ext, 'usr/lib/x86_64-linux-gnu/lxcfs'),
    os.path.join(ext, 'usr/lib'),
]
def resolve(name):
    for d in search:
        p = os.path.join(d, name)
        if os.path.lexists(p):
            cur = p
            for _ in range(10):
                if not os.path.islink(cur):
                    return cur
                tgt = os.readlink(cur)
                cur = os.path.join(ext, tgt.lstrip('/')) if tgt.startswith('/') else os.path.normpath(os.path.join(os.path.dirname(cur), tgt))
            return cur
    return None

targets = [
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/incusd'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/incus'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/lxcfs'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/newuidmap'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/newgidmap'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/nft'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/init.lxc'),
    os.path.join(stage, 'usr/lib/webkvm-incus/bin/apparmor_parser'),
    os.path.join(stage, 'usr/libexec/lxc/lxc-monitord'),
    os.path.join(stage, 'usr/libexec/lxc/lxc-user-nic'),
    os.path.join(stage, 'usr/libexec/lxc/hooks/unmount-namespace'),
    os.path.join(stage, 'usr/lib/x86_64-linux-gnu/lxcfs/liblxcfs.so'),
]
env = dict(os.environ, LC_ALL='C')
seen, queue, copied, missing = set(), list(targets), set(), []
while queue:
    f = queue.pop()
    if f in seen: continue
    seen.add(f)
    out = subprocess.check_output(['readelf', '-d', f], text=True, env=env)
    for m in re.finditer(r'\(NEEDED\)\s+Shared library: \[([^\]]+)\]', out):
        lib = m.group(1)
        p = resolve(lib)
        if not p or not os.path.exists(p):
            missing.append((os.path.basename(f), lib))
            continue
        dst = os.path.join(libdir_out, lib)
        if lib not in copied:
            shutil.copy2(p, dst)
            os.chmod(dst, 0o755)
            copied.add(lib)
            queue.append(dst)
# Always include bundled dynamic loader.
ld = resolve('ld-linux-x86-64.so.2')
assert ld and os.path.exists(ld), 'ld-linux-x86-64.so.2 not found'
shutil.copy2(ld, os.path.join(libdir_out, 'ld-linux-x86-64.so.2'))
os.chmod(os.path.join(libdir_out, 'ld-linux-x86-64.so.2'), 0o755)
if missing:
    raise SystemExit(f'Missing libraries: {missing}')
print(f'Bundled {len(copied)} libraries + ld-linux-x86-64.so.2')
PY

# 5) Patch interpreter + rpath so /proc/self/exe stays incusd and host glibc/libs are never used.
PRIV_LD="/usr/lib/webkvm-incus/lib/ld-linux-x86-64.so.2"
PRIV_LIB="/usr/lib/webkvm-incus/lib"
for bin in "$STAGE/usr/lib/webkvm-incus/bin/"* "$STAGE/usr/libexec/lxc/lxc-monitord" "$STAGE/usr/libexec/lxc/lxc-user-nic" "$STAGE/usr/libexec/lxc/hooks/unmount-namespace"; do
  "$PATCHELF" --set-rpath "$PRIV_LIB" "$bin"
  "$PATCHELF" --set-interpreter "$PRIV_LD" "$bin"
done
"$PATCHELF" --set-rpath "$PRIV_LIB" "$STAGE/usr/lib/x86_64-linux-gnu/lxcfs/liblxcfs.so"
for so in "$STAGE/usr/lib/webkvm-incus/lib/"*.so*; do
  base="$(basename "$so")"
  case "$base" in
    ld-linux-*|libc.so.*) continue ;;
  esac
  # shellcheck disable=SC2016
  "$PATCHELF" --set-rpath '$ORIGIN' "$so"
done

# 6) Idempotent prepare.sh (survives /etc overlay resets on RAUC A/B updates).
cat > "$STAGE/usr/lib/webkvm-incus/libexec/prepare.sh" <<'SH'
#!/bin/sh
set -eu

INCUS_STATE="/DATA/.incus"
mkdir -p "$INCUS_STATE" "$INCUS_STATE/logs" /var/lib/lxcfs /var/log/incus
chmod 0711 "$INCUS_STATE"
chmod 0700 "$INCUS_STATE/logs" /var/log/incus

# Keep /var/lib/incus pointing at persistent /DATA/.incus (sda8).
if [ -L /var/lib/incus ]; then
  cur="$(readlink /var/lib/incus || true)"
  if [ "$cur" != "$INCUS_STATE" ]; then
    ln -sfn "$INCUS_STATE" /var/lib/incus
  fi
elif [ ! -e /var/lib/incus ]; then
  ln -s "$INCUS_STATE" /var/lib/incus
fi

# Self-heal /etc/subuid and /etc/subgid after any /etc overlay reset.
for f in /etc/subuid /etc/subgid; do
  if [ ! -f "$f" ]; then
    touch "$f"
    chmod 0644 "$f"
  fi
  if ! grep -q '^root:1000000:1000000000$' "$f"; then
    printf 'root:1000000:1000000000\n' >> "$f"
  fi
done

# Never start with a missing or rejected mandatory AppArmor profile.
# Use our bundled AppArmor 5 parser (and in $PATH first for incusd's own
# per-container profiles): older ZimaOS releases ship parser 3.1.7 which
# rejects AppArmor 4/5 rules such as userns, and signal (receive).
if [ -f /sys/kernel/security/apparmor/features/mount/mask ]; then
  /usr/lib/webkvm-incus/bin/apparmor_parser -r -W -I /usr/lib/webkvm-incus/apparmor.d /usr/lib/webkvm-incus/apparmor.d/lxc-containers
fi

# Ensure incus CLI convenience symlink exists on tmpfs/overlay? Avoid touching /usr.
exit 0
SH
chmod 0755 "$STAGE/usr/lib/webkvm-incus/libexec/prepare.sh"

# 7) Systemd units shipped inside the sysext (never modifies /etc/systemd/system).
# Kept identical to install-incus-sysext.sh bodies (verified by test-incus-sysext.sh).
cat > "$STAGE/usr/lib/systemd/system/webkvm-incus-lxcfs.service" <<'UNIT'
[Unit]
Description=WebKVM Incus LXCFS FUSE filesystem
After=local-fs.target systemd-sysext.service
Requires=systemd-sysext.service
RequiresMountsFor=/DATA /var/lib/extensions
ConditionPathExists=/usr/lib/webkvm-incus/bin/lxcfs
Before=webkvm-incus.service docker.service

[Service]
OOMScoreAdjust=-1000
ExecStartPre=/bin/mkdir -p /var/lib/lxcfs
ExecStart=/usr/lib/webkvm-incus/bin/lxcfs /var/lib/lxcfs
ExecStopPost=-/usr/bin/fusermount3 -u /var/lib/lxcfs
KillMode=process
Delegate=yes
Restart=on-failure
RestartSec=2s

[Install]
WantedBy=multi-user.target
UNIT

cat > "$STAGE/usr/lib/systemd/system/webkvm-incus.service" <<'UNIT'
[Unit]
Description=WebKVM Incus container daemon (systemd-sysext)
After=local-fs.target network-online.target systemd-sysext.service webkvm-incus-lxcfs.service
Wants=network-online.target webkvm-incus-lxcfs.service
Requires=systemd-sysext.service
RequiresMountsFor=/DATA /var/lib/extensions
ConditionPathExists=/usr/lib/webkvm-incus/bin/incusd
Before=docker.service

[Service]
Environment="INCUS_DIR=/DATA/.incus"
Environment="PATH=/usr/lib/webkvm-incus/bin:/usr/sbin:/usr/bin:/sbin:/bin"
ExecStartPre=/usr/lib/webkvm-incus/libexec/prepare.sh
ExecStart=/usr/lib/webkvm-incus/bin/incusd --group root --logfile=/DATA/.incus/logs/incus.log
ExecStartPost=/usr/lib/webkvm-incus/bin/incusd waitready --timeout=120
ExecStop=/usr/lib/webkvm-incus/bin/incusd shutdown
KillMode=process
TimeoutStartSec=150s
TimeoutStopSec=120s
Restart=on-failure
RestartSec=3s
LimitNOFILE=1048576
LimitNPROC=infinity
TasksMax=infinity
Delegate=yes

[Install]
WantedBy=multi-user.target
UNIT

ln -s ../webkvm-incus-lxcfs.service "$STAGE/usr/lib/systemd/system/multi-user.target.wants/webkvm-incus-lxcfs.service"
ln -s ../webkvm-incus.service "$STAGE/usr/lib/systemd/system/multi-user.target.wants/webkvm-incus.service"

# 8) Build SquashFS sysext image (gzip, root-owned entries).
# SquashFS gzip: older ZimaOS kernels (e.g. 1.5.x on kernel 6.12) only enable
# SQUASHFS_ZLIB, not zstd or xz; gzip mounts on every ZimaOS SquashFS kernel.
mksquashfs "$STAGE" "$OUT" -comp gzip -all-root -noappend -quiet
(cd "$W" && sha256sum "$(basename "$OUT")" > SHA256SUMS)
ls -lh "$OUT" "$W/SHA256SUMS"
