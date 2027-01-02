# WebKVM on ZimaOS

`docker-compose.yml` is the ZimaOS / CasaOS v2 App Store profile for running WebKVM on ZimaOS alongside native ZVM (`zimaos-virt-management`) without modifying the read-only Buildroot/SquashFS host OS.

## Install from the ZimaOS App Store (recommended)

The easiest way to install WebKVM on ZimaOS is from the App Store; no SSH is needed. Two variants are published:

| Variant | Use it for |
| --- | --- |
| **WebKVM** | QEMU/KVM virtual machines only (`WEBKVM_INCUS_ENABLED=false`). |
| **WebKVM + Incus** | VMs plus Incus/LXC containers. Its `incus-bootstrap` sidecar embeds the validated sysext in the image, installs or updates it automatically (no download or SSH needed), creates `incusbr0` on first start and reports progress in WebKVM's **Status** page. |

1. Install **WebKVM** or **WebKVM + Incus** from the store and wait for the container to become healthy.
2. Open `https://<ZIMAOS-IP>:8443` and accept the self-signed certificate warning.
3. Read the one-time initial password for `admin`. The container log only prints the **path**, not the password:
   - ZimaOS Files app: enable *Show hidden files*, open `/DATA/.webkvm/admin-password.initial` and view its contents.
   - Terminal/SSH: `cat /DATA/.webkvm/admin-password.initial`
   - Through the container: `sudo docker exec "$(sudo docker ps -qf label=com.docker.compose.service=webkvm)" cat /DATA/.webkvm/admin-password.initial`

   The file is removed after the first password change; save the new password in a password manager.
4. Log in as `admin` with that password; WebKVM asks to change it immediately.
5. Create a VM and pick a network: a libvirt NAT network (such as `default` / `virbr0`), a libvirt isolated/L2 network, a host bridge or a physical NIC for `macvtap` (`direct`). For LAN connectivity without creating a bridge on ZimaOS, pick the physical interface (`eth0`) as a `direct`/`macvtap` network (or create a `macvlan` network from *Networks*). WebKVM creates `webkvm-disks` and `webkvm-isos` automatically under `/DATA/WebKVM/pools`; it does not manage the ZimaOS host firewall.

Install only **one** WebKVM variant (both share port `8443` and `/DATA/.webkvm`). When switching between them, keep `/DATA/.webkvm`, `/DATA/WebKVM` and `/DATA/.incus`.

**Upgrading:** the public App Store pins the WebKVM image digest; when a new release is published, update or recreate the app from the store. The store repository is synchronized automatically with the `slaker1908/webkvm:latest` digest (the store index may stay cached for a few minutes). Do not use the in-app updater in Docker: it shows a notice pointing to the App Store (or run `docker compose pull && docker compose up -d` in your own compose folder).

**Upgrading from an old image:** if a locally cached older image or an old container (for example `0.1.23`) is still in use, update/recreate the app from the store instead of reusing it, then confirm the UI footer (or `GET /api/health`) reports the expected version.

## Custom install without the store

```bash
docker compose -f packaging/zimaos/docker-compose.yml up -d
```

- Set `WEBKVM_BIND_ADDR=127.0.0.1` if you only access WebKVM through an SSH tunnel or local reverse proxy.
- Set `WEBKVM_IMAGE=<repo>:<tag>` to pin a specific release or lab image (default: `slaker1908/webkvm:0.1.28-fix01`).
- HTTPS uses a self-signed certificate on port `8443` (`WEBKVM_PORT`).

## What `WEBKVM_ZIMAOS=1` changes

Both App Store variants enable this profile. With the generic compose file, set
`WEBKVM_ZIMAOS=1` in the compose environment and recreate the WebKVM service.
Reload the dashboard after changing the flag. The default is `0`.

The profile hides host firewall, Linux network changes, ZFS, physical disk
changes, host login, host updates, VFIO settings and service restart controls. Existing
interfaces stay visible. Use libvirt or Incus for managed networks. Restore
verification uses a libvirt L2 switch. File browsing in the standard image is
limited to backups identified as containers because VM disks require guestfish.
The profile changes the UI and does not grant privileges or enforce API access.
System backups still require a mounted destination accessible inside the container.

