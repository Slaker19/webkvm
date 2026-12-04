#!/usr/bin/env bash
# Release gate for HA-path changes.
#
# A release that touches HA must ship with its live-validation slice recorded in
# the HA runbook, citing the version being released. The rule used to live only
# as prose in docs/RELEASING.md and was violated once: v0.1.15 shipped with a
# web join that could not work on pcs 0.12, and nothing stopped the tag.
#
# Usage: scripts/check-ha-evidence.sh [version]
#   version defaults to `git describe --tags --always` (the v prefix is stripped)
set -euo pipefail

VERSION="${1:-$(git describe --tags --always 2>/dev/null || true)}"
VERSION="${VERSION#v}"

if [ -z "$VERSION" ]; then
	echo "check-ha-evidence: no version given and git describe returned nothing" >&2
	exit 2
fi

# The runbook is bilingual: a check that only looks at the English file passes
# while the Spanish one rots, which is how the §8 rule was broken before.
missing=0
for f in docs/runbooks/HA-CLUSTER.md docs/runbooks/HA-CLUSTER.es.md; do
	if [ ! -f "$f" ]; then
		echo "check-ha-evidence: $f not found" >&2
		missing=1
		continue
	fi
	if ! grep -qE "^### 10\.[0-9]+ .*${VERSION//./\\.}" "$f"; then
		echo "check-ha-evidence: $f has no §10 entry citing ${VERSION}" >&2
		missing=1
	fi
done

if [ "$missing" -ne 0 ]; then
	cat >&2 <<EOF

Refusing to release ${VERSION} without HA lab evidence.

Record the validation slice in docs/runbooks/HA-CLUSTER.md and
HA-CLUSTER.es.md (section 10.x, citing ${VERSION}) with:
  - the environment ("3 Ubuntu VMs, Proxmox") and the binary that was tested
  - one row per check: result, evidence (command + outcome)
  - the limitations of that run

If the release genuinely does not touch HA paths, say so in one line in both
runbooks instead of leaving the gate silent.
EOF
	exit 1
fi

echo "check-ha-evidence: ${VERSION} is recorded in §10 of both HA runbooks"
