#!/usr/bin/env bash
# webkvm updater — installs the latest release, or rebuilds from a checkout.
#
# Usage:
#   sudo ./update.sh              # install the latest verified GitHub release
#   sudo ./update.sh --source     # git pull + rebuild WEBKVM_REPO_DIR
#
# Run `./update.sh --help` for the full argument and environment list.
set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Where the git checkout lives — only used by --source. Installed outside the
# tree (as /usr/local/bin/webkvm-update) SCRIPT_DIR/../.. would resolve to
# /usr/local, so callers — the in-app updater above all — pass
# WEBKVM_REPO_DIR explicitly.
REPO_DIR="${WEBKVM_REPO_DIR:-$(cd "${SCRIPT_DIR}/../.." && pwd)}"
BIN="${WEBKVM_BIN:-}"
SERVICE="webkvm.service"
SOURCE_MODE=0
ALLOW_DOWNGRADE=0

log()  { printf '[webkvm-update] %s\n' "$*"; }
die()  { printf '[webkvm-update] ERROR: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'USAGE'
webkvm updater — installs the latest release, or rebuilds from a checkout.

Usage:
  webkvm-update            update from the latest verified GitHub release
  webkvm-update --allow-downgrade
                           allow installing an older GitHub release over a newer local build
  webkvm-update --source   update from the local checkout (git pull + build)
  webkvm-update --install-updater
                           install this already verified script without updating the service

Environment:
  WEBKVM_REPO_DIR   checkout to rebuild from in --source mode
  WEBKVM_BIN        binary to replace (default: read from the systemd unit)
USAGE
}

# Reject anything we do not understand instead of silently falling through
# to a release update: a typo like --sources must not install a different
# build than the operator asked for.
case "${1:-}" in
  "")                ;;
  --allow-downgrade) ALLOW_DOWNGRADE=1 ;;
  --source)          SOURCE_MODE=1 ;;
  --install-updater) ;;
  -h|--help)         usage; exit 0 ;;
  *)                 usage >&2; die "unknown argument: $1" ;;
