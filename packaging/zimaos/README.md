# WebKVM on ZimaOS

`docker-compose.yml` is the ZimaOS / CasaOS v2 App Store profile for running WebKVM on ZimaOS alongside native ZVM (`zimaos-virt-management`) without modifying the read-only Buildroot/SquashFS host OS.

## What `WEBKVM_ZIMAOS=1` changes

- Connects to ZimaOS's modular libvirt daemons via `LIBVIRT_URI=qemu:///system?mode=direct` and `/run/libvirt:/run/libvirt:ro`.
- Auto-detects ZimaOS's split EDK2 UEFI firmware (`/usr/share/qemu/edk2-x86_64-code.fd` + `/usr/share/qemu/edk2-i386-vars.fd`).
- Uses native networks: discovers existing Linux bridges (including `virbr*`, `incusbr*`), native libvirt networks and Incus networks, and supports L2-only bridges and `macvlan` for Incus and `macvtap` (`direct`) for KVM. Networks WebKVM did not create are shown as external/protected (usable by guests, never edited or deleted from the panel); ZimaOS's management network is protected.
- Disables WebKVM host `nftables` management (`KeepNetworks`, `fwMgr`, `WatchAddresses`, and post-start firewall reapply).
- Stores persistent panel state in `/DATA/.webkvm` and storage pools in `/DATA/WebKVM/pools`.
- Disables Incus/LXC by default (`WEBKVM_INCUS_ENABLED=false`). ZimaOS ships a read-only SquashFS root filesystem without `incus`, `lxc`, `apt`/`dnf`/`pacman`, `/etc/subuid`, `/etc/subgid`, or `newuidmap`. However, a **working optional `systemd-sysext` extension (`webkvm_incus.raw`)** has been validated on ZimaOS 1.8.1 (kernel 6.18.9) with full cold-reboot survival — see "Optional Incus via `systemd-sysext`" below.

## Coexistence with native ZVM

WebKVM and `zimaos-virt-management` share `virtqemud` and `virtstoraged`:

- Storage pools created by WebKVM (`webkvm-disks`, `webkvm-isos`) are visible in ZVM.
- ZVM only lists libvirt domains containing `<x-casaos xmlns="http://casaos.io/XMLSchema/virt-management/info">`, so it leaves WebKVM-only domains untouched.
- WebKVM lists all libvirt domains and stores its own metadata under `https://webvm.local/ns`, preserving ZVM's `<x-casaos>` element verbatim.

## Quick start (Custom Install)

```bash
docker compose -f packaging/zimaos/docker-compose.yml up -d
```

- Set `WEBKVM_BIND_ADDR=127.0.0.1` if you only access WebKVM through an SSH tunnel or local reverse proxy.
- Set `WEBKVM_IMAGE=<repo>:<tag>` to pin a specific release or lab image (default: `slaker1908/webkvm:0.1.24`).
- HTTPS uses a self-signed certificate on port `8443` (`WEBKVM_PORT`).

## Install from a ZimaOS store (end-user guide, KVM only)

The `webkvm-zimaos-compose.yml` asset includes the `x-casaos` block for ZimaOS/CasaOS v2 stores. A user who installs **WebKVM** from the store does not need SSH for the KVM-only variant:

1. Install **WebKVM** (not the `+ Incus` variant) from the store and wait for the container to become healthy.
2. Open `https://<ZIMAOS-IP>:8443` and accept the self-signed certificate warning.
3. Read the one-time initial password for `admin`. The container log only prints the **path**, not the password:
   - ZimaOS Files app: enable *Show hidden files*, open `/DATA/.webkvm/admin-password.initial` and view its contents.
   - Terminal/SSH: `cat /DATA/.webkvm/admin-password.initial`
   - Through the container: `sudo docker exec "$(sudo docker ps -qf label=com.docker.compose.service=webkvm)" cat /DATA/.webkvm/admin-password.initial`

   The file is removed after the first password change; save the new password in a password manager.
4. Log in as `admin` with that password; WebKVM asks to change it immediately.
5. Create a VM and pick a network: a libvirt NAT network (such as `default` / `virbr0`), a libvirt isolated/L2 network, a host bridge or a physical NIC for `macvtap` (`direct`). For LAN connectivity without creating a bridge on ZimaOS, pick the physical interface (`eth0`) as a `direct`/`macvtap` network (or create an Incus `macvlan` network from *Networks*). WebKVM creates `webkvm-disks` and `webkvm-isos` automatically under `/DATA/WebKVM/pools`; it does not manage the ZimaOS host firewall.

