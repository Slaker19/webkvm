# WebKVM

<div align="center">

**Lightweight, Single-Binary Native Virtual Machine & Container Manager for Linux**

[![CI Status](https://github.com/Slaker19/webkvm/actions/workflows/ci.yml/badge.svg)](https://github.com/Slaker19/webkvm/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/Go-1.26-00ADD8?style=flat&logo=go)](https://golang.org)
[![Svelte Version](https://img.shields.io/badge/Svelte-5_Runes-FF3E00?style=flat&logo=svelte)](https://svelte.dev)
[![TailwindCSS](https://img.shields.io/badge/TailwindCSS-v4-38B2AC?style=flat&logo=tailwind-css)](https://tailwindcss.com)
[![License: AGPL v3](https://img.shields.io/badge/License-AGPLv3-blue.svg)](LICENSE)
[![Zero Dependencies](https://img.shields.io/badge/Runtime_Dependencies-0-success.svg)](#architecture)

[**English**](README.md) • [**Español**](README.es.md) • [**Documentation**](docs/USAGE.md) • [**FAQ**](docs/FAQ.md) • [**CLI Guide**](docs/CLI.md) • [**API Reference**](docs/API.md)

</div>

---

## What is WebKVM?

**WebKVM** turns any existing Linux server (Ubuntu, Debian, Fedora, Arch, AlmaLinux, Rocky) into a fast, private cloud virtualization platform **in 1 minute without reformatting or hijacking the operating system**.

Built in **Go** with CGO bindings to `libvirt` and an embedded **Svelte 5** single-page web app, WebKVM compiles down to a **single ~14 MB static executable**. It consumes **around 15 MB of RAM** at idle and provides unified management for full **QEMU/KVM Virtual Machines** and lightweight **Incus/LXC System Containers**.

```text
┌─────────────────────────────────────────────────────────────────────────┐
│                              WebKVM Web UI                              │
│                 Svelte 5 • Tailwind v4 • WebGL Terminal                 │
└────────────────────────────────────┬────────────────────────────────────┘
                                     │ HTTPS / WSS / REST
┌────────────────────────────────────▼────────────────────────────────────┐
│                    WebKVM Server (Single Go Binary)                    │
│   Auth / JWT • WebSocket Proxy • Image Hub • Firewall • Storage Pools   │
└──────────────────┬──────────────────────────────────┬───────────────────┘
                   │ CGO / Unix Socket                │ REST / Unix Socket
┌──────────────────▼──────────────┐ ┌─────────────────▼───────────────────┐
│          QEMU / KVM             │ │            Incus / LXD              │
│    Hardware Virtualization      │ │       LXC System Containers         │
│  (Ubuntu, Windows, FreeBSD...)  │ │     (Alpine, Debian, Ubuntu...)     │
└─────────────────────────────────┘ └─────────────────────────────────────┘
```

---

## Why WebKVM? (The Sweet Spot)

| Feature / Metric | WebKVM | Proxmox VE | Cockpit (Machines) | virt-manager |
|---|---|---|---|---|
| **Installation Footprint** | **Single binary (~14 MB)** | Entire ISO / OS takeover | System daemon & modules | Desktop GTK application |
| **Idle RAM Usage** | **~15 MB** | 1.2 GB – 2.5 GB | ~80 MB | N/A (Client only) |
| **Host System Preservation** | **100% untouched** (Standard distro) | Requires custom Debian fork | Untouched | Untouched |
| **KVM Virtual Machines** | Yes — full support | Yes — full support | Yes — basic support | Yes — full support |
| **Incus / LXC Containers** | **Yes — native unified view** | Partial — custom LXC scripts | No native Incus | No |
| **Cloud-Init & Image Hub** | **Yes — 1-click 5-second deploy** | Partial — manual template setup | No — manual | No — manual |
| **Embedded Web Terminal** | **WebGL + Unicode 11 + TUI keys** | Partial — basic noVNC / xterm | Partial — basic terminal | No — desktop terminal only |
| **Live Transfer Speed & ETA** | **Yes — real-time MB/s & progress** | Partial — basic progress | No | No |
| **Zero-Token Local CLI** | **Yes — `webkvm-cli` auto-auth** | Partial — `pvesh` / `qm` | No — `cockpit-bridge` | Partial — `virsh` only |
| **Multi-Console Live Grid** | **Yes — Multi-View interactive grid** | No — 1 VM at a time | No — 1 VM at a time | Partial — multiple windows |

---

## Quickstart (1-Minute Installation)

### Native Install (Recommended)

Run the unattended installer on your server as root:

```bash
curl -fsSL https://raw.githubusercontent.com/Slaker19/webkvm/main/scripts/install-webkvm.sh | sudo bash
```

The installer auto-detects your package manager (`apt`, `dnf`, `pacman`), installs required virtualization packages (`qemu-kvm`, `libvirt-daemon-system`), offers optional bridge and NAT setup, generates TLS certificates, and registers the `webkvm.service` systemd unit.

**Access the Web UI**:
- URL: `https://<YOUR-SERVER-IP>:8080` (or `https://localhost:8080` if running locally)
- Initial credentials are displayed at the end of the installation and stored at `/opt/webkvm/admin-password.initial`.

### Docker Install

If you prefer running WebKVM in a container against your host's libvirt socket:

```bash
curl -fsSL https://raw.githubusercontent.com/Slaker19/webkvm/main/scripts/install-docker.sh -o /tmp/webkvm-docker-install.sh && sudo bash /tmp/webkvm-docker-install.sh
```
*(See [docs/DOCKER.md](docs/DOCKER.md) for custom volume mounts and security privileges).*

### Arch Linux

There is **no official Arch package**. An unofficial `webkvm-bin` AUR package is maintained by a third party, not by WebKVM; we do not control or audit it, and it may lag behind the official release. Prefer the official release binary/tarball above, or inspect the AUR `PKGBUILD` and verify its `sha256sums` against the GitHub release before installing.

WebKVM itself installs on Arch with the standalone installer. The AUR package installs WebKVM only: clustering (Incus, LINSTOR, Pacemaker, Corosync, SBD) is modular and not included. See the [HA runbook](docs/runbooks/HA-CLUSTER.md) and `scripts/install-ha-stack.sh`.

### Distribution support

WebKVM runs on Debian/Ubuntu, the Fedora/RHEL family and Arch Linux. **v0.1.27** keeps the cross-distro build validated for v0.1.24 on Ubuntu 24.04 LTS, Debian 13, Fedora 44 and Arch Linux with the standalone installer and the native packages (`.deb`, `.rpm` and the reference `packaging/arch/PKGBUILD`) — including KVM lifecycle and bridge network wiring. The precompiled binary opens libvirt dynamically, so one amd64 build works across those libvirt versions.

**HA/clustering is validated on Ubuntu LTS only.** Arch and Fedora are community-supported and experimental for clustering: packages, versions and rolling updates can break the stack. Clusters must be homogeneous (one distribution, one Incus version); mixing distributions is not supported. Use Arch/Fedora as managed standalone nodes unless you accept the risk.

### Official Release Assets

The [latest stable release](https://github.com/Slaker19/webkvm/releases/latest) provides prebuilt server and CLI binaries for Linux amd64, `.deb` and `.rpm` packages, a tarball, and `SHA256SUMS`.

### Updating WebKVM

- **Standalone (systemd):** In **System Status** (`/#/status`), review and confirm the update when a newer stable release is available. The updater verifies `SHA256SUMS`, keeps the previous binary and checks the service after restart.
- **Source checkout:** Use **Rebuild from source** to follow the checkout’s configured upstream branch. **`.deb`, `.rpm` and Docker:** update through your package manager or pull the new image, respectively.
- **High availability:** follow the [upgrade and rollback runbook](docs/runbooks/UPGRADE-ROLLBACK.md) to update the cluster node by node. See the [installation guide](docs/INSTALLATION.md) for standalone upgrades.

---

## Key Capabilities

### 1. Unified Hybrid Compute (KVM VMs + Incus Containers)
- Manage hardware-virtualized VMs (Windows, Linux, BSD) and sub-second LXC system containers under a single unified dashboard.
- Real-time CPU, RAM, Disk, and Network telemetry via Server-Sent Events (SSE).
- Live hot-plug disk resizing without guest downtime.

### 2. Image Hub & Instant Cloud-Init Deployments
- Pre-curated official cloud images (`.qcow2`) for Ubuntu, Debian, Alpine, Fedora, Rocky, and AlmaLinux.
- Deploy instances in **under 5 seconds** using Copy-On-Write (COW) backing files.
- Inject SSH public keys, usernames, passwords, and custom `#cloud-config` scripts automatically on boot.

### 3. High-Performance WebGL Host Terminal
- Powered by modern `@xterm/xterm` with **GPU WebGL acceleration** and **Unicode 11** for flawless rendering of `btop`, `htop`, `mc`, `nano`, and `yazi`.
- Dedicated TUI toolbar with function keys (`F1`–`F12`), `Esc`, `Tab`, and `Ctrl+C`.
- **Background Persistence**: Navigating between sections in WebKVM preserves active shell sessions without disconnecting.
- Secure system PAM authentication (no insecure automatic root logins).

### 4. Live Download Speed & Metrics
- Real-time download rate smoothing (e.g. `52.4 MB/s · 120 MB / 1.8 GB · ETA 25s (45%)`).
- Globally tracked in the bottom dockable **Task Drawer** (`Ctrl+J` / `⌘J`).

### 5. Multi-View Matrix
- Monitor and interact with multiple running VM graphical consoles simultaneously in a customizable live grid.

### 6. Built-in Security Architecture
- **Ephemeral Single-Use Tickets**: WebSockets authenticate using 30-second single-use RAM tickets. No long-lived JWTs are ever leaked in query strings.
- **Anti-SSRF Safe Dialer**: Remote image downloads validate and block private/loopback/link-local IPv4 and IPv6 address ranges with strict redirect re-validation.
- **Firewall Safe-Apply**: Host firewall changes include an automated 30-second rollback timer to prevent accidental lockouts.
- **AppArmor Snapshot Compatibility**: On AppArmor hosts, WebKVM-defined domains disable the AppArmor label by default (QEMU still runs as the unprivileged `libvirt-qemu` user with DAC and seccomp) to avoid libvirt's read-only snapshot-backing deny rule. Existing VMs are migrated lazily on the next start, revert, or snapshot delete without requiring manual XML edits. Set `WEBKVM_DISABLE_APPARMOR=0` to keep AppArmor confinement; SELinux is unaffected. See [SECURITY.md](SECURITY.md).

### 7. Native Kernel Software RAID & Storage Pools
- **Instant Discovery**: Native kernel sysfs parsing (`/sys/block/md*/md`) without subprocess overhead.
- **Automated Lifecycle**: 1-click array formatting (ext4, xfs, btrfs), persistent systemd mount unit generation, and automated WebKVM storage pool provisioning.
- **Non-Destructive Mount**: Attach existing RAID arrays without data loss.
- **Live Maintenance**: Real-time sync, check, and scrub progress reporting directly in the UI.

### 8. App Store & Helper Scripts (600+ Appliances)
- **High-Speed Catalog**: Streaming tarball ingestion indexes over 600 Proxmox/Incus community appliances in under 1 second.
- **Unattended & Interactive**: Background automated deployments or interactive TUI terminal installers launched directly in the host console.

### 9. Hardware & VFIO Passthrough Manager
- **IOMMU Diagnostics**: Instant preflight check (Intel VT-d / AMD-Vi) and device hierarchy grouped by IOMMU group.
- **Safe Device Isolation**: 1-click `vfio-pci` driver override with automated driver reprobing and rollback if binding fails.

### 10. Host Operating System Updates
- **Multi-Distribution Support**: Integrated package updates for APT (Debian/Ubuntu), DNF (RHEL/Fedora), and Pacman (Arch).
- **Security Visibility**: Security advisory badges, category filtering (Security, Regular, Held), and pending reboot detection.
- **In-app WebKVM updates:** Administrators on standalone installations can review and confirm a stable release from **System Status**.

### 11. Backups and Restore
- Schedule full backups and, on supported local KVM targets, incremental backups. Retention keeps the files needed by any chain it retains and pauses pruning if it cannot verify those dependencies. See the [user guide](docs/USAGE.md).

---

## Zero-Token Command Line Interface (`webkvm-cli`)

WebKVM includes a full-featured CLI tool (`webkvm-cli`) designed for automation, scripting, and SSH administration.

When run on the host as root, **it requires zero tokens or login steps** (auto-authenticates via local key and autodetects the local listener from `/opt/webkvm/config.json`):

```bash
# List all virtual machines and containers
webkvm-cli vms list

# Deploy a new Debian 12 VM in 5 seconds
webkvm-cli vms create --name debian-prod --ram 2048 --vcpus 2 --disk 20 --image debian-12

# Create a lightweight Alpine Incus container
webkvm-cli vms create --name alpine-ct --ram 512 --vcpus 1 --type container --image images:alpine/3.21

# Download an official cloud image
webkvm-cli images pull-cloud ubuntu-24.04

# Manage user accounts directly from the terminal
webkvm-cli users update admin --password "NewSecurePassword123!"

# Scripting with jq (--json flag)
webkvm-cli --json vms list | jq '.[] | select(.state=="running") | .name'
```
*(See [docs/CLI.md](docs/CLI.md) for full syntax and examples).*

---

## In-Depth Documentation

| Guide | Description |
|---|---|
| [**User Guide (USAGE.md)**](docs/USAGE.md) | Comprehensive walkthrough of VM creation, storage pools, networks, cloud-init, and backups. |
| [**Installation Guide (INSTALLATION.md)**](docs/INSTALLATION.md) | Step-by-step setup, custom ports, dual bridge/NAT networks, Let's Encrypt TLS, and systemd units. |
| [**Frequently Asked Questions (FAQ.md)**](docs/FAQ.md) | Over 30 detailed answers covering architecture, Wi-Fi laptops, storage formats, and troubleshooting. |
| [**Comparison Matrix (COMPARISON.md)**](docs/COMPARISON.md) | Technical comparison between WebKVM, Proxmox VE, Cockpit, and virt-manager. |
| [**CLI Reference (CLI.md)**](docs/CLI.md) | Full command documentation for `webkvm-cli`. |
| [**REST & WebSocket API (API.md)**](docs/API.md) | Complete OpenAPI-style reference with JSON request/response payloads. |
| [**Architecture Deep Dive (ARCHITECTURE.md)**](docs/ARCHITECTURE.md) | Internal architecture: CGO libvirt bindings, Incus driver, and embedded Svelte 5 engine. |
| [**Docker Deployment (DOCKER.md)**](docs/DOCKER.md) | Running the same binary as a container: host prerequisites, bind mounts, and the self-update exception. |
| [**Operational Runbooks**](docs/runbooks/RUNBOOKS.md) | Daily operations, upgrade/rollback, disaster recovery, and the security model. |
| [**Release Process (RELEASING.md)**](docs/RELEASING.md) | Maintainer checklist for tags, assets, third-party AUR notes and the in-app updater. |
| [**Security Policy (SECURITY.md)**](SECURITY.md) | Threat model, SSRF protection, RBAC roles, and vulnerability disclosure. |

---

## Building From Source

Prerequisites: Go ≥ 1.26, Node.js ≥ 20, `libvirt-dev`, `gcc`.

```bash
# Clone the repository
git clone https://github.com/Slaker19/webkvm.git
cd webkvm

# Build complete single binary (compiles Svelte frontend and embeds into backend/webkvm)
make build

# Run unit tests
go test ./...
cd frontend && npm test
```

---

## License

WebKVM is open-source software licensed under the [GNU Affero General Public License v3.0 (AGPLv3)](LICENSE).