esac
[[ $# -le 1 ]] || die "too many arguments"

# ── Preflight ──────────────────────────────────────────────────────────
[[ $EUID -eq 0 ]] || die "run as root"
command -v systemctl >/dev/null || die "systemctl not found"
systemctl list-unit-files "${SERVICE}" >/dev/null 2>&1 || die "webkvm service not found — run install.sh first"

# ── Single instance ────────────────────────────────────────────────────
# Two concurrent runs would race over the same paths: two backups (the
# second overwriting the first with an already-replaced binary), two stops
# and two renames onto ${BIN}. /run is tmpfs, so the lock never survives a
# reboot and can't go stale.
if command -v flock >/dev/null; then
  exec 9>/run/webkvm-update.lock || die "cannot create /run/webkvm-update.lock"
  flock -n 9 || die "another update is already running"
else
  log "WARNING: flock not found; cannot guard against concurrent updates"
fi

TMP=""
BIN_STAGE=""
CLI_STAGE=""
UPDATER_STAGE=""
cleanup() {
  if [[ -n "${TMP}" ]]; then rm -rf -- "${TMP}"; fi
  if [[ -n "${BIN_STAGE}" ]]; then rm -f -- "${BIN_STAGE}"; fi
  if [[ -n "${CLI_STAGE}" ]]; then rm -f -- "${CLI_STAGE}"; fi
  if [[ -n "${UPDATER_STAGE}" ]]; then rm -f -- "${UPDATER_STAGE}"; fi
  return 0
}
trap cleanup EXIT

# Auto-detect binary path from the running systemd unit. install.sh's
# default is PREFIX=/usr/local (i.e. /usr/local/bin/webkvm) — /opt/webkvm
# is only the DATA_DIR, never the binary location — so that's tried last,
# purely as a last-ditch guess for a nonstandard setup.
if [[ -z "${BIN}" ]]; then
  BIN="$(systemctl show "${SERVICE}" -p ExecStart --value 2>/dev/null | grep -oP 'path=\K[^ ;]+' || true)"
  [[ -x "${BIN}" ]] || BIN="/usr/local/bin/webkvm"
  [[ -x "${BIN}" ]] || BIN="/opt/webkvm/webkvm"
fi

[[ -f "${BIN}" && -x "${BIN}" && ! -L "${BIN}" ]] || die "expected a regular executable at ${BIN}"
BIN="$(realpath -e -- "${BIN}")"
UPDATER="${BIN%/*}/webkvm-update"
CLI="${WEBKVM_CLI:-${BIN%/*}/webkvm-cli}"
[[ "${UPDATER}" != "${BIN}" && ! -L "${UPDATER}" ]] || die "unexpected updater path: ${UPDATER}"
CLI_UPDATABLE=1
if [[ -e "${CLI}" ]]; then
  if [[ -L "${CLI}" || ! -f "${CLI}" || ! -x "${CLI}" ]]; then
    CLI_UPDATABLE=0
  else
    CLI="$(realpath -e -- "${CLI}")"
  fi
fi

[[ ! "${CLI}" -ef "${BIN}" && ! "${CLI}" -ef "${UPDATER}" && "${CLI}" != "${UPDATER}" ]] || die "unexpected CLI path"
# Native packages can install in /usr/local/bin too. Check all paths even
# when the updater was launched from a checkout or a downloaded asset.
for path in "${BIN}" "${UPDATER}" "${CLI}"; do
  if { command -v dpkg-query >/dev/null && dpkg-query -S -- "${path}" >/dev/null 2>&1; } ||
     { command -v rpm >/dev/null && rpm -qf -- "${path}" >/dev/null 2>&1; } ||
     { command -v pacman >/dev/null && pacman -Qo -- "${path}" >/dev/null 2>&1; }; then
    die "${path} is package-managed; update through the package manager"
  fi
done

stage_file() {
  local source="$1" destination="$2" stage
  stage="$(mktemp "${destination}.XXXXXX")" || return 1
  if ! install -m 0755 -- "${source}" "${stage}"; then
    rm -f -- "${stage}"
    return 1
  fi
  printf '%s\n' "${stage}"
}

replace_file() {
  local source="$1" destination="$2" stage
  stage="$(stage_file "${source}" "${destination}")" || return 1
  if ! mv -fT -- "${stage}" "${destination}"; then
    rm -f -- "${stage}"
    return 1
  fi
}

prepare_updater() {
  local source="$1"
  [[ -f "${UPDATER}" && -x "${UPDATER}" ]] || return 1
  [[ "$(head -n 1 "${source}")" == '#!/usr/bin/env bash' ]] &&
    bash -n "${source}" &&
    UPDATER_STAGE="$(stage_file "${source}" "${UPDATER}")"
}

publish_updater() {
  replace_file "${UPDATER}" "${UPDATER}.previous" &&
    mv -fT -- "${UPDATER_STAGE}" "${UPDATER}"
}

if [[ "${1:-}" == --install-updater ]]; then
  if cmp -s "${BASH_SOURCE[0]}" "${UPDATER}"; then
    log "updater already installed at ${UPDATER}; service left unchanged"
    exit 0
  fi
  prepare_updater "${BASH_SOURCE[0]}" || die "could not prepare the replacement for ${UPDATER}"
  publish_updater || die "could not replace ${UPDATER}"
  log "updater installed at ${UPDATER} (backup: ${UPDATER}.previous); service left unchanged"
  exit 0
fi

# The HA agent owns service start and stop, including on standby nodes.
case "$(systemctl is-enabled "${SERVICE}" 2>/dev/null || true)" in
  disabled|masked|masked-runtime) die "${SERVICE} is disabled or masked. For HA follow the control-plane upgrade procedure." ;;
esac
if command -v cibadmin >/dev/null && cibadmin --query --xpath '//primitive[@provider="webkvm" and @type="webkvm"]' >/dev/null 2>&1; then
  die "Pacemaker manages WebKVM. Follow the control-plane upgrade procedure."
fi

# Read the configured health-check port for non-default installs.
DATA_DIR="$(systemctl show "${SERVICE}" -p Environment --value 2>/dev/null | tr ' ' '\n' | sed -n 's/^DATA_DIR=//p' | head -1 || true)"
[[ -n "${DATA_DIR}" && -d "${DATA_DIR}" ]] || DATA_DIR="/opt/webkvm"

CURRENT_VER=""
if [[ -x "${BIN}" ]]; then
  CURRENT_VER=$("${BIN}" version 2>/dev/null | head -1 || echo "unknown")
fi
log "current: ${CURRENT_VER:-installed}"

# ── Fetch updates ──────────────────────────────────────────────────────
if [[ "${SOURCE_MODE}" == 1 ]]; then
  # Update from local git repo
  [[ -e "${REPO_DIR}/.git" ]] || die "not a git repo: ${REPO_DIR}"
  # Source mode rebuilds the frontend and backend: without the toolchains
  # the pull would succeed and the build would die mid-way ("npm: command
  # not found"), leaving the operator with an update that silently did
  # nothing. Fail before touching anything.
  command -v go >/dev/null || die "source mode needs the Go toolchain (go not found); use the release updater (webkvm-update without --source) or install Go 1.26+ and Node.js"
  command -v npm >/dev/null || die "source mode needs Node.js (npm not found); use the release updater (webkvm-update without --source) or install Node 22+"
  # Follow the branch that is actually checked out. Hardcoding `origin main`
  # would fast-forward a maintenance or feature branch onto main and install
  # code the operator never asked for.
  BRANCH="$(git -C "${REPO_DIR}" rev-parse --abbrev-ref HEAD 2>/dev/null || echo HEAD)"
  [[ "${BRANCH}" != "HEAD" ]] || die "checkout is in detached HEAD state; check out a branch before updating from source"
  UPSTREAM="$(git -C "${REPO_DIR}" rev-parse --abbrev-ref --symbolic-full-name '@{upstream}' 2>/dev/null || true)"
  [[ -n "${UPSTREAM}" ]] || die "branch ${BRANCH} has no upstream; set one with 'git branch --set-upstream-to=origin/${BRANCH}'"
  log "pulling ${UPSTREAM} into ${BRANCH}..."
  git -C "${REPO_DIR}" pull --ff-only || die "git pull failed (local commits or a diverged branch block a fast-forward)"
  # Strip the tag's leading "v": the backend must report exactly what
  # frontend/package.json and the release assets carry (0.1.0, not v0.1.0),
  # otherwise /api/system/status disagrees with the UI and with isNewer().
  GIT_TAG="$(git -C "${REPO_DIR}" describe --tags --abbrev=0 2>/dev/null || echo "dev")"
  VERSION="${GIT_TAG#v}"
  COMMIT="$(git -C "${REPO_DIR}" rev-parse --verify HEAD)" || die "could not identify the source commit"
  log "rebuilding from source (version ${VERSION})..."
  (
    cd "${REPO_DIR}"
    # Frontend
    if [[ -d frontend ]]; then
      log "building frontend..."
      (cd frontend && npm ci && WEBKVM_VERSION="${VERSION}" npm run build)
      rm -rf backend/internal/frontend/dist
      cp -r frontend/dist backend/internal/frontend/dist
    fi
    # Backend
    log "building backend..."
    (cd backend && CGO_ENABLED=1 go build -tags libvirt_dlopen -trimpath \
      -ldflags "-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT}" -o webkvm ./cmd/server)
    log "building CLI..."
    (cd backend && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT}" -o webkvm-cli ./cmd/cli)
  )
  INSTALL_SRC="${REPO_DIR}/backend/webkvm"
  INSTALL_CLI_SRC="${REPO_DIR}/backend/webkvm-cli"
else
  download() {
    curl --fail --silent --show-error --location --retry 3 --proto '=https' --tlsv1.2 "$@"
  }
  RELEASE=$(download "https://api.github.com/repos/Slaker19/webkvm/releases/latest") ||
    die "could not look up the latest release"
  TAG=$(sed -nE 's/.*"tag_name":[[:space:]]*"([^"]+)".*/\1/p' <<< "${RELEASE}")
  [[ "${TAG}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-fix[0-9]+)?$ ]] || die "invalid stable release tag: ${TAG}"
  # Refuse silent downgrades (e.g. local 0.1.24 vs latest GitHub v0.1.23-fix01)
  # unless --allow-downgrade is explicitly passed.
  INSTALLED_SEMVER="$(grep -oE '[0-9]+\.[0-9]+\.[0-9]+(-fix[0-9]+)?' <<< "${CURRENT_VER:-}" | head -1 || true)"
  if [[ -n "${INSTALLED_SEMVER}" && "${ALLOW_DOWNGRADE}" != 1 ]]; then
    TARGET_VER="${TAG#v}"
    if command -v python3 >/dev/null 2>&1; then
      CMP=$(python3 - "${INSTALLED_SEMVER}" "${TARGET_VER}" <<'PY'
import re, sys
def key(v):
    m = re.match(r'^(\d+)\.(\d+)\.(\d+)(?:-fix(\d+))?$', v)
    if not m:
        return None
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)), int(m.group(4) or 0))
a, b = key(sys.argv[1]), key(sys.argv[2])
if a is None or b is None:
    print("unknown")
elif a > b:
    print("downgrade")
elif a == b:
    print("same")
else:
    print("upgrade")
PY
)
      if [[ "${CMP}" == "downgrade" ]]; then
        die "refusing to downgrade installed version ${INSTALLED_SEMVER} to ${TARGET_VER} (pass --allow-downgrade to override)"
      fi
    fi
  fi
  RELEASE_URL="https://github.com/Slaker19/webkvm/releases/download/${TAG}"
  TMP="$(mktemp -d)"
  download "${RELEASE_URL}/SHA256SUMS" -o "${TMP}/SHA256SUMS" || die "could not download SHA256SUMS for ${TAG}"
  fetch_asset() {
    local name="$1" hash
    hash=$(awk -v name="${name}" '$2 == name { print $1 }' "${TMP}/SHA256SUMS") || return 1
    [[ "${hash}" =~ ^[[:xdigit:]]{64}$ ]] &&
      download "${RELEASE_URL}/${name}" -o "${TMP}/${name}" &&
      printf '%s  %s\n' "${hash}" "${TMP}/${name}" | sha256sum --check --status
  }
  # Match the raw server asset exactly; the webkvm-cli asset is separate.
  BIN_NAME="webkvm-${TAG#v}-linux_amd64"
  fetch_asset "${BIN_NAME}" || die "could not download and verify ${BIN_NAME}"
  INSTALL_SRC="${TMP}/${BIN_NAME}"

  CLI_NAME="webkvm-cli-${TAG#v}-linux_amd64"
  INSTALL_CLI_SRC=""
  CLI_HASH=$(awk -v name="${CLI_NAME}" '$2 == name { print $1 }' "${TMP}/SHA256SUMS" || true)
  if [[ -n "${CLI_HASH}" ]]; then
    fetch_asset "${CLI_NAME}" || die "could not download and verify ${CLI_NAME}"
    INSTALL_CLI_SRC="${TMP}/${CLI_NAME}"
  else
    log "WARNING: ${CLI_NAME} not present in SHA256SUMS; leaving webkvm-cli unchanged"
  fi

  # Only refresh the installed copy that launched this run. Releases from
  # before the updater asset was introduced contain only the binary.
  if [[ "${BASH_SOURCE[0]}" -ef "${UPDATER}" ]] &&
     awk '$2 == "webkvm-update" { found = 1 } END { exit !found }' "${TMP}/SHA256SUMS"; then
    fetch_asset webkvm-update || die "could not download and verify webkvm-update"
    if ! cmp -s "${TMP}/webkvm-update" "${UPDATER}"; then
      prepare_updater "${TMP}/webkvm-update" || die "could not prepare the replacement for ${UPDATER}"
    fi
  fi
