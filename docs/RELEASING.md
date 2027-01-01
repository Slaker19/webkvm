# RELEASING WebKVM

[**English**](RELEASING.md) • [**Español**](RELEASING.es.md)

Maintainer checklist for a public release. The current target is
**`v0.1.28`**; the release and Docker workflows trigger on `v*` tags.

> The commands below are documentation. Do not run the commit, tag or push
> steps until the release has been reviewed and approved.

## 1. Preflight

Before each release, compare the two multi-platform index digests in Dockerfile with Docker Hub (Node and Ubuntu). Update both Ubuntu stages together. Check the linux-amd64 and linux-arm64 Go SHA-256 values against go.dev/dl. Run `npm audit`, `go mod verify`, `govulncheck` on source and both binaries, and `bash packaging/zimaos/test-incus-bootstrap.sh`. Build with `--pull --no-cache` to refresh APT packages too.

From a clean checkout:

```bash
cd backend
go test -race ./...
go run github.com/golangci/golangci-lint/cmd/golangci-lint@v1.64.6 run --timeout=5m

cd ../frontend
npm ci --ignore-scripts
npm test
npm run test:dom
npm run lint
npx prettier --check .
npm run build

cd ..
bash scripts/check-i18n.sh
bash scripts/check-undefined-components.sh
bash packaging/zimaos/test-incus-sysext.sh

# Workflow files (syntax, expressions, action inputs, shellcheck)
go run github.com/rhysd/actionlint/cmd/actionlint@latest
```

Expected: lint 0 issues, Go race tests pass, frontend 493 unit + 558 DOM tests,
i18n symmetric in `en/es/ca`, sysext integrity tests and build succeed.

## 2. Public-content review

The repository is public. Before staging:

```bash
git status --porcelain
git diff --check
```

- Do not publish `tasks/`, `graphify-out/`, `.agents/`, `.anti-slop/`,
  `.claude/`, `.opencode/`, private lab scripts, `ROADMAP-*.md` or local `.env`
  files. `.gitignore` already excludes them.
- `AGENTS.md` must contain no real hostnames, lab IPs, private paths or
  credentials.
- `docs/runbooks/HA-CLUSTER*` must use documentation placeholders (RFC 5737
  addresses and `node-a/b/c`), not a real topology.
- `scripts/deploy-to-dev.sh` defaults to a documentation address.
- `packaging/zimaos/validated/webkvm_incus.raw`, its `SHA256SUMS` and
  `webkvm-incus-notices.tar.gz` are intentional release inputs tested on
  ZimaOS; commit them together and never replace the image with a local rebuild.
- No private keys, tokens or passwords: `git grep` for `PRIVATE KEY`, `ghp_`,
  `github_pat_`, `sk-`, `AKIA`, `xox` must return nothing.

## 3. Version and changelog

All of these must say `0.1.28` (the git tag keeps the `v`):

- `CHANGELOG.md` / `CHANGELOG.es.md` — section `[0.1.28]`, dated and with the
  changes shipped in this release.
- `frontend/package.json` and `package-lock.json`.
- `packaging/arch/PKGBUILD` (`_pkgver`, source URL).
- `README`/docs examples that show a release version.
- `[Unreleased]` must not contain private lab reports or links to ignored
  scripts.

## 4. Stage and commit

Review the untracked release files: new backend packages/tests, new frontend
components/tests, `docs/runbooks/`, `scripts/install-ha-stack.sh`,
`packaging/ocf/`, `packaging/standalone/test-ha-stack.sh` and the HA firewall
unit. Then:

```bash
git add -A
git diff --cached --check
git diff --cached --stat
```

The staged set must not contain ignored internal artifacts. Commit with a
release message, for example:

```bash
if git show-ref --verify --quiet refs/tags/v0.1.28; then
  git log -1 --oneline v0.1.28
  exit 1
fi
git commit -m "chore(release): v0.1.28" || exit 1
git tag -a v0.1.28 -m "WebKVM v0.1.28" || exit 1
git push --atomic origin main refs/tags/v0.1.28
```

