# CodeQL triage — HA and platform alerts

Status: reviewed and dismissed in GitHub code scanning on 2026-12-11 (v0.1.19).
Every dismissal carries its reason on the alert itself; the tables below are that
reasoning. This document is the place to re-open the question: if one of these
sinks changes, or a lab result contradicts a dismissal, reopen the alert before
touching the code.
Last review: 2026-12-11, code scanning on commit `b4f0965`; original triage
2026-12-05, CodeQL 2.27.6 (go-code-scanning.qls), commit `3f14767`.

CodeQL findings are static hypotheses. None of the alerts below has a demonstrated
exploit against WebKVM. They stay visible so a future change re-opens the question.

## HA — by design

| Alert | Location | Why it is accepted |
| --- | --- | --- |
| `go/disabled-certificate-check` | `backend/internal/ha/cluster_pins.go` (`pcsdPinnedTLSConfig`) | `pcsd` uses per-node self-signed certificates. `InsecureSkipVerify` is paired with `VerifyPeerCertificate`, which compares the SHA-256 of the leaf certificate with the administrator-approved fingerprint during the same handshake and fails closed. The test `TestPinnedPCSDClientFailsClosed` asserts missing pin, mismatch and matching pin separately. |
| `go/request-forgery` | `backend/internal/ha/cluster_join.go`, `cluster_pcsd_exchange.go` | Admin-only endpoints. Scheme (`https`), port (`2224`) and paths are fixed; the address must pass `parseValidNodeIP`, forward/reverse DNS coherence and have a stored pin. A host that does not hold the pinned key never receives credentials or tokens. |

## Platform — false positive or trust-on-first-use

| Alert | Location | Why it is accepted |
| --- | --- | --- |
| `go/disabled-certificate-check` | `backend/internal/incusremote/client.go` | Trust-on-first-use: the Incus trust token is decoded against the SHA-256 of the certificate fetched in the same connection, and the Incus client then pins `TLSServerCert`. No credential is sent before the token check. |
| `go/command-injection` | `backend/internal/sysutil/runner.go` | The executable name is always a constant (`pcs`, `incus`, ...); workload names travel as separate argv entries and match `WorkloadNameRE` (no leading dash, no separators). No shell is involved. |
| `go/path-injection` | `backend/internal/libvirt/domain_disk_publish.go` | The reported sink is `os.Stat` used with `os.SameFile`, not a write. Disk names come from `validVMNameRE` (no separators) plus a fixed extension; writes use `os.Root`, `diskBasename` and a private staging directory. |

## Open gates

- Real `pcsd` 0.12 lab (two disposable VMs with systemd): `/remote/auth`, `known_hosts_change`, token persistence and local node registration. This is also the evidence for the `localPCSD.register` path. Not run: the operator stopped the lab on 2026-12-05 (same-host reboot risk); the gate stays open.
- Multi-A divergence between `HostAuth` and `checkDNSCoherent`: within a join the resolution is single and an explicit address is honored. Requiring the authenticated address across both operations needs the address persisted in the pin store, plus lab evidence of the `known-hosts` semantics.

## What was dismissed on 2026-12-11 (v0.1.19)

27 alerts, all as **false positive** with the reason attached:

- `go/disabled-certificate-check` (3): the flag exists only to read the peer
  certificate (`TLSCertFingerprint`, PVE discovery, pcsd pin helper). The real
  connections pin the SHA-256 fingerprint on the same handshake and refuse an
  empty pin.
- `go/request-forgery` (2): the target is the admin-configured node address, the
  scheme is fixed and the connection is pinned; no request data chooses it.
- `go/command-injection` (1): every caller builds the remote command from a
  literal plus `shellQuote(path)`, after `ValidateBrowsePath` /
  `ValidateExportDir` reject control characters and `..`.
- `go/path-injection` (21): file operations on paths built from a validated
  name (`ValidBackupFilename`, `safeISOFilename`, `validIfaceName`,
  `ValidateInstanceName`, `sanitizeFilePart`, `validVMNameRE`) or from admin
  storage configuration; several are `os.Stat`/`os.SameFile` identity checks
  inside a pool the job itself published.

The alert numbers, locations and per-alert comments live in GitHub code
scanning (Security → Code scanning). Nothing here is an inline suppression.

Revisit this document when any sink changes, when a real lab result is
available, or before enabling a stricter CodeQL query pack.