fi

# Existing units require this directory even if the new unit makes it optional.
mkdir -p -m 0755 /etc/webkvm || die "cannot create /etc/webkvm; service left unchanged"

if [[ -n "${INSTALL_CLI_SRC:-}" && ! -f "${INSTALL_CLI_SRC}" ]]; then
  INSTALL_CLI_SRC=""
fi
if [[ -n "${INSTALL_CLI_SRC:-}" && "${CLI_UPDATABLE}" != 1 ]]; then
  log "WARNING: ${CLI} is not a regular executable; leaving webkvm-cli unchanged"
  INSTALL_CLI_SRC=""
fi

# Stage and back up while the old service still runs.
BIN_STAGE="$(stage_file "${INSTALL_SRC}" "${BIN}")" || die "staging the new binary failed; service left unchanged"
PREV="${BIN}.previous"
replace_file "${BIN}" "${PREV}" || die "could not back up ${BIN}; service left unchanged"
CLI_PREV=""
if [[ -n "${INSTALL_CLI_SRC:-}" ]]; then
  CLI_STAGE="$(stage_file "${INSTALL_CLI_SRC}" "${CLI}")" || die "staging the new CLI failed; service left unchanged"
  if [[ -e "${CLI}" ]]; then
    CLI_PREV="${CLI}.previous"
    replace_file "${CLI}" "${CLI_PREV}" || die "could not back up ${CLI}; service left unchanged"
  fi
