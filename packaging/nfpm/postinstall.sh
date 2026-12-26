#!/usr/bin/env bash
# nfpm postinstall (posttrans in the rpm) — runs on fresh install AND upgrade.
#
# Fresh install (no config.json yet) seeds AND wires the host:
#   1. /opt/webkvm (+logs) and a minimal config.json (bind 0.0.0.0:8080).
#      config.json values win over the unit's BIND_ADDR default (see
#      backend/cmd/server/main.go), so the UI listens on the LAN.
#   2. libvirt daemon enabled+started (idempotent; re-runs on upgrade too).
#   3. self-signed TLS cert generated + persisted (fresh only, never
#      overwrite an existing pair).
#   4. Incus best-effort init (fresh only, never fatal), without a network.
# No network is made: that is up to the admin, in the panel or with
# setup-network.sh.
# Upgrade: data/config/certs are NEVER touched; nothing is re-seeded.
#
# Security design rules:
#   - fixed strings only: no user input, no eval, no curl.
#   - every optional step ends in `|| true` + warning: a quirky environment
#     must NEVER leave dpkg in a half-configured (broken) state.
#   - secrets: the admin password is created by the backend on first boot;
#     this script only prints WHERE it will appear, never a value.
#   - file modes: config.json 0600, TLS key 0600 (umask 077 at creation),
#     crt 0644. /etc/default/webkvm (a dpkg conffile) is NEVER edited here.
set -e
DATA_DIR="/opt/webkvm"
CONFIG="${DATA_DIR}/config.json"
CERT_DIR="${DATA_DIR}/certs"
CRT="${CERT_DIR}/webkvm.crt"
KEY="${CERT_DIR}/webkvm.key"
HELPER="/usr/share/webkvm/setup-network.sh"

# json_set <file> <key> <value>: set values.<key> only when absent (no
# clobber), atomically via tmp+replace. true and false are not text. Never fatal.
json_set() {
  python3 - "$1" "$2" "$3" <<'PY' 2>/dev/null || { echo "warning: could not persist $2" >&2; return 0; }
import json, pathlib, sys
path, key, value = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
value = {"true": True, "false": False}.get(value, value)
try:
    d = json.loads(path.read_text())
except Exception:
    d = {}
vals = d.get("values")
if not isinstance(vals, dict):
    vals = {}
    d["values"] = vals
if key not in vals:
    vals[key] = value
    tmp = pathlib.Path(str(path) + ".tmp")
    tmp.write_text(json.dumps(d, indent=2) + "\n")
    tmp.chmod(0o600)
    tmp.replace(path)
PY
}

# Best-effort LAN source IP; empty when undetectable.
lan_ip() {
  ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") print $(i+1)}' | head -1
}

# A standby has no mounted data directory. Check before seeding anything.
unit_state="$(systemctl is-enabled webkvm.service 2>/dev/null || true)"
case "$unit_state" in
  masked|masked-runtime) exit 0 ;;
  disabled)
    if [[ -n "${2:-}" || "${1:-}" == upgrade || "${1:-}" =~ ^[2-9][0-9]*$ || -f "$CONFIG" ]]; then
      echo "webkvm.service remains disabled after upgrade"
      exit 0
    fi ;;
esac
if command -v cibadmin >/dev/null && cibadmin --query --xpath '//primitive[@provider="webkvm" and @type="webkvm"]' >/dev/null 2>&1; then
  echo "Pacemaker manages WebKVM. Follow the HA upgrade procedure."
  exit 0
fi

FRESH=0
install -d -m 0755 "${DATA_DIR}" "${DATA_DIR}/logs" /etc/webkvm
# enable_libvirt enables libvirt the way the distribution does: as one daemon, or
# as one per driver. They exclude each other: with both enabled, each start of one
# stops the other, also with VMs running. If the other is in use, it stays until
# the next boot. The same function is in all the installers.
enable_libvirt() {
  lv_one="libvirtd.service libvirtd.socket"
  lv_split="virtqemud.service virtqemud.socket virtstoraged.socket virtnetworkd.socket virtnodedevd.socket virtsecretd.socket virtnwfilterd.socket virtinterfaced.socket virtproxyd.socket"
  # --no-pager: 'systemctl cat' can die with SIGPIPE without a terminal.
  lv_has() { systemctl --no-pager cat "$1" >/dev/null 2>&1; }
  lv_on() { systemctl is-enabled --quiet "$1" 2>/dev/null; }
  lv_use="${lv_one}" lv_other="${lv_split}"
  if ! lv_has libvirtd.service; then
    lv_has virtqemud.service || return 1
    lv_use="${lv_split}" lv_other=""
  elif lv_on virtqemud.socket && ! lv_on libvirtd.service && ! lv_on libvirtd.socket; then
    lv_use="${lv_split}" lv_other="${lv_one}"
  elif lv_on virtqemud.socket || { ! lv_on libvirtd.service && ! lv_on libvirtd.socket; }; then
    # shellcheck disable=SC2086 # two folders
    if lv_has virtqemud.socket && grep -Eqrs '^enable +virtqemud\.socket' ${LIBVIRT_PRESETS:-/etc/systemd/system-preset /usr/lib/systemd/system-preset}; then
      lv_use="${lv_split}" lv_other="${lv_one}"
    fi
  fi
  lv_now="--now"
  for lv_unit in ${lv_other}; do
    if systemctl is-active --quiet "${lv_unit}"; then lv_now=""; fi
    if lv_on "${lv_unit}"; then systemctl disable "${lv_unit}" >/dev/null 2>&1 || true; fi
  done
  lv_failed=0
  for lv_unit in virtlogd.socket virtlockd.socket ${lv_use}; do
    lv_has "${lv_unit}" || continue
    # shellcheck disable=SC2086 # empty when there is nothing to start
    systemctl enable ${lv_now} "${lv_unit}" >/dev/null 2>&1 || case "${lv_unit}" in libvirtd.service|virtqemud.socket) lv_failed=1 ;; esac
  done
  return "${lv_failed}"
}