**Upgrading from an old image:** the Compose profile and the public store pin WebKVM `0.1.24` (Docker Hub: `slaker1908/webkvm:0.1.24`, digest `sha256:44e83d6cee7a402d488acab42ed2a3942a05521d8b43ef6f04d5bd52e29c99c8`). If a locally cached older image or an old container (for example `0.1.23`) is still in use, update/recreate the app from the store instead of reusing it, then confirm the UI footer (or `GET /api/health`) reports `0.1.24`. Do not use the in-app updater in Docker.

## Full one-time Incus setup (copy and paste)

Choose the **WebKVM + Incus** variant in the store only **after** this one-time host setup on ZimaOS 1.8.1. This installs the signed-off extension and creates a dedicated Incus bridge; it needs terminal/SSH only once:

```bash
mkdir -p /DATA/webkvm-incus && cd /DATA/webkvm-incus
for f in webkvm_incus.raw webkvm-install-incus-sysext.sh SHA256SUMS; do
  curl -fLO "https://github.com/Slaker19/webkvm/releases/download/v0.1.24/$f"
done
# Optional: keep the third-party notices with any copy you redistribute.
curl -fLO "https://github.com/Slaker19/webkvm/releases/download/v0.1.24/webkvm-incus-notices.tar.gz"
sha256sum --check --ignore-missing SHA256SUMS
WEBKVM_INCUS_VERIFY_ONLY=1 bash webkvm-install-incus-sysext.sh
sudo bash webkvm-install-incus-sysext.sh
sudo /usr/lib/webkvm-incus/bin/incus network create incusbr0 --type=bridge ipv4.address=10.188.0.1/24 ipv4.nat=true ipv6.address=none
```

- The installer is named `webkvm-install-incus-sysext.sh` in the release. In this repository the source copy is `packaging/zimaos/install-incus-sysext.sh`; the packaging script publishes it under the `webkvm-` name.
- If `incusbr0` already exists, skip the last command and check its subnet with `sudo /usr/lib/webkvm-incus/bin/incus network list`. Do not use `192.168.122.0/24`; that is ZimaOS's `virbr0` network.
- Install **WebKVM + Incus** from the store now. If WebKVM was already installed without Incus, switch to the `+ Incus` variant keeping `/DATA/.webkvm` and `/DATA/WebKVM`; the Compose adds `/DATA/.incus:/DATA/.incus`, `WEBKVM_INCUS_ENABLED=true` and `INCUS_SOCKET=/DATA/.incus/unix.socket`. If `server.incus_enabled` is still `false` in `/DATA/.webkvm/config.json`, set it to `true` (or toggle it in Settings) and restart the app.
- After login, containers can use the `incusbr0` network. To check the daemon and instances after a reboot, run `systemctl status webkvm-incus --no-pager` and `sudo /usr/lib/webkvm-incus/bin/incus list`.

## Notes

- **Nested ZimaOS guest:** if you deploy the `zimaos` installer from WebKVM's App Store onto a `192.168.122.0/24` NAT bridge, the nested ZimaOS creates its own `virbr0` at `192.168.122.1/24` and ignores IPv4 ARP/traffic from the outer `192.168.122.1` gateway (because of `arp_ignore=1` and `rp_filter=1`). Use a bridge on a different IPv4 subnet or connect via IPv6.
- **Snapshots:** shutoff internal disk-only snapshots create, revert, and delete cleanly on ZimaOS (libvirt 10.2.0). External disk-only snapshots taken while running cannot be reverted directly via libvirt's `RevertToSnapshot` (returns HTTP 409).
- **Publishing:** the matching image tag `0.1.24` is published on Docker Hub (`slaker1908/webkvm`). A private store can reuse `webkvm-zimaos-compose.yml` directly; keep the image pinned and update the digest/tag when publishing a newer release.

## Optional Incus via `systemd-sysext` (validated on ZimaOS 1.8.1)

ZimaOS 1.8.1 ships kernel `6.18.9` with `CONFIG_USER_NS=y`, `cgroup2`, `CONFIG_VETH=y`, `CONFIG_OVERLAY_FS=y`, `CONFIG_SQUASHFS_ZSTD=y`, `CONFIG_SECURITY_APPARMOR=y`, and `systemd-sysext` (the same mechanism ZimaOS uses for ZVM in `/DATA/.extensions/zimaos_zvm.raw`).

