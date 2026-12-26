#!/usr/bin/env bash
# webkvm Docker installer.
#
# Supported families (auto-detected by package manager, covers every
# derivative): Debian/Ubuntu & derivatives (apt), Fedora/RHEL & derivatives
# (dnf/yum), Arch & derivatives (pacman).
#
# Usage: sudo ./install.sh [--dry-run] [--source]
#   --dry-run  Run all preflight checks and print what WOULD be installed;
#              performs no system changes.
#   --source   Build the image locally (make docker-build) instead of
#              pulling the published slaker1908/webkvm image. Requires
#              Go + Node on this host (see README's "Build from source").
#
# Unlike the native installer (packaging/standalone/install.sh), webkvm
# itself is NOT installed on this host: it runs in a container that
# connects to the libvirtd THIS script sets up here. From a fresh server
# this script:
#   1. Preflight-checks KVM, RAM, disk, arch and network.
#   2. Installs libvirt/QEMU/KVM — the same hypervisor stack the native
#      install uses, since VMs are started by THIS host's libvirtd, never
#      inside the container (see docs/DOCKER.md). Does NOT install the
#      container-side tools (xorriso, openssl, nftables, …) — those live
#      in the image.
#   3. Installs Docker Engine + the compose plugin, if missing.
#   4. Deploys docker-compose.yml from this checkout with --network host
#      and --privileged (see docs/DOCKER.md for exactly why each mount/
#      privilege is needed).
#   5. Health-checks the running container and prints a summary.
#
# Interactive when run on a TTY; uses defaults when piped (one-liner).
# Every input is overridable via WEBKVM_* env vars.
set -Eeuo pipefail

DATA_DIR="${WEBKVM_DATA_DIR:-/opt/webkvm}"
DEFAULT_PORT="${WEBKVM_PORT:-8080}"
DOCKER_IMAGE="${WEBKVM_DOCKER_IMAGE:-slaker1908/webkvm:latest}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
COMPOSE_FILE="${REPO_DIR}/docker-compose.yml"

PKG=""
YUM_BIN=""
DRY_RUN=0
BUILD_SOURCE=0
for a in "$@"; do
  case "${a}" in
    --dry-run) DRY_RUN=1 ;;
    --source)  BUILD_SOURCE=1 ;;
  esac
done
[[ "${WEBKVM_DOCKER_SOURCE:-0}" == "1" ]] && BUILD_SOURCE=1

bold() { printf "\033[1m%s\033[0m\n" "$*"; }
log()  { printf '[webkvm-docker] %s\n' "$*"; }
die()  { printf '[webkvm-docker] ERROR: %s\n' "$*" >&2; exit 1; }

# ── Preflight ──────────────────────────────────────────────────────────
preflight() {
  [[ "${EUID}" -eq 0 ]] || die "run as root (sudo $0)"
  if command -v apt-get >/dev/null 2>&1; then
    PKG="apt"
  elif command -v dnf >/dev/null 2>&1; then
    PKG="dnf"; YUM_BIN="dnf"
  elif command -v yum >/dev/null 2>&1; then
    PKG="dnf"; YUM_BIN="yum"
  elif command -v pacman >/dev/null 2>&1; then
    PKG="pacman"
  else
    die "no supported package manager found (apt-get / dnf / yum / pacman)."
  fi
  [[ -f /etc/os-release ]] && . /etc/os-release
  log "detected: ${PRETTY_NAME:-${ID:-unknown}} (family: ${PKG})"
  command -v systemctl >/dev/null || die "systemd is required"
  [[ "$(dpkg --print-architecture 2>/dev/null || uname -m)" == "amd64" ]] || [[ "$(uname -m)" == "x86_64" ]] || die "this release currently requires amd64/x86_64"

  [[ -f "${COMPOSE_FILE}" ]] || die "docker-compose.yml not found next to this script (expected ${COMPOSE_FILE}) — run this from a webkvm checkout"

  echo "  [preflight] checking virtualization support..."
  if [[ ! -e /dev/kvm ]]; then
    echo "  [preflight] FAIL: /dev/kvm is missing — VMs cannot run on this machine." >&2
    echo "  [preflight] Fix: enable virtualization in the BIOS/UEFI (Intel VT-x / AMD-V)," >&2
    echo "  [preflight] or if this is a VM, enable nested virtualization on the hypervisor." >&2
    exit 1
  fi
  local mem_kib
  mem_kib="$(awk '/MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)"
  # MemTotal leaves out what the kernel and firmware reserve: a 2 GB machine
  # reads as 1.9 GiB or less.
  [[ "${mem_kib}" =~ ^[0-9]+$ && "${mem_kib}" -ge 1843200 ]] || die "a machine with at least 2 GB of RAM is required (found $((mem_kib/1024)) MiB)"
  if command -v ip >/dev/null 2>&1; then
    ip route get 1.1.1.1 >/dev/null 2>&1 || die "no usable network route found (required for --network host mode)"
  fi
  echo "  [preflight] ok — KVM, RAM, arch and network look good"
}