- Connects to ZimaOS's modular libvirt daemons via `LIBVIRT_URI=qemu:///system?mode=direct` and `/run/libvirt:/run/libvirt:ro`.
- Auto-detects ZimaOS's split EDK2 UEFI firmware (`/usr/share/qemu/edk2-x86_64-code.fd` + `/usr/share/qemu/edk2-i386-vars.fd`).
- Uses native networks: discovers existing Linux bridges (including `virbr*`, `incusbr*`), native libvirt networks and Incus networks, and supports L2-only bridges and `macvlan` for Incus and `macvtap` (`direct`) for KVM. Networks WebKVM did not create are shown as external/protected (usable by guests, never edited or deleted from the panel); ZimaOS's management network is protected.
- Disables WebKVM host `nftables` management (`KeepNetworks`, `fwMgr`, `WatchAddresses`, and post-start firewall reapply).
- Stores persistent panel state in `/DATA/.webkvm` and storage pools in `/DATA/WebKVM/pools`.
- Disables Incus/LXC by default (`WEBKVM_INCUS_ENABLED=false`). ZimaOS ships a read-only SquashFS root filesystem without `incus`, `lxc`, `apt`/`dnf`/`pacman`, `/etc/subuid`, `/etc/subgid`, or `newuidmap`. However, a **working optional `systemd-sysext` extension (`webkvm_incus.raw`)** has been validated on ZimaOS 1.8.1 (kernel 6.18.9) and ZimaOS 1.5.4 (kernel 6.12.25) with full cold-reboot and RAUC A/B survival — see "Optional Incus via `systemd-sysext`" below.

In the WebKVM + Incus store profile, Compose waits for the bootstrap health check before starting WebKVM. The helper checks daemon readiness and lists managed networks. On a clean installation, host interfaces such as `eth0` and `docker0` do not prevent creation of `incusbr0`. Existing managed networks are preserved. If setup fails, inspect the bootstrap container logs and `/DATA/.webkvm/incus-bootstrap/status.json` before restarting the app.

## Coexistence with native ZVM

WebKVM and `zimaos-virt-management` share `virtqemud` and `virtstoraged`:

- Storage pools created by WebKVM (`webkvm-disks`, `webkvm-isos`) are visible in ZVM.
- ZVM only lists libvirt domains containing `<x-casaos xmlns="http://casaos.io/XMLSchema/virt-management/info">`, so it leaves WebKVM-only domains untouched.
- WebKVM lists all libvirt domains and stores its own metadata under `https://webvm.local/ns`, preserving ZVM's `<x-casaos>` element verbatim.

## Manual Incus setup (advanced, without the `+ Incus` variant)

The **WebKVM + Incus** store variant performs all of this automatically (embeds `webkvm_incus.raw` in its image, installs/updates the sysext through `incus-bootstrap`, creates `incusbr0`, and shows progress on the Status page). Use these steps only if you run the KVM-only variant or prefer to prepare the host manually from a terminal:

```bash
mkdir -p /DATA/webkvm-incus && cd /DATA/webkvm-incus
for f in webkvm_incus.raw webkvm-install-incus-sysext.sh SHA256SUMS; do
  curl -fLO "https://github.com/Slaker19/webkvm/releases/latest/download/$f"
done
# Optional: keep the third-party notices with any copy you redistribute.
curl -fLO "https://github.com/Slaker19/webkvm/releases/latest/download/webkvm-incus-notices.tar.gz"
sha256sum --check --ignore-missing SHA256SUMS
WEBKVM_INCUS_VERIFY_ONLY=1 bash webkvm-install-incus-sysext.sh
sudo bash webkvm-install-incus-sysext.sh
sudo /usr/lib/webkvm-incus/bin/incus network create incusbr0 --type=bridge ipv4.address=10.188.0.1/24 ipv4.nat=true ipv6.address=none
```

- The installer is named `webkvm-install-incus-sysext.sh` in the release. In this repository the source copy is `packaging/zimaos/install-incus-sysext.sh`; the packaging script publishes it under the `webkvm-` name. `incus-bootstrap.sh` is the script embedded in the image and published as `webkvm-incus-bootstrap.sh`.
- If `incusbr0` already exists, skip the last command and check its subnet with `sudo /usr/lib/webkvm-incus/bin/incus network list`. Do not use `192.168.122.0/24`; that is ZimaOS's `virbr0` network.
- Then install/switch to **WebKVM + Incus** from the store (or set the equivalent `WEBKVM_INCUS_ENABLED=true`, `INCUS_SOCKET=/DATA/.incus/unix.socket`, `/DATA/.incus:/DATA/.incus` and `"server.incus_enabled": true` in `/DATA/.webkvm/config.json`, then restart). If `server.incus_enabled` is still `false`, set it to `true` (or toggle it in Settings) and restart the app.
- After login, containers can use the `incusbr0` network. To check the daemon and instances after a reboot, run `systemctl status webkvm-incus --no-pager` and `sudo HOME=/DATA PATH=/usr/lib/webkvm-incus/bin:$PATH incus list`.

