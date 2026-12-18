#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf -- "$WORK"' EXIT

export REAL_INSTALL REAL_MV REAL_MKDIR
REAL_INSTALL="$(command -v install)"
REAL_MV="$(command -v mv)"
REAL_MKDIR="$(command -v mkdir)"
mkdir "$WORK/mock"
export PATH="$WORK/mock:$PATH"

# Keep the root check and global lock out of an unprivileged fixture. The rest
# of the script runs through its normal entry point with temporary files.
sed -e 's/\[\[ \$EUID -eq 0 \]\]/true/' -e "s|/run/webkvm-update.lock|$WORK/update.lock|g" \
  -e 's|/etc/webkvm|${FIXTURE}/etc/webkvm|g' \
  "$ROOT/packaging/standalone/update.sh" > "$WORK/update"

cat > "$WORK/mock/command" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
case "${0##*/}" in
  systemctl)
    case "$1" in
      list-unit-files|is-active) ;;
      show) printf 'DATA_DIR=%s PORT=9090\n' "$FIXTURE" ;;
      stop|daemon-reload|start|restart)
        printf '%s\n' "$1" >> "$FIXTURE/service"
        if [[ "$1" == start || "$1" == restart ]]; then
          [[ -d "$FIXTURE/etc/webkvm" ]] || exit 1
        fi
        [[ "$1" != "$FAIL" && ! ( "$1" == restart && "$FAIL" == restart-fails ) ]]
        ;;
      *) exit 99 ;;
    esac
    ;;
  curl)
    while [[ $# -gt 0 ]]; do
      case "$1" in
        http*) url="$1"; shift ;;
        -o) output="$2"; shift 2 ;;
        --retry|--proto|--max-time) shift 2 ;;
        *) shift ;;
      esac
    done
    case "${url:?}" in
      https://api.github.com/repos/Slaker19/webkvm/releases/latest)
        printf '{"tag_name":"v1.2.3-fix01"}\n'
        ;;
      https://github.com/Slaker19/webkvm/releases/download/v1.2.3-fix01/*)
        cat "$FIXTURE/assets/${url##*/}" > "${output:?}"
        ;;
      https://127.0.0.1:9090/api/health|http://127.0.0.1:9090/api/health)
        version=$("$WEBKVM_BIN" version)
        case "$FAIL:$version" in
          health:next|restore:next|restart-fails:next|recovery-health:*) exit 1 ;;
        esac
        ;;
      *) exit 99 ;;
    esac
    ;;
  install)
    case "$FAIL:${@: -2:1}" in
      restore:*.previous|stage:*/webkvm-1.2.3-fix01-linux_amd64) exit 1 ;;
    esac
    exec "$REAL_INSTALL" "$@"
    ;;
  mv)
    case "$FAIL:${*: -1}" in
      binary-move:"$WEBKVM_BIN"|updater-move:*/webkvm-update) exit 1 ;;
    esac
    exec "$REAL_MV" "$@"
    ;;
  mkdir)
    if [[ "$FAIL" == mkdir-fails && "${*: -1}" == "$FIXTURE/etc/webkvm" ]]; then exit 1; fi
    exec "$REAL_MKDIR" "$@"
    ;;
  dpkg-query) [[ "$FAIL" == deb && "${*: -1}" == "$WEBKVM_BIN" ]] ;;
  rpm) [[ "$FAIL" == rpm && "${*: -1}" == "${WEBKVM_BIN%/*}/webkvm-update" ]] ;;
  pacman) [[ "$FAIL" == pacman && "${*: -1}" == "$WEBKVM_BIN" ]] ;;
  git)
    case "${*:3}" in
      'rev-parse --abbrev-ref HEAD') echo main ;;
      'rev-parse --abbrev-ref --symbolic-full-name @{upstream}') echo origin/main ;;
      'pull --ff-only') ;;
      'describe --tags --abbrev=0') echo v1.2.3 ;;
      'rev-parse --verify HEAD') echo 1234567 ;;
      *) exit 99 ;;
    esac
    ;;
  npm)
    case "$*" in
      ci) ;;
      'run build') [[ "${WEBKVM_VERSION:-}" == 1.2.3 ]] && mkdir -p dist ;;
      *) exit 99 ;;
    esac
    ;;
  go)
    [[ "$*" == *'-X main.Version=1.2.3 -X main.Commit=1234567'* ]]
    if [[ "$*" == *'-o webkvm-cli'* ]]; then
      cp "$FIXTURE/assets/webkvm-cli-1.2.3-fix01-linux_amd64" webkvm-cli
    else
      cp "$FIXTURE/assets/webkvm-1.2.3-fix01-linux_amd64" webkvm
    fi
    ;;
  sleep) ;;
  *) exit 99 ;;
