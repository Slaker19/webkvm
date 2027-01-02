# HA cluster runbook

Operator guide for WebKVM's optional Cluster/HA feature: installing the
stack, creating the cluster, fencing, managed SSH access to other nodes,
opening and editing VMs from any node, and HA per workload (KVM and Incus).

Evidence labels used in this document:

- **measured** — observed in a private test environment; not a production capacity claim.
- **simulated only** — covered by unit tests, mocks or a temporary CIB copy.
- **not tested live** — implemented and reviewed, never run on a real node.

Companion guide: [GUIDED-VALIDATION.md](GUIDED-VALIDATION.md) (step-by-step UI
checklist for the operator). Spanish version: [HA-CLUSTER.es.md](HA-CLUSTER.es.md).

## Contents

1. [Choose your path](#1-choose-your-path)
2. [Supported distributions](#2-supported-distributions)
3. [Install the dependencies](#3-install-the-dependencies)
4. [Create the cluster from the panel](#4-create-the-cluster-from-the-panel)
5. [Fencing](#5-fencing)
6. [Managed SSH access for remote KVM nodes](#6-managed-ssh-access-for-remote-kvm-nodes)
7. [Open and edit VMs and Incus from any node](#7-open-and-edit-vms-and-incus-from-any-node)
8. [HA per workload (KVM and Incus)](#8-ha-per-workload-kvm-and-incus)
9. [Validation results](#9-validation-results)
10. [Known limits and what is not validated live](#10-known-limits-and-what-is-not-validated-live)
11. [Troubleshooting](#11-troubleshooting)
12. [Reference topology and day-2 operations](#12-reference-topology-and-day-2-operations)

## 1. Choose your path

| | EASY (UI wizard) | ADVANCED (manual commands) |
|---|---|---|
| Dependencies | Nodes page, card "Cluster & HA dependencies", button "Install cluster/HA dependencies" | `webkvm-cli ha deps ...` or `webkvm-ha-stack` |
| Cluster | Nodes page, wizard "Create the cluster" (Easy mode) | `pcs host auth`, `pcs cluster setup`, `pcs stonith sbd enable` by hand |
| SSH to other nodes | Card "Cluster access (managed SSH)" | `ssh-keygen` / `authorized_keys` by hand, then register the node |
| HA per workload | Switch "High availability" on a VM or container, panel "HA workloads" | `pcs` against the CIB (see section 12) |

Both cards and the wizard also have an Advanced mode (package list, optional
layers, two-node clusters, extra fencing). Pick one path per cluster; do not
mix UI-created resources (`ha-kvm-*`, `ha-incus-*`) with hand-written ones
for the same workload.

What each node needs before you start:

1. The same distribution and version on every node (section 2).
2. WebKVM installed on every node, with `modules.cluster_ha` still off until
   the packages are installed.
3. A resolvable hostname and a private cluster network between the nodes.
4. A watchdog device (`ls /dev/watchdog*`): hardware, `i6300esb` in a VM, or
   `softdog` for tests only (section 5).
5. For Incus workloads: an Incus cluster with a `linstor` or `ceph` pool.
6. For remote KVM nodes: an SSH account on each node that can reach libvirt.
7. Root or `sudo` on each node. The wizard and the installer never ask for
   the `hacluster` password.

## 2. Supported distributions

| Distribution | Level | What WebKVM does |
|---|---|---|
| Ubuntu 22.04 or newer | Supported | Automatic install from the distro repositories |
| Debian 12 or newer | Supported | Automatic install from the distro repositories |
| Debian/Ubuntu derivatives | Experimental | Same as above, but you must accept the experimental level |
| Fedora | Experimental | `dnf install` after your confirmation. Run for real on Fedora 44 (DNF5) in a temporary LXC: install, idempotent re-run, failure and restore all passed |
| RHEL-likes (RHEL, Rocky, Alma, CentOS, Oracle) | Experimental | Same as Fedora, but you must enable the High Availability repository by hand (WebKVM never enables repositories). Run for real on Rocky 10 and Alma 9 (repo id `highavailability`; Rocky 9 has the same id). `drbd-utils` is not packaged there: it is shown as manual and never blocks the install |
| Arch, Manjaro and derivatives | Guided | No package of the stack is in core/extra (`pacman -Si` on a real Arch with fresh sync databases: all six are `not found`; all six exist in the AUR): WebKVM only reports the AUR commands (exit 13), never installs, never `-Sy` |

Rules that apply everywhere:

- Never mix distributions in one cluster: one distro and one Incus version
  per cluster. The members table flags mixed distributions, distribution
  versions and Incus versions as a warning.
- DRBD 9 / LINSTOR: only on apt (Ubuntu/Debian, from LINBIT) or guided. The
  LINBIT repository must already be configured by you; WebKVM never adds
  third-party repositories and never pipes a script into a shell. On
  Fedora/RHEL-likes LINSTOR is manual. On Arch `drbd-dkms` is an AUR package
  and LINSTOR is not packaged.
- Arch: WebKVM never runs AUR helpers or `makepkg`, never builds as root and
  never runs a bare `pacman -Sy`. If the package databases are missing it asks
  you to run `sudo pacman -Syu` yourself.
- RHEL-likes: the repository command is shown, for example
  `sudo dnf config-manager --set-enabled highavailability` (needs
  `dnf-plugins-core`, which minimal Rocky/Alma images lack: the guided step
  installs it first; the id can differ on your release: `dnf repolist --all`).
  Real ids: Rocky 9/10 and Alma 9 `highavailability`; Rocky 8 `ha` is not
  verified live.
  RHEL itself uses `subscription-manager repos --enable` and needs a
  subscription with High Availability.

Verified live in temporary LXC containers (install, unit restore, idempotent
re-run, package-manager failure, interrupt): Ubuntu 24.04, Fedora 44 (DNF5),
Rocky 10, Alma 9; Arch (`check`, install flow = guided only). An unprivileged
Arch container needs `DisableSandbox` in `pacman.conf` before any `pacman -S`.

Verified on real nodes: Ubuntu 26.04 (`ha deps check` reported
`apt`/`supported`, watchdog `i6300esb`) and Arch (`ha deps check` reported
`pacman`/`partial`, six AUR packages; nothing was installed). Debian 13 was
not verified live.

## 3. Install the dependencies

The base WebKVM install does not include clustering. Install the stack on
**every** member, one node at a time. `webkvm-ha-stack` is one of three
equivalent entry points, not the only installer.

### 3.1 From the UI

1. Open the Nodes page, card "Cluster & HA dependencies".
2. Easy mode: press "Install cluster/HA dependencies", read the plan and
   confirm. Advanced mode: choose the optional layers (DRBD/LINSTOR, power
   fencing agents), review each package and copy the exact commands.
3. On Fedora/RHEL-likes tick the experimental acknowledgement. On Arch there
   is no install button: run the shown commands, then press "Verify again".
4. Repeat on every node (the "Install on each node" block links to each
   node's own web UI), then press "Enable module" on each one.

### 3.2 From the CLI

```bash
webkvm-cli ha deps check                         # read-only, no root needed
sudo webkvm-cli ha deps install                  # shows the plan, asks to confirm
sudo webkvm-cli ha deps install --yes            # no terminal: --yes is required
sudo webkvm-cli ha deps install --storage        # also DRBD/LINSTOR where packaged
sudo webkvm-cli ha deps install --accept-experimental --yes   # Fedora, RHEL-likes, Arch
webkvm-cli ha deps check --json                  # for automation
```

Exit codes (shared with `webkvm-ha-stack`):

| Code | Meaning |
|---|---|
| 0 | OK |
| 1 | `check` found missing components |
| 2 | Usage or privileges (for example `install` without root or without `--yes`) |
| 10 | Distribution, tier or repository not installable as-is (unsupported, experimental not accepted, HA repository missing, pacman databases missing) |
| 11 | Package-manager or preflight failure (the unit cleanup already ran) |
| 12 | Some cluster units are running and need your action |
| 13 | WebKVM's part is done; manual steps (for example the AUR packages) remain |

### 3.3 With the `webkvm-ha-stack` script

```bash
sudo webkvm-ha-stack --check       # installed by the WebKVM installer; read-only
sudo webkvm-ha-stack --install --yes
sudo webkvm-ha-stack --doctor      # services, DRBD, quorum, ports, watchdog, kernel errors
webkvm-ha-stack --json --check
```

From a source checkout or the release tarball use
`scripts/install-ha-stack.sh` with the same flags. Extra options:
`--accept-experimental`, `--with-incus` and `--with-drbd-dkms` (apt only),
`--load-drbd`. Incus and DKMS are no longer installed by default.

### 3.4 What the installer does and never does

The install is fail-closed and does not mask systemd units:

1. Snapshot: it records whether `corosync`, `pacemaker`, `pcsd` and `sbd`
   (and the LINSTOR units with `--storage`) are enabled/active.
2. Install: it installs the packages; a failure is an error, never ignored.
3. Restore: on every exit path it disables and stops ONLY the units that were
   definitely disabled and inactive before. Units that were enabled or
   active, or whose state could not be read, are never touched.
4. Verify: it re-reads the unit states.

If a unit that was not running before is still running, the result lists it
in `units_active` with the exact command to stop it. Units whose previous state
could not be read are listed in `unknown_units` and left alone: check them with
`systemctl status` yourself.

It never forms a cluster, formats disks, writes SBD/fencing configuration or
starts Pacemaker. Status: the installer logic is exercised by tests with a
mocked command runner; it was **not run for real on a live node** in the
first validation; later run live in LXC containers on Ubuntu 24.04, Fedora 44,
Rocky 10 and Alma 9 (see the matrix above).

## 4. Create the cluster from the panel

Status: the wizard **was tested live on 2026-12-11** on two three-node clusters:
Debian 13 (against 0.1.20) and Ubuntu 26.04.1 with the next version's binary.
API formation (`/api/modules/ha/cluster/{auth,plan,setup}`) reached `3/3` nodes
with quorum and `stonith enabled` on both. On 0.1.20 Debian 13 still needs two
manual steps the preview cannot do for you: move the distro's factory
`corosync.conf` aside and authenticate each node to itself
(`pcs host auth <node>`); both are fixed in the next release's tree. Review the
plan before confirming.

### 4.0 Fresh Debian 13 and Ubuntu 26.04 nodes

Both distributions ship a factory `corosync.conf` with `cluster_name` and no
real nodelist. On 0.1.20 that makes the cluster state read `degraded` and stops
`pcsd` from saving `known-hosts`, so run this on **every** node before opening
the wizard:

```bash
sudo mv /etc/corosync/corosync.conf /etc/corosync/corosync.conf.dist
printf '<hacluster password>\n' | sudo pcs host auth "$(hostname)" -u hacluster
```

Since 0.1.21 the authentication step parks the placeholder for you (keeping a
`.webkvm-backup` copy) and bootstraps the local `known-hosts` entry, so fresh
nodes need none of the above. Since 0.1.24 the empty CIB that the first start of
the Pacemaker package leaves in `/var/lib/pacemaker/cib` is moved aside too (as
`cib.xml.webkvm-backup`); before, it made the plan stop with `cluster_exists`. A
CIB with nodes or resources is never touched.
If the plan blocks with `self_resolution` because cloud-init left the hostname on
`127.0.1.1`, the plan step shows a **Fix this node's hostname** button (or, via
the API):

```bash
curl -k -X POST https://NODE:8080/api/modules/ha/cluster/hosts-fix -b cookie -H 'X-CSRF-Token: ...'
# returns backup_dir; to undo:
curl -k -X POST https://NODE:8080/api/modules/ha/cluster/hosts-fix/revert -d '{"backup_dir":"..."}'
```

Cluster members are also exempted from the SSH jail when the cluster is formed,
so failed SSH logins between nodes no longer cut corosync or drop the quorum.

### 4.1 The 4-step wizard

1. **Nodes and network**: every member with the IP the other nodes use. The
   local node and registered nodes are prefilled. Three nodes are recommended;
   two are only allowed explicitly in Advanced mode.
2. **Fencing and SBD**: watchdog type and SBD timeout (5 to 120 s).
3. **Review the plan**: blockers, warnings and the exact commands.
4. **Create the cluster**: confirm by ticking the checkbox and typing the
   cluster name.

Commands the wizard runs (shown in step 3, as `sudo` lines):

```bash
sudo pcs cluster setup CLUSTER node1 addr=IP1 node2 addr=IP2 node3 addr=IP3
sudo pcs stonith sbd enable watchdog=/dev/watchdog SBD_WATCHDOG_TIMEOUT=5
sudo pcs cluster start --all
sudo pcs cluster enable --all            # only if "Start the cluster services at boot"
sudo pcs property set stonith-enabled=true stonith-watchdog-timeout=10s no-quorum-policy=stop
```

The values of the watchdog device and timeout come from your choices (the
timeout above is an example). The SBD file is edited by you on each node
(`/etc/default/sbd` or `/etc/sysconfig/sbd`: `SBD_WATCHDOG_DEV`,
`SBD_WATCHDOG_TIMEOUT`, `SBD_PACEMAKER=yes`).

### 4.2 Why `pcs host auth` and the hacluster password stay manual

A password on a command line shows up in the process list. The wizard never
asks for it: it shows you the steps and checks `pcsd`'s known-hosts file
afterwards (blocker `host_auth_missing` until done). On every node:

```bash
sudo passwd hacluster                         # same strong password everywhere
sudo systemctl enable --now pcsd
```

Then on one node (pcs asks for the password interactively):

```bash
sudo pcs host auth node1 node2 node3 -u hacluster
```

### 4.3 Watchdog types

| Type | Meaning |
|---|---|
| hardware | Best: a hardware timer resets the machine even if the kernel is frozen |
| `i6300esb` | Good inside a VM: the hypervisor emulates the watchdog and resets the VM |
| `softdog` | Last resort, tests only: it lives in the kernel and does not protect against a hung kernel (the wizard shows a warning) |
| none | SBD cannot be set up: load a module or add a virtual watchdog |

Proxmox VM: Hardware, Add, Watchdog, model `i6300esb`, action `reset`, then
restart the VM.

### 4.4 Safety

- A cluster that already exists on the node is never touched: the wizard
  stops with "A cluster already exists on this node". Remove it by hand first
  if you really want to start over.
- Nothing is changed until the last step; an interrupted setup lists the
  commands still to run.
- After creation, run "Check HA readiness", then the fencing test (section 5).

## 5. Fencing

Fencing here is **SBD in watchdog-only mode** (`stonith-watchdog-timeout`, no
stonith devices): a node that loses the cluster resets itself through its
watchdog. Automatic failover and HA per workload are refused until fencing is
proven.

### 5.1 Measured result

Crashing a node (kernel panic by sysrq, see below) in the test environment: the loss was
detected and fencing completed in about 20 s (equal to
`stonith-watchdog-timeout=20s`), the VM was reset by its `i6300esb` watchdog
and came back on its own, and the cluster kept quorum (2/3) the whole time.
Pacemaker then recorded a `fence_event ... status="success"` in
`pcs status xml`, which is what the product reads as "fencing proven". A second
run measured ~18 s. Both: **measured** in the test environment.

### 5.2 Test it honestly: simulate a failure

With watchdog-only fencing, `pcs stonith fence NODE` on a **healthy** node does
not guarantee a reboot: with no fence device, Pacemaker just assumes the node
fenced itself after the timeout. It proves nothing. The reliable test is to
crash the target for real. On the node to be fenced, as root:

```bash
echo 1 > /proc/sys/kernel/sysrq
echo c > /proc/sysrq-trigger          # kernel panic: the watchdog resets the node
```

Rules: use a node that does not run the WebKVM control plane, do it in a
maintenance window, expect the node to be gone for 20 to 30 s and to return by
itself.

In the UI (Nodes page, "Test fencing"): the panel detects how the cluster
fences. With a fence device it offers the direct test ("Fence this node now",
with written confirmation). With watchdog-only it offers "Simulate a failure":
pick the node, copy the command (`sudo sh -c 'echo 1 > /proc/sys/kernel/sysrq;
echo c > /proc/sysrq-trigger'`), run it yourself on that node, press "I ran it:
wait for evidence". WebKVM crashes nothing. The page polls every 5 s for up to
10 minutes. The direct test on a healthy node is refused with
`watchdog_only_unreliable`. UI flow: **not tested live** (the crash itself was
done by hand and measured).

Read-only evidence from any node or the API:

```bash
pcs stonith history show NODE
pcs status xml | grep fence_event
curl -k -H "Authorization: Bearer $TOKEN" https://VIP:8080/api/ha/fencing/evidence
```

`GET /api/ha/fencing/evidence` returns the mode (`watchdog_only`, `device` or
`none`), whether it is proven, the events and the crash command template.

**Evidence persists across cluster restarts.** Pacemaker keeps `fence_history`
in memory only: after a full cluster restart (found in the test environment, where the
two deliberate real fencing tests of the previous day vanished from
`pcs stonith history` and only the cold-start fence remained) fencing would
silently flip back to "untested". WebKVM therefore merges every successful
`reboot`/`off` event it reads for a node of this cluster into a ledger,
`DATA_DIR/ha-fencing-events.json` (0600, 50 events max, newest first, cleared
when the cluster name changes). The ledger is also filled in the background every 60 s (first run ~10 s after start, backing off to 5 min on probe failures) while the HA module is enabled, so an event is captured even if nobody opens the readiness page. The evidence is history plus ledger; each event
carries `source` (`history` or `ledger`) and `recorded_by` may be `ledger`. The
direct fencing API never feeds the ledger in `watchdog_only` mode, and a
corrupt or non-0600 file is ignored.

### 5.3 Proxmox VM watchdog

For test nodes that are Proxmox VMs, the watchdog is a VM device:
`model=i6300esb,action=reset` (Hardware, Add, Watchdog). With `action` other
than `reset` the VM is not restarted when the watchdog fires.

### 5.4 Second layer

SBD with a VM watchdog works; hypervisor fencing (`fence_pve`) or BMC fencing
(Redfish/IPMI) is recommended on top. The installer only installs the agents;
configuration is a later step. A single-host test setup cannot protect from
losing that host.

## 6. Managed SSH access for remote KVM nodes

WebKVM opens and edits VMs on other KVM nodes over libvirt through SSH with
**one key of its own**. WebKVM never copies the key to a node: you run one
command per node. Status: unit-tested with mocks; the libvirt client of the test environment
(12.0.0) links libssh and sshd allows forwarding (read-only checks). The whole
flow in the UI was **not tested live**.

### 6.1 Set it up (Nodes page, card "Cluster access (managed SSH)")

1. **Cluster key**: "Generate cluster key" creates an ed25519 key pair under
   `DATA_DIR/cluster-ssh/`. The private key never leaves this server.
2. **Authorize**: for each remote node, copy the command and run it on that
   node as the node's SSH user. It installs this `authorized_keys` line:

   ```text
   restrict,port-forwarding,permitopen="127.0.0.1:*" ssh-ed25519 AAAA... comment
   ```

   `restrict` disables everything except what is listed; the key can only
   forward to `127.0.0.1` on that node (needed for the console tunnel).
3. **Verify the identity**: "Check host key" reads the node's SSH host key.
   Compare the SHA-256 fingerprint on the node, then pin it:

   ```bash
   ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
   ```

4. **Test**: "Test connection" walks key, host key, SSH login and libvirt, and
   reports the first failure as a stable code (section 11).

Register the node first with a plain `qemu+ssh://[user@]host[:port]/system`
address (no password or query; `qemu+tcp` is rejected).

### 6.2 Key rotation (test before commit)

1. "Start rotation" creates a pending key. The current key keeps working.
2. Authorize the NEW key on every node (the card shows the command per node).
3. "Test all nodes" logs in to every enabled node with the pending key. The
   result is valid for 15 minutes.
4. "Switch to the new key" is refused (`rotation_unverified`) unless every
   enabled libvirt node accepted the new key; you can force it with an explicit
   confirmation, and then nodes that did not accept it answer `ssh_auth_denied`.
5. "Roll back to the previous key" restores the key active before the last
   switch (only one previous key is kept).

"Cancel rotation" discards the pending key.

### 6.3 Related settings and files

- `cluster.libvirt_transport`: `libssh2` (default, libvirt's built-in libssh2
  client with WebKVM's own pinned `known_hosts`, fail-closed on a mismatch),
  `libssh` (libvirt's libssh client, same checks) or `ssh` (system `ssh`
  binary). Measured live: `libssh` stalls exactly 5 s (or hangs) on every reply
  larger than ~4 KB (VM and snapshot lists, `ssh/test`); `libssh2` and `ssh`
  answer in under 5 ms. Use `libssh` or `ssh` if the test reports
  `transport_unsupported`. Known limit: libssh2 only verifies an ECDSA pinned
  host key (what WebKVM pins when the node offers one); a node with only an
  ed25519 host key fails closed as `host_key_changed`: use `libssh` there.
  Applies to new connections. Calls to a node slower than 3 s are logged as
  `libvirt_remote_slow`.
- `DATA_DIR/cluster-ssh/` (private key, pinned host keys) is **excluded from
  config backups** (covered by a test). After restoring a backup on a new
  server you must generate and authorize a key again.
- The managed key opens every node: keep the dedicated SSH user minimal and
  rotate the key if you suspect a leak.

### 6.4 Per-node `ui_url` and why private addresses fail from your PC

The node address WebKVM uses is often on the private cluster network (for
example `198.51.100.x`), which your PC cannot reach. For each node set "Address
on your network (URL)" (`ui_url`), the address where YOU reach that node, for
example `https://192.0.2.10:8080`. Only `scheme://host:port` is accepted (no
path, credentials or query). It is used for links and the "Open WebKVM" button,
and it is returned with `remote_unsupported` errors so the UI can offer to open
the node. Open the panel itself through the LAN VIP, not the private network.

## 7. Open and edit VMs and Incus from any node

Remote access is **administrators only**. Use `?node=` (and `hv=kvm|incus` when
the Incus member name equals a KVM hostname). Validation status (v0.1.12 lab,
three Ubuntu VMs under Proxmox): remote editing, the noVNC console and managed
SSH key rotation/test/rollback were exercised **live** through a real browser;
SPICE and the remote serial console remain **not tested live**.

What works remotely, by route class (79 routes: 37 A, 16 B, 26 L):

| Class | Meaning | Examples |
|---|---|---|
| A | Served unchanged | VM details, power actions, disks list, `/meta`, `/boot`, `/autostart`, `/snapshots`, guest agent, serial |
| B | Served with an adaptation | Migrate (orchestrated by the client), attach disk, networks, `/cover`, `/cloudinit`, `/logs`, console (`/vnc*`, `/spice*`, `/graphics`, `/console-ticket`), `GET /api/vms` (federated, with `node_id` and `stale`) |
| L | Local only: answers `501 remote_unsupported` | clone, batch clone, move storage, export, backup, firewall, alerts, schedule, `/metrics*`, `/disks/{dev}/probe`, `/vlan-support` |

For class L open that node in its own WebKVM (`ui_url`).

Remote console: VNC and serial go through an SSH `direct-tcpip` tunnel to
`127.0.0.1:<port>` on that node, with the pinned host key; tickets are bound to
(node, VM). In-browser SPICE is not available remotely: use noVNC or download
the `.vv` file (SPICE remote: not tested live).

Errors you can get (body has `code`, `node`, `node_id`; never raw ssh output):

| Code | HTTP | Meaning | Fix |
|---|---|---|---|
| `node_unreachable` | 502 | Cannot reach the node's SSH port | Check power, host, port, firewall |
| `node_timeout` | 504 | The node did not answer in time | Check network path and load; retry |
| `ssh_auth_denied` | 502 | The node refused the cluster key | Run the authorize command on the node, test again |
| `host_key_unpinned` | 409 | Host key not confirmed yet | "Check host key", compare, pin |
| `host_key_changed` | 409 | Host key differs from the pinned one | Reinstall? re-check and replace; otherwise treat as an incident |
| `node_disabled` | 404 | The node is disabled | Enable it in Nodes |
| `transport_unsupported` | 501 | libvirt client lacks the configured transport | Set `cluster.libvirt_transport` to `libssh`, `libssh2` or `ssh` |
| `libvirt_unavailable` | 502 | SSH works, libvirt does not answer | Start `libvirtd`/`virtqemud`; install `virt-ssh-helper` or `nc` |
| `no_key` | 409 | No cluster key generated | Generate it |
| `remote_unsupported` | 501 | Local-only action | Open the node's own WebKVM (`ui_url`) |
| `console_busy` | 429 | Too many consoles open on that node | Close one, retry |
| `console_forward_denied` | 502 | The node refused the tunnel | Check the `authorized_keys` options on the node |
| `vm_not_running` | 409 | No graphics port | Start the VM |
| `ticket_scope` | 403 | Console ticket is for another node or VM | Close and reopen the console |

Non-admins get 403 on any remote `?node=`. Incus members of the local cluster
are reached through the local socket; moving instances between members
(`POST /api/vms/{id}/move`) answers `member_offline`, `needs_stop`,
`same_member` or `not_clustered` (409) as appropriate.

## 8. HA per workload (KVM and Incus)

Pacemaker is the only brain: the CIB is the source of truth. Anything not
listed in "HA workloads" is never touched. All endpoints are admin-only and
need the module on. Validation status: the per-workload HA flow was validated
**live** on the v0.1.12 lab cluster (three Ubuntu VMs, Pacemaker with quorum)
via the product API — readiness, fencing evidence, workload adoption, enable,
move, failcount recovery, maintenance mode and guards passed 10/10
. On 2026-12-25 it was validated with a real **KVM VM** on DRBD (Debian 13,
through the API): enable, crash the node, move, pause, stop and restore. Bulk
operations and `cib-push --config` are still **not tested live**.

### 8.1 Enable and disable in the UI

1. Turn on the switch "High availability" on the VM or container (or use
   the "HA workloads" panel).
2. The panel checks eligibility. If blocked, "Why?" lists each reason with
   "How to fix" (and copyable commands for Incus networks).
3. Easy mode enables with defaults. Advanced: "Placement options" (allowed
   nodes, preferred node, stickiness, migration threshold) and "Preview pcs
   commands" (dry run).
4. Confirm "Turn on HA".

Cluster-level requirements (blockers, HTTP 409 `precondition_failed`):
`fencing_test_required`, `sbd_not_active`, `quorum_missing`,
`not_enough_nodes`, `incus_healing_enabled`, `incus_member_not_online`,
`control_plane_unhealthy`, `drbd_not_uptodate`, `not_eligible`.

Eligibility reasons and fixes:

| Reason | Fix |
|---|---|
| `disk_not_on_replicated_storage` | Move disks to a replicated/shared pool (DRBD, LINSTOR, Ceph) |
| `xml_not_on_replicated_storage` | Keep the VM definition on the cluster's replicated file system |
| `cd_not_on_replicated_storage` | Eject the CD (for example, the cloud-init one): its ISO exists on one node only |
| `drbd_not_uptodate` | Wait for the resync or fix the degraded node |
| `pool_not_shared` | Use a pool every node sees (Incus: driver `linstor`, `ceph` or `cephfs`) |
| `local_devices` | Detach USB/PCI/local-disk devices |
| `boot_autostart_enabled` | Turn off autostart (for Incus the enable path sets `boot.autostart=false` itself) |
| `vm_running` | Shut the KVM VM down first (v1); Pacemaker starts it |
| `bridge_missing_on_nodes` | Create the same bridge on the missing nodes |
| `nic_network_not_on_all_members` | Use a network that exists on every Incus member (8.3) |
| `name_collision` | Rename one of the workloads |
| `incus_member_not_online` | Bring the Incus member online |

KVM HA is for VMs on this node's DRBD volume; enabling it for a VM of a remote
node is refused. Other actions per workload: "Move", "Clear failures",
"Maintenance", "Disable HA".

Disable modes: **Pause HA** (default and safest: keep the resources, Pacemaker
stops acting, the VM stays defined and visible), **Stop it** (Pacemaker stops
it and removes the resources), **Forget it** (remove the resources of a
workload that is already stopped; refused with `workload_active` while any part
is running, or `workload_paused` if it is paused: resume then stop, or stop
directly; type the key to confirm; not available in bulk). Bulk enable/disable:
up to 50 workloads, each checked on its own.

#### Disabling HA on a KVM VM (Stop / Forget): what to expect

For KVM, Stop and Forget release the VM's shared storage. The VM stops, its
DRBD resource goes down on every node, the filesystem is unmounted and the
`/etc/libvirt/qemu/<name>.xml` link into the shared filesystem disappears
(Pacemaker's VirtualDomain ran the VM as a transient domain), so libvirt no
longer has the VM. If you only want to suspend automatic restarts, use
**Pause HA** instead.

**Before touching the cluster**, WebKVM saves a "released" inventory entry in
`DATA_DIR/ha-released-vms.json` (mode 0600, atomic write, never deleted
automatically): name, UUID, domain XML, DRBD resource, device, mount point,
filesystem type, last node and placement. The XML comes from, in order: the
definition on the replicated filesystem (only when the VM runs on the node
serving the panel), this node's libvirt, the libvirt of the member running it
(registered node), or a previous capture. If no valid XML with the same name
can be captured (for example the workload is paused, so nothing is running and
the filesystem is not mounted), the disable is **refused** with
`409 release_capture_failed` and nothing changes; resume the workload and try
again, or pass `accept_unrestorable=true` (UI: an explicit checkbox) to release
it without a restorable entry. If the disable then fails without changing
anything, the entry written by that request is reverted.

The VM then appears under **Released VMs** (HA workloads panel and VM list,
admins only) with the badge "Released · storage freed" and two actions:

- **Restore** (type the VM name; optional "start after restoring"). On the
  node serving the panel, and only after checking that Pacemaker no longer
  manages the VM nor its DRBD resource. Steps:
  1. **Precondition — bring the other replicas up.** After Stop/Forget the
     DRBD resource agent leaves the resource `down` on **every** node; with
     `quorum=majority` a promote on one node alone is refused. On each other
     node holding a replica run `drbdadm up <res>` (the entry lists them as
     `drbd_peers`, noted read-only when HA was turned off). WebKVM cannot do
     this itself: it has no command channel to other nodes.
  2. `drbdadm up` here (if down) and wait for the peers. If DRBD reports
     `quorum:no` (or, without that field, fewer than a majority of replicas
     connected) the restore stops **before promoting** with
     `409 drbd_peers_down`, listing each peer, its connection state and the
     exact command (`drbdadm up <res>`); the dialog shows them with a copy
     button and a **Re-check** button that retries. Nothing is left behind (a
     local `up` done by that call is undone; a resource that was already up
     stays up).
  3. Refuse if another node is Primary (`drbd_primary_elsewhere`) or the local
     disk is not UpToDate; `drbdadm primary`.
  4. `mkdir -p` + `mount` of the recorded device **in the host mount
     namespace** (`systemd-run --pipe --wait --collect`, like host updates:
     `webkvm.service` has its own mount namespace because of
     `ProtectSystem=full`/`PrivateTmp`, and a mount made there is invisible to
     libvirt and Pacemaker and keeps DRBD open). Then `findmnt` in the host
     namespace must show it, or everything is rolled back
     (`mount_not_visible`).
  5. `virsh define` of the saved XML (or of the definition on the filesystem
     when it has the same name and UUID; the response says `xml_differs`).
  6. Only after a successful define: the definition is put on the replicated
     filesystem (`<config path>` or `<mnt>/<name>.xml`: written atomically,
     0600, only if no file exists there — a file that is not this VM's
     definition is never overwritten, `xml_link_failed`) and
     `/etc/libvirt/qemu/<name>.xml` becomes a symlink to it (`ln -sfnT`, host
     namespace), which is what HA enable (`xml_not_on_replicated_storage`) and
     VirtualDomain `config=` expect. The response says `xml_linked`.
  7. Optional `virsh start`.

  Any failure rolls back what this call did, in reverse order (`undefine
  --keep-nvram`, remove the definition file it wrote, `umount` in the host
  namespace, `drbdadm secondary`, `drbdadm down`); nothing ever deletes data.
  A VM already defined with the saved UUID is a no-op (`changed:false`) only
  if the mount is visible to the host, DRBD is Primary here and the
  definition is linked; otherwise the missing pieces are repaired (mount,
  promote, link — the existing domain is never undefined). Another domain
  with the same name is refused (`domain_conflict`). The entry is kept and
  marked "Restored".
- **Discard entry** (type the name): removes only the inventory entry.

To protect it again afterwards, turn HA on from the VM page (the enable
eligibility checks still apply). Restore on another node is not offered:
open the panel served by that node, or restore by hand.

Restore by hand (fallback, e.g. no saved XML). On one node, with `<res>` the
DRBD resource and `<mnt>` the directory the VM's files lived in:

1. `drbdadm up <res>` (on the nodes that should hold a replica).
2. `drbdadm primary <res>` on the node that will run the VM.
3. Mount the filesystem again at `<mnt>` (same mount point as before).
4. `virsh define <mnt>/<name>.xml` (or re-create the
   `/etc/libvirt/qemu/<name>.xml` link) and `virsh start <name>`.

Restore by hand runs every command in a root shell of the host (not through
`nsenter` into the WebKVM service). If a VM was restored with v13 (mount only
inside the service namespace), unmount it there first:
`nsenter -t $(systemctl show -p MainPID --value webkvm) -m umount <mnt>`.

Tested live on 2026-12-25 through the API: the capture, the `drbd_peers_down`
refusal with no changes until the other replica is up, and the restore, with the
VM running and its data.

A workload under HA owns its power state in Pacemaker: use Move, not Migrate;
the API answers `409 pacemaker_managed` to the normal power buttons.

### 8.2 Safe edits: maintenance flow

1. "Start maintenance" (window 15 min, 1 h or 4 h): Pacemaker stops reacting to
   the workload.
2. Edit it. Incus: from its page. KVM: shut it down first, edit, never redefine
   it by hand.
3. "End maintenance": Pacemaker takes it back and verifies it starts. If it
   does not, the configuration you edited may be wrong.

If the window expires nothing is re-enabled automatically: you only get the
warning `workload_unmanaged_expired`. Status: **simulated only**.

### 8.3 Incus requirements

- Root disk on a `linstor` or `ceph` pool (`cephfs` also accepted).
- The network of every NIC (profile or instance) must exist on EVERY member.
  Real finding: the `default` profile used `vmbr0`, which existed on one member
  only, so a moved container failed with `Parent device "vmbr0" doesn't exist`.
- `boot.autostart=false` (enabling HA sets it).
- `cluster.healing_threshold=0`: Pacemaker is the only brain. The API refuses to
  turn native healing on (`409 healing_managed_by_pacemaker`) and only accepts 0.
  Real finding: a leftover threshold of 60 s evacuated members by itself.

Recommended portable profile used in the test environment (macvlan on `eth0`, which exists on
all three members and gives a LAN address; adapt the parent NIC to your
hardware). The test environment's `default` profile was left untouched:

```bash
incus profile create ha-lan
incus profile device add ha-lan eth0 nic nictype=macvlan parent=eth0 name=eth0
incus profile device add ha-lan root disk path=/ pool=ha-shared
incus launch IMAGE NAME -p ha-lan          # a container with it started on all 3 members
```

The UI fix for the same reason offers a cluster-wide managed network
(`incus network create ha-net --target MEMBER` on each member, then
`incus network create ha-net`); that route was not run live.

### 8.4 Resource naming and agent

KVM: clone `ha-kvm-<name>-data-clone`, group `ha-kvm-<name>-grp`
(`-fs` + VM). Incus: one primitive `ha-incus-<project>-<name>` of
`ocf:webkvm:incus` (see section 12). Resources carry the meta attributes
`webkvm-kind`, `webkvm-name`, `webkvm-project`; ids are never parsed. Own
constraints are `webkvm-loc-*` / `webkvm-anti-*` / `webkvm-col-*`; only those
are ever deleted.

### 8.5 API summary (`/api/ha`, admin, module on)

| Method and path | Purpose |
|---|---|
| `GET /workloads`, `GET /workloads/{kind}/{name}` | List and detail (`kind` = `kvm` or `incus`) |
| `POST /workloads/{kind}/{name}/enable` | Enable (`dry_run`, `allowed_nodes`, `preferred_node`, ...) |
| `DELETE /workloads/{kind}/{name}?mode=stop\|pause\|forget` | Disable |
| `PUT .../placement`, `POST .../move`, `POST .../clear-failcount` | Placement, move, reset failures |
| `POST .../maintenance` `{action: begin\|end, ttl_s}` | Maintenance window |
| `POST /workloads/bulk` | Bulk enable/disable |
| `DELETE /workloads/kvm/{name}?mode=stop&accept_unrestorable=true` | Release without a restorable entry (explicit) |
| `GET /released` | Released KVM VMs (no XML in the response) |
| `POST /released/{name}/restore` `{confirm, start, node}` | Restore on the node serving the panel |
| `DELETE /released/{name}?confirm={name}` | Discard the inventory entry only |
| `GET /readiness`, `GET /fencing/evidence`, `POST /fencing/test` | Readiness and fencing |
| `POST /nodes/{name}/standby`, `.../unstandby` | Node maintenance with quorum guards |

Workload keys: `kvm:<name>`, `incus:<project>/<name>`.

### 8.6 Put the panel in HA and prepare a KVM VM

HA for a KVM VM needs the panel itself in HA: without it,
`control_plane_unhealthy` blocks the switch. The panel gets a virtual IP, and
Pacemaker runs it on one node with its data on a DRBD volume. WebKVM does not
set this up for you. These are root commands, and the panel is down while the
data is copied.

The example uses a DRBD resource `wkdata` (`/dev/drbd8`), with a copy on two
nodes and already formatted as ext4.

**Before you start, take the files of the VMs on those nodes out of
`/opt/webkvm`.** When the panel moves to another node, Pacemaker kills every
process that has something open on that volume, and the VM with it. This goes for
the disks and ISOs of the default pools (`/opt/webkvm/pools`) and for the
cloud-init CD. Move the disks to a pool in another folder and eject the CDs, also
on the VMs that you create later. To see which ones use them:

```bash
for vm in $(virsh list --all --name); do
  virsh domblklist "$vm" | grep -q ' /opt/webkvm/' && echo "$vm"
done
```

Only the data of one node is kept. What the others have in `/opt/webkvm` (disks,
users, settings) is no longer used.

1. In **Nodes**, register every node of the cluster, the first one too. With the
   panel in HA, the node that serves it changes.
2. Check that the nodes with a copy have the WebKVM agents:
   `ls /usr/lib/ocf/resource.d/webkvm` must show `webkvm` and `incus`. WebKVM
   writes them when it starts with the module installed.
3. Stop the panel on **every node with a copy**. The unit stays disabled: from
   now on Pacemaker starts it.

   ```bash
   systemctl disable --now webkvm
   ```

4. On the node whose data you want to keep, copy it to the volume:

   ```bash
   drbdadm primary wkdata
   mkdir -p /mnt/wkdata && mount /dev/drbd8 /mnt/wkdata
   rsync -aHAX /opt/webkvm/ /mnt/wkdata/
   umount /mnt/wkdata && drbdadm secondary wkdata
   ```

5. On every node with a copy, move the local data away and leave an empty mount
   point. Keep `/opt/webkvm.local` until you have checked the result:

   ```bash
   mv /opt/webkvm /opt/webkvm.local && mkdir -m 755 /opt/webkvm
   ```

6. On one node, create the resources. `clone-max` is the number of nodes with a
   copy, and the last line is repeated for each node without one:

   ```bash
   pcs resource create webkvm-data ocf:linbit:drbd drbd_resource=wkdata \
     promotable promoted-max=1 promoted-node-max=1 clone-max=2 clone-node-max=1 notify=true
   pcs resource create webkvm-fs ocf:heartbeat:Filesystem device=/dev/drbd8 \
     directory=/opt/webkvm fstype=ext4 --group webkvm-cp
   pcs resource create webkvm-vip ocf:heartbeat:IPaddr2 ip=VIP cidr_netmask=24 --group webkvm-cp
   pcs resource create webkvm-app ocf:webkvm:webkvm --group webkvm-cp
   pcs resource meta webkvm-cp resource-stickiness=100
   pcs constraint colocation add webkvm-cp with Promoted webkvm-data-clone score=INFINITY
   pcs constraint order promote webkvm-data-clone then start webkvm-cp
   pcs constraint location webkvm-data-clone avoids NODE_WITHOUT_COPY
   ```

7. Log in at `https://VIP:8080`. The "HA workloads" panel must no longer show
   `control_plane_unhealthy`.

The group is called `webkvm-cp`; if you use another name, set it in
`ha.cp_group`. VM disks do not go on this volume: each VM needs its own DRBD
resource.

**Prepare the VM.** Mount the VM's DRBD volume (for example on `/srv/ha`),
create a directory pool there and put all its disks in it. Then:

1. Shut the VM down and eject the cloud-init CD, which exists on one node only
   (`cd_not_on_replicated_storage`).
2. Move its definition to the volume:

   ```bash
   mv /etc/libvirt/qemu/web.xml /srv/ha/web.xml
   ln -s /srv/ha/web.xml /etc/libvirt/qemu/web.xml
   ```

3. Turn on "High availability" on the VM. WebKVM only uses the nodes that have a
   copy of the volume; moving the VM to another one answers
   `409 node_not_allowed`.

Validated live on 2026-12-25 with three Debian 13 nodes and DRBD 8.4 on two of
them: after crashing the active node, the panel was back in 23 s and the VM in
32 s, with its data.

## 9. Validation results

Results from a three-node test environment. They show behavior, not production capacity.

| Test | Result |
|---|---|
| Standby of the node running the control plane | Control plane back on another node in ~4 s; VIPs answered, DRBD UpToDate |
| Node crash (sysrq) without the control plane | Fenced in ~18 to 20 s, reset by the watchdog, quorum 2/3 all along, no failcounts afterwards |
| KVM HA VM (existing `kvm-ha` group, not created through the new UI) | Recovered after the fence |
| Incus container with `ocf:webkvm:incus` after a node crash | Fenced in ~18 s, started at ~31 s, `incus move` with the origin member OFFLINE, RUNNING at **~59 s** |
| Local failure of an Incus HA container (`stop --force`) | Recovered in ~15 s, failcount 1 |
| `pcs resource move` of an Incus resource | 10 s and 12 s |
| Incus move between ONLINE members, as a Pacemaker resource | ~5 s |
| `ocf-tester` on a throw-away container (pool LINSTOR) | PASS |

The Incus tests used a disposable instance as a plain Pacemaker resource
created by hand, not via the "High availability" switch.

## 10. Known limits and what is not validated live

Validation is cited with its environment: everything below was validated on
**three Ubuntu VMs under Proxmox** unless marked otherwise; a VM lab cannot
honestly validate real-hardware watchdog fencing.

Validated live in that lab (v0.1.12): standby failover, two real fence events
(kernel panic), the Incus OCF agent, per-workload HA via the product API
(10/10), managed SSH key rotation/test/rollback, remote VM editing and the
noVNC console through a real browser.

### 10.1 Phase 0 lab results (v0.1.14-fix02, 2026-11-26)

Three Ubuntu 24.04 VMs on Proxmox VE 9.3.1 (`qm`), VMIDs 101/303/117,
WebKVM `v0.1.14-fix02`. Fencing: watchdog-only SBD (`SBD_DEVICE=""`),
`i6300esb,action=reset` on each VM — no `fence_pve`, no shared block device.
Full evidence: `/tmp/opencode/phase0-evidence.md`.

| Test | Result | Evidence |
|---|---|---|
| 0.1 Wizard formation (×2) | **PASS** | API wizard formed 3-node cluster `webkvm-ha` twice; logs in `/tmp/opencode/stage2-pass{1,2}-*.log`; old 17-resource cluster destroyed intentionally by test |
| 0.2 Real fence (net partition) | **PASS** | nft rule dropped UDP 5405 on node 101; `i6300esb` watchdog fired; `pcs` fencing history: `reboot of node3 successful, completed='2026-11-26 22:47:19Z'`; node uptime `up 3 min` after fence |
| 0.3 No split-brain | **PASS** | Single `phase0-vip` owner throughout; fencing events serial; DRBD not running (safe) |
| 0.4 Migration A→B→A | **PASS** | `phase0-vip` moved dev→ubuntu→dev; confirmed by cluster state at hand-off |
| 0.5 Hard-kill | **PASS** | `qm stop 101` from PVE host; `qm status 101: stopped`; Pacemaker fenced absent node; VIP held on `node1`; quorum 2/3 throughout |
| 0.6 Network partition | **PASS** | Same as 0.2; nft 5405/drop auto-removed after 120 s (confirmed clean on re-check) |
| 0.7 Rejoin & convergence | **PASS** | `qm start 101`; 3/3 Online in <70 s; no failed actions; `phase0-vip Started node1` |

**Limitations of this lab run**:
- Watchdog-only SBD: `pcs stonith fence NODE` on a healthy node does not reboot
  it. The network partition (0.6) is the only reliable trigger. With `fence_pve`
  or a BMC agent you get a true power-off and can use the UI "Test fencing" button.
- `qm snapshot` not available on `.raw` disks in `dir` storage. Recovery gate
  used `vzdump` instead (7.8 G / 7.5 G / 6.1 G backups in `/var/lib/vz/dump/`).
- DRBD resources (`webkvm_data`, `kvm_data`, `ha_test_01`) are **down** after the
  wizard formation test destroyed the old cluster config. Data on disk and in
  vzdump. Rebuilding is a user decision; do not attempt to restart them.
- Formation test was done with the WebKVM API, not the UI wizard (browser).
  The wizard code path is the same; the UI itself was not click-tested.
- No `qm snapshot` on raw disks — only vzdump backups exist as recovery gate.
- Lab only: not real hardware watchdogs, not production network.

### 10.2 Phase 1 lab results (API `pcs host auth` + node join, 2026-11-27)

All three nodes ran on a **NAT network created on purpose for this test**
(`10.0.0.0/24`, gateway `10.0.0.1` on the PVE host), isolated from the house LAN
and with its own addressing; the validation passed on it. The
addresses below are that test network, not the production topology.

Same 3-VM Ubuntu 24.04 lab (`node1`, `node2`, `node3`,
`pcs 0.12.1`, `corosync 3.1.9`, `pacemaker 3.0.1`), with `auto_tie_breaker=1`
enabled in `corosync.conf` (required by SBD when shrinking from 3 to 2 nodes)
and ring0 `/etc/hosts` entries (`10.0.0.10`–`.12`) for DNS coherence. Full
evidence: `/tmp/opencode/phase1-evidence.md`.

| Test | Result | Evidence |
|---|---|---|
| API `POST /api/modules/ha/cluster/auth` | **PASS** | `pcs host auth -u hacluster` via `OSCommandRunner.RunPTY` (waits for `Password:`, disables PTY `ECHO`) authenticated all 3 hosts (`HTTP 200`); `0` credential leaks in `journalctl`, `audit.log`, and `pcsd.log` across all 3 nodes |
| API `POST /api/modules/ha/cluster/nodes` (join 3rd node) | **PASS** | After removing `node3` cleanly (`2/2` Online), API job `job_1795813824044844956` passed all 8 blocking preflights (incl. `/remote/check_host` probe & CIB/corosync backup), ran `pcs cluster node add node3 addr=10.0.0.12 --start --enable`, and converged `3/3` Online with quorum |
| Zero resource restart during join | **PASS** | `phase0-vip` remained `Started node1` with `last-rc-change="Fri Nov 27 20:52:55 2026"` (`call="6"`) unchanged across Step 7 remove, Step 8 join, and Step 9 retry; zero failed actions |
| Idempotent retry (`POST .../nodes`) | **PASS** | Same `idempotency_key` returned existing `job_1795813824044844956`; repeat call without key launched `job_1795813846503607441` (`idempotent: true`, all steps skipped, no duplicate `corosync.conf` entry, no resource restart) |

**Limitations of this Phase 1 run**:
- `POST /api/modules/ha/cluster/auth` and `POST /api/modules/ha/cluster/nodes`
  were driven through the WebKVM HTTP API; the `ClusterNodeJoin` UI form was
  verified with Vitest/DOM tests (`clusterJoin.dom.test.js`) but not
  click-tested in a browser.
- Only single-node add on Ubuntu 24.04 (`pcs 0.12.1`) was live-tested; graceful
  node remove via UI/API belongs to Phase 3a.

### 10.3 Phase 2 lab results (server-derived cluster state machine, 2026-11-28)

Same 3-VM Ubuntu 24.04 lab (`node1` `.10`, `node2` `.11`,
`node3` `.12`) with Phase 2 binary deployed on `.10`
(`webkvm 0.1.14-fix02-1-gafa6fd7`, built `2026-11-28T03:17:18Z`, backup at
`/usr/local/bin/webkvm.pre-phase2.bak`). Full evidence:
`/tmp/opencode/phase2-evidence.md`.

| Test | Result | Evidence |
|---|---|---|
| Live `formed` state (`GET /api/modules/ha/cluster/status`) | **PASS** | `cluster_state.state="formed"`, `nodes_online=3/3`, `quorum=true`, `allowed_actions=["auth_hosts","join_node","remove_node","standby_node","fence_test","view_diagnostics"]` |
| Live `degraded` state + recovery (`systemctl stop/start pacemaker` on `.12`) | **PASS** | `cluster_state.state="degraded"`, `reasons=[{"code":"node_offline","text":"offline cluster node(s): node3"}]`, `allowed_actions=["view_diagnostics"]`; `POST /api/modules/ha/cluster/nodes` refused with `409 action_not_allowed`; recovered cleanly to `formed` (`3/3` Online, `phase0-vip Started node1`) after restart |
| `unknown` state fail-closed (`pcs` unreachable via injectable `CommandRunner` seam) | **PASS** | `cluster_state.state="unknown"`, `reasons=[{"code":"pcs_unreachable"}]`, `allowed_actions=["view_diagnostics"]`; mutations (`setup`, `auth`, `nodes`, `fencing/test`, `standby`) refused with `409 action_not_allowed` (note: stopping `pcsd` alone on `.10` leaves local `pcs status xml` / `crm_mon` functional, so `cluster_state` remains `formed`) |
| Backend unit/API suites & vet | **PASS** | `go test -short ./internal/ha/... ./internal/api/... ./internal/sysutil/...` and `go vet` green (incl. `TestFencingRefusedWithoutQuorumOrThreeNodes` and `TestClusterStateStatusAndEnforcement`) |
| Frontend UI wiring, i18n & DOM tests | **PASS** | `ClusterStateBadge.svelte` wired into `ClusterModuleCard`, `ClusterWizard`, `ClusterNodeJoin`, `HaNodeOps`; `check-i18n.sh` (`en=es=ca=5436`), `check-undefined-components.sh`, `npm test` (40/40, 394 tests), `npm run test:dom` (44/44, 382 tests incl. `clusterStateLifecycle.dom.test.js` 6/6) |

**Limitations of this Phase 2 run**:
- UI click-through in a real browser was not performed; `ClusterModuleCard`,
  `ClusterWizard`, `ClusterNodeJoin`, and `HaNodeOps` state-gating were verified
  via Vitest happy-dom tests (`clusterStateLifecycle.dom.test.js`).
- `remove_node` button in `ClusterWizard` is gated by `allowed_actions` and
  currently surfaces Phase 3a CLI removal guidance (`pcs cluster node remove`);
  automated web removal belongs to Phase 3a.
- Phase 2 binary was deployed only on `.10` (`.11` and `.12` untouched).

### 10.4 Phase 3a lab results (graceful node removal API/UI, 2026-11-28)

Same 3-VM Ubuntu 24.04 lab (`node1` `.10`, `node2` `.11`,
`node3` `.12`) with the Phase 3a binary deployed on `.10` and
`.11` (`webkvm 0.1.14-fix02-1-gafa6fd7`, built `2026-11-28T06:50:19Z`,
backups at `/usr/local/bin/webkvm.pre-phase3a.bak`; `.12` untouched). Full
evidence: `/tmp/opencode/phase3a-evidence.md`.

| Test | Result | Evidence |
|---|---|---|
| Backend hermetic unit/API suites & vet | **PASS** | `go test -short ./internal/ha/... ./internal/api/...` and `go vet` green (incl. `TestRemoveClusterNode_*`, `TestRemoveHAClusterNodeEndpoint_*`, and `TestRouter_HAMutationRoutes_RefuseProxmoxManaged`) |
| Frontend UI, i18n & DOM tests | **PASS** | `ClusterNodeRemove.svelte` + `clusterRemove.js` wired into `ClusterWizard.svelte`; `check-i18n.sh` (`en=es=ca=5490`), `check-undefined-components.sh`, `npm test` (41/41, 397 tests), `npm run test:dom` (45/45, 387 tests incl. `clusterRemove.dom.test.js` 5/5) |
| Live `DELETE /api/modules/ha/cluster/nodes/node3` confirmation & fail-closed DRBD preflight on `.10` | **PASS** | Pre-delete `GET /api/modules/ha/cluster/status` confirmed `formed` (`3/3` Online, `remove_node` allowed); mismatched `confirm` rejected `400 confirmation_required`; exact `confirm` launched `job_1795848674912621234`, passed `preflight_node_online` & `preflight_no_workloads`, and refused at `preflight_drbd_redundancy` (`storage_redundancy_risk`: removing `node3` would leave only 1 surviving `UpToDate` replica for `linstor_db`, require `>=2`) with zero cluster mutations; `3/3` Online and `phase0-vip` untouched (`last-rc-change="Fri Nov 27 20:52:55 2026"`, `call="6"`) |
| Live `DELETE /api/modules/ha/cluster/nodes/node1` via `.11` HTTPS API | **PASS** | After `pcs resource move phase0-vip node2` (`last-rc-change="Sat Nov 28 06:54:52 2026"`, `call="6"`), `.10` and `.11` reported `formed` (`3/3` Online) and `.10` hosted no active workloads or surviving DRBD replica risk (`linstor_db` 2 `UpToDate` on `.11`+`.12`); `DELETE .../nodes/node1` launched `job_1795848947478114203`, passed all 8 steps (incl. backup `/opt/webkvm/ha-backups/pre-remove-node1-20261128T065548.759Z`, `pcs cluster node remove node1`, clean-joiner probe), left `2/2` Online (`node2`, `node3`) with quorum, `.10` clean (`/etc/corosync/corosync.conf` absent, empty CIB, `pacemaker`/`corosync`/`sbd` inactive), and `phase0-vip` untouched (`last-rc-change="Sat Nov 28 06:54:52 2026"`) |
| Idempotent retry (`DELETE .../nodes/node1`) | **PASS** | Repeating `DELETE` with `"idempotency_key":"phase3a-e2e-node1"` returned `HTTP 202` with the existing `job_1795848947478114203` (`status: "done"`), zero new jobs, and zero side effects (`2/2` Online, VIP unchanged) |
| Round-trip rejoin (`POST .../auth` + `POST .../nodes` for `node1` via `.11`) | **PASS** | `POST /api/modules/ha/cluster/auth` (`HTTP 200`) + `POST /api/modules/ha/cluster/nodes` (`job_1795849059661319418`) passed all 11 steps (backup `/opt/webkvm/ha-backups/pre-join-node1-20261128T065742.625Z`, `pcs cluster node add node1 addr=10.0.0.10 --start --enable`), converged to `3/3` Online (`formed`), `phase0-vip` untouched (`last-rc-change="Sat Nov 28 06:54:52 2026"`), `0` credential leaks across all 3 nodes |

**Notes & remaining limitations**:
- Earlier removal attempt targeting `node3` from `.10` was **refused at `preflight_drbd_redundancy`** (`storage_redundancy_risk`) because on `.10`, `linstor_db` (`drbdsetup status --verbose`) showed `node1` `UpToDate` with `.11` and `.12` `Connecting`/`DUnknown` (`1` surviving `UpToDate` replica < `2`), while LINSTOR (`10.0.0.30:3370`) also reported `node1` `OFFLINE`/`EVICTED`, `linstor_db` and `incus-volume-26439be54d4d4485b77c2eaa9dbb0417` with only 2 replicas (`.11` + `.12`), and `ha_test_01` with its last `UpToDate` replica on `.12`. Per operating constraints, DRBD/LINSTOR replication was never altered or bypassed; switching target to `node1` (`.10`, zero DRBD/LINSTOR replicas) via `.11` allowed safe E2E completion without altering DRBD.
- UI click-through in a real browser was not performed (`ClusterNodeRemove`
  verified via Vitest happy-dom tests).

### 10.5 Revalidation v0.1.15-fix01 (2026-12-02)

Same 3-VM Ubuntu 24.04 lab (`node1` `.10` HTTP, `node2` `.11`
HTTPS, `node3` `.12` HTTPS) after enabling `webkvm` on `.11`/`.12`
and deploying tag `v0.1.15-fix01` (`sha256: 00efd0117b749f756197fd63dcb420cfa736b9174291c37e65d89c3235d9e1c1`)
across all 3 nodes (`3/3` Online, quorate, `phase0-vip` on `.11`). Full
evidence: `/tmp/opencode/lab-v0115-validation.md`.

| Test | Result | Evidence |
|---|---|---|
| VIP serves the UI (`10.0.0.250:8080`) | **PASS** | From `.10`: `curl -kfsS https://10.0.0.250:8080/` returned `HTTP/2 200` (`2109` B, `<title>WebKVM</title>`) and `GET /api/health` returned `HTTP 200` with `"status":"ok","libvirt":"ok","version":"0.1.15-fix01"` |
| Real join with TLS pinning (`POST .../cluster/auth` + `POST .../cluster/nodes`) | **FAIL** | Blocked on Ubuntu 24.04 (`pcs 0.12.1`): `/var/lib/pcsd/known-hosts` on all 3 nodes only contains `dest_list` and `token` (no `ssl_cert`, confirmed in `pcs/common/host.py`), so `pinnedPCSDClient` fails closed on real `pcsd` probes (`"pcsd TLS certificate is not pinned in known-hosts; re-run pcs host auth"`). No `hacluster` credentials were provided, and a remove+join cycle was skipped to avoid leaving `node1` removed when `verifyTargetCannotRejoin` / rejoin hit the missing `ssl_cert` |
| Concurrent join + remove (`POST .../nodes` + `DELETE .../nodes/{name}`) | **PASS** | Fired concurrently on `.10`: `POST .../nodes` (`node3`, idempotent no-op) accepted `HTTP 202` in `1567.7 ms` (`job_1796226699700875221`); concurrent `DELETE .../nodes/node3` returned `HTTP 409 cluster_operation_busy` in `1588.3 ms` with no hang; `GET /api/jobs/job_1796226699700875221` responded in `1.3 ms` |
| Disable HA module with job running & idle (`PUT /api/modules/ha/disable` & `PUT /api/settings`) | **PASS** | During `DELETE` `job_1796226719099299820` (aborted safely at `preflight_drbd_redundancy` with `storage_redundancy_risk`), both `PUT /api/modules/ha/disable` and `PUT /api/settings` with `acknowledgePacemakerRunning:true` returned `HTTP 409 cluster_operation_busy` (`0.8 ms` / `1.1 ms`). When idle: `{}` returned `409 PACEMAKER_RUNNING` (`12.6 ms`); with ack returned `200 {"enabled":false}` (`9.1 ms`) with `corosync`/`pacemaker`/`pcsd`/`sbd` still `active`; re-enabled via `POST /api/modules/ha/enable` (`200`, `6.2 ms`) |
| Idempotent retry (`POST .../cluster/nodes` with same `idempotency_key`) | **PASS** | `POST .../nodes` (`idempotency_key:"reval-v0115-idem-1"`) returned `HTTP 202` (`job_1796226675076331217`, finished `done`, `idempotent:true`); repeating the same call after completion returned `HTTP 202` (`1448.8 ms`) with the same `job_id` (while still in-flight, `AddHAClusterNode` returned `409 action_not_allowed` `join_job_running` because `enforceAllowedAction` runs before checking `joinIdem`) |

**Limitations of this `v0.1.15-fix01` run**: real node join/removal with TLS pinning could not pass on `pcs 0.12.1` because `pcs` does not write `ssl_cert` to `/var/lib/pcsd/known-hosts` (and no `hacluster` password was available), and browser click-through was not performed.

### 10.6 Revalidation v0.1.16 — pcsd pin store (2026-12-02)

Same 3-VM Ubuntu 24.04 lab, local build `0.1.16-rc1` (commit `20257ef` + the pin
store) deployed on all three nodes with a `.pre-v0116-rc1` binary backup.
Evidence: `/tmp/opencode/lab-v0115-validation.md` and the job logs cited below.

| Test | Result | Evidence |
|---|---|---|
| Node removal still works on `pcs 0.12.1` | **PASS** | From `.11`: `DELETE /api/modules/ha/cluster/nodes/node1` with `confirm` launched `job_1796247063039263563`; status went `formed` 3/3 → **2/2** with quorum, `node1` left with no `corosync.conf`, empty CIB and `pacemaker`/`corosync`/`sbd` inactive |
| Real join with a pinned pcsd certificate | **PASS** | `POST /api/modules/ha/cluster/nodes` (`node1`, `address=10.0.0.10`) launched `job_1796247194032700232`, finished `done` at 100 %, cluster back to **3/3** quorate. `/opt/webkvm/pcsd-pins.json` (mode `0600`) now holds `node1=a1b2c3d4…`, learned on the first probe because the host was already trusted in `known-hosts` |
| DNS coherence preflight refuses a poisoned name | **PASS** | First attempt failed at `preflight_dns` with `explicit address 10.0.0.10 does not match forward DNS for node1 (203.0.113.5, 2001:db8::5, …)`: the lab search domain `example.com` now has a public `node1` record, so the short name resolves to the internet. Preflight stopped before any mutation |

**Second pass with the final `0.1.16-rc2` binary** (same lab, same day):

- `GET /cluster/status` now returns `pcsd_pins` per node; on `.11` it reported
  `node1: true` (learned earlier) and `false` for the two nodes that had
  never been probed from that host — the pin is local state, not cluster-wide.
- Second remove + join of `node1` with the stored pin: removal job `done`
  with `verify_removed` reporting *"node node1 removed cleanly: 2/2
  surviving nodes online, quorum ok; target clean"* — this is the strict path
  (the pin existed, so the peer was verified instead of learned).
- Retrying the join with the same `idempotency_key` while the job was running
  returned `HTTP 202` with the **same** `job_id` (`job_1796250311483883541`)
  instead of `409 action_not_allowed`; the join then completed and the cluster
  returned to 3/3.

**Lab prerequisites changed by this run**: `/etc/hosts` on the three nodes gained
`10.0.0.10 node1`, `10.0.0.11 node2` and `10.0.0.12 node3`
(backup `/etc/hosts.pre-v0116`). Without them the join is correctly refused — the
cluster names must not resolve through a public wildcard.

**Limitations**: the pin is trusted on first contact by design (the host was
already authenticated), so this run proves the pin is *recorded and reused*, not
that a wrong peer is rejected against a pre-provisioned pin — that branch is
covered by `TestPinnedPCSDClientFailsClosed`. `pcs host auth` itself was not
re-run because the `hacluster` password was not available; the existing
`known-hosts` token was reused. Browser click-through was still not performed
(the run used the HTTP API with a locally signed admin JWT); the UI sends the
same trimmed `host` to auth and to join, so the pin key matches, and the flow
itself is covered by the `clusterJoin`/`clusterRemove` happy-dom tests.


Not tested live (still):

- Debian 13, Rocky 8, RHEL with a subscription, an official-repo pacman install
  on Arch (no package of the stack is official there), real hardware watchdogs.
- The remote serial console and SPICE (noVNC and remote editing are validated).
- Enabling HA on a real KVM VM **through the UI** (the live pass used the API
  with Incus workloads), `cib-push --config`, bulk operations.
- The UI "Test fencing" flows (watchdog-only SBD makes this unreliable; needs
  `fence_pve` or BMC). Snapshots with disks. Full LINSTOR database restore.
- Browser click-through of the cluster formation, node-join, and node-remove UI.

Limits:

- A single-host test setup does not protect from losing that host or its root disk.
- No live migration of Incus instances: a move is stop + start.
- Creating a new 3-replica LINSTOR volume needs all three members online.
- Removing a node that is already down is CLI-only: the web flow preflights the
  target over SSH and refuses an unreachable host. Use
  `sudo pcs cluster node remove <name>` plus manual DRBD/LINSTOR cleanup.
- Class L routes only work from the node's own WebKVM. Per-node local state:
  VM power/snapshot schedules and cover files are node-scoped (composite
  keys) since the collision fix; alert/metric history is still keyed by VM
  name and can conflate same-named VMs of different nodes in fleet views
  (read-side only, no action is executed on the wrong node).
- Alert delivery is not configured: `webkvm-ha-health-check` only writes to the
  journal (add `OnFailure=` to its unit).
- Runtime settings precedence: on first start, `configstore` materializes
  schema defaults into `config.json` and `main.go` applies `config.json` over
  `config.Load()`, so `server.bind_addr` and `server.port` in `config.json`
  win over the `BIND_ADDR` and `PORT` environment variables after the first
  boot. `server.incus_enabled` is the exception, seeded from `cfg`
  (`WEBKVM_INCUS_ENABLED`) before initializing the store (see also
  [DOCKER.md](../DOCKER.md)).

### 10.7 Scope of v0.1.16-fix01 (2026-12-04)

This hotfix changes the standalone source updater and System Status only; no HA-specific code changed and no new HA lab run was performed.

### 10.8 pcsd identity model (audit finding #8, unreleased, pending lab)

Replaces the trust-on-first-use pin of 10.6. Protocol taken from the official
pcs sources (ClusterLabs/pcs v0.12.1, commit `89d9bfd`); **not yet validated
against a real pcs/pcsd 0.12**.

**Validation status (2026-12-05): NO-GO for global HA stability.** A disposable
two-node lab was prepared, but the operator stopped it before running it because
the lab would run on the same Proxmox host that had just rebooted. Unit and
isolated-package tests pass; the real-lab checks at the end of this section
remain open. Do not declare HA stable until they pass.

- **Root of trust:** the SHA-256 of the node's pcsd certificate, read on the node
  itself (`openssl x509 -in /var/lib/pcsd/pcsd.crt -noout -fingerprint -sha256`
  from the console or an already verified SSH session) and entered in **Add node**
  by an admin. WebKVM never learns a pin from the network.
- **Store:** `DATA_DIR/pcsd-identities.json` (mode `0600`, versioned, written
  under a lock with compare-and-swap; a corrupt store fails closed and is never
  overwritten).
- **Assisted authentication:** WebKVM no longer hands the password to
  `pcs host auth`, because pcs 0.12 sets `SSL_VERIFYPEER=0`
  (`pcs/common/node_communicator.py`). Instead, WebKVM does three things:
  1. Before any password is used, it verifies this node's own pcsd. The address
     comes from the local node's `dest_list` in `known-hosts`, and the
     connection is pinned to `/var/lib/pcsd/pcsd.crt`.
  2. It sends `POST /remote/auth` (`username`/`password`) to the target over the
     TLS connection pinned to the approved certificate. A different certificate
     fails the handshake before any byte of the request is written. Redirects,
     non-200 answers and malformed or oversized tokens (over 256 bytes) are
     rejected.
  3. It registers the token through the local pcsd
     `POST /remote/known_hosts_change` (`data_json` with `known_hosts_add` and
     `dest_list` `[{addr, port}]`), authenticated with this node's own token.
     pcsd saves and synchronises it like `pcs host auth`. The identity is
     approved only after this succeeds.

  `pcsd_local_unavailable` means this node is not in its own `known-hosts` or
  its endpoint does not present its `pcsd.crt`.
- **Join probe:** without an approved identity it returns `pcsd_pin_missing`
  before any connection; the token only travels over a TLS connection pinned to
  that identity (`pcsd_pin_mismatch` otherwise).
- **Rotation:** a different fingerprint is refused unless "This replaces the
  approved certificate" is ticked; the previous value is kept as `previous_sha256`.
- **Migration:** `pcsd-pins.json` / `webkvm-pcsd-pins.json` and `ssl_cert` in
  `known-hosts` are left untouched and never trusted. After upgrading, run
  **Add node** once per node with the fingerprint read on that node.
- **Limits that remain (pcs, not WebKVM):** after registration, pcs itself uses
  the stored tokens over its own connections without verifying certificates.
  This covers `pcs cluster node add` and other cluster commands
  (`node_communicator.py`: `token` cookie + `SSL_VERIFYPEER=0`), and very
  likely also pcsd's known-hosts synchronisation (Ruby client not reviewed). An
  on-path attacker on the cluster network can still capture a token during
  those operations. Use a trusted cluster network.
- **Pending real-lab checks:**
  - pcsd accepts `known_hosts_change` authenticated by the local node's token
    (FULL permission), both before a cluster exists and in a formed cluster.
  - The entry is persisted and synchronised.
  - The local node is present in its own `known-hosts`.

### 10.9 Validation slice for v0.1.17 (2026-12-05)

Scope: HA paths changed in v0.1.17: pcsd identity guard on workload moves
(API, `409 pcsd_pin_missing`), node-identity state in the cluster view,
reachability and self-resolution preflights, pcs version warning from dpkg,
and fencing opt-in at setup (`stonith-enabled=false` unless SBD is requested).

Environment: two Debian 13 VMs with pcs 0.12.0.2-1 forming a two-node cluster on
one Proxmox host, plus one Debian 13 VM where the WebKVM standalone installer and
libvirt were run. Binary: built from the source tree of the release candidate, before
the final commits of this release; the tag v0.1.17 has not been run as a binary on
the lab. Not tested: pcs 0.12.1 (the repository reference) and any second physical host.

| Check | Result | Evidence |
|---|---|---|
| Read-only state of the formed lab cluster | **Observed, not proof** | `pcs property config`: `stonith-enabled=false`; `pcs stonith status`: no stonith devices; `stonith_admin -L`: 0 fence devices; both nodes online, quorate, 0 resources |
| Reachability preflight on each planned peer (TCP 2224) | **PASS** | Both lab peers `peer_pcsd_port ok=true`; an unreachable address blocks only that node |
| Self-resolution preflight | **PASS for the failing case** | On the installer VM with its original `/etc/hosts`, the check fails as designed. The duplicated address in the message was fixed in this release |
| Known-hosts persistence after registration | **PASS (with caveat)** | `known_hosts_change` on the formed cluster returned HTTP 200; known-hosts version went from 4 to 5 on both nodes. Caveat: the entry already existed, so this does not prove a new entry |
| Wrong password on `POST /remote/auth` | **Documented limit** | pcsd answers HTTP 200 with an empty token, not 401. WebKVM treats an empty token as `pcs_host_auth_failed` |
| `known_hosts_change` without token | **PASS** | HTTP 401 `{"notauthorized":"true"}` |
| `/etc/hosts` fix survives reboot | **NOT validated** | On Debian 13 cloud-init's `update_etc_hosts` rewrote `/etc/hosts` at boot. `manage_etc_hosts: false` did not prevent it. Apply/revert works; persistence is open |
| Standalone installer on a clean VM | **PASS** | `install.sh --dry-run` and real install; `/api/health` status ok, libvirt ok; smoke test passed (domain running) |
| Identity refusal on workload moves | **Unit and API tests only** | `TestMoveHAWorkloadRefusesUnapprovedTargetBeforePCS` records every command and checks none runs after the refusal. Not exercised on the lab cluster |
| Fencing opt-in default (`stonith-enabled=false`) | **Unit tests only** | Command sequence pinned by tests. Not exercised by a setup on a formed cluster |
| Fencing (fence_pve or SBD) | **NOT validated** | No fence device has ever been configured and tested in a formed cluster. `fence_pve` is not installed on the development machine, so its argument names were not checked against `fence_pve -o metadata` |
| Full automated suite | **PASS** | `go test -race ./...`; golangci-lint 0 issues; frontend unit and DOM suites; i18n and component checks |

Limitations of this run:

- No second physical host, IPMI, PDU or shared storage exists in the lab. A
  node-loss or network-partition test was therefore not possible.
- The lab cluster has `stonith-enabled=false`, so it does not reproduce the
  pre-v0.1.17 default (`stonith-enabled=true` with softdog SBD).
- Two-node quorum without a tiebreaker has no safe automatic mode. Manual
  failover only.
- Node removal evacuates with `pcs node standby`, which bypasses the identity
  guard. This is a documented exception, to be routed through the guard later.

Verdict for this release: **the identity placement guard and the opt-in fencing
default are validated only by unit and API tests. Fencing is not validated. HA
automatic failover must not be used in production.**

### 10.10 Validation slice for v0.1.17-fix01 (2026-12-07)

Scope: no HA code paths are touched. The hotfix makes `/etc/webkvm` and the
libvirt directories optional in the systemd unit and recreates the configuration
directory before a standalone update. Nothing in `backend/internal/ha`, the
cluster module or the fencing defaults changed.

Environment: one disposable Debian 13 VM (KVM, 2 vCPU, 2 GB) on the lab host,
with the release binary built from this branch and the real
`scripts/webkvm.service` unit; libvirt 12.9 from `trixie-backports`.

| Check | Result | Evidence |
|---|---|---|
| Patched unit starts with `/etc/webkvm` and `/var/lib/libvirt` absent | **PASS** | Service active and `/api/health` returned 200 with `status: ok` and `libvirt: ok` |
| Previous unit fails with the configuration directory absent | **PASS** | `ExecMainStatus=226`, `Failed to set up mount namespacing` |
| Creating the directory recovers the previous unit | **PASS** | Active and healthy after `mkdir -p -m 0755 /etc/webkvm` and a restart |
| Standalone updater recreates the directory and passes health | **PASS** | Real update against the published release: `update complete`, directory created, health 200 |
| Forced startup failure triggers recovery | **PASS** | The updater keeps the previous binary, reports the failed restart and the host recovers |

Limitations: one VM; the deb/rpm packages were not rebuilt for this change and
the SMB and cluster checks are unit tests only. HA behaviour is unchanged and
automatic failover remains **not validated**; that gate stays open.

### 10.11 Scope of v0.1.18 (2026-12-07)

Scope: no HA code paths are touched. The release changes what happens when an
administrator deletes a team (its name is retired and the legacy group list can
no longer grant access), keeps the ownership record of every disk a VM deletion
preserves, stores the new capacity when a volume is resized, and takes the disk
quota reservation on both VM creation paths. It also carries the UI touch
target audit and two test and wait-time fixes. Nothing in `backend/internal/ha`,
the cluster module, the fencing defaults or the OCF agents changed.

Environment: development host, Debian 13, Go 1.26.9 and Node 22.

| Check | Result | Evidence |
|---|---|---|
| Backend unit and race tests | **PASS** | `go test -race ./...`: 49 packages ok, exit 0 |
| Frontend unit and DOM tests | **PASS** | 404 unit passed, 440 DOM passed |
| Vet, lint, format and build | **PASS** | `go vet ./...` clean, ESLint clean, Prettier clean, Vite build ok |
| i18n and undefined components | **PASS** | 5532 keys in en/es/ca, no undefined component |
| HA release gate | **PASS** | `scripts/check-ha-evidence.sh 0.1.18` finds this section in both runbooks |

Limitations: golangci-lint could not run offline on this host; CI runs it on
push. HA behaviour is unchanged and automatic failover remains **not
validated**; that gate stays open.

### 10.12 Scope of v0.1.18-fix01 (2026-12-07)

Scope: no HA code paths are touched. The patch stops an Incus dir pool from
reporting the host filesystem's used space as its own (the card and the LXC tab
say "usage not reported" and the metrics skip the pool), keeps a running
libvirt pool that belongs to another instance instead of redefining it at this
server's data directory, and logs why a storage pool creation failed. Nothing
in `backend/internal/ha`, the cluster module, the fencing defaults or the OCF
agents changed.

Environment: development host (Debian 13, Go 1.26.9, Node 22) and the lab host
for the deployment.

| Check | Result | Evidence |
|---|---|---|
| Backend tests for the affected packages | **PASS** | `incus`, `libvirt`, `metrics` and `api` ok; `poolAllocation` and `poolPathConflict` covered |
| Frontend unit and DOM tests | **PASS** | 404 unit, 440 DOM; Prettier, ESLint, i18n and undefined components clean |
| Pool card and LXC tab on the lab host | **PASS** | Playwright: three cards with capacity, Incus shows "Usage not reported", no console errors after login |
| Second instance with a different `DATA_DIR` | **PASS** | `pool_path_conflict` logged for both pools; `virsh pool-dumpxml` still points at `/opt` and both stay active |
| Failed pool creation leaves a server-side trail | **PASS** | 500 plus `pool_create_failed` with name, type, purpose, path and cause |
| HA release gate | **PASS** | `check-ha-evidence.sh 0.1.18-fix01` finds this section in both runbooks |

Limitations: a real Incus dir usage needs a filesystem walk and is not
implemented; the card says "usage not reported" instead of guessing. HA
behaviour is unchanged and automatic failover remains **not validated**.

### 10.13 Scope of v0.1.19 (2026-12-09)

Scope: no HA code paths are touched. 0.1.19 lands the security-review backlog
(auth/session durability, storage and quota ownership, request limits, cloud-init
substitution, appliance staging, CLI TLS), the Proxmox VE migration section and
the UI/accessibility pass. Nothing in `backend/internal/ha`,
`backend/internal/hainstall` or `backend/internal/hostsched` changed
(`git diff --stat` over those paths is empty); the only HA-adjacent edit is the
router contract test that follows the new handler wiring.

Environment: development host (Debian 13, Go 1.26.9, Node 20.19.2) and the lab
host `192.0.2.10` running the 0.1.19 build.

| Check | Result | Evidence |
|---|---|---|
| Backend tests | **PASS** | `go test ./...` ok for every package; `go vet` clean; `golangci-lint` 0 issues |
| Frontend unit and DOM tests | **PASS** | 452 unit, 468 DOM; ESLint, Prettier, i18n and undefined components clean |
| Deployment on the lab host | **PASS** | health, SPA, `/api/vms` and `/api/storage/browse` answer 200; `webkvm version` reports 0.1.19 |
| Auth flows against the lab host | **PASS** | 22/22 API checks: login origin/JSON rules, TOTP and backup-code login with replay rejection, refresh rate limit, password change invalidating pending MFA, logout revocation |
| HA release gate | **PASS** | `check-ha-evidence.sh 0.1.19` finds this section in both runbooks |

Limitations: no new live HA slice was run for this version because the HA paths
are untouched; the last live cluster run remains §10.10 (v0.1.17-fix01).
Automatic failover is still **not validated**.

### 10.14 Scope of v0.1.20 (2026-12-11)

Scope: no HA code paths are touched. 0.1.20 makes backups stop reporting
success for work they did not do (an NFS/SMB target whose share is not mounted,
a partial SFTP/S3 upload, a restore missing files of the run, an incremental run
that silently dropped containers, a VM whose disk was skipped), refuses 3D
acceleration when the host cannot load `libEGL.so.1`, and retries the release
check behind the System status update card. `git diff` over
`backend/internal/ha`, `backend/internal/hainstall` and
`backend/internal/hostsched` is empty.

Environment: development host (Debian 13, Go 1.26.9, Node 20.19.2) and the
disposable lab instance `pw-ui-020` (Incus container on `192.0.2.10`, built
from this tree with `make build VERSION=0.1.20`).

| Check | Result | Evidence |
|---|---|---|
| Backend tests | **PASS** | `go test -p 1 -race ./...` ok for every package; `go vet` clean |
| Frontend unit and DOM tests | **PASS** | 452 unit, 473 DOM; ESLint, Prettier, i18n, hardcoded-Spanish and undefined-components checks clean |
| Installer and updater checks | **PASS** | `test-installer.sh`, `test-updater.sh` and `test-ha-stack.sh` |
| Deployment on the lab host | **PASS** | health and SPA answer 200 over TLS; System status reports `v0.1.20` |
| Backup target guard (B-07) | **PASS** | an NFS target pointing at an unmounted path fails the job with `mount nfs at "…" before running the backup` |
| In-app updater (release mode) | **PASS** | published `v0.1.17-fix01` → `POST /api/system/update` → `0.1.19` with the published SHA-256; rollback via `webkvm.previous` and re-update; a forged `SHA256SUMS` aborts and leaves the binary untouched |
| HA release gate | **PASS** | `check-ha-evidence.sh 0.1.20` finds this section in both runbooks |

Limitations: no new live HA slice was run because the HA paths are untouched;
the last live cluster run remains §10.10 (v0.1.17-fix01). Automatic failover is
still **not validated**. SFTP, S3 and PBS were not exercised against real
servers in this version; their paths are covered by tests with fake clients.

### 10.15 Scope of v0.1.21 (2026-12-11)

Scope: no HA code paths changed beyond the cluster-formation fixes: the state
probe ignores the distro's placeholder `corosync.conf` and the empty CIB, the
authentication step parks the placeholder (keeping a `.webkvm-backup` copy) and
bootstraps a node's own `known-hosts`, cluster members are exempt from the SSH
jail (and legacy bans are removed at startup), and formation parks the
placeholder on registered members over the managed SSH channel. `git diff` over
`backend/internal/ha` is limited to those files.

Environment: two three-node labs on the lab host (`192.0.2.10`, nested KVM,
watchdog `i6300esb`): Debian 13 (`192.0.2.11`–`192.0.2.13`) and Ubuntu 26.04.1
(`192.0.2.21`–`192.0.2.23`), WebKVM `0.1.21`.

| Check | Result | Evidence |
|---|---|---|
| Formation on Debian 13 via API | **PASS** | `3/3` nodes, quorum, `stonith enabled`; no manual steps |
| Formation on Ubuntu 26.04.1 via API | **PASS** | `3/3`; `parked the distro corosync.conf on wk-u2, wk-u3` |
| Upgrade from a broken node (0.1.20 state) | **PASS** | 0.1.20 answered `pcsd_local_unavailable`; after updating, auth + `hosts-fix` + setup formed the cluster and parked both peers |
| Legacy peer ban | **PASS** | an nftables ban inserted by hand disappeared after restarting WebKVM; cluster stayed quorate; the API now refuses to ban a member |
| Live migration over NFS | **PASS** | `virsh migrate --live` in 1.8 s, domain `running` on the target |
| Node loss (kernel panic) | **PASS** | watchdog reset, node back in ~60 s, quorum kept |
| Restore verification | **PASS** | restored archive booted and `qemu-guest-agent` answered in 24 s (`passed`), throwaway domain removed |
| HA release gate | **PASS** | `check-ha-evidence.sh 0.1.21` finds this section in both runbooks |

Limitations: workload HA still requires DRBD (a node crash does not restart a
VM whose disks live on NFS/iSCSI); fencing was exercised with the virtual
watchdog only; automatic failover remains **not validated**; dnf/pacman were not
exercised.

### 10.16 Scope of v0.1.22 (2026-12-13)

No HA code paths changed in this release (`git diff v0.1.21..HEAD -- backend/internal/ha` is empty). The v0.1.21 cut above still applies; this release covers UI, audit chaining, ISO download controls, the host terminal PTY and Incus guest/clone support.

### 10.17 Scope of v0.1.23 (2026-12-15)

No HA code paths changed in this release (`git diff v0.1.22..HEAD -- backend/internal/ha` is empty). The v0.1.21 cut above still applies; this release covers the cluster move page, KVM migration dialog and remote MultiView consoles, actionable migration/start errors, cluster-wide user account replication with offline merge and tombstones, migration owner/disk ownership carry, netfs qcow2 flattening, and updater CLI installation.

### 10.18 Scope of v0.1.23-fix01 (2026-12-18)

No HA code paths changed in this patch (`git diff v0.1.23..v0.1.23-fix01 -- backend/internal/ha` is empty). This is a security refresh of the Go toolchain and `golang.org/x/*` modules; the v0.1.23 scope above and the v0.1.21 cut still apply.

### 10.19 Scope of v0.1.24 (2026-12-18)

- Notifications for node down or back, loss of quorum, fencing, failover, a workload that will not start and DRBD problems, while the Cluster/HA module is on.
- Installing Pacemaker on new Debian and Ubuntu nodes leaves an empty cluster behind, and forming the real one failed with `cluster_exists`. The installer and the wizard now set aside those default `corosync.conf` and CIB files; a cluster with resources or more nodes is never touched.
- HA for a KVM VM works when its DRBD volume is on fewer nodes than the cluster: only the nodes with a copy are used.
- Removing a node checks its DRBD copies on DRBD 8.4 too, which does not name the other node.
- The OCF agents are written on every installation, not only by the packages.
- Fencing did not change.

Validated on a real three-node Debian 13 cluster (Pacemaker, SBD, DRBD 8.4): formation from scratch, a node lost to its watchdog and the takeover of its workload, the panel in HA with a virtual IP, and a KVM VM under HA (8.6). The v0.1.21 cut above still applies.

### 10.20 Scope of v0.1.25 (2026-12-27)

No HA code paths changed in this release (`git diff v0.1.24..HEAD -- backend/internal/ha` is empty). The v0.1.24 cut above still applies. This release covers native host/libvirt/Incus networking with protected external networks, the ZimaOS Incus sysext compatible with kernels 6.12 and 6.18 (gzip SquashFS and bundled AppArmor 5 parser), VM serial console binary frames and stream lifecycle fixes, USB passthrough ID parsing and 4xx status codes, Incus duplicate-network 409 responses, and the ZimaOS App Store/LXC/backup validation fixes.

### 10.21 Scope of v0.1.26 (2026-12-31)

No HA code paths changed in this release (`git diff v0.1.25..HEAD -- backend/internal/ha` is empty). The v0.1.24 cut above still applies. This release covers the jail ban-release fix, the Docker/App Store update path and service-status fallbacks, host capability probing through the explicitly configured libvirt URI, the embedded ZimaOS Incus bootstrap with Status reporting, the ZimaOS documentation reorganization, faster test-only bcrypt cost and the i18n checker's computed-prefix detection.

### 10.22 v0.1.27 scope (2026-12-31)

The HA code is unchanged from v0.1.26. On 2027-01-01 we tested the packaged `ocf:webkvm:webkvm` agent on two disposable Debian 12 VMs with Corosync quorum and Pacemaker. Putting the active node in standby moved the service to its peer. We repeated the move in reverse. After each move, HTTPS `/api/health` returned 200 on the active node and the other service was inactive. When we stopped the active service directly, the 10-second monitor detected the failure and Pacemaker restarted it. The endpoint returned 200 again.

Each VM used its own data directory. Fencing was disabled only in this isolated lab. This test did not cover state continuity, a VIP, node loss, fencing, replicated storage or guest failover. The earlier v0.1.24 evidence still applies to those scenarios.

### 10.23 v0.1.28 scope (2027-01-01)

HA code and the OCF agent are unchanged since v0.1.27. The evidence and limits in §10.22 still apply. Failover was not repeated for this security update.

### 10.24 Scope of v0.1.28-fix01 (2027-01-02)

No HA code paths changed in this patch (`git diff v0.1.28..v0.1.28-fix01 -- backend/internal/ha` is empty). The v0.1.28 scope above still applies; this patch tightens metrics history path handling and has no HA behaviour changes.

## 11. Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| UI blank or unreachable from your PC | You used a private cluster address | Use the LAN VIP or the node's `ui_url`; set `ui_url` per node |
| `ssh_auth_denied` right after authorizing | Command run as the wrong user or on the wrong node; `~/.ssh` or `authorized_keys` permissions; the pool cached an earlier failure | Run the command as the node user in the registered `user@host`; check `chmod 700 ~/.ssh; chmod 600 ~/.ssh/authorized_keys`; press "Test connection" again (an explicit test bypasses the failure cache) |
| `host_key_unpinned` | Host key never confirmed | "Check host key", compare with `ssh-keygen -lf`, pin |
| `host_key_changed` | Node reinstalled or SSH keys regenerated, or an impostor | If reinstalled: check again and "Replace pinned key" after verifying on the node. If not: treat as a security incident |
| `transport_unsupported` | libvirt client without the configured transport | Set `cluster.libvirt_transport` to `libssh`, `libssh2` or `ssh` |
| `libvirt_unavailable` | `libvirtd`/`virtqemud` down, no `virt-ssh-helper`/`nc` | Start the daemon, install the helper |
| `incus move` fails or HA move fails | Instance `RUNNING` on another online member (the agent never moves it), local root pool, member offline, or `Parent device ... doesn't exist` | Stop the instance first; use a `linstor`/`ceph` pool; bring the member online; fix the NIC network (below) |
| `Parent device "vmbr0" doesn't exist` | A profile NIC uses a bridge present on one member only | Use the `ha-lan` profile (8.3) or a cluster-wide network; `incus config device ...`/`incus profile ...` then start again |
| `nic_network_not_on_all_members` on enable | Same cause, caught before enabling | Apply the commands shown under "How to fix" |
| Incus member shows `Evacuated` | Native healing (or a manual evacuation) moved its instances | `incus cluster restore MEMBER`; make sure `cluster.healing_threshold` is `0` |
| `409 precondition_failed` on enable | Cluster requirements missing | Read `blockers`: usually run the fencing test (section 5) |
| `409 incus_healing_enabled` | Native healing is on | `incus config set cluster.healing_threshold=0` |
| `watchdog_only_unreliable` | Direct fence of a healthy node with watchdog-only SBD | Use "Simulate a failure" (5.2) |
| `host_auth_missing` in the wizard | `pcs host auth` not done | Set the `hacluster` password, then `pcs host auth` (4.2); "Re-check plan" |
| `cluster_exists` | A cluster is already configured here | The wizard will not touch it |
| Installer exit 12 / `units_active` | A cluster unit is running that was not before | Stop and disable it with the exact command shown |
| Installer exit 10 | Unsupported distro, experimental not accepted, HA repo or pacman databases missing | Follow the shown manual step, then `webkvm-cli ha deps check` |
| `409 pacemaker_managed` | The workload belongs to Pacemaker | Use Move/Pause/Disable HA or `pcs` |
| `rotation_unverified` | New SSH key not accepted by every node | Authorize it where it fails and "Test all nodes" |

## 12. Reference topology and day-2 operations

Example 3-node cluster architecture. In production, distribute nodes across separate physical hypervisors, failure domains, and power sources.

### 12.1 Topology

| Piece | Where |
|---|---|
| Incus cluster | `node-a` (192.0.2.10), `node-b` (192.0.2.12), `node-c` (192.0.2.11) |
| Private network | `198.51.100.10/.11/.12` on `eth1` |
| LINSTOR controller | VIP `198.51.100.30:3370`, promoted by `drbd-reactor` |
| WebKVM control plane | Private VIP `198.51.100.31:8080`; LAN VIP `192.0.2.13:8080` (`webkvm-vip-lan`) for your PC |
| WebKVM data | DRBD `webkvm_data` (1 GiB, 3 replicas) mounted at `/opt/webkvm` |
| HA VM disk | DRBD `kvm_data` (3 GiB, 3 replicas) mounted at `/var/lib/libvirt/images-ha` |
| Pacemaker groups | `webkvm-cp` (`webkvm-fs`, `webkvm-vip`, `webkvm-app`), `kvm-ha` (`kvm-fs`, `kvm-vm`) |

`node-a` can be excluded from groups with a location constraint if its local
storage or standalone non-HA workloads live under `/opt/webkvm` (e.g. standalone
`example-app`). The control plane is identified by the Pacemaker group named in
`ha.cp_group` (default `webkvm-cp`).

### 12.2 Daily checks

```bash
pcs status                                   # quorum, resources, fail counts
pcs resource failcount show
drbdsetup status                             # disk and peer state
curl -kfsS https://198.51.100.31:8080/api/health
curl -fsS http://198.51.100.30:3370/v1/nodes   # controller + Incus members
systemctl list-timers webkvm-ha-health-check.timer
```

The Nodes page shows the same state: `HA is active`, Pacemaker resources,
Incus fleet (3/3) and any cluster warnings.

### 12.3 Maintenance

Take one node out without fencing it (or use the "Standby"/"Resume" buttons,
which refuse a change that would lose quorum):

```bash
pcs node standby node-b        # resources move to node-c
# work on the node, then
pcs node unstandby node-b
```

Pause only the WebKVM service:

```bash
pcs resource disable webkvm-app
pcs resource enable webkvm-app
```

Reboot a member: put it in standby, reboot, wait for Incus/Corosync, then
unstandby. Never `systemctl enable webkvm`: Pacemaker starts the unit only on
the node that owns `webkvm-cp`.

A VM under Pacemaker (for example `ha-test`) belongs to Pacemaker. Use `pcs` or
the HA controls, not the power buttons; the API returns `409 pacemaker_managed`
on purpose.

### 12.4 Failover test (safe, no node kill)

```bash
t0=$(date +%s)
pcs node standby node-b
until pcs status | grep -q "webkvm-app.*Started node-c"; do sleep 2; done
echo "moved in $(( $(date +%s) - t0 ))s"
pcs node unstandby node-b
```

Validated in a test environment: failover completed in ~8 s for both groups,
including the cold stop/start of `ha-test`; the control plane moved in ~4 s.
Verify afterwards:

```bash
curl -kfsS https://198.51.100.31:8080/api/health
virsh domstate ha-test
```

### 12.5 Incus native healing

Native Incus healing (`cluster.healing_threshold`) must stay **off (0)**: it
evacuates members on its own and fights Pacemaker. The API only accepts 0. If a
member stays in state `Evacuated`:

```bash
incus config get cluster.healing_threshold    # must print 0 (or empty)
incus config set cluster.healing_threshold=0
incus cluster restore node-c
```

### 12.6 The `ocf:webkvm:incus` agent

The OCF agent `ocf:webkvm:incus` (`/usr/lib/ocf/resource.d/webkvm/incus`,
installed by WebKVM) runs one Incus instance as a Pacemaker resource.
`start` brings the instance up on the local member, cold-moving it first
(`incus move --target`) when it is stopped elsewhere or its member is offline;
`stop` shuts it down gracefully and forces only after `stop_timeout`; `monitor`
reports it running only when it is `RUNNING` on the local member. There is no
live migration: a move is stop + start.

Prerequisites: remote pool (`validate-all` rejects local drivers),
`boot.autostart=false`, `cluster.healing_threshold=0`, working fencing (the
agent relies on Pacemaker having fenced the old node before `start` runs
elsewhere).

The packages ship it, and WebKVM writes it on any installation as soon as the
node has the cluster packages.

Test it **only on a throw-away test instance** (ocf-tester starts and stops it
repeatedly):

```bash
ocf-tester -n x -o instance=NAME -o project=default /usr/lib/ocf/resource.d/webkvm/incus
```

Parameters: `instance` (required), `project` (`default`), `stop_timeout` (60 s),
`move_wait` (90 s, how long `start` retries the move while Incus still sees the
source member online).

Failure model: the agent never moves a running instance: if it is `RUNNING` on
another member that is online (or whose state cannot be read), `start` fails
with rc 1 and nothing is touched. It only moves `STOPPED` or `ERROR` instances
(`ERROR` is what a member lost after fencing shows). If the Incus daemon is
unreachable, `monitor` and `stop` fail and Pacemaker fences the node. The
offline harness is `sh packaging/ocf/test/run.sh` (67 scenarios, simulated).

### 12.7 Boot after a fence

All members carry a `systemd-networkd-wait-online` drop-in that waits only for
`eth1` with a 20 s timeout. Without it, a fenced member could hang at boot on a
carrier-less `vmbr0` and never start Pacemaker. Do not remove
`/etc/systemd/system/systemd-networkd-wait-online.service.d/10-webkvm-ha.conf`.

### 12.8 Backups

Off-site, encrypted, daily backup recommendations:

- Script: `/usr/local/sbin/webkvm-ha-state-backup`
- Destination: `/mnt/backup-share/webkvm-backups/`
- Contents: `/opt/webkvm` (users, config, API tokens, TLS keys), Pacemaker CIB,
  DRBD/LINSTOR config, LINSTOR database tar, versions and status.
- Encryption: AES-256-CTR, key in `/etc/webkvm-ha-backup.key` on the host.
  **Losing that key makes every backup unreadable.**
- Retention: 14 days. Timer: `webkvm-ha-state-backup.timer`.
- Integrity: SHA-256 written next to each file; verify and test decrypting
  every archive before finishing.
- Application config backups exclude `cluster-ssh/` (the managed SSH key).

Restore rehearsal (validated in a test environment): copy the archive to a standby
member, decrypt, extract into `/tmp`, point `DATA_DIR` at the copy, start a
second `webkvm` on `127.0.0.1:18080` and query it with `webkvm-cli`. The
restored instance answered health 200, listed `example-app` and returned the
`admin` user. Validate restoration in your environment before trusting backups.

A full LINSTOR database restore requires stopping the controller and the DRBD
resource, so treat it as a documented disaster recovery procedure.

### 12.9 Disaster recovery

1. If `webkvm_data` is corrupted: `pcs resource disable webkvm-cp`, re-create
   the ext4 filesystem only after copying the old volume aside, restore
   `/opt/webkvm` from the archive, then `pcs resource enable webkvm-cp`.
2. If the LINSTOR controller database is lost: restore the tar under
   `/var/lib/linstor` on the DRBD primary, then restart `drbd-reactor`.
3. If all physical hosts or shared storage pools are lost, recover from off-host
   backups: re-provision nodes, restore the encrypted backup from `backup-share`,
   and restart the stack.

### 12.10 Operational considerations

- Ensure physical nodes use independent power, disks, and network interfaces to avoid common failure points.
- Non-HA workloads (e.g. standalone `example-app` instances with local storage) must be backed up independently according to their application requirements.

### 12.11 Updating WebKVM in an HA cluster

The in-app **Update** button (`/#/status`) installs a binary on the node that
serves the panel and restarts its local `webkvm.service`. In an HA cluster that
unit is owned by Pacemaker: the button is **not** a cluster-wide updater and can
race the resource. Update every node with the same release.

Recommended rolling procedure (the control plane is down while the resource is
disabled, so announce a maintenance window):

1. Back up `/opt/webkvm` and the Pacemaker CIB; confirm `pcs status` shows
   quorum and no failed actions.
2. Disable the control-plane resource and wait for it to stop:
   ```bash
   sudo pcs resource disable webkvm-app --wait
   sudo pcs status
   ```
3. On **every** node, install the same release binary. `/usr/local/bin` is
   node-local; `/opt/webkvm` is the shared DRBD volume and must not receive the
   binary. From the release tarball:
   ```bash
   sudo cp -a /usr/local/bin/webkvm /usr/local/bin/webkvm.previous
   sudo install -m 0755 backend/webkvm /usr/local/bin/webkvm.new
   sudo mv /usr/local/bin/webkvm.new /usr/local/bin/webkvm
   sudo install -m 0755 packaging/standalone/update.sh /usr/local/bin/webkvm-update
   ```
   Or use the raw asset `webkvm-0.1.13-linux_amd64` with the same `install`/`mv`.
4. Re-enable the resource and verify:
   ```bash
   sudo pcs resource enable webkvm-app --wait
   sudo pcs resource restart webkvm-app
   curl -kfsS https://<VIP>:8080/api/health
   webkvm version        # 0.1.13
   ```
   Repeat `webkvm version` on each node.
5. AppArmor: existing VMs are migrated on the next WebKVM-managed start, revert
   or snapshot delete; no XML edit is needed. Pacemaker-managed VMs are started
   by Pacemaker, so update their XML only if you use WebKVM snapshot operations
   on them.
6. Rollback: disable the resource, restore `webkvm.previous` on every node,
   then enable it again.

Do not use the UI button as a cluster-wide update. Do not run
`systemctl enable webkvm` on a member: Pacemaker owns the unit.
