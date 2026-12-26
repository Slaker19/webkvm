#!/usr/bin/env bash
# Pack the release tarball from an already built tree. Used by `make dist` and
# by release.yml, so both ship the same files.
#
# Order, owner, mode and timestamps are fixed: the same inputs always produce
# the same bytes.
#
# Usage: scripts/make-release-tarball.sh OUTPUT.tar.gz
set -euo pipefail

out="${1:?usage: $0 OUTPUT.tar.gz}"
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac
cd "$(dirname "${BASH_SOURCE[0]}")/.."

epoch="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct)}"

files=(
	backend/webkvm
	backend/webkvm-cli
	install.sh
	LICENSE CHANGELOG.md CHANGELOG.es.md
	packaging/standalone/install.sh
	packaging/standalone/uninstall.sh
	packaging/standalone/update.sh
	packaging/nfpm/webkvm.default
	packaging/nfpm/postinstall.sh
	packaging/ocf
	scripts/setup-network.sh
	scripts/webkvm.service
	scripts/Caddyfile scripts/generate-self-signed.sh
	scripts/install-caddy-systemd.sh scripts/install-webkvm.sh
	scripts/install-ha-stack.sh
	scripts/smoke.sh
	Makefile
)

LC_ALL=C tar --sort=name --format=gnu --mtime="@$epoch" \
	--owner=0 --group=0 --numeric-owner --mode='u+rw,go+r,go-w' \
	-cf - "${files[@]}" | gzip -n -9 >"$out"