esac
MOCK
chmod +x "$WORK/mock/command"
for cmd in systemctl curl install mv mkdir dpkg-query rpm pacman git npm go sleep; do
  ln -s command "$WORK/mock/$cmd"
done

setup() {
  export FAIL="$1" FIXTURE="$WORK/$1"
  export WEBKVM_BIN="$FIXTURE/bin/webkvm"
  UPDATER="$FIXTURE/bin/webkvm-update"
  mkdir -p "$FIXTURE"/{bin,assets}
  printf '#!/usr/bin/env bash\necho fix01\n' > "$WEBKVM_BIN"
  chmod +x "$WEBKVM_BIN"
  cp "$WORK/update" "$UPDATER"
  chmod +x "$UPDATER"
  local binary=webkvm-1.2.3-fix01-linux_amd64
  local cli=webkvm-cli-1.2.3-fix01-linux_amd64
  printf '#!/usr/bin/env bash\necho next\n' > "$FIXTURE/assets/$binary"
  printf '#!/usr/bin/env bash\necho cli-next\n' > "$FIXTURE/assets/$cli"
  printf '#!/usr/bin/env bash\necho cli-fix01\n' > "$FIXTURE/bin/webkvm-cli"
  chmod +x "$FIXTURE/bin/webkvm-cli"
  cp "$WORK/update" "$FIXTURE/assets/webkvm-update"
  sed -i '/^set -Eeuo pipefail$/a printf "next updater\\n"' "$FIXTURE/assets/webkvm-update"
  (cd "$FIXTURE/assets" && sha256sum "$binary" "$cli" webkvm-update > SHA256SUMS)
}

run_update() {
  local expected_status="$1" expected_version="$2" message="$3" status=0
  shift 3
  "$@" > "$FIXTURE/log" 2>&1 || status=$?
  if [[ "$status" != "$expected_status" || "$("$WEBKVM_BIN" version)" != "$expected_version" ]] ||
     ! grep -Fq "$message" "$FIXTURE/log"; then
    cat "$FIXTURE/log" >&2
    printf 'unexpected result for %s (status %s, expected %s)\n' "$FAIL" "$status" "$expected_status" >&2
    exit 1
  fi
}

for fail in daemon-reload start health stop binary-move updater-move; do
  setup "$fail"
  run_update 1 fix01 'previous service recovered and health check passed' "$UPDATER"
  [[ "$(tail -1 "$FIXTURE/service")" == restart ]]
  cmp "$WORK/update" "$UPDATER"
  [[ "$("$WEBKVM_BIN.previous" version)" == fix01 ]]
  [[ "$("$FIXTURE/bin/webkvm-cli")" == cli-fix01 ]]
done

setup mkdir-fails
run_update 1 fix01 'cannot create' "$UPDATER"
[[ ! -e "$FIXTURE/service" ]]

setup existing-dir
mkdir -p "$FIXTURE/etc/webkvm"
chmod 0700 "$FIXTURE/etc/webkvm"
run_update 0 next 'update complete: fix01 -> next' "$UPDATER"
[[ "$(stat -c %a "$FIXTURE/etc/webkvm")" == 700 ]]
[[ "$("$FIXTURE/bin/webkvm-cli")" == cli-next ]]
[[ "$("$FIXTURE/bin/webkvm-cli.previous")" == cli-fix01 ]]

