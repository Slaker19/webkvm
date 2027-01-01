#!/usr/bin/env bash
# Static/dry-run checks for installer invariants. Does not require root,
# apt/dnf/pacman, libvirt or a running service.
set -Eeuo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
INSTALL="${ROOT}/packaging/standalone/install.sh"

bash -n "${INSTALL}"
bash -n "${ROOT}/scripts/install-webkvm.sh"

# Exercise the package hook only up to the first filesystem change.
standby_guard="$(sed -n '/^unit_state=/,/^FRESH=0/p' "${ROOT}/packaging/nfpm/postinstall.sh")"
[[ "$standby_guard" == *FRESH=0 ]]
check_package_start() (
  local expected="$1" state="$2" managed="$3" CONFIG=/dev/null
  shift 3
  systemctl() { echo "$state"; }
  cibadmin() { [[ "$managed" == yes && "$*" == *'@type="webkvm"'* ]]; }
  result="$(eval "$standby_guard"; echo start)"
  if [[ "$expected" == start ]]; then [[ "$result" == start ]]; else [[ "$result" != *start ]]; fi
)
check_package_start start disabled no configure
check_package_start skip disabled no configure 0.1.23
check_package_start skip disabled no 2
check_package_start skip disabled no upgrade
check_package_start skip enabled yes configure
check_package_start start enabled no configure 0.1.23

# Missing optional configuration must not prevent systemd from starting.
grep -Eq '^ReadWritePaths=.* -/etc/webkvm([[:space:]]|$)' "${ROOT}/scripts/webkvm.service"
grep -Eq '^ReadWritePaths=.* -/etc/webkvm([[:space:]]|$)' "${INSTALL}"
grep -Eq '^ReadWritePaths=.* -/var/lib/libvirt([[:space:]]|$)' "${ROOT}/scripts/webkvm.service"
grep -Eq '^ReadWritePaths=.* -/var/lib/libvirt([[:space:]]|$)' "${INSTALL}"

# Legacy invariants that must survive.
grep -F 'WEBKVM_BINARY_SHA256' "${INSTALL}" >/dev/null
grep -F 'HEALTH_FILE' "${INSTALL}" >/dev/null
grep -F 'CONFIG_EXISTED' "${INSTALL}" >/dev/null
grep -F 'HEALTH_PORT' "${INSTALL}" >/dev/null
grep -F 'SERVICE_PREVIOUS' "${INSTALL}" >/dev/null
# One libvirt model, chosen the same way by every installer.
LIBVIRT_FN="$(sed -n '/^enable_libvirt() {$/,/^}$/p' "${INSTALL}")"
grep -F 'lv_has virtqemud.service' <<<"${LIBVIRT_FN}" >/dev/null
for other in packaging/nfpm/postinstall.sh packaging/docker/install.sh backend/internal/api/node_dependencies.sh; do
  [[ "$(sed -n '/^enable_libvirt() {$/,/^}$/p' "${ROOT}/${other}")" == "${LIBVIRT_FN}" ]] || { echo "enable_libvirt differs in ${other}" >&2; exit 1; }
done
# VMs that are shut down in order, unless the host was set up otherwise.
GUESTS_FN="$(sed -n '/^shut_guests_down() {$/,/^}$/p' "${INSTALL}")"
[[ -n "${GUESTS_FN}" ]]
for other in packaging/nfpm/postinstall.sh packaging/docker/install.sh; do
  [[ "$(sed -n '/^shut_guests_down() {$/,/^}$/p' "${ROOT}/${other}")" == "${GUESTS_FN}" ]] || { echo "shut_guests_down differs in ${other}" >&2; exit 1; }
