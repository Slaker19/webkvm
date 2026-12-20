#!/usr/bin/env bash
# Static/dry-run checks for installer invariants. Does not require root,
# apt/dnf/pacman, libvirt or a running service.
set -Eeuo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
INSTALL="${ROOT}/packaging/standalone/install.sh"

bash -n "${INSTALL}"
bash -n "${ROOT}/scripts/install-webkvm.sh"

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
grep -F 'systemctl --no-pager cat virtqemud.service' "${INSTALL}" >/dev/null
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

# OMV bridge preflight (Council r7): on OpenMediaVault the physical bridge
# must be an OMV-managed br0 — reuse it or stop BEFORE any network mutation.
# WebKVM never writes a foreign netplan file or creates vmbr0 there.
SETUP_NET="${ROOT}/scripts/setup-network.sh"
bash -n "${SETUP_NET}"
grep -F 'omv_detected()' "${SETUP_NET}" >/dev/null
grep -F 'omv_bridge_managed()' "${SETUP_NET}" >/dev/null
grep -F 'omv_bridge_preflight' "${SETUP_NET}" >/dev/null
grep -F 'OMV detected and no usable br0 exists. No changes were made.' "${SETUP_NET}" >/dev/null
grep -F 'Do not create vmbr0' "${SETUP_NET}" >/dev/null
# The preflight must run before the first mutation (step "5. Apply"), not inside it.
if [ "$(grep -n 'omv_bridge_preflight' "${SETUP_NET}" | head -1 | cut -d: -f1)" -ge \
     "$(grep -n '5. Apply configuration based on mode' "${SETUP_NET}" | head -1 | cut -d: -f1)" ]; then
  echo "OMV preflight must be invoked after mode resolution but before apply" >&2
  exit 1
fi

# One-liner bootstrap guards (piped runs go strictly unattended).
grep -F 'WEBKVM_INSTALL_REPO' "${ROOT}/scripts/install-webkvm.sh" >/dev/null
grep -F 'WEBKVM_NONINTERACTIVE' "${ROOT}/scripts/install-webkvm.sh" >/dev/null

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
# f2fs-tools) — must exist in every distro's RUNTIME_PACKAGES, plus the
# nfpm/PKGBUILD manifests and the Docker image (a passed-through disk is
# formatted from inside the container, not the host).
for pkg in parted e2fsprogs xfsprogs btrfs-progs f2fs-tools; do
  grep -F "$pkg" "${INSTALL}" >/dev/null
  grep -F "$pkg" "${ROOT}/packaging/nfpm.deb.yaml" >/dev/null
  grep -F "$pkg" "${ROOT}/packaging/nfpm.rpm.yaml" >/dev/null
  grep -F "$pkg" "${ROOT}/packaging/arch/PKGBUILD" >/dev/null
  grep -F "$pkg" "${ROOT}/Dockerfile" >/dev/null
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

# uninstall.sh must remove everything the updater can leave behind.
for leftover in webkvm-update '"${BIN}.previous"'; do
  grep -F "${leftover}" "${ROOT}/packaging/standalone/uninstall.sh" >/dev/null
done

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
grep -F 'purge' "${ROOT}/packaging/nfpm/postremove.sh" >/dev/null
grep -qE '^deb:' "${ROOT}/Makefile"
grep -qE '^rpm:' "${ROOT}/Makefile"

printf 'standalone installer static checks: ok\n'
