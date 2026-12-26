#!/usr/bin/env bash
# webkvm standalone installer.
#
# Supported families (auto-detected by package manager, covers every
# derivative): Debian/Ubuntu & derivatives (apt), Fedora/RHEL & derivatives
# (dnf/yum), Arch & derivatives (pacman).
#
# Usage: sudo ./install.sh [flags]
#   --yes, -y, --unattended   Ask nothing: take the default of everything
#                             that no other flag or variable sets.
#   --dry-run                 Run all preflight checks and print what
#                             WOULD be installed; performs no system
#                             changes.
#   --port=N                  Backend HTTP/HTTPS port (default: 8080).
#   --bind=ADDR                Bind address (default: 0.0.0.0).
#   --https=yes|no             Self-signed HTTPS (default: yes).
#   --domain=NAME               Optional cert SAN domain (default: none).
#   --network=none|bridge|nat|both   Network to make for the instances
#                             (default: none; they are also made later in
#                             the panel). bridge: vmbr0 on the network card.
#                             nat: vmbr1, a private network in this host.
#                             On OpenMediaVault, vmbr0 and br0 are never
#                             made here: its web has to make the bridge.
#   --incus=yes|no             Install + enable Incus containers (default:
#                             yes).
#   --prefix=PATH               Install prefix (default: /usr/local).
#   --data-dir=PATH             Data directory (default: /opt/webkvm).
#   --admin-password=PASS       Initial admin password for first boot.
#   --bridge-dhcp               vmbr0 asks for its address by DHCP instead
#                             of keeping the current one as static.
#   --bridge-static=CIDR        Static address (CIDR) for vmbr0.
#   --gateway=IP / --dns=IPs     Explicit gateway/DNS for --bridge-static.
# Every flag has an equivalent WEBKVM_* / NETWORK_MODE / BRIDGE_* env var
# (flags simply set these before the rest of the script runs); env vars
# remain supported for scripting and take a back seat to explicit flags.
#
# Example — fully unattended, physical bridge + NAT, no containers:
#   sudo ./install.sh --yes --network=both --incus=no
#
# From a fresh server this script:
#   1. Preflight-checks KVM, RAM, disk, arch and network.
#   2. Installs runtime dependencies (libvirt, qemu, ovmf, swtpm, …).
#   3. Builds the backend+frontend from this checkout (or uses a supplied
#      binary / release URL).
#   4. Installs the binary, systemd service and DATA_DIR.
#   5. Optionally generates a self-signed TLS certificate (SAN includes
#      localhost, hostname.local, the LAN IP and an optional domain) and
#      persists server.tls_* so the backend serves HTTPS directly.
#   6. Makes the network of the instances, only if it was asked for
#      (scripts/setup-network.sh).
#   7. Health-checks the running service and prints a summary.
#
# Asks in the terminal, also when it comes through a pipe (curl … | sudo bash),
# shows what it is going to do and waits for a yes. Without a terminal it takes
# the defaults, like --yes.
# Every input is overridable via WEBKVM_* / NETWORK_MODE / BRIDGE_* env vars.
set -Eeuo pipefail

# ── Flag parsing ─────────────────────────────────────────────────────────
# Every flag just exports the matching WEBKVM_*/NETWORK_MODE/BRIDGE_* env
# var below it would otherwise take from the environment, so a flag and
# its equivalent env var are fully interchangeable; an explicit flag on
# the command line wins over an already-exported var.
usage() {
  awk 'NR>1 && /^#/{sub(/^# ?/,""); print; next} NR>1 && !/^#/{exit}' "${BASH_SOURCE[0]}"
  exit "${1:-0}"
}
DRY_RUN=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    --yes|-y|--unattended) WEBKVM_NONINTERACTIVE=1 ;;
    --port=*) WEBKVM_PORT="${1#*=}" ;;
    --bind=*) WEBKVM_BIND_ADDR="${1#*=}" ;;
    --https=*) WEBKVM_HTTPS="${1#*=}" ;;
    --domain=*) WEBKVM_TLS_DOMAIN="${1#*=}" ;;
    --network=*) NETWORK_MODE="${1#*=}" ;;
    --incus=*)
      case "${1#*=}" in
        yes|1) WEBKVM_INSTALL_INCUS=1 ;;
        no|0) WEBKVM_INSTALL_INCUS=0 ;;
        *) echo "invalid --incus value: ${1#*=} (expected yes|no)" >&2; usage 1 ;;
      esac
      ;;
    --prefix=*) WEBKVM_PREFIX="${1#*=}" ;;
    --data-dir=*) WEBKVM_DATA_DIR="${1#*=}" ;;
    --admin-password=*) WEBKVM_ADMIN_PASSWORD="${1#*=}" ;;
    --bridge-dhcp) BRIDGE_DHCP="true" ;;
    --bridge-static=*) BRIDGE_STATIC_IP="${1#*=}"; BRIDGE_DHCP="false" ;;
    --gateway=*) BRIDGE_STATIC_GW="${1#*=}" ;;
    --dns=*) BRIDGE_STATIC_DNS="${1#*=}" ;;
    -h|--help) usage 0 ;;
    *) echo "unknown flag: $1" >&2; usage 1 ;;
  esac
  shift
done

PREFIX="${WEBKVM_PREFIX:-/usr/local}"
BIN="${PREFIX}/bin/webkvm"
DATA_DIR="${WEBKVM_DATA_DIR:-/opt/webkvm}"
DEFAULT_BIND="${WEBKVM_BIND_ADDR:-}"
DEFAULT_PORT="${WEBKVM_PORT:-}"
BIN_URL="${WEBKVM_BINARY_URL:-}"
BIN_SHA256="${WEBKVM_BINARY_SHA256:-}"
HTTPS="${WEBKVM_HTTPS:-}"
TLS_DOMAIN="${WEBKVM_TLS_DOMAIN:-}"
NETWORK_MODE="${NETWORK_MODE:-}"
BRIDGE_DHCP="${BRIDGE_DHCP:-}"
BRIDGE_STATIC_IP="${BRIDGE_STATIC_IP:-}"
BRIDGE_STATIC_GW="${BRIDGE_STATIC_GW:-}"
BRIDGE_STATIC_DNS="${BRIDGE_STATIC_DNS:-}"
# WEBKVM_INSTALL_INCUS=1 installs + enables the Incus daemon so the
# container module works out of the box. Uses the native `incus` package
# on every package manager (apt/pacman/dnf) — snap is never used. If the
# package is missing it warns and continues KVM-only (non-fatal).
# WEBKVM_INCUS_ENABLED=1 alone just wires the opt-in env var into the unit
# (Incus must already be present).
WEBKVM_INSTALL_INCUS="${WEBKVM_INSTALL_INCUS:-}"
WEBKVM_INCUS_ENABLED="${WEBKVM_INCUS_ENABLED:-0}"

SERVICE="${WEBKVM_SERVICE:-webkvm.service}"
SERVICE_PATH="/etc/systemd/system/${SERVICE}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
CERT_DIR="${DATA_DIR}/certs"
CONFIG_PATH="${DATA_DIR}/config.json"
SETUP_NETWORK="${REPO_DIR}/scripts/setup-network.sh"

PREVIOUS="${BIN}.previous"
SERVICE_PREVIOUS="${SERVICE_PATH}.previous"
CONFIG_EXISTED=0
DOWNLOADED_BIN=""
DOWNLOADED_TARBALL=""
RELEASE_DIR=""
RELEASE_TAG=""
HEALTH_FILE=""
HAD_BIN=0
HAD_SERVICE=0
ROLLBACK_ARMED=0
INSTALL_SUCCEEDED=0
PKG=""
RUNTIME_PACKAGES=()
OMV_NEEDS_BRIDGE=0
LOG_FILE="${WEBKVM_INSTALL_LOG:-/var/log/webkvm-install.log}"
LOG_PID=""
# Where the answers come from; empty when nothing is asked.
TERMINAL=""
if [[ "${WEBKVM_NONINTERACTIVE:-0}" != "1" && "${DRY_RUN}" == 0 ]]; then
  if [[ -t 0 ]]; then
    TERMINAL="/dev/stdin"
  elif [[ -t 1 ]] && { : </dev/tty; } 2>/dev/null; then
    TERMINAL="/dev/tty"
  fi
fi
# Never let apt prompt (daemon restarts, GRUB, …) freeze an unattended run.
if command -v apt-get >/dev/null 2>&1; then
  export DEBIAN_FRONTEND="${DEBIAN_FRONTEND:-noninteractive}"
fi

rollback_on_failure() {
  local rc=$?
  [[ -n "${DOWNLOADED_BIN}" ]] && rm -f -- "${DOWNLOADED_BIN}"
  [[ -n "${DOWNLOADED_TARBALL}" ]] && rm -f -- "${DOWNLOADED_TARBALL}"
  if [[ "${rc}" -ne 0 && "${ROLLBACK_ARMED}" == 1 && "${INSTALL_SUCCEEDED}" == 0 ]]; then
    log "deployment failed; restoring previous installation"
    if [[ "${HAD_BIN}" == 1 && -f "${PREVIOUS}" ]]; then
      install -m 0755 "${PREVIOUS}" "${BIN}" || true
    else
      rm -f -- "${BIN}" || true
    fi
    if [[ "${HAD_SERVICE}" == 1 && -f "${SERVICE_PREVIOUS}" ]]; then
      install -m 0644 "${SERVICE_PREVIOUS}" "${SERVICE_PATH}" || true
    elif [[ "${HAD_SERVICE}" == 0 ]]; then
      rm -f -- "${SERVICE_PATH}" || true
    fi
    systemctl daemon-reload 2>/dev/null || true
    systemctl restart "${SERVICE}" 2>/dev/null || true
  fi
  if [[ -n "${LOG_PID}" ]]; then
    # The last lines, before the prompt of the shell.
    exec >&- 2>&-
    for _ in {1..20}; do kill -0 "${LOG_PID}" 2>/dev/null || break; sleep 0.1; done
  fi
  exit "${rc}"
}
trap rollback_on_failure EXIT

log() { printf '[webkvm] %s\n' "$*"; }
die() { printf '[webkvm] ERROR: %s\n' "$*" >&2; exit 1; }
warn() { printf '[webkvm] WARNING: %s\n' "$*" >&2; }
interactive() { [[ -n "${TERMINAL}" ]]; }

# answer reads a line into REPLY.
answer() { read -r -p "$1" REPLY <"${TERMINAL}" || die "no answer; use --yes to install without questions"; }

