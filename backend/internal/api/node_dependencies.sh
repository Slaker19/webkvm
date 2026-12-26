#!/bin/sh
set -eu

fail() {
    printf '%s\n' "$1" >&2
    exit 1
}

# The whole install lives in main() and runs with stdin detached: this script
# is piped over `sh -s`, and any command that reads stdin (apt, dnf, ...)
# would otherwise swallow the rest of the script. The function is parsed in
# full before it runs, and only the terminal prompt below reads from the tty.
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

main() {
    [ "$(id -u)" -eq 0 ] || fail 'Run this script as root or through sudo.'

    libvirt_user=${WEBKVM_SSH_USER:-${SUDO_USER:-}}
    if [ -z "$libvirt_user" ] && [ -r /dev/tty ]; then
        printf 'SSH username WebKVM will use: ' >/dev/tty
        IFS= read -r libvirt_user </dev/tty
    fi
    [ -n "$libvirt_user" ] || fail 'Set WEBKVM_SSH_USER or run through sudo as the SSH user.'

    case "$libvirt_user" in
        ''|-*|*[!A-Za-z0-9_.-]*) fail 'Invalid SSH username.' ;;
    esac

    if command -v apt-get >/dev/null 2>&1; then
        export DEBIAN_FRONTEND=noninteractive
        apt-get update
        apt-get install -y libvirt-daemon-system libvirt-clients libvirt-daemon-driver-qemu qemu-system-x86 qemu-utils ovmf swtpm swtpm-tools dnsmasq-base
    elif command -v dnf >/dev/null 2>&1; then
        dnf install -y libvirt-daemon libvirt-daemon-driver-qemu libvirt-client qemu-kvm-core qemu-img edk2-ovmf swtpm swtpm-tools dnsmasq
    elif command -v pacman >/dev/null 2>&1; then
        [ "${WEBKVM_ALLOW_SYSTEM_UPGRADE:-0}" = 1 ] || fail 'Arch requires a full system upgrade. Confirm it in WebKVM or set WEBKVM_ALLOW_SYSTEM_UPGRADE=1.'
        pacman -Syu --needed --noconfirm libvirt qemu-full qemu-img edk2-ovmf swtpm dnsmasq
    else
        fail 'Supported package managers are apt, dnf, and pacman.'
    fi

    if [ "$libvirt_user" != root ]; then
        getent group libvirt >/dev/null 2>&1 || fail 'The libvirt group was not created by the package manager.'
        usermod -aG libvirt "$libvirt_user"
    fi

    enable_libvirt || fail 'libvirt could not be started.'

    command -v virsh >/dev/null 2>&1 || fail 'virsh was not installed.'
    virsh -c qemu:///system list --all >/dev/null || fail 'The qemu:///system libvirt connection is not ready.'
    printf 'WebKVM node dependencies are installed for %s.\n' "$libvirt_user"
}

main </dev/null