# shut_guests_down has the VMs shut down in order when the host does. Debian and
# Ubuntu do it by themselves; Fedora and Arch leave that off, and the host cuts
# the power to its VMs. A host where it was set up stays as it is. The same
# function is in all the installers.
shut_guests_down() {
  systemctl --no-pager cat libvirt-guests.service >/dev/null 2>&1 || return 0
  if systemctl is-enabled --quiet libvirt-guests.service 2>/dev/null; then return 0; fi
  lv_conf="$(systemctl show -p EnvironmentFiles --value libvirt-guests.service 2>/dev/null | sed -n '1s/ (.*//p')"
  if [ -z "${lv_conf}" ] || [ -e "${lv_conf}" ]; then return 0; fi
  # Which ones start with the host is up to the autostart of each one.
  printf '%s\n' '# Written by WebKVM.' ON_BOOT=ignore ON_SHUTDOWN=shutdown PARALLEL_SHUTDOWN=10 SHUTDOWN_TIMEOUT=120 >"${lv_conf}" || return 1
  systemctl enable --now libvirt-guests.service >/dev/null 2>&1
}

if [ ! -f "${CONFIG}" ]; then
  FRESH=1
  python3 - "${CONFIG}" <<'PY' 2>/dev/null || echo "warning: could not seed ${CONFIG}" >&2
import json, pathlib, sys
path = pathlib.Path(sys.argv[1])
d = {"values": {"server.bind_addr": "0.0.0.0", "server.port": 8080}}
tmp = pathlib.Path(str(path) + ".tmp")
tmp.write_text(json.dumps(d, indent=2) + "\n")
tmp.chmod(0o600)
tmp.replace(path)
PY
fi

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  # --- libvirt: enable+start (idempotent; mirrors standalone/install.sh) ---
  enable_libvirt || echo "warning: could not enable libvirt; VMs will not work until it runs" >&2
  shut_guests_down || echo "warning: the VMs of this host will not be shut down in order when it is: enable libvirt-guests.service" >&2

  if [ "${FRESH}" -eq 1 ]; then
    # --- self-signed TLS cert (fresh only, never overwrite) ---
    if [ ! -s "${CRT}" ] || [ ! -s "${KEY}" ]; then
      if command -v openssl >/dev/null 2>&1; then
        hn="$(printf '%s' "${HOSTNAME:-webkvm}" | tr -c 'A-Za-z0-9.-' '-' | sed 's/-\{2,\}/-/g;s/^-//;s/-$//')"
        [ -n "${hn}" ] || hn="webkvm"
        san="DNS:webkvm,DNS:localhost,DNS:${hn}.local,IP:127.0.0.1"
        lip="$(lan_ip)"
        [ -n "${lip}" ] && san="${san},IP:${lip}"
        install -d -m 0755 "${CERT_DIR}"
        if ( umask 077 && openssl req -x509 -newkey rsa:2048 -nodes -days 3650 \
              -keyout "${KEY}" -out "${CRT}" \
              -subj "/O=webkvm/CN=webkvm" -addext "subjectAltName=${san}" 2>/dev/null ); then
          chmod 0600 "${KEY}"
          chmod 0644 "${CRT}"
        else
          echo "warning: self-signed certificate generation failed; UI will serve plain HTTP" >&2
          rm -f "${KEY}" "${CRT}"
        fi
      else
        echo "warning: openssl not found; UI will serve plain HTTP" >&2
      fi
    fi
    if [ -s "${CRT}" ] && [ -s "${KEY}" ]; then
      json_set "${CONFIG}" "server.tls_cert" "${CRT}"
      json_set "${CONFIG}" "server.tls_key" "${KEY}"
    fi

    # --- Incus best-effort (fresh only, never fatal) ---
    if command -v incus >/dev/null 2>&1; then
      # Unprivileged containers need a root subuid/subgid range; append
      # only when the exact line is missing (never duplicate, never edit).
      # Incus reads them when it starts.
      IDMAP=0
      for f in /etc/subuid /etc/subgid; do
        grep -qs "^root:1000000:1000000000" "${f}" && continue
        if printf '%s\n' "root:1000000:1000000000" >> "${f}" 2>/dev/null; then IDMAP=1; fi
      done
      systemctl enable --now incus >/dev/null 2>&1 || true
      [ "${IDMAP}" -eq 0 ] || systemctl restart incus >/dev/null 2>&1 || true
      # A storage pool and the default profile, so that containers can be made.
      # No network: --auto would make incusbr0, and nobody asked for it.
      if [ -z "$(incus storage list -f csv 2>/dev/null)" ]; then
        incus admin init --preseed >/dev/null 2>&1 <<'YAML' || echo "warning: incus is installed but could not be set up; run 'incus admin init' by hand" >&2