# ask VAR "question" default [check]: asks for a value unless VAR has one. check
# is a function that prints what is wrong with a value.
ask() {
  local var="$1" question="$2" default="$3" check="${4:-}" wrong=""
  if [[ -n "${!var:-}" ]] || ! interactive; then
    [[ -n "${!var:-}" ]] || printf -v "${var}" '%s' "${default}"
    [[ -z "${check}" ]] || wrong="$("${check}" "${!var}")"
    [[ -z "${wrong}" ]] || die "${wrong}"
    return 0
  fi
  while :; do
    answer "  ${question}${default:+ [${default}]}: "
    REPLY="${REPLY:-${default}}"
    [[ -z "${check}" ]] || wrong="$("${check}" "${REPLY}")"
    [[ -n "${wrong}" ]] || break
    echo "  ! ${wrong}"
  done
  printf -v "${var}" '%s' "${REPLY}"
}

# choose VAR "question" default "value|text"...: the same with a list.
choose() {
  local var="$1" question="$2" default="$3" i=0 opt first=1
  shift 3
  if [[ -n "${!var:-}" ]] || ! interactive; then
    [[ -n "${!var:-}" ]] || printf -v "${var}" '%s' "${default}"
    return 0
  fi
  echo "  ${question}"
  for opt in "$@"; do
    i=$((i + 1))
    [[ "${opt%%|*}" != "${default}" ]] || first="${i}"
    echo "    ${i}) ${opt#*|}"
  done
  while :; do
    answer "  Choose 1-$# [${first}]: "
    REPLY="${REPLY:-${first}}"
    if [[ "${REPLY}" =~ ^[0-9]+$ ]] && ((10#${REPLY} >= 1 && 10#${REPLY} <= $#)); then
      opt="${!REPLY}"
      printf -v "${var}" '%s' "${opt%%|*}"
      return 0
    fi
    echo "  ! a number from 1 to $#"
  done
}

yes_no() { # yes_no "question" y|n
  local hint="[Y/n]"
  [[ "$2" == y ]] || hint="[y/N]"
  while :; do
    answer "  $1 ${hint} "
    case "${REPLY:-$2}" in
      [yYsS]*) return 0 ;;
      [nN]*) return 1 ;;
    esac
  done
}

check_port() {
  if ! [[ "$1" =~ ^[0-9]{1,5}$ ]] || ((10#$1 < 1 || 10#$1 > 65535)); then
    echo "the port is a number from 1 to 65535"
  elif command -v ss >/dev/null 2>&1 && ss -ltnH 2>/dev/null | grep -q ":$1 " && ! systemctl is-active --quiet webkvm 2>/dev/null; then
    echo "another program of this host uses the port $1"
  fi
}
check_address() { [[ "$1" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ || "$1" =~ ^[0-9a-fA-F:]*:[0-9a-fA-F:.]*$ ]] || echo "'$1' is not an address"; }
check_cidr() { [[ -z "$1" || "$1" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}/([0-9]|[12][0-9]|3[0-2])$ ]] || echo "write the address with its prefix, like 192.168.1.10/24"; }

# setting prints a value of the settings of an installation that is there.
setting() {
  [[ -f "${CONFIG_PATH}" ]] && command -v python3 >/dev/null 2>&1 || return 0
  python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("values", {}).get(sys.argv[2], ""))' "${CONFIG_PATH}" "$1" 2>/dev/null || true
}

# ── Preflight ──────────────────────────────────────────────────────────
preflight() {
  [[ "${EUID}" -eq 0 ]] || die "run as root (sudo $0)"
  # Family detection by PACKAGE MANAGER presence — covers every derivative
  # (Mint/Pop/Kali→apt, Nobara/Bazzite-workstations→dnf, Manjaro/CachyOS→pacman)
  # without maintaining a distro ID list. /etc/os-release is only logged.
  if command -v apt-get >/dev/null 2>&1; then
    PKG="apt"
  elif command -v dnf >/dev/null 2>&1; then
    PKG="dnf"; YUM_BIN="dnf"
  elif command -v yum >/dev/null 2>&1; then
    PKG="dnf"; YUM_BIN="yum"   # legacy RHEL: same repo/args, yum binary
  elif command -v pacman >/dev/null 2>&1; then
    PKG="pacman"
  else
    die "no supported package manager found (apt-get / dnf / yum / pacman). Supported families: Debian/Ubuntu & derivatives, Fedora/RHEL & derivatives, Arch & derivatives."
  fi
  [[ -f /etc/os-release ]] && . /etc/os-release
  log "detected: ${PRETTY_NAME:-${ID:-unknown}} (family: ${PKG})"
  command -v systemctl >/dev/null || die "systemd is required"
  [[ "$(dpkg --print-architecture 2>/dev/null || uname -m)" == "amd64" ]] || [[ "$(uname -m)" == "x86_64" ]] || die "this release currently requires amd64/x86_64"

  echo "  [preflight] checking virtualization support..."
  if [[ ! -e /dev/kvm ]]; then
    echo "  [preflight] FAIL: /dev/kvm is missing — VMs cannot run on this machine." >&2
    echo "  [preflight] Fix: enable virtualization in the BIOS/UEFI (Intel VT-x / AMD-V)," >&2
    echo "  [preflight] or if this is a VM, enable nested virtualization on the hypervisor." >&2
    exit 1
  fi
  local mem_kib avail_kib
  mem_kib="$(awk '/MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)"
  # MemTotal leaves out what the kernel and firmware reserve: a 2 GB machine
  # reads as 1.9 GiB or less.
  [[ "${mem_kib}" =~ ^[0-9]+$ && "${mem_kib}" -ge 1843200 ]] || die "a machine with at least 2 GB of RAM is required (found $((mem_kib/1024)) MiB)"
  avail_kib="$(df -Pk "$(dirname "${DATA_DIR}")" 2>/dev/null | awk 'NR==2 {print $4}')"
  if [[ "${avail_kib:-}" =~ ^[0-9]+$ ]]; then
    [[ "${avail_kib}" -ge 5242880 ]] || die "at least 5 GiB free space is required on ${DATA_DIR} (found $((avail_kib/1024)) MiB)"
  fi
  if command -v ip >/dev/null 2>&1; then
    # `ip route get 1.1.1.1` resolves a route via the kernel's routing
    # table (no DNS lookup involved — it's an AF_NETLINK query, not
    # getaddrinfo), so a host with several nameservers in resolv.conf is
    # NOT the failure mode here. The real failure mode, confirmed live:
    # a host/VM whose network is otherwise fully usable but where THAT
    # SPECIFIC IP is null-routed or firewalled (Cloudflare's 1.1.1.1 is a
    # common target for such policies) makes this single probe report
    # "no route to host" and abort the entire install, even though any
    # other destination resolves a route fine. Probe a small set of
    # well-known IPs and only fail if NONE of them yield a route; also
    # accept the mere presence of a default route as a last resort (a
    # host can be preflighted before its uplink has full internet
    # reachability, e.g. behind a proxy-only egress).
    local route_ok=0 probe_ip
    for probe_ip in 1.1.1.1 8.8.8.8 9.9.9.9; do
      if ip route get "${probe_ip}" >/dev/null 2>&1; then
        route_ok=1
        break
      fi
    done
    if [[ "${route_ok}" != 1 ]]; then
      ip -4 route show default 2>/dev/null | grep -q . && route_ok=1
    fi
    [[ "${route_ok}" == 1 ]] || die "no usable network route found"
  fi
  echo "  [preflight] ok — KVM, RAM, disk, arch and network look good"
}

# ── Package management ─────────────────────────────────────────────────
# pkg_installed reports whether $1 is CURRENTLY INSTALLED — used only as
# the skip-if-already-there optimization in pkg_install.
pkg_installed() {
  local p="$1"
  case "${PKG}" in
    apt)    dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q 'install ok installed' ;;
    dnf)    rpm -q "$p" >/dev/null 2>&1 ;;
    pacman) pacman -Q "$p" >/dev/null 2>&1 ;;
  esac
}
# pkg_available reports whether $1 CAN BE INSTALLED — already installed,
# or present in a configured repo. Used by install_incus() to decide
# whether Incus can be installed at all.
#
# This used to be conflated with pkg_installed(): the apt/pacman
# branches checked "is it installed?" (dpkg-query / pacman -Q), and the
# dnf branch (`dnf -q "$p"`) was not even valid dnf syntax (missing
# subcommand — it always fails, exit 2, regardless of the package).
# Net effect: on a fresh machine (nothing installed yet) this always
# reported "not available" for every package on every distro, so Incus
# was never auto-installed even where it genuinely exists in the repos
# (confirmed on Debian 13: `apt-cache show incus` succeeds, yet the old
# check always said no) — and on dnf specifically, EVERY runtime
# package always took the slow path in pkg_install (no early skip),
# since `dnf -q "$p"` can never return success.
pkg_available() {
  local p="$1"
  pkg_installed "$p" && return 0
  case "${PKG}" in
    apt)    apt-cache show "$p" >/dev/null 2>&1 ;;
    dnf)    "${YUM_BIN:-dnf}" -q list "$p" >/dev/null 2>&1 ;;
    pacman) pacman -Si "$p" >/dev/null 2>&1 ;;
  esac
}
# wait_for_packages lets the updates of a machine that has just booted end: they
# lock the package manager, for minutes on a new cloud VM.
wait_for_packages() {
  local said=0 end=$((SECONDS + ${WEBKVM_PKG_WAIT:-900})) from_cloud_init=0
  # cloud-init may be what runs this, and would never end.
  if grep -qs cloud-final /proc/self/cgroup; then from_cloud_init=1; fi
  # Not the ones in containers, which this machine also sees.
  while pgrep --ns $$ --nslist pid -x 'apt|apt-get|dpkg|dnf|dnf5|dnf-3|yum|rpm|pacman' >/dev/null 2>&1 ||
    [[ "${from_cloud_init}" == 0 && "$(timeout 10 cloud-init status 2>/dev/null)" == *running* ]]; do
    [[ "${said}" == 1 ]] || log "waiting for the updates of the system to end..."
    said=1
    [[ "${SECONDS}" -lt "${end}" ]] || { log "warning: they have not ended; continuing anyway"; return 0; }
    sleep 3
  done
}