## Notes

- **Nested ZimaOS guest:** if you deploy the `zimaos` installer from WebKVM's App Store onto a `192.168.122.0/24` NAT bridge, the nested ZimaOS creates its own `virbr0` at `192.168.122.1/24` and ignores IPv4 ARP/traffic from the outer `192.168.122.1` gateway (because of `arp_ignore=1` and `rp_filter=1`). Use a bridge on a different IPv4 subnet or connect via IPv6.
- **Snapshots:** shutoff internal disk-only snapshots create, revert, and delete cleanly on ZimaOS (libvirt 10.2.0). External disk-only snapshots taken while running cannot be reverted directly via libvirt's `RevertToSnapshot` (returns HTTP 409).
- **Publishing:** before publishing, test a local image with `WEBKVM_IMAGE`. Only update the store digest after the matching `slaker1908/webkvm:0.1.28-fix01` image is available. A private store can reuse `webkvm-zimaos-compose.yml` directly; keep the image pinned and update the digest/tag when publishing a newer release.

## Optional Incus via `systemd-sysext` (validated on ZimaOS 1.8.1 and 1.5.4)

ZimaOS 1.8.1 ships kernel `6.18.9` and ZimaOS 1.5.4 ships kernel `6.12.25`; both have `CONFIG_USER_NS=y`, `cgroup2`, `CONFIG_VETH=y`, `CONFIG_OVERLAY_FS=y`, `CONFIG_SECURITY_APPARMOR=y` and `systemd-sysext` (the same mechanism ZimaOS uses for ZVM in `/DATA/.extensions/zimaos_zvm.raw`). Crucially, kernel `6.12.25` only enables SquashFS **zlib/gzip** decompression (neither zstd nor xz mount on it), so the extension is built with `-comp gzip` to boot on both generations.

A ~34 MB self-contained extension (`webkvm_incus.raw`, `ID=_any`) bundling `incusd`/`incus` 6.0.5, `lxcfs` 6.0.5, `newuidmap`/`newgidmap`, `nft`, LXC helpers, AppArmor templates, **`apparmor_parser` 5.0.2**, and all 35 shared libraries + `ld-linux-x86-64.so.2` under `/usr/lib/webkvm-incus/` has been validated live on ZimaOS 1.8.1 (kernel `6.18.9`) and ZimaOS 1.5.4 (kernel `6.12.25`), including a real RAUC A→B→A switch across those two different kernel versions (reproducible scripts included in this directory: `build-sysext.sh` and `install-incus-sysext.sh`; the release asset publishes the latter as `webkvm-install-incus-sysext.sh`):

