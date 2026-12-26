# WebKVM on ZimaOS

`docker-compose.yml` is the ZimaOS / CasaOS v2 App Store profile for running WebKVM on ZimaOS alongside native ZVM (`zimaos-virt-management`) without modifying the read-only Buildroot/SquashFS host OS.

## What `WEBKVM_ZIMAOS=1` changes

- Connects to ZimaOS's modular libvirt daemons via `LIBVIRT_URI=qemu:///system?mode=direct` and `/run/libvirt:/run/libvirt:ro`.
- Auto-detects ZimaOS's split EDK2 UEFI firmware (`/usr/share/qemu/edk2-x86_64-code.fd` + `/usr/share/qemu/edk2-i386-vars.fd`).
- Exposes only ZimaOS's default `virbr0` bridge and protects it from edits or deletion.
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

## Notes

- **Nested ZimaOS guest:** if you deploy the `zimaos` installer from WebKVM's App Store onto a `192.168.122.0/24` NAT bridge, the nested ZimaOS creates its own `virbr0` at `192.168.122.1/24` and ignores IPv4 ARP/traffic from the outer `192.168.122.1` gateway (because of `arp_ignore=1` and `rp_filter=1`). Use a bridge on a different IPv4 subnet or connect via IPv6.
- **Snapshots:** shutoff internal disk-only snapshots create, revert, and delete cleanly on ZimaOS (libvirt 10.2.0). External disk-only snapshots taken while running cannot be reverted directly via libvirt's `RevertToSnapshot` (returns HTTP 409).
- **Publishing:** do not submit `x-casaos` to the official ZimaOS/CasaOS App Store until a matching image tag (`0.1.24`) is published to Docker Hub (`slaker1908/webkvm`).

## Optional Incus via `systemd-sysext` (validated on ZimaOS 1.8.1)

ZimaOS 1.8.1 ships kernel `6.18.9` with `CONFIG_USER_NS=y`, `cgroup2`, `CONFIG_VETH=y`, `CONFIG_OVERLAY_FS=y`, `CONFIG_SQUASHFS_ZSTD=y`, `CONFIG_SECURITY_APPARMOR=y`, and `systemd-sysext` (the same mechanism ZimaOS uses for ZVM in `/DATA/.extensions/zimaos_zvm.raw`).

A 29 MB self-contained extension (`webkvm_incus.raw`, `ID=_any`) bundling `incusd`/`incus` 6.0.5, `lxcfs` 6.0.5, `newuidmap`/`newgidmap`, `nft`, LXC helpers, AppArmor templates, and all 33 shared libraries + `ld-linux-x86-64.so.2` under `/usr/lib/webkvm-incus/` has been validated on ZimaOS 1.8.1 (reproducible scripts included in this directory: `build-sysext.sh` and `install-incus-sysext.sh`):

- **Update-safe design:** binaries, libraries, and `ID=_any` live in `/DATA/.extensions/webkvm_incus.raw` (`sda8`). Persistent state lives in `/DATA/.incus` and pools in `/DATA/WebKVM/incus-pools/default` (plus `/DATA/WebKVM/pools/webkvm-incus`). Only two thin unit files (<1 KB) sit in `/etc/systemd/system/` (`After=systemd-sysext.service`, `Before=docker.service`, `ConditionPathExists=/usr/lib/webkvm-incus/bin/incusd`) so `incusd` starts before Docker/WebKVM.
- **Real RAUC A/B validation:** a disposable full clone completed A→B→A with both slots `good`, preserved `/DATA`, recovered the Incus container and regenerated `/etc/subuid`, `/etc/subgid` and `/var/lib/incus`. This was a real bootloader slot switch using byte-compared copies of the known-good slots, not a vendor-signed online upgrade.
- **Self-healing `/etc`:** `prepare.sh` recreates `/etc/subuid`, `/etc/subgid`, `/var/lib/incus -> /DATA/.incus`, and reloads bundled LXC AppArmor profiles on every start. A missing or rejected mandatory profile stops `incusd` instead of failing open.
- **Verified installation:** keep `webkvm_incus.raw` beside its release `SHA256SUMS`. The installer refuses a missing, malformed or mismatched checksum and hashes the root-owned temporary copy before activation, closing the copy/install race. `WEBKVM_INCUS_VERIFY_ONLY=1 ./install-incus-sysext.sh` checks the download without changing the host; `packaging/zimaos/test-incus-sysext.sh` covers missing, wrong and valid checksums.
- **Install:** run `sudo ./install-incus-sysext.sh` with `webkvm_incus.raw` and `SHA256SUMS` in the same directory.
- **To enable on WebKVM:** mount `- /DATA/.incus:/DATA/.incus`, set `WEBKVM_INCUS_ENABLED: "true"`, `INCUS_SOCKET: /DATA/.incus/unix.socket`, and `"server.incus_enabled": true` in `/DATA/.webkvm/config.json`.
- **Network:** use a dedicated subnet such as `incusbr0` (`10.188.0.1/24`) to avoid colliding with ZimaOS's `virbr0` (`192.168.122.1/24`).
- **AppArmor stays enabled:** the supported configuration is `WEBKVM_DISABLE_APPARMOR=false` with no `apparmor=0` kernel override. KVM, Incus/LXCFS and all 19 helper apps were exercised with AppArmor in enforce mode; a rejected mandatory Incus profile stops the service rather than disabling protection.
- **Nested Docker:** keep containers unprivileged. `security.nesting` is an explicit opt-in in the deploy dialog (off by default, including administrators); it is required only for apps that run Docker or other nested container runtimes. On ZimaOS 1.8.1, WebKVM deliberately keeps Docker's default `runc`: `crun` can deadlock the 6.18.9 host kernel in `namespace_unlock` and trigger RCU stalls. Beszel installs the hub; pair agents later through **Add System** with their real KEY/TOKEN.
- **Residual risk:** a future major ZimaOS upgrade that changes kernel/AppArmor policy could require rebuilding `webkvm_incus.raw`, without affecting ZimaOS's root filesystem or data in `/DATA/.incus`.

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