setup stage
run_update 1 fix01 'staging the new binary failed; service left unchanged' "$UPDATER"
[[ ! -e "$FIXTURE/service" ]]
setup restore
run_update 1 next 'could not restore the previous binary' "$UPDATER"
[[ "$("$WEBKVM_BIN.previous" version)" == fix01 ]]
setup restart-fails
run_update 1 fix01 'service restart failed' "$UPDATER"
setup recovery-health
run_update 1 fix01 'previous binary in place but service health check failed' "$UPDATER"

for fail in deb rpm pacman; do
  setup "$fail"
  run_update 1 fix01 'is package-managed' bash "$WORK/update" --install-updater
  run_update 1 fix01 'is package-managed' "$UPDATER"
  [[ ! -e "$FIXTURE/service" ]]
done

setup corrupt-updater
echo '# changed after hashing' >> "$FIXTURE/assets/webkvm-update"
run_update 1 fix01 'could not download and verify webkvm-update' "$UPDATER"
cmp "$WORK/update" "$UPDATER"
[[ ! -e "$FIXTURE/service" ]]

setup legacy-release
sed -i '/webkvm-update$/d' "$FIXTURE/assets/SHA256SUMS"
run_update 0 next 'update complete: fix01 -> next' "$UPDATER"
cmp "$WORK/update" "$UPDATER"

setup legacy-no-cli
sed -i '/webkvm-cli-/d' "$FIXTURE/assets/SHA256SUMS"
run_update 0 next 'webkvm-cli-1.2.3-fix01-linux_amd64 not present in SHA256SUMS' "$UPDATER"
[[ "$("$FIXTURE/bin/webkvm-cli")" == cli-fix01 ]]

setup source
export WEBKVM_REPO_DIR="$FIXTURE/checkout"
mkdir -p "$WEBKVM_REPO_DIR"/{.git,frontend,backend/internal/frontend}
printf 'WEBKVM_VERSION=fix01\n' > "$FIXTURE/.env"
run_update 0 next 'update complete: fix01 -> next' "$UPDATER" --source
grep -Fxq 'WEBKVM_VERSION=fix01' "$FIXTURE/.env"
[[ "$("$FIXTURE/bin/webkvm-cli")" == cli-next ]]

setup transition
printf '#!/usr/bin/env bash\necho legacy updater\n' > "$UPDATER"
(cd "$FIXTURE/assets" && awk '$2 == "webkvm-update"' SHA256SUMS | sha256sum --strict --check)
run_update 0 fix01 'service left unchanged' bash "$FIXTURE/assets/webkvm-update" --install-updater
cmp "$FIXTURE/assets/webkvm-update" "$UPDATER"
run_update 0 fix01 'updater already installed' bash "$FIXTURE/assets/webkvm-update" --install-updater
[[ "$("$UPDATER.previous")" == 'legacy updater' && ! -e "$FIXTURE/service" ]]
[[ ! -e "$FIXTURE/etc/webkvm" ]]
run_update 0 next 'next updater' "$UPDATER"
[[ -d "$FIXTURE/etc/webkvm" ]]

setup success
run_update 0 next 'update complete: fix01 -> next' "$UPDATER"
cmp "$FIXTURE/assets/webkvm-update" "$UPDATER"
cmp "$WORK/update" "$UPDATER.previous"
cmp "$FIXTURE/assets/webkvm-cli-1.2.3-fix01-linux_amd64" "$FIXTURE/bin/webkvm-cli"
[[ "$("$FIXTURE/bin/webkvm-cli.previous")" == cli-fix01 ]]
run_update 0 next 'next updater' "$UPDATER"
cmp "$WORK/update" "$UPDATER.previous"

printf 'Updater tests passed\n'
