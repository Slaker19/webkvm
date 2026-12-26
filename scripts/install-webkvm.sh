#!/usr/bin/env bash
# webkvm one-liner installer - clones repo to /opt/webkvm-repo and installs from there.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/Slaker19/webkvm/main/scripts/install-webkvm.sh | sudo bash
#
# It asks in the terminal. The flags of packaging/standalone/install.sh go after
# "-s --", for example to ask nothing and make a bridge:
#   curl -fsSL …/install-webkvm.sh | sudo bash -s -- --yes --network=bridge
#
# To update later: in the panel, under Status, or with: sudo webkvm-update
set -Eeuo pipefail

REPO_URL="${WEBKVM_INSTALL_REPO:-https://github.com/Slaker19/webkvm}"
BRANCH="${WEBKVM_INSTALL_BRANCH:-main}"
# Canonical persistent repo location: /opt/webkvm/source (mirrored by update.sh and webkvm.service)
# Fallback support: if /opt/webkvm-repo already exists from older installs, honor it.
if [[ -d "/opt/webkvm-repo/.git" && ! -d "/opt/webkvm/source" ]]; then
  REPO_DIR="/opt/webkvm-repo"
else
  REPO_DIR="${WEBKVM_INSTALL_DIR:-/opt/webkvm/source}"
fi

LOG_FILE="${WEBKVM_INSTALL_LOG:-/var/log/webkvm-install.log}"

red()   { printf "\033[31m%s\033[0m\n" "$*"; }
green() { printf "\033[32m%s\033[0m\n" "$*"; }

log() { printf "[webkvm] %s\n" "$*"; printf "[webkvm] %s\n" "$*" >>"${LOG_FILE}" 2>/dev/null || true; }

log "=== webkvm one-liner installer ==="

for cmd in curl tar; do
  command -v "${cmd}" >/dev/null || { red "ERROR: ${cmd} is required but not installed."; exit 1; }
done
HAVE_GIT=0
command -v git >/dev/null 2>&1 && HAVE_GIT=1

# Clone or update repo at persistent location
if [[ -d "${REPO_DIR}/.git" ]]; then
  log "Updating existing repo at ${REPO_DIR}..."
  cd "${REPO_DIR}"
  git fetch origin "${BRANCH}" >>"${LOG_FILE}" 2>&1
  git reset --hard "origin/${BRANCH}" >>"${LOG_FILE}" 2>&1
else
  if [[ "${HAVE_GIT}" == 1 ]]; then
    log "Cloning webkvm (${BRANCH}) to ${REPO_DIR}..."
    git clone --depth 1 -b "${BRANCH}" "${REPO_URL}" "${REPO_DIR}" >>"${LOG_FILE}" 2>&1 || { red "ERROR: could not clone ${REPO_URL}"; exit 1; }
  else
    TAR_URL="${REPO_URL%/}/archive/refs/heads/${BRANCH}.tar.gz"
    log "Downloading webkvm (${BRANCH}) tarball (no git)..."
    mkdir -p "${REPO_DIR}"
    curl -fsSL --retry 3 "${TAR_URL}" | tar xz -C "${REPO_DIR}" --strip-components=1 >>"${LOG_FILE}" 2>&1 || { red "ERROR: could not download ${TAR_URL}"; exit 1; }
  fi
fi

INSTALLER="${REPO_DIR}/packaging/standalone/install.sh"
[[ -x "${INSTALLER}" ]] || { red "ERROR: installer not found at ${INSTALLER}"; exit 1; }

# Through a pipe, stdin is the rest of this script: the installer has to ask in
# /dev/tty.
if [[ -t 0 ]]; then
  bash "${INSTALLER}" "$@"
else
  bash "${INSTALLER}" "$@" </dev/null
fi

log "Done. To update later: in the panel, under Status, or with: sudo webkvm-update"
