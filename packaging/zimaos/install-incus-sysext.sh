#!/usr/bin/env bash
set -euo pipefail

# Installs the self-contained webkvm_incus.raw systemd-sysext image into
# /DATA/.extensions/ and places only the two thin systemd unit files (<1 KB)
# into /etc/systemd/system/ so systemd orders sysext -> lxcfs -> incusd -> docker.
# Re-running this script after any /etc factory reset restores everything
# without touching /DATA/.incus or existing containers.

RAW="${1:-$(cd "$(dirname "$0")" && pwd)/webkvm_incus.raw}"
if [ ! -f "$RAW" ]; then
  echo "missing sysext image: $RAW" >&2
  exit 1
fi
SUMS="$(dirname "$RAW")/SHA256SUMS"
if [ ! -f "$SUMS" ]; then
  echo "missing checksum file: $SUMS" >&2
  exit 1
fi
EXPECTED="$(awk -v name="$(basename "$RAW")" '$2 == name { print $1 }' "$SUMS")"
if [[ ! "$EXPECTED" =~ ^[0-9a-f]{64}$ ]]; then
  echo "missing or invalid checksum for $(basename "$RAW") in $SUMS" >&2
  exit 1
fi
if [ "${WEBKVM_INCUS_VERIFY_ONLY:-0}" = 1 ]; then
  actual="$(sha256sum "$RAW" | awk '{print $1}')"
  [ "$actual" = "$EXPECTED" ] || { echo "sysext checksum mismatch" >&2; exit 1; }
  echo "OK: sysext checksum verified"
  exit 0
fi
if [ "$(id -u)" -ne 0 ]; then
  echo "run as root" >&2
  exit 1
fi

install -d -m 0755 /DATA/.extensions
TMP=/DATA/.extensions/.webkvm_incus.raw.tmp
trap 'rm -f "$TMP"' EXIT
install -m 0600 "$RAW" "$TMP"
ACTUAL="$(sha256sum "$TMP" | awk '{print $1}')"
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "sysext checksum mismatch; not installed" >&2
  exit 1
fi
chmod 0644 "$TMP"
mv "$TMP" /DATA/.extensions/webkvm_incus.raw
trap - EXIT

systemd-sysext refresh

cat > /etc/systemd/system/webkvm-incus-lxcfs.service <<'UNIT'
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

cat > /etc/systemd/system/webkvm-incus.service <<'UNIT'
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

systemctl daemon-reload
systemctl enable webkvm-incus-lxcfs.service webkvm-incus.service
systemctl start webkvm-incus-lxcfs.service
systemctl start webkvm-incus.service
echo "OK: webkvm_incus.raw installed and active"
