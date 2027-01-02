# Changelog

All notable changes to this project are documented in this file,
following [Keep a Changelog](https://keepachangelog.com/en/1.1.0/)
and [Semantic Versioning](https://semver.org/).

Spanish version: [CHANGELOG.es.md](CHANGELOG.es.md).

## [Unreleased]

## [0.1.28-fix01] — 2027-01-02

- Closed CodeQL alert #184 (`go/path-injection`) by confining metrics history file paths to their target directory in delete, rename and flush. The existing filename validation stays in place; the containment check has a unit test.
- No API, UI, storage or HA behaviour changes.

## [0.1.28] — 2027-01-01

- Updated chi and SFTP and resolved four frontend dependency advisories.
- Docker verifies the Go archive SHA-256 and pins base images by digest. Docker and Make use the npm lockfile with install scripts disabled.
- In `imgsafe`, each qemu-img process has a 2 GiB virtual address space limit and bounded output. This requires setpriv and prlimit from util-linux. The process keeps the service UID.
- Compose enables no-new-privileges. On ZimaOS the web service drops four more capabilities. Incus bootstrap stages files outside the app volume and requires both checksums for downloads.

## [0.1.27] — 2026-12-31

Fixes found by using WebKVM on a ZimaOS lab the way an ordinary user would: every page, every bundled app, and the admin, operator and viewer roles.

### Fixed

- The RPM now recommends `bridge-utils`, `btrfs-progs` and `f2fs-tools` so DNF can install WebKVM on Rocky Linux 9 without extra repositories. Formatting Btrfs or F2FS disks still requires the corresponding tools.
- pfSense CE 2.7.2 now installs from an archived ISO on the Naho mirror. WebKVM checks its SHA-256 and attaches it as a CD alongside a blank disk. Use the graphical console and an isolated LAN.
- **Command palette (Ctrl+K)**: pressing Enter after typing the name of a running machine shut it down, because "Stop" came first. The machine itself now comes first, and stopping or starting it reports the result. Those actions were also sent to the wrong node for Incus containers.
- **Containers on libvirt networks**: creating or editing a container with a network such as `default` failed. The API now attaches it to the bridge of that network.
- **Backups of running KVM machines on ZimaOS**: they failed with `Failed to connect socket … libvirt-sock`. The server now passes its libvirt URI to `virsh`.
- **Networks**: a network that still has instances can no longer be deleted (`409`, with their names), and a NAT or isolated network cannot reuse the subnet of another interface (`409 network_subnet_in_use`). The form proposes a free subnet and a matching DHCP range.
- **Open tabs after an update**: pages stopped loading until the browser was refreshed by hand. The panel now reloads itself when the server has a new build.
- **OVA import and export** rewritten. A damaged OVA returns `400` instead of leaving a half-created machine.
- **Renaming an instance** keeps its schedules, alerts, backup targets and metrics. Renaming a running one returns `409`.
- **Consoles**: noVNC and serial reconnect after a restart without losing keys, and the container shell follows the window size.
- **Editing hardware**: every value is checked before anything is renamed or redefined, and mistakes return `4xx`. Switching between q35 and i440fx removes the old PCI layout.
- **CD drives**: ejecting a disc the guest is using explains it (`409 cdrom_locked`), and removing the drive of a running machine asks for a shutdown first.
- On libvirt 9.9 or later, you can restore a disk-only snapshot taken while the VM was running. Shut down the VM before restoring. Switching between snapshots preserves the disk chain.
- **Snapshots, backup verification and restores**: containers have their own Snapshots tab, a verification no longer stays "in progress" when the browser clock differs, and its results are translated.
- **Files with spaces or parentheses** (`Win (1).iso`) work in every route.
- **Interface**: messages no longer show `&quot;`, the IP appears by itself after a start, app credentials include a working link, the last button of the deploy dialog is visible again, the app store fits on a phone, and a deleted machine shows an explanation with a way back.
- **Metrics** show the memory the guest really uses, and uptime is correct after a restart.

### Added

- **Keyboard language for noVNC**, set per user in Account and, if one differs, per machine in its console. Without a choice nothing is converted. SPICE is not converted.
- **ZimaOS profile**: with `WEBKVM_ZIMAOS=1` the interface hides what ZimaOS does not allow (host firewall, host terminal, ZFS, physical disks, VFIO and host updates). It is not an access control: the API is unchanged.
- **More systems in the store**: OpenMediaVault, TrueNAS, VyOS and ZimaOS install from their verified ISO on an empty disk; FreeBSD and Flatcar receive their own first-boot configuration.
- **Community apps that ask for data** show those fields before deploying, and the catalog picks one operating system when a launcher offers Alpine and Debian.

### Changed

- **Viewers and operators** only see the actions their role allows. Before, the interface offered them and the server answered `403`.
- Apps that run Docker ask for nesting explicitly when deployed in a container, and get at least 1 GB of RAM and 10 GB of disk in a virtual machine.
- About 60 texts that were fixed in English or Spanish are now translated (English, Spanish, Catalan).

### Security

- `raw_idmap` and proxy devices that listen on `unix:` are limited to administrators, because they give access to the host.
- The names of CPU features are validated, so free text can no longer end up as libvirt XML.

## [0.1.26] — 2026-12-31

- **Community helper-script deployments fixed (55-app live sweep)**: upstream moved its shared helper library from `ProxmoxVE/misc/tools.func` (now 404) to `core/lib/tools.func`, and WebKVM's shim still fetched the old URL, so every App Store helper app stopped at download. The shim now loads the current library and exports `LOCAL_IP` after waiting for the network (177 installers build URLs and server names from it; without it 2FAuth wrote `APP_URL=http://` and failed). Further failures found while deploying 55 helper apps were also fixed in the shim: wait for an address with `ip`/route instead of `hostname -I` (BusyBox on Alpine has no `-I`, which broke every Alpine helper); pre-accept third-party installers with upstream's `var_external_installer=yes` (Pi-hole exited "No terminal to confirm"); set a `CURL_HOME` `.curlrc` User-Agent so forges such as Codeberg stop answering 403 (Forgejo); install `bzip2`/`unzip` prerequisites (TeamSpeak `tar -xf .tar.bz2`); provide `/etc/timezone` and `validate_tz`/`set_timezone` helpers for scripts like NPMplus; and wait for OpenRC `cgroups` before Docker starts on Alpine. Verified live on ZimaOS: 50/55 provisioned `ok` (2FAuth HTTP 200, Actual Budget HTTPS 200, Forgejo 200, Pi-hole, TeamSpeak, NPMplus Docker healthy, three Alpine helpers, Ubuntu base, PHP/Node/Python/Go/MariaDB/PostgreSQL/Redis stacks, and more); the other 4 only exceeded the test timeout during source builds/downloads (Vaultwarden Rust, Gatus Go, n8n npm, Kiwix archive) and Tinyauth requires an app URL variable no installer can guess.
- **Incus clones get a fresh identity**: `IncusBackend.CloneDomain` now strips the source's `volatile.*` keys except `volatile.base_image` from the copy request. Before, a cloned container inherited the source NIC MAC, UUID, idmap and cloud-init instance-id, and starting it failed with `MAC address "…" already defined on another NIC`. Unit test covers the strip; verified live: cloned container started with its own MAC.
- **Consistent 4xx for expected Incus lifecycle conflicts**: stopping an Incus-managed network returns `409` instead of `500`; starting an already-running Incus instance maps to `409` (`ErrDomainAlreadyRunning`) and shutting down an already-stopped one returns `409` (matching KVM) instead of `500`.
- **Firewall page on hosts without host firewall management (ZimaOS)**: the `503` from `/api/firewall/host` no longer shows a red "subsystem not initialized" toast and a dead editor; the page shows a clear "not available on this host" notice and hides the actions. DOM test added.
- **Jail: disabling releases existing bans**: `Jail.IsBanned` now respects `config.Enabled`, and `UpdateConfig` clears active bans, failure counters, the persisted ban file and nftables sets when the perimeter or a specific jail is switched off (also releasing bans that belonged to the disabled jail). Previously a disabled jail kept rejecting banned IPs until they expired or `jail-bans.json` was deleted by hand. Unit test `TestJail_DisablingClearsExistingBans` added.
- **Docker/ZimaOS installs: in-app update points to the App Store**: inside a container `POST /api/system/update` returns `409 container_update` and `/api/system/status` reports `update_mode=container`; the Status page shows the available version and the App Store/compose hint instead of a button that could not work.
- **Docker/ZimaOS status: no false "not installed" rows**: when systemd is not reachable from the container, libvirt and Incus service rows fall back to the live backend connection/version, `webkvm-incus.service` is probed for the ZimaOS sysext, and per-bridge dnsmasq rows appear only for WebKVM-managed Linux networks.
- **Host capabilities from the configured libvirt URI**: `hostcaps.SetURI` records the backend's effective URI and maps it to `LIBVIRT_DEFAULT_URI` for `virsh` probes even when the URI comes from config/UI rather than the environment; QEMU version is derived from the `pc-q35` machine type when the QEMU binary is absent from the container. Verified live in Docker: `parsed=true`, `spice_supported=true`, QXL offered, QEMU 10.2.
- **Optional Incus on ZimaOS: bootstrap embedded in the image**: `webkvm_incus.raw`, `SHA256SUMS`, the installer and `packaging/zimaos/incus-bootstrap.sh` (published as `webkvm-incus-bootstrap.sh`) are bundled under `/usr/share/webkvm-incus/`. The `+ Incus` store sidecar runs that script, so first boot and offline installs no longer depend on downloading from GitHub; it still falls back to the release assets, verifies the checksum, creates `incusbr0` and reports progress in `/DATA/.webkvm/incus-bootstrap/status.json`. WebKVM exposes it as `platform.incus_bootstrap` in `/api/system/status` and the Status page shows Preparing, Ready or Failed.
- **ZimaOS documentation reorganized**: `packaging/zimaos/README.md` now explains App Store installation and upgrades first (both variants, automatic `+ Incus`), leaving manual Incus preparation as an advanced path.
- **Tests and tooling**: test binaries lower bcrypt cost to 4 through `WEBKVM_TEST_BCRYPT_COST` (production keeps cost 12), cutting `internal/user` tests from ~27 s to ~2 s and speeding up the `internal/api` race suite. `scripts/check-i18n.mjs` now recognizes key prefixes stored in variables or template literals (reported unused keys 637 -> 284; pruning them is deferred because some lookups remain dynamic).

## [0.1.25] — 2026-12-27

- **ZimaOS lab validation and native networking/app/backup fixes** (validated live on a fresh ZimaOS 1.8.1 VM on Proxmox, a lab image): all **19/19** App Store templates deployed and answered HTTP; **59** distinct Linux `images:` LXC templates created, started and exec-verified; LXC Docker, cloud-init static IP, macvlan LAN traffic, snapshot revert, clone to macvlan, encrypted backup restore into an Incus pool, interactive serial console over WebSocket and a full ZimaOS reboot (71 s recovery with network/autostart persistence) verified. Bugs found in real runs and fixed:
  - Network form defaults to native `libvirt` (works in ZimaOS without `NET_ADMIN`), offers Incus `macvlan` in Direct mode without host-IP fields, auto-switches Direct Linux bridges to the Linux backend, and separates selectable networks per guest type (`guestNetworks`) without macvlan preselection for KVM.
  - Network inventory no longer duplicates libvirt networks with their backing Linux bridges, classifies IP-less L2 libvirt bridges as `isolated`, picks IPv4 (not IPv6) from dual-stack libvirt `<ip>` blocks, and clears `Protected` on WebKVM-owned libvirt networks so delete/start/stop stay enabled.
  - Incus NIC lifecycle (`CreateDomain`, `CloneDomain`, attach/update, restore `ImportDomain`) supports managed `network` references and macvlan networks natively, and inventory reports `network` over `parent` so NIC rows show `qa-lan` instead of empty/`eth0`.
  - `RestoreAsVM` accepts container pools for Incus backups (validating real archive type after decrypt, auto-selecting a container pool when omitted, clear error on pool/archive mismatch), and `Backup.svelte` offers container pools for restores.
  - Incus image catalog built from simplestreams `images.json` real `aliases` and `ftype`: no broken invented refs (`images:gentoo`), no VM-only FreeBSD/NetBSD offered as LXC containers, local-only images referenced by local fingerprint/alias and resolved from the local store; invalid image refs return HTTP 400 without orphan instances.
  - Incus interactive console no longer hangs with zero bytes on BusyBox/Alpine: falls back to `/bin/sh` when `bash` is absent, forwards stderr, and closes pipe writers when exec finishes. Libvirt network DHCP leases are served via libvirt (`GetDHCPLeases`) instead of returning 404.

- **Native networks and Layer 2 bridges**: WebKVM now discovers and offers the host's native networks instead of forcing a single Layer 3 Linux-bridge model. Host Linux bridges are listed by real bridge state (any valid name, including `br-lan`; only Docker's own `docker0`/`br-<12hex>` are left out), alongside libvirt virtual networks and physical/bond interfaces for KVM `direct`/macvtap NICs, and Incus managed/unmanaged bridges and `macvlan` networks. KVM chooses the native XML per selection (`bridge`, `network` or `direct`) and preserves existing `direct` interfaces such as `28535b7e`; Incus attaches bridges or macvlan natively. Networks discovered on the host but not created by WebKVM are marked external/protected: they can be listed and used, never edited, started, stopped or deleted from the panel. Creating a network can delegate to a host Linux bridge (including pure L2 bridges with no host IP/DHCP/NAT), a libvirt network or an Incus network; those created by WebKVM are editable inside their supported fields. Existing `nat`/`isolated` bridges (`vmbr1..5`, `br1..5`) keep their behavior, and the ZimaOS `virbr0`-only filter is gone.
- **VM serial console stability fix (`BinaryMessage` + clean stream lifecycle)**: `SerialProxy` (`backend/internal/api/console_serial.go`) sent raw serial bytes from libvirt `stream.Recv` as WebSocket `TextMessage`, causing browsers and standard WS clients to close the connection with code `1007` (`invalid UTF-8`) on non-UTF-8 BIOS/boot bytes or multibyte UTF-8 characters split across two `Recv` calls. It now streams `BinaryMessage` (matching host PTY and VNC, decoded incrementally by xterm's `Uint8Array` path). Also fixed stream lifecycle and reader leaks: one WebSocket reader goroutine for the entire connection (previously one per reacquire, leaving concurrent `ws.ReadMessage` readers after guest reboots), and per-attempt stream ownership with exactly one `Finish()` and one `Free()` called from a single goroutine (previously three concurrent `Finish()` calls on the shared outer `stream` variable, which corrupted libvirt `mode=direct` sockets with `client socket is closed`). Unit tests cover non-UTF-8/split bytes as binary and reconnection after stream loss (`Finish`/`Free` called once each, ordered keystrokes only to the new stream). Verified live on ZimaOS lab with an Alpine 3.24 KVM guest: non-UTF-8 bytes written to `/dev/ttyS0` no longer drop the WS, 8 rapid open/exec/close sessions leave libvirt healthy, and **kernel `boot_id`-verified** guest soft reboot (`reboot -f`) and full VM power cycle (`forceoff`+`start`) both keep working on the **same WebSocket** (with the `session resumed` banner on power cycle).
- **USB passthrough status codes and input validation**: `POST`/`DELETE` `/api/vms/{id}/usb...` now validate hex IDs (1–4 hex digits with optional `0x`) returning `400` on bad input instead of libvirt `500`, return `404` when the USB device is not on the host (running attach) or not attached (detach), and `409` when already attached. Verified live on an Alpine KVM guest: hotplug attach produced a second USB device (`info usb` `hostdev0` on Port 2, and guest `/sys/bus/usb/devices` showing both `1-1` virtual tablet and `1-2` passed-through tablet), cross-prefix attach/detach (`0x`/`0X`/bare) returns 200/200, USB `<hostdev>` persists across `forceoff`/`start` of the guest, detach removes it from live and persistent XML, and a nonexistent USB ID in config fails `start` cleanly leaving the VM `shutoff` and recovers on detach. Also verified ZimaOS GRUB automatic slot failover (`ORDER="B A"` with `B_TRY=3` skips exhausted slot B and boots slot A), cold-boot survival of the lab + Incus sysext config (68 s to healthy API, sysext auto-merged, 0 failed units, AppArmor on), and `shellcheck` 0.11.0 with zero findings on the ZimaOS/packaging scripts. Official `STABLE_VERSION` re-checked live today remains `1.8.1`.
- **Duplicate Incus network returns HTTP 409 instead of 500**: `IncusBackend.CreateNetwork` (both bridge and macvlan paths) now wraps `compute.ErrNetworkExists` with `%w`, so `POST /api/networks` on an existing Incus network name returns `409 Conflict` (matching libvirt networks) instead of a generic `500`. Unit test added and verified live under load.
- **Sustained ZimaOS stress test passed**: 180 s of continuous CPU+disk load inside containers combined with concurrent churn through WebKVM's real API on ZimaOS 1.8.1 with AppArmor enabled: **78** full LXC cycles (create, start, snapshot job, stop, delete with disks), **78** snapshot jobs, **26** clone jobs (also started, stopped and deleted), **76** Incus pure-L2 bridge networks created/listed/deleted, **26/26** duplicate networks returning 409 and **30/30** protected external network deletions returning 403. Zero API errors, zero `/api/health` failures, zero `job_failed` or panics in server logs, zero OOM kills, zero failed systemd units, and zero leftover containers, networks, pool directories or AppArmor profiles (available RAM stayed above 1.61 GB, `/DATA` free disk stable).
- **USB passthrough hex ID fix**: `usbHostdevXML` now normalizes vendor/product IDs through `normalizeUSBID` (`0x`-prefixed hex). Previously an unprefixed ID like `0627` was written verbatim to libvirt, which parses `id` attributes with base-0 `strtoul` and read it as octal (`0x0197`), failing attach on devices like QEMU Tablet (`0627:0001`). Verified live attach, detach and `usb_devices` inventory on ZimaOS lab, plus unit test.
- **ZimaOS sysext compatibility across kernel versions (`6.12.25` and `6.18.9`)**: the Incus sysext (`webkvm_incus.raw`, ~34 MB) is now compressed with **SquashFS `gzip`** and bundles **`apparmor_parser` 5.0.2** (invoked by absolute path in `prepare.sh` and placed first in the service `PATH` so `incusd` uses it too). This fixes two blockers found by booting an official signed **ZimaOS 1.5.4** bundle (kernel `6.12.25`, vs `6.18.9` in 1.6.2–2.0): kernel `6.12.25` mounts neither SquashFS `zstd` nor `xz` (`systemd-sysext` metadata failure; `xz` rejected by kernel), and ZimaOS `1.5.4`'s `apparmor_parser` 3.1.7 rejects Incus 6.0.5 profile syntax (`userns,`, `signal (receive),`). Also fixed `build-sysext.sh` unit staging to write into `$STAGE/usr/lib/systemd/system/` instead of the build host's `/etc`, with `test-incus-sysext.sh` guarding unit parity, staged destination, bundled parser and `-comp gzip`. Real RAUC A→B→A across **different kernels** (`6.18.9` slot A `1.8.1` ↔ `6.12.25` slot B `1.5.4`, signed bundle, verified signature): WebKVM healthy in **68 s** both ways, KVM/libvirt and Incus networks preserved, and with the rebuilt `.raw` both kernels run `webkvm_incus` merged, Incus/LXCFS/Docker active, AppArmor `Y` with container processes genuinely in `(enforce)` (0 failed units on `1.8.1`), and container create/start/exec/force-stop/delete passing with AppArmor enabled.
- **Incus sysext unit unification and measured ZimaOS RAUC A/B behavior**: `build-sysext.sh` and `install-incus-sysext.sh` now ship byte-identical `webkvm-incus`/`webkvm-incus-lxcfs` units (`Requires=systemd-sysext.service`, `Before=docker.service`, `ConditionPathExists=...`), and `packaging/zimaos/validated/webkvm_incus.raw` + `SHA256SUMS` were rebuilt to match and re-validated live on ZimaOS with AppArmor in `enforce` (`incus exec` OK). `test-incus-sysext.sh` enforces unit parity across scripts and the prebuilt image and verifies `SHA256SUMS`. Verified on ZimaOS 1.8.1 RAUC A→B(1.8.0)→A(1.8.1) with official signed bundles: kernel/rootfs are per-slot and WebKVM/Incus/sysext/networks/containers survive (~71–82 s recovery); `/DATA` and `/boot` (GRUB/`grub.cfg`/`cmdline.txt`) are shared and do NOT roll back, and `/etc` upper custom files can carry across rollback after B's first-boot `/etc` migration resets generation history. Official OTA script limits measured: downloads bundles (1.65 GB for 1.8.1, 1.84 GB for alpha 2.0.0-alpha99) into `/tmp` tmpfs (1.62 GB on 3.1 GiB RAM hosts — smaller than either) with two 5-minute download windows; `stable` channel currently offers 1.8.1 itself. Cross-version signed upgrade 1.8.1 → alpha 2.0.0-alpha99 from OSS mirror and rollback back to 1.8.1 (69 s) also verified with AppArmor enforce, sysext Incus and all networks working (both releases use kernel 6.18.9).

## [0.1.24] — 2026-12-26

- **Cluster account sync status**: the Users page shows per-peer sync state (synced, pending, conflict or upgrade required), with `GET /api/users/sync/status` and `webkvm-cli users sync-status`. Peers returning HTTP 405 on the sync endpoint are reported as requiring an upgrade while local changes stay pending and retry automatically.
- **ZimaOS support and optional Incus `systemd-sysext` profile**: opt-in `WEBKVM_ZIMAOS=1` mode auto-detects ZimaOS split EDK2 UEFI firmware (`/usr/share/qemu/edk2-x86_64-code.fd` + `/usr/share/qemu/edk2-i386-vars.fd`), exposes only the protected `virbr0` bridge, disables host `nftables` management (`fwMgr = nil`, `KeepNetworks`, `WatchAddresses` and post-start firewall reapply skipped), coexists cleanly with native ZVM (`x-casaos` XML metadata preserved), and ships a CasaOS/ZimaOS v2 Compose profile (`packaging/zimaos/docker-compose.yml`). Adds a pinned admin-only `zimaos` 1.8.1 ISO installer entry in the App Store (SHA-256 verified, blank target disk, warning about nested `192.168.122.0/24` collisions). Includes reproducible `packaging/zimaos/build-sysext.sh` and `install-incus-sysext.sh` tooling to run Incus 6.0.5 + LXCFS via an isolated `systemd-sysext` (`ID=_any`) with self-healing `/etc/subuid`, `/etc/subgid`, and AppArmor loading across RAUC A/B updates.
- **App Store fixes (19/19 verified in Incus LXC)**: resolved Docker-inside-Incus permissions with `crun` where supported and Docker's default `runc` on ZimaOS 1.8.1 (whose 6.18.9 kernel can deadlock `crun` in `namespace_unlock`), missing dependencies/configs (`wget`, Gitea token path, AdGuard port/config, Moodle/Odoo Ubuntu 24.04 compatibility, WireGuard Easy without IPv6 NAT, n8n permissions/webhook URL and its pinned official GHCR image; Uptime Kuma and Vaultwarden use their official GHCR mirrors; Stirling-PDF uses its official GHCR image and requires login with a generated initial password; Compose app passwords are exported instead of silently becoming empty), and added post-install HTTP availability checks. Beszel deploys its working hub; agents require the real KEY/TOKEN pairing from **Add System**, instead of an unpaired agent restarting forever. Also distinguished running disk-only snapshot revert HTTP 409 messages (`shut it off first`) from external `disk-snapshot` reverts.
- **Deletion protection and expiry**: an instance can be protected against deletion, which also covers bulk and remote deletes. It can also get an expiry date: a notice goes out 24 hours before, then the instance is shut down (powered off after 5 minutes if it does not respond) and cannot start until the date changes. Nothing is deleted. In the UI, the API and `webkvm-cli vms protect|unprotect|expire`.
- **Encrypted backups**: local, NFS/SMB, SFTP and S3 targets can encrypt archives with a passphrase (AES-256-GCM, key derived with scrypt). Restore and verification decrypt on their own, earlier passphrases keep opening old archives, and `webkvm-cli backup decrypt` recovers one without a server. **Without the passphrase the archives cannot be recovered.**
- **Restore single files**: *Browse files* opens a backup of an instance and downloads a file or a folder without restoring it. VM backups need `guestfish` on the server; the disks are read inside its isolated appliance, never mounted by the host. Disks the guest does not mount by itself get their own folder.
- **API tokens with limited scope**: `read`, `metrics`, `power`, `vms` and `backup`. A limited token never reaches consoles, guest commands, disk export, restores, users, tokens or settings, and a route that no scope names is refused. Versions before 0.1.24 refuse these tokens, since they would ignore the limit.
- **Cluster alerts**: node down or back, loss of quorum, fencing, failover, a workload that will not start and DRBD problems reach the notification channels while the Cluster/HA module is on.
- **Audit forwarding to syslog** (`audit.syslog_url`, RFC 5424 over UDP, TCP or TLS): entries kept during an outage of the collector are sent when it is back, and TCP and TLS wait for the collector to confirm them. The Audit page shows the state.
- **Migration CPU preflight**: `POST /api/vms/{id}/migrate/preflight` and the Migrate dialog check guest CPU compatibility before live migration and explain when the VM must be shut down and migrated offline.
- **Backup verification scope**: automatic restore verification now identifies native Incus container backups and records them as `unsupported` with a clear message instead of failing under the privileged-archive path; KVM verification is unchanged.
- **Backup chain integrity and restore isolation**: KVM backups archive the root cached base image of the disk backing chain (standalone disks are no longer duplicated as `_base`), and restore rebases snapshot/base chains with an explicit qcow2 backing format; failed imports and automatic verification remove extracted base/snapshot layers. Restore-as-VM and automatic verification rewrite bridge-attached NICs to the selected network, keeping verification on the isolated `webkvm-verify` bridge.
- **Cross-distro binary and native packages**: the server binary links libvirt with `libvirt_dlopen`, so one amd64 build works on Ubuntu 24.04 (libvirt 10.0), Debian 13, Fedora 44 and Arch without newer symbol-version requirements. Fixed the shared systemd unit for fresh native installs without `/opt/webkvm`, updated Fedora RPM dependency names (`qemu-kvm-core`, `libvirt-daemon-driver-qemu`, `iptables-nft`), shipped the OCF agents/post-install in the tarball, and completed the reference Arch PKGBUILD (post-install, updater, network helper, checksum). Verified standalone installer and `.deb`/`.rpm`/PKGBUILD installs on Ubuntu 24.04, Debian 13, Fedora 44 and Arch, with KVM create/start/stop/delete and bridge wiring.
- **Security and lifecycle hardening**:
  - Reject low-entropy or repeated passwords (e.g. `aaaaaaaaaaaaaaaa`, `1111111111111111`, `passwordpassword`, `1234123412341234`) even at 16+ characters, while keeping varied passphrases valid.
  - Fail closed on `CreateDisk` and `ResizeDomainDisk` quota/pool ACL checks for non-admins on unowned VMs or when owner lookup fails.
  - Set `OwnerID` when creating VMs on remote libvirt nodes; unify `disks`, `delete_disks` and `deleteDisks` aliases for both `true` and `1`.
  - Bound VM start and resume to `60s` without letting one hung start block the others. The error says whether the request reached the hypervisor, a request reported as not sent never runs later, and quotas count starts still in progress.
  - Close consoles, the host terminal and the event stream within seconds when an account is demoted, disabled, revoked or deleted. The UI picks up the new role without a reload.
  - Log a warning if `server.trusted_cidrs` includes a `/0` wildcard CIDR (`0.0.0.0/0`, `::/0`).
  - Sanitize `X-Request-ID` (1–64 printable ASCII chars, no whitespace/control chars), validate snapshot names (`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`), populate `creation_time` in snapshot job results, return HTTP `409` instead of raw `500` when reverting a disk-only snapshot, validate cloud-init snippet `type` (`user-data`, `meta-data`, `network-config`), and `encodeURIComponent(vmId)` in `/console/` URLs.
  - Guard `webkvm-update` against silent downgrades unless `--allow-downgrade` is passed.
  - Refuse a VM on another node that asks for more RAM than the node has, as was already done on the local host.
  - Verify the ZimaOS Incus sysext against its release SHA-256 before activation, hash the root-owned copy to close the copy/install race, and stop `incusd` if its mandatory AppArmor profile cannot load.
  - Make Incus nesting an explicit opt-in for every App Store deployment, generate initial guest passwords with `crypto.getRandomValues`, and install Docker everywhere through its signed APT repository instead of piping a remote shell script into root.
- **Fixes: backups**
  - **Scheduled backups never ran on their own**, in any earlier version: the schedule was saved and *Run now* worked, but nothing happened when its time came. They run now, and one that cannot start is reported. **They will start by themselves after updating: review the time, the free space and the retention of each schedule.**
  - **A slow NAS froze the whole panel** for up to minutes during a backup, a disk move, an upload or an import to NFS or SMB, and one that was switched off froze it until it came back. The panel keeps working now, and a run to a NAS that stops answering ends with an error after a few minutes. NFS targets use the mount option `soft` from the next time they are mounted.
  - **Backups of running VMs mixed blocks from different moments** when the guest kept writing, and failed after 30 seconds when it had the guest agent. QEMU now makes a copy of a single instant next to the disks and the guest is frozen only while it starts. This needs free space where the disks are. Snapshots with memory cannot be copied while the VM runs; the job names those it leaves out. A VM that starts, stops or loses a snapshot while it is being copied is copied again.
  - **Backups of a VM created from a cloud image and with snapshots lacked its own disk**, and so did those of linked clones. Restoring such an archive now warns about the missing layer. **Make a new backup of those VMs after updating.**
  - **Snapshots were lost on restore**, without a word. They come back and can be reverted to, and the job says which ones could not.
  - **Long jobs were cut**: backups, restores, exports, downloads and migrations after 30 minutes, and restores of archives over 100 GiB, or over 500 GiB once extracted.
  - An incremental copy is no longer marked as good when the VM stops halfway, and VMs that are off are copied whole instead of failing the run.
  - **An interrupted run left a truncated archive that was listed as a backup**, and with SFTP or S3 its temporary files stayed on the server for ever. Unfinished archives have another name now and are cleaned up.
  - **Editing the server, folder or password of an NFS or SMB target changed nothing**: the previous share stayed mounted. The new one is mounted now, and if that fails the previous one stays.
  - *Test* on an NFS or SMB target only looked at the local folder. It now mounts the share and writes to it. Testing a saved target no longer asks for its password again.
  - A share that was not mounted was shown as a target without backups, and reconciling it dropped their records. It is mounted again when possible, or reported.
  - Deleting a target during a backup or a restore broke it. It is refused now, and deleting one works even if its server no longer exists.
  - **One instance that failed stopped the whole run.** The others are copied now and the run ends as *with errors*, naming the one that failed; what was copied can be restored.
  - **After deleting an instance chosen in a target, that target copied none of the others.** Deleting it in the panel now takes it out of its targets. If it goes missing in another way, the others are copied and the run ends as *with errors*, saying which one; the target editor shows it so that you can clear it.
  - A schedule created as disabled was saved as enabled.
  - A second target or SMB pool on the same path replaced the first one and unmounted it.
  - A run that had to wait used its target as it was before an edit, and retention used the policy from when the run began.
  - **Restoring as a VM from Proxmox Backup Server failed** unless the new name was the archived one. When a run holds several instances, the dialog now asks which one. Errors include the reason given by its client.
  - **A VM backup made on Ubuntu could not be restored on Debian, Fedora or Arch**, and a UEFI VM of another distribution could not be restored on Fedora.
  - Backups and exports of UEFI VMs keep the firmware settings, such as what to start. They do not have the content of the TPM, and the restore says so: a disk encrypted with BitLocker asks for its recovery key.
- **Fixes: disks and storage**
  - **Starting a VM while its disks were being moved lost what it wrote**, and moving the storage of a VM with snapshots broke them. The start waits its turn with an error, and a VM with snapshots is not moved.
  - Some VMs never started again after moving their disks: their definition still pointed to the earlier files.
  - **Unmounting a disk in use answered OK, and wiping it then erased it with its VMs running.** Unmounting, wiping, formatting and creating RAID, LVM or ZFS on a disk that anything uses is refused, naming the VMs. *Unmount* also did nothing on an idle disk.
  - **Deleting a pool that filled a disk unmounted the whole disk**, and a pool whose folder was gone could not be deleted.
  - **Uploads that took over 60 seconds were cut** since v0.1.19.
  - **Exporting a VM created from a cloud image, or with snapshots, downloaded an archive without its system**, and disks on block devices were left out without a word. The disk now goes in whole, and an export that fails is no longer taken for a complete download.
  - An imported disk that depends on an image outside its archive is refused. It could read the disk of another VM in the same pool.
  - Disks without SMART data, such as virtual ones, were reported as failing; a failing disk sent two notices.
- **Fixes: storage on other machines (NFS, SMB, iSCSI)**
  - **With the server of a pool or of a backup target switched off, the panel froze and WebKVM did not start again.** Now the lists answer within seconds and mark what is not available, and what needs that storage is refused saying why. If the host starts with the server of an NFS pool switched off, libvirt answers within seconds, not after 3 minutes; if the server is on another network that drops the packets, it still waits. The VMs that could not start do so when the server is back, also if that is right away.
  - Forcing off a VM whose NAS did not answer left libvirt waiting for it, and no VM could be managed. Stopping, suspending or deleting that VM is now refused saying why, and the usage guide tells how to do it if the NAS is not coming back.
  - Changing the password of an iSCSI pool made it stop starting with the host.
  - Pools come back by themselves when their server does, with a notice for both. The VMs that start with the host and could not because of it start then.
  - The share of a backup target no longer delays the start of the host.
  - **VMs on an SMB pool without a password never started**: only root could write to it. Existing pools change the next time that they start.
  - Changing the user or the password of an SMB pool always failed. If the share does not accept the new ones, the previous ones stay.
  - iSCSI pools could be created but not used. Their disks can be listed, attached and used for a new VM. They are created and deleted on their server; snapshots, clones and backups of these disks are not supported, and say so.
  - A pool whose server no longer exists can be deleted. Deleting a VM with its disks is refused while their storage is away, instead of leaving the disks behind.
  - Two pools on the same folder or share are refused with a clear message.
- **The installer makes no network on its own, and asks more**: networks only with `--network=`, `NETWORK_MODE` or its menu, where *none* is the default. The `.deb` and `.rpm` packages make none either, not even the one of Incus. The installer also leaves stopped the network `default` (`virbr0`) that comes with libvirt, unless it was there before. It asks for the port, HTTPS, the first password, containers and networks, shows what it is going to do and waits for a yes; `--yes` installs without questions. The whole output stays in `/var/log/webkvm-install.log`. The wizard for new instances says so when there is no network yet.
- **OpenMediaVault**: the installer and the panel see it and never make `vmbr0` or `br0` on its cards, even when asked. They use the bridge that is there, or give the steps for its web.
- **Fixes: networks**
  - **Making `vmbr0` could leave the host without network, or without its other cards.** With netplan, the file that also had other cards was set aside. On Debian with `/etc/network/interfaces`, the card had a second address after a restart. With systemd-networkd and one file for all the cards, the card did not join the bridge. On cloud images with NetworkManager (Fedora), the card had another name after a restart and the bridge lost it. Now other cards, extra addresses, routes, DNS search domains and the hardware address stay, the card is found by its address, and everything goes back to how it was if the router does not answer. A WiFi card is refused. `setup-network.sh --bridge` needs `--apply`; `--direct-bridge` and `setup-bridge.sh` are gone.
  - The guests of `vmbr1` and other private networks got no address on hosts with SELinux, and no way out on hosts with Docker, ufw or firewalld.
  - **Networks made in the panel were lost when the host restarted**, and *Start on boot* did nothing. They come back now, before the VMs start. **Those already lost have to be created again.** A card is found again even if its name changes. A direct network that took the address of the host does not come back by itself: start it from the panel, or set the bridge up in the network configuration of the host.
  - **A direct network on the only network card left the host without Internet**, because its default route was lost.
  - **The firewall could close the panel and SSH to the local network** when it was applied while the host had no address for a moment. It now follows the changes of address.
  - Starting a VM or changing the firewall removed the blocks of the SSH jail.
  - VMs that start with the host stayed off if they used a network that appears later, such as the ones of Incus or Docker.
  - A VLAN tag on a network that ignores them is refused; the VM looked isolated and was not.
  - Adding a network card to a container took a minute on networks without DHCP.
  - The internal bridges of libvirt, Incus and Docker, such as `virbr0`, were listed as networks to choose.
  - On a host without networks, the form first offers a private network with a way out, which works with any card.
- **Fixes: installation**
  - **On Fedora, and others with one libvirt daemon per driver, each restart of WebKVM swapped the libvirt daemons**, also with VMs running, because the package turned on two models that exclude each other. It uses the one of the distribution. If you installed on Arch with the script, run the installer again after updating.
  - On a machine that had just been created, the installer failed because the updates of the system were still running. It waits for them.
  - Installing again keeps the certificate, both the one made by WebKVM and your own.
  - The `.deb` and `.rpm` packages turn containers on if Incus is installed, as the installer already did.
  - On Fedora and Arch the VMs were suspended or cut off when the host was turned off. They are asked to shut down now, if you had not configured `libvirt-guests` yourself.
  - **`apt purge webkvm` and `uninstall.sh` with `PURGE_DATA=1` deleted the files of a NAS mounted inside `/opt/webkvm`.** Nothing is deleted now while something is mounted there. In addition, `apt purge` deleted the disks of the VMs and the local backups without a warning; it now deletes only the settings, users, keys and logs.
  - On Fedora, a new installation with `dnf` left Incus without a storage pool, because it was set up before Incus was installed. If that is your case, create a pool for containers in Storage.
  - `uninstall.sh` with `PURGE_NETWORKS=1` removed any bridge called `br0`, also one that WebKVM had not made. It now removes the networks of WebKVM and their firewall rules, and never the bridge with the address of the host.
  - Docker: network shares of pools and backup targets mounted on the host are visible in the container (`rslave`). Take the new `docker-compose.yml`.
- **Fixes: virtual machines**
  - **A clone of a UEFI VM used the firmware settings of its source**, in the same file: they could not run at the same time, and deleting one left the other without them. The clones that already exist get their own the next time that they start.
  - **Changing the firmware or Secure Boot of a VM answered OK and changed nothing.** It works now, with the VM off. Secure Boot also checks what starts, because it has the keys of Microsoft (not on Arch, whose firmware comes without them). **VMs that already had it on have no keys: turn it off and on again.**
  - **Running a VM damaged its linked clones.** It cannot be started while they exist, and a VM that starts with the host or with the cluster cannot be the source of one. **After updating, look for linked clones of VMs that you use, and make full clones of them before deleting them.**
  - **Automatic snapshots were never removed**, whatever the number to keep: any snapshot with newer ones was refused. It can now be deleted and the newer ones stay, unless a linked clone or another branch depends on it. **After updating, the next automatic snapshot removes the surplus.**
  - **After going back to a snapshot, it could not be deleted while another VM had the same ISO in its drive.** The revert leaves the CD drives as they were. VMs where this had happened are fixed when you delete the snapshot.
  - Deleting a snapshot made with the VM on, over one made with it off, failed with an internal error of libvirt. The message now says which one to delete first.
  - A VM whose QEMU stops answering (frozen, or its storage gone) no longer blocks the instance list nor the metrics of the others.
  - Listing instances locked their disks for a moment, and a VM started right then failed with `Failed to get "write" lock`.
  - The uptime of a VM (page and `webkvm_vm_uptime_seconds`) was the CPU time it had used. It is now the time since it was started; VMs on another node show none.
  - Creating or cloning a container failed when its image took over 90 seconds.
  - Deleting a group that owns volumes, or giving it the name of another one, is refused instead of leaving disks without an owner.
  - The same ISO can be used by several VMs, and a CD can be ejected on a VM of another node.
  - Cancelling a migration no longer leaves the job waiting, and forcing off a VM that is starting ends the start with a clear message.
  - Several actions on something that does not exist, is repeated or is in another state answered with an internal error; they now say what happens (404, 409 or 400).
  - Batch clone ignored the option to start the clones, and it no longer makes linked clones unless asked.
  - Deleting a group wiped the owner, tags and template flag of its instances.
  - The RAM limit of the host also applies when editing a VM, and the installer accepts machines sold as 2 GB.
  - The API refuses to clone a running VM at once, instead of taking the job and failing later.
- **Fixes: migration between nodes**
  - **A migration that copies the disks overwrote a disk of the destination with the same path**, even one of another VM. It is now refused, naming it.
  - **A VM made from a cloud image on shared storage did not start on the other node**, because its disk depended on an image that only the first one had. Migrating it copies that part into the disk. New disks on a NAS are complete from the start.
  - If the destination does not have the network of the VM, you are told before it starts. A VM that was off moved all the same and then did not start.
  - The cloud-init CD, and with the VM off also its UEFI settings and TPM, go with it. They stayed on the first node.
  - A migration that copies the disks deletes the ones of the source at the end, unless another VM uses them. A migration that fails leaves nothing on the destination.
  - Migrating as shared a disk that is not gives a clear message.
- **Fixes: cluster and HA**
  - **HA could not be turned on for a VM whose DRBD volume was on fewer nodes than the cluster**, the usual case with three nodes and two copies. Only the nodes with a copy are used now.
  - **Removing a node did not see that it held the other DRBD copy** with the version that comes with Debian and Ubuntu (8.4). It is refused if fewer than two would be left. The notices and the repair commands also work with that version.
  - The agents that Pacemaker uses came only with the packages. WebKVM now always installs them, and the [HA guide](docs/runbooks/HA-CLUSTER.md) explains how to put the panel in HA.
  - A node whose address had changed could not join again, and nothing said why. The wizard warns about addresses given by the router.
  - A healthy cluster could be shown as degraded after lowering the copies of a resource.
  - The reason why a VM cannot have HA now names the CD and the base image that are on one node only.
- **Fixes: interface**
  - **Dialogs lost what you had chosen or typed when the page refreshed**, every few seconds: create from template, import, move and migrate. In *Initialize disk*, the chosen disk could go back to the first of the list. The error of a failed migration was wiped too.
  - Choosing a disk that already has data in *Initialize disk* proposes to mount it, not to format it.
  - With the panel in HA, the migration dialog offered the node itself as the destination.
- **Fixes: cloud-init and first boot** (tested with 16 images of 9 distributions, with DHCP and with a fixed address)
  - **The fixed address chosen when creating a VM was not applied** on images that do not call their card `eth0`. It is now matched by MAC.
  - **Debian 12 VMs did not read their configuration**: no user, password or name. Their kernel has no driver for the SATA drive that held it. It is now on a `virtio-scsi` one, which can also be added to a running VM.
  - Debian 12 and Arch waited two minutes for the network on every boot. On Fedora, two network managers got in the way of each other and the packages of the first boot failed to install.
  - **A clone running at the same time as its source got the same IP address.** The networks of WebKVM now tell each machine apart by its MAC, the existing ones too, and new VMs do the same on other networks if they use netplan (Ubuntu, and Debian 12 or later).
  - **Applying cloud-init again to change the password did not change it**, and removed the fixed address. It now changes in a few seconds, also on a running VM, and the network stays as it is unless you ask for another one. A new network applies when the VM restarts.
  - **Of several snippets, only the last one was applied**, and part of what WebKVM adds was lost. With YAML of your own all of them were ignored, and containers got none. They now add up, and what you write has priority.
  - Your own YAML can really use `{{ .VM.User }}` and `{{ .VM.Hostname }}`, and a document that cannot be read is refused before creating anything.
  - **Rocky Linux 8 and AlmaLinux 8 could not be deployed**: the download was refused once finished, because of an old size in the catalog.
  - Built-in snippets: *Linux Security Hardened* really closes password access, the ones for WireGuard, QEMU Guest Agent and Beszel no longer fail (the Beszel one leaves its installer ready, because it needs the key of your hub) and the Docker one also works on Debian.
  - **The password of a container without a user was lost**: the panel showed a user `ubuntu` that did not exist. It is now the one of `root`, and the panel says so.
  - Alpine had no DNS with a fixed address, in VMs and containers, and its user could not log in because `bash` and `sudo` were missing.
  - On openSUSE, `sudo` asked for the password of `root`, which nobody knows.
  - SSH accepts the password on images that only took a key.
  - Starting a VM while it was still being created left it without its configuration. It is now refused, with a message.
- **Fixes: command line**
  - These commands never worked: `vms clone`, `vms snapshot create`, `vms autostart`, `networks create`, `settings set`, `host disks probe --deep`, and `backup targets`, `jobs`, `schedules` and `run` with the name of a target.
  - `tokens create` did not show the new token and `tokens list` printed an empty table.
  - New: `storage download-iso`, and `vms create --image` to start from an image already in a pool.
- **Other fixes**
  - The web interface gives up on a request the server never answers, instead of waiting for ever, and no longer reports as failed the tasks that take over 10 minutes.
  - **Notification channels were forgotten on every restart**: the settings are now kept in `notify-config.json` (0600). Configure the channels once more after updating.
  - The SSH jail counted reading a host key (`ssh-keyscan`, monitoring, another WebKVM adding the node) as an attack and blocked that machine for an hour. Failed logins still count.
  - SFTP targets accept a `known_hosts` line, and ask the server for the type of key that was pinned: `ssh-ed25519 SHA256:…` failed against servers that also have an ECDSA key.
  - Forming a cluster on new Debian and Ubuntu nodes failed with `cluster_exists` because installing Pacemaker leaves an empty cluster behind. The installer and the wizard now set it aside.
  - With a node that was off, the Nodes page took 6 seconds each time, and the instance list 3 seconds about once a minute. Nobody waits any longer for a node that is known to be down; it is checked in the background.
  - Networks that were stopped appeared as active, and DHCP addresses that never expire showed a date in year 1.
  - Three tabs of Settings and several task titles were not translated.
  - A request with an ignored body and `Connection: close` could lose its answer.
- **Reproducible release artifacts**: timestamps come from the tagged commit, and each release ships an Arch `PKGBUILD` with the checksum of its own tarball. The copy in the repository holds a placeholder that `makepkg` rejects.
- **Security CI**: `govulncheck` runs in CI and in a weekly Security workflow; Go 1.26.12 and the updated `golang.org/x/*` modules are covered.
- **Security baseline**: includes the v0.1.23-fix01 toolchain/dependency refresh (Go 1.26.12, `golang.org/x/net` 0.64.0, Vite 6.4.6).
- **Verification and limits**: validated with Go short tests, race tests in CI, frontend unit + DOM tests, lint, Prettier, i18n symmetry, build and `govulncheck`; lab validation covered real KVM backup and cross-host restore with a cached base image plus isolated restore verification. It also covered a real three-node Pacemaker cluster (SBD, DRBD), encrypted backups over SFTP and S3, backup and restore with Proxmox Backup Server, schedules for backups, snapshots, power and host updates fired by their own timetable, syslog over UDP, TCP and TLS, nodes with mixed versions, update and rollback with existing data, and the web interface in a browser. The Update button can only be tested once the release is published.

## [0.1.23-fix01] — 2026-12-18

- **Security refresh**: rebuild with Go 1.26.12 and updated `golang.org/x/*` modules (`x/net` 0.64.0, `x/crypto` 0.60.0, `x/sys` 0.50.0, `x/term` 0.48.0, `x/text` 0.44.0). Fixes the fixable HIGH findings that blocked the Docker Publish gate: `CVE-2026-97044`, `CVE-2026-97047`, `CVE-2026-97048`, `CVE-2026-97049` and `CVE-2026-97053` in Go stdlib 1.26.11 and `golang.org/x/net` 0.62.0.
- **Frontend dependency**: bump Vite 6.4.5 → 6.4.6 for `CVE-2026-140097` / `GHSA-p4f5-76q4-ffq7` (critical RCE in the development server when exposed to the network).
- **Toolchain**: CI, Release, Docker Publish and the Dockerfile now use Go 1.26.12. No API, UI, storage or HA behaviour changes.

## [0.1.23] — 2026-12-15

**Mixed-version clusters.** Upgrade every node in the same maintenance window. Avoid normal operation with mixed versions. WebKVM 0.1.22 returns HTTP 405 for `POST /api/users/sync`, which also prevents team changes from being sent in that cycle. Apply urgent revocations manually on every older node or restrict access until all nodes are updated. Verify users and teams on each node before reopening access.

### Migration and backup recovery

- Install GNU tar, zstd and qemu-img on the host. Live KVM migration requires compatible CPUs, shared storage visible at the same paths and SSH access to the participating nodes. Testing in this validation round used a single physical host. Migration between different physical CPU generations remains unverified for this candidate.
- Install and start qemu-guest-agent inside the guest and enable its channel for filesystem freezing. If freezing fails, the backup can continue without quiescing. Freezing alone does not ensure database transaction consistency. Use application-specific backup procedures.
- A failed thaw raises a local critical warning in Backups. Check guest-fsfreeze-status immediately. Only local reporting was verified. External delivery and automatic verification of privileged containers remain untested.
- Migration conflicts can identify a stopped definition alongside a running guest. Check both nodes before retrying. WebKVM preserves both definitions. Free-space checks estimate requirements without reserving space.

### Other changes

- **Cluster move page**: new admin-only `#/cluster-move` view with one compact status bar, per-node KVM/Incus availability, shared `netfs` pool detection, batch move of local KVM disks to the shared pool (backing files are flattened before publishing) and per-VM migration with destination selection.
- **KVM migration from VM Detail**: new Migrate VM dialog with shared-storage detection, live/offline handling, 3D-acceleration warning and guard against offline migration of a running VM; the UI navigates to the VM on its destination node. Remote VMs in MultiView use the remote VNC console with node-bound tickets and pop-out support.
- **Incus move improvements**: move dialog detects shared root pools, enables live migration only for supported shared-pool VMs, and offers optional stop → move → start for running instances.
- **Actionable errors**: specific migration, Incus cluster and VM start error codes (video 3D/SPICE, CPU, machine type, firmware/TPM, bridges, storage/ISO paths, permissions/lock, cache, space, RAM, passthrough, SELinux/AppArmor, SSH/transport, busy, transfer interrupted) translated in `en`/`es`/`ca`, instead of raw libvirt/QEMU text.
- **Cluster-wide user accounts**: account changes replicate across enabled libvirt nodes over the managed cluster SSH channel, with Lamport revisions plus node tie-breaker, persistent tombstones in a separate `users-tombstones.json` (rollback-safe for older binaries), bidirectional merge after downtime, immediate and periodic sync, and protection against leaving no active admin. Legacy diverging accounts are kept as conflicts and can be resolved explicitly with `webkvm-cli users promote <user...>`; APIs `POST /api/users/sync`, `/sync/now`, `/sync/promote` and CLI `users export|import|sync-state|apply|sync|promote` are available. WebAuthn passkeys, OIDC subject, avatar and last-login time stay node-local.
- **Cluster-wide teams**: teams and their member lists replicate across nodes with the same Lamport revision, tombstone and offline-merge rules as users (separate `teams-tombstones.json`), so group-based access and legacy retired names stay consistent on every node.
- **VM migration ownership**: migrating a VM carries its owner account to the destination without overwriting existing local accounts, and the destination re-registers disk ownership from VM metadata after the move. Shared-pool volume listings refresh libvirt's cache, and a periodic ownership rescan reconciles files created or deleted by another node after remote migrations and deletes.
- **Migration safety**: live migration now checks guest CPU compatibility against the destination host before starting QEMU and returns `migration_dest_cpu_incompatible` instead of a misleading transfer error; host-model CPU mismatches map to the same code. Offline migration of a running VM is rejected with `migration_offline_running` (translated in `en`/`es`/`ca`) so it cannot leave two copies of the same domain.
- **Cluster sync resilience**: the user/team replication loop recovers from panics without taking the server down, and team tombstone files keep retired names hidden even when `teams.json` has no record of them.
- **Updater**: `update.sh` now installs the matching `webkvm-cli` release asset (with backup and rollback) alongside the server, and source mode rebuilds both binaries.
- **UI presets**: OS preset picker offers Linux, Windows 11, FreeBSD and legacy Windows profiles again.
- **Documentation**: new cluster migration guide (`docs/CLUSTER-MIGRATION.md` / `.es.md`) covering shared storage, node migration, cluster user directory and conflict resolution.

## [0.1.22] — 2026-12-13

- The VM inventory now offers direct console access and collapsible fleet charts. Network cards, console columns, settings and storage navigation adapt to smaller screens.
- Cloud-init now assigns distinct IDs to snippets created at the same clock tick. Explicit duplicate IDs are still rejected.
- ISO downloads support pause, resume, and cancel (`POST /api/storage/jobs/{id}/pause|resume|cancel`) with live speed, size, and ETA in the UI, and the task drawer filters persisted history by tab (`Running`, `Completed`, `Errors`).
- Audit log entries are chained with SHA-256 (`seq`, `prev`, `hash`) plus a periodic `audit.log.seal` and a `GET /api/audit/verify` integrity check in the UI.
- Host terminal PTY attaches a controlling terminal (`Setctty` via `pty.StartWithSize`) so `/bin/login` and interactive shells stay connected after authentication.
- Incus containers now support automatic force-stop before deletion (`DeleteDomain`), password reset via `chpasswd` (`SetUserPassword`, defaulting to `root` when no `ci_user` is set), guest telemetry and command execution (`GetGuestInfo` / `GuestExec`), and the Clone / Batch Clone dialogs in VM Detail.
- Graceful shutdown in VM Detail offers an immediate force-off confirmation if the guest OS does not confirm shutdown within the timeout, and the noVNC console attempts direct clipboard writes (`navigator.clipboard.writeText`) with automatic fallback to the Copy banner when blocked by the browser.
- Runtime memory footprint tuned in `cmd/server` (`SetGCPercent(40)`, `SetMemoryLimit(48 MiB)` when unset, and `FreeOSMemory()` after startup).
- UI polish across `VmOverviewCard`, `BulkActionBar` (removed bulk autostart/snapshot), `AppStore`, `Settings`/`SettingsTab`, `Media`, `MultiView`, `InitDiskDialog`, `AuditLog`, `ImageHub`, `Users`, the `/console/{id}` viewer (`noVNC`/`spice-html5`), and unified panel-config backup (`/opt/webkvm`) under the Backup page.

## [0.1.21] — 2026-12-11

- Restoring (and therefore verifying) an archive whose disk keeps a backing file outside the pool is refused by the import guard with `backing chain leaves the pool`; flatten the disk or keep its base inside the pool.
- Backup schedules can verify themselves: `verify: true` (or `PUT {verify:true}`) makes every successful scheduled run restore and boot its VMs automatically, and `POST /api/backup/schedules/{id}/run` runs one schedule on demand with the same effects as a cron tick. Verified live: a scheduled backup at 17:33 produced its restore-verification record seconds later and the throwaway domain was removed.
- A backup can now be verified by restoring it: `POST /api/backup/targets/{id}/verify-restore` restores the newest successful archive of a VM as a throwaway domain on an isolated network, boots it, waits for the guest agent and removes it, recording `passed`, `partial` (domain stayed up but the agent never answered) or `failed` with the reason. Results are listed at `GET /api/backup/verify-results`. Scheduling and the panel badge are not wired yet. A `passed` result requires `qemu-guest-agent` running in the guest; without it the verification stays `partial` and is never presented as correct.
- Cluster formation on Debian 13 and Ubuntu 26.04 no longer needs manual steps: the distro's placeholder `corosync.conf` and the empty CIB left by the package install are ignored by the cluster-state probe, the placeholder is moved aside (keeping a `.webkvm-backup` copy) when the operator authenticates the hosts, and a node whose pcsd has not written `known-hosts` yet (pcs 0.12) bootstraps its own entry instead of failing with `pcsd_local_unavailable`.
- Cluster member addresses are exempted from the SSH jail and unbanned when the cluster is formed, so a few failed SSH logins between nodes can no longer cut corosync and drop the quorum.
- The cluster plan can fix the cloud-init `127.0.1.1` hostname mapping from the API (`POST /api/modules/ha/cluster/hosts-fix`, reversible), which used to block formation with `self_resolution` and no way to repair it.

## [0.1.20] — 2026-12-11

- Backups to an NFS or SMB target now verify that the configured path really is that mount before writing a byte, so an unmounted share fails the job with the mount instruction instead of filling the system disk and reporting success.
- Backup uploads keep a per-run inventory of the files they wrote: a failed SFTP or S3 upload removes its partial objects and leaves the job failed, and a restore refuses to run when any file of that run is missing instead of restoring fewer VMs and reporting success.
- Incremental backups refuse to start when the selection contains containers, which incremental mode cannot capture, instead of producing a config-only archive with a successful status.
- A backup that skips a disk (absent from the domain, or over the size limit) now records the VM, disk and reason in the job, and the restore rejects that incomplete archive.
- 3D acceleration (egl-headless/virgl) now fails with an actionable message when the host cannot load `libEGL.so.1`, instead of accepting the VM and leaving one that dies with "Couldn't open libEGL.so.1"; the standalone installer, `.deb` and `.rpm` ship the graphics libraries (`libegl1` / `libglvnd-egl`) so it works out of the box.
- The System status update card retries the release check a couple of times, so a slow first lookup against the GitHub API no longer leaves "Could not check for updates" on screen until Refresh is pressed.

## [0.1.17-fix01] — 2026-12-07

- Prevent missing `/etc/webkvm` or libvirt directories from blocking service startup, and recreate the configuration directory before standalone updates.

## [0.1.19] — 2026-12-11

- "Backup now" on a KVM VM now resolves the VM's canonical ID before the run, so it actually backs up the machine instead of finishing successfully with only the config archive; the per-VM backup history matches by the same ID.
- Deleting a VM with its disks now removes the whole qcow2 backing chain, including the base left behind by an external snapshot, while keeping shared or foreign bases untouched.
- Deleting a snapshot that still has newer snapshots now fails with 409 instead of deleting the whole chain, and scheduled snapshot retention no longer cascades through it; deleting a VM also removes its snapshot overlay volumes.
- A failed restore no longer leaves extracted disks behind, a failed backup run can no longer displace good restore points in retention, and a panicking job is marked failed instead of staying `running` forever; scheduled backup runs can no longer take the server down.
- Proxmox Backup Server becomes a backup target (`pbs`): repository, namespace, fingerprint and optional encryption, driven by `proxmox-backup-client` for upload, listing, restore and per-snapshot removal (`snapshot forget`), never a group prune. Verification is performed by the PBS server and incremental mode is rejected.
- Restoring from PBS now maps the snapshot name the listing exposes (`webkvm-pbs-<run>.pxar`) back to its run; picking it used to fail with "PBS restore file not found" after downloading the whole snapshot.
- Restoring a container archive no longer fails the safety check on the symlinks a real root filesystem contains (`/etc/alternatives`, `/etc/ssl/certs`): absolute symlinks and relative ones that stay inside are accepted, while members written through an absolute symlink, absolute hardlink targets and paths that escape the extraction directory are still rejected.
- Importing a container backup exported with the default `.tar.zst` format works again: the zstd wrapper is expanded before the Incus restore, which only accepts gzip.
- Importing a container backup whose name is already taken now answers 409 with a clear message instead of a 500 from the restore step, and an explicit `name` is checked before the backend is touched.
- API tokens now require the operator role: a viewer can no longer mint a long-lived credential from the web session.
- A failed web login no longer bans the source IP host-wide: the web jail drops only the panel port, so five bad passwords behind a shared NAT no longer take SSH and the rest of the management plane down for 15 minutes. SSH bans keep the blanket drop.
- Exporting a container to Proxmox writes `limits.memory` in the MB number `pct.conf` expects (`512MiB` no longer becomes `512MIB`, which Proxmox and the importer reject), so a WebKVM export can be imported back.
- Close the security review backlog: logins now require a JSON body and a trusted origin, pending MFA is bound to the session epoch and one-time codes are only consumed after a durable write, passkey sign counters are persisted, session revocation is fsynced and logout/refresh fail instead of acknowledging a non-durable revoke, and refresh is rate-limited. Console tickets are bound to the resolved node and VM (clipboard included), guest execution and metrics history authorize the canonical workload, and VM updates resolve the backend once.
- Harden storage and quotas end to end: disk and ISO moves, uploads, attachments and replacements prove volume ownership and exact identity; shared ISOs only attach as read-only optical media; uploaded disks are owner-only; detached volumes count toward quotas; imports reserve quota before publishing ownership and roll back only the files they created; backups verify host keys over SFTP, preserve raw bytes and bounded archive writes, and retention ignores unknown scopes.
- Bound request handling: non-upload bodies are capped at 1 MiB with a 60 s read timeout while bulk uploads extend the deadline per read, cloud-init templates use single-pass placeholder substitution capped at 1 MiB and 32 snippet references, audit listing tolerates records above 1 MiB, and appliance disks are staged and published atomically with ownership recorded before attach. The CLI verifies TLS by default, refuses HTTPS-to-HTTP downgrades and scopes cached sessions to the server origin.
- Deliberate deviation from the upstream patch set: KVM clone quota is charged to the caller, not the source VM owner, so a user without quota cannot clone a shared VM and spend someone else's allowance. The obsolete filename-sweep test was dropped with the exact-volume cleanup it covered.

- Add migration from Proxmox VE in its own admin-only **Migración** section: a QEMU VM or an LXC container is pulled over SSH and enters the same hardened import path as a restore. The node wizard walks through four steps and three ways to connect (root password, an existing token, or preparing the node by hand with the exact `pveum` commands and the cluster key), then lists what it created: role, user, token, authorised key and pinned fingerprints. *Disconnect* removes all of it, including the key in the node's `authorized_keys`. Every connected node stays in the list with its own test and disconnect.
- Check before migrating: each guest gets a preflight of space, node tools, pool, name and network, and Import stays disabled while a line fails. Several guests can be ticked and are imported one at a time; a failure does not stop the rest and can be retried. A report separates what was created, what was not migrated (snapshots, EFI variables, TPM) and the failures.
- Browse the Proxmox node's folders from the migration wizard and the export card: the picker walks subfolders over the pinned SSH connection, shows free space, and stays read-only. Paths are validated server-side (absolute, no `..`, no control characters, `/proc`, `/sys` and `/dev` denied), the listing is capped at 500 entries and every call times out after 5 seconds.
- Export an Incus container to a Proxmox node in the opposite direction: the card picks a saved node, a container, a destination folder and an optional VMID; the server asks the node for a free VMID, converts the export to a `vzdump` archive, checks free space, uploads it over SFTP, verifies the remote size and removes every temporary on failure. The source container is never stopped or started, and KVM guests stay disabled because Proxmox needs VMA, which is not implemented.
- Snapshots are now listed by name in the inventory and the preflight, and the import report says plainly that they do not travel: neither `vzdump` nor an Incus backup carries them.
- Rename the import checkbox to "Start on node reboot", because it only sets `boot.autostart` and does not start the copy.
- Let the operator choose the node's temporary directory instead of assuming `/var/tmp`, for nodes with a small root filesystem; the preflight checks free space there.
- Find Proxmox nodes on the server's local network from the page or with `webkvm-cli pve discover`; `webkvm-cli pve preflight` runs the same checks and exits 1 when one fails.
- Container (Incus) directory pools now measure their own directory, so their card shows pool contents and availability like the KVM and ISO pools instead of "usage not reported". The walk is bounded and cached, and a pool it cannot finish is still reported as unknown rather than with a partial number.
- Show the local folder picker when creating a container (Incus) storage pool as a directory, as the KVM, ISO and backup pools already do.
- Raise form field borders to 3:1 in all three themes, make the mobile drawer keyboard accessible (`aria-expanded`, Escape, focus kept inside), keep heading levels in order, and let page descriptions and wizard steps wrap instead of being cut.
- Lift functional 10px text to 11px, set the sidebar group labels in sentence case, animate named properties instead of `transition-all`, hide decorative icons from screen readers, flatten nested cards, and remove the unused gradient data.
- Require a running Incus container to be stopped before deletion, and explain when a KVM vCPU change needs a shutdown and start.
- Fix alert and CPU flag count text, and give the MultiView toolbar localized titles plus accessible names and pressed states for its icon and toggle controls.
- Remove local metric history and rollups when an instance is deleted.

- Close four ways past a role: the migration `mode` is now a fixed choice instead of a shell fragment, a volume's team membership comes from the teams store (a removed team no longer grants access), `UpdateDisk` proves disk ownership the way `CreateDisk` does, and concurrent Proxmox source saves keep every node (locked write plus a unique temporary file).
- Apply disk quotas to copies and cross-pool moves, charge a clone to the user who asks for it, and move the volume-owner records with the disks when a VM changes pool.
- Fix a panic on a malformed node fingerprint, bracket a non-default SSH port in `known_hosts`, support IPv6 node hosts, save the SSH key path of an adopted node, and stop a preflight from reporting OK when a check could not run.
- Import a guest under the name the archive reports when no name is given, validate the name and the pool purpose before `vzdump` runs, and give a default path only to dir-backed container pools.
- Report a container pool whose directory is missing as "usage not reported" instead of a confident 0 B.
- Keep the accent bright on the dark themes so accent text stays legible, while filled buttons use a darkened shade that passes AA; every filled chip, tab and button that still painted white text on the bright accent was moved to that shade. A token test now fails if a theme drops below 4.5:1 or a component puts white text on the accent again. Also restore one 3:1 focus outline, make the off switch visible, restore the primary button's hover, and turn the storage tab strip into real tabs.
- Keep the migration wizard's primary action visible at 390 px, stop repeating the first-run buttons on an empty VM list, fit the storage pools in one row with free space shown, and align System status with its stat cards.
- Stop the ISO download polling from spinning forever, show volume-listing errors instead of an empty pool, block a second password submit, and show dates instead of file prefixes in the last backups.
- Let the import dialogs choose the copy's network: keep the container's address, switch the first NIC to DHCP, or set a new static IP (written inside `/etc/network/interfaces`). A warning is added when that IP already answers on the LAN (ARP, ICMP or TCP), and the copy gets a new MAC unless you tick *keep MAC*. This also fixes the Incus update that silently failed with "Volatile idmap keys can't be deleted", which had been preventing the chosen network and autostart from applying.
- Keep a migrated LXC container's network: the vzdump importer now reads `net0…netN` and creates the matching NIC (interface name, MAC, bridge with `vmbr0 → br0`), plus `unprivileged`, `nesting` and `onboot`. The address stays in the container's own `/etc/network/interfaces`, because Incus rejects a static IP on an unmanaged bridge. Exporting back to Proxmox writes `net0` again, so the round trip no longer loses the NIC.
- Harden local accounts: passwords need 12 characters (16+ needs no mix), bcrypt moves to cost 12 with a transparent rehash on the next login, backup codes are stored only as bcrypt hashes and migrated when an older file is loaded, and missing or disabled accounts no longer answer faster than real ones.
- Show a fingerprint command the node actually accepts: `ssh-keygen` takes one `-f` per run, so the manual step now loops over every host key instead of failing with "Too many arguments".
- Make the narrow layouts hold: long bond labels wrap instead of running past the edge, the per-interface actions and node cards get room before splitting in two, and the storage tab strip fits at 1440 px and scrolls only below that.

## [0.1.18-fix01] — 2026-12-07

- An Incus dir pool no longer shows the host filesystem's used space as its own. The pool card and the LXC tab say "usage not reported" and the metrics skip the pool, while the capacity stays; a real usage needs a filesystem walk and is not claimed here.
- A running libvirt pool that points to a directory belonging to another instance is no longer redefined at this server's data directory. The conflict is logged and the pool is left serving its owner; a stopped or orphaned pool is still recreated.
- Creating a storage pool that fails now logs the pool name, type, purpose, path and cause, so a 500 leaves a server-side trail.

## [0.1.18] — 2026-12-07

- Deleting a team now retires its name: access it used to grant through the legacy group list stays revoked, and a restart does not recreate the team. Creating a team with that name again clears the retirement.
- Deleting a VM with its disks keeps the ownership record of every disk the sweep has to preserve (locked, in use, or the base of a linked clone), so it stays with its owner and keeps counting against the quota.
- Resizing a volume records its new size, so a grown standalone volume is billed against the quota with its real capacity.
- VM creation holds its disk reservation on both paths, new disk and existing disk, so two concurrent creations cannot overrun the quota; the reservation lasts 30 minutes instead of 5.
- The mutating-route test fails when a route group is assigned to a variable it cannot follow, and the live device detach waits on a deadline instead of a fixed sleep.
- On touch screens every button, link, field and switch meets the 44 px target, badges are no smaller than 10 px, and a truncated label carries its full text in a tooltip. The storage tab strip keeps its width and fades the edge that still has tabs.
- VM creation checks existing disks against global and pool quotas, and disk inspection uses the validated canonical path.
- Storage volumes now carry an owner. Resizing, moving, attaching an existing disk and a VM's disk sweep require the volume to belong to the caller or to one of their groups; a sweep keeps and reports volumes owned by somebody else. Volumes with no recorded owner (created outside WebKVM, or not attributable during migration) stay admin-only.
- The role used for authorization is re-read from the user record on every request: demoting an administrator, deactivating an account or deleting it takes effect on the next request instead of waiting for the session token to expire. Console tickets resolve the role the same way.
- Pool visibility fails closed when the user store or the user record is missing, and the server refuses to start without a user store.
- A regression test fails when a mutating API route is registered without a role or capability guard.
- Uploaded standalone disks count against disk quota from then on, so repeated uploads can no longer accumulate outside the quota; powering on an existing VM is not blocked by them.
- Disk quota is reserved for the duration of a VM creation, so two concurrent creations can no longer both pass the check against the same usage and overrun the quota.
- The quota report exposes a read-only `unassigned` bucket: instances and disks that belong to no account (VMs with no recorded owner), so an administrator can see capacity sitting outside every quota.
- Groups are now first-class teams with membership managed by administrators (`/api/teams`). Existing free-form group lists are migrated on the first start. A name that exists as a team is governed by the team, so removing a member revokes access even if the user's legacy group list still names it, and a restart does not restore the membership. Teams govern VM access only, not quotas.
- Deleting a VM now requires its owner or an administrator, even when another operator has access through a group or tag.
- Users with a global or applicable pool disk quota cannot create standalone volumes until ownership and usage can be tracked; an administrator can manage them.
- Passkey login uses discoverable credentials without revealing whether a user exists. WebAuthn origins come from the server host or configuration; `WEBAUTHN_RP_ORIGIN` is required with `WEBAUTHN_RP_ID`. Pending ceremonies are capped.
- The task drawer distinguishes unavailable history from an empty result, offers a retry and keeps previously loaded history if a refresh fails.
- Metric history queries allocate each series once for its actual sample count, reducing temporary memory without changing retention or filling missing samples with zeroes.
- Backup retention keeps runs shared by retained incremental chains, stops when dependencies cannot be verified, and preserves the chain catalog when deletion only partially succeeds.
- The standalone updater restores the previous binary if startup or the health check fails. Published releases include a verified updater script, and a release workflow cannot publish artifacts under a tag that points at a different commit.
- System Status shows the actual stable release or source commit offered for update, reports failed checks separately, and offers the stable release to installations running a candidate of the same version.
- KVM clones and cached-image deployments publish new disks without replacing existing files. Run a clone on the WebKVM server that manages the source disks.
- Settings labels and tooltips follow the selected language across English, Spanish and Catalan.
- New Cloud-Init users require a password for sudo unless passwordless sudo is selected. The Ansible preset enables passwordless sudo and displays a warning. New Incus containers require explicit, authorized opt-in for nesting.
- KVM PCI passthrough requires an enabled IOMMU. The hardware tab explains when PCI inventory or IOMMU diagnostics are unavailable.
- WebKVM audits external instance creation, deletion and updates across projects on the connected local Incus daemon. The audit entry records the instance name, project and type when available.
- Confirmed instance creation returns the instance ID and a warning when a follow-up read or setup step fails. A failed KVM definition only rolls back the new root disk when libvirt confirms the request's UUID is absent.
- The creation wizard prevents duplicate submissions, blocks reuse of VM disks already in use, and marks SPICE availability. Cloud-init passwords can contain 6–64 characters.
- Container forms label privileged mode directly and save CPU changes without sending KVM hardware settings. Container responses omit Secure Boot, TPM, watchdog and serial port flags.

## [0.1.16-fix01] — 2026-12-04

- System Status checks the configured GitHub upstream for source updates, even when the release version has not changed.

## [0.1.16] — 2026-12-02

Fix release: the web node join works again on the pcs releases that ship with
Ubuntu 24.04 and Debian 13, without reopening the pcsd token exposure that
v0.1.15 closed. A read-only audit of the UI also turned up a set of creation and
telemetry bugs, fixed here.

### Added

- **pcsd pin visibility**: `GET /api/modules/ha/cluster/status` now returns `pcsd_pins` (host → pinned) and `ClusterStateBadge` shows `N/M pcsd certificates pinned`, naming the nodes that are not. The pin store is trust-on-first-use, so an operator must be able to see whether a node's pin is missing or stale without opening the JSON by hand.
- **Release evidence gate**: `scripts/check-ha-evidence.sh`, `make release-check` and an `HA evidence gate` step in `release.yml` fail the release when §10 of _both_ HA runbooks has no entry citing the version being released. The rule existed only as prose and was violated once: v0.1.15 shipped with a join that could not work on `pcs 0.12`.
- **VM audit detail**: `vm.create` now records the instance type and hypervisor, and `vm.update` records the VM name, its type and every changed field with its old and new value (`vcpus`, `ram_mb`, `disk_gb`, OS, chipset, secure boot, TPM). The update row used to be `detail: nil`, so the trail could not answer "what changed on which VM".
- **Effective firewall policy is visible**: `GET /api/firewall/host` returns `management_cidrs` and the host firewall page shows that ports 22 and 8080 are always restricted to those subnets, instead of claiming "no input rules" while the drop rule was live.

### Fixed

- **A retry while the join is in flight now returns the same job**: the state gate ran before the idempotency lookup, so repeating a `POST /api/modules/ha/cluster/nodes` with the same `idempotency_key` answered `409 action_not_allowed join_job_running` instead of replaying `job_id`. The key exists exactly for that case. `TestAddHAClusterNodeReplaysInFlightJobInsteadOfRefusing` pins it.
- **The DNS-coherence refusal explains itself**: the error now shows what the name resolves to and the exact `/etc/hosts` line to add, instead of only "does not match".
- **Web join was impossible on `pcs 0.12`**: `pcs` stopped writing `ssl_cert` into `/var/lib/pcsd/known-hosts`, so the fail-closed pinning added in 0.1.15 had nothing to verify against and every join preflight was rejected. WebKVM now records the pcsd certificate fingerprint when the operator authenticates a node (`pcs host auth`), stores it in `DATA_DIR/pcsd-pins.json` (mode `0600`, written atomically) and verifies every later probe against that pin; `known-hosts.ssl_cert` is still honoured for older pcs releases. A node already trusted in `known-hosts` but authenticated before this release learns its pin on first contact (same model as SSH `known_hosts`), so upgrading does not force a re-authentication. If the certificate cannot be read, authentication and the probe fail with `pcsd_pin_missing`, so the problem shows up at the step that can fix it.
- **A failed verification no longer marks a completed removal as failed**: `verifyTargetCannotRejoin` runs after `pcs cluster node remove`, which cannot be undone. A missing pin or missing trusted host is now reported as a limitation in the job log instead of failing the job with the node already removed.
- **Dev dependency advisories**: `minimatch` 11.0.3 → 11.0.10 (`GHSA-cf2h-pxjq-68xw`), `cross-spawn` 7.0.6 → 7.1.2 (`GHSA-ghv9-86vm-4v8m`) and `ws` 8.21.3 → 8.23.1 (`GHSA-37g9-w4hg-h9qr`). All three are build/test-only; `npm audit` is clean and nothing reaches the shipped bundle.
- **The container wizard no longer creates a KVM VM**: with Incus disabled the request fell through to libvirt, which ignores the type and created a KVM domain labelled as a VM while the operator had asked for a container. The API now fails closed with `409 container_backend_disabled` and the Review step disables Create with the reason.
- **The VM card no longer mislabels the network**: a bridge-attached interface has only `<source bridge='...'>`, so `Network` was empty and the card fell back to the libvirt `default` network. The applied bridge (`br0`) is now read from the domain XML. The VM was on `br0` all along; the card was wrong.
- **Node uptime is the host's, not the backend's**: the node card showed `time.Since(startedAt)`, so restarting webkvm looked like a host reboot and produced a false "unregistered reboot" finding. `/api/health` now reports `host_uptime_sec` from `/proc/uptime` (older nodes fall back to the process uptime) and the local probe reads it too.
- **One RAM definition**: the dashboard counted page cache as used (`MemFree` was matched before `MemAvailable` in `/proc/meminfo`), so an idle host with 1.2 GB in use showed 71.7% while the node card showed 8%. Both now use `MemAvailable`.
- **Per-pool storage is the pool's own content**: libvirt reports the filesystem allocation for a dir pool, so every dir pool on the same filesystem showed the same number (an empty ISO pool read as ~15 GB). Dir pools now sum their volumes.
- **The network gateway is the real default route**: `gatewayFromCIDR` assumed the bridge IP is the gateway, which only holds for NAT bridges; on `br0` it returned the host's own address. The default route (`/proc/net/route`) now wins, with the old behaviour kept for NAT bridges.
- **Users and Audit use the same timezone**: the Users page rendered the raw UTC timestamp while the Audit page converted to local time, so the same login appeared an hour apart. Both render local time.
- **"Backed up:" no longer claims coverage that does not exist**: the backup target label described the VM filter, not a completed backup, so a target with zero schedules read "Backed up: all VMs". The label is now "Covers:".
- **The audit log states its coverage**: the subtitle promised "immutable traceability"; it now says the log records logins, security events and WebKVM operations, and that changes made directly through Incus or libvirt can be absent. An empty search is not evidence that nothing happened.
- **Container creation fails closed on the real backend, not the setting**: with the Incus flag on but the daemon socket missing (Incus never installed), the effective backend stayed KVM-only and a container request created a KVM VM. The handler now asks the compute backend whether it has an Incus secondary (`container_backend_unavailable`) instead of trusting `server.incus_enabled`. Creating a container _pool_ fails closed the same way: without Incus it used to become a libvirt dir pool labelled "container", which the wizard then offered as real.
- **Container pool path is genuinely optional**: an empty path reached the libvirt XML validator and failed with `invalid target path "" (must be absolute)`. Container pools now default to `DATA_DIR/pools/<name>`, matching what the form promised.
- **VLAN hint for host bridges**: the VM card said "network not found" for `br0` because it looked it up as a libvirt network. Host bridges now report their real `vlan_filtering` state.
- **The host terminal stops its 60-second reconnect loop**: `/bin/login` exits an idle login prompt after 60s, the socket closed and the client reconnected forever, writing a connect/disconnect pair into the audit log every minute (852 events from one tab). After two short-lived host sessions the client stops and explains why; VM consoles keep retrying.
- **Guest-agent hint is distro-neutral**: it hardcoded `apt`; it now points at the distribution's package manager (apt, dnf, pacman or apk).
- **IOMMU passthrough warns about the whole group**: attaching a group passes every device in it to the VM, which the card now says before the operator clicks.
- **Accessibility/i18n**: the sidebar no longer has two entries called "System"/"Sistema", and every "View JSON" button in the audit log has an accessible name with the action and timestamp.

### Docs

- **HA runbook §10.5** records the `v0.1.15-fix01` revalidation that found the join defect, including the `known-hosts` evidence on `pcs 0.12.1`.
- **`RELEASING.md` §8**: the runbook entry must cite the published tag, and CodeQL alerts on HA paths are reviewed and dismissed with a written justification before tagging.

### Known limitations

- **Settings descriptions are English-only**: the text under each setting comes from the backend schema (`configstore/defaults.go`), which has no translations, so the Spanish UI shows English help there. Localizing the schema is a separate feature, not a one-file fix.

## [0.1.15] — 2026-11-29

Cluster lifecycle automation and HA safety release: fail-closed Proxmox VE host refusal, honest module-disable acknowledgement, async host-auth / node-join / graceful node-remove jobs, and a server-derived cluster state machine.

### Added

- **Proxmox-managed host refusal**: `ha.PVEManaged` checks `/etc/pve` mounts, `/etc/pve/corosync.conf`, the `pve-cluster` unit, and `pveversion` + `corosync.conf`, failing closed on probe errors. HA cluster, module, workload, maintenance, and released-VM mutation endpoints refuse execution with HTTP `409` (`PROXMOX_MANAGED`); `ClusterEnv.Plan`, `SetupManager`, `HostAuth`, `JoinClusterNode`, and `RemoveClusterNode` enforce the same guard, and the UI locks HA mutations while pointing to the Ubuntu VM + `fence_pve` deployment model.
- **Honest `modules.cluster_ha` disable confirmation**: `PUT /api/modules/ha/disable` (alongside `POST`) and `PUT /api/settings` refuse to disable `modules.cluster_ha` with HTTP `409` (`PACEMAKER_RUNNING`) unless `acknowledgePacemakerRunning: true` is sent whenever `corosync`/`pacemaker` are active or their service state cannot be read (fail-closed); a running HA job blocks the disable with `409 cluster_operation_busy` regardless of the acknowledgement. Disabling never stops cluster services; `ClusterModuleCard` requires an acknowledgement checkbox in the confirmation dialog and re-probes live cluster state when re-enabled.
- **Web cluster host auth and async node join**: `POST /api/modules/ha/cluster/auth` executes `pcs host auth -u <user> <hosts...>` with credentials held only in memory and passed via an isolated PTY with echo disabled and secret scrubbing (`sysutil.OSCommandRunner.RunPTY`), never on argv, disk, or logs. `POST /api/modules/ha/cluster/nodes` runs an async join job (`GET /api/jobs/{id}`) with `idempotency_key` deduplication, 8 blocking preflights (not already in cluster, forward/reverse DNS coherence, time sync, `pcs`/`corosync`/`pacemaker` version compatibility, unclustered joiner check, cluster health, port 2224/5405 reachability, and CIB + `corosync.conf` backup), `pcs cluster node add --start --enable`, online verification, mid-way joiner cleanup on failure, and `ClusterNodeJoin` UI.
- **Server-derived cluster state machine**: `ha.DeriveClusterState` / `ProbeClusterState` computes `absent`, `forming`, `formed`, `degraded`, `removing`, or fail-closed `unknown` fresh on every `GET /api/modules/ha/cluster/status` from live `crm_mon`, CIB, `corosync.conf`, systemd, and DRBD probes plus active/interrupted transition markers (`ha-transition.json`), returning `reasons[]` and `allowed_actions[]`. Mutation handlers enforce `allowed_actions` server-side (`409 action_not_allowed`), and `ClusterStateBadge`, `ClusterWizard`, `ClusterModuleCard`, `HaNodeOps`, and `Nodes` gate actions accordingly.
- **Web graceful node removal**: `DELETE /api/modules/ha/cluster/nodes/{name}` launches an async removal job (`GET /api/jobs/{id}`) requiring exact typed node-name confirmation (`400 confirmation_required`), supporting `idempotency_key` deduplication, 5 blocking preflights (online/clean non-local target, no active or exclusively pinned workloads, DRBD redundancy check refusing last `UpToDate` replica with `last_drbd_replica` or `<2` surviving `UpToDate` replicas with `storage_redundancy_risk`, surviving quorum and `auto_tie_breaker` check, and CIB + `corosync.conf` backup), evacuation if needed, resumable `pcs cluster node remove`, verification that the target cannot auto-rejoin, rejoin CLI guidance, and `ClusterNodeRemove` UI.
- **i18n**: added `en`, `es`, and `ca` translations for all new cluster lifecycle, Proxmox refusal, and module-disable strings.

### Fixed

- **HA join/remove deadlock**: the join and remove single-flight checks acquired `joinMu` and `removeMu` in opposite orders, so a concurrent `POST /cluster/nodes` and `DELETE /cluster/nodes/{name}` could deadlock the HA API and every status probe behind it. Both flags are now atomic, and `TestJoinAndRemoveRunningChecksDoNotDeadlock` pins the fix.
- **pcsd TLS pinning fails closed**: the joiner probe now refuses the connection when `known-hosts` carries no `ssl_cert`, instead of sending the pcsd token to a peer whose certificate it cannot verify.
- **Join idempotency is scoped per host**: replaying an `idempotency_key` with a different `host` no longer returns the first host's job.
- **No false success in the join/remove UI**: a 2xx response without `job_id` now surfaces an error instead of "removed/joined successfully".
- **Retries replay instead of duplicating**: `ClusterNodeJoin` and `ClusterNodeRemove` keep the same `idempotency_key` across retries, so a lost response replays the original job instead of queueing a second join/removal.
- **`ApplyLiveSettings` schema parity**: `POST /api/settings/apply-live` now handles every `HotReload: true` field in `configstore.DefaultSchema()`, verified by `TestApplyLiveSettings_CoversAllHotReloadSchemaFields`.
- **Pacemaker XML & DRBD health probes**: `parsePacemakerStatusXML` now extracts `last_update`, `current_dc@present`, node `unclean`/`pending`/`health`, resource `failed`/`blocked`/`orphaned`/`managed`, and `<failures>` count, and `DRBDIssue` tracks `Open`, allowing `DeriveClusterState` to detect stale probes, missing DC, unclean nodes, failed/blocked resources, and active-resource DRBD disconnects.
- **Setup job correlation**: `SetupManager.Start` now assigns a `job_id` to `SetupStatus` so `forming` state and transition markers correlate to the active setup run.

### Docs

- **HA lab validation (`docs/runbooks/HA-CLUSTER.md`, `HA-CLUSTER.es.md`)**: added §10.1–10.4 recording lab results for Phase 0 (wizard formation ×2, watchdog SBD fencing, split-brain check, VIP move, hard-kill, network partition, rejoin), Phase 1 (`pcs host auth` + node join with zero resource restarts or credential leaks), Phase 2 (live `degraded` state, `action_not_allowed`, recovery), and Phase 3a (DRBD `storage_redundancy_risk` refusal, graceful removal, idempotent retry, round-trip rejoin).
- **Config precedence (`docs/DOCKER.md`, `docs/runbooks/HA-CLUSTER.md`, `HA-CLUSTER.es.md`)**: documented that after first boot, `server.bind_addr` and `server.port` in `DATA_DIR/config.json` take precedence over `BIND_ADDR` and `PORT` environment variables (while `server.incus_enabled` is seeded from `WEBKVM_INCUS_ENABLED` on initial `config.json` creation).

## [0.1.14] — 2026-11-22

Stability release: the v0.1.13 features hardened for production — async
evacuations with persisted state, a durable task history with per-task logs,
cross-node schedule collision fixes, and a validated installer for the apt,
dnf and pacman families.

### Added

- **Async node evacuation**: evacuation runs as a background job (202 + job ID)
  with live per-VM progress in the Task Center, a Web Push notification on
  completion, cancel (no new migrations are started; the in-flight one is
  never killed) and resume (re-running evacuates the remaining VMs). The
  evacuation record persists to `<dataDir>/evacuations.json`, survives a
  server restart and closes as `interrupted` instead of deadlocking the
  single-flight guard.
- **Task history and logs**: terminal jobs are persisted to
  `<dataDir>/jobs-history.json` (capped, deduped by job ID, 7-day TTL) and
  survive a server restart. Every job accumulates a bounded progress log
  served as text by `GET /api/jobs/{id}/log`; `GET /api/jobs/history` and
  `GET /api/jobs/stats` (running / done 24h / failed 24h / evacuations,
  owner-filtered by RBAC) power a "Recently finished" section with
  per-task log download in the Task Drawer (en/es/ca).
- **HA validation gate**: `docs/RELEASING.md` §8 now requires a green
  live-validation slice (GUIDED-VALIDATION against the 3-node lab, results
  recorded with the environment cited) for any release touching HA code
  paths; runbook evidence labels were reconciled with the v0.1.12 lab
  results in both languages.

### Fixed

- **Cross-node schedule collision**: VM power/snapshot schedules are
  node-scoped (`nodeID/vm` composite keys with legacy-key migration) and the
  cron scheduler dispatches each action to the schedule's owning node —
  previously two nodes hosting a same-named VM shared one schedule, and one
  node's cron could power the other node's machine. Cover uploads through a
  remote dispatch are node-scoped for the same reason.
- **Installer `--https=no`**: a re-install over a preserved config kept the
  previous `server.tls_cert`/`tls_key`, so the backend served HTTPS while the
  health check probed HTTP and rolled back a good deployment. An explicit
  plain-HTTP install now clears persisted TLS keys, the health check derives
  its protocol from the persisted config, and a `--port` ignored by a
  preserved config is warned about instead of failing silently.
- **Stale version fallback**: an unflagged build no longer reports `0.1.12`;
  the source default is `dev` and release builds stamp the real version.
- **Empty job logs**: `submitJob`/`submitJobWithPool` success paths now write
  a terminal `completed` line so the log endpoint is not empty on success.

## [0.1.13] — 2026-11-16

Feature release: maintenance-safe node drain, browser push, and optional OIDC SSO.

### Added

- **Node drain and evacuation**: admins can mark a libvirt node as draining, block new placements, inspect a per-VM evacuation plan, and migrate migratable instances to a chosen node. Pacemaker-managed, Incus, GPU-passthrough and stale entries are skipped with a reason.
- **Browser push notifications**: VAPID-backed Web Push subscriptions per user, a service worker, a test notification and terminal job alerts. Opt-in from Account; no subscription means no notifications.
- **OIDC/SSO login**: environment-configured authorization-code flow with PKCE, signed state/nonce, ID-token signature/issuer/audience validation, role mapping, optional auto-provisioning and optional local-login lockdown with an `admin` break-glass account. Existing local accounts are never linked automatically.
- **i18n regression gate**: `scripts/check-hardcoded-es.mjs` plus CI; Spanish UI literals and backend fallbacks were cleaned up across the frontend and API.

### Fixed

- **CI flakes**: the federation parallelism test now synchronizes on both calls instead of a 700ms deadline; the cooldown flood test uses a 30s window so a slow runner cannot expire it mid-test. CI annotates failing tests and the log tail when no marker matches.
- **Remaining Spanish UI strings**: VM audio labels, deployment tasks, terminal shortcuts, RAID/disk initialization, shared-folder mounts, batch clone, app-store script comments and other literals now use `t()` in en/es/ca.
- **Backend fallbacks**: auth, quota, media-protection, host-update progress and VNC helper strings are English now; the SPA localizes by stable code.
- **CodeQL hygiene**: the i18n scanner uses line-based comment/code masking instead of regex HTML filtering, clearing the four tooling alerts; the command-runner and Incus trust-on-first-use findings are documented and dismissed as intentional.

### Changed

- **Default bind address**: fresh installs listen on `0.0.0.0` so the UI is reachable on the LAN without editing `config.json`. When TLS is off, the backend falls back to `127.0.0.1` unless `WEBKVM_ALLOW_INSECURE_HTTP=1` is set; behind a TLS reverse proxy, set `server.bind_addr` to `127.0.0.1`.
- **AUR**: `webkvm-bin` is documented as an unofficial third-party package. The in-repo `packaging/arch/PKGBUILD` is a local-build reference; WebKVM does not publish or endorse the AUR package.
- **Dependencies**: `github.com/SherClockHolmes/webpush-go v1.4.0`; `github.com/zitadel/oidc/v3` becomes a direct dependency.

## [0.1.12-fix02] — 2026-11-16

Packaging and maintenance follow-up. The application behaviour is unchanged.

### Fixed

- **`.deb` checksum verification**: the package is uploaded as `webkvm_0.1.12.fix02_amd64.deb` and `SHA256SUMS` matches the asset name. GitHub rewrites `~` to `.` on upload, which broke `sha256sum -c` for v0.1.12-fix01.
- **Native package ordering**: Debian builds `0.1.12.fix02` and RPM builds `0.1.12-1.fix02`, so they upgrade over `0.1.12`; the previous `~fix01` / `0.fix01` versions sorted below it.
- **i18n leftovers from issue #11**: VM audio-model labels and the app deployment task text use `t()`; wrong-password detection uses the stable `invalid_password` code instead of a Spanish string. The wider sweep remains tracked in issue #11.
- **Go dependencies**: `go.opentelemetry.io/otel*` updated to `v1.47.0` (Dependabot PR #13); no security advisory involved.

### Added

- **Release notes** for this version published from `docs/releases/0.1.12-fix02.md`.

## [0.1.12-fix01] — 2026-11-16

Security and packaging follow-up. Application behaviour is unchanged.

### Fixed

- **Go 1.26.11**: rebuilds with the fix for `GO-2026-6859` (HTTP/1 server crash via a `MaxBytesReader` header race). CI now pins 1.26.11; the v0.1.12 release binary was already built with it.
- **`golang.org/x/crypto`**: updated to `v0.58.1-0.20261009181718-2f1f834330b2`, clearing `GO-2026-5932` (unmaintained openpgp). The affected package is not called by WebKVM.
- **Updater**: `isNewer` understands the `-fixNN` suffix, so `0.1.12-fix01` is offered over `0.1.12`. Older 0.1.12 binaries need one manual `sudo webkvm-update`.
- **CI/CD**: release jobs pin Go 1.26.11; Docker builder downloads Go 1.26.11.

### Added

- **Code scanning**: GitHub default setup covers Go and JavaScript/TypeScript; an advanced CodeQL workflow was removed because it conflicts with default setup.
- **Release notes** published from `docs/releases/<version>.md`.
- **Tests** for the `-fixNN` updater comparison.

## [0.1.12] — 2026-11-15

### Added

- **Selective host package upgrades**: `POST /api/host/updates/upgrade` accepts an optional `{packages:[...]}` body; the UI gains per-package checkboxes and an "Upgrade selected (N)" action; the CLI gains `updates upgrade [pkg...]`. Package names are validated against a safe shape to block flag injection.
- **Host update notifications**: upgrade success/failure now flows through the notification channels (Telegram, Discord, Slack, webhook, etc.) via `notifyUpgrade`.
- **Scheduled host updates**: new `hostsched` package persists a cron-based schedule (`enabled`, `upgrade_cron`, `reboot_after`) to `host-schedule.json`, exposed via `GET/PUT /api/host/updates/schedule` and a "Update Schedule" card in the host-updates tab.
- **1-click host reboot**: `POST /api/host/reboot` (admin) behind the "reboot required" banner, plus `settings reboot` in the CLI.
- **Multi-node cluster (F3)**: the dashboard now operates across nodes, not just probes them. `ListVMs` federates domains from every enabled remote node (each tagged with its `node`), `POST /api/vms` accepts a target `node` to deploy a VM onto a remote hypervisor (admin, KVM-only), and lifecycle operations route to their owning node. The Nodes form tests libvirt and reports the domain count and KVM availability before saving. Easy mode builds a `qemu+ssh` URI; Advanced accepts a raw URI. The form offers both a downloadable dependency script and a confirmed SSH installer for apt/dnf/pacman nodes. Arch full-system upgrades require explicit opt-in. `POST /api/vms/{id}/migrate` supports live migration with optional disk copying, or offline definition migration when `shared_storage=true` (the disks must already be available at identical paths). The API rejects disabled nodes and returns 501 for remote VM operations that are not routed yet. Read-only VM detail (domain, disks, interfaces, snapshots, logs) routes to its remote node, and the Nodes page shows CPU and RAM capacity for placement.

### Fixed

- **Host upgrade "Read-only file system"**: the assisted host upgrade ran the package manager (`apt-get`/`dnf`/`pacman`) inside the WebKVM service's hardened mount namespace, where `ProtectSystem=full` mounts `/etc` read-only, so `dpkg`/`rpm` failed writing config files. The package manager now runs via `systemd-run` (a transient unit forked from PID 1's namespace), escaping the hardening; Docker and non-systemd hosts fall back to a direct child, which is correct there. The repository refresh path got the same treatment.
- **Machine-readable error codes for host upgrades**: the upgrade job now surfaces a stable `error_code` (`host_upgrade_readonly_filesystem`, `host_upgrade_timeout`, `host_upgrade_failed`) instead of leaving clients to parse prose, and `waitJob` propagates it to the thrown error.
- **External snapshot deletion with the VM off or after a revert**: libvirt's AppArmor profile marks the snapshot's backing file read-only (`deny ... w`), so the offline block-commit failed with `EACCES` and no audit record. The disk chain is now owned by the QEMU user, and new WebKVM domains carry a configurable AppArmor label; `WEBKVM_DISABLE_APPARMOR=0` keeps confinement. Deleting snapshots now reclaims the overlay and the VM boots afterwards on both Debian and Ubuntu. Existing domains are migrated on the next start, revert, or snapshot deletion, so an in-place update from the UI needs no manual XML edit.
- **Missing resources now return 404 instead of 500**: VM, storage pool, volume, ISO, snapshot, PCI/USB, shared-folder and template handlers map libvirt's not-found errors centrally (74 routes covered by the live API sweep).
- **Network interface PATCH accepts URL-encoded MAC addresses** (`52%3A54%3A...`), matching the DELETE handler.
- **Deleting a paused or suspended VM** now destroys the QEMU process before undefining it, instead of leaving a transient domain resident.
- **UI localisation**: removed hardcoded Spanish strings in AppStore, ImageHub, MultiView, VmList, CronPicker and the VM disk card; `en`, `es` and `ca` are symmetric again.

### Security

- **AppArmor workaround for external snapshots**: `<seclabel type='none' model='apparmor'/>` is added to WebKVM-defined domains on AppArmor hosts by default. QEMU remains unprivileged (`libvirt-qemu`) with DAC, seccomp and cgroups; SELinux is never disabled. See `SECURITY.md` for the rationale and `WEBKVM_DISABLE_APPARMOR=0`.

## [0.1.11] — 2026-11-06

### Added

- **3D acceleration (virgl) for virtio video**, reported by [@sfs-pra](https://github.com/sfs-pra) in [#9](https://github.com/Slaker19/webkvm/issues/9): new `accel_3d` option emits `<acceleration accel3d='yes'/>` plus a validated `<graphics type='egl-headless'>` renderer, so Wayland compositors (niri, sway) start inside a guest. Fixes the underlying bug where saving the console type wiped every `<graphics>` block, silently disabling 3D. Gated on host capabilities (render node + `egl-headless`), shown disabled with the reason otherwise.
- **Updater shows tag + commit**: `#/status` now surfaces the latest release tag alongside the newest commit on `main` (`latest_commit`/`build_commit`), and source-mode update compares the built commit against `main` instead of always assuming an update exists.
- **Backup → notifications**: backup success/failure now flows through the notification channels (Telegram, Discord, Slack, webhook, etc.) via `Runner.SetAlertFunc`.
- **Docker-based 1-click apps deploy as VMs**: Pi-hole, AdGuard Home, Vaultwarden, Uptime Kuma, Portainer, Beszel, Home Assistant, Jellyfin, and others now default to a KVM VM (their provisioning scripts require docker/systemd, unavailable in unprivileged LXC).
- **Playwright E2E smoke suite** in `e2e/`: login + 5 routes asserted free of console errors, plus status/version checks.

### Fixed

- **Storage/ISO fixes contributed by [@kuanghl](https://github.com/kuanghl) in [#10](https://github.com/Slaker19/webkvm/pull/10)**: ISO upload limit raised from 10 GiB to 50 GiB; pools created from the UI now autostart (they went inactive after a libvirtd restart, breaking every upload); `GetISOs` refreshes the pool before listing; re-uploading a ghost file no longer fails with a permanent 409 (registered volumes and referenced files still refuse); pools without a purpose tag infer it from the name; the ISO tab uses a single pool dropdown.
- **openSUSE Leap 16.1 image URL** pointed at the unversioned "latest" build (the pinned `Build2.16` had been removed upstream and returned 404).
- **`exec` → `CommandRunner`** in the appliance deploy path (`qemu-img` resize/info), completing the testability migration already applied to `mdraid`/`zvol`.

## [0.1.10] — 2026-11-01

### Added

- **Dual View Mode in VmList**: Added toggle between Cards Grid and Dense Enterprise Table view, stored in user preferences (`localStorage`).
- **1-Click IP Copy**: Instant clipboard copy with visual feedback and toast on both cards and table without navigating to instance details.
- **Clustering Readiness**: First-class Node badge (`vm.node`) on cards and table, plus cluster node filtering chips.
- **Unified Filter Chips**: Always-visible quick filter bar with live counts for instance types (All, VMs, Containers) and states (Running, Shutoff, Paused).
- **Flexible Layer 2 & Layer 3 Network Management**:
  - Pure Layer 2 virtual switch creation without required host IP or dnsmasq (`no CIDR`), ideal for virtual routers/firewalls (pfSense, OPNsense, VyOS) and isolated zero-trust workloads.
  - Universal 802.1Q VLAN-aware trunking (`vlan_filtering 1`) supported across all Linux bridges and compatible with both QEMU/KVM guests and Incus/LXC containers.
  - First-class creation mode selector in `Networks`: Layer 2 Pure Switch, Layer 3 Host-Only, Layer 3 NAT, and Physical Direct Bridge with smart pre-population.
  - Interactive Visual Network & Port Topology Map in `Networks.svelte` displaying host uplinks, bridge structures, and connected virtual machines / containers.
  - Quick search and filtering input in `Networks.svelte` by name, CIDR, mode, and interface.
- **Background Periodic SMART Health Watcher**:
  - Native daemon `smart.Watcher` performing periodic (24h) drives sweeps, alerting on disk failure, high temperature (≥60°C), or reallocated sectors (>50) via the `notify` subsystem.
- **Terminal Session Log Downloader**:
  - 1-click `.log` export in `TerminalPanel` to download session buffers directly from serial and host consoles.

### Fixed & Hardened

- **Storage Volume Thin Provisioning**: Switched from `STORAGE_VOL_CREATE_PREALLOC_METADATA` to standard sparse creation (`0`), preventing `qemu-img` from running `preallocation=falloc` and failing with `No space left on device` (ENOSPC).
- **Select Mode Toggle Bug**: Fixed issue where the Select Mode button in `VmList` auto-exited immediately due to an eager effect when `selectedKeys` was empty.
- **Security & Vulnerabilities**:
  - Upgraded Go dependency `golang.org/x/net` to `v0.62.0`, resolving GO-2026-6866 and GO-2026-6860.
  - Pinned `minimatch` to `^11.0.3` via npm overrides, eliminating 13 moderate vulnerabilities in frontend toolchain.

### Security & Hardening

- **Multi-Tenant Batch Clone ACL Enforcement**: Enforced `assertPoolAllowed`, `assertNetworkAllowed`, and `assertPoolPurpose` in `POST /api/vms/{id}/batch-clone` to prevent restricted operators from allocating VMs into unauthorized storage pools or network bridges.
- **Storage Upload OVA Safety**: Strictly clean up temporary files and abort with HTTP 400 on `.ova` archive extraction failures in `UploadDisk`, preventing unvalidated QCOW2 files from bypassing backing-file inspections.
- **TOTP 2FA Overwrite Protection**: Mandated current password verification when re-enabling or modifying TOTP settings on accounts where 2FA is already active.
- **Proxmox Vzdump Tar-Slip Mitigation**: Enforced `filepath.Clean` and traversal component rejection in `ImportFromProxmox`, preventing malicious backup archives from overwriting container configuration metadata.
- **Recursive System Disk Protection**: Implemented recursive block device tree inspection (`checkTree`) in `assertNotSystemDisk` to safeguard complex LVM and LUKS partitioned layouts from accidental disk wiping.
- **Privileged Account Metadata Protection**: Blocked non-admin operators from setting `ci_user` to privileged system accounts (`root`, `admin`, `system`) to prevent unauthorized guest password resets.

### Changed & Refactored

- **Modular Refactoring of `VmList` Dialogs**:
  - Extracted modals into dedicated components under `lib/components/vm-list/`: `VmImportModal`, `VmImportLxcModal`, `VmAssignGroupModal`, and `VmInstantiateModal`.

## [0.1.9] — 2026-10-25

### Added

- **1-Click Incus GPU Hardware Acceleration**:
  - Support for container GPU sharing (`type: gpu`, exposing `/dev/dri/renderD128`) without detaching from host kernel, both in container creation (`VmCreate`) and hot-toggle in hardware settings (`VmHardwareTab`).
- **Incus Container PCI Passthrough**:
  - Implemented `AttachPCIDevice` and `DetachPCIDevice` in `IncusBackend`, and enabled `VmPciCard` for container instances.
- **On-Demand Backup Retention Pruning**:
  - Added `POST /api/backup/targets/{id}/prune` endpoint and CLI command `webkvm-cli backup prune <target>`.
  - Added "Prune" action button in `Backup` page for targets with retention policies configured.
- **Unified VM Scheduler**:
  - Re-routed power and automatic snapshot scheduler through neutral `compute.Backend`, ensuring cron power operations and automated snapshot retention work identically for both KVM VMs and Incus containers.
- **802.1Q VLAN Tagging in VM Detail**:
  - Added optional VLAN Tag parameter to the "Add Interface" dialog in `VmDetail` and visual VLAN badge in `VmNetCard`.

### Changed & Refactored

- **Modular Refactoring of `api/vms.go`**:
  - Decomposed 2,216-line monolith into 5 clean domain modules (`vm_lifecycle.go`, `vm_snapshots.go`, `vm_devices.go`, `vm_clones.go`, `vm_export_import.go`), reducing `vms.go` to 494 lines while retaining 100% API compatibility.

## [0.1.8-fix01] — 2026-10-18

### Security & Hardening

- **Path Injection Guard**: Enforce strict `filepath.Clean` and `safeDiskPathRE` sanitization on disk and partition target devices prior to filesystem probes in `InitHostDiskDirectory`, resolving CodeQL security alerts #125 and #126.
- **Dependency Security**: Updated `source-map-js` to 1.2.2 and `postcss-selector-parser` to 7.1.6, addressing Dependabot vulnerability alerts.

## [0.1.8] — 2026-10-17

### Added

- **Native Kernel sysfs Software RAID:**
  - Automated format, systemd persistent mount, and granular multi-folder/single-purpose pool provisioning (`CreateHostRAID`).
  - Native kernel sysfs discovery (`/sys/block/md*/md`) eliminating sub-process overhead.
  - Live array scrubbing/checking (`SyncAction`) and lifecycle control (`StopHostRAID`).
  - Non-destructive mounting of pre-existing RAID arrays without formatting (`mode: "mount"`).
- **Native Network & Pool Discovery:**
  - Unlocked discovery of native virtualization networks (`incusbr0`, `virbr0`, etc.) and default storage pools without artificial name filtering.
- **Helper Scripts Fast Ingestion:**
  - High-speed streaming catalog import via compressed tarball (625 apps in < 1 second).
  - Admin-only role lockdown and direct interactive TUI terminal invocation.

### Changed & Refactored

- **Frontend Architecture:** Decomposed `frontend/src/routes/Storage.svelte` (5,295 lines down to 542 lines) into 14 cohesive components in `src/lib/components/storage/`.
- **Backend Architecture:** Split monolithic `backend/internal/api/storage.go` (2,003 lines) into 6 domain-specific modules.
- **Safety & Resilience:** Universal `safeStorage` wrapper with in-memory fallback, memory leak cleanup in Status lifecycle, and `<firmware>` support in domain policy for UEFI backup restores.

### Fixed

- **Plain-HTTP login loop ([#5](https://github.com/Slaker19/webkvm/issues/5)):** session/CSRF cookies no longer carry the `Secure` flag when TLS is off, so browsers stop discarding the session on plain `http://` LAN deployments (dashboard flashed once and bounced back to the login page). An explicit `WEBKVM_COOKIE_SECURE` still wins when set.
- **`webkvm-cli users update`:** the subcommand advertised in the help text now exists — change password, role, email or active state from the terminal (`PUT /api/users/{username}`).
- **`webkvm-cli` local endpoint autodetection:** the CLI reads `{DATA_DIR}/config.json` (custom port, bind address, HTTP vs HTTPS) instead of guessing `https://127.0.0.1:8080`, retries once with the other scheme on an HTTPS/HTTP mismatch, and treats a machine-local bind address as local for zero-token admin access.
- **Installer no longer forces the `vmbr1` NAT bridge + dnsmasq in bridge-only mode:** isolated NAT stays opt-in (`--network=both` or `WEBKVM_NAT_BRIDGE=1`), matching the documented mode contract.

## [0.1.7] — 2026-10-11

### Added

- **Hardware & VFIO Passthrough Manager:**
  - Dedicated Hardware & VFIO management panel in Settings (`HardwareVfioTab.svelte`) with live IOMMU preflight diagnostics (Intel VT-d / AMD-Vi, DMA translation mode, and VFIO kernel module availability).
  - Visual breakdown of all system PCI devices grouped by IOMMU group, with status badges for driver, in-use instances, system bridges, and host-critical resources (boot VGA, primary uplink, storage controllers).
  - One-click driver isolation and assignment: endpoints `POST /api/host/pci-devices/{address}/bind-vfio` to bind devices to `vfio-pci` via kernel `driver_override` and `POST /api/host/pci-devices/{address}/unbind-vfio` to restore original host drivers.
  - Strict security validation against host-critical devices, path traversal, and conflicting running virtual machines.
  - Automated driver rollback: if binding to `vfio-pci` fails, sysfs `driver_override` is cleared and default drivers are reprobed to prevent leaving host devices orphaned.
- **Host Operating System Updates Manager (APT, DNF, Pacman):**
  - Integrated host OS package update manager in Settings (`HostUpdatesTab.svelte`) supporting multi-distribution package managers (APT on Debian/Ubuntu, DNF on RHEL/Rocky Linux/Fedora, Pacman on Arch/CachyOS).
  - Endpoints `GET /api/host/updates` for querying upgradable packages with automatic security advisory detection, category tabs (All, Security, Regular, Held), and pending reboot detection (`/var/run/reboot-required`).
  - Repository index refresh via `POST /api/host/updates/refresh` guarded with preflight binary checks and concurrency mutual exclusion (`isRefreshingHost`).
  - Asynchronous system upgrade endpoint `POST /api/host/updates/upgrade` executing non-interactive system updates with progress parsing, error tail extraction, and integration into the global Task Center.
- **Multi-Distribution Compatibility & Packaging:**
  - Full native runtime and installation support across Ubuntu 24.04 LTS, Rocky Linux 9.8, and CachyOS / Arch Linux.
  - Dynamic distro-aware UEFI/OVMF firmware search paths (`/usr/share/OVMF`, `/usr/share/edk2/ovmf`, `/usr/share/edk2-ovmf/x64`).
  - Standalone installer (`packaging/standalone/install.sh`) enhanced with DNF package compatibility (`iptables-nft`, optional package fallback via `pkg_available`) and co-located binary discovery.
- **Comprehensive Security Audit Hardening:**
  - **Gate A (Host Path Confinement):** Host path confinement via `internal/fsutil.ConfinePath`, restrictive file permissions (0700/0600), isolated media directories, and single-stream exclusive disk uploads.
  - **Gate B (Domain XML Policy):** Strict domain XML schema validator and single `DomainDefineXML` enforcement funnel, loopback-only VNC listeners (`127.0.0.1`), and removal of unauthenticated external VNC ports.
  - **Gate C (Untrusted Image Security):** Deep image safety validation with `imgsafe`, qemu-img probe limits, and OVA tar extraction size and entry count limits.
  - **Auth & Session Security:** Session epoch increment on password change, TOTP token replay protection, WebAuthn SignCount tracking, and hardened Content Security Policy (connect-src 'self', script nonces).
  - **Network & SSRF Defense:** IP-pinned dialer for webhooks and alerts blocking 0.0.0.0/8, 198.18.0.0/15, 240.0.0.0/4, and NAT64 ranges. Safe right-to-left X-Forwarded-For parsing.
  - **Systemd Sandboxing:** Added `ProtectHostname`, `ProtectClock`, `RestrictRealtime`, and strict ReadWritePaths to systemd service units.
- **Defensive Storage Abstraction:**
  - Added unified `safeStorage` wrapper (`$lib/utils/storage.js`) featuring transparent `MemoryStorage` fallback for restrictive browser policies and SSR contexts.

### Changed

- **Backend Modularization (`internal/libvirt`):**
  - Decoupled monolithic `domain.go` by extracting domain subsystem responsibilities into dedicated modules:
    - `domain_pci.go`: PCI address hex formatting, preflight checks, VFIO binding, and sysfs rollback.
    - `domain_usb.go`: Host USB discovery, root hub filtering, and live attach/detach.
    - `domain_shares.go`: 9p filesystem shared folders management.
- **Frontend Bundle Optimization (Vite / Rollup):**
  - Configured intelligent granular manual chunking in `vite.config.js`.
  - Entry bundle `index.js` reduced by **70%** (from 682 KB to 200 KB / 61 KB gzipped).
  - Heavy modules isolated into on-demand cached chunks (`app-i18n`, `vendor-ui`, `vendor-lucide`, `vendor-xterm`).
  - Resolved all Rollup chunk size threshold warnings.

### Fixed

- **Async Task Tracking in Host Updates:**
  - Replaced floating unhandled promise loops in `HostUpdatesTab.svelte` with synchronized `api.waitJob` execution and 35-minute operational timeouts.
- **Cloud-Init Password Generation:**
  - Fixed empty password issuance in `cloudinit.go` by ensuring cryptographic entropy with fallback PRNG and SHA-512 crypt hashing.
- **Hardware Tab Runtime Safety:**
  - Guarded preflight state access with optional chaining (`preflight?.`) to eliminate `TypeError` crashes during initialization.
- **Serial Console WebSocket Teardown:**
  - Replaced fixed sleep delays with `r.Context().Done()` channel selection in `console_serial.go` to instantly terminate backend routines upon client disconnection.

## [0.1.6] — 2026-10-04

### Added

- **Unified Background Task & Real-Time Progress System:**
  - Full integration of all asynchronous and long-running operations with the global Task Center and Task Drawer (`TaskCenter.svelte` / `TaskDrawer.svelte`).
  - Added dedicated global jobs listing endpoint `GET /api/jobs` supporting role-based access control, owner isolation, and continuous polling.
  - Automatic progress reporting across VM cloning, batch cloning, snapshots, disk/storage migrations, VM/container provisioning, appliance deployment, host disk formatting/wiping, RAID array creation, and ZFS pool lifecycle actions.
- **Host Network Bonding & Atomic Netplan Persistence:**
  - Automated Layer 2 network bond creation (`balance-rr`, `active-backup`, `802.3ad`, etc.) with atomic Netplan file generation (`/etc/netplan/60-webkvm-bonds.yaml`), syntax verification (`netplan generate`), and safe application (`netplan apply`).
  - Dedicated endpoint `DELETE /api/host/bonds/{name}` to gracefully tear down bonds and release slave interfaces.
  - Resilient uplink protection allowing secondary slave interface isolation while safeguarding primary active uplinks against accidental disconnections.
- **Native Ntfy & Gotify Alert Notification Channels:**
  - Native integration with Ntfy (`ntfy.sh` or self-hosted) with customizable server URLs, topic routing, optional Bearer authorization tokens, and priority/emoji tag mapping based on alert severity (`info`, `warning`, `critical`).
  - Native integration with Gotify self-hosted push notification server with application token authentication and numeric priority levels.
  - Interactive UI configuration cards in Settings > Notifications with live status indicator badges and masked credential storage.
  - Zero-leak HTTP transport with automatic connection teardown (`DisableKeepAlives: true`) ensuring no persistent idle loops remain after sending alerts.
- **Advanced Perimeter Defense & Security Jail (SSH, Whitelists & Custom Jails):**
  - Host SSH brute-force protection jail: live monitoring of systemd journal / auth logs to isolate SSH attackers directly at kernel level (`nftables`).
  - Whitelist CIDRs/IPs management: configure subnets and IP addresses exempt from bans with automatic unbanning upon addition and persistence in `jail.json`.
  - Manual IP banning: easily ban any malicious IP with custom duration, reason, and target origin.
  - Custom Jails: create and manage customized jail profiles with distinct failure thresholds, detection windows, and ban durations.
  - Multi-tab management interface in Settings > Security Jail with real-time statistics and i18n support (ES, EN, CA).
- **Official Grafana Dashboard (`webkvm-overview.json`):**
  - Production-ready dark overview dashboard pre-wired with host telemetry, instance metrics, and storage pools.
  - Real-time stat panels, host CPU/RAM/Disk gauges, and historical time series for compute instances (vCPU usage %, memory allocation, disk I/O read/write throughput, network transfer rates).
  - Storage pool allocation vs capacity breakdown with gradient thresholds.
  - Dedicated endpoint `GET /api/metrics/grafana-dashboard` and one-click download button in Settings > Metrics.
- **Prometheus / Alertmanager Alerting Rules (`webkvm-alerts.yml`):**
  - Standard Alertmanager alerting rule definitions covering daemon reachability (`WebKVMDown`), host CPU/RAM/disk saturation, storage pool thresholds (>85%), and sustained VM CPU spikes.
  - Dedicated endpoint `GET /api/metrics/alert-rules` and one-click download/copy buttons in Settings > Metrics.
- **Full Internationalization (i18n):**
  - Complete multilingual translations across English, Spanish (`es`), and Catalan (`ca`) for Ntfy, Gotify, Grafana dashboard, and Alertmanager rules.

## [0.1.5] — 2026-10-03

### Added

- **Native Prometheus / OpenMetrics Exporter (`/metrics` & `/api/metrics/prometheus`):**
  - Standard Prometheus text format scraping endpoints exposing complete operational telemetry.
  - Process and build metadata (`webkvm_info`, `webkvm_up`).
  - System host metrics (CPU usage %, RAM total/used/free bytes, disk capacity and utilization, network rx/tx bandwidth, and system uptime).
  - VM state aggregates and per-instance live telemetry (`webkvm_vms_total`, `webkvm_vms_state`, `webkvm_vm_status`, `webkvm_vm_vcpus`, `webkvm_vm_cpu_usage_percent`, `webkvm_vm_memory_allocated_bytes`, `webkvm_vm_memory_used_bytes`, `webkvm_vm_disk_size_bytes`, `webkvm_vm_uptime_seconds`, and live disk I/O and network transfer rates).
  - Storage pool metrics (capacity, allocation, availability, and active status per pool).
- **Flexible Exporter Authentication & Security:**
  - Support for standard `Authorization: Bearer <token>` and `?token=` query parameters (accepting API tokens and session credentials).
  - Hot-reloadable setting `metrics.allow_unauthenticated` enabling seamless scraping on trusted private LANs.
  - Hot-reloadable setting `metrics.prometheus_enabled` allowing operators to toggle the scraping endpoint on or off.
- **Prometheus Scraper UI & Integration Guide:**
  - Dedicated Prometheus integration card in Settings under the new Metrics section.
  - One-click copy for the full `/metrics` endpoint URL and complete ready-to-use `prometheus.yml` scrape configuration job snippet.
  - Complete internationalization across English, Spanish, and Catalan.

## [0.1.4] — 2026-10-03

### Added

- **Multi-Stage Container Build & Pre-Flight Diagnostics:**
  - Multi-stage `Dockerfile` with isolated Svelte frontend compilation (Node 22 slim) and CGO/libvirt backend build (Ubuntu 24.04 with Go 1.26), ensuring full binary and glibc compatibility regardless of host environment.
  - Layer caching optimization for fast rebuilds (~15 seconds).
  - Pre-flight diagnostic checks in `docker-entrypoint.sh` verifying libvirt socket connectivity, hardware virtualization acceleration (`/dev/kvm`), and ZFS kernel module availability (`/dev/zfs`).
  - Container health check integration (`HEALTHCHECK`) and host parity configuration (`pid: host`, systemd units, `/dev:rslave`).
- **Live Memory Ballooning:**
  - Dynamic memory adjustment on running virtual machines (`SetMemoryFlags` with `DOMAIN_MEM_LIVE`) without requiring VM shutdown or reboot.
  - User interface indicator in VM settings alerting when live memory ballooning is active on running instances.
- **Proactive Storage Degradation Alerts:**
  - Expanded `AlertEngine` monitoring physical drive S.M.A.R.T. health, uncorrectable pending sectors, and NVMe critical hardware warnings (`CriticalWarning`).
  - Automatic critical alerts for degraded, faulted, or unavailable ZFS storage pools (`zpool`).
  - Automatic detection of degraded software RAID arrays (`mdadm`) via `/proc/mdstat`.
  - Refined ZFS pool status indicators with color-coded severity (`ONLINE`, `DEGRADED`, `FAULTED`/`UNAVAIL`).
- **Comprehensive Internationalization (i18n):**
  - Full multilingual support (English, Español, Català) for newly added components: S.M.A.R.T. Telemetry modal (`SmartModal`), NetGuard Security Jail tab (`SecurityJailTab`), and Batch VM Cloning modal (`BatchCloneModal`).

### Fixed

- **ZFS ZVol Device Resolution in Containers:**
  - Added adaptive retry and synchronization loop with `udevadm settle` in `zvol.Resolve()` to reliably locate `/dev/zvol` and block device nodes created asynchronously in containerized environments.
- **VM Boot Device Compatibility:**
  - Accepted `"hd"` and `"disk"` as valid boot device identifiers, mapping seamlessly to the libvirt XML domain schema.
- **Static Analysis & Slice Allocation (CodeQL):**
  - Eliminated high-severity taint tracking alert in batch clone handler by dynamically sizing result slice with `var cloned []models.VM`.

## [0.1.3] — 2026-10-01

### Added

- **SPICE Console & Streaming Proxy:**
  - Full Web SPICE console client (`spice.mjs`) with dynamic auto-scaling viewport fit, aspect ratio preservation, and vdagent monitor resizing (`VD_AGENT_MONITORS_CONFIG`).
  - Scancode Set 1 hardware keyboard mapping for physical and virtual keyboards (ES ISO and US ANSI layouts) with `AltGr` synthetic Ctrl suppression and extended key coverage (`º`, `\`, `ç`, `ñ`, `< >`, accents).
  - Sub-pixel mouse coordinate scaling via `getBoundingClientRect()`.
  - High-performance streaming WebSocket proxy for SPICE graphics with ping/pong keepalives and atomic goroutine termination.
- **S.M.A.R.T. Health Telemetry:**
  - Concurrent physical disk inspection and S.M.A.R.T. metrics retrieval (`smartctl`), displaying disk health, temperature, power-on hours, bad sectors, and error logs in a dedicated dashboard modal.
- **NetGuard Jail & Brute-force Protection:**
  - Hardened IP blacklist isolation and rate-limiting jail preventing unauthorized access, with real-time UI inspection (`SecurityJailTab.svelte`).
- **Batch VM Cloning:**
  - Batch clone modal and API enabling parallel duplication of virtual machines with custom naming prefixes and sequential numbering.

### Fixed

- **Cloud-Init VM Deployment on Storage Pools & Graphics Compatibility:**
  - Resolved 400 Bad Request error (`purpose "disk", expected "container"`) and silent failure when deploying Cloud-Init VMs on libvirt pools such as `webkvm-disks` by explicitly passing `type: "vm"` in the wizard payload.
  - Added support for `"completed"` terminal job status in client-side job polling (`waitJob`), preventing infinite loading spinners upon instance provisioning.
  - Safe automatic degradation to VNC graphics (`resolveGraphicsType`) on hosts whose QEMU binary (such as QEMU 10+) lacks SPICE server support.
  - Fixed autogenerated deployment password length in App Store to strictly conform with Cloud-Init requirements (6 to 12 characters).
- **Language Selector in Compact & Hover Sidebar:**
  - Fixed dropdown menu flickering, jumping, and unexpected auto-closing when toggled in compact (rail) and auto-expand (hover) sidebar modes.
  - Sidebar maintains its expanded state while floating menus are open and prevents focus-loss collapses.
  - In compact rail mode, the language menu opens to the right (`side="right"`, `align="end"`) avoiding off-screen left clipping.
  - Removed conflicting anchor-width constraints from DropdownMenu primitives in Tailwind v4.

## [0.1.2-fix2] — 2026-09-30

### Fixed

- **Storage Pool Deduplication & Capacity Calculation:**
  - Added missing `DeviceID` (`st_dev`) resolution to Incus storage pools in `IncusBackend.ListStoragePools()` and `CreateStoragePool()`.
  - Prevented multi-accounting and duplicate summing of disk capacity and used allocation across shared host filesystems between KVM and Incus storage pools.

## [0.1.2-fix1] — 2026-09-30

### Security

- **Path Injection Hardening:**
  - Strengthened path traversal defenses in `zvol.Resolve` and `mdraid.ensureDeviceNode` using `filepath.Clean`, explicit prefix boundaries, and localized regex checks.
- **Dependency Vulnerability Fixes:**
  - Resolved Dependabot alerts (CVE-2026-102277 / GHSA-q2hr-2g5m-vwhr) by locking `brace-expansion` dependencies to patched versions (`1.1.21` and `5.0.12`) via npm overrides.

## [0.1.2] — 2026-09-30

### Added

- **ZFS Storage Pools & ZVols:**
  - Management of ZFS storage pools with support for stripe, mirror, raidz1, and raidz2 topologies.
  - Creation and lifecycle of raw block devices (ZVols) with thin provisioning (sparse) support for direct native VM attachment.
  - Dedicated REST API endpoints: `GET /api/host/zpools`, `POST /api/host/zpools`, `GET /api/host/zvols`, `POST /api/host/zvols`, and `DELETE /api/host/zvols/{name}`.
  - Dedicated ZFS management tab in the WebKVM Storage dashboard with pool and volume creation wizards.
- **Linux Software RAID (mdadm):**
  - Creation and management of host software RAID arrays supporting RAID levels 0, 1, 5, 6, and 10.
  - Automatic persistence to `/etc/mdadm/mdadm.conf` and safe disk/mount validation checks.
  - Dedicated REST API endpoint: `POST /api/host/raid`.
  - Interactive RAID array creation wizard in the Storage view.
- **Host Disk Filtering:**
  - Automatic exclusion of squashfs, iso9660, and snap loop devices from host physical disk listings.
  - Recognition and support for `/dev/md*` software RAID block devices.
- **Live VM hardware & ballooning:**
  - Memory ballooning floor (`min_ram_mb`) support for dynamic memory reclaiming with guaranteed lower bounds.
  - Dedicated IOThreads (`iothreads`) support for VirtIO-SCSI storage controllers and event loop concurrency.
- **Cloud-Init & Direct Network Configuration:**
  - Direct Linux bridge network configuration with custom static IP/Subnet (CIDR), default gateway, and primary/secondary DNS server support.
  - Static IPv4/IPv6 CIDR, default gateway, and DNS configuration in Cloud-Init NoCloud seeds.
  - Visual selector in creation and edit wizards between DHCP and Static IP modes.
- **QEMU Guest Agent extensions:**
  - Filesystem TRIM (`fstrim`) API endpoint `POST /api/vms/{id}/guest/fstrim` and UI button in Guest tab.
  - Active guest sessions/users (`guest-get-users`) and guest timezone (`guest-get-timezone`) telemetry.

### Fixed

- **Netplan & NetworkManager Compatibility in Setup Scripts:**
  - Prioritized Netplan as the top-level declaration layer on modern Ubuntu/Debian systems, avoiding conflicting ephemeral network units.
  - Fixed NetworkManager bridge creation by referencing connection UUIDs to prevent word-splitting failures on connection names with spaces (`Wired connection 1`).
  - Added proper bridge slave profile generation (`nmcli con add type ethernet master ...`) in NetworkManager mode to ensure carrier persistence across reboots.
  - Filtered out IPv6 nameservers from IPv4 static DNS detection to prevent invalid NetworkManager keyfile generation and startup rejections.
  - Disabled `systemd-networkd` when NetworkManager is the active Netplan renderer, preventing dual-manager boot deadlocks in `*-wait-online.service`.
  - Added async interface polling loops to bridge setup steps to reliably await sysfs bridge creation.

## [0.1.1] — 2026-09-29

### Added

- **In-app self-update:**
  - Automated update support via `POST /api/system/update` and `/#/status`.
  - Automatic detection of update mode: **release** (downloads and installs verified GitHub release binaries) or **source** (pulls git checkout and rebuilds frontend/backend).
  - Checksum verification against published `SHA256SUMS` with fail-closed security before running root installers.
  - Transient systemd unit execution via `systemd-run` to isolate the updater from the main service cgroup during service stops and restarts.
  - Concurrency locking using `flock` on `/run/webkvm-update.lock`.
  - Staging and atomic binary replacement with automatic health check and rollback recovery.
  - Dynamic service port detection from `config.json` and systemd environment.
  - Status UI buttons, modals, and translations in English, Spanish, and Catalan.

## [0.1.0] — 2026-09-29

### Added

- **Incremental backup chains:**
  - Libvirt push-mode incremental backups with `CheckpointEntry` disk tracking.
  - Multi-disk checkpoint support with `DiskFiles` mapping to prevent cross-device rebase issues.
  - Target-staged restore to avoid `EXDEV` errors across mounted filesystems.
  - Chain-aware retention policy protecting incremental chains during pruning.
  - External storage pool support for `.qcow2` listings across SFTP, S3, and local directories.

### Fixed

- Sanitized storage pool and target destination paths to resolve security alerts.
- Multiline domain XML disk parsing and CD-ROM exclusion during backups.

---

## [0.0.1] — 2026-09-26

First public release of WebKVM: a self-hosted web panel (a single Go
binary with the Svelte frontend embedded) for managing a Linux
virtualisation host.

### Added

- **KVM/QEMU virtual machines via libvirt:** creation, cloning, hardware
  editing, in-browser VNC and serial console, snapshots, disks and
  storage migration between pools.
- **Incus/LXC containers** (optional module) managed from the same
  interface as VMs, including the Incus image catalogue. Containers pick
  their storage pool at creation time and can be moved between
  `container` pools afterwards — rootfs and snapshots relocated by
  Incus's native migration, with the instance stopped.
- **Storage:** local and network pools (NFS/SMB) with purposes
  (`disk`, `container`, `iso`, `backup`, `template`), physical disk
  inspection and a single media store for ISOs and images.
- **Networking:** bridges, NAT/isolated networks and unified
  Proxmox-style L2 networks, with a per-VM firewall.
- **Backups**, scheduled and on demand, with restore plus
  import/export in Proxmox vzdump format for containers.
- **Templates** for VMs and containers, with an admin-only
  "share with all users" toggle per template: a shared template is
  listable and instantiable by everyone regardless of owner, group or
  tag access, and every instantiation copies its full disk.
- **Users, roles and quotas:** RBAC with per-resource ACLs, resource
  quotas, 2FA/TOTP, API tokens and an audit log.
- **Cloud-init** for initial guest configuration (users, SSH keys,
  network, packages).
- **App store:** ready-to-deploy appliances and helper scripts, plus a
  catalogue of official cloud images.
- **PCI and USB passthrough** with an IOMMU/VFIO preflight check.
- **Interface in three languages:** English, Spanish and Catalan.
- **Installation:** multi-distro standalone installer (apt/dnf/pacman)
  with self-signed HTTPS and rollback, a Docker image, deb/rpm packages
  and a command-line client (`webkvm-cli`).

---

[0.1.23-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.23-fix01
[0.1.11]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.11
[0.1.12]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.12
[0.1.19]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.19
[0.1.18-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.18-fix01
[0.1.18]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.18
[0.1.17-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.17-fix01
[0.1.16-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.16-fix01
[0.1.16]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.16
[0.1.15]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.15
[0.1.14]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.14
[0.1.9]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.9
[0.1.8-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.8-fix01
[0.1.8]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.8
[0.1.7]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.7
[0.1.6]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.6
[0.1.5]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.5
[0.1.13]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.13
[0.1.12-fix02]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.12-fix02
[0.1.12-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.12-fix01
[0.1.10]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.10
[0.1.4]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.4
[0.1.3]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.3
[0.1.2-fix2]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.2-fix2
[0.1.2-fix1]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.2-fix1
[0.1.2]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.2
[0.1.1]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.1
[0.1.0]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.0
[0.0.1]: https://github.com/Slaker19/webkvm/releases/tag/v0.0.1