- **Update-safe design:** binaries, libraries, and `ID=_any` live in `/DATA/.extensions/webkvm_incus.raw` (`sda8`). Persistent state lives in `/DATA/.incus` and pools in `/DATA/WebKVM/incus-pools/default` (plus `/DATA/WebKVM/pools/webkvm-incus`). Only two thin unit files (<1 KB) sit in `/etc/systemd/system/` (`After=systemd-sysext.service`, `Before=docker.service`, `ConditionPathExists=/usr/lib/webkvm-incus/bin/incusd`) so `incusd` starts before Docker/WebKVM.
- **Real RAUC A/B validation:** a disposable full clone completed A→B→A with both slots `good`, preserved `/DATA`, recovered the Incus container and regenerated `/etc/subuid`, `/etc/subgid` and `/var/lib/incus`. This was a real bootloader slot switch using byte-compared copies of the known-good slots, not a vendor-signed online upgrade.
- **Self-healing `/etc`:** `prepare.sh` recreates `/etc/subuid`, `/etc/subgid`, `/var/lib/incus -> /DATA/.incus`, and reloads bundled LXC AppArmor profiles on every start. A missing or rejected mandatory profile stops `incusd` instead of failing open. Both `prepare.sh` and `incusd` (via the unit's `PATH=/usr/lib/webkvm-incus/bin:...`) use the **bundled `apparmor_parser` 5.0.2**, because older ZimaOS releases (e.g. 1.5.4) ship parser `3.1.7`, which fails with a syntax error on AppArmor 4/5 rules used by Incus 6.0.5 (`userns,`, `signal (receive),`). Build units are staged inside `$STAGE/usr/lib/systemd/system/` (never written to the build host's `/etc`), and `test-incus-sysext.sh` verifies unit parity, `-comp gzip`, bundled parser and that `build-sysext.sh` never targets host `/etc`.
- **CLI tips on ZimaOS hosts:** `incus` CLI needs a writable `HOME`, so run `sudo HOME=/DATA PATH=/usr/lib/webkvm-incus/bin:$PATH incus list` on ZimaOS versions whose `/root` is on the read-only SquashFS root. Minimal BusyBox containers without an init shutdown handler ignore SIGPWR; stop them with `incus stop --force` or pass an explicit `--timeout` (the Incus CLI default is `--timeout=-1`, i.e. wait forever).
- **Verified installation:** keep `webkvm_incus.raw` beside its release `SHA256SUMS`. The installer refuses a missing, malformed or mismatched checksum and hashes the root-owned temporary copy before activation, closing the copy/install race. `WEBKVM_INCUS_VERIFY_ONLY=1 bash webkvm-install-incus-sysext.sh` checks the download without changing the host; `packaging/zimaos/test-incus-sysext.sh` covers missing, wrong and valid checksums.
- **Install:** run `sudo bash webkvm-install-incus-sysext.sh` with `webkvm_incus.raw` and `SHA256SUMS` in the same directory.
- **Rebuilding from source:** `build-sysext.sh` expects `extract/` (unpacked Incus 6.0.5-8 and dependency `.deb`s, plus the `apparmor` `.deb` matching `libapparmor1` — validated pair: `apparmor`/`libapparmor1` `5.0.2-0ubuntu1~26.04.1` from Ubuntu 26.04) and `tools/usr/bin/patchelf` next to it. Keep the matching `apparmor/copyright` inside `webkvm-incus-notices.tar.gz` (already included in `validated/`). After replacing `validated/`, run `bash packaging/zimaos/test-incus-sysext.sh` and `bash scripts/package-zimaos.sh <outdir>` and validate on real ZimaOS with AppArmor enabled before publishing.
- **To enable on WebKVM:** mount `- /DATA/.incus:/DATA/.incus`, set `WEBKVM_INCUS_ENABLED: "true"`, `INCUS_SOCKET: /DATA/.incus/unix.socket`, and `"server.incus_enabled": true` in `/DATA/.webkvm/config.json`.
- **Network:** create a dedicated bridge and subnet, for example: `sudo /usr/lib/webkvm-incus/bin/incus network create incusbr0 --type=bridge ipv4.address=10.188.0.1/24 ipv4.nat=true ipv6.address=none`. This avoids colliding with ZimaOS's `virbr0` (`192.168.122.1/24`). If `incusbr0` already exists, check it with `sudo /usr/lib/webkvm-incus/bin/incus network list` instead of recreating it.
- **AppArmor stays enabled:** the supported configuration is `WEBKVM_DISABLE_APPARMOR=false` with no `apparmor=0` kernel override. KVM, Incus/LXCFS and all 19 helper apps were exercised with AppArmor in enforce mode; a rejected mandatory Incus profile stops the service rather than disabling protection.
- **Nested Docker:** keep containers unprivileged. `security.nesting` is an explicit opt-in in the deploy dialog (off by default, including administrators); it is required only for apps that run Docker or other nested container runtimes. On ZimaOS 1.8.1, WebKVM deliberately keeps Docker's default `runc`: `crun` can deadlock the 6.18.9 host kernel in `namespace_unlock` and trigger RCU stalls. Beszel installs the hub; pair agents later through **Add System** with their real KEY/TOKEN.
- **Residual risk:** kernels older than 6.12 or future major ZimaOS upgrades that change kernel/AppArmor policy could require rebuilding `webkvm_incus.raw`, without affecting ZimaOS's root filesystem or data in `/DATA/.incus`.

## ZimaOS OTA / RAUC A/B updates — measured limits (tested on a ZimaOS 1.8.1 VM)

Verified on a disposable ZimaOS 1.8.1 lab VM (Proxmox, kernel 6.18.9, 3.1 GiB RAM) installing the **official vendor-signed `zimaos-x86_64-1.8.0.raucb` bundle** into inactive slot B with `rauc install`, booting slot B (1.8.0), and switching back to slot A (1.8.1) with ZimaOS's own `grubenv` switch procedure:

- **What survives both ways (tested OK):** WebKVM container (Docker `restart: unless-stopped`), WebKVM config/users in `/DATA/.webkvm`, the `webkvm_incus` sysext (in `/DATA/.extensions`, bind-mounted at `/var/lib/extensions`), `webkvm-incus` and `lxcfs` services, `incus exec` inside running containers, Incus networks (`bridge` and `macvlan`), libvirt networks (`qa-l2`, `qa-nat`, `default`), VM definitions and DHCP leases. Recovery to a healthy WebKVM API took **~71–82 seconds** after reboot.
- **`kernel` and `rootfs` SquashFS are real A/B slots** (RAUC signature + dm-verity), with GRUB `ORDER`, `A_OK`/`B_OK`, `A_TRY`/`B_TRY` retry counters (`grub.cfg` picks the first slot in `ORDER` with `*_OK=1` and `*_TRY<3`, incrementing `*_TRY` via `save_env`; if no slot qualifies it boots a rescue shell `systemd.unit=recovery.target`). **Automatic slot fallback verified live:** setting `ORDER="B A"` with `B_TRY=3` (slot B retries exhausted, partitions untouched) booted **slot A** automatically. Note that ZimaOS's boot persistence (`casaos-persists`) rewrote `grubenv` after boot keeping `ORDER=B A` and `B_TRY=3` while normalizing `A_TRY=0`, so B keeps being skipped until flags/`ORDER` are updated (or `rauc` marks a slot). On a **fresh install**, slot B partitions are **empty and `boot status: bad`** until a first bundle is installed — GRUB cannot roll back to an unpopulated slot.
- **Rollback is NOT a full-system snapshot — three real shared surfaces do NOT roll back:**
  1. **`/DATA` is shared:** pools, Incus database (`/DATA/.incus`), Docker images/containers and WebKVM state stay at the version/state written by the newer slot. Rolling back the OS does not roll back container databases. (Measured: marker file written in `/DATA` on B still present on A.)
  2. **`/boot` (`sda1`) is a single shared partition:** installing an older bundle into B overwrites `BOOTX64.EFI`, `grub.cfg` and `cmdline.txt`. Rolling back to slot A (1.8.1) still booted with **1.8.0's GRUB and `grub.cfg`** (which ignored `/mnt/boot/cmdline.user.txt` support from 1.8.1). Slot A's kernel/rootfs came back, but not the shared bootloader files.
  3. **`/etc` custom files can carry across slot switches:** after `rauc install` into B, B's first boot runs ZimaOS's pending `/etc` reset/migration, which reset `.etc-state` generation history (`sequence: 1`, single generation in `state.json`). A custom marker written in `/etc` on B was still present when switching back to A. Shared account/network files (`passwd`, `shadow`, NetworkManager connections, machine-id) are always shared by design. Because `build-sysext.sh` and `install-incus-sysext.sh` now ship **identical** unit definitions both in the sysext and `/etc`, Incus keeps its exact configuration even when `/etc` changes.
- **Official `https://ota.zimaos.com` script limits (read from the live script, not executed blindly):**
  - Downloads the `.raucb` (measured `zimaos-x86_64-1.8.1.raucb` = **1,650,054,359 bytes / 1.54 GiB**) into `/tmp/zimaos_upgrade` on **`/tmp` tmpfs (RAM)**. On this 3.1 GiB RAM VM `/tmp` is only **1,623,474,176 bytes** — **smaller than the bundle by ~26.6 MB**, so the official script would fail with no space (or heavy RAM/swap pressure). Hosts with very little RAM should download the bundle to `/DATA` and run `rauc install` from there (RAUC loop-mounts the SquashFS bundle and writes straight to partitions, without extracting into `/tmp`).
  - `DOWNLOAD_TIMEOUT=300` and `MAX_RETRIES=2` (`curl -C -` resumes between attempts) give at most **~10 minutes total download time**: links slower than ~2.8 MB/s (~22 Mbps) to GitHub/OSS time out before fetching 1.65 GB.
  - Channel `stable` advertised on 2026-12-27 is **`1.8.1`** (`STABLE_VERSION="1.8.1"`), so a 1.8.1 host currently has no newer **stable** OTA from that endpoint. `ALPHA_VERSION` is `2.0.0-alpha99`: its GitHub tag URL returns 404, but the official OSS mirror URL in the script serves it (HTTP 200, **1,838,781,459 bytes / 1.71 GiB** — even larger for `/tmp` tmpfs), and the script falls back to OSS. Alpha is a pre-release, not recommended for production.
