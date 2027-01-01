<script>
  import { zimaOS } from '$lib/platform.js';
  import EmptyState from '$lib/components/EmptyState.svelte';
  import Alert from '$lib/components/Alert.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import VmDetailSkeleton from '$lib/components/VmDetailSkeleton.svelte';
  import ProgressBar from '$lib/components/ProgressBar.svelte';
  import PasswordModal from '$lib/components/PasswordModal.svelte';
  import CredentialsModal from '$lib/components/CredentialsModal.svelte';
  import StatusBadge from '$lib/components/StatusBadge.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import Checkbox from '$lib/components/Checkbox.svelte';
  import Tabs from '$lib/components/Tabs.svelte';
  import { upsertTask, updateTask, finishTask } from '$lib/stores/tasks.svelte.js';
  import { onMount, onDestroy, untrack } from 'svelte';
  import { fade } from 'svelte/transition';
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { capabilities, loadCapabilities, supports } from '$lib/stores/capabilities.svelte.js';
  import { t, tHtml, getLocale } from '../lib/i18n.svelte.js';
  import { nicModels } from '../lib/utils/nicModels.js';
  import { expiryState } from '../lib/utils/expiry.js';
  import { vmDiskPools, containerPools, deployablePools, movablePools } from '$lib/purpose.js';
  import { isContainer } from '$lib/utils/computeType.js';
  import { guestNetworks, networkOptionLabel } from '$lib/utils/networkLabel.js';
  import { vmIps } from '$lib/utils/vmIps.js';
  import { motionDuration } from '$lib/utils/motion.js';
  import { events } from '$lib/stores/events.svelte.js';
  import { navigate, getRoute } from '$lib/router.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button, buttonVariants } from '$lib/components/ui/button';
  import { cn } from '$lib/utils.js';
  import { Input } from '$lib/components/ui/input';
  import { Card } from '$lib/components/ui/card';
  import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
  import DeleteVmDialog from '$lib/components/DeleteVmDialog.svelte';
  import BatchCloneModal from '$lib/components/BatchCloneModal.svelte';
  import BlockCard from '$lib/components/BlockCard.svelte';
  import TerminalPanel from '$lib/components/TerminalPanel.svelte';
  import VmAlertsTab from '$lib/components/vm-detail/VmAlertsTab.svelte';
  import VmScheduleTab from '$lib/components/vm-detail/VmScheduleTab.svelte';
  import VmHistoryTab from '$lib/components/vm-detail/VmHistoryTab.svelte';
  import VmFirewallTab from '$lib/components/vm-detail/VmFirewallTab.svelte';
  import VmConsoleTab from '$lib/components/vm-detail/VmConsoleTab.svelte';
  import VmMetricsTab from '$lib/components/vm-detail/VmMetricsTab.svelte';
  import VmSnapshotsTab from '$lib/components/vm-detail/VmSnapshotsTab.svelte';
  import VmGuestTab from '$lib/components/vm-detail/VmGuestTab.svelte';
  import VmCloudInitTab from '$lib/components/vm-detail/VmCloudInitTab.svelte';
  import VmOverviewCard from '$lib/components/vm-detail/VmOverviewCard.svelte';
  import VmHardwareTab from '$lib/components/vm-detail/VmHardwareTab.svelte';
  import VmDisksCard from '$lib/components/vm-detail/VmDisksCard.svelte';
  import VmSharedFoldersCard from '$lib/components/vm-detail/VmSharedFoldersCard.svelte';
  import VmNetCard from '$lib/components/vm-detail/VmNetCard.svelte';
  import VmUsbCard from '$lib/components/vm-detail/VmUsbCard.svelte';
  import VmPciCard from '$lib/components/vm-detail/VmPciCard.svelte';
  import * as Dialog from '$lib/components/ui/dialog';
  import Switch from '$lib/components/Switch.svelte';
  import RemoteNodeBanner from '$lib/components/RemoteNodeBanner.svelte';
  import { fetchConsoleFile, consoleFileErrorText, saveBlob } from '$lib/utils/consoleFile.js';
  import RemoteUnsupportedNotice from '$lib/components/RemoteUnsupportedNotice.svelte';
  import MoveMemberDialog from '$lib/components/MoveMemberDialog.svelte';
  import MigrateVmDialog from '$lib/components/MigrateVmDialog.svelte';
  import {
    isRemoteVm,
    isRemoteUnsupported,
    tabSupport,
    findNode,
    needsClusterAccess,
    vmHv,
    remoteLoadUnsupported,
    kvmMigrateTargets,
  } from '$lib/utils/remoteRoutes.js';
  import { vmNodeName } from '$lib/utils/nodes.js';
  import { safeStorage } from '$lib/utils/storage.js';
  import HaToggle from '$lib/components/HaToggle.svelte';
  import { clusterModule, refreshClusterModule } from '$lib/stores/clusterModule.svelte.js';
  import { haWorkloads, refreshHaWorkloads } from '$lib/stores/haWorkloads.svelte.js';
  import { isHaManaged } from '$lib/utils/haWorkloads.js';
  import {
    Play,
    PowerOff,
    Power as PowerIcon,
    RotateCw,
    Pause,
    PlayCircle,
    Terminal,
    Trash2,
    CopyPlus,
    Pencil,
    Info,
    Lock,
    Download,
    KeyRound,
  } from '@lucide/svelte';

  let { vmId, node, hv = '' } = $props();

  // Cluster node the VM lives on (empty/local = local hypervisor). Used to
  // route every API call for this VM to the owning node.
  const vmNode = $derived(node && node !== 'local' ? node : '');
  // hv selector sent with every per-VM call that names the node: the route's
  // hv, else the loaded VM's. Without hv=incus an Incus member's instance
  // would take the libvirt/SSH path on the backend (409 no_key).
  const vmHvSel = $derived(hv === 'kvm' || hv === 'incus' ? hv : vmHv(vm));

  let vm = $state(null);
  // Registry node of a remote VM (for its banner / the link to its own UI),
  // last load error (typed codes drive the Cluster access shortcut) and the
  // Incus members offered by "Move to member".
  let clusterNodes = $state([]);
  let loadError = $state(null);
  let incusMembers = $state([]);
  let showMoveMember = $state(false);
  let showMigrateVm = $state(false);
  const remoteVm = $derived(isRemoteVm(vm));
  const registryNode = $derived(findNode(clusterNodes, vm));
  const isIncusInstance = $derived(vm?.hypervisor === 'incus');
  const localNodeName = $derived(clusterNodes.find((n) => n.type === 'local')?.name || 'local');
  const nodeLabel = $derived(vmNodeName(vm, clusterNodes, localNodeName));
  const canMoveMember = $derived(
    isIncusInstance && !remoteVm && auth.isAdmin() && incusMembers.length > 1
  );
  const migrateTargets = $derived(kvmMigrateTargets(clusterNodes, vm));
  const canMigrateVm = $derived(
    !isIncusInstance && auth.isAdmin() && migrateTargets.length > 0 && !vmLocked
  );
  const tabBlocked = (id) => tabSupport(id, vm) === 'none';
  const vmLocked = $derived(isHaManaged(vm, haWorkloads.workloads));
  // v1.4 Fase 4: an LXD container has no KVM concepts (no chipset/UEFI/
  // TPM, no cdrom, no VNC, no per-disk attach). Sections and controls
  // below are gated on this derived flag (PLAN-LXD 5.4).
  const isContainerVm = $derived(vm && isContainer(vm));
  let snapshots = $state([]);
  let bootDevice = $state('hd');
  let hardwareTabRef = $state();
  let loading = $state(true);
  let error = $state('');
  let actionLoading = $state('');
  // Firewall rules + port forwards (local editing state).
  let fwRules = $state([]);
  let fwForwards = $state([]);
  // Class-L panels of a VM on another node (8.29 #1/#2): known up front from
  // the route classes, or learnt from a 501 that still slips through.
  let fwLoad501 = $state(false);
  let schedLoad501 = $state(false);
  const fwUnsupported = $derived(remoteLoadUnsupported(vm, 'firewall') || fwLoad501);
  const schedUnsupported = $derived(remoteLoadUnsupported(vm, 'schedule') || schedLoad501);
  // VM metadata (template flag, owner, etc.).
  let vmMeta = $state(null);
  // Power & Snapshot schedule.
  let schedStart = $state('');
  let schedStop = $state('');
  let schedSnap = $state('');
  let schedSnapMax = $state(3);
  let schedSaving = $state(false);
  // Inline notice shown when the user tries an action that requires
  // the VM to be shut off while it isn't. Shown as a pop-up dialog.
  let blockedNotice = $state('');
  let showBlocked = $state(false);
  // Password reset modal.
  let showPasswordModal = $state(false);
  let resetUsername = $state('');
  let resetPasswordValue = $state('');
  // Reset password error dialog.
  let showResetError = $state(false);
  let resetError = $state('');
  // Derived: `actionLoading` is a string ('' when idle). Without this
  // coercion, `disabled={actionLoading}` becomes `disabled=""` in
  // the rendered HTML, which is truthy and dims every button even
  // when no action is in flight.
  const busy = $derived(!!actionLoading);

  // Autostart: separate flag from actionLoading because the
  // autostart toggle is a fast PATCH-style operation that
  // shouldn't dim the Start/Shutdown buttons while in flight.
  // The visual state lives on `vm.autostart` (the Switch
  // mirrors it via its `checked` prop); on failure we restore
  // the previous value.
  let autostartSaving = $state(false);

  let snapName = $state('');
  let snapDesc = $state('');
  let snapMemory = $state(false);
  const allowMemorySnapshot = $derived(
    !isContainerVm && vm?.state === 'running' && vm?.firmware !== 'uefi'
  );

  // Metrics (Phase 21): in-memory time series per metric, updated via
  // SSE and on mount via a single REST fetch.
  let metrics = $state(null);
  let metricsUnsupported = $state(false);
  const last60 = (arr) => (Array.isArray(arr) ? arr.slice(-60) : []);
  const cpuPoints = $derived(last60(metrics?.cpu?.points));
  const ramPoints = $derived(last60(metrics?.ram?.points));
  const diskRPoints = $derived(last60(metrics?.disk_read?.points));
  const diskWPoints = $derived(last60(metrics?.disk_write?.points));
  const netRxPoints = $derived(last60(metrics?.net_rx?.points));
  const netTxPoints = $derived(last60(metrics?.net_tx?.points));

  // QEMU guest-agent telemetry is loaded by VmGuestTab itself (this page
  // used to ask for /guest-info a second time when the tab was opened).

  const networkModels = $derived(nicModels(t));

  // Add Disk state
  let showAddDisk = $state(false);
  let mountSource = $state('');
  let mountPath = $state('');
  let aDiskDevice = $state('disk');
  let aDiskBus = $state('virtio');
  let aDiskSize = $state(10);
  let aDiskPool = $state('webkvm-disks');
  let aDiskISO = $state('');
  let aDiskFormat = $state('qcow2');
  let aDiskVolumes = $state([]);
  let aDiskExistingVol = $state('');
  let aDiskZVol = $state('');
  let aDiskZVols = $state([]);
  let aDiskZVolsLoading = $state(false);
  let aDiskZVolCustom = $state(false);
  // Result of probing the selected existing disk (null = not probed yet).
  // Used to warn that the image already contains data before attaching.
  let aDiskProbe = $state(null);
  let aDiskProbing = $state(false);
  let aDiskForce = $state(false);
  let aDiskWWN = $state('');
  let aDiskSerial = $state('');
  let aDiskAlias = $state('');

  // Change ISO state
  let showChangeISO = $state(false);
  let cISOTarget = $state('');
  let cISOSource = $state('');

  // Resize Disk state
  let showResizeDisk = $state(false);
  let resizeDiskTarget = $state('');
  let resizeDiskSize = $state(10);
  let resizeDiskCurrent = $state(0);

  // Change Disk Bus state
  let showChangeBus = $state(false);
  let changeBusTarget = $state('');
  let changeBusCurrent = $state('');
  let changeBusNew = $state('virtio');

  // Add Net state
  let showAddNet = $state(false);
  let aNetNetwork = $state('default');
  // Remote VM, ADVANCED: libvirt 10 nodes cannot list their bridges, so the
  // operator types the exact bridge name instead of picking a libvirt network.
  const NIC_BRIDGE_RE = /^[A-Za-z0-9._-]{1,15}$/;
  let aNetCustom = $state('');
  let nicAdvanced = $state(false);
  const aNetCustomValue = $derived(aNetCustom.trim());
  const aNetCustomError = $derived(
    aNetCustomValue &&
      (!NIC_BRIDGE_RE.test(aNetCustomValue) ||
        aNetCustomValue === '.' ||
        aNetCustomValue.includes('..'))
      ? t('vmCreate.bridgeInvalid')
      : ''
  );
  function setNicAdvanced(v) {
    nicAdvanced = v;
    safeStorage.setItem('webkvm.createWizardMode', v ? 'advanced' : 'easy');
  }
  let aNetModel = $state('virtio');
  let aNetVlanTag = $state('');

  // Clone state
  let showClone = $state(false);
  let showBatchClone = $state(false);
  let cName = $state('');
  let cPool = $state('webkvm-disks');
  let cLinked = $state(false);

  // Move-storage state. Unlike a clone this produces no new instance:
  // the same VM ends up with its disks in a different pool.
  let showMove = $state(false);
  let movePool = $state('');
  let moveProgress = $state(null); // { pct, stage } while the job runs
  // Where the instance's storage lives now, read off its first writable
  // disk. Used only to drop that pool from the destination list — the
  // backend is the authority and rejects a same-pool move outright.
  const currentPool = $derived(
    (vm?.disks || []).find((d) => d.device !== 'cdrom' && d.pool)?.pool || ''
  );
  // Only pools of the instance's own world are offered: a VM cannot
  // live in a container pool and vice versa.
  //
  // A VM flagged as a template gains one extra destination: the
  // template pools, which exist to keep golden images apart from the
  // disks in daily use. Containers never get them — Incus owns their
  // storage and knows nothing of a libvirt template pool.
  const movePoolOptions = $derived(
    [
      ...deployablePools(pools, isContainerVm ? 'container' : 'vm'),
      ...(vmMeta?.template && !isContainerVm ? movablePools(pools, 'template') : []),
    ].filter((p) => p.name !== currentPool)
  );

  // Export state
  let showExport = $state(false);
  let exportTarget = $state('vmware');
  let exportProgress = $state(null);
  let exportAbort = $state(null);

  // Identity / metadata state (Phase 16)
  let showIdentity = $state(false);
  let identityTab = $state('alias'); // 'alias' | 'cover' | 'network' | 'notes' | 'groups'
  let eAlias = $state('');
  let eNotes = $state('');
  let eNotesOriginal = $state('');
  // Selected group names for this VM. A Set, not free text — a group
  // name can itself contain spaces (e.g. "APPS WEBS"), and the old
  // comma-or-space-separated text field silently split those into
  // separate, unregistered tags that never matched the real group.
  let eGroupsSet = $state(new Set());
  let eGroupsList = $state([]); // groups available to assign

  let coverFile = $state(null);
  let coverPreview = $state(null);
  let uploadingCover = $state(false);
  // The cover picker reads from the media library instead of keeping its
  // own private store of images: an image uploaded once should be usable
  // as a cover here, as an avatar, or both, without a second copy.
  let mediaItems = $state([]);
  let mediaLoading = $state(false);
  let mediaError = $state('');
  let vlanSupportByNetwork = $state({}); // networkName -> { supported, reason }
  let ifaceEdits = $state({}); // mac -> { mac, network, vlan, busy, error }
  let savingIdentity = $state(false);
  let notesStatus = $state(''); // '' | 'saving' | 'saved' | 'error'
  let notesError = $state('');

  // Confirm dialogs
  let confirmState = $state({
    open: false,
    title: '',
    description: '',
    confirmLabel: t('common.confirm'),
    variant: 'default',
    onConfirm: () => {},
    loading: false,
  });

  let pools = $state([]);
  let networks = $state([]);
  let isos = $state([]);
  // Current user's network allowlist (null until loaded). Empty/absent or
  // admin = every network; otherwise restricts the dropdowns below. Mirrors
  // VmCreate.svelte's myAllowedNetworks/vmNetworks exactly.
  let myAllowedNetworks = $state(null);
  const vmNetworks = $derived.by(() => {
    const usable = guestNetworks(networks, isContainerVm ? 'container' : 'vm');
    if (auth.role === 'admin') return usable;
    if (myAllowedNetworks && myAllowedNetworks.length) {
      return usable.filter((n) => myAllowedNetworks.includes(n.name));
    }
    return usable;
  });

  // Which of the 4 tabs is showing. 'overview' bundles the spec/metrics/
  // serial-console/firewall/schedule cards that used to be freestanding
  // blocks — see BlockCard/vmLayout.svelte.js.
  let activeSection = $state('overview');
  const sectionTabs = $derived(
    [
      { id: 'overview', label: t('vmDetail.overview') },
      !isContainerVm ? { id: 'console', label: t('vms.openConsole') } : null,
      {
        id: 'terminal',
        label: isContainerVm ? t('terminal.terminalShellTab') : t('terminal.serialTab'),
      },
      { id: 'hardware', label: t('vmDetail.hardware') },
      !isContainerVm ? { id: 'cloudinit', label: 'Cloud-Init' } : null,
      { id: 'disks', label: t('vmDetail.disks') },
      { id: 'net', label: t('vmDetail.networkInterfaces') },
      // Guest-agent telemetry is a KVM-only concept: containers have
      // no qemu-guest-agent and the host sees their state directly.
      !isContainerVm ? { id: 'guest', label: t('vmDetail.guestTab') } : null,
      { id: 'history', label: t('vmDetail.history') },
      { id: 'alerts', label: t('vmDetail.alerts') },
      { id: 'snaps', label: t('vmDetail.snapshots') },
    ].filter(Boolean)
  );

  // The serial WebSocket opens only once its tab is shown for a running VM
  // (8.29 #5): a stopped VM used to open /serial on every detail load, wait
  // 30 s for serial_grace_exhausted and write console.serial.open to the
  // audit log. Once opened it stays mounted so switching tabs keeps it.
  let serialWanted = $state(false);
  $effect(() => {
    if (
      !serialWanted &&
      activeSection === 'terminal' &&
      (vm?.state === 'running' || vm?.state === 'paused')
    ) {
      serialWanted = true;
    }
  });

  function gotoSerial() {
    activeSection = 'terminal';
    queueMicrotask(() => {
      document.getElementById('vm-serial-block')?.scrollIntoView({
        behavior: 'smooth',
        block: 'start',
      });
    });
  }

  async function openConsole(mode = 'vnc') {
    // /console/{id} does not go through node dispatch: a VM on another
    // node uses the in-page console (noVNC tab / .vv download) instead.
    if (remoteVm) {
      activeSection = 'console';
      return;
    }
    try {
      const { vnc_ticket } = await api.getVNCTicket(vmId);
      const modeParam = mode === 'spice' ? '&mode=spice' : '';
      window.open(
        `/console/${encodeURIComponent(vmId)}?vt=${encodeURIComponent(vnc_ticket)}${modeParam}`,
        '_blank',
        'noopener,noreferrer'
      );
    } catch (e) {
      toast.error(e.message);
    }
  }

  // Set while a delete is in flight / done: every loader and event
  // handler bails out so the page stops hitting endpoints of a VM that
  // no longer exists (/boot 500, /metrics 404) before navigating away.
  // Not $state — nothing renders from it.
  let deleting = false;
  let unsubscribeEvents = () => {};

  function onDeleteStart() {
    deleting = true;
  }
  function onDeleteFailed() {
    deleting = false;
  }
  function onVmDeleted() {
    deleting = true;
    unsubscribeEvents();
    clearAllTimers();
    navigate('/vms');
  }

  onMount(() => {
    nicAdvanced = safeStorage.getItem('webkvm.createWizardMode') === 'advanced';
    if (auth.isAdmin()) {
      refreshClusterModule().then(() => {
        if (clusterModule.enabled) refreshHaWorkloads();
      });
    }
    // A route without an id (e.g. an inaccessible VM link) must not
    // fire /api/vms/undefined/* requests.
    if (!vmId) {
      loading = false;
      return;
    }
    loadCapabilities();
    // Metrics are asked for by load() once the VM is known: a remote VM's
    // /metrics is class L (501) and must not be requested at all.
    load();
    // Deep link: /vms/:id?serial=1 scrolls to the embedded serial console.
    if (getRoute().query?.serial === '1') later(gotoSerial, 400);
    const offMetrics = events.onVmMetrics((e) => {
      if (deleting || e.vm_id !== vmId) return;
      metrics = e.data;
    });

    // Subscribe to VM state events for this VM
    const off = events.onVmState((e) => {
      if (deleting || e.vm_id !== vmId) return;
      if (vm && vm.state !== e.state) {
        vm = { ...vm, state: e.state, name: e.name || vm.name };
        // Light refetch to update uptime/ip
        load(true, true);
        if (e.state === 'running') waitForIp();
      }
    });
    waitForIp();
    let unsubscribed = false;
    unsubscribeEvents = () => {
      if (unsubscribed) return;
      unsubscribed = true;
      off();
      offMetrics();
    };
    return unsubscribeEvents;
  });

  // One-shot timers (deep-link scroll, notes/export feedback)
  // are tracked and cancelled on unmount.
  let timers = [];

  function later(fn, ms) {
    const id = setTimeout(() => {
      timers = timers.filter((x) => x !== id);
      fn();
    }, ms);
    timers.push(id);
    return id;
  }

  // The guest gets its address some seconds after it starts, and no event says so.
  function waitForIp(delays = [4000, 6000, 10000, 20000, 40000]) {
    if (!delays.length) return;
    later(() => {
      if (vm && (vm.state !== 'running' || vmIps(vm).length)) return;
      load(true, true);
      waitForIp(delays.slice(1));
    }, delays[0]);
  }

  function clearAllTimers() {
    for (const id of timers) clearTimeout(id);
    timers = [];
  }

  // Set once the page is left: loads that answer afterwards drop their
  // result (writing state and then reading a $derived such as remoteVm of a
  // destroyed component is Svelte's `derived_inert`).
  let destroyed = false;
  onDestroy(() => {
    destroyed = true;
    unsubscribeEvents();
    clearAllTimers();
  });

  let metricsRequested = false;
  async function loadMetrics() {
    // Remote VMs: the metrics sampler only knows local domains (the route
    // answers 501), so do not ask and do not spin on "collecting samples".
    if (!vmId || deleting || remoteLoadUnsupported(vm, 'metrics')) return;
    try {
      const m = await api.getVMMetrics(vmId);
      if (destroyed) return;
      metrics = m;
    } catch (e) {
      if (destroyed) return;
      metrics = null;
      if (isRemoteUnsupported(e)) metricsUnsupported = true;
    }
  }

  // Registry nodes (admin) and Incus members: only what the banner and the
  // move dialog need; failures are not fatal.
  async function loadRemoteContext() {
    if (!auth.isAdmin()) return;
    try {
      const res = await api.listNodes();
      if (destroyed) return;
      clusterNodes = res?.nodes || res || [];
    } catch {
      clusterNodes = [];
    }
    if (destroyed) return;
    if (vm?.hypervisor === 'incus' && !isRemoteVm(vm)) {
      try {
        const c = await api.getIncusClusterMembers();
        incusMembers = c?.members || [];
      } catch {
        incusMembers = [];
      }
    }
  }

  let seenReconnect = events.reconnectVersion;
  $effect(() => {
    const version = events.reconnectVersion;
    if (version !== seenReconnect) {
      seenReconnect = version;
      untrack(() => load(true, true));
    }
  });

  let loadFlight = null;
  let queuedLoad = null;
  function load(silent = false, snapshotOnly = false) {
    if (!vmId || deleting || destroyed) return Promise.resolve();
    if (loadFlight) {
      queuedLoad = {
        silent: (queuedLoad?.silent ?? true) && silent,
        snapshotOnly: (queuedLoad?.snapshotOnly ?? true) && snapshotOnly,
      };
      return loadFlight;
    }
    let options = { silent, snapshotOnly };
    loadFlight = (async () => {
      do {
        queuedLoad = null;
        await loadSnapshot(options);
        options = queuedLoad;
      } while (options && !destroyed && !deleting);
    })().finally(() => (loadFlight = null));
    return loadFlight;
  }

  async function loadSnapshot({ silent, snapshotOnly }) {
    // Only the first time: taking the page down after every action lost the form
    // being filled in and the open terminal.
    if (!silent && !vm) loading = true;
    error = '';
    const autostartBeforeLoad = vm?.autostart;
    try {
      const [vmData, snapData, bootData] = await Promise.all([
        api.getVM(vmId, vmNode, hv),
        api.listSnapshots(vmId, vmNode, vmHvSel).catch(() => []),
        snapshotOnly ? null : api.getBootDevice(vmId).catch(() => ({ boot_device: 'hd' })),
      ]);
      if (destroyed || deleting) return;
      const autostartChanged = autostartSaving || vm?.autostart !== autostartBeforeLoad;
      vm = snapshotOnly && autostartChanged ? { ...vmData, autostart: vm?.autostart } : vmData;
      if (snapshotOnly && vmMeta) {
        vm = {
          ...vm,
          alias: vmMeta.alias || '',
          cover: vmMeta.cover || '',
          groups: vmMeta.groups || [],
        };
      }
      loadError = null;
      snapshots = snapData;
      if (bootData?.boot_device) bootDevice = bootData.boot_device;
      if (!metricsRequested) {
        metricsRequested = true;
        loadMetrics();
      }
      // Background convergence must not replace unsaved boot/firewall/schedule edits.
      if (snapshotOnly) return;
      loadRemoteContext();
      // Class-L reads of a remote VM are skipped (they answer 501).
      if (!zimaOS && !remoteLoadUnsupported(vmData, 'firewall')) {
        api
          .getVMFirewall(vmId)
          .then((fw) => {
            if (destroyed) return;
            fwRules = (fw.rules || []).map((r) => ({ ...r }));
            fwForwards = (fw.forwards || []).map((f) => ({ ...f }));
          })
          .catch((e) => {
            if (!destroyed && isRemoteUnsupported(e)) fwLoad501 = true;
          });
      }
      if (!remoteLoadUnsupported(vmData, 'schedule')) {
        api
          .getVMSchedule(vmId)
          .then((sc) => {
            if (destroyed) return;
            schedStart = sc.start_cron || '';
            schedStop = sc.stop_cron || '';
            schedSnap = sc.snapshot_cron || '';
            schedSnapMax = sc.snapshot_max || 3;
          })
          .catch((e) => {
            if (!destroyed && isRemoteUnsupported(e)) schedLoad501 = true;
          });
      }
      Promise.all([
        api
          .listNetworks(remoteVm ? vmNode : undefined)
          .then((n) => (networks = n))
          .catch(() => {}),
        api
          .listPools(remoteVm ? vmNode : undefined)
          .then((p) => (pools = p))
          .catch(() => {}),
        api
          .listISOs()
          .then((i) => (isos = i))
          .catch(() => {}),
        api
          .me()
          .then((me) => (myAllowedNetworks = me?.allowed_networks || []))
          .catch(() => (myAllowedNetworks = [])),
        // One metadata GET per load: it feeds vmMeta (app info) and keeps
        // alias/cover/groups in sync after detail reloads.
        api
          .getVMMeta(vmId, vmNode, vmHvSel)
          .then((m) => {
            if (destroyed) return;
            vmMeta = m;
            if (vm && m) {
              vm = { ...vm, alias: m.alias || '', cover: m.cover || '', groups: m.groups || [] };
            }
          })
          .catch(() => {}),
      ]);
    } catch (e) {
      if (destroyed || deleting) return;
      if (
        e.status === 403 ||
        (e.message && (e.message.toLowerCase().includes('forbidden') || e.message.includes('403')))
      ) {
        toast.error(t('vmDetail.noAccess'));
        error = '';
        navigate('/vms');
        return;
      }
      error = e.message;
      loadError = e;
    } finally {
      if (!destroyed && !silent) loading = false;
    }
  }

  async function openIdentity() {
    identityTab = 'alias';
    coverFile = null;
    coverPreview = null;
    notesStatus = '';
    notesError = '';
    try {
      const meta = await api.getVMMeta(vmId, vmNode, vmHvSel);
      eAlias = meta.alias || '';
      eNotes = meta.notes || '';
      eNotesOriginal = meta.notes || '';
      eGroupsSet = new Set(meta.groups || []);
    } catch {
      eAlias = vm?.alias || '';
      eNotes = '';
      eNotesOriginal = '';
      eGroupsSet = new Set(vm?.groups || []);
    }
    // Initialize iface edit state for each network interface.
    const edits = {};
    for (const iface of vm.networks || []) {
      edits[iface.mac] = {
        mac: iface.mac,
        network: iface.network,
        vlan: '',
        busy: false,
        error: '',
      };
    }
    ifaceEdits = edits;
    vlanSupportByNetwork = {};
    // Pre-fetch VLAN support for each network this VM uses.
    const uniqueNets = [...new Set((vm.networks || []).map((n) => n.network).filter(Boolean))];
    await Promise.all(
      uniqueNets.map(async (net) => {
        try {
          vlanSupportByNetwork[net] = await api.checkVLANSupport(net);
        } catch (e) {
          vlanSupportByNetwork[net] = { supported: false, reason: e.message };
        }
      })
    );
    // Load available groups (for the alias/cover tab also has a groups list).
    try {
      const grp = await api.listGroups();
      eGroupsList = grp.groups || [];
    } catch {
      eGroupsList = [];
    }
    showIdentity = true;
    if (identityTab === 'cover') loadMediaLibrary();
  }

  async function saveIdentityBasics() {
    // Save alias + notes + groups in a single PUT.
    savingIdentity = true;
    try {
      const groups = Array.from(eGroupsSet);
      await api.updateVMMeta(
        vmId,
        {
          alias: eAlias,
          notes: eNotes,
          groups: groups,
        },
        vmNode,
        vmHvSel
      );
      eNotesOriginal = eNotes;
      vm = { ...vm, alias: eAlias, groups };
      toast.success(t('uiText.identitySaved'));
      // Close on success — leaving the dialog open with no visible
      // change (besides a toast easy to miss) read as "the button
      // doesn't do anything" even though the save worked. On error,
      // stay open so the message and fields remain visible to retry.
      showIdentity = false;
    } catch (e) {
      toast.error(e.message);
    } finally {
      savingIdentity = false;
    }
  }

  async function saveNotesIfChanged() {
    if (eNotes === eNotesOriginal) return;
    const notes = eNotes;
    notesStatus = 'saving';
    notesError = '';
    try {
      await api.updateVMMeta(vmId, { notes }, vmNode, vmHvSel);
      eNotesOriginal = notes;
      notesStatus = 'saved';
      later(() => {
        if (notesStatus === 'saved') notesStatus = '';
      }, 2000);
    } catch (e) {
      notesStatus = 'error';
      notesError = e.message;
    }
  }

  function onCoverPicked(e) {
    const f = e.target.files?.[0];
    if (!f) return;
    coverFile = f;
    const reader = new FileReader();
    reader.onload = () => (coverPreview = reader.result);
    reader.readAsDataURL(f);
  }

  async function loadMediaLibrary() {
    if (mediaLoading) return;
    mediaLoading = true;
    mediaError = '';
    try {
      const res = await api.listMedia();
      const items = Array.isArray(res) ? res : res?.items || [];
      // Only raster formats make sense as a cover, matching what the
      // upload path accepts.
      mediaItems = items.filter((i) => !/\.(svg|ico)$/i.test(i.id || ''));
    } catch (e) {
      mediaError = e.message;
    } finally {
      mediaLoading = false;
    }
  }

  // Picking an existing image never copies bytes: it stores a reference
  // to the library item, so deleting or reusing it stays coherent.
  async function pickCoverFromLibrary(item) {
    uploadingCover = true;
    try {
      const res = await api.applyMediaUsage({
        media_id: item.id,
        usage: 'vm_cover',
        vm_id: vmId,
      });
      vm = { ...vm, cover: res.url };
      coverFile = null;
      coverPreview = null;
      toast.success(t('vmDetail.coverUpdated'));
    } catch (e) {
      toast.error(e.message);
    } finally {
      uploadingCover = false;
    }
  }

  // Uploading from the cover tab goes through the media library, so the
  // image shows up in Multimedia like any other. The old per-VM upload
  // wrote to a separate directory that nothing else could see.
  async function uploadCover() {
    if (!coverFile) return;
    uploadingCover = true;
    try {
      const item = await api.uploadMedia(coverFile);
      const res = await api.applyMediaUsage({
        media_id: item.id,
        usage: 'vm_cover',
        vm_id: vmId,
      });
      vm = { ...vm, cover: res.url };
      toast.success(t('vmDetail.coverUpdated'));
      coverFile = null;
      coverPreview = null;
      loadMediaLibrary();
    } catch (e) {
      toast.error(e.message);
    } finally {
      uploadingCover = false;
    }
  }

  async function removeCover() {
    try {
      await api.deleteCover(vmId);
      vm = { ...vm, cover: '' };
      toast.success(t('vmDetail.coverRemoved'));
    } catch (e) {
      toast.error(e.message);
    }
  }

  async function saveIface(mac) {
    const cur = ifaceEdits[mac];
    if (!cur) return;
    const newMac = cur.mac.trim();
    if (newMac && newMac !== mac) {
      if (!requireShutoff(t('vmDetail.requireShutoffEditingNic'))) return;
    }
    cur.error = '';
    cur.busy = true;
    ifaceEdits = { ...ifaceEdits };
    const vlanRaw = cur.vlan.trim();
    let vlanTag = null;
    if (vlanRaw !== '') {
      const n = parseInt(vlanRaw, 10);
      if (isNaN(n) || n < 0 || n > 4094) {
        cur.error = t('vmDetail.vlanTagRange');
        cur.busy = false;
        ifaceEdits = { ...ifaceEdits };
        return;
      }
      vlanTag = n;
    }
    const payload = {};
    if (newMac && newMac !== mac) payload.mac = newMac;
    if (cur.network && cur.network !== (vm.networks.find((i) => i.mac === mac)?.network || '')) {
      payload.network = cur.network;
    }
    if (vlanTag !== null) payload.vlan_tag = vlanTag;
    if (Object.keys(payload).length === 0) {
      cur.busy = false;
      ifaceEdits = { ...ifaceEdits };
      toast.info(t('vmDetail.nothingToSave'));
      return;
    }
    try {
      await api.updateNetIface(vmId, mac, payload, vmNode, vmHvSel);
      toast.success(t('vmDetail.networkInterfaceUpdated'));
      await load();
      // Re-seed the edit state for the (possibly new) MAC.
      const updatedIface = (vm.networks || []).find(
        (i) => i.mac === newMac || i.mac === cur.network
      );
      if (newMac && newMac !== mac) {
        delete ifaceEdits[mac];
      }
      if (updatedIface) {
        ifaceEdits[updatedIface.mac] = {
          mac: updatedIface.mac,
          network: updatedIface.network,
          vlan: '',
          busy: false,
          error: '',
        };
      }
    } catch (e) {
      // Revert: keep the form value the user typed, but show the error.
      cur.error = e.message;
    } finally {
      cur.busy = false;
      ifaceEdits = { ...ifaceEdits };
    }
  }

  async function toggleLinkState(iface) {
    actionLoading = 'netlink';
    try {
      const nextState = iface.link_state === 'down' ? 'up' : 'down';
      await api.updateNetIface(vmId, iface.mac, { link_state: nextState }, vmNode, vmHvSel);
      toast.success(nextState === 'up' ? t('vms.networkConnected') : t('vms.networkDisconnected'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  function openEdit(tab = 'general') {
    activeSection = 'hardware';
    hardwareTabRef?.openEdit(tab);
  }

  function askConfirm(opts) {
    confirmState = { ...opts, open: true, loading: false };
  }

  // Delete flow: see lib/components/DeleteVmDialog.svelte. VmDetail only
  // owns the trigger flag and the disks it passes in as a prop.
  let showDeleteFlow = $state(false);
  const vmDisks = $derived(vm?.disks?.filter((d) => d.device === 'disk') ?? []);

  let showAppCreds = $state(false);

  // Visible diagnostics: any render/JS error shows as a toast (this is
  // how the "JS: TypeError ..." overlay originated). Keeping it in one
  // effect avoids the never-assigned boundaryMsg/boundaryStack block
  // that used to render a second, dead error panel.
  $effect(() => {
    const onErr = (e) => {
      const msg = (e && (e.message || e.reason)) || t('vms.unknownError');
      console.error('[WebKVM UI]', e);
      try {
        toast.error('JS: ' + msg, { duration: 0 });
      } catch (_e) {
        // ignore toast error
      }
    };
    window.addEventListener('error', onErr);
    window.addEventListener('unhandledrejection', onErr);
    return () => {
      window.removeEventListener('error', onErr);
      window.removeEventListener('unhandledrejection', onErr);
    };
  });
  let appCreds = $state(null);
  // Embedded serial console panel (lazy: WS opens on toggle / ?serial=1).

  // App credentials only exist for VMs deployed from an appliance;
  // vmMeta.app_info is loaded by load().
  const appInfo = $derived.by(() => {
    if (!vmMeta?.app_info) return null;
    try {
      return JSON.parse(vmMeta.app_info);
    } catch {
      return null;
    }
  });

  function showAppCredentials() {
    if (appInfo) {
      appCreds = appInfo;
      showAppCreds = true;
    }
  }

  // It replaces the password of the guest at once, so it asks first.
  function resetPassword() {
    askConfirm({
      title: t('vmDetail.resetPassword'),
      description: t('vmDetail.resetPasswordConfirm', { name: vm.alias || vm.name }),
      confirmLabel: t('vmDetail.resetPassword'),
      variant: 'destructive',
      onConfirm: doResetPassword,
    });
  }

  async function doResetPassword() {
    confirmState.open = false;
    actionLoading = 'resetPassword';
    try {
      const result = await api.resetVMPassword(vm.id);
      resetUsername = result.username || 'admin';
      resetPasswordValue = result.password;
      showPasswordModal = true;
    } catch (e) {
      resetError = e.message;
      showResetError = true;
    } finally {
      actionLoading = '';
    }
  }

  async function doAction(action) {
    if (vmLocked) {
      toast.error(t('haWorkloads.lockedByHa'));
      return;
    }
    if (action === 'forceOffVM') {
      askConfirm({
        title: t('vmDetail.forceOffTitle') + ' · ' + (vm.alias || vm.name),
        description: t('vmDetail.forceOffDesc'),
        confirmLabel: t('vmDetail.forceOff'),
        variant: 'destructive',
        onConfirm: async () => {
          // Unlike every other confirm-dialog action here, this one
          // never toggled confirmState.loading — the Confirm button
          // stayed enabled with no spinner for the whole call (up to
          // 30s for forceRebootVM, which waits for shutoff before
          // restarting), looking exactly like "accepted the click but
          // never closes". doActionRun still closes the dialog itself
          // on success; this only covers the wait and the error case.
          confirmState.loading = true;
          await doActionRun(action);
          confirmState.loading = false;
        },
      });
      return;
    }
    if (action === 'forceRebootVM') {
      askConfirm({
        title: t('vmDetail.forceRebootTitle') + ' · ' + (vm.alias || vm.name),
        description: t('vmDetail.forceRebootDesc'),
        confirmLabel: t('vmDetail.forceReboot'),
        variant: 'destructive',
        onConfirm: async () => {
          confirmState.loading = true;
          await doActionRun(action);
          confirmState.loading = false;
        },
      });
      return;
    }
    if (action === 'deleteVM') {
      showDeleteFlow = true;
      return;
    }
    await doActionRun(action);
  }

  // toggleAutostart flips libvirtd's per-VM autostart flag. It
  // is intentionally separate from doActionRun (which dims the
  // whole Actions card) — the round-trip is fast and the user
  // reported that accidentally toggling autostart was the
  // annoyance that motivated this control, so a quick, narrow
  // visual confirmation is the right feedback.
  //
  // On failure we restore the previous value (the Switch's
  // local `checked` already flipped optimistically via the
  // Switch's onclick handler; we re-set it from the still-
  // unchanged vm.autostart). The toast is sticky so the user
  // doesn't miss the libvirt error.
  async function toggleAutostart(next) {
    if (!vm) return;
    const previous = vm.autostart;
    autostartSaving = true;
    try {
      await api.setVMAutostart(vmId, next, vmNode, vmHvSel);
      // Reflect the new value on the VM object so any other
      // UI reading vm.autostart (e.g. a future list view
      // badge) stays in sync.
      vm = { ...vm, autostart: next };
      toast.success(next ? t('vmDetail.autostartEnabled') : t('vmDetail.autostartDisabled'), {
        duration: 3000,
      });
    } catch (e) {
      // Roll the Switch back to the previous value.
      vm = { ...vm, autostart: previous };
      toast.error(t('vmDetail.setAutostartFailed', { error: e.message }), { duration: 0 });
    } finally {
      autostartSaving = false;
    }
  }

  async function doActionRun(action) {
    if (vmLocked) {
      toast.error(t('haWorkloads.lockedByHa'));
      return;
    }
    actionLoading = action;
    try {
      let result;
      if (action === 'forceRebootVM') {
        await api.forceOffVM(vmId, vmNode, vmHvSel);
        await waitForState('shutoff', 30000);
        await api.startVM(vmId, vmNode, vmHvSel);
      } else {
        result = await api[action](vmId, vmNode, vmHvSel);
      }
      const labels = {
        startVM: t('vmDetail.actionStarted'),
        shutdownVM: t('vmDetail.actionShutDown'),
        rebootVM: t('vmDetail.actionRebooted'),
        forceRebootVM: t('vmDetail.actionForceRebooted'),
        suspendVM: t('vmDetail.actionSuspended'),
        resumeVM: t('vmDetail.actionResumed'),
        forceOffVM: t('vmDetail.actionForceOff'),
      };
      if (action === 'shutdownVM' && result?.confirmed === false) {
        toast.warning(t('vmDetail.vmActionToast', { label: t('vmDetail.actionNotConfirmed') }));
        await load();
        askConfirm({
          title: t('vmDetail.shutdownUnconfirmedTitle') + ' · ' + (vm.alias || vm.name),
          description: t('vmDetail.shutdownUnconfirmedDesc'),
          confirmLabel: t('vmDetail.forceOff'),
          variant: 'destructive',
          onConfirm: async () => {
            confirmState.loading = true;
            await doActionRun('forceOffVM');
            confirmState.loading = false;
          },
        });
        return;
      } else {
        toast.success(
          t('vmDetail.vmActionToast', { label: labels[action] || t('vmDetail.actionUpdated') })
        );
      }
      await load();
    } catch (e) {
      toast.error(e.message, { duration: 0 });
    } finally {
      actionLoading = '';
      confirmState.open = false;
      confirmState.loading = false;
    }
  }

  async function waitForState(targetState, timeoutMs = 30000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const cur = await api.getVM(vmId, vmNode, vmHvSel);
      if (cur.state === targetState) return;
      await new Promise((r) => setTimeout(r, 500));
    }
    throw new Error(t('vmDetail.timeoutState', { state: targetState }));
  }

  // Admin-only "share with all users" flag on a template. Same
  // optimistic pattern as toggleAutostart: the Switch has already
  // flipped locally; on failure we restore vmMeta.shared.
  let shareSaving = $state(false);
  async function toggleShared(next) {
    if (!vmId || !vmMeta?.template) return;
    const previous = !!vmMeta.shared;
    shareSaving = true;
    try {
      const m = await api.updateVMMeta(vmId, { shared: next }, vmNode, vmHvSel);
      vmMeta = m && typeof m === 'object' ? m : { ...vmMeta, shared: next };
      toast.success(next ? t('vmDetail.shareTemplateOn') : t('vmDetail.shareTemplateOff'), {
        duration: 3000,
      });
    } catch (e) {
      vmMeta = { ...vmMeta, shared: previous };
      toast.error(t('vmDetail.shareTemplateFailed', { error: e.message }), { duration: 0 });
    } finally {
      shareSaving = false;
    }
  }

  // Deletion protection and expiry live in the same metadata record.
  let lifecycleSaving = $state(false);
  async function saveLifecycle(patch, doneMsg) {
    if (!vmId || lifecycleSaving) return;
    lifecycleSaving = true;
    try {
      const m = await api.updateVMMeta(vmId, patch, vmNode, vmHvSel);
      vmMeta = m && typeof m === 'object' ? m : { ...vmMeta, ...patch };
      toast.success(doneMsg);
    } catch (e) {
      vmMeta = { ...vmMeta }; // puts the switch back where it was
      toast.error(e.message);
    } finally {
      lifecycleSaving = false;
    }
  }
  const toggleProtected = (next) =>
    saveLifecycle(
      { protected: next },
      next ? t('vmDetail.protectedOn') : t('vmDetail.protectedOff')
    );
  const saveExpiry = (at) =>
    saveLifecycle({ expires_at: at }, at ? t('vmDetail.expirySaved') : t('vmDetail.expiryRemoved'));
  const vmExpiry = $derived(expiryState(vmMeta?.expires_at || 0));

  async function toggleTemplate() {
    if (!vmId || vm.state !== 'shutoff') return;
    actionLoading = 'template';
    try {
      if (vmMeta?.template) {
        await api.unsetVMTemplate(vmId, vmNode, vmHvSel);
        toast.success(t('vmDetail.unsetTemplateDone'));
      } else {
        await api.makeVMTemplate(vmId, vmNode, vmHvSel);
        toast.success(t('vmDetail.makeTemplateDone'));
      }
      const m = await api.getVMMeta(vmId, vmNode, vmHvSel);
      vmMeta = m;
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  async function saveSchedule() {
    if (!vmId) return;
    schedSaving = true;
    try {
      await api.setVMSchedule(vmId, {
        start_cron: schedStart.trim(),
        stop_cron: schedStop.trim(),
        snapshot_cron: schedSnap.trim(),
        snapshot_max: Math.min(999, Math.max(1, Number(schedSnapMax) || 3)),
      });
      toast.success(t('vmDetail.scheduleSaved'));
    } catch (e) {
      toast.error(e.message);
    } finally {
      schedSaving = false;
    }
  }

  async function createSnapshot() {
    if (!snapName) return;
    actionLoading = 'snapshot';
    try {
      const res = await api.createSnapshot(
        vmId,
        { name: snapName, description: snapDesc, memory: allowMemorySnapshot && snapMemory },
        vmNode,
        vmHvSel
      );
      await api.waitJob(res.job, {
        title: t('taskCenter.creatingSnapshot', { name: `${snapName} (${vm?.name || vmId})` }),
        kind: 'snapshot',
      });
      snapName = '';
      snapDesc = '';
      snapMemory = false;
      toast.success(t('vmDetail.snapshotCreated'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  async function revertSnapshot(sid) {
    const withMemory = snapshots.find((s) => s.id === sid)?.has_memory;
    if (!withMemory && !requireShutoff(t('vmDetail.requireShutoffRevertingSnapshot'))) return;
    askConfirm({
      title: t('vmDetail.revertSnapshotTitle'),
      description: t('vmDetail.revertSnapshotDesc'),
      confirmLabel: t('vmDetail.revert'),
      variant: 'destructive',
      onConfirm: async () => {
        confirmState.loading = true;
        try {
          await api.revertSnapshot(vmId, sid, vmNode, vmHvSel);
          confirmState.open = false;
          toast.success(t('vmDetail.reverted'));
          await load();
        } catch (e) {
          toast.error(e.message);
          confirmState.loading = false;
        }
      },
    });
  }

  function deleteSnapshot(sid) {
    askConfirm({
      title: t('vmDetail.deleteSnapshotTitle'),
      description: t('vmDetail.deleteSnapshotDesc'),
      confirmLabel: t('common.delete'),
      variant: 'destructive',
      onConfirm: async () => {
        confirmState.loading = true;
        try {
          await api.deleteSnapshot(vmId, sid, vmNode, vmHvSel);
          confirmState.open = false;
          toast.success(t('vmDetail.snapshotDeleted'));
          await load();
        } catch (e) {
          toast.error(e.message);
          confirmState.loading = false;
        }
      },
    });
  }

  async function loadDiskVolumesForPool() {
    try {
      aDiskVolumes = (await api.listVolumes(aDiskPool)) || [];
    } catch (_e) {
      aDiskVolumes = [];
    }
  }

  async function loadHostZVols() {
    if (!auth.isAdmin() || isContainerVm) return;
    aDiskZVolsLoading = true;
    try {
      aDiskZVols = (await api.listHostZVols()) || [];
    } catch (_e) {
      aDiskZVols = [];
    } finally {
      aDiskZVolsLoading = false;
    }
  }

  async function probeZVolDisk() {
    aDiskProbe = null;
    aDiskForce = false;
    const name = aDiskZVol?.trim();
    if (!name) return;
    const devPath = name.startsWith('/dev/zvol/') ? name : `/dev/zvol/${name}`;
    aDiskProbing = true;
    try {
      aDiskProbe = await api.probeDisk(devPath, false);
    } catch (_e) {
      aDiskProbe = null;
    } finally {
      aDiskProbing = false;
    }
  }

  // Inspect the selected existing disk so we can warn if it already has
  // data before it is attached. Basic probe (qemu-img) is fast and
  // always available; never blocks the dialog on failure.
  async function probeExistingDisk() {
    aDiskProbe = null;
    aDiskForce = false;
    const path = aDiskExistingVol;
    if (!path) return;
    aDiskProbing = true;
    try {
      aDiskProbe = await api.probeDisk(path, false);
    } catch (_e) {
      aDiskProbe = null;
    } finally {
      aDiskProbing = false;
    }
  }

  async function addDisk() {
    actionLoading = 'adddisk';
    try {
      let data;
      if (isContainerVm) {
        data = { device: 'disk', source: mountSource.trim(), path: mountPath.trim(), shift: true };
      } else {
        data = {
          device: aDiskDevice === 'existing' || aDiskDevice === 'zvol' ? 'disk' : aDiskDevice,
          bus: aDiskBus,
        };
        if (aDiskDevice === 'cdrom') {
          data.source = aDiskISO;
        } else if (aDiskDevice === 'zvol') {
          const zvolName = aDiskZVol?.trim();
          if (!zvolName) {
            toast.error(t('vmDetail.zvolSelectPlaceholder'));
            actionLoading = '';
            return;
          }
          data.zvol = zvolName;
          data.format = 'raw';
          if (aDiskProbe?.has_data && !aDiskForce) {
            toast.warning(t('vmDetail.diskHasDataWarning'));
            aDiskProbing = false;
            actionLoading = '';
            return;
          }
          data.force = aDiskForce;
        } else if (aDiskDevice === 'existing') {
          const vol = aDiskVolumes.find((v) => v.path === aDiskExistingVol);
          data.source = aDiskExistingVol;
          data.format = vol?.format || 'qcow2';
          // If the disk holds data and the operator has not confirmed,
          // surface the same guard the backend enforces instead of a raw
          // 409 round-trip.
          if (aDiskProbe?.has_data && !aDiskForce) {
            toast.warning(t('vmDetail.diskHasDataWarning'));
            aDiskProbing = false;
            actionLoading = '';
            return;
          }
          data.force = aDiskForce;
        } else {
          data.format = aDiskFormat;
          data.size_gb = Number(aDiskSize) || 20;
          data.pool = aDiskPool;
        }
        if (aDiskDevice !== 'cdrom') {
          if (aDiskWWN.trim()) data.wwn = aDiskWWN.trim();
          if (aDiskSerial.trim()) data.serial = aDiskSerial.trim();
          if (aDiskAlias.trim()) data.alias = aDiskAlias.trim();
        }
      }
      await api.createDisk(vmId, data);
      showAddDisk = false;
      toast.success(t('vmDetail.diskAdded'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  async function changeISO() {
    if (!cISOTarget) return;
    actionLoading = 'changeiso';
    try {
      await api.updateDiskSource(vmId, cISOTarget, cISOSource);
      showChangeISO = false;
      toast.success(t('vmDetail.isoChanged'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  async function resizeDisk() {
    if (!resizeDiskTarget) return;
    if (resizeDiskSize < resizeDiskCurrent) {
      if (!requireShutoff(t('vmDetail.requireShutoffShrinkingDisk'))) return;
    }
    actionLoading = 'resizedisk';
    try {
      await api.resizeVmDisk(vm.id, resizeDiskTarget, resizeDiskSize, vmNode, vmHvSel);
      showResizeDisk = false;
      toast.success(t('vmDetail.diskResized'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  async function changeDiskBus() {
    if (!changeBusTarget || !changeBusNew) return;
    if (!requireShutoff(t('vmDetail.requireShutoffChangeBus'))) return;
    actionLoading = 'changebus';
    try {
      await api.changeDiskBus(vm.id, changeBusTarget, changeBusNew, vmNode, vmHvSel);
      showChangeBus = false;
      toast.success(t('vmDetail.diskBusChanged'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  // requireShutoff gates disk operations that cannot be applied to a
  // running VM (resize uses qemu-img on a live disk; detach risks the
  // guest still having the device mounted). Returns false and explains
  // why when the VM isn't shut off.
  function requireShutoff(action) {
    if (!vm) return false;
    if (vm.state !== 'shutoff') {
      const msg = t('vmDetail.requireShutoffMsg', {
        action,
        state: vm.state === 'paused' ? t('common.paused') : t('common.running'),
      });
      blockedNotice = msg;
      showBlocked = true;
      toast.warning(msg, { duration: 5000 });
      return false;
    }
    return true;
  }

  // Once the VM is actually shut off, close the pop-up and clear the notice.
  $effect(() => {
    if (vm && vm.state === 'shutoff') {
      blockedNotice = '';
      showBlocked = false;
    }
  });

  function removeDisk(target) {
    askConfirm({
      title: t('vmDetail.removeDiskTitle', { target }),
      description: t('vmDetail.removeDiskDesc'),
      confirmLabel: t('vmDetail.remove'),
      variant: 'destructive',
      onConfirm: async () => {
        confirmState.loading = true;
        try {
          await api.deleteDisk(vmId, target, vmNode, vmHvSel);
          confirmState.open = false;
          toast.success(t('vmDetail.diskRemoved'));
          await load();
        } catch (e) {
          toast.error(detachErrorMessage(e), { duration: 0 });
          confirmState.loading = false;
        }
      },
    });
  }

  function detachErrorMessage(e) {
    if (e?.code === 'cdrom_needs_shutdown') return t('vmDetail.cdromNeedsShutdown');
    return e?.code === 'device_still_attached' ? t('vmDetail.deviceStillAttached') : e.message;
  }

  async function addNet() {
    actionLoading = 'addnet';
    try {
      const useCustom = remoteVm && nicAdvanced && aNetCustomValue !== '';
      if (useCustom && aNetCustomError) {
        toast.error(aNetCustomError);
        return;
      }
      const payload = { network: useCustom ? aNetCustomValue : aNetNetwork, model: aNetModel };
      if (aNetVlanTag && parseInt(aNetVlanTag, 10) > 0) {
        payload.vlan_tag = parseInt(aNetVlanTag, 10);
      }
      await api.createNetIface(vmId, payload);
      showAddNet = false;
      aNetVlanTag = '';
      aNetCustom = '';
      toast.success(t('vmDetail.netAdded'));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  function removeNet(mac) {
    askConfirm({
      title: t('vmDetail.removeNetTitle'),
      description: t('vmDetail.removeNetDesc', { mac }),
      confirmLabel: t('vmDetail.remove'),
      variant: 'destructive',
      onConfirm: async () => {
        confirmState.loading = true;
        try {
          await api.deleteNetIface(vmId, mac, vmNode, vmHvSel);
          confirmState.open = false;
          toast.success(t('vmDetail.netRemoved'));
          await load();
        } catch (e) {
          toast.error(detachErrorMessage(e), { duration: 0 });
          confirmState.loading = false;
        }
      },
    });
  }

  async function cloneVM() {
    if (!cName) return;
    if (!requireShutoff(t('vmDetail.requireShutoffCloning'))) return;
    actionLoading = 'clone';
    try {
      const res = await api.cloneVM(vmId, { name: cName, pool: cPool, linked: cLinked });
      const cloned = await api.waitJob(res.job, {
        title: t('taskCenter.cloningVM', { name: `${vm?.name || vmId} → ${cName}` }),
        kind: 'clone',
      });
      showClone = false;
      toast.success(t('vmDetail.vmCloned', { name: cloned?.name || cName }));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
    }
  }

  // Stage names come from the backend as stable identifiers. Mapping
  // them explicitly (rather than interpolating into t()) keeps every
  // key greppable, so check-i18n can still tell used from orphaned.
  const MOVE_STAGES = {
    move_preparing: 'vmDetail.movePreparing',
    move_copying: 'vmDetail.moveCopying',
    move_cleanup: 'vmDetail.moveCleanup',
    move_done: 'vmDetail.moveDone',
  };
  function moveStageLabel(stage) {
    const key = MOVE_STAGES[stage];
    return key ? t(key) : '';
  }

  // Move this instance's storage to another pool. Cold only: the disk
  // is copied byte-for-byte, which cannot be done safely underneath a
  // running hypervisor process.
  async function moveStorage() {
    if (!movePool) return;
    if (!requireShutoff(t('vmDetail.requireShutoffMoving'))) return;
    actionLoading = 'move';
    moveProgress = { pct: 0, stage: 'move_preparing' };
    try {
      const res = await api.moveVMStorage(vmId, movePool);
      await api.waitJob(res.id, {
        title: t('vms.movingStorage', { name: vm?.name || vmId, pool: movePool }),
        kind: 'storage',
        onPoll: (job) => {
          moveProgress = { pct: job.progress || 0, stage: job.stage || '' };
        },
      });
      showMove = false;
      toast.success(t('vmDetail.storageMoved', { pool: movePool }));
      await load();
    } catch (e) {
      toast.error(e.message);
    } finally {
      actionLoading = '';
      moveProgress = null;
    }
  }

  // Export
  function exportVM() {
    // Containers can export while running (Incus daemon handles it natively).
    // KVM VMs must be shut off.
    if (!isContainerVm && !requireShutoff(t('vmDetail.requireShutoffExporting'))) return;
    // Default target differs by type: containers default to Incus backup,
    // KVM VMs default to VMware OVA.
    exportTarget = isContainerVm ? 'backup' : 'vmware';
    exportProgress = null;
    showExport = true;
  }

  // Download a .rdp / .vv console file with the session cookie
  // (credentials: include — never a token in the URL), then save it as a blob.
  async function downloadConsoleFile(kind) {
    // node/hv: for a VM on another node the launcher must come from THAT node.
    const sel = remoteVm ? [vmNode, hv] : [];
    const url = kind === 'rdp' ? api.getRDPUrl(vmId, ...sel) : api.getSPICEUrl(vmId, ...sel);
    try {
      const blob = await fetchConsoleFile(url);
      saveBlob(blob, kind === 'rdp' ? `${vm.name || vmId}.rdp` : `${vm.name || vmId}.vv`);
    } catch (e) {
      toast.error(consoleFileErrorText(t, e));
    }
  }

  async function startExport() {
    // Containers can export while running; KVM VMs need to be shut off.
    if (!isContainerVm && !requireShutoff(t('vmDetail.requireShutoffExporting'))) {
      return;
    }
    // The export dialog's confirm button keys off actionLoading ===
    // 'export'; without this it was never set, so the button stayed
    // enabled and a double-click fired a second export on top of the
    // first.
    actionLoading = 'export';
    try {
      await performExport();
    } finally {
      actionLoading = '';
    }
  }

  async function performExport() {
    let label;
    if (exportTarget === 'backup') {
      label = isContainerVm
        ? t('vmDetail.exportIncusBackupLabel')
        : t('vmDetail.exportBuildingBackup');
    } else if (exportTarget === 'proxmox') {
      label = t('vmDetail.exportBuildingProxmox');
    } else {
      label = t('vmDetail.exportBuildingOva', { target: exportTarget });
    }
    exportProgress = { received: 0, total: 0, percent: 0, label };
    const taskId = 'export:' + vm.name;
    upsertTask({
      id: taskId,
      kind: 'export',
      title: vm.name,
      pct: 0,
      message: label,
      status: 'running',
    });
    const ac = new AbortController();
    exportAbort = ac;
    try {
      const opts = {
        signal: ac.signal,
        onProgress: (p) => {
          exportProgress = { received: p.received, total: p.total, percent: p.percent, label };
          updateTask(taskId, {
            pct: Math.round(p.percent || 0),
            message: label,
          });
        },
      };
      if (exportTarget === 'backup') {
        opts.format = 'backup';
        opts.compress = true;
      } else if (exportTarget === 'proxmox') {
        opts.format = 'proxmox';
      } else {
        opts.format = 'ova';
        opts.target = exportTarget;
      }
      const result = await api.exportVM(vm.name, opts);
      exportProgress = {
        received: result.size,
        total: result.size,
        percent: 100,
        label: t('vmDetail.exportDone'),
      };
      finishTask(taskId, 'success', t('vmDetail.exportComplete'), 100);
      toast.success(t('vmDetail.exportComplete'));
      later(() => {
        showExport = false;
        exportProgress = null;
        exportAbort = null;
      }, 800);
    } catch (e) {
      if (e.name === 'AbortError') {
        exportProgress = {
          received: 0,
          total: 0,
          percent: 0,
          label: t('vmDetail.exportCancelled'),
        };
        finishTask(taskId, 'error', t('vmDetail.exportCancelled'), 0);
        later(() => {
          showExport = false;
          exportProgress = null;
          exportAbort = null;
        }, 600);
      } else {
        finishTask(taskId, 'error', e.message, exportProgress?.percent || 0);
        toast.error(e.message);
        showExport = false;
        exportProgress = null;
        exportAbort = null;
      }
    }
  }

  function cancelExport() {
    if (exportAbort) exportAbort.abort();
  }

  function onBack() {
    navigate('/vms');
  }

  function bytesToStr(b) {
    if (!b) return '0 B';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    let n = b;
    while (n >= 1024 && i < u.length - 1) {
      n /= 1024;
      i++;
    }
    return n.toFixed(i > 0 ? 1 : 0) + ' ' + u[i];
  }

  // Deep-link from external routes: ?tab=snapshots or ?tab=hardware
  $effect(() => {
    const r = getRoute();
    if (r.query?.tab === 'snapshots') activeSection = 'snaps';
    if (r.query?.tab === 'hardware') activeSection = 'hardware';
  });
</script>

<div class="p-3 sm:p-5 w-full max-w-[1700px] mx-auto">
  <div class="flex flex-wrap items-center justify-between gap-3 mb-6">
    <div class="flex items-center gap-3 flex-wrap min-w-0 flex-1">
      <button
        onclick={onBack}
        class="p-1.5 rounded-md hover:bg-muted text-muted-foreground hover:text-foreground transition-colors shrink-0"
        aria-label={t('common.back')}
      >
        <svg
          class="w-4 h-4"
          fill="none"
          stroke="currentColor"
          stroke-width="2"
          viewBox="0 0 24 24"
          aria-hidden="true"
        >
          <polyline points="15 18 9 12 15 6" />
        </svg>
      </button>
      {#if vm}
        <h1 class="text-xl font-semibold tracking-tight truncate min-w-0">{vm.alias || vm.name}</h1>
        {#if vm.alias && vm.alias !== vm.name}
          <span class="text-xs text-muted-foreground font-mono truncate shrink-0">({vm.name})</span>
        {/if}
        <StatusBadge state={vm.state} size="sm" class="shrink-0" />
        {#if isIncusInstance || isContainerVm}
          {@const member = remoteVm ? null : (nodeLabel ?? vm.node)}
          <span
            class="max-w-[16rem] truncate rounded border border-warning/30 bg-warning/10 px-2 py-0.5 text-xs text-warning"
            title={member ? t('remote.banner.livesMember', { node: member }) : undefined}
          >
            Incus{member ? ' · ' + member : ''}
          </span>
        {/if}
        {#if vm.pacemaker_node}
          <span
            class="inline-flex shrink-0 items-center rounded border border-border px-2 py-0.5 text-[10px] font-mono text-muted-foreground"
            title={t('vms.pacemakerNode', { name: vm.pacemaker_node })}
          >
            {vm.pacemaker_node}
          </span>
        {/if}
        {#if vmLocked}
          <span
            class="inline-flex shrink-0 items-center rounded border border-warning/40 bg-warning-subtle px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-warning"
            title={t('vms.pacemakerManaged')}
          >
            {t('vms.pacemakerBadge')}
          </span>
        {/if}
        <HaToggle {vm} onChanged={() => load(true)} />
        {#if vm.state === 'running' && vmIps(vm).length}
          <span
            class="inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded bg-accent/10 border border-accent/20 text-accent font-mono truncate shrink-0 max-w-[24rem]"
          >
            {vmIps(vm).join(', ')}
          </span>
        {/if}
        {#if vmMeta?.protected}
          <span
            class="inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded bg-muted border border-border text-foreground font-medium shrink-0 whitespace-nowrap"
            title={t('vmDetail.protectedDesc')}
          >
            <Lock class="w-3 h-3" aria-hidden="true" />
            {t('vmDetail.protectedBadge')}
          </span>
        {/if}
        {#if vmExpiry !== 'none'}
          <span
            class="inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded border font-medium shrink-0 whitespace-nowrap {vmExpiry ===
            'expired'
              ? 'bg-destructive/10 border-destructive/30 text-destructive'
              : vmExpiry === 'soon'
                ? 'bg-warning/10 border-warning/30 text-warning'
                : 'bg-muted border-border text-foreground'}"
          >
            {t(vmExpiry === 'expired' ? 'vmDetail.expiredBadge' : 'vmDetail.expiresBadge', {
              date: new Date(vmMeta.expires_at * 1000).toLocaleString(getLocale(), {
                dateStyle: 'medium',
                timeStyle: 'short',
              }),
            })}
          </span>
        {/if}
        {#if vmMeta?.template}
          <span
            class="inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded bg-warning/10 border border-warning/30 text-warning font-medium shrink-0 whitespace-nowrap"
          >
            {t('vmDetail.templateBadge')}
          </span>
          {#if vmMeta?.shared}
            <span
              class="inline-flex items-center gap-1 text-xs px-2 py-0.5 rounded bg-accent/10 border border-accent/20 text-accent font-medium shrink-0 whitespace-nowrap"
              title={t('vmDetail.sharedBadgeTitle')}
            >
              {t('vmDetail.sharedBadge')}
            </span>
          {/if}
        {/if}
      {/if}
    </div>
    {#if vm && auth.canMutate()}
      <!-- Wraps (and may shrink) instead of shrink-0: on a phone the
           share switch + template button overflowed the viewport and
           clipped "Quitar como plantilla". -->
      <div class="flex flex-wrap items-center gap-2 min-w-0 max-w-full">
        {#if auth.isAdmin() && vmMeta?.template && !remoteVm}
          <div class="max-w-xs min-w-0">
            <Switch
              size="sm"
              checked={!!vmMeta?.shared}
              disabled={shareSaving}
              label={t('vmDetail.shareTemplate')}
              description={t('vmDetail.shareTemplateDesc')}
              ariaLabel={t('vmDetail.shareTemplate')}
              onchange={toggleShared}
            />
          </div>
        {/if}
        {#if !remoteVm}
          <Button
            size="sm"
            variant="outline"
            onclick={toggleTemplate}
            disabled={vm.state !== 'shutoff' || actionLoading === 'template'}
          >
            {vmMeta?.template ? t('vmDetail.unsetTemplate') : t('vmDetail.makeTemplate')}
          </Button>
        {/if}
      </div>
    {/if}
  </div>

  {#if !vm && loadError?.status === 404}
    <EmptyState icon="computer" title={t('uiText.vmGone')} description={t('uiText.vmGoneDesc')}>
      {#snippet action()}
        <Button variant="outline" onclick={() => navigate('/vms')}>
          {t('uiText.backToVms')}
        </Button>
      {/snippet}
    </EmptyState>
  {:else if error && !error.toLowerCase().includes('forbidden')}
    <Alert variant="error">
      {error}
      {#if !vm && needsClusterAccess(loadError?.code)}
        <Button
          size="sm"
          variant="outline"
          class="mt-2 block"
          data-testid="load-error-access"
          onclick={() => navigate('/nodes', { query: { focus: 'access' } })}
        >
          {t('remote.banner.access')}
        </Button>
      {/if}
    </Alert>
  {/if}

  {#if vm && (remoteVm || (isIncusInstance && loadError))}
    <RemoteNodeBanner
      {vm}
      node={registryNode}
      nodeLabel={remoteVm ? vm.node : nodeLabel}
      error={loadError}
    />
  {/if}
  {#if remoteVm && vmMeta?.template}
    <Alert variant="info">{t('vmDetail.remoteTemplateLocalOnly')}</Alert>
  {/if}

  {#if loading}
    <VmDetailSkeleton />
  {:else if vm}
    <!-- minmax(0,1fr) + min-w-0: a plain `1fr` track has an auto minimum,
         so the tab row's min-content (~930px with all KVM tabs) widened
         the page past the viewport and clipped the sidebar actions. The
         tab strip scrolls horizontally instead (Tabs has overflow-x-auto). -->
    <div class="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_280px] gap-5">
      <!-- Main column -->
      <div class="space-y-5 min-w-0">
        <!-- Overview -->
        <Tabs tabs={sectionTabs} bind:active={activeSection} class="mb-1" />

        <!-- Each panel stays mounted (CSS-hidden, not {#if}-removed) so
             switching tabs never tears down the serial WebSocket or a
             VNC connection living inside one of these cards. -->
        <div
          id="tab-panel-overview"
          role="tabpanel"
          aria-labelledby="tab-overview"
          class="space-y-5 {activeSection === 'overview' ? '' : 'hidden'}"
        >
          <VmOverviewCard
            {vm}
            {vmId}
            {isContainerVm}
            bind:bootDevice
            ramPct={ramPoints.at(-1)?.v ?? null}
            openEditTab={(tab) => {
              activeSection = 'hardware';
              hardwareTabRef?.openEditTab(tab);
            }}
            {load}
          />
          <VmMetricsTab
            {vm}
            unsupported={remoteVm || metricsUnsupported}
            node={registryNode}
            {metrics}
            {cpuPoints}
            {ramPoints}
            {diskRPoints}
            {diskWPoints}
            {netRxPoints}
            {netTxPoints}
          />
          {#if !zimaOS}<VmFirewallTab
              {vmId}
              bind:fwRules
              bind:fwForwards
              unsupported={fwUnsupported}
              node={registryNode}
              nodeName={vm?.node}
            />{/if}
          <VmScheduleTab
            {vmId}
            unsupported={schedUnsupported}
            node={registryNode}
            nodeName={vm?.node}
            bind:schedStart
            bind:schedStop
            bind:schedSnap
            bind:schedSnapMax
            bind:schedSaving
            {saveSchedule}
            expiresAt={vmMeta?.expires_at || 0}
            expirySaving={lifecycleSaving}
            expiryLocked={vmLocked}
            {saveExpiry}
          />
        </div>
        {#if !isContainerVm}
          <div
            id="tab-panel-console"
            role="tabpanel"
            aria-labelledby="tab-console"
            class="space-y-4 {activeSection === 'console' ? '' : 'hidden'}"
          >
            <VmConsoleTab
              {vmId}
              {vm}
              {isContainerVm}
              node={remoteVm ? vmNode : ''}
              {hv}
              onStart={() => doActionRun('startVM')}
            />
          </div>
        {/if}
        <div
          id="tab-panel-terminal"
          role="tabpanel"
          aria-labelledby="tab-terminal"
          class="space-y-5 {activeSection === 'terminal' ? '' : 'hidden'}"
        >
          <div id="vm-serial-block">
            <BlockCard
              bid="serial"
              title={isContainerVm ? 'Terminal Shell (xterm)' : t('vmDetail.serialConsoleTitle')}
            >
              {#if serialWanted}
                <TerminalPanel
                  mode="vm"
                  {vmId}
                  running={vm?.state === 'running'}
                  node={remoteVm ? vmNode : ''}
                  hv={vmHvSel}
                />
              {:else}
                <p class="text-sm text-muted-foreground" data-testid="serial-vm-off">
                  {t('vmDetail.serialStartHint')}
                </p>
              {/if}
            </BlockCard>
          </div>
        </div>
        <div
          id="tab-panel-hardware"
          role="tabpanel"
          aria-labelledby="tab-hardware"
          class={activeSection === 'hardware' ? '' : 'hidden'}
        >
          <VmHardwareTab
            bind:this={hardwareTabRef}
            {vm}
            {vmId}
            {isContainerVm}
            {vmNetworks}
            groupsList={eGroupsList}
            {load}
          />
        </div>
        {#if !isContainerVm}
          <div
            id="tab-panel-cloudinit"
            role="tabpanel"
            aria-labelledby="tab-cloudinit"
            class={activeSection === 'cloudinit' ? '' : 'hidden'}
          >
            {#if tabBlocked('cloudinit')}
              <RemoteUnsupportedNotice node={registryNode} nodeName={vm?.node} />
            {:else}
              <VmCloudInitTab {vmId} {vm} {isContainerVm} />
            {/if}
          </div>
        {/if}
        <div
          id="tab-panel-disks"
          role="tabpanel"
          aria-labelledby="tab-disks"
          class={activeSection === 'disks' ? '' : 'hidden'}
        >
          <VmDisksCard
            {vm}
            {pools}
            {isContainerVm}
            {requireShutoff}
            {removeDisk}
            onAddDisk={() => {
              aDiskDevice = 'disk';
              mountSource = '';
              mountPath = '';
              aDiskBus = 'virtio';
              aDiskSize = 10;
              aDiskPool =
                vmDiskPools(pools)[0]?.name || (isContainerVm ? 'default' : 'webkvm-disks');
              aDiskExistingVol = '';
              aDiskVolumes = [];
              aDiskWWN = '';
              aDiskSerial = '';
              aDiskAlias = '';
              showAddDisk = true;
            }}
            onChangeIso={(disk) => {
              cISOTarget = disk.target;
              cISOSource = disk.source || '';
              showChangeISO = true;
            }}
            onResizeDisk={(disk) => {
              resizeDiskTarget = disk.target;
              resizeDiskSize = disk.size_gb || 10;
              resizeDiskCurrent = disk.size_gb || 0;
              showResizeDisk = true;
            }}
            onChangeBus={(disk) => {
              changeBusTarget = disk.target;
              changeBusCurrent = disk.bus || '';
              changeBusNew = disk.bus || 'virtio';
              showChangeBus = true;
            }}
          />
          {#if auth.isAdmin() && !isContainerVm}
            <VmSharedFoldersCard {vm} {vmId} {isContainerVm} {load} />
          {/if}
        </div>
        <div
          id="tab-panel-net"
          role="tabpanel"
          aria-labelledby="tab-net"
          class={activeSection === 'net' ? '' : 'hidden'}
        >
          <VmNetCard
            {vm}
            {networks}
            {vmNetworks}
            {isContainerVm}
            {actionLoading}
            {toggleLinkState}
            {removeNet}
            bind:aNetNetwork
            bind:aNetModel
            bind:showAddNet
          />
          {#if auth.isAdmin() && !remoteVm}
            <VmUsbCard {vm} {vmId} {load} />
            {#if !isContainerVm}<VmPciCard {vm} {vmId} {load} />{/if}
          {/if}
        </div>
        {#if !isContainerVm}
          <div
            id="tab-panel-guest"
            role="tabpanel"
            aria-labelledby="tab-guest"
            class={activeSection === 'guest' ? '' : 'hidden'}
          >
            <VmGuestTab
              active={activeSection === 'guest'}
              {vmId}
              {vm}
              node={registryNode}
              infoUnsupported={remoteLoadUnsupported(vm, 'guest-info')}
            />
          </div>
        {/if}
        <div
          id="tab-panel-snaps"
          role="tabpanel"
          aria-labelledby="tab-snaps"
          class={activeSection === 'snaps' ? '' : 'hidden'}
        >
          <VmSnapshotsTab
            allowMemory={allowMemorySnapshot}
            {vmId}
            {snapshots}
            vmState={vm?.state || ''}
            bind:snapName
            bind:snapDesc
            bind:snapMemory
            {actionLoading}
            {createSnapshot}
            {revertSnapshot}
            {deleteSnapshot}
            bind:schedSnap
            bind:schedSnapMax
            {schedSaving}
            {saveSchedule}
            scheduleUnsupported={schedUnsupported}
            node={registryNode}
            nodeName={vm?.node}
          />
        </div>
        <div
          id="tab-panel-history"
          role="tabpanel"
          aria-labelledby="tab-history"
          class={activeSection === 'history' ? '' : 'hidden'}
        >
          {#if tabBlocked('history')}
            <RemoteUnsupportedNotice node={registryNode} nodeName={vm?.node} />
          {:else}
            <VmHistoryTab {vmId} vmName={vm?.name} />
          {/if}
        </div>
        <div
          id="tab-panel-alerts"
          role="tabpanel"
          aria-labelledby="tab-alerts"
          class={activeSection === 'alerts' ? '' : 'hidden'}
        >
          {#if tabBlocked('alerts')}
            <RemoteUnsupportedNotice node={registryNode} nodeName={vm?.node} />
          {:else}
            <VmAlertsTab {vmId} />
          {/if}
        </div>
      </div>

      <!-- Sidebar -->
      <div class="space-y-4">
        {#if auth.canMutate()}
          <Card class="p-4">
            <h2 class="text-xs font-semibold uppercase tracking-wider text-muted-foreground mb-3">
              {t('vmDetail.power')}
            </h2>
            <div class="space-y-2">
              {#key vm.state}
                <div transition:fade={{ duration: motionDuration(150) }}>
                  {#if vm.state === 'shutoff' && vmMeta?.template}
                    <p class="text-xs text-muted-foreground text-center py-2">
                      {t('vmDetail.templateStartBlocked')}
                    </p>
                  {:else if vm.state === 'shutoff'}
                    <Button
                      onclick={() => doAction('startVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'startVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'startVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<Play class="w-4 h-4 mr-1.5" />{t('vmDetail.start')}{/if}
                    </Button>
                  {:else if vm.state === 'running'}
                    <Button
                      variant="outline"
                      onclick={() => doAction('shutdownVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'shutdownVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'shutdownVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<PowerOff class="w-4 h-4 mr-1.5" />{t('vmDetail.shutdown')}{/if}
                    </Button>
                    <Button
                      variant="destructive"
                      onclick={() => doAction('forceOffVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'forceOffVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'forceOffVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<PowerIcon class="w-4 h-4 mr-1.5" />{t('vmDetail.forceOff')}{/if}
                    </Button>
                    <Button
                      variant="destructive"
                      onclick={() => doAction('forceRebootVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'forceRebootVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'forceRebootVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<RotateCw class="w-4 h-4 mr-1.5" />{t('vmDetail.forceReboot')}{/if}
                    </Button>
                    <Button
                      variant="outline"
                      onclick={() => doAction('suspendVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'suspendVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'suspendVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<Pause class="w-4 h-4 mr-1.5" />{t('vmDetail.suspend')}{/if}
                    </Button>
                  {:else if vm.state === 'paused'}
                    <Button
                      onclick={() => doAction('resumeVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'resumeVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'resumeVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<PlayCircle class="w-4 h-4 mr-1.5" />{t('vmDetail.resume')}{/if}
                    </Button>
                    <Button
                      variant="destructive"
                      onclick={() => doAction('forceOffVM')}
                      disabled={busy || vmLocked}
                      class="w-full {actionLoading === 'forceOffVM' ? 'opacity-100!' : ''}"
                    >
                      {#if actionLoading === 'forceOffVM'}<Spinner
                          size="sm"
                          color="text-white"
                        />{:else}<PowerIcon class="w-4 h-4 mr-1.5" />{t('vmDetail.forceOff')}{/if}
                    </Button>
                  {/if}
                </div>
              {/key}
            </div>
          </Card>
        {/if}

        <Card class="p-4">
          <h2 class="text-xs font-semibold uppercase tracking-wider text-muted-foreground mb-3">
            {t('vmDetail.actions')}
          </h2>
          <div class="space-y-2">
            <!-- 1. Console & Access -->
            {#if isContainerVm}
              <Button onclick={gotoSerial} class="w-full">
                <Terminal class="w-4 h-4 mr-1.5" />
                {t('vmDetail.containerShell')}
              </Button>
            {:else}
              {#if (vm.graphics_type || 'both') === 'both'}
                <div class="grid grid-cols-2 gap-2">
                  <Button onclick={() => (activeSection = 'console')} class="w-full text-xs">
                    <Terminal class="w-3.5 h-3.5 mr-1" />
                    noVNC
                  </Button>
                  <Button
                    variant="secondary"
                    onclick={() => openConsole('spice')}
                    class="w-full text-xs"
                  >
                    <Terminal class="w-3.5 h-3.5 mr-1" />
                    SPICE
                  </Button>
                </div>
              {:else if vm.graphics_type === 'spice'}
                <Button
                  variant="secondary"
                  onclick={() => openConsole('spice')}
                  class="w-full text-xs"
                >
                  <Terminal class="w-3.5 h-3.5 mr-1" />
                  {t('terminal.consoleSpiceBtn')}
                </Button>
              {:else if vm.graphics_type === 'vnc'}
                <Button onclick={() => (activeSection = 'console')} class="w-full text-xs">
                  <Terminal class="w-3.5 h-3.5 mr-1" />
                  {t('terminal.consoleNovncBtn')}
                </Button>
              {/if}
              {#if vm.serial_port !== false}
                <Button variant="outline" onclick={gotoSerial} class="w-full">
                  <Terminal class="w-4 h-4 mr-1.5" />
                  {t('vmDetail.serialConsole')}
                </Button>
              {/if}
              <div class="grid grid-cols-2 gap-2">
                <Button
                  variant="outline"
                  class="w-full justify-center text-xs"
                  onclick={() => downloadConsoleFile('rdp')}
                >
                  RDP
                </Button>
                <Button
                  variant="outline"
                  class="w-full justify-center text-xs"
                  onclick={() => downloadConsoleFile('spice')}
                  disabled={capabilities.loaded &&
                    capabilities.parsed &&
                    !capabilities.spiceSupported}
                  title={capabilities.loaded && capabilities.parsed && !capabilities.spiceSupported
                    ? 'SPICE is not available on this host (QEMU has no spice module)'
                    : ''}
                >
                  SPICE
                </Button>
              </div>
            {/if}

            <!-- 2. Configuration & Lifecycle Management -->
            {#if appInfo || canMoveMember || canMigrateVm || auth.isAdmin() || auth.canMutate()}
              <div class="pt-2.5 mt-2 border-t border-border/70 space-y-2">
                {#if appInfo}
                  <Button variant="outline" onclick={showAppCredentials} class="w-full">
                    <KeyRound class="w-4 h-4 mr-1.5" />
                    {t('vmDetail.appCredentials')}
                  </Button>
                {/if}
                {#if canMoveMember}
                  <Button
                    variant="outline"
                    class="w-full"
                    onclick={() => (showMoveMember = true)}
                    data-testid="move-member-button"
                  >
                    <Icon name="arrowRightLeft" size={16} />
                    {t('remote.move.button')}
                  </Button>
                {/if}
                {#if canMigrateVm}
                  <Button
                    variant="outline"
                    class="w-full"
                    onclick={() => (showMigrateVm = true)}
                    data-testid="migrate-vm-button"
                  >
                    <Icon name="arrowRightLeft" size={16} />
                    {t('remote.migrate.button')}
                  </Button>
                {/if}
                {#if auth.isAdmin()}
                  <Button
                    variant="outline"
                    onclick={resetPassword}
                    disabled={busy || (vm && vm.state !== 'running')}
                    title={vm && vm.state !== 'running' ? t('vmDetail.resetPasswordHint') : ''}
                    class="w-full"
                  >
                    {t('vmDetail.resetPassword')}
                  </Button>
                {/if}
                {#if auth.canMutate()}
                  <div class="grid grid-cols-2 gap-2">
                    <Button
                      variant="outline"
                      onclick={() => {
                        cName = vm.name + '-clone';
                        cLinked = false;
                        cPool =
                          (isContainerVm ? containerPools(pools) : vmDiskPools(pools))[0]?.name ||
                          (isContainerVm ? 'default' : 'webkvm-disks');
                        showClone = true;
                      }}
                      class="w-full text-xs"
                    >
                      <CopyPlus class="w-3.5 h-3.5 mr-1 shrink-0" />
                      <span class="truncate">{t('vmDetail.cloneVM')}</span>
                    </Button>
                    <Button
                      variant="outline"
                      onclick={() => (showBatchClone = true)}
                      class="w-full text-xs"
                    >
                      <CopyPlus class="w-3.5 h-3.5 mr-1 shrink-0" />
                      <span class="truncate">{t('terminal.batchCloneBtn')}</span>
                    </Button>
                  </div>
                  {#if movePoolOptions.length > 0}
                    <Button
                      variant="outline"
                      onclick={() => {
                        movePool = movePoolOptions[0]?.name || '';
                        showMove = true;
                      }}
                      class="w-full"
                    >
                      <Icon name="hard-drive" size={16} class="mr-1.5" />
                      {t('vmDetail.moveStorage')}
                    </Button>
                  {/if}
                  <Button variant="outline" onclick={() => openEdit()} class="w-full">
                    <Pencil class="w-4 h-4 mr-1.5" />
                    {t('vmDetail.editSettings')}
                  </Button>
                  <Button variant="outline" onclick={openIdentity} class="w-full">
                    <Info class="w-4 h-4 mr-1.5" />
                    {t('vmDetail.identityNotes')}
                  </Button>
                  <Button
                    variant="outline"
                    onclick={exportVM}
                    disabled={actionLoading === 'export'}
                    class="w-full"
                  >
                    {#if actionLoading === 'export'}<Spinner size="sm" color="text-white" />{t(
                        'vmDetail.exportingShort'
                      )}{:else}<Download class="w-4 h-4 mr-1.5" />{t('vmDetail.exportBackup')}{/if}
                  </Button>
                {/if}
              </div>
            {/if}
            <!-- Autostart toggle: lives at the bottom of the
						     Actions card so it doesn't compete with the
						     primary action (Open Console). The Switch's
						     `checked` is bound to vm.autostart; onchange
						     fires toggleAutostart() which PATCHes the
						     server and rolls back on failure. -->
            <div class="pt-3 mt-2 border-t border-border">
              <Switch
                checked={!!vm.autostart}
                disabled={autostartSaving}
                onchange={toggleAutostart}
                label={t('vmDetail.autostart')}
                description={autostartSaving
                  ? t('vmDetail.notesSaving')
                  : vm.autostart
                    ? isContainerVm
                      ? t('vmDetail.autostartDescOnCt')
                      : t('vmDetail.autostartDescOn')
                    : isContainerVm
                      ? t('vmDetail.autostartDescOffCt')
                      : t('vmDetail.autostartDescOff')}
              />
            </div>
            {#if auth.canMutate()}
              <div class="pt-3 mt-2 border-t border-border/70 space-y-3">
                <Switch
                  checked={!!vmMeta?.protected}
                  disabled={lifecycleSaving || !vmMeta}
                  onchange={toggleProtected}
                  label={t('vmDetail.protected')}
                  description={t('vmDetail.protectedDesc')}
                />
                <Button
                  variant="destructive"
                  onclick={() => doAction('deleteVM')}
                  disabled={busy || vmLocked || !!vmMeta?.protected}
                  title={vmMeta?.protected ? t('apiErrors.vmProtected') : undefined}
                  class="w-full"
                >
                  <Trash2 class="w-4 h-4 mr-1.5" />
                  {isContainerVm ? t('vmDetail.deleteContainer') : t('vmDetail.deleteVM')}
                </Button>
              </div>
            {/if}
          </div>
        </Card>
      </div>
    </div>
  {/if}
</div>

<PasswordModal
  bind:open={showPasswordModal}
  username={resetUsername}
  password={resetPasswordValue}
  title={t('vmDetail.passwordResetTitle')}
/>

<CredentialsModal bind:open={showAppCreds} info={appCreds} ip={vmIps(vm)[0]} />

<!-- Reset password error: guest agent not available or reset failed -->
<Dialog.Root bind:open={showResetError}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.passwordResetFailedTitle')}</Dialog.Title>
      <Dialog.Description>
        {t('vmDetail.passwordResetFailedDesc')}
      </Dialog.Description>
    </Dialog.Header>
    {#if resetError}
      <p class="text-sm text-muted-foreground break-words">{resetError}</p>
    {/if}
    <p class="text-xs text-muted-foreground mt-2">
      {t('vmDetail.passwordResetGuestAgentHint')}
      <code class="block mt-1 p-2 rounded bg-muted font-mono text-xs"
        >sudo apt install qemu-guest-agent && sudo systemctl enable --now qemu-guest-agent</code
      >
    </p>
    <Dialog.Footer class="gap-2">
      <Button onclick={() => (showResetError = false)}>OK</Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Pop-up: action blocked because the VM isn't shut off -->
<Dialog.Root bind:open={showBlocked}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.requireShutoffTitle')}</Dialog.Title>
      <Dialog.Description>
        {t('vmDetail.blockedDialogDesc')}
      </Dialog.Description>
    </Dialog.Header>
    {#if blockedNotice}
      <p class="text-sm text-muted-foreground">{blockedNotice}</p>
    {/if}
    <Dialog.Footer class="gap-2">
      <Button onclick={() => (showBlocked = false)}>OK</Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Shared confirm dialog (replaces all window.confirm) -->
<ConfirmDialog
  bind:open={confirmState.open}
  title={confirmState.title}
  description={confirmState.description}
  confirmLabel={confirmState.confirmLabel}
  variant={confirmState.variant}
  loading={confirmState.loading}
  onConfirm={confirmState.onConfirm}
/>

<MoveMemberDialog
  bind:open={showMoveMember}
  {vm}
  members={incusMembers}
  {pools}
  onMoved={(target) =>
    navigate(`/vms/${encodeURIComponent(vm.id)}`, { query: { node: target, hv: 'incus' } })}
/>

<MigrateVmDialog
  bind:open={showMigrateVm}
  {vm}
  nodes={clusterNodes}
  {pools}
  onMigrated={(destNode) => {
    const destIsLocal = destNode?.type === 'local' || destNode?.id === 'local';
    navigate(`/vms/${encodeURIComponent(vm.id)}`, {
      query: destIsLocal ? { hv: 'kvm' } : { node: destNode.name, hv: 'kvm' },
    });
  }}
/>

<DeleteVmDialog
  bind:open={showDeleteFlow}
  vmId={vm?.id}
  vmName={vm?.name}
  node={vmNode}
  hv={vmHvSel}
  {vmDisks}
  active={vm?.state === 'running' || vm?.state === 'paused'}
  isContainer={isContainerVm}
  {onDeleteStart}
  {onDeleteFailed}
  onDeleted={onVmDeleted}
/>

<!-- Add Disk Dialog -->
<Dialog.Root bind:open={showAddDisk}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title
        >{isContainerVm
          ? t('vmDetail.mountDirectory')
          : aDiskDevice === 'cdrom'
            ? t('vmDetail.attachIso')
            : aDiskDevice === 'existing'
              ? t('vmDetail.attachExistingDisk')
              : aDiskDevice === 'zvol'
                ? t('vmDetail.attachZVol')
                : t('vmDetail.addDisk')}</Dialog.Title
      >
    </Dialog.Header>
    <div class="space-y-3">
      {#if isContainerVm}
        <label class="block text-sm font-medium" for="mount-source"
          >{t('vmDetail.sharedFolderHostPath')}</label
        >
        <Input id="mount-source" bind:value={mountSource} placeholder="/pool/data" />
        <label class="block text-sm font-medium" for="mount-path"
          >{t('vmDetail.containerPath')}</label
        >
        <Input id="mount-path" bind:value={mountPath} placeholder="/mnt/data" />
        <p class="text-xs text-muted-foreground">{t('vmDetail.mountDirectoryHelp')}</p>
      {:else}<div>
          <label for="adisk-type" class="block text-sm font-medium mb-1.5">{t('common.type')}</label
          >
          <select
            id="adisk-type"
            bind:value={aDiskDevice}
            onchange={() => {
              aDiskBus = aDiskDevice === 'cdrom' ? 'scsi' : 'virtio';
              if (aDiskDevice === 'existing') loadDiskVolumesForPool();
              if (aDiskDevice === 'zvol') loadHostZVols();
            }}
            class="input"
          >
            <option value="disk">{t('vmDetail.diskType')}</option>
            <option value="existing">{t('vmDetail.existingDisk')}</option>
            {#if !zimaOS && auth.isAdmin() && !isContainerVm}
              <option value="zvol">{t('vmDetail.zvolType')}</option>
            {/if}
            <option value="cdrom">{t('vmDetail.cdromIso')}</option>
          </select>
        </div>
        <div>
          <label for="adisk-bus" class="block text-sm font-medium mb-1.5"
            >{t('vmDetail.busLabel')}</label
          >
          <select id="adisk-bus" bind:value={aDiskBus} class="input">
            {#if aDiskDevice === 'cdrom'}
              <option value="scsi">{t('vmDetail.scsiRecommended')}</option>
              <option value="sata">SATA</option>
            {:else}
              <option value="virtio">{t('vmDetail.virtioRecommended')}</option>
              <option value="sata">SATA</option>
              <option value="scsi">SCSI</option>
              <!-- IDE has no controller at all on Q35 (every VM here
                 unless created with the legacy i440fx chipset) —
                 offering it there just guarantees a failed attach. -->
              {#if vm?.chipset === 'i440fx'}
                <option value="ide">IDE</option>
              {/if}
            {/if}
          </select>
        </div>
        {#if aDiskDevice === 'disk' || aDiskDevice === 'existing'}
          <div>
            <label for="adisk-pool" class="block text-sm font-medium mb-1.5"
              >{t('vmDetail.storagePool')}</label
            >
            <select
              id="adisk-pool"
              bind:value={aDiskPool}
              onchange={() => {
                if (aDiskDevice === 'existing') loadDiskVolumesForPool();
              }}
              class="input"
            >
              {#each vmDiskPools(pools) as p (p.name)}<option value={p.name}>{p.name}</option
                >{/each}
            </select>
          </div>
        {/if}
        {#if aDiskDevice === 'disk'}
          <div>
            <label for="adisk-size" class="block text-sm font-medium mb-1.5"
              >{t('vmDetail.sizeGb')}</label
            >
            <Input id="adisk-size" type="number" min="1" bind:value={aDiskSize} class="tnum" />
          </div>
          <div>
            <label for="adisk-fmt" class="block text-sm font-medium mb-1.5"
              >{t('vmDetail.format')}</label
            >
            <select id="adisk-fmt" bind:value={aDiskFormat} class="input">
              <option value="qcow2">qcow2</option>
              <option value="raw">raw</option>
            </select>
          </div>
        {:else if aDiskDevice === 'existing'}
          <div>
            <label for="adisk-existing" class="block text-sm font-medium mb-1.5"
              >{t('vmDetail.existingDisk')}</label
            >
            <select
              id="adisk-existing"
              bind:value={aDiskExistingVol}
              onchange={probeExistingDisk}
              class="input"
            >
              <option value="">{t('vmDetail.empty')}</option>
              {#each aDiskVolumes.filter((v) => !v.is_snapshot) as v (v.id || v.name)}
                <option value={v.path}>{v.name} ({bytesToStr(v.capacity)})</option>
              {/each}
            </select>
          </div>
          {#if aDiskProbing}
            <p class="text-xs text-muted-foreground">{t('vmDetail.diskProbing')}</p>
          {:else if aDiskProbe?.has_data}
            <div class="rounded-lg border border-warning/40 bg-warning/5 p-2.5 space-y-2">
              <p class="text-[11px] text-warning flex items-start gap-1.5">
                <Icon name="alertTriangle" size={12} class="mt-0.5 shrink-0" />
                <span>{t('vmDetail.diskHasDataDetail', { format: aDiskProbe.format })}</span>
              </p>
              <label class="flex items-center gap-2 text-xs cursor-pointer">
                <Checkbox bind:checked={aDiskForce} />
                <span>{t('vmDetail.diskForceAttach')}</span>
              </label>
            </div>
          {/if}
        {:else if aDiskDevice === 'zvol'}
          <div>
            <label for="adisk-zvol" class="block text-sm font-medium mb-1.5"
              >{t('vmDetail.zvolLabel')}</label
            >
            {#if aDiskZVolCustom}
              <div class="space-y-2">
                <Input
                  id="adisk-zvol-input"
                  type="text"
                  placeholder={t('vmDetail.zvolPlaceholder')}
                  bind:value={aDiskZVol}
                  onblur={probeZVolDisk}
                />
                <button
                  type="button"
                  class="text-xs text-accent hover:underline"
                  onclick={() => {
                    aDiskZVolCustom = false;
                    aDiskZVol = '';
                    aDiskProbe = null;
                  }}
                >
                  ← {t('vmDetail.zvolSelectPlaceholder')}
                </button>
              </div>
            {:else}
              <select
                id="adisk-zvol"
                bind:value={aDiskZVol}
                disabled={aDiskZVolsLoading}
                onchange={(e) => {
                  if (e.target.value === '__custom__') {
                    aDiskZVolCustom = true;
                    aDiskZVol = '';
                    aDiskProbe = null;
                  } else {
                    probeZVolDisk();
                  }
                }}
                class="input"
              >
                <option value="">{t('vmDetail.zvolSelectPlaceholder')}</option>
                {#each aDiskZVols as z (z.name)}
                  <option value={z.name} disabled={!!z.used_by && z.used_by.vm_id !== vmId}>
                    {z.name} ({bytesToStr(z.volsize)})
                    {#if z.used_by}
                      - {t('vmDetail.zvolInUseWarning', {
                        vm: z.used_by.vm_name,
                        target: z.used_by.target,
                      })}
                    {/if}
                  </option>
                {/each}
                <option value="__custom__">+ {t('vmDetail.zvolCustomOption')}</option>
              </select>
            {/if}
            <p class="text-[11px] text-muted-foreground mt-1">{t('vmDetail.zvolHint')}</p>
          </div>
          {#if aDiskProbing}
            <p class="text-xs text-muted-foreground">{t('vmDetail.diskProbing')}</p>
          {:else if aDiskProbe?.has_data}
            <div class="rounded-lg border border-warning/40 bg-warning/5 p-2.5 space-y-2">
              <p class="text-[11px] text-warning flex items-start gap-1.5">
                <Icon name="alertTriangle" size={12} class="mt-0.5 shrink-0" />
                <span>{t('vmDetail.diskHasDataDetail', { format: aDiskProbe.format })}</span>
              </p>
              <label class="flex items-center gap-2 text-xs cursor-pointer">
                <Checkbox bind:checked={aDiskForce} />
                <span>{t('vmDetail.diskForceAttach')}</span>
              </label>
            </div>
          {/if}
        {:else}
          <div>
            <label for="adisk-iso" class="block text-sm font-medium mb-1.5"
              >{t('vmDetail.iso')}</label
            >
            <select id="adisk-iso" bind:value={aDiskISO} class="input">
              <option value="">{t('vmDetail.empty')}</option>
              {#each isos as iso (iso.path || iso.name)}<option value={iso.path}>{iso.name}</option
                >{/each}
            </select>
          </div>
        {/if}
        {#if aDiskDevice === 'disk' || aDiskDevice === 'existing' || aDiskDevice === 'zvol'}
          <div class="border-t border-border pt-3 space-y-3">
            <div>
              <label for="adisk-serial" class="block text-xs font-medium mb-1"
                >{t('vmDetail.diskSerialLabel')}</label
              >
              <Input
                id="adisk-serial"
                type="text"
                placeholder={t('vmDetail.diskSerialPlaceholder')}
                bind:value={aDiskSerial}
              />
            </div>
            <div>
              <label for="adisk-wwn" class="block text-xs font-medium mb-1"
                >{t('vmDetail.diskWwnLabel')}</label
              >
              <Input
                id="adisk-wwn"
                type="text"
                placeholder={t('vmDetail.diskWwnPlaceholder')}
                bind:value={aDiskWWN}
              />
            </div>
            <div>
              <label for="adisk-alias" class="block text-xs font-medium mb-1"
                >{t('vmDetail.diskAliasLabel')}</label
              >
              <Input
                id="adisk-alias"
                type="text"
                placeholder={t('vmDetail.diskAliasPlaceholder')}
                bind:value={aDiskAlias}
              />
            </div>
          </div>
        {/if}{/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showAddDisk = false)}
        disabled={actionLoading === 'adddisk'}>{t('common.cancel')}</Button
      >
      <Button
        onclick={addDisk}
        disabled={actionLoading === 'adddisk' ||
          (isContainerVm &&
            (!mountSource.trim().startsWith('/') ||
              !mountPath.trim().startsWith('/') ||
              mountPath.trim() === '/'))}
      >
        {#if actionLoading === 'adddisk'}<Spinner size="sm" color="text-white" />{:else}{t(
            'common.add'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Change ISO Dialog -->
<Dialog.Root bind:open={showChangeISO}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.changeIsoTitle', { target: cISOTarget })}</Dialog.Title>
    </Dialog.Header>
    <div>
      <label for="ciso-src" class="block text-sm font-medium mb-1.5">{t('vmDetail.iso')}</label>
      <select id="ciso-src" bind:value={cISOSource} class="input">
        <option value="">{t('vmDetail.ejectNoIso')}</option>
        {#each isos as iso (iso.path || iso.name)}<option value={iso.path}>{iso.name}</option
          >{/each}
      </select>
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showChangeISO = false)}
        disabled={actionLoading === 'changeiso'}>{t('common.cancel')}</Button
      >
      <Button onclick={changeISO} disabled={actionLoading === 'changeiso'}>
        {#if actionLoading === 'changeiso'}<Spinner size="sm" color="text-white" />{:else}{t(
            'vmDetail.changeIso'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Resize Disk Dialog -->
<Dialog.Root bind:open={showResizeDisk}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.resizeDiskTitle', { target: resizeDiskTarget })}</Dialog.Title>
      <Dialog.Description
        >{t('vmDetail.resizeDiskDesc', { current: resizeDiskCurrent })}</Dialog.Description
      >
      {#if vm && vm.state !== 'shutoff'}
        <p class="text-xs text-muted-foreground mt-1">{t('vmDetail.resizeDiskLiveNotice')}</p>
      {/if}
    </Dialog.Header>
    <div>
      <label for="rdisk-size" class="block text-sm font-medium mb-1.5"
        >{t('vmDetail.newSizeGb')}</label
      >
      <Input
        id="rdisk-size"
        type="number"
        min={resizeDiskCurrent}
        bind:value={resizeDiskSize}
        class="tnum"
      />
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showResizeDisk = false)}
        disabled={actionLoading === 'resizedisk'}>{t('common.cancel')}</Button
      >
      <Button onclick={resizeDisk} disabled={actionLoading === 'resizedisk' || !resizeDiskSize}>
        {#if actionLoading === 'resizedisk'}<Spinner size="sm" color="text-white" />{:else}{t(
            'vmDetail.resize'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Change Disk Bus Dialog -->
<Dialog.Root bind:open={showChangeBus}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.changeBusTitle', { target: changeBusTarget })}</Dialog.Title>
      <Dialog.Description
        >{t('vmDetail.changeBusDesc', { current: changeBusCurrent })}</Dialog.Description
      >
    </Dialog.Header>
    <div>
      <label for="cbus-new" class="block text-sm font-medium mb-1.5">{t('vmDetail.busLabel')}</label
      >
      <select id="cbus-new" bind:value={changeBusNew} class="input">
        <option value="virtio">{t('vmDetail.virtioRecommended')}</option>
        <option value="sata">SATA</option>
        <option value="scsi">SCSI</option>
        <!-- IDE has no controller at all on Q35 (every VM here unless
             created with the legacy i440fx chipset) — offering it
             there just guarantees a failed attach. -->
        {#if vm?.chipset === 'i440fx'}
          <option value="ide">IDE</option>
        {/if}
      </select>
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showChangeBus = false)}
        disabled={actionLoading === 'changebus'}>{t('common.cancel')}</Button
      >
      <Button
        onclick={changeDiskBus}
        disabled={actionLoading === 'changebus' || changeBusNew === changeBusCurrent}
      >
        {#if actionLoading === 'changebus'}<Spinner size="sm" color="text-white" />{:else}{t(
            'vmDetail.changeBus'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Add Net Dialog -->
<Dialog.Root bind:open={showAddNet}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.addNetTitle')}</Dialog.Title>
    </Dialog.Header>
    <div class="space-y-3">
      <div>
        <label for="anet-net" class="block text-sm font-medium mb-1.5"
          >{t('vmDetail.networkLabel')}</label
        >
        <select id="anet-net" bind:value={aNetNetwork} class="input">
          {#each vmNetworks as net (net.name)}<option value={net.name}
              >{networkOptionLabel(t, net)}</option
            >{/each}
        </select>
        {#if remoteVm && vmNetworks.length === 0 && !nicAdvanced}
          <p class="text-xs text-muted-foreground mt-1" data-testid="anet-no-networks">
            {t('vmCreate.remoteNoNetworksEasy')}
          </p>
        {/if}
      </div>
      {#if remoteVm}
        <div class="space-y-2">
          <Button
            variant="outline"
            size="sm"
            class="min-h-11"
            aria-pressed={nicAdvanced}
            data-testid="anet-advanced"
            onclick={() => setNicAdvanced(!nicAdvanced)}
          >
            {t('vmDetail.nicAdvanced')}
          </Button>
          {#if nicAdvanced}
            <label for="anet-bridge" class="block text-sm font-medium"
              >{t('vmCreate.remoteBridgeLabel')}</label
            >
            <Input
              id="anet-bridge"
              data-testid="anet-bridge"
              class="font-mono min-h-11"
              maxlength={15}
              placeholder="vmbr0"
              autocomplete="off"
              spellcheck={false}
              bind:value={aNetCustom}
            />
            <p class="text-xs text-muted-foreground">{t('vmCreate.remoteBridgeHelper')}</p>
            {#if aNetCustomError}
              <p class="text-xs text-destructive" role="alert">{aNetCustomError}</p>
            {/if}
          {/if}
        </div>
      {/if}
      {#if !isContainerVm}
        <div>
          <label for="anet-model" class="block text-sm font-medium mb-1.5"
            >{t('vmDetail.model')}</label
          >
          <select id="anet-model" bind:value={aNetModel} class="input">
            {#each networkModels as m (m)}
              <option value={m.value} disabled={!supports('network', m.value)}>{m.label}</option>
            {/each}
          </select>
        </div>
      {/if}
      <div>
        <label for="anet-vlan" class="block text-sm font-medium mb-1.5"
          >{t('vmDetail.vlanTag')}
          <span class="text-xs text-muted-foreground font-normal">({t('common.optional')})</span
          ></label
        >
        <Input
          id="anet-vlan"
          type="number"
          min="1"
          max="4094"
          bind:value={aNetVlanTag}
          placeholder="e.g. 10, 20"
          class="tnum"
        />
        <p class="text-xs text-muted-foreground mt-1">{t('vmDetail.vlanTagHelper')}</p>
      </div>
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showAddNet = false)}
        disabled={actionLoading === 'addnet'}>{t('common.cancel')}</Button
      >
      <Button onclick={addNet} disabled={actionLoading === 'addnet' || !!aNetCustomError}>
        {#if actionLoading === 'addnet'}<Spinner size="sm" color="text-white" />{:else}{t(
            'common.add'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Clone Dialog -->
<Dialog.Root bind:open={showClone}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.cloneTitle')}</Dialog.Title>
      <Dialog.Description>{t('vmDetail.cloneDesc')}</Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3">
      {#if vm?.state !== 'shutoff'}
        <div
          class="flex items-start gap-2 p-2.5 rounded-lg border border-warning/30 bg-warning-subtle text-warning text-xs"
        >
          <Icon name="alert-triangle" size={14} class="shrink-0 mt-0.5" />
          <span>{t('vmDetail.cloneRequiresShutoff')}</span>
        </div>
      {/if}
      {#if vm?.tpm_enabled}
        <p class="text-sm text-warning">{t('vms.cloneTpmWarning')}</p>
      {/if}
      <div>
        <label for="clone-name" class="block text-sm font-medium mb-1.5"
          >{t('vmDetail.newName')}</label
        >
        <Input id="clone-name" bind:value={cName} type="text" />
      </div>
      <div>
        <label for="clone-pool" class="block text-sm font-medium mb-1.5"
          >{t('vmDetail.storagePool')}</label
        >
        <select id="clone-pool" bind:value={cPool} class="input">
          {#each isContainerVm ? containerPools(pools) : vmDiskPools(pools) as p (p.name)}<option
              value={p.name}>{p.name}</option
            >{/each}
        </select>
      </div>
      {#if !isContainerVm}
        <div class="rounded-lg border border-border p-3 space-y-2">
          <div class="flex items-center justify-between gap-2">
            <span class="text-sm font-medium">{t('vmDetail.linkedClone')}</span>
            <Switch bind:checked={cLinked} ariaLabel={t('vmDetail.linkedClone')} />
          </div>
          <p class="text-xs text-muted-foreground">
            {cLinked ? t('vmDetail.linkedCloneHelperOn') : t('vmDetail.linkedCloneHelperOff')}
          </p>
        </div>
      {/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showClone = false)}
        disabled={actionLoading === 'clone'}>{t('common.cancel')}</Button
      >
      <Button onclick={cloneVM} disabled={actionLoading === 'clone' || !cName}>
        {#if actionLoading === 'clone'}<Spinner size="sm" color="text-white" />{:else}{t(
            'vmDetail.clone'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<BatchCloneModal
  {vmId}
  hasTpm={!!vm?.tpm_enabled}
  open={showBatchClone}
  onClose={() => (showBatchClone = false)}
  onSuccess={() => {
    navigate('/vms');
  }}
/>

<!-- Move storage to another pool. Not a clone: the same instance ends
     up with its disks somewhere else, and the originals are removed
     once the copy is complete and the VM points at it. -->
<Dialog.Root bind:open={showMove}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.moveStorageTitle')}</Dialog.Title>
      <Dialog.Description>{t('vmDetail.moveStorageDesc')}</Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3">
      {#if vm?.state !== 'shutoff'}
        <div
          class="flex items-start gap-2 p-2.5 rounded-lg border border-warning/30 bg-warning-subtle text-warning text-xs"
        >
          <Icon name="alert-triangle" size={14} class="shrink-0 mt-0.5" />
          <span>{t('vmDetail.moveRequiresShutoff')}</span>
        </div>
      {/if}
      {#if currentPool}
        <div class="text-xs text-muted-foreground">
          {t('vmDetail.moveCurrentPool', { pool: currentPool })}
        </div>
      {/if}
      <div>
        <label for="move-pool" class="block text-sm font-medium mb-1.5"
          >{t('vmDetail.moveDestPool')}</label
        >
        <select id="move-pool" bind:value={movePool} class="input" disabled={!!moveProgress}>
          {#each movePoolOptions as p (p.name)}<option value={p.name}>{p.name}</option>{/each}
        </select>
      </div>
      {#if moveProgress}
        <div class="space-y-1.5">
          <div class="flex items-center justify-between text-xs">
            <span class="text-muted-foreground">{moveStageLabel(moveProgress.stage)}</span>
            <span class="tnum">{Math.round(moveProgress.pct)}%</span>
          </div>
          <div class="h-1.5 rounded-full bg-muted overflow-hidden">
            <div
              class="h-full bg-accent transition-[width] duration-300"
              style="width: {Math.max(2, Math.min(100, moveProgress.pct))}%"
            ></div>
          </div>
        </div>
      {:else}
        <p class="text-xs text-muted-foreground">{t('vmDetail.moveStorageHint')}</p>
      {/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showMove = false)}
        disabled={actionLoading === 'move'}>{t('common.cancel')}</Button
      >
      <Button onclick={moveStorage} disabled={actionLoading === 'move' || !movePool}>
        {#if actionLoading === 'move'}<Spinner size="sm" color="text-white" />{:else}{t(
            'vmDetail.moveStorageConfirm'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Export Dialog -->
<Dialog.Root bind:open={showExport}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title
        >{isContainerVm
          ? t('vmDetail.exportContainerTitle')
          : t('vmDetail.exportTitle')}</Dialog.Title
      >
    </Dialog.Header>
    {#if !exportProgress}
      <p class="text-sm text-muted-foreground">
        {isContainerVm ? t('vmDetail.exportContainerDesc') : t('vmDetail.exportDesc')}
      </p>
      <div class="space-y-2 mt-2">
        {#if !isContainerVm}
          <label
            class="flex items-start gap-3 p-3 rounded border border-border cursor-pointer hover:border-border-hover"
          >
            <input type="radio" bind:group={exportTarget} value="vmware" class="mt-1" />
            <div>
              <div class="text-sm font-medium">{t('vmDetail.exportVmware')}</div>
              <div class="text-xs text-muted-foreground">{t('vmDetail.exportVmwareDesc')}</div>
            </div>
          </label>
          <label
            class="flex items-start gap-3 p-3 rounded border border-border cursor-pointer hover:border-border-hover"
          >
            <input type="radio" bind:group={exportTarget} value="libvirt" class="mt-1" />
            <div>
              <div class="text-sm font-medium">{t('vmDetail.exportLibvirt')}</div>
              <div class="text-xs text-muted-foreground">{t('vmDetail.exportLibvirtDesc')}</div>
            </div>
          </label>
          <label
            class="flex items-start gap-3 p-3 rounded border border-border cursor-pointer hover:border-border-hover"
          >
            <input type="radio" bind:group={exportTarget} value="backup" class="mt-1" />
            <div>
              <div class="text-sm font-medium">{t('vmDetail.exportBackupLabel')}</div>
              <div class="text-xs text-muted-foreground">{t('vmDetail.exportBackupDesc')}</div>
            </div>
          </label>
        {:else}
          <label
            class="flex items-start gap-3 p-3 rounded border border-border cursor-pointer hover:border-border-hover"
          >
            <input type="radio" bind:group={exportTarget} value="backup" class="mt-1" />
            <div>
              <div class="text-sm font-medium">{t('vmDetail.exportIncusBackupLabel')}</div>
              <div class="text-xs text-muted-foreground">{t('vmDetail.exportIncusBackupDesc')}</div>
            </div>
          </label>
          <label
            class="flex items-start gap-3 p-3 rounded border border-border cursor-pointer hover:border-border-hover"
          >
            <input type="radio" bind:group={exportTarget} value="proxmox" class="mt-1" />
            <div>
              <div class="text-sm font-medium">{t('vmDetail.exportProxmoxLabel')}</div>
              <div class="text-xs text-muted-foreground">{t('vmDetail.exportProxmoxDesc')}</div>
            </div>
          </label>
        {/if}
      </div>
      <Dialog.Footer class="gap-2">
        <Button variant="outline" onclick={() => (showExport = false)}>{t('common.cancel')}</Button>
        <Button onclick={startExport}>{t('vmDetail.export')}</Button>
      </Dialog.Footer>
    {:else}
      <div class="space-y-2">
        <ProgressBar
          value={exportProgress.total > 0 ? exportProgress.percent : undefined}
          label={exportProgress.label}
          showValue
          size="md"
        />
        <div class="flex justify-between text-xs text-muted-foreground tnum">
          {#if exportProgress.received > 0}
            <span
              >{(exportProgress.received / 1e9).toFixed(2)} GB
              {exportProgress.total > 0
                ? `/ ${(exportProgress.total / 1e9).toFixed(2)} GB`
                : ''}</span
            >
          {:else}
            <span>{t('vmDetail.exportCompressing')}</span>
          {/if}
        </div>
      </div>
      <Dialog.Footer>
        <Button variant="outline" onclick={cancelExport}>{t('common.cancel')}</Button>
      </Dialog.Footer>
    {/if}
  </Dialog.Content>
</Dialog.Root>

<!-- Identity & Notes Dialog -->
<Dialog.Root bind:open={showIdentity}>
  <Dialog.Content class="sm:max-w-2xl max-h-[90vh] overflow-y-auto">
    <Dialog.Header>
      <Dialog.Title>{t('vmDetail.identityTitle')}</Dialog.Title>
      <Dialog.Description>{t('vmDetail.identityDesc')}</Dialog.Description>
    </Dialog.Header>

    <div class="flex gap-1 border-b border-border mb-4 overflow-x-auto">
      {#each [['alias', t('vmDetail.tabAlias')], ['cover', t('vmDetail.tabCover')], ['network', t('vmDetail.tabNetwork')], ['notes', t('vmDetail.tabNotes')], ['groups', t('vmDetail.tabGroups')]] as [k, label], __i (__i)}
        <button
          onclick={() => {
            identityTab = k;
            if (k === 'cover') loadMediaLibrary();
          }}
          class="px-3 py-2 text-sm border-b-2 -mb-px transition-colors whitespace-nowrap {identityTab ===
          k
            ? 'border-accent text-foreground'
            : 'border-transparent text-muted-foreground hover:text-foreground'}">{label}</button
        >
      {/each}
    </div>

    {#if identityTab === 'alias'}
      <div class="space-y-3">
        <div>
          <label for="ident-alias" class="block text-sm font-medium mb-1.5"
            >{t('vmDetail.aliasLabel')}</label
          >
          <Input id="ident-alias" bind:value={eAlias} placeholder={vm?.name} />
          <p class="text-xs text-muted-foreground mt-1">{t('vmDetail.aliasHelper')}</p>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <Button variant="outline" onclick={() => (showIdentity = false)}
            >{t('common.close')}</Button
          >
          <Button onclick={saveIdentityBasics} disabled={savingIdentity}
            >{savingIdentity ? t('vmDetail.notesSaving') : t('common.save')}</Button
          >
        </div>
      </div>
    {:else if identityTab === 'cover'}
      <div class="space-y-3">
        <div
          class="aspect-video w-full border border-border rounded-md bg-muted overflow-hidden flex items-center justify-center"
        >
          {#if coverPreview}
            <img src={coverPreview} alt="cover preview" class="w-full h-full object-cover" />
          {:else if vm?.cover}
            <img src={vm.cover} alt="cover" class="w-full h-full object-cover" />
          {:else}
            <div class="text-center text-muted-foreground p-6">
              <svg
                class="w-10 h-10 mx-auto mb-2 opacity-40"
                fill="none"
                stroke="currentColor"
                stroke-width="1.5"
                viewBox="0 0 24 24"
                aria-hidden="true"
                ><rect x="3" y="3" width="18" height="18" rx="2" /><circle
                  cx="8.5"
                  cy="8.5"
                  r="1.5"
                /><path d="m21 15-5-5L5 21" /></svg
              >
              <p class="text-xs">{t('vmDetail.noCover')}</p>
            </div>
          {/if}
        </div>
        <div class="flex items-center gap-2">
          <label class={cn(buttonVariants({ variant: 'outline' }), 'cursor-pointer')}>
            {coverFile ? t('vmDetail.changeLabel') : t('vmDetail.chooseImage')}
            <input
              type="file"
              accept="image/png,image/jpeg,image/webp"
              class="hidden"
              onchange={onCoverPicked}
            />
          </label>
          {#if coverFile}
            <span class="text-xs text-muted-foreground truncate"
              >{coverFile.name} ({(coverFile.size / 1024).toFixed(0)} KB)</span
            >
            <Button size="sm" onclick={uploadCover} disabled={uploadingCover}
              >{uploadingCover ? t('vmDetail.uploading') : t('vmDetail.upload')}</Button
            >
          {/if}
          {#if vm?.cover}
            <Button size="sm" variant="outline" onclick={removeCover}
              >{t('vmDetail.removeCurrent')}</Button
            >
          {/if}
        </div>
        <p class="text-xs text-muted-foreground">{t('vmDetail.coverHint')}</p>

        <!-- Library picker: the same images available in Multimedia, so a
             cover can be reused without uploading it a second time. -->
        <div class="border-t border-border pt-3 space-y-2">
          <div class="flex items-center justify-between">
            <span class="text-xs font-medium">{t('vmDetail.coverFromLibrary')}</span>
            {#if mediaLoading}
              <span class="text-xs text-muted-foreground">{t('common.loading')}</span>
            {/if}
          </div>
          {#if mediaError}
            <p class="text-xs text-destructive">{mediaError}</p>
          {:else if !mediaLoading && mediaItems.length === 0}
            <p class="text-xs text-muted-foreground">{t('vmDetail.coverLibraryEmpty')}</p>
          {:else}
            <div class="grid grid-cols-2 sm:grid-cols-4 gap-2 max-h-52 overflow-y-auto">
              {#each mediaItems as item (item.id)}
                <button
                  type="button"
                  class={cn(
                    'aspect-video rounded border overflow-hidden bg-muted transition-opacity hover:opacity-80 disabled:opacity-50',
                    vm?.cover === `/api/media/${item.id}/raw`
                      ? 'border-primary ring-1 ring-primary'
                      : 'border-border'
                  )}
                  title={item.name || item.id}
                  disabled={uploadingCover}
                  onclick={() => pickCoverFromLibrary(item)}
                >
                  <img
                    src="/api/media/{item.id}/raw"
                    alt={item.name || item.id}
                    loading="lazy"
                    class="w-full h-full object-cover"
                  />
                </button>
              {/each}
            </div>
          {/if}
        </div>
      </div>
    {:else if identityTab === 'network'}
      <div class="space-y-3">
        {#if vm?.state !== 'shutoff'}
          <div
            class="p-2.5 border border-accent/30 bg-accent/10 rounded-md text-accent text-xs flex items-start gap-2"
          >
            <svg
              class="w-4 h-4 shrink-0 mt-0.5"
              fill="none"
              stroke="currentColor"
              stroke-width="2"
              viewBox="0 0 24 24"
              aria-hidden="true"
              ><path d="M13 16h-1v-4h-1m1-4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z" /></svg
            >
            <span>{t('vmDetail.networkHotChangeHint')}</span>
          </div>
        {/if}
        {#if !vm?.networks || vm.networks.length === 0}
          <p class="text-sm text-muted-foreground">{t('vmDetail.noNetworksToEdit')}</p>
        {:else}
          <div class="space-y-2">
            {#each vm.networks as iface (iface.mac || iface.target || iface.name)}
              {@const edit = ifaceEdits[iface.mac] || {
                mac: iface.mac,
                network: iface.network,
                vlan: '',
                busy: false,
                error: '',
              }}
              {@const support = vlanSupportByNetwork[iface.network]}
              <div class="border border-border rounded-md bg-background p-3 space-y-2">
                <div class="grid grid-cols-1 sm:grid-cols-3 gap-2">
                  <div>
                    <div class="block text-xs font-medium text-muted-foreground mb-1">
                      {t('vmDetail.mac')}
                    </div>
                    <Input
                      bind:value={edit.mac}
                      disabled={vm.state !== 'shutoff'}
                      class="font-mono text-xs"
                    />
                  </div>
                  <div>
                    <div class="block text-xs font-medium text-muted-foreground mb-1">
                      {t('vmDetail.tabNetwork')}
                    </div>
                    <select bind:value={edit.network} class="input !text-xs">
                      {#each vmNetworks as n (n)}
                        <option value={n.name}>{n.name}</option>
                      {/each}
                    </select>
                  </div>
                  <div>
                    <div class="block text-xs font-medium text-muted-foreground mb-1">
                      {t('vmDetail.vlanTag')}
                      <span class="text-muted-foreground font-normal">{t('vmDetail.vlanHint')}</span
                      >
                    </div>
                    <Input
                      bind:value={edit.vlan}
                      disabled={support && !support.supported}
                      placeholder="—"
                      class="tnum text-xs"
                    />
                  </div>
                </div>
                {#if edit.vlan && support && !support.supported}
                  <p class="text-xs text-warning">
                    {t('vmDetail.vlanUnavailable', { reason: support.reason })}
                  </p>
                {/if}
                {#if edit.error}
                  <p class="text-xs text-destructive">{edit.error}</p>
                {/if}
                <div class="flex justify-end">
                  <Button
                    size="xs"
                    onclick={() => saveIface(iface.mac)}
                    disabled={edit.busy || (vm.state !== 'shutoff' && edit.mac !== iface.mac)}
                  >
                    {#if edit.busy}<Spinner size="xs" color="text-white" />{:else}{t(
                        'vmDetail.saveInterface'
                      )}{/if}
                  </Button>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {:else if identityTab === 'notes'}
      <div class="space-y-3">
        <div>
          <label for="ident-notes" class="block text-sm font-medium mb-1.5"
            >{t('vmDetail.notesLabel')}</label
          >
          <textarea
            id="ident-notes"
            bind:value={eNotes}
            rows="8"
            class="input !text-sm font-mono"
            placeholder={t('vmDetail.notesPlaceholder')}
          ></textarea>
          <p role="status" class="text-xs text-muted-foreground mt-1 flex items-center gap-1.5">
            {#if notesStatus === 'saving'}
              <Spinner size="xs" />
              <span>{t('vmDetail.notesSaving')}</span>
            {:else if notesStatus === 'saved' && eNotes === eNotesOriginal}
              <svg
                class="w-3 h-3 text-success"
                fill="none"
                stroke="currentColor"
                stroke-width="2.5"
                viewBox="0 0 24 24"
                aria-hidden="true"><polyline points="20 6 9 17 4 12" /></svg
              >
              <span class="text-success">{t('vmDetail.notesSaved')}</span>
            {:else if notesStatus === 'error'}
              <svg
                class="w-3 h-3 text-destructive"
                fill="none"
                stroke="currentColor"
                stroke-width="2"
                viewBox="0 0 24 24"
                aria-hidden="true"
                ><circle cx="12" cy="12" r="10" /><line x1="12" y1="8" x2="12" y2="12" /><line
                  x1="12"
                  y1="16"
                  x2="12.01"
                  y2="16"
                /></svg
              >
              <span class="text-destructive">{notesError}</span>
            {/if}
          </p>
        </div>
        <div class="flex justify-end pt-2">
          <Button
            onclick={saveNotesIfChanged}
            disabled={eNotes === eNotesOriginal || notesStatus === 'saving'}
          >
            {t('common.save')}
          </Button>
        </div>
      </div>
    {:else if identityTab === 'groups'}
      <div class="space-y-3">
        <div>
          <span class="block text-sm font-medium mb-1.5">{t('vmDetail.groupsLabel')}</span>
          {#if eGroupsList.length === 0}
            <p class="text-sm text-muted-foreground">{t('vmDetail.noGroupsCreateFirst')}</p>
          {:else}
            <!-- Toggle chips only — never free text. A group name can
                 contain spaces (e.g. "APPS WEBS"); typed comma/space-
                 separated text used to split that into unregistered
                 fragments that never matched the real group. -->
            <div class="flex flex-wrap gap-1.5">
              {#each eGroupsList as g (g.name)}
                {@const selected = eGroupsSet.has(g.name)}
                <button
                  type="button"
                  onclick={() => {
                    const next = new Set(eGroupsSet);
                    if (next.has(g.name)) next.delete(g.name);
                    else next.add(g.name);
                    eGroupsSet = next;
                  }}
                  aria-pressed={selected}
                  class="text-xs px-2.5 py-1 rounded-full border transition-colors {selected
                    ? 'border-transparent text-white'
                    : ''}"
                  style={selected
                    ? `background-color: ${g.color}`
                    : `border-color: ${g.color}40; background-color: ${g.color}15; color: ${g.color}`}
                  >{g.name}</button
                >
              {/each}
            </div>
          {/if}
          <p class="text-xs text-muted-foreground mt-1.5">{@html tHtml('vmDetail.groupsHelper')}</p>
        </div>
        <div class="flex justify-end gap-2 pt-2">
          <Button variant="outline" onclick={() => (showIdentity = false)}
            >{t('common.close')}</Button
          >
          <Button onclick={saveIdentityBasics} disabled={savingIdentity}
            >{savingIdentity ? t('vmDetail.notesSaving') : t('common.save')}</Button
          >
        </div>
      </div>
    {/if}
  </Dialog.Content>
</Dialog.Root>