# ── Package management (same helpers/conventions as packaging/standalone) ─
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
# or present in a configured repo.
#
# Kept byte-for-byte in sync with packaging/standalone/install.sh: this
# used to be conflated with pkg_installed() here too (the apt/pacman
# branches checked "is it installed?", and the dnf branch `dnf -q "$p"`
# was not even valid dnf syntax — missing subcommand, always exit 2
# regardless of the package). On dnf that made EVERY package take the
# slow retry path in pkg_install on every run, since the early skip
# could never succeed.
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
  # Same retry policy for the package index refresh — mirrors time out too.
  local attempts="${WEBKVM_PKG_RETRIES:-3}" retry_delay="${WEBKVM_PKG_RETRY_DELAY:-4}"
  local attempt=0
  while :; do
    attempt=$((attempt+1))
    if case "${PKG}" in
      apt) apt-get update ;;
      dnf) "${YUM_BIN:-dnf}" check-update >/dev/null 2>&1 || true ;;
      pacman)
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

# Host only needs the hypervisor stack (VMs run under THIS host's
# libvirtd, never inside the container) — NOT xorriso/openssl/python3/
# nftables/etc., which the container brings itself. Keep this list in
# sync with packaging/standalone/install.sh's RUNTIME_PACKAGES minus the
# webkvm-binary-only tooling.
libvirt_packages() {
  case "${PKG}" in
    apt)    echo libvirt-daemon-system libvirt-clients libvirt-daemon-driver-qemu qemu-system-x86 qemu-utils ovmf swtpm swtpm-tools virtinst bridge-utils dnsmasq-base ;;
    # qemu-kvm-core / libvirt-daemon + named drivers instead of the
    # qemu-kvm and libvirt-daemon-kvm metapackages: on Fedora those drag
    # in every QEMU UI frontend (qemu-ui-gtk) and with it GTK3, Mesa,
    # PipeWire and the Adwaita themes — 116 MiB of desktop on a headless
    # hypervisor that never renders anything locally. Same rationale and
    # same list as packaging/standalone/install.sh.
    dnf)    echo libvirt-daemon libvirt-daemon-driver-qemu libvirt-daemon-driver-storage libvirt-daemon-driver-network libvirt-daemon-driver-interface libvirt-daemon-driver-nodedev libvirt-daemon-driver-nwfilter libvirt-daemon-driver-secret libvirt-daemon-config-network libvirt-client qemu-kvm-core qemu-img edk2-ovmf swtpm-tools virt-install bridge-utils dnsmasq ;;
    pacman) echo libvirt qemu-full qemu-img swtpm edk2-ovmf virt-install dnsmasq ;;
  esac
}

# Docker Engine + the compose plugin. Prefers each distro's own repos
# (no extra third-party repo to add) — good enough for `docker compose`.
# Fedora ships no package literally named "docker" (trademark); if
# moby-engine isn't available either, we stop and point at Docker's own
# install docs rather than silently adding their apt/dnf repo ourselves.
install_docker() {
  if command -v docker >/dev/null 2>&1; then
    log "Docker already installed: $(docker --version)"
  else
    log "installing Docker Engine..."
    case "${PKG}" in
      apt)    pkg_install docker.io || die "could not install docker.io — see https://docs.docker.com/engine/install/" ;;
      dnf)    pkg_install moby-engine || die "docker isn't in Fedora/RHEL's default repos under that name — add Docker's official repo per https://docs.docker.com/engine/install/fedora/ and re-run" ;;
      pacman) pkg_install docker || die "could not install docker — see https://docs.docker.com/engine/install/archlinux/" ;;
    esac
  fi
  systemctl enable --now docker
  # Compose: prefer the v2 plugin package where the distro ships it
  # (docker-compose-v2 / docker-compose-plugin); otherwise fall back to
  # the standalone v2 binary package `docker-compose`. Debian 13 trixie
  # and Fedora 44 do NOT ship the plugin under those *_plugin names, so
  # the fallback is required there. detect_compose() below accepts both.
  case "${PKG}" in
    apt)    pkg_install docker-compose-v2 || pkg_install docker-compose || log "warning: no docker-compose package available; detect_compose() will fail unless a compose binary exists" ;;
    dnf)    pkg_install docker-compose-plugin || pkg_install docker-compose || log "warning: no docker-compose package available; detect_compose() will fail unless a compose binary exists" ;;
    pacman) pkg_install docker-compose || true ;;
  esac
  if [[ -n "${SUDO_USER:-}" ]] && ! id -nG "${SUDO_USER}" 2>/dev/null | tr ' ' '\n' | grep -qx docker; then
    log "adding ${SUDO_USER} to the 'docker' group (re-login required for manual 'docker' use without sudo)"
    usermod -aG docker "${SUDO_USER}" || true
  fi
}

# Sets COMPOSE (array) to the working invocation: the v2 plugin
# ("docker compose") if present, else the standalone v1 binary
# ("docker-compose") — both understand this repo's docker-compose.yml.
detect_compose() {
  if docker compose version >/dev/null 2>&1; then
    COMPOSE=(docker compose)
  elif command -v docker-compose >/dev/null 2>&1; then
    COMPOSE=(docker-compose)
  else
    die "neither 'docker compose' nor 'docker-compose' is available after installing Docker"
  fi
}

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