done
(
  dir="$(mktemp -d)" on=1 enabled=""
  systemctl() {
    case "$*" in
      *cat*) return 0 ;;
      is-enabled*) return "${on}" ;;
      show*) echo "${dir}/conf (ignore_errors=yes)" ;;
      enable*) enabled=1 ;;
    esac
  }
  eval "${GUESTS_FN}"
  on=0 shut_guests_down; [[ ! -e "${dir}/conf" && -z "${enabled}" ]] || { echo "changed a host that does it already" >&2; exit 1; }
  shut_guests_down; grep -Fxq ON_BOOT=ignore "${dir}/conf" && [[ "${enabled}" == 1 ]] || { echo "the VMs are not shut down in order" >&2; exit 1; }
  echo ON_SHUTDOWN=suspend >"${dir}/conf"; enabled=""
  shut_guests_down; [[ "$(cat "${dir}/conf")" == ON_SHUTDOWN=suspend && -z "${enabled}" ]] || { echo "changed what the admin set up" >&2; exit 1; }
  rm -rf "${dir}"
)
# The network that comes with libvirt does not stay, unless it was there before.
FACTORY_FN="$(sed -n '/^no_factory_network() {$/,/^}$/p' "${INSTALL}")"
[[ -n "${FACTORY_FN}" && "$(sed -n '/^no_factory_network() {$/,/^}$/p' "${ROOT}/packaging/docker/install.sh")" == "${FACTORY_FN}" ]] || { echo "no_factory_network differs between the installers" >&2; exit 1; }
(
  calls="" defined=0
  virsh() { case "$*" in *net-info*) return "${defined}" ;; esac; calls+="${*:3} ;"; }
  eval "${FACTORY_FN}"
  no_factory_network 1; [[ -z "${calls}" ]] || { echo "changed a network that was there before" >&2; exit 1; }
  no_factory_network 0; [[ "${calls}" == "net-autostart --disable default ;net-destroy default ;" ]] || { echo "the network of libvirt stays: ${calls}" >&2; exit 1; }
  calls="" defined=1; no_factory_network 0; [[ -z "${calls}" ]] || { echo "no network to stop, but: ${calls}" >&2; exit 1; }
)
# Installing again keeps the certificate while it is good for this address.
(
  CERT_DIR="$(mktemp -d)" TLS_DOMAIN=""
  log() { echo "$*"; }
  ip() { echo "1.1.1.1 via 10.0.0.1 dev eth0 src ${ADDRESS}"; }
  die() { echo "$*" >&2; exit 1; }
  eval "$(sed -n '/^gen_self_signed() {$/,/^}$/p' "${INSTALL}")"
  ADDRESS=10.0.0.5; gen_self_signed >/dev/null; first="$(sha256sum <"${CERT_DIR}/webkvm.crt")"
  gen_self_signed >/dev/null; [[ "$(sha256sum <"${CERT_DIR}/webkvm.crt")" == "${first}" ]] || die "the certificate was replaced"
  ADDRESS=10.0.0.6; gen_self_signed >/dev/null; [[ "$(sha256sum <"${CERT_DIR}/webkvm.crt")" != "${first}" ]] || die "the certificate does not cover the new address"
  rm -rf "${CERT_DIR}"
)

# The updates of a new machine lock the package manager: wait for them, not for
# a cloud-init that is running this.
for f in "${INSTALL}" "${ROOT}/packaging/docker/install.sh"; do
  (
    eval "$(sed -n '/^wait_for_packages() {$/,/^}$/p' "${f}")"
    log() { :; }; sleep() { waits=$((waits + 1)); }; timeout() { shift; "$@"; }
    pgrep() { [[ "${waits}" -lt "${busy}" ]]; }
    cloud-init() { [[ "${waits}" -ge "${cloud}" ]] || echo "status: running"; }
    grep() { [[ "${inside}" == 1 ]]; }
    check() { busy="$1" cloud="$2" inside="$3" waits=0; wait_for_packages; [[ "${waits}" == "$4" ]] || { echo "${f}: waited ${waits} times, not $4" >&2; exit 1; }; }
    check 0 0 0 0; check 2 0 0 2; check 0 3 0 3; check 0 3 1 0
  )
done

# libvirt_case NAME UNITS ENABLED ACTIVE PRESET: what is enabled afterwards.
libvirt_case() {
  local dir; dir="$(mktemp -d)"
  tr ' ' '\n' <<<"$2" >"${dir}/units"; tr ' ' '\n' <<<"$3" >"${dir}/on"; tr ' ' '\n' <<<"$4" >"${dir}/active"
  mkdir "${dir}/presets"; [[ -z "$5" ]] || echo "enable virtqemud.socket" >"${dir}/presets/90.preset"
  (
    systemctl() {
      local unit="${*: -1}"
      case "$*" in
        *cat*) grep -Fxq "${unit}" "${dir}/units" ;;
        is-enabled*) grep -Fxq "${unit}" "${dir}/on" ;;
        is-active*) grep -Fxq "${unit}" "${dir}/active" ;;
        disable*) { grep -Fxv "${unit}" "${dir}/on" || true; } >"${dir}/new"; mv "${dir}/new" "${dir}/on" ;;
        enable*) grep -Fxq "${unit}" "${dir}/on" || echo "${unit}" >>"${dir}/on"; [[ "$*" != *--now* ]] || echo "${unit}" >>"${dir}/started" ;;
      esac
    }
    eval "${LIBVIRT_FN}"
    LIBVIRT_PRESETS="${dir}/presets" enable_libvirt || echo failed
    echo "$1: $(grep -E '^(libvirtd|virtqemud|virtsecretd)' "${dir}/on" | sort | tr '\n' ' ')/ $(sort "${dir}/started" 2>/dev/null | grep -cE '^(libvirtd|virtqemud)' || true)"
  )
  rm -rf "${dir}"
}
ONE="libvirtd.service libvirtd.socket" SPLIT="virtqemud.service virtqemud.socket virtstoraged.socket virtsecretd.socket"
diff - <(
  libvirt_case debian "${ONE}" "${ONE}" "${ONE}" ""
  libvirt_case fedora "${ONE} ${SPLIT}" "${SPLIT}" "${SPLIT}" preset
  libvirt_case fedora-both "${ONE} ${SPLIT}" "${ONE} ${SPLIT}" "${ONE}" preset
  libvirt_case arch "${ONE} ${SPLIT}" "" "" ""
  libvirt_case arch-both "${ONE} ${SPLIT}" "${ONE} virtqemud.socket" "virtqemud.socket" ""
  libvirt_case split-by-hand "${ONE} ${SPLIT}" "virtqemud.socket" "virtqemud.socket" ""
  libvirt_case one-by-hand "${ONE} ${SPLIT}" "libvirtd.service" "libvirtd.service" preset
  libvirt_case no-one "${SPLIT}" "" "" ""
  libvirt_case none "" "" "" ""
) <<'EXPECTED'
debian: libvirtd.service libvirtd.socket / 2
fedora: virtqemud.service virtqemud.socket virtsecretd.socket / 2
fedora-both: virtqemud.service virtqemud.socket virtsecretd.socket / 0
arch: libvirtd.service libvirtd.socket / 2
arch-both: libvirtd.service libvirtd.socket / 0
split-by-hand: virtqemud.service virtqemud.socket virtsecretd.socket / 2
one-by-hand: libvirtd.service libvirtd.socket / 2
no-one: virtqemud.service virtqemud.socket virtsecretd.socket / 2
failed
none: / 0
EXPECTED
if grep -E '^(Wants|Requires|BindsTo)=.*(libvirtd|virtqemud)' "${ROOT}/scripts/webkvm.service" "${INSTALL}"; then
  echo "the service must not ask for a libvirt daemon: it stops the other model" >&2; exit 1