pkg_install() {
  # Retry package installs: mirror timeouts (pacman/dnf/apt) are transient,
  # so a failed transaction is retried a couple of times before aborting.
  local failed=0 attempts="${WEBKVM_PKG_RETRIES:-3}" retry_delay="${WEBKVM_PKG_RETRY_DELAY:-4}"
  for p in "$@"; do
    pkg_installed "$p" && continue
    local ok=0
    for attempt in $(seq 1 "${attempts}"); do
      if case "${PKG}" in
        apt) apt-get install -y -o DPkg::Lock::Timeout=300 --no-install-recommends "$p" ;;
        dnf) "${YUM_BIN:-dnf}" install -y "$p" ;;
        pacman) pacman -S --needed --noconfirm "$p" ;;
      esac; then
        ok=1
        break
      fi
      if [[ "${attempt}" -lt "${attempts}" ]]; then
        log "package install failed for '${p}' (attempt ${attempt}/${attempts}); retrying in ${retry_delay}s..."
        sleep "${retry_delay}"
      fi
    done
    if [[ "${ok}" != 1 ]]; then
      echo "    failed to install: $p" >&2
      failed=1
    fi
  done
  [[ "${failed}" == 1 ]] && return 1
  return 0
}
pkg_update() {
  # Same retry policy for the package index refresh (apt update / dnf
  # check-update / pacman -Sy) — these hit the mirrors too.
  local attempts="${WEBKVM_PKG_RETRIES:-3}" retry_delay="${WEBKVM_PKG_RETRY_DELAY:-4}"
  local attempt=0
  while :; do
    attempt=$((attempt+1))
    if case "${PKG}" in
      apt) apt-get update ;;
      dnf) "${YUM_BIN:-dnf}" check-update >/dev/null 2>&1 || true ;;
      pacman)
        # Old ISOs ship a stale keyring -> signature errors on EVERY package.
        pacman -Sy --noconfirm archlinux-keyring >/dev/null 2>&1 || true
        pacman -Sy ;;
    esac; then
      return 0
    fi
    if [[ "${attempt}" -lt "${attempts}" ]]; then
      log "package index update failed (attempt ${attempt}/${attempts}); retrying in ${retry_delay}s..."
      sleep "${retry_delay}"
    else
      return 1
    fi
  done
}

setup_package_map() {
  case "${PKG}" in
    apt)
      # dnsmasq-utils (separate from dnsmasq-base): provides dhcp_release,
      # used by the API to release a DHCP lease on a nat/isolated network
      # (a real DHCPRELEASE — editing the leasefile by hand is not a safe
      # substitute, dnsmasq's in-memory lease table is authoritative).
      # nfs-common/cifs-utils: provide mount.nfs/mount.cifs, which
      # libvirt's own netfs storage-pool driver shells out to when
      # creating an NFS/SMB pool from the Storage page — without them,
      # pool creation fails at the mount(8) step with a libvirt error.
      # smbclient: the smbclient CLI, used by the storage/backup "browse
      # folders" feature to list SMB subdirectories without mounting —
      # separate from cifs-utils, which only provides mount.cifs.
      # gdisk/parted: the Storage > Host Disks "format" flow shells out to
      # sgdisk (GPT partitioning) and, as a fallback when sgdisk is
      # missing, parted (also partprobe, from the same package) — see
      # InitHostDiskDirectory/WipeHostDisk in internal/api/host_disks.go.
      # e2fsprogs/xfsprogs/btrfs-progs/f2fs-tools: mkfs.ext4/mkfs.xfs/
      # mkfs.btrfs/mkfs.f2fs, one per entry in the curated filesystem
      # catalog (supportedFilesystems) that same feature offers. Without
      # these, formatting a disk fails at the mkfs step with "$fs is not
      # installed on this host" — e2fsprogs is "required" priority on
      # Debian/Ubuntu and normally already present, but is listed
      # explicitly so a minimal/container base image doesn't skip it.
      RUNTIME_PACKAGES=(ca-certificates curl openssl xorriso xz-utils dnsmasq-base dnsmasq-utils libvirt-daemon-system libvirt-clients libvirt-daemon-driver-qemu qemu-system-x86 qemu-utils ovmf swtpm swtpm-tools virtinst libegl1 libgl1 libgles2 libgbm1 bridge-utils python3 iproute2 procps util-linux tar zstd nftables iptables nfs-common cifs-utils smbclient gdisk parted e2fsprogs xfsprogs btrfs-progs f2fs-tools smartmontools)
      ;;
    dnf)
      # dnsmasq-utils: same rationale as the apt branch above — provides
      # dhcp_release, not bundled in the base dnsmasq package on Fedora/RHEL.
      # nfs-utils/cifs-utils: same rationale as apt's nfs-common/cifs-utils
      # above — mount.nfs/mount.cifs for libvirt's netfs pool driver.
      # samba-client: Fedora/RHEL's package name for the smbclient CLI
      # (same "browse folders" rationale as apt's smbclient above).
      # gdisk/parted/e2fsprogs/xfsprogs/btrfs-progs/f2fs-tools: same
      # rationale as the apt branch above (host-disk format/partition
      # tooling) — package names are identical to apt/Debian on Fedora/RHEL.
      #
      # qemu-kvm-core, NOT qemu-kvm: on Fedora, qemu-kvm is a metapackage
      # that pulls every UI frontend, qemu-ui-gtk among them, and with it
      # GTK3, Mesa (53 MiB of DRI drivers alone), PipeWire, Wayland and
      # the Adwaita icon and font themes — 116 MiB of desktop on a
      # headless hypervisor, and 426 packages / 905 MiB where 104 / 227
      # do the job. None of it is reachable: WebKVM drives VMs over
      # libvirt and serves the console over VNC, whose support is
      # compiled into qemu-system-x86-core rather than shipped as a UI
      # plugin (verified: a VM created on a host without qemu-ui-gtk
      # still answers "RFB 003.008" on its VNC port).
      #
      # libvirt-daemon-kvm is likewise a metapackage that depends on the
      # qemu-kvm one, so it has to go too. The drivers it bundled are
      # named individually instead, plus libvirt-daemon itself for
      # libvirtd — without it there is no service to enable at all.
      RUNTIME_PACKAGES=(ca-certificates curl openssl xorriso xz dnsmasq dnsmasq-utils libvirt-daemon libvirt-daemon-driver-qemu libvirt-daemon-driver-storage libvirt-daemon-driver-network libvirt-daemon-driver-interface libvirt-daemon-driver-nodedev libvirt-daemon-driver-nwfilter libvirt-daemon-driver-secret libvirt-daemon-config-network libvirt-client qemu-kvm-core qemu-img edk2-ovmf swtpm swtpm-tools virt-install libglvnd-egl libglvnd-glx mesa-libgbm mesa-libGLES python3 iproute procps-ng util-linux tar zstd nftables nfs-utils cifs-utils samba-client gdisk parted e2fsprogs xfsprogs)
      # iptables: on RHEL/Rocky the package is iptables-nft, on Fedora it is iptables or iptables-nft
      if pkg_available iptables; then
        RUNTIME_PACKAGES+=(iptables)
      elif pkg_available iptables-nft; then
        RUNTIME_PACKAGES+=(iptables-nft)
      fi
      # Optional filesystem and legacy network utilities that exist on Fedora but were dropped on RHEL/Rocky
      RUNTIME_PACKAGES+=(smartmontools)
      for opt in bridge-utils btrfs-progs f2fs-tools; do
        if pkg_available "$opt"; then
          RUNTIME_PACKAGES+=("$opt")
        fi
      done
      ;;
    pacman)
      # Arch: bridge-utils was dropped (brctl replaced by `ip` from iproute2, already listed);
      # the setup-network bridge uses `ip link add ... type macvlan` and never needs brctl.
      # dnsmasq is required for the libvirt default NAT network (otherwise
      # "could not find dnsmasq in $PATH" and VMs never get an IP).
      # No separate dnsmasq-utils package here: Arch's own "dnsmasq"
      # package already bundles dhcp_release (confirmed:
      # /usr/bin/dhcp_release via `pacman -Ql dnsmasq`).
      # libisoburn (not "xorriso" — no such package on Arch, it's only a
      # "provides" satisfied by libisoburn): pacman resolves provides for
      # -S so "xorriso" would install fine here, but uninstall.sh's -R
      # needs the real, installed package name, so both lists must agree.
      # nfs-utils/cifs-utils: mount.nfs/mount.cifs for libvirt's netfs
      # pool driver, same rationale as the apt/dnf branches above.
      # smbclient: verified live against the Arch test VM (`pacman -Si
      # smbclient` → package "smbclient" 2:4.24.7-1, repo extra) — the
      # CLI used by the storage/backup "browse folders" feature.
      # gptfdisk (NOT "gdisk" — that name doesn't exist on Arch, it's
      # only a "provides" satisfied by gptfdisk, same libisoburn/xorriso
      # situation as above): provides sgdisk for the host-disk format
      # flow. parted/e2fsprogs/xfsprogs/btrfs-progs/f2fs-tools: same
      # rationale as the apt/dnf branches above. e2fsprogs ships in
      # Arch's base group already, but is listed explicitly so a
      # minimal/container base that skipped base-devel extras still
      # gets it.
      RUNTIME_PACKAGES=(ca-certificates curl openssl libisoburn xz libvirt qemu-full qemu-img swtpm edk2-ovmf libglvnd mesa python iproute2 procps-ng util-linux tar zstd virt-install dnsmasq nftables iptables nfs-utils cifs-utils smbclient gptfdisk parted e2fsprogs xfsprogs btrfs-progs f2fs-tools smartmontools)
      ;;
  esac
}

# ── Incus (containers, v2.2.0) ─────────────────────────────────────────
# install_incus installs the Incus daemon when WEBKVM_INSTALL_INCUS=1.
# It uses the NATIVE `incus` package on every package manager (apt /
# pacman / dnf) — snap is never used. If `incus` is unavailable it falls
# back to the legacy native `lxd` package; if neither exists it prints a
# warning and continues KVM-only (never aborts, never touches snap).
install_incus() {
  [[ "${WEBKVM_INSTALL_INCUS}" == "1" ]] || return 0
  log "installing Incus (containers) — WEBKVM_INSTALL_INCUS=1"
  local pkg="incus"
  local svc="incus"
  if ! pkg_available "${pkg}"; then
    if pkg_available lxd; then
      pkg="lxd"; svc="lxd"
      log "package 'incus' is not available; using the older 'lxd'"
    else
      log "warning: ${PKG} has no 'incus' or 'lxd' package. Install one by hand, following your distribution; WebKVM goes on with VMs only."
      return 0
    fi
  fi
  pkg_install "${pkg}" || true
  # Unprivileged containers need subuid/subgid ranges for root (Arch and Fedora
  # incus packages do not configure them by default) — without these, instance
  # creation fails with "System doesn't have a functional idmap setup".
  local subrange="root:1000000:1000000000"
  local idmap_changed=0
  if ! grep -qs "^root:1000000:1000000000" /etc/subuid 2>/dev/null; then
    echo "${subrange}" >> /etc/subuid
    idmap_changed=1
  fi
  if ! grep -qs "^root:1000000:1000000000" /etc/subgid 2>/dev/null; then
    echo "${subrange}" >> /etc/subgid
    idmap_changed=1
  fi
  if [[ "${idmap_changed}" == "1" ]]; then
    log "configured subuid/subgid for root (unprivileged containers)"
  fi
  systemctl enable --now "${svc}" >/dev/null 2>&1 || true
  if [[ "${idmap_changed}" == "1" ]]; then
    systemctl restart "${svc}" >/dev/null 2>&1 || true
  fi
  # A storage pool and the default profile, so that containers can be made. No
  # network: --auto would make incusbr0, and nobody asked for it.
  local -a init=(incus admin init) client=(incus)
  if [[ "${pkg}" == "lxd" ]]; then init=(lxd init); client=(lxc); fi
  if command -v "${client[0]}" >/dev/null 2>&1; then
    if [[ -z "$("${client[@]}" storage list -f csv 2>/dev/null)" ]]; then
      "${init[@]}" --preseed >/dev/null 2>&1 <<'YAML' || warn "${pkg} is installed but could not be set up; run '${init[*]}' by hand"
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
    "${client[@]}" profile set default security.nesting=true >/dev/null 2>&1 || true
  fi
  log "containers installed (${pkg}, ${PKG})"
}

