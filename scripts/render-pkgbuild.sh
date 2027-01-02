#!/usr/bin/env bash
# Write a PKGBUILD whose version and checksum match a given release tarball.
#
# Usage: scripts/render-pkgbuild.sh VERSION TARBALL OUTPUT
set -euo pipefail

version="${1:?usage: $0 VERSION TARBALL OUTPUT}"
tarball="${2:?usage: $0 VERSION TARBALL OUTPUT}"
out="${3:?usage: $0 VERSION TARBALL OUTPUT}"
template="$(dirname "${BASH_SOURCE[0]}")/../packaging/arch/PKGBUILD"

pkgver="${version//-/.}"
if ! grep -qx "_pkgver=${pkgver}" "$template"; then
	echo "render-pkgbuild: $template is not for version ${version} (expected _pkgver=${pkgver})" >&2
	exit 1
fi
sum="$(sha256sum "$tarball" | cut -d' ' -f1)"
[[ "$sum" =~ ^[0-9a-f]{64}$ ]] || { echo "render-pkgbuild: cannot hash $tarball" >&2; exit 1; }

sed -e "s/^sha256sums=.*/sha256sums=('${sum}')/" \
	-e "s/^# Placeholder: makepkg refuses.*/# SHA-256 of the v${version} tarball published in this release./" \
	-e '/^# its own commit, so this file cannot/d' \
	-e '/^# to\. Each GitHub release ships a PKGBUILD/d' \
	-e '/^# tarball use scripts\/render-pkgbuild\.sh/d' \
	"$template" >"$out"
grep -qxF "sha256sums=('${sum}')" "$out" || { echo "render-pkgbuild: checksum not written" >&2; exit 1; }
