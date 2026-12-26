#!/usr/bin/env bash
# Make a network for the instances of WebKVM: the one that is asked for, and
# nothing without a flag. The panel makes networks too, under Networks.
#
#   --bridge   vmbr0 on the network card of this host: the instances are in your
#              LAN, like this host. The address of the host moves from the card
#              to vmbr0, so its connection can drop for some seconds. A vmbr0 or
#              br0 that is there already is used as it is.
#   --nat      vmbr1, 100.0.0.0/24: private, inside this host, with a way out to
#              the internet. The card is not touched.
#   --both     both of them.
#
# With --bridge or --both:
#   --apply    do it. Without it, the script only tells what it would do.
#   --static   vmbr0 has the address that the card has now, as static (default).
#   --dhcp     vmbr0 asks the router for its address.
#
# It changes the configuration that this host uses for the card: netplan,
# NetworkManager, systemd-networkd or /etc/network/interfaces. The other cards
# stay as they are. If the router does not answer through vmbr0, everything goes
# back to how it was.
#
# On OpenMediaVault the bridge has to come from its web: --bridge uses the one
# that is there or tells how to make it, and changes nothing.
#
# Variables, for automation: NET_MODE (bridge, nat or both), BRIDGE_APPLY=1 (as
# --apply), BRIDGE_NAME (vmbr0), BRIDGE_SLAVE (the card), BRIDGE_STATIC_IP
# (address/prefix), BRIDGE_STATIC_GW and BRIDGE_STATIC_DNS (with commas).
#
# It can be run again: what is there already stays.

set -euo pipefail

usage() { awk 'NR>1 && /^#/{sub(/^# ?/,""); print; next} NR>1{exit}' "$0"; }

MODE="${NET_MODE:-}"
APPLY="${BRIDGE_APPLY:-0}"
BRIDGE_DHCP=false
while [[ $# -gt 0 ]]; do
    case "$1" in
        --nat)      MODE="nat" ;;
        --bridge)   MODE="bridge" ;;
        --both)     MODE="both" ;;
        --apply)    APPLY=1 ;;
        --dhcp)     BRIDGE_DHCP=true ;;
        --static)   BRIDGE_DHCP=false ;;
        -h|--help)  usage; exit 0 ;;
        *)          echo "Unknown flag: $1" >&2; exit 1 ;;
    esac
    shift
done

if [[ "${MODE}" != "bridge" && "${MODE}" != "nat" && "${MODE}" != "both" ]]; then
    usage >&2
    echo "" >&2
    echo "Nothing was changed: say which network to make with --bridge, --nat or --both." >&2
    exit 2
fi
# An address given by hand is a static one.
[ -z "${BRIDGE_STATIC_IP:-}" ] || BRIDGE_DHCP=false

in_container() {
    [ -f /run/.containerenv ] && return 0
    grep -qE 'docker|lxc|containerd' /proc/1/cgroup 2>/dev/null && return 0
    return 1
}

# --- files ------------------------------------------------------------------
MANAGED_MARKER="# Managed by webkvm"

write_managed_file() {
    local path="$1" content="$2"
    if [ -f "$path" ] && ! grep -qF "$MANAGED_MARKER" "$path"; then
        echo "  ! ${path}: exists without our marker, leaving alone"
        return 0
    fi
    local tmp
    tmp="$(mktemp)"
    {
        echo "$MANAGED_MARKER"
        echo "# DO NOT EDIT: re-run scripts/setup-network.sh to regenerate."
        echo
        echo "$content"
    } > "$tmp"
    install -m 0644 "$tmp" "$path"
    rm -f "$tmp"
    echo "  + ${path}: written"
}

# --- OpenMediaVault -----------------------------------------------------------
# OpenMediaVault writes the network configuration of the host from its own data at
# every change made in its web, and does not know about the ones of others. So
# its bridge is used if there is one, and never made from here. The same
# functions are in packaging/standalone/install.sh.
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

# --- the card of this host ----------------------------------------------------
# lan_card prints the network card with the default route. A VPN is not one. The
# same functions are in packaging/standalone/install.sh.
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

# read_card keeps what the card has now, to give it to the bridge.
read_card() {
    local addresses src
    addresses="$(ip -4 -o addr show dev "${CARD}" scope global 2>/dev/null || true)"
    src="$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p' | head -1 || true)"
    CARD_MAC="$(cat "/sys/class/net/${CARD}/address")"
    # The address the card was made with, if it uses another one.
    CARD_OWN_MAC="$(ip -d link show dev "${CARD}" | sed -n 's/.* permaddr \([0-9a-f:]*\).*/\1/p')"
    CARD_OWN_MAC="${CARD_OWN_MAC:-${CARD_MAC}}"
    CARD_IP="$(awk -v s="${src:-none}/" 'index($4, s) == 1 {print $4; exit}' <<<"${addresses}")"
    [ -n "${CARD_IP}" ] || CARD_IP="$(awk '{print $4; exit}' <<<"${addresses}")"
    CARD_DHCP=false
    if [ -n "${CARD_IP}" ] && grep -F " ${CARD_IP} " <<<"${addresses}" | grep -qw dynamic; then CARD_DHCP=true; fi
    CARD_GW="$(ip -4 route show default dev "${CARD}" 2>/dev/null | awk '$2 == "via" {print $3; exit}')"
    CARD_DNS="$(resolvectl dns "${CARD}" 2>/dev/null | sed -E 's/^[^:]*:[[:space:]]*//' |
        tr -s '[:space:]' '\n' | grep -E '^[0-9.]+$' | paste -sd, - || true)"
    [ -n "${CARD_DNS}" ] || CARD_DNS="$(awk '$1 == "nameserver" && $2 ~ /^[0-9.]+$/ && $2 !~ /^127\./ && !seen[$2]++ {print $2}' /etc/resolv.conf 2>/dev/null | paste -sd, - || true)"
    CARD_SEARCH="$({ resolvectl domain "${CARD}" 2>/dev/null | sed -E 's/^[^:]*:[[:space:]]*//' | grep . ||
        sed -n 's/^search[[:space:]]*//p' /etc/resolv.conf 2>/dev/null; } |
        tr -s '[:space:]' '\n' | grep -E '^[A-Za-z0-9][A-Za-z0-9.-]*$' | paste -sd' ' - || true)"

    # What was set by hand and is not the main address: other addresses, IPv6
    # and routes. What came by DHCP or from the router comes again by itself.
    MORE_IPS="$({
        awk -v m="${CARD_IP}" '!/ dynamic/ && $4 != m {print $4}' <<<"${addresses}"
        ip -6 -o addr show dev "${CARD}" scope global 2>/dev/null | awk '!/ dynamic/ && !/ temporary/ {print $4}'
    } | paste -sd' ' -)"
    CARD_GW6="$(ip -6 route show default dev "${CARD}" 2>/dev/null | awk '$2 == "via" && !/proto ra/ {print $3; exit}' || true)"
    ROUTES="$(ip -4 route show dev "${CARD}" 2>/dev/null | awk '$1 != "default" && $2 == "via" && !/proto dhcp/ {print $1 "," $3}' | paste -sd' ' -)"
}