fi

# ── Health check ───────────────────────────────────────────────────────
CONFIG_PATH="${DATA_DIR}/config.json"
DEFAULT_PORT="$(systemctl show "${SERVICE}" -p Environment --value 2>/dev/null | tr ' ' '\n' | sed -n 's/^PORT=//p' | head -1 || true)"
DEFAULT_PORT="${DEFAULT_PORT:-8080}"
HEALTH_PORT=""
# `|| HEALTH_PORT=` keeps set -e from killing the run before the health
# check: without python3 the default port below is used instead.
HEALTH_PORT="$(python3 - "${CONFIG_PATH}" "${DEFAULT_PORT}" <<'PY'
import json, pathlib, sys
try:
    values = json.loads(pathlib.Path(sys.argv[1]).read_text()).get("values", {})
    port = int(values.get("server.port", sys.argv[2]))
    print(port if 1 <= port <= 65535 else sys.argv[2])
except Exception:
    print(sys.argv[2])
PY
)" || HEALTH_PORT=""
HEALTH_PORT="${HEALTH_PORT:-${DEFAULT_PORT}}"
wait_for_health() {
  log "waiting for health endpoint on port ${HEALTH_PORT}..."
  for _ in $(seq 1 30); do
    if systemctl is-active --quiet "${SERVICE}" &&
       { curl -kfsS --max-time 2 "https://127.0.0.1:${HEALTH_PORT}/api/health" >/dev/null 2>&1 ||
         curl -fsS --max-time 2 "http://127.0.0.1:${HEALTH_PORT}/api/health" >/dev/null 2>&1; }; then
      return 0
    fi
    sleep 1
  done
  return 1
}

