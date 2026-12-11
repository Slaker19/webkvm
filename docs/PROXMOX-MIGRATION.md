# Migrating guests from Proxmox VE

WebKVM can pull a QEMU VM or an LXC container out of a Proxmox VE node and
create it locally. The server does the transfer, so the archive never travels
through the browser.

## How it works

| Step | Where | What |
|---|---|---|
| Inventory, configuration | Proxmox API, token | `GET /cluster/resources`, `GET /nodes/{node}/{qemu,lxc}/{vmid}/config` |
| Backup | SSH | `vzdump --dumpdir <tmp> --compress zstd` |
| VM extraction | SSH | `vma extract`, then `qemu-img convert -O qcow2` per disk |
| Transfer | SSH/SFTP | the qcow2 files, one by one |
| Container transfer | SSH/SFTP | the `vzdump-lxc-*.tar.zst` as produced |
| Import | WebKVM | `ImportDomain` (same path as a native restore) |

The Proxmox API has no endpoint that hands back a backup archive, which is why
the bytes move over SSH.

## Connecting a node (the easy way)

**Migración** in the sidebar (its own section, admin only) asks for two things:
the node's address and its root password. The wizard then does the rest, one visible check at a time:

1. Reachability on 22 and 8006.
2. SSH login, plus `pveversion` to prove the host really is Proxmox VE.
3. The host key fingerprint, which you confirm once. It is taken from the
   connection itself and pinned in WebKVM's `known_hosts`. To compare it on the
   node, run `for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$f"; done`
   and use the line whose key type the wizard shows.
4. WebKVM's cluster SSH key is appended to `root`'s `authorized_keys` (only if
   it is not already there), then the wizard logs in with it to prove it works.
5. A least-privilege role, user and API token are created with `pveum`
   (`VM.Audit`, `VM.Backup`, `Datastore.Audit`, `Datastore.AllocateSpace`,
   `Sys.Audit`), and the inventory is read with that token as the final check.
   The API certificate is pinned at that moment too, so the API calls are
   verified without trusting an unknown CA. If the node later regenerates its
   certificate (`pvecm updatecerts`), reconnect it.

What it creates, so you can review or remove it:

| Object | Name |
|---|---|
| role | `WebKVMMigrate` |
| user | `webkvm-migrate@pve` |
| token | `webkvm-migrate@pve!migrate` (no privilege separation) |
| authorised key | WebKVM's cluster key in `/root/.ssh/authorized_keys` |

**Disconnect** in the same dialog deletes the token, the user, the role and the
authorised key, and forgets the stored connection. The password is used only
during those steps: it is never stored and never logged.

The connection is saved in `<data-dir>/pve-connection.json` with `0600`
permissions, so after connecting once the dialog only asks which guest to
import.

> The host key is pinned by the wizard, not with `ssh-keyscan`. A bare
> `ssh-keyscan` also probes the `sk-*` (hardware token) key types, the node
> rejects those probes, and a fail2ban jail on the node counts them and can ban
> the WebKVM server.

## Connecting a node manually (advanced)

Use this when you do not want to hand the root password to WebKVM.

### 1. A Proxmox API token

```sh
pveum role add WebKVMMigrate -privs "VM.Audit VM.Backup Datastore.Audit Datastore.AllocateSpace Sys.Audit"
pveum user add webkvm-migrate@pve
pveum acl modify / --users 'webkvm-migrate@pve' --roles WebKVMMigrate --propagate 1
pveum user token add webkvm-migrate@pve migrate --privsep 0
```

The token value is printed once. `Datastore.Audit` and
`Datastore.AllocateSpace` are needed by `vzdump`; if you restrict them, scope
them to the storage the guest uses.

> A token created with `--privsep 1` that carries its own ACLs is **not**
> honoured by the node: the API still answers `403 Permission check failed`
> even with the role granted directly on `/vms/<id>`. Use `--privsep 0`.

### 2. SSH access from the WebKVM server

The WebKVM host must reach the node as `root` (or a user allowed to run
`vzdump`, `vma`, `qemu-img` and write to `/var/tmp`). By default it uses its own
cluster key (`<data-dir>/cluster-ssh/id_ed25519`, the one shown in
**Nodes → cluster access**); authorise its public key on the node once:

```sh
echo 'ssh-ed25519 AAAA… webkvm' >> /root/.ssh/authorized_keys
```