# ── Networks ───────────────────────────────────────────────────────────
# The installer makes a network only when it is asked to. OpenMediaVault
# manages the networks of its host and undoes what others change in them, so
# there the bridge has to come from its web. The same functions are in
# scripts/setup-network.sh.
omv_detected() {
    [ -f /etc/openmediavault/config.xml ] || dpkg -s openmediavault >/dev/null 2>&1
}
# omv_bridge prints the bridge that OpenMediaVault has made, if there is one.
omv_bridge() {
    local path name
    for path in /sys/class/net/*/bridge; do
        [ -d "${path}" ] || continue
        name="$(basename "$(dirname "${path}")")"
        if grep -qs "<devicename>${name}</devicename>" /etc/openmediavault/config.xml ||
            grep -qsw "${name}" /etc/netplan/*openmediavault*.yaml; then
            echo "${name}"
            return 0
        fi
    done
    return 1
}
omv_how_to() {
    local card="$1" address="$2"
    echo "  OpenMediaVault manages the networks of this host, so vmbr0 or br0 is not made"
    echo "  from here: make the bridge in the web of OpenMediaVault, in Network > Interfaces."
    echo "    1. Delete the entry of the card${card:+ ${card}}, and do not apply the changes yet: a"
    echo "       bridge only takes a card without an entry of its own."
    echo "    2. Create > Bridge. Choose the card, and in IPv4 give the bridge the address"
    echo "       that this host has now${address:+, ${address}}."
    echo "    3. Save, and apply the changes. OpenMediaVault calls the bridge br0."
    echo "  WebKVM sees the bridge by itself: there is nothing to install again."
}

# lan_card prints the network card with the default route. A VPN is not one.
lan_card() {
    local dev first=""
    for dev in $(ip -4 route show default 2>/dev/null | awk '{for (i = 1; i < NF; i++) if ($i == "dev") print $(i + 1)}'); do
        [ -n "${first}" ] || first="${dev}"
        if [ -e "/sys/class/net/${dev}/device" ] || [ -d "/sys/class/net/${dev}/bonding" ] ||
            [ -d "/sys/class/net/${dev}/bridge" ] || [ -e "/proc/net/vlan/${dev}" ]; then
            echo "${dev}"
            return 0
        fi
    done
    [ -z "${first}" ] || echo "${first}"
}
# host_bridge prints the bridge that has a network card of this host in it.
host_bridge() {
    local br port
    for br in "${BRIDGE_NAME:-vmbr0}" vmbr0 br0 "$(lan_card)"; do
        [ -n "${br}" ] && [ -d "/sys/class/net/${br}/bridge" ] || continue
        [ "${br}" != "$(lan_card)" ] || { echo "${br}"; return 0; }
        for port in "/sys/class/net/${br}/brif/"*; do
            port="${port##*/}"
            if [ -e "/sys/class/net/${port}/device" ] || [ -d "/sys/class/net/${port}/bonding" ] ||
                [ -e "/proc/net/vlan/${port}" ]; then
                echo "${br}"
                return 0
            fi
        done
    done
}
# is_wifi: an access point only takes frames from the address of the card, so a
# WiFi card cannot be in a bridge.
is_wifi() { [ -d "/sys/class/net/$1/wireless" ] || [ -e "/sys/class/net/$1/phy80211" ]; }
address_of() { [[ -z "$1" ]] || ip -4 -o addr show dev "$1" scope global 2>/dev/null | awk '{print $4; exit}'; }

choose_network() {
  local card address here
  card="$(lan_card)"; address="$(address_of "${card}")"; here="$(host_bridge)"
  case "${NETWORK_MODE}" in
    bridge) [[ "${WEBKVM_NAT_BRIDGE:-0}" != 1 ]] || NETWORK_MODE="both" ;;
    "") [[ -z "${BRIDGE_DHCP}${BRIDGE_STATIC_IP}" ]] || die "--bridge-dhcp and --bridge-static need --network=bridge or --network=both" ;;
    none | nat | both) ;;
    *) die "--network is none, bridge, nat or both, not '${NETWORK_MODE}'" ;;
  esac
  if omv_detected; then
    if here="$(omv_bridge)"; then
      ! interactive || echo "  OpenMediaVault has the bridge ${here}: the instances can use it as it is."
      choose NETWORK_MODE "Make another network for the instances?" none \
        "none|No, ${here} is enough" \
        "nat|vmbr1: private, inside this host, with a way out to the internet"
    else
      if interactive && [[ -z "${NETWORK_MODE}" ]]; then omv_how_to "${card}" "${address}"; fi
      choose NETWORK_MODE "Make a network for the instances now?" none \
        "none|No, I will make the bridge in OpenMediaVault" \
        "nat|vmbr1: private, inside this host, with a way out to the internet"
      [[ "${NETWORK_MODE}" == "nat" ]] || OMV_NEEDS_BRIDGE=1
      if [[ "${NETWORK_MODE}" == "bridge" || "${NETWORK_MODE}" == "both" ]]; then
        if [[ "${NETWORK_MODE}" == "both" ]]; then NETWORK_MODE="nat"; else NETWORK_MODE="none"; fi
        warn "this host has OpenMediaVault:"
        omv_how_to "${card}" "${address}"
      fi
    fi
    return 0
  fi
  if [[ -n "${here}" ]]; then
    ! interactive || echo "  This host has the bridge ${here}: the instances can use it as it is."
    choose NETWORK_MODE "Make another network for the instances?" none \
      "none|No, ${here} is enough" \
      "nat|vmbr1: private, inside this host, with a way out to the internet"
    return 0
  fi
  if [[ -n "${card}" ]] && is_wifi "${card}"; then
    ! interactive || echo "  ${card} is a WiFi card, and those cannot be in a bridge."
    choose NETWORK_MODE "Make a network for the instances now?" none \
      "none|No, I will make it later in the panel, under Networks" \
      "nat|vmbr1: private, inside this host, with a way out to the internet"
    [[ "${NETWORK_MODE}" != "bridge" && "${NETWORK_MODE}" != "both" ]] ||
      die "${card} is a WiFi card, and those cannot be in a bridge: use --network=nat, or a cable"
    return 0
  fi
  choose NETWORK_MODE "Make a network for the instances now?" none \
    "none|No, I will make it later in the panel, under Networks" \
    "bridge|vmbr0 on the card ${card:-of this host}: the instances are in your LAN, like this host" \
    "nat|vmbr1: private, inside this host, with a way out to the internet" \
    "both|Both of them"
  [[ "${NETWORK_MODE}" == "bridge" || "${NETWORK_MODE}" == "both" ]] || return 0
  if interactive && [[ -z "${BRIDGE_DHCP}${BRIDGE_STATIC_IP}" ]]; then
    local how=""
    choose how "The address of this host moves from the card to vmbr0. Which one will it have?" keep \
      "keep|The one it has now${address:+, ${address}}, as static" \
      "dhcp|The one that the router gives by DHCP" \
      "other|Another one"
    BRIDGE_DHCP="false"
    case "${how}" in
      dhcp) BRIDGE_DHCP="true" ;;
      other)
        ask BRIDGE_STATIC_IP "Address and prefix" "${address}" check_cidr
        ask BRIDGE_STATIC_GW "Gateway" "$(ip -4 route show default 2>/dev/null | awk '{print $3; exit}')" check_address
        ask BRIDGE_STATIC_DNS "DNS servers, with commas" "1.1.1.1,8.8.8.8"
        ;;
    esac
  fi
}

# network_plan tells what choose_network left.
network_plan() {
  local card; card="$(lan_card)"
  case "${NETWORK_MODE}" in
    bridge | both)
      if [[ -n "$(host_bridge)" ]]; then echo "the bridge $(host_bridge), which is there already"
      else
        echo "vmbr0 on the card ${card}. The connection of this host can drop for some seconds, and the network goes back to how it was if the router does not answer"
      fi ;;
  esac
  case "${NETWORK_MODE}" in
    nat | both) echo "vmbr1, private, 100.0.0.0/24" ;;
    none)
      if [[ "${OMV_NEEDS_BRIDGE}" == 1 ]]; then echo "none: the bridge has to be made in the web of OpenMediaVault"
      elif [[ -n "$(host_bridge)" ]]; then echo "none is made; $(host_bridge) is there already"
      else echo "none; you make them in the panel, under Networks"; fi ;;
  esac
}

# ── Settings ───────────────────────────────────────────────────────────
show_host() {
  local card address
  card="$(lan_card)"; address="$(address_of "${card}")"
  echo ""
  bold "This host"
  echo "  System:        ${PRETTY_NAME:-${ID:-unknown}}"
  echo "  Memory:        $(awk '/MemTotal:/ {printf "%.1f GB", $2 / 1048576}' /proc/meminfo)"
  echo "  Address:       ${address:-unknown}${card:+ on ${card}}"
  if omv_detected; then echo "  OpenMediaVault: yes, it manages the networks of this host"; fi
  if [[ -x "${BIN}" ]]; then echo "  WebKVM:        installed already; its data and settings stay"; fi
}