binary_replaced=0
cli_replaced=0
recover() {
  local reason="$1"
  log "WARNING: ${reason}; recovering the previous service"
  if [[ "${binary_replaced}" == 1 ]] && ! replace_file "${PREV}" "${BIN}"; then
    die "${reason}; could not restore the previous binary from ${PREV}"
  fi
  if [[ "${cli_replaced}" == 1 ]]; then
    if [[ -n "${CLI_PREV}" && -f "${CLI_PREV}" ]]; then
      replace_file "${CLI_PREV}" "${CLI}" || die "${reason}; could not restore the previous CLI from ${CLI_PREV}"
    else
      rm -f -- "${CLI}"
    fi
  fi
  if ! systemctl restart "${SERVICE}"; then
    die "${reason}; previous binary in place but service restart failed"
  fi
  if ! wait_for_health; then
    die "${reason}; previous binary in place but service health check failed"
  fi
  die "${reason}; previous service recovered and health check passed"
}

log "stopping service..."
systemctl stop "${SERVICE}" || recover "service stop failed"
mv -fT -- "${BIN_STAGE}" "${BIN}" || recover "could not move the new binary into place"
binary_replaced=1
if [[ -n "${CLI_STAGE}" ]]; then
  mv -fT -- "${CLI_STAGE}" "${CLI}" || recover "could not move the new webkvm-cli into place"
  cli_replaced=1
fi
systemctl daemon-reload || recover "systemd daemon-reload failed"
systemctl start "${SERVICE}" || recover "new service start failed"
wait_for_health || recover "new service health check failed"
if [[ -n "${UPDATER_STAGE}" ]]; then
  publish_updater || recover "could not install the verified updater"
fi

NEW_VER=$("${BIN}" version 2>/dev/null | head -1 || echo "unknown")
log "update complete: ${CURRENT_VER:-?} -> ${NEW_VER:-?}"
log "service is running"