enable_libvirtd() {
  enable_libvirt || die "libvirt could not be started after installation"
  shut_guests_down || log "warning: the VMs of this host will not be shut down in order when it is: enable libvirt-guests.service"
  for _ in $(seq 1 10); do
    virsh -c qemu:///system list --all >/dev/null 2>&1 && return 0
    sleep 1
  done
  die "libvirt qemu:///system did not become available after starting the daemon"
}

check_or_install_incus() {
  if [[ "${WEBKVM_INSTALL_INCUS:-1}" != "1" ]]; then
    return 0
  fi
  if command -v incus >/dev/null 2>&1; then
    systemctl is-active --quiet incus.service 2>/dev/null || systemctl enable --now incus.service 2>/dev/null || true
    log "host Incus daemon detected and active"
    return 0
  fi
  if command -v lxd >/dev/null 2>&1; then
    systemctl is-active --quiet lxd.service 2>/dev/null || systemctl enable --now lxd.service 2>/dev/null || true
    log "host LXD daemon detected and active"
    return 0
  fi
  if [[ "${PKG}" == "apt" ]] && apt-cache show incus >/dev/null 2>&1; then
    log "optional: installing host Incus daemon (containers support)..."
    apt-get install -y --no-install-recommends incus >/dev/null 2>&1 || true
    systemctl enable --now incus.service 2>/dev/null || true
  fi
}

# ── Main ────────────────────────────────────────────────────────────────
bold "webkvm Docker installer"
echo ""
preflight

read -r -a LIBVIRT_PKGS <<< "$(libvirt_packages)"
if [[ "${DRY_RUN}" == 1 ]]; then
  echo ""
  bold "=== DRY RUN — no changes will be made ==="
  echo "  Would install (libvirt/QEMU host packages): ${LIBVIRT_PKGS[*]}"
  echo "  Would install Docker Engine + compose plugin (if missing)"
  echo "  Would enable+start libvirtd and docker"
  echo "  Would run: ${COMPOSE_FILE}"
  if [[ "${BUILD_SOURCE}" == 1 ]]; then
    echo "  Would build the image locally: make -C ${REPO_DIR} docker-build"
  else
    echo "  Would pull image: ${DOCKER_IMAGE}"
  fi
  echo "  Would create DATA_DIR: ${DATA_DIR}"
  exit 0
fi

log "updating package index..."
pkg_update || log "warning: could not refresh the package index; continuing anyway"

log "installing libvirt/QEMU (host hypervisor stack: ${LIBVIRT_PKGS[*]})..."
FACTORY_NETWORK=0
if [[ -e /etc/libvirt/qemu/networks/default.xml ]]; then FACTORY_NETWORK=1; fi
pkg_install "${LIBVIRT_PKGS[@]}" || die "one or more libvirt/QEMU packages failed to install"
enable_libvirtd
no_factory_network "${FACTORY_NETWORK}"
check_or_install_incus

install_docker
detect_compose

install -d -m 0755 "${DATA_DIR}"
install -d -m 0755 "/etc/webkvm"

cd "${REPO_DIR}"
if [[ "${BUILD_SOURCE}" == 1 ]]; then
  log "building the image from source (make docker-build)..."
  make docker-build
else
  log "pulling ${DOCKER_IMAGE}..."
  "${COMPOSE[@]}" pull
fi

log "starting webkvm (network_mode: host, privileged: true — see docs/DOCKER.md)..."
"${COMPOSE[@]}" up -d

log "waiting for the backend to come up..."
ok=0
for _ in $(seq 1 30); do
  if curl -kfsS --max-time 2 "https://127.0.0.1:${DEFAULT_PORT}/api/health" >/dev/null 2>&1; then ok=1; break; fi
  sleep 1
done
if [[ "${ok}" != 1 ]]; then
  "${COMPOSE[@]}" logs --tail=80 webkvm >&2 || true
  die "health check failed — see the logs above ('docker compose logs -f webkvm' at ${REPO_DIR})"
fi

echo ""
bold "=== webkvm (Docker) installed successfully ==="
echo ""
lan_ip="$(hostname -I 2>/dev/null | awk '{print $1}')"
echo "  Web UI:  https://${lan_ip}:${DEFAULT_PORT}"
echo "           https://localhost:${DEFAULT_PORT}"
echo "  Certificate: ${DATA_DIR}/certs/webkvm.crt  (self-signed, generated on first boot)"
if [[ -f "${DATA_DIR}/admin-password.initial" ]]; then
  echo "  Admin password: $(cat "${DATA_DIR}/admin-password.initial")"
fi
echo ""
echo "  Manage it with: cd ${REPO_DIR} && docker compose {logs -f,restart,down}"
echo "  Update it with: cd ${REPO_DIR} && git pull && docker compose pull && docker compose up -d"
echo "  Full docs: docs/DOCKER.md"