## 5. GitHub release and assets

Pushing the `v0.1.28` tag runs `.github/workflows/release.yml`, which builds:

- `webkvm-0.1.28-linux_amd64`
- `webkvm-cli-0.1.28-linux_amd64`
- `webkvm-0.1.28.tar.gz`
- `webkvm_0.1.28_amd64.deb`
- `webkvm-0.1.28-1.x86_64.rpm`
- `webkvm-update`
- `PKGBUILD` and `webkvm-bin.install`, with the checksum of this tarball
- `webkvm_incus.raw`, `webkvm-incus-bootstrap.sh`, `webkvm-install-incus-sysext.sh` and
  `webkvm-incus-notices.tar.gz` for optional Incus support on ZimaOS
- `webkvm-zimaos-compose.yml`
- `SHA256SUMS`

Timestamps come from the tagged commit, so building it again with the same
toolchain gives the same files.

Mark the release as **latest**. The in-app updater and `install.sh` read
`/releases/latest`, so a draft or older release will not be offered.

## 6. Validate the in-app update path

On a native 0.1.27 installation:

1. Open `/#/status` as admin; the Update card must offer `v0.1.28`.
2. Run the update. Release mode downloads `webkvm-0.1.28-linux_amd64`, verifies
   the entry in `SHA256SUMS`, keeps `webkvm.previous`, restarts the service and
   health-checks it. Source mode pulls the checkout and rebuilds.
3. Confirm `webkvm version` reports `0.1.28` and `/api/health` is OK.
4. Start or delete a snapshot on an existing VM: the AppArmor label is added
   lazily; no manual XML edit.
5. Rollback test: use `webkvm.previous` (or `make rollback`) and confirm the
   previous version starts.

Docker installs must pull the new image instead of using the button.

## 7. Third-party AUR package

The `webkvm-bin` package on the AUR is maintained by a third party,
not by the WebKVM maintainers. We do not publish it and cannot vouch for it;
do not list it as official or recommended.

The `packaging/arch/PKGBUILD` in this repository is a reference for a local
`makepkg` build. Its checksum is a placeholder that `makepkg` rejects: the binary
embeds its own commit, so the hash cannot be committed with it. Download the
`PKGBUILD` and `webkvm-bin.install` published with the release instead, or run
`scripts/render-pkgbuild.sh` on a local tarball. Never build with `SKIP`.

## 8. HA clusters

**Validation gate (HA):** a milestone that touches HA code paths (drain,
evacuation, Pacemaker/Incus integration, cluster module) must ship with its
live-validation slice green — the relevant checks of
[GUIDED-VALIDATION.md](runbooks/GUIDED-VALIDATION.md) executed against the
3-node lab, with results recorded in [HA-CLUSTER.md](runbooks/HA-CLUSTER.md)
citing the published tag (e.g. `v0.1.15-fix01`) and the environment (e.g. "3
Ubuntu VMs, Proxmox"), never a bare "validated". Labels are only upgraded with
that lab evidence; SBD/watchdog stays "simulated only" until tested on real
hardware. A release whose HA features lack their green slice does not go out.

**CodeQL alerts (HA / security):** before tagging or right after the scan runs,
review open CodeQL alerts on the touched paths and dismiss intentional,
test-covered exceptions with a written justification referencing the covering
test (precedent: alerts #129/#134/#136/#137).

**Automated gate:** `make release-check` (and the `HA evidence gate` step in
`.github/workflows/release.yml`) fail when §10 of *both* HA runbooks has no entry
citing the version being released. Write the entry before tagging and cite the
version number; the tag only re-checks it. A failed step in the release workflow
means the tag exists but no release, assets or image are published.

The in-app button updates only the node serving the panel. For a real HA
cluster, follow [HA-CLUSTER.md](runbooks/HA-CLUSTER.md#1211-updating-webkvm-in-an-ha-cluster):
disable `webkvm-app`, update every node with the same binary, re-enable and
verify. Roll back the same way from `webkvm.previous`.