# manager_of prints who configures the card: ifupdown, netplan, nm or networkd.
manager_of() {
    if command -v ifup >/dev/null 2>&1 &&
        grep -qsE "^[[:space:]]*iface[[:space:]]+$1([[:space:]]|$)" /etc/network/interfaces /etc/network/interfaces.d/*; then
        echo ifupdown
    elif command -v netplan >/dev/null 2>&1 && netplan_files "$1" | grep -q .; then
        echo netplan
    elif command -v nmcli >/dev/null 2>&1 && [ -d "/sys/class/net/$1/device" ] &&
        nmcli -t -f DEVICE,STATE device 2>/dev/null | grep -q "^$1:connected"; then
        echo nm
    elif networkctl --no-legend --no-pager list "$1" 2>/dev/null | awk '{print $NF}' | grep -q '^configur'; then
        echo networkd
    fi
}

# --- netplan ------------------------------------------------------------------
# netplan_edit CARD MAC [BRIDGE FILE]: prints the files of /etc/netplan that
# configure the card. With a bridge, it takes the addresses out of them, keeps a
# copy of each as FILE.webkvm-before, and writes the bridge to FILE. netplan
# merges its files and one cannot take away what another gives, so a new file is
# not enough. The other cards of those files stay.
netplan_edit() {
    IP4="${IP4:-}" GW4="${GW4:-}" DNS="${DNS:-}" SEARCH="${CARD_SEARCH:-}" GW6="${CARD_GW6:-}" MORE="${MORE_IPS:-}" ROUTES="${ROUTES:-}" \
        python3 - "$@" <<'PY'
import copy, fnmatch, glob, os, shutil, sys
import yaml

card, mac = sys.argv[1], sys.argv[2].lower()
bridge, out = (sys.argv[3], sys.argv[4]) if len(sys.argv) > 4 else ("", "")
NET = os.environ.get("WEBKVM_SYS_NET", "/sys/class/net")
DIR = os.environ.get("WEBKVM_NETPLAN_DIR", "/etc/netplan")
IP_KEYS = {"addresses", "gateway4", "gateway6", "routes", "routing-policy", "nameservers", "dhcp4", "dhcp6",
           "dhcp4-overrides", "dhcp6-overrides", "dhcp-identifier", "accept-ra", "ipv6-privacy",
           "ipv6-address-generation", "ipv6-address-token", "link-local", "optional-addresses", "critical"}


def read(path):
    try:
        with open(path) as f:
            return f.read().strip().lower()
    except OSError:
        return ""


def cards():
    return [c for c in sorted(os.listdir(NET)) if os.path.exists(os.path.join(NET, c, "device"))]


def is_of(name, entry, dev, address):
    """Whether the entry `name` of a section is the one of the card dev."""
    match = (entry or {}).get("match")
    if match is None:
        return name == dev
    if entry.get("set-name"):
        return entry["set-name"] == dev
    if not match:
        return False  # profiles that NetworkManager keeps in netplan
    if "macaddress" in match and str(match["macaddress"]).lower() != address:
        return False
    if "name" in match and not fnmatch.fnmatchcase(dev, match["name"]):
        return False
    if "driver" in match:
        driver = os.path.basename(os.path.realpath(os.path.join(NET, dev, "device", "driver")))
        wanted = match["driver"] if isinstance(match["driver"], list) else [match["driver"]]
        if not any(fnmatch.fnmatchcase(driver, d) for d in wanted):
            return False
    return True


names, changed, renderer = set(), {}, ""
for path in sorted(glob.glob(os.path.join(DIR, "*.yaml"))):
    if path == out:
        continue
    with open(path) as f:
        doc = yaml.safe_load(f) or {}
    network = doc.get("network") or {}
    found = False
    for section in ("ethernets", "bonds", "vlans"):
        entries = network.get(section) or {}
        for name in list(entries):
            entry = {} if entries[name] is None else entries[name]
            if not isinstance(entry, dict) or not is_of(name, entry, card, mac):
                continue
            found = True
            if not bridge:
                continue
            renderer = entry.get("renderer") or entries.get("renderer") or renderer
            others = [c for c in cards() if c != card and is_of(name, entry, c, read(os.path.join(NET, c, "address")))] \
                if "match" in entry else []
            if others:
                # A pattern for several cards: one entry for each, to change one.
                del entries[name]
                for c in others:
                    entries[c] = {k: copy.deepcopy(v) for k, v in entry.items() if k not in ("match", "set-name")}
                entry = {k: v for k, v in entry.items() if k not in ("match", "set-name")}
                name = card
            entry = {k: v for k, v in entry.items() if k not in IP_KEYS}
            if section == "ethernets":
                entry["dhcp4"] = False
                entry["dhcp6"] = False
            entries[name] = entry
            names.add(name)
    if not found:
        continue
    print(path)
    changed[path] = doc

if bridge:
    for path, doc in changed.items():
        shutil.copy2(path, path + ".webkvm-before")
        with open(path, "w") as f:
            yaml.safe_dump(doc, f, sort_keys=False, default_flow_style=False)
    env = os.environ
    br = {"interfaces": sorted(names), "macaddress": mac}
    addresses = ([env["IP4"]] if env["IP4"] else []) + env["MORE"].split()
    if env["IP4"]:
        br["dhcp4"] = False
    else:
        br["dhcp4"] = True
    if addresses:
        br["addresses"] = addresses
    routes = [{"to": "0.0.0.0/0", "via": env["GW4"]}] if env["IP4"] and env["GW4"] else []
    if env["GW6"]:
        routes.append({"to": "::/0", "via": env["GW6"]})
    routes += [{"to": r.split(",")[0], "via": r.split(",")[1]} for r in env["ROUTES"].split()]
    if routes:
        br["routes"] = routes
    if env["IP4"] and env["DNS"]:
        br["nameservers"] = {"addresses": [d for d in env["DNS"].split(",") if d]}
        if env["SEARCH"]:
            br["nameservers"]["search"] = env["SEARCH"].split()
    br["parameters"] = {"stp": False, "forward-delay": 0}
    if renderer:
        br["renderer"] = renderer
    fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write("# Managed by webkvm\n")
        yaml.safe_dump({"network": {"version": 2, "bridges": {bridge: br}}}, f, sort_keys=False, default_flow_style=False)
PY
}
netplan_files() { netplan_edit "$1" "$(cat "/sys/class/net/$1/address" 2>/dev/null)" 2>/dev/null; }

make_netplan() {
    NETPLAN_FILE="/etc/netplan/zz-webkvm-${BR}.yaml"
    NETPLAN_CHANGED="$(netplan_edit "${CARD}" "${CARD_MAC}" "${BR}" "${NETPLAN_FILE}")" || return 1
    local f
    for f in ${NETPLAN_CHANGED}; do echo "  + ${f}: ${CARD} without address; the file of before is ${f##*/}.webkvm-before"; done
    # netplan would apply half of a file with a mistake.
    netplan generate && netplan apply
}
undo_netplan() {
    local f
    rm -f "${NETPLAN_FILE}"
    for f in ${NETPLAN_CHANGED:-}; do mv "${f}.webkvm-before" "${f}"; done
    ip link del "${BR}" 2>/dev/null
    netplan apply
}