prompt_settings() {
  local again=0
  [[ ! -s "${CONFIG_PATH}" ]] || again=1
  if interactive; then show_host; echo ""; bold "Panel"; fi
  if [[ "${again}" == 1 ]]; then
    # The settings that are there win anyway.
    DEFAULT_PORT="${DEFAULT_PORT:-$(setting server.port)}"
    DEFAULT_BIND="${DEFAULT_BIND:-$(setting server.bind_addr)}"
    TLS_DOMAIN="${TLS_DOMAIN:-$(setting server.tls_domain)}"
    if [[ -z "${HTTPS}" && -n "$(setting server.tls_cert)" ]]; then HTTPS="yes"; fi
  fi
  ask DEFAULT_PORT "Port of the panel" "8080" check_port
  # All interfaces by default: the installer enables HTTPS by default, and
  # the backend refuses a plaintext non-loopback listener unless the
  # operator sets WEBKVM_ALLOW_INSECURE_HTTP=1.
  choose DEFAULT_BIND "Where will you open the panel from?" "0.0.0.0" \
    "0.0.0.0|Any computer of the network" \
    "127.0.0.1|Only this host (or an SSH tunnel, or a proxy in this host)"
  choose HTTPS "How will you open it?" yes \
    "yes|HTTPS, with a certificate made now (recommended)" \
    "no|HTTP, without encryption"
  [[ "${HTTPS}" == "yes" || "${HTTPS}" == "no" ]] || die "--https is yes or no, not '${HTTPS}'"
  if [[ "${HTTPS}" == "yes" ]]; then
    ask TLS_DOMAIN "Domain for the certificate, if you have one (enter = none)" ""
  fi
  if interactive && [[ -z "${WEBKVM_ADMIN_PASSWORD:-}" && ! -s "${DATA_DIR}/users.json" ]]; then
    ask_admin_password
  fi
  if interactive; then echo ""; bold "Containers"; fi
  if [[ -z "${WEBKVM_INSTALL_INCUS}" ]] && interactive; then
    if yes_no "Install Incus as well, for containers? VMs do not need it." y; then WEBKVM_INSTALL_INCUS=1; else WEBKVM_INSTALL_INCUS=0; fi
  fi
  WEBKVM_INSTALL_INCUS="${WEBKVM_INSTALL_INCUS:-1}"
  if interactive; then echo ""; bold "Networks"; fi
  choose_network
}

# weak_password prints what the panel would not like in a password.
weak_password() {
  local kinds=0 kind
  [[ "${#1}" -ge 12 && "${#1}" -le 128 ]] || { echo "from 12 to 128 characters"; return 0; }
  for kind in '[a-z]' '[A-Z]' '[0-9]' '[^a-zA-Z0-9]'; do if [[ "$1" =~ ${kind} ]]; then kinds=$((kinds + 1)); fi; done
  [[ "${#1}" -ge 16 || "${kinds}" -ge 3 ]] || echo "with less than 16 characters, use three of: small letters, capitals, digits, symbols"
}
ask_admin_password() {
  local first second wrong
  while :; do
    read -rs -p "  First password for the user admin (enter = a random one; the panel asks to change it): " first <"${TERMINAL}" || die "no answer"
    echo ""
    [[ -n "${first}" ]] || return 0
    wrong="$(weak_password "${first}")"
    if [[ -n "${wrong}" ]]; then echo "  ! ${wrong}"; continue; fi
    read -rs -p "  Again: " second <"${TERMINAL}" || die "no answer"
    echo ""
    if [[ "${first}" == "${second}" ]]; then break; fi
    echo "  ! they are not the same"
  done
  WEBKVM_ADMIN_PASSWORD="${first}"
}

show_plan() {
  local proto=http line label="Networks:    "
  [[ "${HTTPS}" != "yes" ]] || proto=https
  echo ""
  bold "What is going to be done"
  echo "  Panel:         ${proto}, port ${DEFAULT_PORT}, on ${DEFAULT_BIND}${TLS_DOMAIN:+, domain ${TLS_DOMAIN}}"
  if [[ "${WEBKVM_INSTALL_INCUS}" == 1 ]]; then echo "  Containers:    Incus"; else echo "  Containers:    no"; fi
  while IFS= read -r line; do echo "  ${label}  ${line}"; label="             "; done < <(network_plan)
  echo "  Packages:      libvirt, QEMU and what they need, with ${PKG}"
  echo "  Program, data: ${BIN}, ${DATA_DIR}"
}

# ── Self-signed certificate ────────────────────────────────────────────
gen_self_signed() {
  command -v openssl >/dev/null || die "openssl is required for HTTPS"
  install -d -m 0755 "${CERT_DIR}"
  local hn
  hn="$(printf '%s' "${HOSTNAME:-webkvm}" | tr -c 'A-Za-z0-9.-' '-' | sed 's/-\{2,\}/-/g;s/^-//;s/-$//')"
  [[ -n "${hn}" ]] || hn="webkvm"
  local san="DNS:webkvm,DNS:localhost,DNS:${hn}.local,IP:127.0.0.1"
  local lan_ip=""
  # Prefer the source address of the route actually used to reach the
  # internet: `hostname -I` returns every kernel address in UNSPECIFIED
  # order and can hand back docker0's 172.17.0.1 or libvirt's
  # 192.168.122.1 first — the cert then misses the LAN IP entirely
  # (same pitfall the install summary already documents).
  if command -v ip >/dev/null 2>&1; then
    lan_ip="$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") print $(i+1)}' || true)"
  fi
  if [[ -z "${lan_ip}" ]]; then
    # hostname(1) may be missing on minimal Arch — do not let pipefail trigger ERR trap.
    lan_ip="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
  fi
  [[ -n "${lan_ip}" ]] && san="${san},IP:${lan_ip}"
  [[ -n "${TLS_DOMAIN}" ]] && san="${san},DNS:${TLS_DOMAIN}"
  # Installing again keeps the certificate that people have trusted.
  local crt="${CERT_DIR}/webkvm.crt"
  if [[ -s "${crt}" && -s "${CERT_DIR}/webkvm.key" ]] && openssl x509 -in "${crt}" -noout -checkend 86400 >/dev/null 2>&1 &&
     { [[ -z "${lan_ip}" ]] || openssl x509 -in "${crt}" -noout -checkip "${lan_ip}" 2>/dev/null | grep -q "does match"; } &&
     { [[ -z "${TLS_DOMAIN}" ]] || openssl x509 -in "${crt}" -noout -checkhost "${TLS_DOMAIN}" 2>/dev/null | grep -q "does match"; }; then
    log "keeping the current certificate"
    return 0
  fi
  log "generating self-signed certificate (SAN=${san})..."
  openssl req -x509 -newkey rsa:2048 -nodes -days 3650 \
    -keyout "${CERT_DIR}/webkvm.key" -out "${CERT_DIR}/webkvm.crt" \
    -subj "/O=webkvm/CN=webkvm" -addext "subjectAltName=${san}" 2>/dev/null
  chmod 0600 "${CERT_DIR}/webkvm.key"
  chmod 0644 "${CERT_DIR}/webkvm.crt"
}

# Persist a scalar into config.json values without clobbering anything else.
persist_setting() {
  local key="$1" value="$2"
  [[ -f "${CONFIG_PATH}" ]] || return 0
  python3 - "${CONFIG_PATH}" "${key}" "${value}" <<'PY'
import json
import pathlib
import sys
path, key, value = sys.argv[1], sys.argv[2], sys.argv[3]
d = json.loads(pathlib.Path(path).read_text())
d.setdefault("values", {})[key] = value
tmp = pathlib.Path(path + ".tmp")
tmp.write_text(json.dumps(d, indent=2) + "\n")
tmp.chmod(0o600)
tmp.replace(path)
PY
}

# own_certificate reports whether the settings have a certificate that is not the
# one made here.
own_certificate() {
  [[ -f "${CONFIG_PATH}" ]] && python3 - "${CONFIG_PATH}" "${CERT_DIR}/webkvm.crt" <<'PY'
import json
import os
import sys
values = json.load(open(sys.argv[1])).get("values", {})
cert, key = values.get("server.tls_cert") or "", values.get("server.tls_key") or ""
sys.exit(0 if cert != sys.argv[2] and os.path.isfile(cert) and os.path.isfile(key) else 1)
PY
}

# remove_setting deletes a persisted setting (no-op when absent). Used by
# the plain-HTTP path so a previous install's TLS config cannot survive
# an explicit --https=no.
remove_setting() {
  local key="$1"
  [[ -f "${CONFIG_PATH}" ]] || return 0
  python3 - "${CONFIG_PATH}" "${key}" <<'PY'
import json
import pathlib
import sys
path, key = sys.argv[1], sys.argv[2]
d = json.loads(pathlib.Path(path).read_text())
if "values" in d and key in d["values"]:
    del d["values"][key]
    tmp = pathlib.Path(path + ".tmp")
    tmp.write_text(json.dumps(d, indent=2) + "\n")
    tmp.chmod(0o600)
    tmp.replace(path)
PY
}

# ── Main ───────────────────────────────────────────────────────────────
bold() { printf "\033[1m%s\033[0m\n" "$*"; }

echo ""
bold "webkvm standalone installer"
echo ""

preflight
setup_package_map
prompt_settings

if [[ "${DRY_RUN}" == 1 ]]; then
  echo ""
  log "── DRY-RUN (nothing was installed) ────────────"
  log "package family : ${PKG}"
  log "runtime packages that would be installed:"
  local_pkg=""
  for local_pkg in "${RUNTIME_PACKAGES[@]}"; do log "  · ${local_pkg}"; done
  if [[ "${WEBKVM_INSTALL_INCUS}" == "1" ]]; then
    log "containers     : Incus would be installed (WEBKVM_INSTALL_INCUS=1) and enabled"
  elif [[ "${WEBKVM_INCUS_ENABLED}" == "1" ]]; then
    log "containers     : enabled (WEBKVM_INCUS_ENABLED=1); Incus or LXD must be installed already"
  fi
  log "networks       : $(network_plan | paste -sd ';' - | sed 's/;/; /g')"
  log "binary         : ${BIN}"
  log "service        : ${SERVICE} (enable --now)"
  log "data           : ${DATA_DIR}"
  if [[ -x "${WEBKVM_BINARY:-}" ]]; then
    log "binary source  : ${WEBKVM_BINARY} (local)"
  elif [[ -x "${REPO_DIR}/backend/webkvm" ]]; then
    log "binary source  : ${REPO_DIR}/backend/webkvm (repo checkout)"
  elif [[ -n "${BIN_URL}" && -n "${BIN_SHA256}" ]]; then
    log "binary source  : download from WEBKVM_BINARY_URL"
  else
    log "binary source  : release tarball (webkvm-*.tar.gz) from GitHub"
  fi
  log "dry-run OK — nothing was changed."
  exit 0
fi

