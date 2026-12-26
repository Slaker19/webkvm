# Node Cluster & Web Migration (KVM + Incus)

WebKVM supports moving both **KVM virtual machines** and **Incus containers** between nodes directly from the web UI.

## 1. Prerequisites

1. **Matching base versions** on both nodes (recommended: Debian 13 `trixie`, QEMU `11.1.3` from `trixie-backports` pinned with `apt-mark hold`, and native Incus `6.0.4`).
2. **Physical bridge (`br0`)**: both nodes bridged to the same LAN. On OpenMediaVault (OMV) hosts, manage `br0` in OMV (`System → Network → Interfaces`).
3. **Node peering & SSH**:
   - Register each peer in **Nodes** (`qemu+ssh://root@<peer-ip>/system`).
   - Generate the cluster SSH key, authorize it on the peer's `/root/.ssh/authorized_keys`, and pin the peer's SSH host key.
   - Add peer IPs (`/32`) to the WebKVM firewall/jail whitelist so failed probes never lock out a cluster peer.
4. **Incus cluster**:
   - Initialize the cluster on the node that already holds containers (`incus cluster enable`), then join the second node (`incus admin init --preseed`) with the same storage pool name (`webkvm-incus`).
5. **Shared NFS storage (for fast KVM live & offline migrations)**:
   - Export an NFS share (e.g., `/export/kvm-shared` with `rw,no_subtree_check,no_root_squash` in OMV).
   - Mount it as a `netfs` storage pool in WebKVM at the **exact same path** (`/mnt/kvm-shared`) on both nodes.

## 2. Migrating a KVM VM from the Web UI

1. Open the VM in **Virtual Machines → `<vm>`**.
2. Click **Migrate to node** in the sidebar.
3. Choose the destination node.
4. Options:
   - **Live migration (no downtime)**: enabled by default when the VM is running.
   - **Shared storage**: auto-detected when the VM's disks live inside a `netfs` pool (such as `/mnt/kvm-shared`). When unchecked during live migration, the disks are copied over the network and the ones of the source are deleted at the end, unless another VM uses them. It is refused if the destination already has a file at the same path.
   - **Offline migration**: requires **Shared storage** to be enabled so the destination node can access the same disk path.
   - **CPU model**: if the two hosts have different CPU models/XSAVE flags, use a portable CPU model (such as `qemu64` / `host-model`) instead of `host-passthrough` so live migration succeeds in both directions.
   - **Networks**: the destination needs a bridge or network with the same name that the VM uses. The dialog checks it when you choose the node and names the missing one.
5. Click **Migrate**. The cloud-init CD, the UEFI settings and the TPM go with the VM. If its disk depends on a base image that only the source has, that part is copied into the disk first. Do not close the tab: that cancels the migration. Once complete, the UI navigates to the VM on its new host.
6. The VM's **owner account** is carried to the destination if it does not exist there yet (same password, role, permissions, quotas and TOTP; existing local accounts are never overwritten), and the destination re-registers the disk ownership from the VM metadata.

### Cluster-wide user accounts

With managed cluster SSH between enabled libvirt nodes, user account changes replicate automatically (create, edit, delete, password, role, permissions, quotas, allowlists, 2FA/TOTP and session revocation):

- Each record carries a Lamport `revision` plus the originating node id. Deletions leave a persistent tombstone, so a node returning after downtime never resurrects a deleted account.
- Offline changes merge both ways when the node reconnects (`sync-state` / `apply` over SSH); the node with the newer revision wins, with the node id as deterministic tie-breaker.
- Pre-replication accounts that differ on two nodes without a revision are **not overwritten**: `webkvm-cli users sync` reports them under `conflicts`. Decide which panel is authoritative and run `webkvm-cli users promote <username...>` there (or simply edit the account), then sync.
- **Teams** (`teams.json` membership) replicate with the same revision/tombstone rules in a separate `teams-tombstones.json`, so group-based VM access matches on every node. Editing a team on the authoritative node bumps its revision and resolves a legacy conflict.
- Node-local profile data is not replicated on purpose: passkeys/WebAuthn credentials, OIDC subject, avatar image and last-login time stay per node.

## 3. Moving an Incus Container or VM from the Web UI

1. Open the Incus instance in **Virtual Machines → `<instance>`**.
2. Click **Move to member** in the sidebar.
3. Select an online target cluster member.
4. For **containers** and **VMs on local pools** (`dir`), stop the instance first, then move it (Incus transfers the rootfs between members).
5. **Live migration** in the Incus move dialog is enabled only for Incus VMs whose root pool is shared (`linstor`, `ceph`, `cephfs`, `netfs`).