# --- NetworkManager -----------------------------------------------------------
# nm is nmcli with only its errors: not what went well, nor the warning that it
# gives on each call after an update of NetworkManager.
nm() {
    nmcli "$@" 2>&1 >/dev/null | grep -v "versions don't match" >&2
    return "${PIPESTATUS[0]}"
}
make_nm() {
    # The profiles of the card stay, but do not start by themselves.
    NM_BEFORE="$(nmcli -t -f UUID,DEVICE con show --active 2>/dev/null | awk -F: -v c="${CARD}" '$2 == c {print $1}')"
    local uuid
    for uuid in $(nmcli -t -f UUID con show 2>/dev/null); do
        [ "$(nmcli -g connection.interface-name con show "${uuid}" 2>/dev/null)" = "${CARD}" ] || [ "${uuid}" = "${NM_BEFORE}" ] || continue
        [ "$(nmcli -g connection.autoconnect con show "${uuid}" 2>/dev/null)" = "yes" ] || continue
        nm con modify "${uuid}" connection.autoconnect no || return 1
        NM_OFF="${NM_OFF:-} ${uuid}"
        echo "  = the connection '$(nmcli -g connection.id con show "${uuid}" 2>/dev/null)' stays, but does not start by itself"
    done
    nm con delete "${BR}" 2>/dev/null
    nm con delete "${BR}-slave" 2>/dev/null
    nm con add type bridge con-name "${BR}" ifname "${BR}" bridge.stp no bridge.mac-address "${CARD_MAC}" || return 1
    # By address: the name of a card can change, as when another one is added.
    nm con add type ethernet con-name "${BR}-slave" ifname "*" 802-3-ethernet.mac-address "${CARD_OWN_MAC}" master "${BR}" || return 1
    [ "$(cat "/sys/class/net/${CARD}/mtu")" = 1500 ] || nm con modify "${BR}-slave" 802-3-ethernet.mtu "$(cat "/sys/class/net/${CARD}/mtu")"
    if [ -n "${IP4}" ]; then
        nm con modify "${BR}" ipv4.method manual ipv4.addresses "${IP4}" ipv4.gateway "${GW4}" ipv4.dns "${DNS}" ipv4.dns-search "${CARD_SEARCH// /,}" || return 1
    fi
    local x
    for x in ${MORE_IPS}; do
        case "${x}" in *:*) nm con modify "${BR}" +ipv6.addresses "${x}" ;; *) nm con modify "${BR}" +ipv4.addresses "${x}" ;; esac
    done
    [ -z "${CARD_GW6}" ] || nm con modify "${BR}" ipv6.gateway "${CARD_GW6}"
    for x in ${ROUTES}; do nm con modify "${BR}" +ipv4.routes "${x%,*} ${x#*,}"; done
    nm con up "${BR}-slave" ifname "${CARD}"
    nm con up "${BR}"
    # NetworkManager can let the card go while it starts the bridge.
    ip link set "${CARD}" master "${BR}"
    ip link set "${CARD}" up
    ip link set "${BR}" up
}
undo_nm() {
    local uuid
    nm con delete "${BR}-slave"
    nm con delete "${BR}"
    for uuid in ${NM_OFF:-}; do nm con modify "${uuid}" connection.autoconnect yes; done
    for uuid in ${NM_BEFORE:-}; do nm con up "${uuid}"; done
}