# Values are interpolated into a systemd unit. Reject whitespace / control
# chars / malformed paths rather than producing an ambiguous unit file.
[[ "${PREFIX}" == /* && "${PREFIX}" != *[[:space:]]* && "${PREFIX}" != *$'\n'* ]] || die "WEBKVM_PREFIX must be an absolute path without whitespace"
[[ "${DATA_DIR}" == /* && "${DATA_DIR}" != *[[:space:]]* && "${DATA_DIR}" != *$'\n'* ]] || die "WEBKVM_DATA_DIR must be an absolute path without whitespace"
[[ "${DEFAULT_BIND}" != *[[:space:]]* && "${DEFAULT_BIND}" != *$'\n'* ]] || die "WEBKVM_BIND_ADDR contains whitespace"
[[ "${DEFAULT_PORT}" =~ ^[0-9]+$ && ${DEFAULT_PORT} -ge 1 && ${DEFAULT_PORT} -le 65535 ]] || die "WEBKVM_PORT must be between 1 and 65535"

# Non-loopback bind over plain HTTP sends the session cookie and every
# password in clear text across the network.
case "${DEFAULT_BIND}" in
  127.*|::1|localhost|"") ;;
  *)
    if [[ "${HTTPS}" != "yes" ]]; then
      warn "bind address ${DEFAULT_BIND} is reachable from the network and HTTPS is OFF: logins and session cookies will travel in clear text. Re-run with --https=yes (or put a TLS reverse proxy in front) before exposing WebKVM beyond a trusted network."
    fi
    ;;
esac

show_plan
# The HA agent owns service start and stop, including on standby nodes.
case "$(systemctl is-enabled "${SERVICE}" 2>/dev/null || true)" in
  disabled|masked|masked-runtime) die "${SERVICE} is disabled or masked. For HA follow the control-plane upgrade procedure." ;;
esac
if command -v cibadmin >/dev/null && cibadmin --query --xpath '//primitive[@provider="webkvm" and @type="webkvm"]' >/dev/null 2>&1; then
  die "Pacemaker manages WebKVM. Follow the control-plane upgrade procedure."
fi

if interactive && ! yes_no "Go on?" y; then
  log "nothing was changed"
  exit 0
fi

# From here on it goes to the log as well. And a connection that drops, as when
# the address of this host moves to a bridge, does not leave the work half done.
if { : >>"${LOG_FILE}"; } 2>/dev/null; then
  { date; show_plan; } >>"${LOG_FILE}"
  trap '' HUP
  exec > >(exec tee -ia "${LOG_FILE}") 2>&1
  LOG_PID=$!
fi

export DEBIAN_FRONTEND=noninteractive

log "installing runtime dependencies (${PKG})"
wait_for_packages
pkg_update || log "warning: could not refresh the package index; continuing anyway"
FACTORY_NETWORK=0
if [[ -e /etc/libvirt/qemu/networks/default.xml ]]; then FACTORY_NETWORK=1; fi
pkg_install "${RUNTIME_PACKAGES[@]}" || die "runtime dependencies could not be installed"

# v2.1.0: optional LXD daemon for the container module (opt-in).
install_incus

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

# no_factory_network stops the network "default" (virbr0) that the packages of
# libvirt bring and start with the host: nobody asked for it, and WebKVM does not
# use it. $1 is 1 when it was there before installing, and then it stays as it is.
# The same function is in both installers.
no_factory_network() {
  [ "$1" != 1 ] || return 0
  virsh -c qemu:///system net-info default >/dev/null 2>&1 || return 0
  virsh -c qemu:///system net-autostart --disable default >/dev/null 2>&1 || true
  virsh -c qemu:///system net-destroy default >/dev/null 2>&1 || true
}

enable_libvirt || die "libvirt could not be started after installation"
no_factory_network "${FACTORY_NETWORK}"
shut_guests_down || warn "the VMs of this host will not be shut down in order when it is: enable libvirt-guests.service"
# Create the configuration directory for features that write under /etc.
install -d -m 0755 "${DATA_DIR}" "${DATA_DIR}/logs" "${DATA_DIR}/source" "${CERT_DIR}" /etc/webkvm
[[ -f "${CONFIG_PATH}" ]] && CONFIG_EXISTED=1

# ── Source of the binary ───────────────────────────────────────────────
# webkvm is distributed as a precompiled binary that embeds the frontend.
# The server only needs runtime packages (libvirt/qemu), never a toolchain.
SOURCE_BIN=""
if [[ -x "${WEBKVM_BINARY:-}" ]]; then
  SOURCE_BIN="${WEBKVM_BINARY}"
elif [[ -x "${SCRIPT_DIR}/webkvm" ]]; then
  SOURCE_BIN="${SCRIPT_DIR}/webkvm"
  log "using binary alongside installer: ${SOURCE_BIN}"
elif [[ -n "${BIN_URL}" ]]; then
  [[ "${BIN_URL}" == https://* ]] || die "WEBKVM_BINARY_URL must use HTTPS"
  [[ "${BIN_SHA256}" =~ ^[[:xdigit:]]{64}$ ]] || die "WEBKVM_BINARY_SHA256 must be a 64-character SHA-256 when downloading a binary"
  DOWNLOADED_BIN="$(mktemp /tmp/webkvm.XXXXXX)"
  log "downloading release binary"
  curl --fail --location --retry 3 --proto '=https' --tlsv1.2 "${BIN_URL}" -o "${DOWNLOADED_BIN}"
  chmod 0755 "${DOWNLOADED_BIN}"
  printf '%s  %s\n' "${BIN_SHA256}" "${DOWNLOADED_BIN}" | sha256sum --check --status || die "downloaded binary checksum mismatch"
  SOURCE_BIN="${DOWNLOADED_BIN}"
elif [[ -x "${REPO_DIR}/backend/webkvm" ]]; then
  SOURCE_BIN="${REPO_DIR}/backend/webkvm"
  log "using binary from repo checkout: ${SOURCE_BIN}"
else
  # Last resort: fetch the official release tarball (webkvm-*.tar.gz) from
  # GitHub Releases and extract the precompiled binary from it. This covers
  # `git clone` checkouts where backend/webkvm has not been built, and any
  # server that only has the installer script (curl | bash one-liner).
  log "fetching latest release tarball from GitHub..."
  RELEASE_API="https://api.github.com/repos/Slaker19/webkvm/releases/latest"
  RELEASE_TAG=$(curl -fsSL --retry 3 --proto '=https' --tlsv1.2 "${RELEASE_API}" 2>/dev/null | grep -o '"tag_name": *"[^"]*"' | head -1 | cut -d'"' -f4 || true)
  TARBALL_URL=$(curl -fsSL --retry 3 --proto '=https' --tlsv1.2 "${RELEASE_API}" 2>/dev/null | grep -o '"browser_download_url": *"[^"]*webkvm-[^"]*\.tar\.gz"' | head -1 | cut -d'"' -f4 || true)
  SHA256_URL=$(curl -fsSL --retry 3 --proto '=https' --tlsv1.2 "${RELEASE_API}" 2>/dev/null | grep -o '"browser_download_url": *"[^"]*SHA256SUMS[^"]*"' | head -1 | cut -d'"' -f4 || true)
  if [[ -n "${TARBALL_URL}" && -n "${SHA256_URL}" ]]; then
    DOWNLOADED_TARBALL="$(mktemp /tmp/webkvm.XXXXXX.tar.gz)"
    log "downloading release tarball from ${TARBALL_URL}"
    curl --fail --location --retry 3 --proto '=https' --tlsv1.2 "${TARBALL_URL}" -o "${DOWNLOADED_TARBALL}" || die "release tarball download failed"
    TARBALL_NAME=$(basename "${TARBALL_URL}")
    # Fail closed: the extracted binary runs as root — installing it
    # unverified would be an avatar of RCE.
    TARBALL_SHA256=$(curl -fsSL --retry 3 --proto '=https' --tlsv1.2 "${SHA256_URL}" 2>/dev/null | grep "${TARBALL_NAME}" | awk '{print $1}' || true)
    if [[ -n "${TARBALL_SHA256}" && "${TARBALL_SHA256}" =~ ^[[:xdigit:]]{64}$ ]]; then
      printf '%s  %s\n' "${TARBALL_SHA256}" "${DOWNLOADED_TARBALL}" | sha256sum --check --status || die "downloaded tarball checksum mismatch"
    else
      die "tarball checksum could not be verified (no SHA256SUMS entry for this asset); refusing to install an unverified binary as root"
    fi
    RELEASE_DIR="$(mktemp -d /tmp/webkvm-release.XXXXXX)"
    tar xzf "${DOWNLOADED_TARBALL}" -C "${RELEASE_DIR}" || die "failed to extract release tarball"
    if [[ -x "${RELEASE_DIR}/backend/webkvm" ]]; then
      DOWNLOADED_BIN="${RELEASE_DIR}/backend/webkvm"
      chmod 0755 "${DOWNLOADED_BIN}"
      SOURCE_BIN="${DOWNLOADED_BIN}"
      log "using binary extracted from release tarball: ${SOURCE_BIN}"
    else
      die "release tarball does not contain backend/webkvm"
    fi
  else
    die "no webkvm binary found. Provide one with WEBKVM_BINARY=<path>, WEBKVM_BINARY_URL=<https>+WEBKVM_BINARY_SHA256, build it with 'make dist' (the server never compiles), or check that a GitHub release for Slaker19/webkvm exists."
  fi
fi
[[ -x "${SOURCE_BIN}" ]] || die "binary not found: ${SOURCE_BIN}"
for command_name in curl python3 ip virsh qemu-img tar zstd; do
  command -v "${command_name}" >/dev/null || die "required command is missing: ${command_name}"
done

# ── Deploy binary + service ────────────────────────────────────────────
if [[ -f "${BIN}" ]]; then HAD_BIN=1; cp -f "${BIN}" "${PREVIOUS}"; fi
if [[ -f "${SERVICE_PATH}" ]]; then HAD_SERVICE=1; cp -f "${SERVICE_PATH}" "${SERVICE_PREVIOUS}"; fi
ROLLBACK_ARMED=1
# Validate dynamic linker compatibility before replacing the active binary
if command -v ldd >/dev/null 2>&1; then
  if ldd "${SOURCE_BIN}" 2>&1 | grep -q "not found"; then
    missing_libs="$(ldd "${SOURCE_BIN}" 2>&1 | grep "not found")"
    die "the binary ${SOURCE_BIN} is not dynamically compatible with this host:\n${missing_libs}\nEnsure the binary was built on or against the minimum supported distro version (e.g. glibc and libvirt.so.0)."
  fi
fi

# Upgrades may hand us the very binary that is already installed
# (WEBKVM_BINARY=/usr/local/bin/webkvm). install(1) fails on src==dst.
if [[ ! -e "${BIN}" ]] || [[ "${SOURCE_BIN}" != "${BIN}" && "$(realpath -e "${SOURCE_BIN}" 2>/dev/null)" != "$(realpath -e "${BIN}" 2>/dev/null)" ]]; then
  install -D -m 0755 "${SOURCE_BIN}" "${BIN}"
fi

# Deploy the CLI (webkvm-cli) if present next to the main binary. It is
# taken from the same source as the server binary, so the two always
# come from the same build: a sibling of WEBKVM_BINARY, the matching
# release asset, the release tarball, or a local `make cli` build in the
# checkout. No CLI binary is committed to git. The CLI is optional.
CLI_SRC=""
if [[ -x "${WEBKVM_BINARY:-}" ]]; then
  cli_dir="$(dirname "${WEBKVM_BINARY}")"
  if [[ -x "${cli_dir}/webkvm-cli" ]]; then
    CLI_SRC="${cli_dir}/webkvm-cli"
  fi
elif [[ -x "${SCRIPT_DIR}/webkvm-cli" ]]; then
  CLI_SRC="${SCRIPT_DIR}/webkvm-cli"
elif [[ -n "${BIN_URL}" ]]; then
  # Release assets are webkvm-<ver>-linux_amd64 / webkvm-cli-<ver>-linux_amd64
  # (see release.yml); a bare .../webkvm maps to .../webkvm-cli. Best-effort.
  bin_asset="${BIN_URL##*/}"
  if [[ "${bin_asset}" == webkvm-* ]]; then
    cli_url="${BIN_URL%/*}/webkvm-cli-${bin_asset#webkvm-}"
  else
    cli_url="${BIN_URL}-cli"
  fi
  if curl --fail --silent --location --retry 2 --proto '=https' --tlsv1.2 "${cli_url}" -o "${DOWNLOADED_BIN}.cli" 2>/dev/null; then
    CLI_SRC="${DOWNLOADED_BIN}.cli"
    chmod 0755 "${CLI_SRC}"
  fi
elif [[ -n "${RELEASE_DIR}" && -x "${RELEASE_DIR}/backend/webkvm-cli" ]]; then
  # Release-tarball fallback: ship the CLI bundled in the same tarball.
  CLI_SRC="${RELEASE_DIR}/backend/webkvm-cli"
elif [[ "${SOURCE_BIN}" == "${REPO_DIR}/backend/webkvm" && -x "${REPO_DIR}/backend/webkvm-cli" ]]; then
  # Local build in the checkout (`make build cli`), never a committed file.
  CLI_SRC="${REPO_DIR}/backend/webkvm-cli"
fi
if [[ -n "${CLI_SRC}" && -x "${CLI_SRC}" ]]; then
  install -D -m 0755 "${CLI_SRC}" "${PREFIX}/bin/webkvm-cli"
  log "CLI installed -> ${PREFIX}/bin/webkvm-cli"
fi

# Deploy system quick-backup script if available in checkout or release
BACKUP_SRC=""
if [[ -f "${REPO_DIR}/scripts/webkvm-backup.sh" ]]; then
  BACKUP_SRC="${REPO_DIR}/scripts/webkvm-backup.sh"
elif [[ -f "${SCRIPT_DIR}/scripts/webkvm-backup.sh" ]]; then
  BACKUP_SRC="${SCRIPT_DIR}/scripts/webkvm-backup.sh"
elif [[ -n "${RELEASE_DIR}" && -f "${RELEASE_DIR}/scripts/webkvm-backup.sh" ]]; then
  BACKUP_SRC="${RELEASE_DIR}/scripts/webkvm-backup.sh"
fi
if [[ -n "${BACKUP_SRC}" && -f "${BACKUP_SRC}" ]]; then
  install -D -m 0755 "${BACKUP_SRC}" "${PREFIX}/bin/webkvm-backup.sh"
  log "backup script installed -> ${PREFIX}/bin/webkvm-backup.sh"
fi

# Deploy the optional clustering helper. It installs/checks the HA stack on
# demand; the base install never enables or configures clustering.
HA_HELPER=""
if [[ -f "${REPO_DIR}/scripts/install-ha-stack.sh" ]]; then
  HA_HELPER="${REPO_DIR}/scripts/install-ha-stack.sh"
elif [[ -f "${SCRIPT_DIR}/scripts/install-ha-stack.sh" ]]; then
  HA_HELPER="${SCRIPT_DIR}/scripts/install-ha-stack.sh"
elif [[ -n "${RELEASE_DIR}" && -f "${RELEASE_DIR}/scripts/install-ha-stack.sh" ]]; then
  HA_HELPER="${RELEASE_DIR}/scripts/install-ha-stack.sh"
fi
if [[ -n "${HA_HELPER}" && -f "${HA_HELPER}" ]]; then
  install -D -m 0755 "${HA_HELPER}" "${PREFIX}/bin/webkvm-ha-stack"
  log "HA helper installed -> ${PREFIX}/bin/webkvm-ha-stack (optional, not enabled)"
fi

# Deploy the self-updater behind the UI's "Update" button (/#/status): the
# backend shells out to it instead of duplicating the download/verify/install
# logic. In a checkout the script ships in-tree; a `curl | bash` install only
# has the installer itself, so fetch the same file from the repository.
# Fails soft — without it the button answers with a clear error rather than
# the install aborting halfway.
UPDATE_SRC="${REPO_DIR}/packaging/standalone/update.sh"
UPDATE_TMP=""
if [[ ! -f "${UPDATE_SRC}" ]]; then
  # mktemp, never /tmp/webkvm-update.$$: a predictable name in a
  # world-writable directory lets a local user pre-create a symlink and
  # have this root curl overwrite the file it points at.
  UPDATE_TMP="$(mktemp /tmp/webkvm-update.XXXXXX)"
  # Pinned to the release tag (never to the moving `main` branch): this
  # script ends up in /usr/local/bin and runs as root from the UI's Update
  # button. The tag is the one the binary came from; for other install
  # sources it is taken from the latest release, or set WEBKVM_UPDATE_REF.
  UPDATE_REF="${WEBKVM_UPDATE_REF:-${RELEASE_TAG}}"
  if [[ -z "${UPDATE_REF}" && -n "${BIN_URL}" && "${BIN_URL}" =~ /releases/download/([^/]+)/ ]]; then
    UPDATE_REF="${BASH_REMATCH[1]}"
  fi
  if [[ -z "${UPDATE_REF}" ]]; then
    UPDATE_REF=$(curl -fsSL --retry 3 --proto '=https' --tlsv1.2 "https://api.github.com/repos/Slaker19/webkvm/releases/latest" 2>/dev/null | grep -o '"tag_name": *"[^"]*"' | head -1 | cut -d'"' -f4 || true)
  fi
  if [[ ! "${UPDATE_REF}" =~ ^[A-Za-z0-9._-]+$ ]]; then
    log "WARNING: could not determine a release tag for update.sh; not downloading it from a moving branch"
    UPDATE_REF=""
  fi
  if [[ -n "${UPDATE_REF}" ]] && curl --fail --silent --location --retry 3 --proto '=https' --tlsv1.2 \
      "https://raw.githubusercontent.com/Slaker19/webkvm/${UPDATE_REF}/packaging/standalone/update.sh" \
      -o "${UPDATE_TMP}" 2>/dev/null; then
    # Sanity-check the download: a 404 body or an HTML error page saved as
    # an executable in /usr/local/bin would be both useless and confusing.
    if head -1 "${UPDATE_TMP}" | grep -q '^#!/usr/bin/env bash' &&
      grep -q 'webkvm updater' "${UPDATE_TMP}" &&
      bash -n "${UPDATE_TMP}" 2>/dev/null; then
      UPDATE_SRC="${UPDATE_TMP}"
    else
      log "WARNING: downloaded update.sh failed its sanity check; ignoring it"
    fi
  fi
fi
# Fails soft, for real: `install` runs under `set -e`, so without the guard
# a failure here would abort the whole installation over an optional file.
if [[ -f "${UPDATE_SRC}" ]] && install -D -m 0755 "${UPDATE_SRC}" "${PREFIX}/bin/webkvm-update" 2>/dev/null; then
  log "updater installed -> ${PREFIX}/bin/webkvm-update"
else
  log "WARNING: update.sh unavailable; the UI 'Update' button will report an error until it is installed"
fi
if [[ -n "${UPDATE_TMP}" ]]; then rm -f "${UPDATE_TMP}"; fi

# Pass the initial admin password through to the backend's first boot via a
# 0600 file (<DATA_DIR>/admin-password.initial, consumed by user.NewStore and
# deleted after the first password change). It is NOT written into the unit's
# Environment=: that would expose it in `systemctl show`, /proc/<pid>/environ
# of every child process and the world-readable unit file.
if [[ -n "${WEBKVM_ADMIN_PASSWORD:-}" && ! -s "${DATA_DIR}/users.json" ]]; then
  ( umask 077; printf '%s' "${WEBKVM_ADMIN_PASSWORD}" > "${DATA_DIR}/admin-password.initial" )
  chmod 0600 "${DATA_DIR}/admin-password.initial"
fi
# v2.1.0: opt-in the container module in the systemd unit.
INCUS_ENV_LINE=""
[[ "${WEBKVM_INSTALL_INCUS}" == "1" || "${WEBKVM_INCUS_ENABLED}" == "1" ]] && INCUS_ENV_LINE="Environment=WEBKVM_INCUS_ENABLED=1"

install -D -m 0644 /dev/stdin "${SERVICE_PATH}" <<EOF
[Unit]
Description=WebKVM (standalone)
After=libvirtd.service virtqemud.service virtstoraged.service virtnetworkd.service virtlogd.service network-online.target local-fs.target remote-fs.target
Wants=network-online.target

[Service]
Type=simple
User=root
Group=root
Environment=DATA_DIR=${DATA_DIR}
Environment=REPO_DIR=${DATA_DIR}/source
Environment=BIND_ADDR=${DEFAULT_BIND}
Environment=PORT=${DEFAULT_PORT}
Environment=TMPDIR=/var/tmp
Environment=WEBKVM_LOG_FILE=${DATA_DIR}/logs/backend.log
# Self-update from /#/status (backend/internal/api/system.go refuses to run
# the updater unless this is "1"). Kill it with a drop-in if an admin
# session must not be able to install software as root.
Environment=WEBKVM_ALLOW_UPDATE=1
${INCUS_ENV_LINE}
WorkingDirectory=${DATA_DIR}
ExecStart=${BIN}
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
LimitNOFILE=65536
StandardOutput=journal
StandardError=journal
SyslogIdentifier=webkvm
# Hardening (see scripts/webkvm.service for the rationale). Conservative
# on purpose: NoNewPrivileges/ProtectKernelModules stay off (PAM /bin/login
# for the host terminal, modprobe md_mod for mdraid) and UMask is not set
# (storage-pool dirs must stay traversable by the qemu user). ProtectSystem
# is off because the optional Cluster/HA module runs apt/dnf/pacman from
# this service and must write /usr.
ProtectSystem=off
PrivateTmp=true
ProtectHostname=true
ProtectClock=true
RestrictRealtime=true
LockPersonality=true
SystemCallArchitectures=native
ReadWritePaths=${DATA_DIR} -/var/lib/libvirt /var/tmp -/etc/webkvm /etc/systemd/system -/etc/mdadm -/etc/netplan -/var/log/webkvm -/var/lib/incus

[Install]
WantedBy=multi-user.target
EOF

# ── Persist settings BEFORE the first start ────────────────────────────
# The backend reads server.bind_addr / server.port / server.tls_* from
# config.json and overrides the systemd unit env. Writing them before the
# first boot means a fresh install binds the requested port immediately
# (not the schema default 8080) and starts with HTTPS already enabled.
if [[ "${CONFIG_EXISTED}" == 0 ]]; then
  python3 - "${CONFIG_PATH}" "${DEFAULT_BIND}" "${DEFAULT_PORT}" <<'PY'
import json
import pathlib
import sys
path, bind, port = sys.argv[1], sys.argv[2], sys.argv[3]
d = {"values": {"server.bind_addr": bind, "server.port": int(port)}}
tmp = pathlib.Path(path + ".tmp")
tmp.write_text(json.dumps(d, indent=2) + "\n")
tmp.chmod(0o600)
tmp.replace(path)
PY
  log "wrote initial settings: bind=${DEFAULT_BIND} port=${DEFAULT_PORT}"
else
  log "preserving existing persistent server settings"
  # A --port/--bind passed on a reinstall is silently ignored by the
  # preserved config; say so instead of failing the health check with a
  # mystery port mismatch.
  if python3 - "${CONFIG_PATH}" "${DEFAULT_PORT}" <<'PY'
import json, pathlib, sys
try:
    v = json.loads(pathlib.Path(sys.argv[1]).read_text()).get("values", {})
    sys.exit(0 if int(v.get("server.port", 0)) != int(sys.argv[2]) else 1)
except Exception:
    sys.exit(1)
PY
  then
    warn "existing config keeps its own server.port; --port=${DEFAULT_PORT} is ignored (change it in Settings or delete ${CONFIG_PATH} for a fresh install)"
  fi
fi

# ── HTTPS ──────────────────────────────────────────────────────────────
if [[ "${HTTPS}" == "yes" ]]; then
  if own_certificate; then
    log "keeping the certificate set in the settings"
  else
    gen_self_signed
    persist_setting "server.tls_cert" "${CERT_DIR}/webkvm.crt"
    persist_setting "server.tls_key" "${CERT_DIR}/webkvm.key"
  fi
  if [[ -n "${TLS_DOMAIN}" ]]; then
    persist_setting "server.tls_domain" "${TLS_DOMAIN}"
  fi
else
  # An explicit plain-HTTP install must also win over TLS settings a
  # previous installation persisted: stale server.tls_cert/tls_key made
  # the backend serve HTTPS while the health check probed HTTP (and
  # vice versa the other way round).
  remove_setting "server.tls_cert"
  remove_setting "server.tls_key"
  remove_setting "server.tls_domain"
fi

systemctl daemon-reload
systemctl enable "${SERVICE}"
systemctl restart "${SERVICE}"

# ── Networks, if they were asked for ───────────────────────────────────
if [[ -x "${SETUP_NETWORK}" && -n "${NETWORK_MODE}" && "${NETWORK_MODE}" != "none" ]]; then
  log "wiring networks (mode=${NETWORK_MODE})..."
  args=()
  case "${NETWORK_MODE}" in
    nat) args+=(--nat) ;;
    bridge) args+=(--bridge) ;;
    both) args+=(--both) ;;
  esac
  if [[ "${NETWORK_MODE}" == "both" || "${NETWORK_MODE}" == "bridge" ]]; then
    # Without an address, vmbr0 keeps the one that the card has now.
    args+=(--apply)
    export BRIDGE_STATIC_IP BRIDGE_STATIC_GW BRIDGE_STATIC_DNS
    if [[ "${BRIDGE_DHCP}" == "true" && -z "${BRIDGE_STATIC_IP}" ]]; then args+=(--dhcp); fi
  fi
  # WebKVM works without them: what failed can be done again from the panel.
  if ! bash "${SETUP_NETWORK}" "${args[@]}"; then
    warn "the network could not be made; the reason is above. WebKVM is installed: make it in the panel, under Networks"
    NETWORK_MODE="failed"
  fi