A 29 MB self-contained extension (`webkvm_incus.raw`, `ID=_any`) bundling `incusd`/`incus` 6.0.5, `lxcfs` 6.0.5, `newuidmap`/`newgidmap`, `nft`, LXC helpers, AppArmor templates, and all 33 shared libraries + `ld-linux-x86-64.so.2` under `/usr/lib/webkvm-incus/` has been validated on ZimaOS 1.8.1 (reproducible scripts included in this directory: `build-sysext.sh` and `install-incus-sysext.sh`; the release asset publishes the latter as `webkvm-install-incus-sysext.sh`):

- **Update-safe design:** binaries, libraries, and `ID=_any` live in `/DATA/.extensions/webkvm_incus.raw` (`sda8`). Persistent state lives in `/DATA/.incus` and pools in `/DATA/WebKVM/incus-pools/default` (plus `/DATA/WebKVM/pools/webkvm-incus`). Only two thin unit files (<1 KB) sit in `/etc/systemd/system/` (`After=systemd-sysext.service`, `Before=docker.service`, `ConditionPathExists=/usr/lib/webkvm-incus/bin/incusd`) so `incusd` starts before Docker/WebKVM.
- **Real RAUC A/B validation:** a disposable full clone completed A→B→A with both slots `good`, preserved `/DATA`, recovered the Incus container and regenerated `/etc/subuid`, `/etc/subgid` and `/var/lib/incus`. This was a real bootloader slot switch using byte-compared copies of the known-good slots, not a vendor-signed online upgrade.
- **Self-healing `/etc`:** `prepare.sh` recreates `/etc/subuid`, `/etc/subgid`, `/var/lib/incus -> /DATA/.incus`, and reloads bundled LXC AppArmor profiles on every start. A missing or rejected mandatory profile stops `incusd` instead of failing open.
- **Verified installation:** keep `webkvm_incus.raw` beside its release `SHA256SUMS`. The installer refuses a missing, malformed or mismatched checksum and hashes the root-owned temporary copy before activation, closing the copy/install race. `WEBKVM_INCUS_VERIFY_ONLY=1 bash webkvm-install-incus-sysext.sh` checks the download without changing the host; `packaging/zimaos/test-incus-sysext.sh` covers missing, wrong and valid checksums.
- **Install:** run `sudo bash webkvm-install-incus-sysext.sh` with `webkvm_incus.raw` and `SHA256SUMS` in the same directory.
- **To enable on WebKVM:** mount `- /DATA/.incus:/DATA/.incus`, set `WEBKVM_INCUS_ENABLED: "true"`, `INCUS_SOCKET: /DATA/.incus/unix.socket`, and `"server.incus_enabled": true` in `/DATA/.webkvm/config.json`.
- **Network:** create a dedicated bridge and subnet, for example: `sudo /usr/lib/webkvm-incus/bin/incus network create incusbr0 --type=bridge ipv4.address=10.188.0.1/24 ipv4.nat=true ipv6.address=none`. This avoids colliding with ZimaOS's `virbr0` (`192.168.122.1/24`). If `incusbr0` already exists, check it with `sudo /usr/lib/webkvm-incus/bin/incus network list` instead of recreating it.
- **AppArmor stays enabled:** the supported configuration is `WEBKVM_DISABLE_APPARMOR=false` with no `apparmor=0` kernel override. KVM, Incus/LXCFS and all 19 helper apps were exercised with AppArmor in enforce mode; a rejected mandatory Incus profile stops the service rather than disabling protection.
- **Nested Docker:** keep containers unprivileged. `security.nesting` is an explicit opt-in in the deploy dialog (off by default, including administrators); it is required only for apps that run Docker or other nested container runtimes. On ZimaOS 1.8.1, WebKVM deliberately keeps Docker's default `runc`: `crun` can deadlock the 6.18.9 host kernel in `namespace_unlock` and trigger RCU stalls. Beszel installs the hub; pair agents later through **Add System** with their real KEY/TOKEN.
- **Residual risk:** a future major ZimaOS upgrade that changes kernel/AppArmor policy could require rebuilding `webkvm_incus.raw`, without affecting ZimaOS's root filesystem or data in `/DATA/.incus`.

## ZimaOS OTA / RAUC A/B updates — measured limits (tested on a ZimaOS 1.8.1 VM)

Verified on a disposable ZimaOS 1.8.1 lab VM (Proxmox, kernel 6.18.9, 3.1 GiB RAM) installing the **official vendor-signed `zimaos-x86_64-1.8.0.raucb` bundle** into inactive slot B with `rauc install`, booting slot B (1.8.0), and switching back to slot A (1.8.1) with ZimaOS's own `grubenv` switch procedure:

- **What survives both ways (tested OK):** WebKVM container (Docker `restart: unless-stopped`), WebKVM config/users in `/DATA/.webkvm`, the `webkvm_incus` sysext (in `/DATA/.extensions`, bind-mounted at `/var/lib/extensions`), `webkvm-incus` and `lxcfs` services, `incus exec` inside running containers, Incus networks (`bridge` and `macvlan`), libvirt networks (`qa-l2`, `qa-nat`, `default`), VM definitions and DHCP leases. Recovery to a healthy WebKVM API took **~71–82 seconds** after reboot.
- **`kernel` and `rootfs` SquashFS are real A/B slots** (RAUC signature + dm-verity), with GRUB `ORDER`, `A_OK`/`B_OK`, `A_TRY`/`B_TRY` retry counters (`grub.cfg` falls back to the other slot after 3 failed boots). On a **fresh install**, slot B partitions are **empty and `boot status: bad`** until a first bundle is installed — GRUB cannot roll back to an unpopulated slot.
- **Rollback is NOT a full-system snapshot — three real shared surfaces do NOT roll back:**
  1. **`/DATA` is shared:** pools, Incus database (`/DATA/.incus`), Docker images/containers and WebKVM state stay at the version/state written by the newer slot. Rolling back the OS does not roll back container databases. (Measured: marker file written in `/DATA` on B still present on A.)
  2. **`/boot` (`sda1`) is a single shared partition:** installing an older bundle into B overwrites `BOOTX64.EFI`, `grub.cfg` and `cmdline.txt`. Rolling back to slot A (1.8.1) still booted with **1.8.0's GRUB and `grub.cfg`** (which ignored `/mnt/boot/cmdline.user.txt` support from 1.8.1). Slot A's kernel/rootfs came back, but not the shared bootloader files.
  3. **`/etc` custom files can carry across slot switches:** after `rauc install` into B, B's first boot runs ZimaOS's pending `/etc` reset/migration, which reset `.etc-state` generation history (`sequence: 1`, single generation in `state.json`). A custom marker written in `/etc` on B was still present when switching back to A. Shared account/network files (`passwd`, `shadow`, NetworkManager connections, machine-id) are always shared by design. Because `build-sysext.sh` and `install-incus-sysext.sh` now ship **identical** unit definitions both in the sysext and `/etc`, Incus keeps its exact configuration even when `/etc` changes.
- **Official `https://ota.zimaos.com` script limits (read from the live script, not executed blindly):**
  - Downloads the `.raucb` (measured `zimaos-x86_64-1.8.1.raucb` = **1,650,054,359 bytes / 1.54 GiB**) into `/tmp/zimaos_upgrade` on **`/tmp` tmpfs (RAM)**. On this 3.1 GiB RAM VM `/tmp` is only **1,623,474,176 bytes** — **smaller than the bundle by ~26.6 MB**, so the official script would fail with no space (or heavy RAM/swap pressure). Hosts with very little RAM should download the bundle to `/DATA` and run `rauc install` from there (RAUC loop-mounts the SquashFS bundle and writes straight to partitions, without extracting into `/tmp`).
  - `DOWNLOAD_TIMEOUT=300` and `MAX_RETRIES=2` (`curl -C -` resumes between attempts) give at most **~10 minutes total download time**: links slower than ~2.8 MB/s (~22 Mbps) to GitHub/OSS time out before fetching 1.65 GB.
  - Channel `stable` advertised on 2026-12-27 is **`1.8.1`** (`STABLE_VERSION="1.8.1"`), so a 1.8.1 host currently has no newer **stable** OTA from that endpoint. `ALPHA_VERSION` is `2.0.0-alpha99`: its GitHub tag URL returns 404, but the official OSS mirror URL in the script serves it (HTTP 200, **1,838,781,459 bytes / 1.71 GiB** — even larger for `/tmp` tmpfs), and the script falls back to OSS. Alpha is a pre-release, not recommended for production.
- **Cross-version alpha upgrade + rollback also verified:** we installed the vendor-signed `2.0.0-alpha99.raucb` from the official OSS mirror into slot B from 1.8.1 (`rauc info` signature OK), booted **`v2.0.0-alpha99`** (still kernel `6.18.9`, AppArmor `Y` with 88 `enforce` profiles, 0 failed systemd units), confirmed `webkvm_incus` sysext merged alongside alpha's new bundled sysext modules, Incus/LXCFS/Docker active, `incus exec` OK, all libvirt/Incus/macvlan networks and VM definitions intact, and rolled back to slot A (1.8.1) in **69 seconds** with networks and autostart states intact. Because both alpha and stable use kernel `6.18.9`, an update changing the kernel version is still untested.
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