# --- systemd-networkd ---------------------------------------------------------
# networkd uses the first file, by name, that matches an interface: with 00- ours
# win over the ones of the host, that stay for the other cards.
make_networkd() {
    local d=/etc/systemd/network now="" x
    now="$(networkctl --no-pager status "${CARD}" 2>/dev/null | sed -n 's/^ *Network File: *//p')"
    write_managed_file "${d}/00-webkvm-${BR}.netdev" "[NetDev]
Name=${BR}
Kind=bridge
MACAddress=${CARD_MAC}"
    # By address: the name of a card can change, as when another one is added.
    write_managed_file "${d}/00-webkvm-${CARD}.network" "[Match]
$(if [ -d "/sys/class/net/${CARD}/device" ]; then printf 'MACAddress=%s\nType=ether\n' "$(printf '%s\n' "${CARD_MAC}" "${CARD_OWN_MAC}" | sort -u | paste -sd' ' -)"
    else echo "Name=${CARD}"; fi)
$(if [ -f "${now}" ]; then awk '/^\[/ {on = ($0 == "[Link]"); if (on) print ""} on' "${now}"; fi)

[Network]
Bridge=${BR}
$(if [ -f "${now}" ]; then grep -E '^(VLAN|MACVLAN|IPVLAN|MACVTAP)=' "${now}"; fi)"
    write_managed_file "${d}/00-webkvm-${BR}.network" "[Match]
Name=${BR}

[Network]
$(if [ -n "${IP4}" ]; then
        echo "Address=${IP4}"
        [ -z "${GW4}" ] || echo "Gateway=${GW4}"
        for x in ${DNS//,/ }; do echo "DNS=${x}"; done
        [ -z "${CARD_SEARCH}" ] || echo "Domains=${CARD_SEARCH}"
    else echo "DHCP=ipv4"; fi
    for x in ${MORE_IPS}; do echo "Address=${x}"; done
    [ -z "${CARD_GW6}" ] || echo "Gateway=${CARD_GW6}"
    for x in ${ROUTES}; do printf '\n[Route]\nDestination=%s\nGateway=%s\n' "${x%,*}" "${x#*,}"; done)"
    systemctl restart systemd-networkd
}
undo_networkd() {
    rm -f "/etc/systemd/network/00-webkvm-${BR}".* "/etc/systemd/network/00-webkvm-${CARD}.network"
    ip link del "${BR}" 2>/dev/null
    systemctl restart systemd-networkd
}

# --- /etc/network/interfaces --------------------------------------------------
# ifupdown_without CARD BRIDGE: a file of ifupdown, from stdin, with the card
# without address. What it had stays as a comment.
ifupdown_without() {
    awk -v card="$1" -v br="$2" -v v6="${3:-}" '
        $1 ~ /^(iface|mapping|auto|allow-.*|no-auto-down|no-scripts|source|source-directory|rename|template)$/ {
            in4 = 0; off = 0; move6 = 0
            if ($1 == "iface" && $2 == card) {
                if ($3 == "inet6" && $4 == "static") off = 1
                else if ($3 == "inet6") { off = 1; move6 = 1 }
                else { in4 = 1; print "#webkvm# " $0; print "iface " card " inet manual"; next }
            }
        }
        move6 && v6 != "" {
            line = $0
            if ($1 == "iface") line = "iface " br " inet6 " $4
            print line >> v6
        }
        off && NF && $1 !~ /^#/ { print "#webkvm# " $0; next }
        in4 && ($1 ~ /^(address|netmask|network|broadcast|gateway|metric|pointopoint|scope|hostname|client|leasetime|vendor|dns-.*|dns_.*)$/ ||
                ($1 ~ /^(pre-up|up|post-up|down|pre-down|post-down)$/ && /route|addr/)) { print "#webkvm# " $0; next }
        { print }'
}
make_ifupdown() {
    local f x
    IFUPDOWN_BEFORE="/etc/network/before-webkvm"
    rm -rf "${IFUPDOWN_BEFORE}"
    mkdir -p "${IFUPDOWN_BEFORE}"
    for f in /etc/network/interfaces /etc/network/interfaces.d/*; do
        [ -f "${f}" ] || continue
        [ "${f}" = /etc/network/interfaces ] || grep -qE "^[[:space:]]*iface[[:space:]]+${CARD}([[:space:]]|$)" "${f}" || continue
        cp -p "${f}" "${IFUPDOWN_BEFORE}/" || return 1
        ifupdown_without "${CARD}" "${BR}" "${IFUPDOWN_BEFORE}/.ipv6" < "${IFUPDOWN_BEFORE}/${f##*/}" > "${f}" || return 1
        cmp -s "${f}" "${IFUPDOWN_BEFORE}/${f##*/}" || echo "  + ${f}: ${CARD} without address; the file of before is in ${IFUPDOWN_BEFORE}"
    done
    {
        printf '\n%s: the card %s and its address\nauto %s\n' "${MANAGED_MARKER}" "${CARD}" "${BR}"
        if [ -n "${IP4}" ]; then
            printf 'iface %s inet static\n    address %s\n' "${BR}" "${IP4}"
            [ -z "${GW4}" ] || echo "    gateway ${GW4}"
            [ -z "${DNS}" ] || echo "    dns-nameservers ${DNS//,/ }"
            [ -z "${CARD_SEARCH}" ] || echo "    dns-search ${CARD_SEARCH}"
        else
            echo "iface ${BR} inet dhcp"
        fi
        # Without bridge-ports, which needs the package bridge-utils.
        echo "    pre-up ip link show ${BR} >/dev/null 2>&1 || ip link add ${BR} address ${CARD_MAC} type bridge"
        echo "    pre-up ip link set ${CARD} master ${BR}"
        echo "    pre-up ip link set ${CARD} up"
        for x in ${MORE_IPS}; do echo "    up ip addr add ${x} dev ${BR} || true"; done
        for x in ${ROUTES}; do echo "    up ip route add ${x%,*} via ${x#*,} dev ${BR} || true"; done
        [ -z "${CARD_GW6}" ] || echo "    up ip -6 route add default via ${CARD_GW6} dev ${BR} || true"
        echo "    post-down ip link del ${BR} || true"
        # The IPv4 pre-up first creates the device used by IPv6.
        if [ -f "${IFUPDOWN_BEFORE}/.ipv6" ]; then cat "${IFUPDOWN_BEFORE}/.ipv6"; fi
    } >> /etc/network/interfaces
    stop_dhcp_client
    ip addr flush dev "${CARD}" scope global
    ifup "${BR}"
    # A DHCP client can take its servers with it when it stops.
    if [ -n "${DNS}" ] && [ ! -L /etc/resolv.conf ] && ! grep -qs '^nameserver' /etc/resolv.conf; then
        for x in ${DNS//,/ }; do echo "nameserver ${x}"; done >> /etc/resolv.conf
    fi
}
# stop_dhcp_client stops the DHCP client of the card without giving the address
# back: the bridge has it now.
stop_dhcp_client() {
    local pid
    for pid in $(pgrep -x dhclient; pgrep -x udhcpc); do
        if tr '\0' '\n' < "/proc/${pid}/cmdline" 2>/dev/null | grep -qx "${CARD}"; then kill -9 "${pid}"; fi
    done
    if command -v dhcpcd >/dev/null 2>&1 && pgrep -x dhcpcd >/dev/null; then dhcpcd -x "${CARD}"; fi
}
undo_ifupdown() {
    local f
    ifdown "${BR}"
    for f in "${IFUPDOWN_BEFORE}"/*; do
        case "${f##*/}" in
            interfaces) cp -p "${f}" /etc/network/interfaces ;;
            *) cp -p "${f}" "/etc/network/interfaces.d/${f##*/}" ;;
        esac
    done
    ip link del "${BR}" 2>/dev/null
    ip addr flush dev "${CARD}" scope global
    ifdown --force "${CARD}"
    ifup --force "${CARD}"
}