fi

# ── Firewall: open the web UI port when a firewall is active ──────────
open_firewall_port() {
  local port="$1"
  if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld; then
    firewall-cmd --permanent --add-port="${port}/tcp" >/dev/null 2>&1 && firewall-cmd --reload >/dev/null 2>&1 \
      && log "firewalld: opened port ${port}/tcp"
  elif command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
    ufw allow "${port}/tcp" >/dev/null 2>&1 && log "ufw: allowed ${port}/tcp"
  else
    log "no active firewalld/ufw detected; nothing to open for port ${port}"
  fi
}
open_firewall_port "${DEFAULT_PORT}"

# ── Health check ───────────────────────────────────────────────────────
HEALTH_PORT="$(python3 - "${CONFIG_PATH}" "${DEFAULT_PORT}" <<'PY'
import json, pathlib, sys
try:
    values = json.loads(pathlib.Path(sys.argv[1]).read_text()).get("values", {})
    port = int(values.get("server.port", sys.argv[2]))
    print(port if 1 <= port <= 65535 else sys.argv[2])
except Exception:
    print(sys.argv[2])
PY
)"
PROTO="http"
if [[ "${HTTPS}" == "yes" ]]; then PROTO="https"; fi
# Prefer the protocol the persisted config actually serves: a preserved
# tls_cert from a previous install (or this run's HTTPS block) makes the
# backend HTTPS-only, and probing the wrong protocol wastes the whole
# health window before a false-negative rollback.
if python3 - "${CONFIG_PATH}" <<'PY'
import json, pathlib, sys
try:
    v = json.loads(pathlib.Path(sys.argv[1]).read_text()).get("values", {})
    cert, dom = v.get("server.tls_cert", ""), v.get("server.tls_domain", "")
    sys.exit(0 if (cert or dom) else 1)