fi
grep -F 'mktemp --tmpdir' "${INSTALL}" >/dev/null
grep -F 'virsh -c qemu:///system pool-list' "${INSTALL}" >/dev/null

# Multi-distro: all three package managers represented.
grep -F 'PKG="apt"' "${INSTALL}" >/dev/null
grep -F 'PKG="dnf"' "${INSTALL}" >/dev/null
grep -F 'PKG="pacman"' "${INSTALL}" >/dev/null

# Requires a precompiled binary (server never compiles); clear error otherwise.
grep -F 'WEBKVM_BINARY' "${INSTALL}" >/dev/null
grep -F 'no webkvm binary found' "${INSTALL}" >/dev/null
grep -F 'never compiles' "${INSTALL}" >/dev/null

# Deploys the CLI (webkvm-cli) alongside the main binary.
grep -F 'webkvm-cli' "${INSTALL}" >/dev/null
grep -F '${PREFIX}/bin/webkvm-cli' "${INSTALL}" >/dev/null

# HTTPS: self-signed cert generation + persisted TLS settings.
grep -F 'gen_self_signed' "${INSTALL}" >/dev/null
grep -F 'server.tls_cert' "${INSTALL}" >/dev/null
grep -F 'server.tls_key' "${INSTALL}" >/dev/null
grep -F 'server.tls_domain' "${INSTALL}" >/dev/null
grep -F '/api/system/cert' "${INSTALL}" >/dev/null

# Networks: NAT + bridge wiring is invoked through setup-network.sh.
grep -F 'setup-network.sh' "${INSTALL}" >/dev/null
grep -F 'NETWORK_MODE' "${INSTALL}" >/dev/null
grep -F -e '--bridge' "${INSTALL}" >/dev/null
grep -F -e '--nat' "${INSTALL}" >/dev/null

# A network is made only when it is asked for, and never the bridge of a host
# that OpenMediaVault manages.
SETUP_NET="${ROOT}/scripts/setup-network.sh"
bash -n "${SETUP_NET}"
if NET_MODE='' bash "${SETUP_NET}" >/dev/null 2>&1; then
  echo "setup-network.sh made a network that nobody asked for" >&2; exit 1
fi
bash "${SETUP_NET}" --help | grep -F -e '--nat' >/dev/null
for script in "${INSTALL}" "${ROOT}/packaging/nfpm/postinstall.sh"; do
  if grep -v '^ *#' "${script}" | grep -F 'init --auto' >&2; then
    echo "${script}: this makes incusbr0, which nobody asked for" >&2; exit 1
  fi
done
# The same functions in both scripts.
omv_functions() { sed -n '/^omv_detected() {/,/^}/p; /^omv_bridge() {/,/^}/p; /^omv_how_to() {/,/^}/p; /^lan_card() {/,/^}/p; /^host_bridge() {/,/^}/p; /^is_wifi() {/p' "$1"; }
[ -n "$(omv_functions "${INSTALL}")" ]
diff <(omv_functions "${INSTALL}") <(omv_functions "${SETUP_NET}")
# The check of OpenMediaVault comes before the first change.
[ "$(grep -n '&& omv_detected; then' "${SETUP_NET}" | cut -d: -f1)" -lt "$(grep -n 'if ! make_bridge; then' "${SETUP_NET}" | cut -d: -f1)" ]

