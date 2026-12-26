#!/usr/bin/env bash
set -Eeuo pipefail
DATA_DIR="${WEBKVM_DATA_DIR:-/opt/webkvm}"
BIN="${WEBKVM_PREFIX:-/usr/local}/bin/webkvm"
# setup-network.sh defaults to a bridge named "br0", but reuses an
# existing bridge under its own name when install.sh was pointed at one
# (BRIDGE_MASTER). Set WEBKVM_BRIDGE_NAME to match if you customized it,
# or the macvlan/bridge interfaces below won't be found and removed.
BRIDGE_NAME="${WEBKVM_BRIDGE_NAME:-br0}"
[[ "${EUID}" -eq 0 ]] || { echo 'run as root' >&2; exit 1; }

case "${DATA_DIR}" in
  /opt/webkvm|/opt/webkvm/*) ;;
  *) echo "refusing unsafe WEBKVM_DATA_DIR: ${DATA_DIR}" >&2; exit 1 ;;
esac

# ── the port the installer actually opened ─────────────────────────────
# install.sh opens whatever port the admin chose (WEBKVM_PORT / the
# interactive prompt), not necessarily 8080 — and it persists it in
# config.json AND in the unit's Environment=PORT=. The firewall cleanup
# below used to hardcode 8080, so a non-default install left its real
# port open in firewalld/ufw forever after uninstalling.
#
# Resolved BEFORE the unit is removed (step 1 deletes it), preferring
# config.json (what the backend actually binds) over the unit, with
# 8080 only as a last resort.
detect_port() {
  local p=""
  if [[ -n "${WEBKVM_PORT:-}" ]]; then
    printf '%s' "${WEBKVM_PORT}"; return
  fi
  if [[ -f "${DATA_DIR}/config.json" ]] && command -v python3 >/dev/null 2>&1; then
    p="$(python3 - "${DATA_DIR}/config.json" <<'PY' 2>/dev/null || true
import json, pathlib, sys
try:
    values = json.loads(pathlib.Path(sys.argv[1]).read_text()).get("values", {})
    port = int(values.get("server.port", 0))
    if 1 <= port <= 65535:
        print(port)
except Exception:
    pass
PY
)"
  fi
  if [[ -z "${p}" ]]; then
    p="$(systemctl show webkvm.service -p Environment --value 2>/dev/null \
      | tr ' ' '\n' | grep -m1 '^PORT=' | cut -d= -f2 || true)"
  fi
  [[ "${p}" =~ ^[0-9]+$ ]] && [[ "${p}" -ge 1 && "${p}" -le 65535 ]] || p="8080"
  printf '%s' "${p}"
}
WEB_PORT="$(detect_port)"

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

echo "[1/4] stopping service"
systemctl disable --now webkvm.service 2>/dev/null || true
rm -f /etc/systemd/system/webkvm.service \
  /etc/systemd/system/webkvm.service.previous \
  "${BIN}" "${BIN}.previous" "${BIN}.new" "${BIN}.rollback" \
  "${BIN}-cli" "${BIN}-cli.previous" "${BIN}-update" "${BIN}-backup.sh" "${BIN}-ha-stack" 2>/dev/null || true
rm -rf /usr/lib/ocf/resource.d/webkvm
systemctl daemon-reload

# ── networks ───────────────────────────────────────────────────────────
if [[ "${PURGE_NETWORKS:-0}" == 1 ]]; then
  echo "[2/4] removing the networks of WebKVM"
  # Of old versions. The network "default" of libvirt stays: it is not of WebKVM.
  virsh net-destroy br0-bridge >/dev/null 2>&1 || true
  virsh net-undefine br0-bridge >/dev/null 2>&1 || true
  # The one with the address of the host is never touched: without it the host
  # is off its own network.
  HOST_BRIDGE="$(ip route show default 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "dev") {print $(i + 1); exit}}')"

  # bridge + macvlan slave of the old macvlan mode of setup-network.sh. Its port
  # says who made it: a br0 without mv-br0 is of the host (OpenMediaVault, the
  # admin...) and stays.
  br="${BRIDGE_NAME}"
  mv="mv-${BRIDGE_NAME}"
  ours=0
  if [ -d "/sys/class/net/${mv}" ]; then
    ours=1
    if [ -d "/sys/class/net/${br}/bridge" ]; then
      ip link set "$br" down 2>/dev/null || true
      ip link del "$br" 2>/dev/null || true
      echo "  - bridge $br removed"
    fi
    ip link del "$mv" 2>/dev/null || true
    echo "  - macvlan slave $mv removed"
  elif [ -d "/sys/class/net/${br}/bridge" ] && [ ! -e "/etc/webkvm/${br}-bridge.sh" ]; then
    echo "  = bridge $br kept: WebKVM did not make it, or it has the address of this host"
  fi
  if [ "${ours}" = 1 ] || [ "${br}" != "${HOST_BRIDGE}" ]; then
    # systemd-networkd configs + service created by setup-network.sh
    shopt -s nullglob 2>/dev/null || true
    for f in /etc/systemd/network/*"${BRIDGE_NAME}"* /etc/systemd/network/mv-*; do
      grep -qF "# Managed by webkvm" "$f" 2>/dev/null || continue
      rm -f "$f" "$f.bak" 2>/dev/null || true
      echo "  - removed $f"
    done
  fi
  for f in /etc/systemd/system/webkvm-mv-"${BRIDGE_NAME}"@*.service /etc/sysctl.d/90-webkvm-bridge.conf; do
    if [ -f "$f" ] && grep -qF "webkvm" "$f" 2>/dev/null; then
      rm -f "$f" 2>/dev/null || true
      echo "  - removed $f"
    fi
  done

  # The networks made by the panel or by setup-network.sh: each has a script in
  # /etc/webkvm that makes its bridge.
  for f in /etc/webkvm/*-bridge.sh; do
    grep -q '^# Written by WebKVM' "$f" 2>/dev/null || continue
    br="$(basename "$f" -bridge.sh)"
    if [ "$br" = "${HOST_BRIDGE}" ] || grep -q '^# Not made at boot' "$f"; then
      echo "  = $br kept: it has the address of this host"
      continue
    fi
    systemctl disable --now "webkvm-${br}-dnsmasq.service" "webkvm-${br}-bridge.service" >/dev/null 2>&1 || true
    dummy="$(sed -n 's/^\[ -e .* \] || ip link add \([^ ]*\) type dummy$/\1/p' "$f")"
    ip link del "$br" 2>/dev/null || true
    [ -z "$dummy" ] || ip link del "$dummy" 2>/dev/null || true
    rm -f "$f" "/etc/webkvm/${br}-dnsmasq.conf" "/etc/webkvm/${br}-dnsmasq.leases" \
      "/var/lib/misc/dnsmasq.${br}.leases" \
      "/etc/systemd/system/webkvm-${br}-dnsmasq.service" "/etc/systemd/system/webkvm-${br}-bridge.service"
    echo "  - network $br removed"
  done

  # vmbr1 as the installers before 0.1.24 made it: dummy0 as its port, and
  # netplan, NetworkManager or systemd-networkd to make it at boot.
  VM1_BR="vmbr1"
  VM1_DUMMY="dummy0"
  MANAGED_MARKER="# Managed by webkvm"
  OLD_VMBR1=0
  for f in "/etc/netplan/zz-webkvm-${VM1_BR}.yaml" "/etc/systemd/system/webkvm-${VM1_DUMMY}.service" \
           "/etc/systemd/system/webkvm-${VM1_BR}-dnsmasq.service" \
           "/etc/systemd/network/${VM1_DUMMY}.netdev" "/etc/systemd/network/${VM1_BR}.netdev" \
           "/etc/systemd/network/${VM1_DUMMY}.network" "/etc/systemd/network/${VM1_BR}.network"; do
    grep -qF "${MANAGED_MARKER}" "$f" 2>/dev/null || continue
    OLD_VMBR1=1
    case "$f" in */system/*) systemctl disable --now "$(basename "$f")" >/dev/null 2>&1 || true ;; esac
    rm -f "$f"
    echo "  - removed $f"
  done
  if [ "${OLD_VMBR1}" = 1 ]; then
    rm -f "/etc/webkvm/${VM1_BR}-dnsmasq.conf" "/etc/webkvm/${VM1_BR}-dnsmasq.leases"
    if command -v nmcli >/dev/null 2>&1; then
      nmcli con delete "${VM1_BR}" >/dev/null 2>&1 || true
      nmcli con delete "${VM1_BR}-${VM1_DUMMY}" >/dev/null 2>&1 || true
    fi
    if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then
      firewall-cmd --permanent --zone=internal --remove-interface="${VM1_BR}" >/dev/null 2>&1 || true
      firewall-cmd --permanent --zone=internal --remove-masquerade >/dev/null 2>&1 || true
    fi
    if grep -qsF "webkvm ${VM1_BR} masquerade" /etc/ufw/before.rules; then
      echo "  ! ufw: a NAT rule for ${VM1_BR} is still in /etc/ufw/before.rules, marked"
      echo "    '# webkvm ${VM1_BR} masquerade': remove that block by hand and run 'ufw reload'"
    fi
    if command -v iptables >/dev/null 2>&1; then
      [ -z "${HOST_BRIDGE}" ] || iptables -t nat -D POSTROUTING -s "100.0.0.0/24" -o "${HOST_BRIDGE}" -j MASQUERADE 2>/dev/null || true
      iptables -D FORWARD -i "${VM1_BR}" -j ACCEPT 2>/dev/null || true
      iptables -D FORWARD -o "${VM1_BR}" -j ACCEPT 2>/dev/null || true
    fi
    # Last, so that nothing makes them again.
    ip link del "${VM1_BR}" 2>/dev/null || true
    ip link del "${VM1_DUMMY}" 2>/dev/null || true
    echo "  - bridge ${VM1_BR} removed"
  fi

  # The firewall of WebKVM and the rules that let its networks through the one
  # of the host.
  if command -v nft >/dev/null 2>&1; then nft delete table ip webkvm 2>/dev/null || true; fi
  if command -v iptables >/dev/null 2>&1; then
    for hook in INPUT FORWARD; do
      iptables -w 5 -D "${hook}" -j "WEBKVM-${hook}" 2>/dev/null || true
      iptables -w 5 -F "WEBKVM-${hook}" 2>/dev/null || true
      iptables -w 5 -X "WEBKVM-${hook}" 2>/dev/null || true
    done
  fi
  rm -f /etc/firewalld/zones/webkvm.xml /etc/firewalld/zones/webkvm-isolated.xml
  rmdir /etc/webkvm 2>/dev/null || true

  systemctl daemon-reload 2>/dev/null || true
  # firewall port opened by installer (the REAL one — see detect_port)
  if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then
    firewall-cmd --permanent --remove-port="${WEB_PORT}/tcp" >/dev/null 2>&1 || true
    firewall-cmd --reload >/dev/null 2>&1 || true
    echo "  - firewalld: closed ${WEB_PORT}/tcp"
  fi
  if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
    ufw delete allow "${WEB_PORT}/tcp" >/dev/null 2>&1 || true
    echo "  - ufw: removed ${WEB_PORT}/tcp"
  fi
else
  echo "[2/4] keeping the networks (use PURGE_NETWORKS=1 to remove)"
fi

# ── storage pools (only with PURGE_DATA) ───────────────────────────────
if [[ "${PURGE_DATA:-0}" == 1 ]]; then
  echo "[3/4] removing storage pools (data purge)"
  remove_backup_mounts
  # The pool of a NAS can be mounted in here: rm would go into it and delete the
  # files of the server.
  mounted="$(awk '{print $5}' "${WEBKVM_MOUNTINFO:-/proc/self/mountinfo}" | while IFS= read -r m; do
    m="$(printf '%b' "$m")"; case "$m" in "${DATA_DIR}"/*) printf '%s\n' "$m" ;; esac; done)"
  if [[ -n "${mounted}" ]]; then
    echo "  ! ${DATA_DIR} is kept, because this is mounted in it and its files would be deleted too:" >&2
    sed 's/^/      /' <<<"${mounted}" >&2
    echo "    Unmount it (virsh pool-destroy NAME for a pool, umount for the rest) and run this again." >&2
    exit 1
  fi
  # The VMs belong to libvirt: they stay defined, without the disks they had
  # here. Say which ones, so that they are not found out at the next start.
  for vm in $(virsh list --all --uuid 2>/dev/null); do
    if virsh domblklist "$vm" 2>/dev/null | grep -qF " ${DATA_DIR}/"; then
      echo "  ! VM $(virsh domname "$vm" 2>/dev/null | head -1) had disks in ${DATA_DIR}: it stays defined without them"
      echo "    (to remove it: virsh destroy $vm; virsh undefine --nvram $vm)"
    fi
  done
  # "ISOS" is the pre-v2.5 name of the ISO library. An install that was
  # never started after the upgrade still has it, so both names are
  # destroyed here; virsh simply no-ops on the one that is absent.
  for pool in webkvm-disks webkvm-isos ISOS; do
    virsh pool-destroy "$pool" >/dev/null 2>&1 || true
    virsh pool-undefine "$pool" >/dev/null 2>&1 || true
  done
  rm -rf -- "${DATA_DIR}"
  echo "  - removed ${DATA_DIR}"
else
  echo "[3/4] kept data at ${DATA_DIR}; use PURGE_DATA=1 to remove it"
fi

# ── runtime packages: intentionally NOT removed ────────────────────────
# install.sh's runtime dependencies (libvirt, qemu, swtpm, ovmf, dnsmasq,
# virt-install, openssl, ...) are shared system/virtualization tooling,
# not packages webkvm owns — the same libvirt/qemu install could already
# be in use by virt-manager, hand-created VMs, or anything else on this
# host before webkvm ever ran. There is no reliable way to force-remove
# them without risking exactly that: a previous PURGE_PACKAGES=1 run
# confirmed dnf computing a 468-package cascade removal on Fedora just
# from including "openssl" in the list (nearly everything depends on
# it). Uninstalling webkvm removes what webkvm itself owns — the
# binary, service, and (opt-in) its own data/networks — and leaves the
# host's package set alone.
if [[ "${PURGE_PACKAGES:-0}" == 1 ]]; then
  echo "[4/4] PURGE_PACKAGES is no longer supported: runtime packages (libvirt, qemu, ...) are shared system tooling, not webkvm's own — removing them risks breaking anything else on this host that also uses them. Uninstall them yourself with your package manager if you're sure nothing else needs them."
else
  echo "[4/4] done (runtime packages, e.g. libvirt/qemu, are left installed — they are shared system tooling, not webkvm's own)"
fi

echo "  PURGE_DATA=${PURGE_DATA:-0}  PURGE_NETWORKS=${PURGE_NETWORKS:-0}"