# --- the bridge ---------------------------------------------------------------
# answers GATEWAY INTERFACE: whether the router is at the other side. Some do not
# answer to ping, but all of them have to give their hardware address.
answers() {
    ping -c1 -W1 -I "$2" "$1" >/dev/null 2>&1 && return 0
    ip neigh show "$1" dev "$2" 2>/dev/null | grep -v FAILED | grep -q lladdr
}
# bridge_works waits for the bridge to have the card, an address and the router.
bridge_works() {
    local gw i
    for i in $(seq 40); do
        gw="${GW4}"
        [ -n "${IP4}" ] || gw="$(ip -4 route show default dev "${BR}" 2>/dev/null | awk '$2 == "via" {print $3; exit}')"
        if [ -e "/sys/class/net/${BR}/brif/${CARD}" ] && ip -4 -o addr show dev "${BR}" scope global | grep -q . &&
            { [ "${GW_BEFORE}" != 1 ] || { [ -n "${gw}" ] && answers "${gw}" "${BR}"; }; }; then
            return 0
        fi
        sleep 1
    done
    return 1
}
# change_network makes the bridge or leaves everything as it was. Its output goes
# to a file: a terminal over the network can be gone while it works.
change_network() {
    local ip4
    if "make_${MANAGER}" && bridge_works; then
        # An address left in the card is a second way to the same network.
        for ip4 in $(ip -4 -o addr show dev "${CARD}" scope global | awk '{print $4}'); do ip addr del "${ip4}" dev "${CARD}"; done
        return 0
    fi
    echo "  ! ${BR} does not reach the router: leaving the network of this host as it was" >&2
    ip -br addr show >&2
    "undo_${MANAGER}"
    return 1
}

