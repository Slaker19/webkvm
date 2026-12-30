#!/usr/bin/env bash
# Package the exact image tested on ZimaOS. Never substitute a local rebuild.
set -euo pipefail
out="${1:?output directory required}"
src="$(cd "$(dirname "$0")/../packaging/zimaos" && pwd)"
(cd "$src/validated" && sha256sum -c SHA256SUMS)
WEBKVM_INCUS_VERIFY_ONLY=1 bash "$src/install-incus-sysext.sh" "$src/validated/webkvm_incus.raw"
install -Dm644 "$src/validated/webkvm_incus.raw" "$out/webkvm_incus.raw"
install -m644 "$src/validated/webkvm-incus-notices.tar.gz" "$out/webkvm-incus-notices.tar.gz"
install -m755 "$src/install-incus-sysext.sh" "$out/webkvm-install-incus-sysext.sh"
install -m755 "$src/incus-bootstrap.sh" "$out/webkvm-incus-bootstrap.sh"
install -m644 "$src/docker-compose.yml" "$out/webkvm-zimaos-compose.yml"