- **Cross-version alpha upgrade + rollback also verified:** we installed the vendor-signed `2.0.0-alpha99.raucb` from the official OSS mirror into slot B from 1.8.1 (`rauc info` signature OK), booted **`v2.0.0-alpha99`** (still kernel `6.18.9`, AppArmor `Y` with 88 `enforce` profiles, 0 failed systemd units), confirmed `webkvm_incus` sysext merged alongside alpha's new bundled sysext modules, Incus/LXCFS/Docker active, `incus exec` OK, all libvirt/Incus/macvlan networks and VM definitions intact, and rolled back to slot A (1.8.1) in **69 seconds** with networks and autostart states intact.
- **Real kernel-version change tested (`6.18.9` ↔ `6.12.25`):** `1.6.2`, `1.7.1`, `1.8.0`, `1.8.1` and `2.0.0-alpha99` all ship kernel `6.18.9`; **`1.5.4` ships kernel `6.12.25`**. We installed the official vendor-signed `1.5.4.raucb` (signature and dm-verity verified by `rauc`) into slot B from 1.8.1 and switched back to slot A afterwards:
  - WebKVM API reported healthy after **68 s** on both the `6.18.9 → 6.12.25` downgrade and the `6.12.25 → 6.18.9` upgrade, with KVM/libvirt (`default`, `qa-l2`, `qa-nat`) and Incus networks (`qa-inc`, `qa-ct`) and VM definitions intact.
  - The first boot on `1.5.4` exposed **two real compatibility blockers** (the older `zstd` sysext did not merge there), both now fixed in `build-sysext.sh` and verified live on `6.12.25`:
    1. Kernel `6.12.25` cannot mount SquashFS `zstd` (`systemd-sysext`: `Failed to read metadata for image webkvm_incus: Invalid argument`) nor `xz` (`dmesg`: `Filesystem uses "xz" compression. This is not supported`). Switching the image to **`-comp gzip`** merged cleanly on both `6.12.25` and `6.18.9`.
    2. ZimaOS `1.5.4` ships `apparmor_parser` **3.1.7**, which rejected Incus 6.0.5's `lxc-containers` profile (`abstractions/lxc/container-base ... syntax error, unexpected TOK_END_OF_RULE`), tripping the fail-closed `prepare.sh`. Bundling **`apparmor_parser` 5.0.2** inside the sysext fixed both the boot-time load and `incusd`'s per-container profile loads.
  - With the `gzip` + parser-5 `.raw`, ZimaOS `1.5.4` (kernel `6.12.25`) ran with `webkvm_incus` merged, `webkvm-incus`, `lxcfs` and `docker` active, `systemd-sysext.service` not failed (only ZimaOS's own `devmon` and `nvidia-persistenced` fail on QEMU without NVIDIA hardware), AppArmor `Y` with container processes genuinely confined in `(enforce)` (checked via `/proc/<pid>/attr/current` of container processes on the host), and a newly created container ran and was deleted cleanly. Booting back into `1.8.1` (`6.18.9`) with that exact same `.raw` gave **0 failed units**, the same container lifecycle passing and AppArmor `enforce`.
  - `install-incus-sysext.sh` writes its systemd unit files into `/etc/systemd/system` (per-slot `/etc` upper overlay). After an OS update, sysext's own `/usr/lib/systemd/system` units (identical) remain active if `/etc` is reset.

## Release files

Download `webkvm-zimaos-compose.yml` from the matching release. For optional
Incus support, download `webkvm_incus.raw`, `webkvm-install-incus-sysext.sh`
and `SHA256SUMS` into one directory. Verify the files before running the installer.
`webkvm-incus-notices.tar.gz` carries the license and copyright notices of the
Ubuntu packages bundled into the extension; keep it with the image when
redistributing it.

```bash
sha256sum --check --ignore-missing SHA256SUMS
WEBKVM_INCUS_VERIFY_ONLY=1 bash webkvm-install-incus-sysext.sh
sudo bash webkvm-install-incus-sysext.sh
```

The release job copies the tested image from `validated/` after checking its
digest. Keep rebuilds in a separate directory. Replace the image and checksum
together only after validating the new extension on ZimaOS with AppArmor enabled.