make_bridge() {
    BR="${BRIDGE_NAME:-vmbr0}"
    BR_NAME="$(host_bridge)"
    if [ -n "${BR_NAME}" ]; then
        echo "  = this host has the bridge ${BR_NAME}: it is used as it is"
        return 0
    fi
    CARD="${BRIDGE_SLAVE:-$(lan_card)}"
    if [ -z "${CARD}" ] || [ ! -d "/sys/class/net/${CARD}" ]; then
        echo "  ! there is no network card ${CARD:-with a way out}; say which one with BRIDGE_SLAVE=" >&2
        return 1
    fi
    if [ -e "/sys/class/net/${BR}" ]; then
        echo "  ! ${BR} is there already and has no card of this host; choose another name with BRIDGE_NAME=" >&2
        return 1
    fi
    if is_wifi "${CARD}"; then
        echo "  ! ${CARD} is a WiFi card, and those cannot be in a bridge. Use --nat, or a cable" >&2
        return 1
    fi
    read_card
    IP4="" GW4="" DNS=""
    if [ "${BRIDGE_DHCP}" != "true" ]; then
        IP4="${BRIDGE_STATIC_IP:-${CARD_IP}}"
        GW4="${BRIDGE_STATIC_GW:-${CARD_GW}}"
        DNS="${BRIDGE_STATIC_DNS:-${CARD_DNS:-1.1.1.1,8.8.8.8}}"
        DNS="${DNS// /}"
        if ! [[ "${IP4}" =~ ^[0-9]+(\.[0-9]+){3}/[0-9]+$ && "${GW4}" =~ ^([0-9]+(\.[0-9]+){3})?$ && "${DNS}" =~ ^[0-9a-fA-F.:,]*$ ]]; then
            echo "  ! the address (${IP4:-none}), the gateway (${GW4:-none}) or the DNS (${DNS}) is not right." >&2
            echo "    Give them as BRIDGE_STATIC_IP=192.168.1.10/24 BRIDGE_STATIC_GW=192.168.1.1 BRIDGE_STATIC_DNS=1.1.1.1" >&2
            return 1
        fi
    fi
    MANAGER="$(manager_of "${CARD}")"
    echo "  ${BR}: on ${CARD}, with $([ -n "${IP4}" ] && echo "${IP4}, gateway ${GW4:-none}, DNS ${DNS}" || echo "an address by DHCP")"
    if [ -z "${MANAGER}" ]; then
        echo "  ! the network of this host is not configured with netplan, NetworkManager," >&2
        echo "    systemd-networkd or /etc/network/interfaces. Make the bridge with the tool that" >&2
        echo "    you use: ${BR} with the card ${CARD} in it, and the address of the card. WebKVM" >&2
        echo "    sees it by itself. Nothing was changed." >&2
        return 1
    fi
    if [ "${APPLY}" != 1 ]; then
        echo "  Nothing was changed. The address of this host moves from ${CARD} to ${BR}, so its"
        echo "  connection can drop for some seconds. To do it, add --apply."
        exit 0
    fi

    GW_BEFORE=0
    if [ -n "${CARD_GW}" ] && answers "${CARD_GW}" "${CARD}"; then GW_BEFORE=1; fi
    CARD_ZONE="$(firewalld_zone_of "${CARD}")"
    local log f rc=0
    log="$(mktemp)"
    trap '' HUP
    change_network >"${log}" 2>&1 || rc=$?
    # Without a terminal any more, go on in silence.
    cat "${log}" 2>/dev/null || exec >/dev/null 2>&1
    rm -f "${log}"
    [ "${rc}" = 0 ] || return 1
    # cloud-init would write the network of the first start again.
    if [ -d /etc/cloud/cloud.cfg.d ]; then
        printf '%s: the network is in the hands of the host\nnetwork: {config: disabled}\n' "${MANAGED_MARKER}" > /etc/cloud/cloud.cfg.d/99-webkvm-network.cfg
        # It also gave the cards their names, that can be others now: what it
        # wrote for networkd finds them by address.
        for f in /etc/systemd/network/*cloud-init*.network; do
            if [ -f "${f}" ] && grep -q '^MACAddress=' "${f}"; then sed -i '/^Name=/d' "${f}"; fi
        done
    fi
    BR_NAME="${BR}"
    echo "  + ${BR}: $(ip -4 -o addr show dev "${BR}" scope global | awk '{print $4; exit}'), and the router answers"
    keep_firewalld_zone "${BR}" "${CARD_ZONE}"
    if [ -n "${IP4}" ] && [ "${CARD_DHCP}" = true ] && [ "${IP4}" = "${CARD_IP}" ]; then
        echo "  ! ${IP4%/*} came by DHCP and is static now. Reserve it in the router for ${CARD_MAC}, or"
        echo "    take it out of its range: if not, the router can give it to another device."
    fi
}

# bridge_sysctl: with br_netfilter loaded (Docker does it), the frames between
# the ports of a bridge would go through the firewall of the host.
bridge_sysctl() {
    [ -d /proc/sys/net/bridge ] || return 0
    write_managed_file /etc/sysctl.d/60-webkvm-bridge.conf "net.bridge.bridge-nf-call-iptables = 0
net.bridge.bridge-nf-call-ip6tables = 0"
    sysctl -q -p /etc/sysctl.d/60-webkvm-bridge.conf || true
}

# firewalld_zone_of prints the firewalld zone of an interface, or nothing.
firewalld_zone_of() {
    command -v firewall-cmd >/dev/null 2>&1 || return 0
    systemctl is-active --quiet firewalld 2>/dev/null || return 0
    firewall-cmd --get-zone-of-interface="$1" 2>/dev/null || true
}

# keep_firewalld_zone gives the bridge the zone of the card it took the address
# from, so the host stays as open or as closed as it was.
keep_firewalld_zone() {
    local br="$1" zone="$2"
    [ -n "${zone}" ] || return 0
    [ "$(firewalld_zone_of "${br}")" != "${zone}" ] || return 0
    firewall-cmd --permanent --zone="${zone}" --change-interface="${br}" >/dev/null 2>&1 || true
    firewall-cmd --zone="${zone}" --change-interface="${br}" >/dev/null 2>&1 || true
    echo "  + firewalld: ${br} in the zone '${zone}', like the card it replaces"
}

# configure_incus_default_profile points the Incus "default" profile NIC at
# the host's PHYSICAL Linux bridge (vmbr0/br0) so any `incus launch` — and
# containers WebKVM creates through that profile — land on the real LAN, never
# on the factory NAT lxdbr0. Handles the `incus` and `lxc` (LXD snap) CLIs.
#
# IMPORTANT: on Ubuntu/derivatives `command -v lxc` is ALWAYS true even when
# neither Incus nor LXD is installed — Ubuntu ships a `lxd-installer` stub at
# /usr/sbin/lxc that, the first time it is actually invoked, silently
# triggers `snap install lxd` and blocks until it finishes (confirmed live:
# minutes-long hang with no timeout, and a hard failure if the host has no
# route to snapcraft.io, e.g. an isolated NAT-only deployment). Since
# install.sh's install_incus() explicitly promises to "never touch snap"
# when WEBKVM_INSTALL_INCUS=0, this function must never call `lxc`/`incus`
# unless the daemon was actually installed by install_incus() (or was
# already present before webkvm ran). Detect that with the real systemd
# unit / snap package instead of trusting PATH lookups.
configure_incus_default_profile() {
    local br="$1" cli=""
    if systemctl is-enabled --quiet incus.socket 2>/dev/null || systemctl is-active --quiet incus 2>/dev/null; then
        command -v incus >/dev/null 2>&1 && cli="incus"
    elif command -v snap >/dev/null 2>&1 && snap list lxd >/dev/null 2>&1; then
        command -v lxc >/dev/null 2>&1 && cli="lxc"
    elif systemctl is-active --quiet lxd 2>/dev/null; then
        command -v lxc >/dev/null 2>&1 && cli="lxc"
    fi
    if [ -z "${cli}" ]; then
        echo "  = no installed Incus/LXD daemon found; skipping default-profile bridge wiring (never triggers lxd-installer/snap)"
        return 0
    fi
    if [ ! -d "/sys/class/net/${br}/bridge" ]; then
        echo "  ! ${cli}: bridge ${br} not present; leaving default profile untouched"
        return 0
    fi
    # Modern LXD/Incus NICs use the "network" property (points at a managed
    # NAT network, e.g. lxdbr0). Unset it so parent= + nictype=bridged win;
    # a remove+add fallback covers stubborn states.
    "${cli}" profile device unset default eth0 network 2>/dev/null || true
    if ! "${cli}" profile device set default eth0 parent="${br}" nictype=bridged 2>/dev/null; then
        "${cli}" profile device remove default eth0 2>/dev/null || true
        "${cli}" profile device add default eth0 nic nictype=bridged parent="${br}" name=eth0 2>/dev/null || true
    fi
    "${cli}" profile set default security.nesting=true 2>/dev/null || true
    if [ "$("${cli}" profile device get default eth0 parent 2>/dev/null)" = "${br}" ]; then
        echo "  + ${cli}: default profile eth0 → ${br} (nictype=bridged, shared L2 — no lxdbr0, nesting=true)"
    else
        echo "  ! ${cli}: could not point default profile eth0 at ${br} (is the daemon running?)"
    fi
}

# disable_libvirt_nat_default stops libvirt's factory NAT "default" network
# (virbr0) and disables its autostart: WebKVM does not use it. A network that
# has VMs of its own is left alone.
disable_libvirt_nat_default() {
    if ! virsh net-list --all --name 2>/dev/null | grep -qx default; then
        echo "  = libvirt 'default' NAT network not defined (nothing to disable)"
        return 0
    fi
    local dom
    for dom in $(virsh list --all --uuid 2>/dev/null); do
        if virsh dumpxml --inactive "${dom}" 2>/dev/null | grep -q "<source network=['\"]default['\"]"; then
            echo "  = libvirt 'default' NAT network: left as it is, there are VMs on it"
            return 0
        fi
    done
    if virsh net-list --name 2>/dev/null | grep -qx default; then
        virsh net-destroy default >/dev/null 2>&1 || true
        echo "  - libvirt 'default' NAT network: stopped"
    fi
    if virsh net-list --all --autostart --name 2>/dev/null | grep -qx default; then
        virsh net-autostart --disable default >/dev/null 2>&1 || true
        echo "  - libvirt 'default' NAT network: autostart disabled"
    fi
}

# --- vmbr1: NAT network inside the host --------------------------------------
# A Linux bridge with the address 100.0.0.1/24 and no card of the host in it. A
# dummy interface keeps it up while no guest is connected. It is made by a
# script and a unit like the ones WebKVM writes for the networks of the panel
# (backend/internal/libvirt/bridge_boot.go), so it comes back after a restart on
# every distribution and the panel can manage it. WebKVM applies the NAT and
# lets the network through the firewall of the host.
VM1_IP="100.0.0.1/24"
VM1_BR="vmbr1"
VM1_DUMMY="vmbr1-d"

ensure_vmbr1_nat() {
    # Made by a version that called it dummy0.
    if [ -e "/sys/class/net/${VM1_BR}/brif/dummy0" ]; then VM1_DUMMY="dummy0"; fi

    local script="/etc/webkvm/${VM1_BR}-bridge.sh" svc="webkvm-${VM1_BR}-bridge.service"
    mkdir -p /etc/webkvm
    write_managed_file "${script}" \
"#!/bin/sh
# Written by WebKVM: makes the network ${VM1_BR} again when the host starts.
[ -e /sys/class/net/${VM1_BR} ] && exit 0
set -e
ip link add name ${VM1_BR} type bridge
[ -e /sys/class/net/${VM1_DUMMY} ] || ip link add ${VM1_DUMMY} type dummy
ip link set ${VM1_DUMMY} master ${VM1_BR}
ip link set ${VM1_DUMMY} up
ip addr add ${VM1_IP} dev ${VM1_BR}
sysctl -q -w net.ipv4.ip_forward=1
ip link set ${VM1_BR} up
"
    write_managed_file "/etc/systemd/system/${svc}" \
"[Unit]
Description=webkvm network ${VM1_BR}
After=network-pre.target systemd-udevd.service
Before=network.target libvirtd.service virtqemud.service incus.service snap.lxd.daemon.service webkvm.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh ${script}

[Install]
WantedBy=multi-user.target
"
    systemctl daemon-reload
    systemctl enable "${svc}" >/dev/null 2>&1 || true
    if ! systemctl restart "${svc}"; then
        echo "  ! ${VM1_BR} could not be made; see: journalctl -u ${svc}" >&2
        return 1
    fi
    echo "  + ${VM1_BR}: ${VM1_IP}, made again at every start of the host"

    # DHCP: its own dnsmasq, which does not get in the way of the one of the
    # system. The leases go where SELinux and AppArmor let dnsmasq write.
    if ! command -v dnsmasq >/dev/null 2>&1; then
        echo "  ! dnsmasq is not installed: ${VM1_BR} gives no addresses to its guests" >&2
        return 0
    fi
    local dnsmasq_bin
    dnsmasq_bin="$(command -v dnsmasq)"
    # A clone sends the same identifier as its source, and got its address.
    local by_mac=""
    if "$dnsmasq_bin" --help 2>/dev/null | grep -q -- --dhcp-ignore-clid; then by_mac="dhcp-ignore-clid"; fi
    write_managed_file "/etc/webkvm/${VM1_BR}-dnsmasq.conf" \
"# webkvm ${VM1_BR} DHCP
port=0
interface=${VM1_BR}
bind-interfaces
except-interface=lo
listen-address=${VM1_IP%/*}
dhcp-range=100.0.0.100,100.0.0.200,255.255.255.0,12h
dhcp-option=option:router,${VM1_IP%/*}
dhcp-option=option:dns-server,1.1.1.1
dhcp-leasefile=/var/lib/misc/dnsmasq.${VM1_BR}.leases
user=root
${by_mac}
"
    svc="webkvm-${VM1_BR}-dnsmasq.service"
    write_managed_file "/etc/systemd/system/${svc}" \
"[Unit]
Description=webkvm dnsmasq for ${VM1_BR} (shared bridge DHCP)
After=network-online.target webkvm-${VM1_BR}-bridge.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=${dnsmasq_bin} --keep-in-foreground --conf-file=/etc/webkvm/${VM1_BR}-dnsmasq.conf
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
"
    systemctl daemon-reload
    systemctl enable "${svc}" >/dev/null 2>&1 || true
    systemctl restart "${svc}" || true
    sleep 1
    if systemctl is-active --quiet "${svc}"; then
        echo "  + ${VM1_BR}: DHCP from 100.0.0.100 to 100.0.0.200"
    else
        echo "  ! the DHCP of ${VM1_BR} does not start; see: journalctl -u ${svc}" >&2
    fi
}

# --- main -------------------------------------------------------------------
# For the tests, which only want the functions.
if [ "${WEBKVM_ONLY_FUNCTIONS:-0}" = 1 ]; then return 0; fi

if in_container; then
    echo "=== webkvm network setup: skipped (running in a container)"
    exit 0
fi
if [ "$(id -u)" != 0 ]; then
    echo "Nothing was changed: run it as root (sudo)." >&2
    exit 1
fi
echo "=== webkvm network setup (mode: ${MODE}) ==="
if ! command -v systemctl >/dev/null; then
    echo "  ! no systemctl found; this script needs systemd"
    exit 1
fi
# On OpenMediaVault, before the first change.
if [[ "${MODE}" != "nat" ]] && omv_detected; then
    if OMV_BR="$(omv_bridge)"; then
        echo "  = OpenMediaVault has the bridge ${OMV_BR}: it is used as it is"
        BRIDGE_NAME="${OMV_BR}"
    else
        omv_card="$(lan_card)"
        omv_how_to "${omv_card}" "$(ip -4 -o addr show dev "${omv_card:-lo}" scope global 2>/dev/null | awk '{print $4; exit}')"
        if [[ "${MODE}" == "bridge" ]]; then
            echo "Nothing was changed." >&2
            exit 3
        fi
        MODE="nat"
    fi
fi

# libvirt_up reports whether the libvirt daemon is available: active, or
# socket-activated (libvirtd.socket / virtqemud.socket on the split-daemon
# setups used by newer Fedora/Arch) — it will start on demand.
libvirt_up() {
    systemctl is-active --quiet libvirtd && return 0
    systemctl is-active --quiet libvirtd.socket 2>/dev/null && return 0
    systemctl is-active --quiet virtqemud 2>/dev/null && return 0
    systemctl is-active --quiet virtqemud.socket 2>/dev/null && return 0
    return 1
}

if ! libvirt_up; then
    echo "  ! libvirt is not available; start it with: systemctl start libvirtd (or virtqemud.socket on Fedora)"
    exit 1
fi

if [[ "${MODE}" != "nat" ]]; then
    if ! make_bridge; then
        echo "  ! there is no bridge on the network card of this host" >&2
        exit 1
    fi
    bridge_sysctl
    configure_incus_default_profile "${BR_NAME}"
    disable_libvirt_nat_default
fi
if [[ "${MODE}" != "bridge" ]]; then
    bridge_sysctl
    ensure_vmbr1_nat
    [[ "${MODE}" != "nat" ]] || configure_incus_default_profile "${VM1_BR}"
fi

echo ""
echo "=== network setup complete ==="
if [[ "${MODE}" != "nat" ]]; then echo "  - ${BR_NAME}: in your LAN; the instances get their address from the router"; fi
if [[ "${MODE}" != "bridge" ]]; then echo "  - ${VM1_BR}: private, 100.0.0.0/24, with a way out to the internet"; fi