# choose_mode MODE OMV HOST_BRIDGE [ANSWERS] prints the network that the
# installer would make on such a host. Without ANSWERS there is no terminal.
choose_mode() (
  set -euo pipefail
  eval "$(sed -n '/^die() {/p; /^warn() {/p; /^interactive() {/p; /^answer() {/p; /^ask() {/,/^}/p; /^choose() {/,/^}/p; /^check_address() {/p; /^check_cidr() {/p; /^choose_network() {/,/^}/p' "${INSTALL}")"
  omv_functions "${INSTALL}" >"${WORK}/omv.sh"; . "${WORK}/omv.sh"
  lan_card() { echo eth0; }
  address_of() { echo 192.0.2.7/24; }
  eval "omv_detected() { [ '$2' = yes ]; }"
  eval "omv_bridge() { [ -n '$3' ] && echo '$3'; }"
  eval "host_bridge() { echo '$3'; }"
  eval "is_wifi() { [ '${WIFI:-no}' = yes ]; }"
  NETWORK_MODE="$1" OMV_NEEDS_BRIDGE=0 BRIDGE_DHCP="" BRIDGE_STATIC_IP="" BRIDGE_STATIC_GW="" BRIDGE_STATIC_DNS="" TERMINAL=""
  if [ $# -gt 3 ]; then
    TERMINAL=/dev/stdin
    choose_network <<<"$4" >"${WORK}/said" 2>&1
  else
    choose_network </dev/null >"${WORK}/said" 2>&1
  fi
  echo "${NETWORK_MODE} ${OMV_NEEDS_BRIDGE} ${BRIDGE_DHCP}${BRIDGE_STATIC_IP}"
)
expect_mode() {
  local want="$1" got; shift
  got="$(choose_mode "$@")" || got="failed"
  [ "${got% }" = "${want}" ] || { echo "network choice for '$*': got '${got}', want '${want}'" >&2; cat "${WORK}/said" >&2; exit 1; }
}
WORK="$(mktemp -d)"; trap 'rm -rf "${WORK}"' EXIT
expect_mode "none 0" "" no ""
expect_mode "bridge 0" bridge no ""
expect_mode "both 0" both no ""
expect_mode "none 0" "" no vmbr0
expect_mode "none 1" bridge yes ""
grep -F 'in the web of OpenMediaVault' "${WORK}/said" >/dev/null
expect_mode "nat 1" both yes ""
expect_mode "nat 0" nat yes ""
expect_mode "none 1" "" yes ""
[ ! -s "${WORK}/said" ]
expect_mode "bridge 0" bridge yes br0
expect_mode "failed" other no ""
# A WiFi card cannot be in a bridge.
WIFI=yes expect_mode "none 0" "" no ""
WIFI=yes expect_mode "nat 0" nat no ""
WIFI=yes expect_mode "failed" bridge no ""
WIFI=yes expect_mode "nat 0" "" no "" "2"

# The files of the host that setup-network.sh changes, on copies. with_net runs a
# command with the functions of the script.
with_net() ( cmd=("$@"); set -- --bridge; WEBKVM_ONLY_FUNCTIONS=1; . "${SETUP_NET}"; "${cmd[@]}" )
same() {
  diff -u "$1" - || { echo "setup-network.sh: $2 is not as expected" >&2; exit 1; }
}
cat >"${WORK}/interfaces" <<'EOF'
source /etc/network/interfaces.d/*
auto lo
iface lo inet loopback

# the LAN
allow-hotplug ens18
iface ens18 inet static
    address 192.0.2.7/24
    gateway 192.0.2.1
    mtu 9000
    up ip route add 198.51.100.0/24 via 192.0.2.9
    up ethtool -K ens18 tso off

iface ens18 inet6 auto
auto ens19
iface ens19 inet static
    address 203.0.113.5/24
EOF
cat >"${WORK}/interfaces.want" <<'EOF'
source /etc/network/interfaces.d/*
auto lo
iface lo inet loopback

# the LAN
allow-hotplug ens18
#webkvm# iface ens18 inet static
iface ens18 inet manual
#webkvm#     address 192.0.2.7/24
#webkvm#     gateway 192.0.2.1
    mtu 9000
#webkvm#     up ip route add 198.51.100.0/24 via 192.0.2.9
    up ethtool -K ens18 tso off

#webkvm# iface ens18 inet6 auto
auto ens19
iface ens19 inet static
    address 203.0.113.5/24
EOF
with_net ifupdown_without ens18 vmbr0 "${WORK}/ipv6" <"${WORK}/interfaces" | same "${WORK}/interfaces.want" "/etc/network/interfaces"
grep -Fxq "iface vmbr0 inet6 auto" "${WORK}/ipv6"

if python3 -c 'import yaml' 2>/dev/null; then
  export WEBKVM_SYS_NET="${WORK}/sys" WEBKVM_NETPLAN_DIR="${WORK}/netplan"
  mkdir -p "${WORK}/sys/"{ens18,ens19,lo} "${WORK}/netplan"
  mkdir "${WORK}/sys/ens18/device" "${WORK}/sys/ens19/device"
  echo 02:00:00:00:00:18 >"${WORK}/sys/ens18/address"; echo 02:00:00:00:00:19 >"${WORK}/sys/ens19/address"
  # One file with two cards, as the installer of Ubuntu writes it: the second
  # one keeps its address.
  cat >"${WORK}/netplan/50-cloud-init.yaml" <<'EOF'
network:
  version: 2
  ethernets:
    ens18:
      addresses: [192.0.2.7/24]
      routes: [{to: default, via: 192.0.2.1}]
      mtu: 9000
    ens19:
      addresses: [203.0.113.5/24]
EOF
  cp "${WORK}/netplan/50-cloud-init.yaml" "${WORK}/50.before"
  IP4=192.0.2.7/24 GW4=192.0.2.1 DNS=192.0.2.1,1.1.1.1 CARD_SEARCH="lan.example example.org" MORE_IPS="192.0.2.8/24 2001:db8::7/64" CARD_GW6=2001:db8::1 ROUTES="198.51.100.0/24,192.0.2.9" \
    with_net netplan_edit ens18 02:00:00:00:00:18 vmbr0 "${WORK}/netplan/zz.yaml" >/dev/null
  cmp "${WORK}/50.before" "${WORK}/netplan/50-cloud-init.yaml.webkvm-before"
  same "${WORK}/netplan/50-cloud-init.yaml" "the file of netplan" <<'EOF'
network:
  version: 2
  ethernets:
    ens18:
      mtu: 9000
      dhcp4: false
      dhcp6: false
    ens19:
      addresses:
      - 203.0.113.5/24
EOF
  same "${WORK}/netplan/zz.yaml" "the bridge of netplan" <<'EOF'
# Managed by webkvm
network:
  version: 2
  bridges:
    vmbr0:
      interfaces:
      - ens18
      macaddress: 02:00:00:00:00:18
      dhcp4: false
      addresses:
      - 192.0.2.7/24
      - 192.0.2.8/24
      - 2001:db8::7/64
      routes:
      - to: 0.0.0.0/0
        via: 192.0.2.1
      - to: ::/0
        via: 2001:db8::1
      - to: 198.51.100.0/24
        via: 192.0.2.9
      nameservers:
        addresses:
        - 192.0.2.1
        - 1.1.1.1
        search:
        - lan.example
        - example.org
      parameters:
        stp: false
        forward-delay: 0
EOF
  # A pattern for all the cards, as in the cloud images: only one of them
  # changes. And DHCP for the bridge, with the renderer of the card.
  rm "${WORK}/netplan/"*
  cat >"${WORK}/netplan/50-cloud-init.yaml" <<'EOF'
network:
  version: 2
  ethernets:
    all-en:
      match: {name: "en*"}
      renderer: NetworkManager
      dhcp4: true
EOF
  [ "$(with_net netplan_edit ens18 02:00:00:00:00:18)" = "${WORK}/netplan/50-cloud-init.yaml" ]
  [ -z "$(with_net netplan_edit eth0 02:00:00:00:00:18)" ]
  with_net netplan_edit ens18 02:00:00:00:00:18 vmbr0 "${WORK}/netplan/zz.yaml" >/dev/null
  same "${WORK}/netplan/50-cloud-init.yaml" "the file of netplan with a pattern" <<'EOF'
network:
  version: 2
  ethernets:
    ens19:
      renderer: NetworkManager
      dhcp4: true
    ens18:
      renderer: NetworkManager
      dhcp4: false
      dhcp6: false
EOF
  same "${WORK}/netplan/zz.yaml" "the bridge of netplan with DHCP" <<'EOF'
# Managed by webkvm
network:
  version: 2
  bridges:
    vmbr0:
      interfaces:
      - ens18
      macaddress: 02:00:00:00:00:18
      dhcp4: true
      parameters:
        stp: false
        forward-delay: 0
      renderer: NetworkManager
EOF
  unset WEBKVM_SYS_NET WEBKVM_NETPLAN_DIR
else
  echo "  = python3-yaml is not here: the tests of netplan are skipped"
fi
# With questions: enter is none, a wrong answer is asked again.
expect_mode "none 0" "" no "" ""
expect_mode "nat 0" "" no "" $'9\n3'
expect_mode "bridge 0 false" "" no "" $'2\n1'
expect_mode "bridge 0 true" "" no "" $'2\n2'
expect_mode "both 0 false192.0.2.9/24" "" no "" $'4\n3\n192.0.2.9\n192.0.2.9/24\n192.0.2.1\n\n'
expect_mode "nat 0" "" yes "" $'3\n2'
grep -F 'in the web of OpenMediaVault' "${WORK}/said" >/dev/null
expect_mode "none 1" "" yes "" ""

# The one-liner gives the flags to the installer.
grep -F 'WEBKVM_INSTALL_REPO' "${ROOT}/scripts/install-webkvm.sh" >/dev/null
grep -F '"$@"' "${ROOT}/scripts/install-webkvm.sh" >/dev/null

# Preflight diagnostics.
grep -F '/dev/kvm' "${INSTALL}" >/dev/null
grep -F 'preflight' "${INSTALL}" >/dev/null

# Socket detection must use --no-pager (plain `systemctl cat` dies with
# SIGPIPE rc=141 in non-TTY contexts, falsely reading as "unit missing").
grep -F 'systemctl --no-pager cat' "${INSTALL}" >/dev/null

# Runtime deps the backend shells out to (firewall nft/iptables, xz for
# appliances) must exist in ALL THREE distro lists.
for pkg in nftables iptables; do
  grep -F "$pkg" "${INSTALL}" >/dev/null
done
grep -F 'xz-utils' "${INSTALL}" >/dev/null
grep -F 'swtpm swtpm-tools' "${INSTALL}" >/dev/null

# Storage > Host Disks format/mount (host_disks.go) shells out to sgdisk
# (gdisk/gptfdisk), parted/partprobe (parted) and one mkfs.* per entry in
# the curated filesystem catalog (e2fsprogs/xfsprogs/btrfs-progs/
# f2fs-tools) — check the installer (including optional tools), the
# nfpm/PKGBUILD manifests and the Docker image (a passed-through disk is
# formatted from inside the container, not the host).
for pkg in parted e2fsprogs xfsprogs btrfs-progs f2fs-tools; do
  grep -F "$pkg" "${INSTALL}" >/dev/null
  grep -F "$pkg" "${ROOT}/packaging/nfpm.deb.yaml" >/dev/null
  grep -F "$pkg" "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
  grep -F "$pkg" "${ROOT}/packaging/arch/PKGBUILD" >/dev/null
  grep -F "$pkg" "${ROOT}/Dockerfile" >/dev/null
done
# Rocky 9 has none of these in BaseOS or AppStream. Keep them weak
# dependencies so DNF still installs them where available.
for pkg in bridge-utils btrfs-progs f2fs-tools; do
  awk -v pkg="$pkg" '
    /^[^ ]/ { section = $1 }
    $1 == "-" && $2 == pkg {
      if (section == "depends:") exit 1
      if (section == "recommends:") found = 1
    }
    END { if (!found) exit 1 }
  ' "${ROOT}/packaging/nfpm.rpm.yaml"
done
# sgdisk's package is named differently per distro (gdisk on apt/dnf,
# gptfdisk on Arch) — checked separately instead of in the loop above.
grep -F 'gdisk' "${INSTALL}" >/dev/null
grep -F 'gptfdisk' "${INSTALL}" >/dev/null
grep -F 'gdisk' "${ROOT}/packaging/nfpm.deb.yaml" >/dev/null
grep -F 'gdisk' "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
grep -F 'gptfdisk' "${ROOT}/packaging/arch/PKGBUILD" >/dev/null
grep -F 'gdisk' "${ROOT}/Dockerfile" >/dev/null

# One portable server binary: libvirt is opened with dlopen so the artifact
# does not require symbol versions newer than the distro's libvirt (Ubuntu
# 24.04 has 10.0 while Debian 13/Fedora/Arch ship newer majors).
for shipped_in in \
  "${ROOT}/Makefile" \
  "${ROOT}/.github/workflows/release.yml" \
  "${ROOT}/Dockerfile" \
  "${ROOT}/packaging/standalone/update.sh"; do
  grep -F 'libvirt_dlopen' "${shipped_in}" >/dev/null
done

# The shared unit must tolerate a missing data dir on a fresh native
# package install (Arch post-install starts it before /opt/webkvm exists).
grep -Eq '^ReadWritePaths=-/opt/webkvm([[:space:]]|$)' "${ROOT}/scripts/webkvm.service"
# Fedora 44 names packages differently than the old RHEL-oriented list.
grep -F 'qemu-kvm-core' "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
grep -F 'iptables-nft' "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
grep -F 'libvirt-daemon-driver-qemu' "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
# The reference Arch package ships the same setup/updater/OCF assets.
for asset in \
  'packaging/standalone/update.sh' \
  'scripts/setup-network.sh' \
  'packaging/nfpm/postinstall.sh' \
  'packaging/ocf/webkvm' \
  'packaging/ocf/incus'; do
  grep -F "${asset}" "${ROOT}/packaging/arch/PKGBUILD" >/dev/null
done

# update.sh must match what `make dist` actually publishes (raw binary
# asset + SHA256SUMS with bare filenames), never a tarball as binary.
grep -F 'webkvm-cli' "${ROOT}/packaging/standalone/update.sh" >/dev/null
# The CLI asset must actually be fetched and installed, not only mentioned in a comment.
grep -F 'CLI_NAME="webkvm-cli-${TAG#v}-linux_amd64"' "${ROOT}/packaging/standalone/update.sh" >/dev/null
grep -F 'fetch_asset "${CLI_NAME}"' "${ROOT}/packaging/standalone/update.sh" >/dev/null
grep -F 'mv -fT -- "${CLI_STAGE}" "${CLI}"' "${ROOT}/packaging/standalone/update.sh" >/dev/null
grep -F 'SHA256SUMS' "${ROOT}/packaging/standalone/update.sh" >/dev/null
bash -n "${ROOT}/packaging/standalone/update.sh"
bash -n "${ROOT}/packaging/standalone/uninstall.sh"

# The backend runs packaging/standalone/update.sh as webkvm-update, so every
# install flavour must ship it: nfpm packages, the tarball and release.yml's
# own copy of that tarball list (they drift apart otherwise).
for shipped_in in \
  "${ROOT}/packaging/nfpm.deb.yaml" \
  "${ROOT}/packaging/nfpm.rpm.yaml" \
  "${ROOT}/Makefile" \
  "${ROOT}/.github/workflows/release.yml"; do
  grep -F 'packaging/standalone/update.sh' "${shipped_in}" >/dev/null
done

# ...and every unit template must set the gate the backend enforces,
# otherwise the button answers 403 no matter how the binary was installed.
grep -F 'WEBKVM_ALLOW_UPDATE=1' "${ROOT}/packaging/standalone/install.sh" >/dev/null

# The optional Cluster/HA module installs apt/dnf/pacman packages from the
# service. ProtectSystem=full makes /usr read-only and every install fails
# with "Read-only file system", so both unit templates must keep it off.
grep -F 'ProtectSystem=off' "${ROOT}/scripts/webkvm.service" >/dev/null
grep -F 'ProtectSystem=off' "${ROOT}/packaging/standalone/install.sh" >/dev/null
if grep -qE '^[[:space:]]*ProtectSystem=full' "${ROOT}/scripts/webkvm.service" "${ROOT}/packaging/standalone/install.sh"; then
  printf 'error: ProtectSystem=full breaks the Cluster/HA installer\n' >&2
  exit 1
fi

# update.sh replaces the binary it is running under: the guards below are the
# difference between a failed update and a host left with no service at all.
# A single instance (two runs race over backup/stop/rename)...
grep -F 'flock -n 9' "${ROOT}/packaging/standalone/update.sh" >/dev/null
# ...verified rollback and updater replacement with mocked system commands...
bash "${ROOT}/packaging/standalone/test-updater.sh"
# ...and cleanup of the downloaded binary on every exit path, not just the
# happy one.
grep -F 'trap cleanup EXIT' "${ROOT}/packaging/standalone/update.sh" >/dev/null

# uninstall.sh must remove everything the installer and the updater leave behind.
(
  dir="$(mktemp -d)"; mkdir "${dir}/bin"; BIN="${dir}/bin/webkvm"
  for program in $(grep -oE '"\$\{PREFIX\}/bin/webkvm[^"]*"' "${INSTALL}" | tr -d '"' | sed 's/.*bin.//' | sort -u) webkvm webkvm.previous webkvm.new webkvm.rollback webkvm-cli.previous; do : >"${dir}/bin/${program}"; done
  eval "$(sed -n '/^rm -f .etc.systemd.system.webkvm.service /,/|| true$/p' "${ROOT}/packaging/standalone/uninstall.sh" | sed "s,/etc/systemd,${dir},")"
  left="$(ls "${dir}/bin")"; [[ -z "${left}" ]] || { echo "uninstall.sh leaves: ${left}" >&2; exit 1; }
  rm -rf "${dir}"
)

# Removing the data never goes into the share of a NAS, and a purge of the package
# keeps the disks of the VMs and the backups.
UNINSTALL="${ROOT}/packaging/standalone/uninstall.sh" POSTREMOVE="${ROOT}/packaging/nfpm/postremove.sh"
MOUNTS_FN="$(sed -n '/^remove_backup_mounts() {$/,/^}$/p' "${UNINSTALL}")"
[[ -n "${MOUNTS_FN}" && "$(sed -n '/^remove_backup_mounts() {$/,/^}$/p' "${POSTREMOVE}")" == "${MOUNTS_FN}" ]] || { echo "remove_backup_mounts differs" >&2; exit 1; }
(
  dir="$(mktemp -d)"; data="${dir}/opt/webkvm"; export WEBKVM_MOUNTINFO="${dir}/mountinfo"
  UNIT_DIR="${dir}/units" CREDENTIALS_DIR="${dir}/etc"; umounted=""
  systemctl() { :; }
  umount() { umounted+=" $*"; }
  eval "${MOUNTS_FN}"
  eval "$(sed -n '/^mounts_in() {$/,/^}$/p;/^purge_data() {$/,/^}$/p' "${POSTREMOVE}")"
  mkdir -p "${UNIT_DIR}" "${CREDENTIALS_DIR}"
  printf '[Unit]\nDescription=WebKVM NFS backup target mount\n[Mount]\nWhere=/mnt/copias\n' >"${UNIT_DIR}/mnt-copias.mount"
  printf '[Unit]\nDescription=Mine\n[Mount]\nWhere=/mnt/mine\n' >"${UNIT_DIR}/mnt-mine.mount"
  : >"${CREDENTIALS_DIR}/backup-smb-creds-t_1"; : >"${CREDENTIALS_DIR}/casa-bridge.sh"
  remove_backup_mounts >/dev/null
  [[ "${umounted}" == " -l /mnt/copias" && "$(ls "${UNIT_DIR}")" == mnt-mine.mount && "$(ls "${CREDENTIALS_DIR}")" == casa-bridge.sh ]] || { echo "backup mounts: ${umounted}" >&2; exit 1; }

  fill() {
    mkdir -p "${data}"/{pools/webkvm-disks,pools/nas,backup/default,backup/remote-runs/t_1,certs,metrics,logs,base-images,mine}
    touch "${data}"/{users.json,jwt.key,config.json,pools/webkvm-disks/vm.qcow2,pools/nas/film,backup/default/a.tar.zst,backup/sftp-secrets.json,certs/webkvm.key,mine/notes}
  }
  fill; : >"${WEBKVM_MOUNTINFO}"
  purge_data "${data}" >/dev/null
  left="$(cd "${data}" && find . -type f | sort | tr '\n' ' ')"
  [[ "${left}" == "./backup/default/a.tar.zst ./mine/notes ./pools/nas/film ./pools/webkvm-disks/vm.qcow2 " ]] || { echo "purge leaves: ${left}" >&2; exit 1; }
  # With a share mounted in it, nothing is deleted. mountinfo writes a space as \\040.
  fill; printf '36 35 98:0 / %s rw - nfs4 nas:/v rw\n' "${data}/pools/el\\040nas" >"${WEBKVM_MOUNTINFO}"
  [[ "$(purge_data "${data}")" == *"${data}/pools/el nas"* && -f "${data}/users.json" ]] || { echo "purge goes into a mounted share" >&2; exit 1; }
  # The same for uninstall.sh, which does delete it all when nothing is mounted.
  virsh() { :; }
  uninstall_data() { DATA_DIR="${data}" PURGE_DATA=1; eval "$(sed -n '/^if .*PURGE_DATA:-0.* == 1/,/^fi$/p' "${UNINSTALL}")"; }
  if ( uninstall_data ) >"${dir}/out" 2>&1; then echo "uninstall.sh does not stop at a mounted share" >&2; exit 1; fi
  [[ -f "${data}/users.json" && -f "${data}/pools/nas/film" ]] && grep -qF "${data}/pools/el nas" "${dir}/out" || { echo "uninstall.sh goes into a mounted share" >&2; exit 1; }
  : >"${WEBKVM_MOUNTINFO}"; ( uninstall_data ) >/dev/null
  [[ ! -e "${data}" ]] || { echo "uninstall.sh leaves $(ls "${data}")" >&2; exit 1; }
  # Only settings: nothing is left.
  rm -rf "${data}"; mkdir -p "${data}/certs" "${data}/pools/webkvm-disks"; touch "${data}/users.json"; : >"${WEBKVM_MOUNTINFO}"
  purge_data "${data}" >/dev/null; [[ ! -e "${data}" ]] || { echo "purge leaves $(find "${data}")" >&2; exit 1; }
  rm -rf "${dir}"
)

# Dockerfile: pinned base (never :rolling), backend shell-outs present,
# HEALTHCHECK with https+http fallback.
grep -F 'FROM ubuntu:' "${ROOT}/Dockerfile" | grep -v rolling >/dev/null
grep -F 'HEALTHCHECK' "${ROOT}/Dockerfile" >/dev/null
for pkg in util-linux procps iptables login curl; do
  grep -F "$pkg" "${ROOT}/Dockerfile" >/dev/null
done

# Native packages: nfpm configs + scripts + make targets exist.
test -f "${ROOT}/packaging/nfpm.deb.yaml"
test -f "${ROOT}/packaging/nfpm.rpm.yaml"
test -f "${ROOT}/packaging/nfpm/postinstall.sh"
grep -F 'postinstall' "${ROOT}/packaging/nfpm.deb.yaml" >/dev/null
# With dnf, once everything is installed: Incus can come after this package.
grep -F 'posttrans: ./packaging/nfpm/postinstall.sh' "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
grep -F 'purge' "${ROOT}/packaging/nfpm/postremove.sh" >/dev/null
grep -qE '^deb:' "${ROOT}/Makefile"
grep -qE '^rpm:' "${ROOT}/Makefile"

printf 'standalone installer static checks: ok\n'