A dedicated key is also supported: create it and pass its absolute path in the
form or with `--ssh-key`.

The host key is verified. Add every key type the node offers, because this
client may negotiate a different one than OpenSSH did:

```sh
ssh-keyscan -t rsa -t ecdsa -t ed25519 pve >> /root/.ssh/known_hosts
```

## From the web UI

**Migración**. The page has two parts: the prepared nodes and the guests of the
selected node.

**Connecting a node** opens a four-step wizard. First you choose how: with the
root password (the recommended path; WebKVM checks the node, authorises its
key, creates the token and never stores the password), with a token and key you
already have, or by preparing the node by hand, in which case the page shows
the `pveum` commands and the cluster public key to copy. Then you enter the
details, WebKVM checks the node and shows its Proxmox version and host
fingerprint, and on confirming it lists what it created: role, user, token,
authorised key, pinned fingerprint and certificate. A failure names the step
that failed.

The details step has a *Buscar en la red* button: it scans the server's local
network on port 8006 and offers the Proxmox nodes it finds. It is a real scan,
administrators only, and an IDS on the network will see it.

**Importing a guest**. Tick one or several in the table, choose the shared
options (pool, network, mode, keep MAC, autostart) and, if needed, a temporary
directory other than `/var/tmp`. Before migrating, the page checks space, node
tools, pool, name and network for each guest; if any line fails, Import is
disabled and says which. Imports run one at a time; a failure does not stop the
rest and can be retried. When the run ends, a report separates what was created,
what was not migrated (snapshots, EFI variables, TPM) and the failures.

The page keeps every connected node in a list with its own *Comprobar* and
*Desconectar*, so a second node does not replace the first. There is also a
*Migrar desde Proxmox* button on the empty VM list that opens the same page.

## From the CLI

After the wizard has connected a node, the CLI reuses that connection:

```sh
webkvm-cli pve list
webkvm-cli pve preflight --host 192.0.2.10 --vmid 118 --type qemu --name my-vm --pool webkvm-disks --network br0
webkvm-cli pve import --vmid 118 --type qemu --name my-vm --pool webkvm-disks --network br0
webkvm-cli pve discover
```

`pve discover` asks the server for the Proxmox nodes on its network.
`pve preflight` runs the same checks as the page and exits 1 when one fails, so
a script can gate on it. `--temp-dir` moves the node's temporary directory away
from `/var/tmp`.

With your own credentials, add `--host`, `--token-id` and `--token-secret`
(and `--ssh-key` if the node does not trust the cluster key).

`--type lxc` for a container. `--mode stop` shuts the guest down for the backup
instead of the default `snapshot` (live, no downtime). `--keep-mac` preserves
the original MAC address. `--insecure` also stops verifying the Proxmox TLS
certificate, as it does for the WebKVM API.

## What is migrated

- vCPU, RAM, disks with their bus (sata, scsi, virtio, ide) and order
- Machine type (`pc`/`q35`), UEFI firmware, video model, RTC clock
- One NIC per Proxmox interface, all attached to the network you choose
- Guest agent channel, autostart, description and tags
- TPM device (fresh state)

## What is not migrated

- **Snapshots.** `vzdump` excludes them by design. The importer warns with the
  count found on the source.
- **EFI variables.** The VM gets new ones; secure boot configuration is not
  carried over.
- **TPM state.** A fresh empty TPM is created: BitLocker keys and sealed
  secrets are lost.
- **Container mount points (`mpN`)**, features, and unprivileged mapping.
- **PCI/USB passthrough, `args`, `hookscript`.**
- **MAC addresses** unless you ask for them (duplicates in the destination
  network are worse than new ones).
- **CPU model**: the destination uses `host-passthrough`.

## After migrating a container

A container that does not run systemd (an Alpine template, for instance) does
not answer a graceful shutdown once it lives in Incus, so WebKVM's `stop` times
out and the delete is refused while it is running. Use the force stop
(`webkvm-cli vms forceoff <name>`, or the forced stop in the UI) and delete it
afterwards.

## Space

The node needs room for the archive, the extracted raw disks and the converted
qcow2 at the same time: roughly twice the sum of the guest's disk sizes. The
migration checks free space in `/var/tmp` before starting and refuses with the
amount it needs. If the node's root filesystem is small, point it elsewhere with
`--temp-dir` or the field on the page: the check follows that path. The
temporary directory is removed on success and on failure, including a cancelled
request.