storage_pools:
- name: default
  driver: dir
profiles:
- name: default
  devices:
    root:
      path: /
      pool: default
      type: disk
YAML
      fi
      incus profile set default security.nesting=true >/dev/null 2>&1 || true
      # The panel offers containers only where this is on.
      if incus info >/dev/null 2>&1; then json_set "${CONFIG}" "server.incus_enabled" true; fi
    fi
  fi

  systemctl daemon-reload 2>/dev/null || echo "warning: systemctl daemon-reload failed" >&2
  systemctl enable webkvm.service >/dev/null 2>&1 || true
  # On upgrade, restart so the new binary takes over; on fresh install,
  # start it. Either way the admin password (if generated) lands in
  # ${DATA_DIR}/admin-password.initial on first boot.
  systemctl restart webkvm.service 2>/dev/null || systemctl start webkvm.service 2>/dev/null \
    || echo "warning: webkvm.service did not start; inspect with: journalctl -u webkvm" >&2

  # --- honest final report (computed live, true on fresh AND upgrade) ---
  LIP="$(lan_ip)"; [ -n "${LIP}" ] || LIP="<this-host>"
  SCHEME="http"
  TLS_NOTE=" (plain HTTP — no TLS certificate configured; set server.tls_cert/server.tls_key on the Settings page for HTTPS)"
  if [ -s "${CRT}" ] && [ -s "${KEY}" ]; then
    SCHEME="https"
    TLS_NOTE=" (self-signed certificate)"
  fi
  LIBVIRT_STATE="inactive"
  for unit in libvirtd.service libvirtd.socket virtqemud.service virtqemud.socket; do
    if systemctl is-active --quiet "${unit}" 2>/dev/null; then LIBVIRT_STATE="active (${unit})"; break; fi
  done
  INCUS_STATE="absent"
  if command -v incus >/dev/null 2>&1; then
    if incus info >/dev/null 2>&1; then INCUS_STATE="ready"; else INCUS_STATE="needs-init"; fi
  fi
  echo "webkvm installed — UI at ${SCHEME}://${LIP}:8080${TLS_NOTE}"
  echo "  libvirt: ${LIBVIRT_STATE} | incus: ${INCUS_STATE}"
  # The file goes away with the first password change.
  if [ "${FRESH}" -eq 1 ] || [ -e "${DATA_DIR}/admin-password.initial" ]; then
    echo "  initial admin password: ${DATA_DIR}/admin-password.initial (created on first boot — save it, then delete the file)"
  fi
  echo "  service: systemctl status webkvm | logs: journalctl -u webkvm -f"
  [ "${FRESH}" -eq 0 ] || echo "If the host has a firewall (ufw / firewalld), open TCP 8080 in it."
  # Not for a host that already has a bridge for its VMs.
  BRIDGES=""
  for br in /sys/class/net/*/bridge; do
    br="$(basename "$(dirname "${br}")")"
    case "${br}" in '*'|virbr*|docker*|br-*|incusbr*|lxdbr*|lxcbr*|podman*|cni*) ;; *) BRIDGES="${BRIDGES} ${br}" ;; esac
  done
  if [ -z "${BRIDGES}" ]; then
    echo "The VMs need a network, which is never made for you. Use Networks in the panel, or:"
    echo "  sudo ${HELPER} --bridge --apply   the VMs get addresses of your LAN (moves the address of this host to a bridge)"
    echo "  sudo ${HELPER} --nat               a network inside this host, with its own DHCP"
    if virsh -c qemu:///system net-list --name 2>/dev/null | grep -qx default; then
      echo "The network 'default' (virbr0) is of libvirt. If you do not want it:"
      echo "  sudo virsh net-autostart --disable default; sudo virsh net-destroy default"
    fi
    echo "On OpenMediaVault, make the bridge in its web: Network > Interfaces."
  fi
else
  echo "webkvm installed (no systemd detected — start /usr/local/bin/webkvm manually with DATA_DIR=${DATA_DIR})"
  echo "Then wire the host yourself: enable libvirtd, provide server.tls_cert/server.tls_key for HTTPS, run ${HELPER} --help for VM networking."
fi