except Exception:
    sys.exit(1)
PY
then PROTO="https"; fi
HEALTH_FILE="$(mktemp --tmpdir webkvm-health.XXXXXX)"
chmod 0600 "${HEALTH_FILE}"
ok=0
for _ in $(seq 1 30); do
  if curl -kfsS --max-time 2 "${PROTO}://127.0.0.1:${HEALTH_PORT}/api/health" >"${HEALTH_FILE}" 2>/dev/null; then ok=1; break; fi
  sleep 1
done
if [[ "${ok}" != 1 ]]; then
  journalctl -u "${SERVICE}" -n 80 --no-pager >&2 || true
  die "health check failed; previous binary was restored when available"
fi

systemctl is-active --quiet "${SERVICE}" || die "webkvm service is not active"
virsh -c qemu:///system list --all >/dev/null || die "libvirt qemu:///system is unavailable"
virsh -c qemu:///system pool-list --all >/dev/null || die "libvirt storage pools are unavailable"

INSTALL_SUCCEEDED=1
rm -f -- "${HEALTH_FILE}"

# ── Summary ────────────────────────────────────────────────────────────
# The LAN IP for the "Web UI" URL below MUST be the address reachable
# from other machines, not just any local address. `hostname -I` (the
# old approach here) returns every address the kernel knows about in
# unspecified order — on a host with Docker or libvirt's default NAT
# network active (both very common), it can return docker0's or
# virbr0's address FIRST, printing an unreachable-from-outside URL
# (confirmed live on two different distros: 192.168.122.1 on one,
# 172.17.0.1 on another — neither was the real LAN IP the installer had
# just configured on vmbr0/br0 a moment earlier). Use the same
# reliable technique already used above for the certificate's SAN: the
# source address of the route actually used to reach the internet.
lan_ip="$(ip route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") print $(i+1)}' || true)"
[ -n "${lan_ip}" ] || lan_ip="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
[ -n "${lan_ip}" ] || lan_ip="$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | head -1 | cut -d/ -f1 || true)"
echo ""
bold "=== webkvm installed successfully ==="
echo ""
echo "  Web UI:  ${PROTO}://${lan_ip}:${HEALTH_PORT}"
echo "           ${PROTO}://localhost:${HEALTH_PORT}"
if [[ "${CONFIG_EXISTED}" == 0 && "${DEFAULT_BIND}" == "127.0.0.1" ]]; then
  echo "           (bound to 127.0.0.1 only: use an SSH tunnel or a TLS reverse proxy, or set server.bind_addr to expose it on the LAN)"
fi
if [[ "${HTTPS}" == "yes" ]]; then
  own_certificate || echo "  Certificate: ${CERT_DIR}/webkvm.crt  (download it from the UI at /api/system/cert and trust it to remove the warning)"
  if [[ -n "${TLS_DOMAIN}" ]]; then
    echo "  Domain:   ${TLS_DOMAIN} (Let's Encrypt automatic — fallback to self-signed if unreachable)"
  fi
fi
if [[ -f "${DATA_DIR}/admin-password.initial" ]]; then
  echo "  Admin password: stored in ${DATA_DIR}/admin-password.initial (root-only, 0600); it is deleted after the first password change"
fi
echo ""
echo "  Networks:"
case "${NETWORK_MODE}" in
  bridge | both) echo "    - $(host_bridge): in your LAN; the instances get their address from the router" ;;
  failed) echo "    - they could not be made: see above" ;;
esac
case "${NETWORK_MODE}" in
  nat | both) echo "    - vmbr1: private, 100.0.0.0/24, with a way out to the internet" ;;
  none)
    if [[ "${OMV_NEEDS_BRIDGE}" == 1 ]]; then
      omv_how_to "$(lan_card)" "$(address_of "$(lan_card)")"
    elif [[ -n "$(host_bridge)" ]]; then
      echo "    - $(host_bridge) was there already: the instances can use it"
    else
      echo "    - none yet. Make one in the panel, under Networks, before the first instance"
    fi ;;
esac
echo ""
echo "  Commands:"
echo "    systemctl status webkvm   # service status"
echo "    journalctl -u webkvm -f   # follow logs"
echo ""
