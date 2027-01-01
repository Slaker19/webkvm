<script>
  import { SvelteSet, SvelteURLSearchParams, SvelteMap } from 'svelte/reactivity';
  import {
    migrationTargets,
    canonicalNodeName,
    vmNodeName,
    mergeSelfVms,
    missingHaWorkloads,
    foldHaMissing,
    withoutSelfDuplicates,
    nodeHealth as registryHealth,
  } from '$lib/utils/nodes.js';
  import {
    nodeIssues,
    nodeHealth,
    vmQuery,
    vmHv,
    isRemoteVm,
    remoteErrorText,
  } from '$lib/utils/remoteRoutes.js';
  import { expiryState } from '$lib/utils/expiry.js';
  import { mergePendingVms } from '$lib/utils/pendingVms.js';
  import { getCloudInitPasswordErrorKey } from '$lib/utils/cloudInitValidation.js';
  import NodeHealthBanner from '$lib/components/NodeHealthBanner.svelte';
  import VmNodeCell from '$lib/components/vm-list/VmNodeCell.svelte';
  import SearchInput from '$lib/components/SearchInput.svelte';
  import PageHeader from '$lib/components/PageHeader.svelte';
  import Alert from '$lib/components/Alert.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import EmptyState from '$lib/components/EmptyState.svelte';
  import ProgressBar from '$lib/components/ProgressBar.svelte';
  import { upsertTask, updateTask, finishTask } from '$lib/stores/tasks.svelte.js';
  import { onMount, onDestroy, untrack } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { events } from '$lib/stores/events.svelte.js';
  import { getRoute, navigate } from '$lib/router.svelte.js';
  import { auth } from '$lib/stores/auth.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { t } from '../lib/i18n.svelte.js';
  import { vmDiskPools, containerPools, deployablePools } from '$lib/purpose.js';
  import { stateDotClass } from '$lib/utils/vmState.js';
  import {
    computeTypeBadgeClass,
    computeTypeLabel,
    isContainer,
    provisionChip,
  } from '$lib/utils/computeType.js';
  import { defaultNetwork, guestNetworks, networkLabel } from '$lib/utils/networkLabel.js';
  import { vmIps } from '$lib/utils/vmIps.js';
  import {
    vmOrder,
    setSortMode,
    togglePin,
    isPinned,
    moveInCustomOrder,
    applySort,
  } from '$lib/stores/vmOrder.svelte.js';

  // Friendly label for a network option {name, bridge} (v1.4 Phase 4.1):
  // "Internal network (vmbr0)" instead of a raw bridge/name.
  function netDisplay(n) {
    if (!n) return '';
    return networkLabel({ name: n.name, bridge: n.bridge });
  }
  import { Button } from '$lib/components/ui/button';
  import { Card } from '$lib/components/ui/card';
  import { Input } from '$lib/components/ui/input';
  import { Label } from '$lib/components/ui/label';
  import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
  import HaToggle from '$lib/components/HaToggle.svelte';
  import HaReleasedList from '$lib/components/HaReleasedList.svelte';
  import { clusterModule, refreshClusterModule } from '$lib/stores/clusterModule.svelte.js';
  import { haWorkloads, refreshHaWorkloads } from '$lib/stores/haWorkloads.svelte.js';
  import { isHaManaged } from '$lib/utils/haWorkloads.js';
  import BulkActionBar from '$lib/components/BulkActionBar.svelte';
  import Gauge from '$lib/components/Gauge.svelte';
  import { gaugeStyle, toggleGaugeStyle } from '$lib/stores/gaugeStyle.svelte.js';
  import Icon from '$lib/components/Icon.svelte';
  import ErrorModal from '$lib/components/ErrorModal.svelte';
  import CredentialsModal from '$lib/components/CredentialsModal.svelte';
  import ManageGroupsDialog from '$lib/components/ManageGroupsDialog.svelte';
  import * as Dialog from '$lib/components/ui/dialog';
  import VmImportModal from '$lib/components/vm-list/VmImportModal.svelte';
  import VmImportLxcModal from '$lib/components/vm-list/VmImportLxcModal.svelte';
  import VmAssignGroupModal from '$lib/components/vm-list/VmAssignGroupModal.svelte';
  import VmInstantiateModal from '$lib/components/vm-list/VmInstantiateModal.svelte';
  import Chart from '$lib/components/Chart.svelte';
  import StatCard from '$lib/components/StatCard.svelte';
  import { importWarning } from '$lib/apiErrors.js';
  import { formatRate, formatResources } from '$lib/utils/format.js';
  import { CATEGORICAL_COLORS } from '$lib/utils/chartColors.js';
  import {
    Plus,
    Download,
    CopyPlus,
    FileUp,
    Shield,
    Home,
    HardDrive,
    Cloud,
    Sparkles,
    AppWindow,
    Pencil,
    Trash2,
    FileCode2,
    Eye,
    EyeOff,
    Cpu,
    Container,
    CloudCog,
    Box,
    SquareTerminal,
    LayoutGrid,
    Rows2,
    List,
    Copy,
    Check,
    Server,
    Play,
    PowerOff,
    RotateCw,
    Pause,
    PlayCircle,
    Zap,
    FolderPlus,
  } from '@lucide/svelte';

  let vms = $state([]);
  let loading = $state(true);
  // First load only: this server's VMs are shown while the federated list
  // (which waits on every remote node) is still on its way.
  let remoteLoading = $state(false);
  let error = $state('');

  // Keep the original grid and table preferences when adding compact cards.
  let viewMode = $state(
    typeof localStorage !== 'undefined'
      ? localStorage.getItem('webkvm.vmlist.view_mode') || 'grid'
      : 'grid'
  );

  function setViewMode(mode) {
    viewMode = mode;
    try {
      localStorage.setItem('webkvm.vmlist.view_mode', mode);
    } catch {
      /* ignore if storage is restricted */
    }
  }

  // 1-click IP copy with instant feedback
  let copiedIp = $state('');
  let copyTimeout = null;

  function copyIp(ip, e) {
    if (e) e.stopPropagation();
    if (!ip) return;
    navigator.clipboard
      .writeText(ip)
      .then(() => {
        copiedIp = ip;
        toast.success(`${t('vms.ipCopied')}: ${ip}`);
        if (copyTimeout) clearTimeout(copyTimeout);
        copyTimeout = setTimeout(() => {
          copiedIp = '';
        }, 1800);
      })
      .catch(() => {
        /* ignore clipboard rejection */
      });
  }

  // Cluster nodes (telemetry & filtering for multi-node clusters)
  let clusterNodes = $state([]);
  // Display name of this host: the registry now names the local node after
  // the hostname, but instances keep "local" as their internal node key.
  const localNodeName = $derived(clusterNodes.find((n) => n.type === 'local')?.name || 'local');
  // A remote registry entry that points back at this server (is_self) is
  // this server: never a second chip, group or target.
  const remoteNodes = $derived(withoutSelfDuplicates(clusterNodes));
  const nodeKey = (v) => vmNodeName(v, clusterNodes, localNodeName);
  const availableNodes = $derived.by(() => {
    const set = new SvelteSet([localNodeName]);
    for (const n of remoteNodes) {
      if (n.type !== 'local' && n.name) set.add(n.name);
    }
    for (const v of vms) set.add(nodeKey(v));
    return Array.from(set);
  });
  const nodeFilterKey = $derived(
    nodeFilter === 'all' ? 'all' : canonicalNodeName(nodeFilter, clusterNodes, localNodeName)
  );
  const nodeDisplay = (name) =>
    name === localNodeName ? `${name} (${t('nodeSelf.thisServer')})` : name;
  const healthText = (h) =>
    h === 'no_access' ? t('nodeSelf.statusNoAccess') : t(`remote.status.${h}`);
  // VMs reported through the self-duplicate entry merge into this server.
  function applySelfMerge() {
    const merged = mergeSelfVms(vms, clusterNodes, localNodeName);
    if (merged.length !== vms.length || merged.some((v, i) => v !== vms[i])) vms = merged;
  }

  // Read initial filter state from URL query.
  const route = $derived(getRoute());
  function readQuery(key) {
    return route.query?.[key] ?? '';
  }
  let search = $state(readQuery('q'));
  let groupFilter = $state(readQuery('group') || 'all');
  let stateFilter = $state(readQuery('state') || 'all');
  let nodeFilter = $state(readQuery('node') || 'all');
  // Unmanaged VMs stay visible by default; the toggle can hide them.
  let showUnmanaged = $state(readQuery('unmanaged') !== '0');
  let groupByNode = $state(readQuery('group_by') !== 'off');
  // Last SSH test per node id (admin only) so the banner can name the exact code.
  let sshAccess = $state({});
  // v1.4 Fase 4: type filter (All · VMs · Containers), PLAN-LXD 5.1.
  let typeFilter = $state(readQuery('type') || 'all');

  function clearFilters() {
    search = '';
    typeFilter = 'all';
    stateFilter = 'all';
    nodeFilter = 'all';
    groupFilter = 'all';
    showUnmanaged = true;
  }

  // Sync filters → URL.
  $effect(() => {
    const q = new SvelteURLSearchParams();
    if (search) q.set('q', search);
    if (groupFilter && groupFilter !== 'all') q.set('group', groupFilter);
    if (stateFilter && stateFilter !== 'all') q.set('state', stateFilter);
    if (nodeFilter && nodeFilter !== 'all') q.set('node', nodeFilter);
    if (!showUnmanaged) q.set('unmanaged', '0');
    if (typeFilter && typeFilter !== 'all') q.set('type', typeFilter);
    if (selectMode) q.set('select', '1');
    const target = '/vms' + (q.toString() ? '?' + q.toString() : '');
    // Only touch the URL while this list is the active route. Without
    // this guard the effect could fire during the route teardown and
    // history.replaceState would rewrite the hash (e.g. #/storage →
    // #/vms) with NO hashchange event, silently desyncing the URL from
    // the router state — the next in-page navigation then renders the
    // wrong page.
    if (
      typeof location !== 'undefined' &&
      getRoute().name === 'vms' &&
      location.hash !== '#' + target
    ) {
      history.replaceState(null, '', '#' + target);
    }
  });

  // Bulk selection (Phase D, reworked in Phase H: grid-only with
  // explicit select-mode toggle). When selectMode is false, clicking
  // a card navigates to the VM; when true, clicking toggles its
  // membership in selectedKeys. The toggle lives in the PageHeader
  // and is the only way to enter select mode (no mouse-only affordance).
  let selectMode = $state(readQuery('select') === '1');
  // eslint-disable-next-line svelte/no-unnecessary-state-wrap -- variable reference is reassigned
  let selectedKeys = $state(new SvelteSet());

  let groups = $state([]);
  const visibleGroups = $derived(
    groups
      .map((g) => ({
        ...g,
        member_count: vms.filter((v) => Array.isArray(v.groups) && v.groups.includes(g.name))
          .length,
      }))
      .filter((g) => g.member_count > 0)
  );
  // Group CRUD dialog itself lives in ManageGroupsDialog.svelte; VmList
  // only keeps `groups` (also used by the filter chips below) and the
  // trigger flag.
  let showManageGroups = $state(false);

  // Shared with Backup's group-colour fallback (see chartColors.js) so a
  // group's swatch and its colour in the backup chart no longer come from
  // two independently-maintained lists.
  const palette = CATEGORICAL_COLORS;

  const totalVcpus = $derived(vms.reduce((acc, v) => acc + (v.vcpus || 0), 0));
  const totalRamGB = $derived((vms.reduce((acc, v) => acc + (v.ram_mb || 0), 0) / 1024).toFixed(1));

  // Confirm dialog state
  let confirmDeleteOpen = $state(false);
  let confirmDeleteVm = $state(null);
  let confirmDeleteLoading = $state(false);

  // Migrate dialog state (cluster: move a VM to another node)
  let migrateOpen = $state(false);
  let migrateVm = $state(null);
  let migrateDest = $state('');
  let migrateLive = $state(true);
  let migrateSharedStorage = $state(false);
  let migrateBusy = $state(false);

  // Bulk confirm dialog
  let confirmBulkOpen = $state(false);
  let confirmBulkAction = $state(''); // 'start' | 'shutdown' | 'forceoff' | 'delete'
  let confirmBulkLoading = $state(false);

  // Group assignment dialog
  let showAssignGroup = $state(false);
  // A VM can belong to more than one group at once, so assignment supports
  // selecting several groups in one go (toggleable chips), not just one.
  let assignGroupNames = $state(new Set());

  // Import modal state
  let showImport = $state(false);
  let importName = $state('');
  let importPool = $state('webkvm-disks');
  // Import LXC modal state
  let showImportLxc = $state(false);
  let importLxcFile = $state(null);
  let importLxcName = $state('');
  let importLxcPool = $state('');
  let importLxcNetwork = $state('');
  let importLxcNetMode = $state('keep');
  let importLxcNetIp = $state('');
  let importLxcNetGw = $state('');
  let importLxcKeepMac = $state(false);
  let importingLxc = $state(false);
  let importErrorLxc = $state('');
  let importProgressLxc = $state(0);
  let importPhaseLxc = $state('');
  let networks = $state([]);
  // Template instantiation dialog.
  let showInstantiate = $state(false);
  let instTemplates = $state([]);
  let instTemplateId = $state('');
  let instName = $state('');
  let instCI = $state(false);
  let instCIUser = $state('');
  let instCIPassword = $state('');
  let instCISudoNoPassword = $state(false);
  let instCIKey = $state('');
  let instCIHostname = $state('');
  let instSaving = $state(false);
  // Full copy by default: a linked clone is faster and thinner but
  // stays bound to the template's disk, which is a trap if the
  // operator later deletes the template. Opt-in, never the default.
  let instLinked = $state(false);
  let instNet = $state('default');
  let instNetOptions = $state([]);
  let instPool = $state('');
  let instPoolOptions = $state([]);
  // Community appliance deploy dialog.
  let showAppliances = $state(false);
  let appliances = $state([]);
  let appNames = $state({}); // applianceId -> custom VM name
  let appCIUsers = $state({}); // applianceId -> cloud-init username
  let appCIPasswords = $state({}); // applianceId -> cloud-init password
  let appCISudoNoPassword = $state({});
  let showAppPass = $state({}); // applianceId -> password visibility
  let appNets = $state({}); // applianceId -> network name
  // V13-DATA-02: per-appliance eligible-pool selection + the loaded list.
  let appPools = $state({}); // applianceId -> pool name
  let deployPools = $state([]);
  let netOptions = $state([]);
  const appNetOptions = (app) => guestNetworks(netOptions, app?.default_type || 'container');
  let showDeployConfirm = $state(false);
  let deployApp = $state(null); // appliance elegido para instalar
  // Guards the deploy submit against double-clicks.
  let deployBusy = $state(false);
  let showAppError = $state(false);
  let appErrorTitle = $state('');
  let appErrorMessage = $state('');
  let showAppCreds = $state(false);
  let appCreds = $state(null);
  let pendingNavId = $state(null);
  let appDeploying = $state(null); // { jobId, name, status, pct, error }
  let appPoller = $state(null);
  // Strict abort: after this many CONSECUTIVE 404s the poller
  // stops — the job vanished from the backend (e.g. purged by the 24h job
  // sweeper). Any non-404 error resets the counter, so a generic network
  // blip can never trip a false positive.
  const MAX_CONSECUTIVE_404 = 10;
  let appPoller404s = 0;

  function stopAppPoller() {
    if (appPoller) clearInterval(appPoller);
    appPoller = null;
    appPoller404s = 0;
  }
  // Admin CRUD for the appliance catalog.
  let showAppEditor = $state(false);
  let appEditorMode = $state('create'); // 'create' | 'edit'
  let appEditId = $state('');
  let appForm = $state({
    id: '',
    name: '',
    description: '',
    category: 'cloud',
    url: '',
    format: 'qcow2',
    compression: 'none',
    vcpus: 2,
    ram_mb: 2048,
    disk_gb: 10,
    cloud_init_supported: true,
    notes: '',
    base_image_id: '',
  });
  let appSaving = $state(false);
  let appEditorError = $state('');
  // Provision script editor state.
  let appScript = $state('');
  let appScriptOrig = $state('');
  let appIsBuiltin = $state(false);
  let appScriptLoading = $state(false);
  // Read-only script viewer (operators).
  let showScriptView = $state(false);
  let viewScriptText = $state('');
  let viewScriptApp = $state(null);

  const APP_SCRIPT_TEMPLATE = `#!/bin/bash
set -e

# Runs as ROOT on the VM's first boot (cloud-init runcmd).
# {{WEBKVM_DB_PASS}} is replaced by WebKVM with a generated DB password
# (also shown in the UI pop-up after deploy).
# Output lands in /var/log/webkvm-provision.log inside the guest.

apt-get update -y
# apt-get install -y your-packages-here
`;

  // Delete confirmation (double confirmation for builtin appliances).
  let showAppDelete = $state(false);
  let appDeleteTarget = $state(null);
  let appDeleteStep = $state(1);
  let appDeleteText = $state('');
  let appDeleteError = $state('');
  let appDeleting = $state(false);
  // Quick-action menu on VM cards.
  let menuFor = $state(null); // vm id with the card menu open
  let quickBusy = $state(''); // action key while an action is running

  function toggleMenu(vmId) {
    menuFor = menuFor === vmId ? null : vmId;
  }

  // Direct per-VM entry point for group assignment — reuses the same
  // group-assign dialog/logic as the multi-select flow, just pre-seeded
  // with a single VM.
  function openAssignGroupForVm(vm) {
    selectedKeys = new Set([vm.id]);
    assignGroupNames = new Set(vm.groups || []);
    showAssignGroup = true;
    menuFor = null;
  }

  async function quickAction(vm, action) {
    const key = `${vm.id}:${action}`;
    // Never fire the same mutation twice (double-click / key
    // repeat). A busy flag is set synchronously before any await.
    if (quickBusy === key) return;
    if (memberOffline(vm)) {
      toast.error(t('remote.list.memberOfflineHint'));
      return;
    }
    quickBusy = key;
    menuFor = null;
    try {
      switch (action) {
        case 'start':
          await api.startVM(vm.id, vm.node, vmHv(vm));
          toast.success(t('vms.startedName', { name: vm.alias || vm.name }));
          break;
        case 'shutdown': {
          const res = await api.shutdownVM(vm.id, vm.node, vmHv(vm));
          if (res?.confirmed === false) {
            toast.warning(t('vms.shutdownNotConfirmed', { name: vm.alias || vm.name }));
          } else {
            toast.success(t('vms.shutdownSent', { name: vm.alias || vm.name }));
          }
          break;
        }
        case 'forceoff':
          await api.forceOffVM(vm.id, vm.node, vmHv(vm));
          toast.success(t('vms.forceoffDone', { name: vm.alias || vm.name }));
          break;
        case 'clone': {
          const cloneTargetName = `${vm.name}-clone`;
          const res = await api.cloneVM(vm.id, { name: cloneTargetName });
          const cloned = await api.waitJob(res.job, {
            title: t('taskCenter.cloningVM', {
              name: `${vm.alias || vm.name} → ${cloneTargetName}`,
            }),
            kind: 'clone',
          });
          const cloneName = cloned?.name || cloneTargetName;
          toast.success(t('vms.cloned', { name: cloneName }));
          if (vm.tpm_enabled) toast.warning(t('vms.cloneTpmWarning'));
          if (cloned?.id) navigate('/vms/' + cloned.id);
          else await loadVMs();
          return;
        }
        case 'template':
          await api.makeVMTemplate(vm.id, vm.node, vmHv(vm));
          toast.success(t('vms.madeTemplate', { name: vm.alias || vm.name }));
          break;
        case 'migrate': {
          const candidates = migrationTargets(clusterNodes, vm, localNodeName).map((n) => n.name);
          if (candidates.length === 0) {
            toast.error(t('vms.noMigrateTarget'));
            return;
          }
          migrateVm = vm;
          migrateDest = candidates[0];
          migrateLive = vm.state !== 'shutoff';
          migrateSharedStorage = false;
          migrateOpen = true;
          return;
        }
        case 'console': {
          // The legacy /console/{id} page does not go through node dispatch:
          // a VM on another node opens its console inside its detail page.
          if (isRemoteVm(vm)) {
            navigate('/vms/' + vm.id, { query: { ...vmQuery(vm), tab: 'console' } });
            return;
          }
          // The VNC console is a separate server-rendered page (not an
          // SPA route) authenticated with a short-lived, VM-scoped
          // ticket — never the session JWT. Mirrors VmDetail.svelte's
          // openConsole().
          const { vnc_ticket } = await api.getVNCTicket(vm.id);
          window.open(
            `/console/${encodeURIComponent(vm.id)}?vt=${encodeURIComponent(vnc_ticket)}`,
            '_blank',
            'noopener,noreferrer'
          );
          return;
        }
        case 'serial':
          // Embedded serial console lives in the VM detail page.
          navigate('/vms/' + vm.id, { query: { serial: '1', ...vmQuery(vm) } });
          return;
      }
      await loadVMs();
    } catch (e) {
      toast.error(e.message);
    } finally {
      quickBusy = '';
    }
  }
  let importFile = $state(null);
  let importing = $state(false);
  let importProgress = $state(0);
  let importPhase = $state('');
  let importError = $state('');
  // One list per import dialog. A single shared `pools` was a mix-up
  // waiting to happen: opening the LXC import filled it with Incus
  // pools, and if the KVM dialog's own fetch then failed it kept
  // offering those container pools for a VM archive.
  let importPools = $state([]);
  let importLxcPools = $state([]);

  // Derived filtered list (search AND group filter AND state filter).
  const filteredVms = $derived.by(() => {
    const q = search.toLowerCase().trim();
    let out = vms;
    if (groupFilter !== 'all') {
      out = out.filter((v) => Array.isArray(v.groups) && v.groups.includes(groupFilter));
    }
    if (stateFilter !== 'all') {
      out = out.filter((v) => v.state === stateFilter);
    }
    if (typeFilter !== 'all') {
      out = out.filter((v) => (typeFilter === 'container' ? isContainer(v) : v.type === 'vm'));
    }
    if (nodeFilter !== 'all') {
      out = out.filter((v) => nodeKey(v) === nodeFilterKey);
    }
    if (!showUnmanaged) {
      out = out.filter((v) => v.managed !== false);
    }
    if (q) {
      out = out.filter(
        (v) =>
          (v.name || '').toLowerCase().includes(q) ||
          (v.alias && v.alias.toLowerCase().includes(q)) ||
          (v.ip && v.ip.includes(q)) ||
          (v.node && v.node.toLowerCase().includes(q)) ||
          vmIps(v).some((ip) => ip.includes(q))
      );
    }
    return out;
  });

  // Selection should clear when the filtered list changes.
  $effect(() => {
    // Re-derive when filtered set changes.
    void filteredVms;
    const valid = new Set(filteredVms.map((v) => v.id));
    let changed = false;
    const next = new SvelteSet();
    for (const k of selectedKeys) {
      if (valid.has(k)) next.add(k);
      else changed = true;
    }
    if (changed) selectedKeys = next;
  });

  // Bulk selection helpers. They operate on the CURRENTLY VISIBLE set
  // (filteredVms), not every VM on the host — "select all" while a
  // group/state filter is active should only pick what the user can
  // actually see, otherwise a bulk delete could hit VMs scrolled out
  // of view by a filter.
  const allVisibleSelected = $derived(
    filteredVms.length > 0 && filteredVms.every((v) => selectedKeys.has(v.id))
  );

  function selectAllVisible() {
    const next = new SvelteSet(selectedKeys);
    for (const v of filteredVms) next.add(v.id);
    selectedKeys = next;
  }

  function invertVisibleSelection() {
    const next = new SvelteSet(selectedKeys);
    for (const v of filteredVms) {
      if (next.has(v.id)) next.delete(v.id);
      else next.add(v.id);
    }
    selectedKeys = next;
  }

  // ---- VM ordering: custom drag & drop, smart sorts, pinning ----
  const lastMetricVal = (series) => (series && series.length ? series[series.length - 1].v : 0);
  const sortedVms = $derived.by(() => {
    const metricsMap = {};
    for (const v of filteredVms) {
      metricsMap[v.id] = {
        cpu: lastMetricVal(metricsByVm[v.id]?.cpu?.points),
        ram: lastMetricVal(metricsByVm[v.id]?.ram?.points),
      };
    }
    const sorted = applySort(filteredVms, metricsMap);
    if (!groupByNode) return sorted;
    // Stable: keep the chosen order inside every node group.
    const order = {};
    let n = 0;
    for (const v of sorted) {
      const k = nodeKey(v);
      if (!(k in order)) order[k] = n++;
    }
    return [...sorted].sort((a, b) => order[nodeKey(a)] - order[nodeKey(b)]);
  });

  const SORT_OPTIONS = [
    { id: 'custom', label: 'sortCustom', icon: 'mousePointer' },
    { id: 'alpha', label: 'sortAlpha', icon: 'chevronDown' },
    { id: 'alpha-desc', label: 'sortAlphaDesc', icon: 'chevronUp' },
    { id: 'state', label: 'sortState', icon: 'activity' },
    { id: 'cpu', label: 'sortCpu', icon: 'cpu' },
    { id: 'ram', label: 'sortRam', icon: 'server' },
  ];
  let showSortMenu = $state(false);

  // Drag & drop state (custom order only)
  let draggedVmId = $state(null);
  let dragOverVmId = $state(null);
  let dragOverAfter = $state(false);

  function onCardDragStart(e, vm) {
    if (vmOrder.sortMode !== 'custom') return;
    draggedVmId = vm.id;
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', vm.id);
  }

  function onCardDragOver(e, vm) {
    if (vmOrder.sortMode !== 'custom' || !draggedVmId || draggedVmId === vm.id) return;
    e.preventDefault();
    const rect = e.currentTarget.getBoundingClientRect();
    dragOverAfter = e.clientX - rect.left > rect.width / 2;
    dragOverVmId = vm.id;
  }

  function onCardDrop(e, vm) {
    if (vmOrder.sortMode !== 'custom' || !draggedVmId) return;
    e.preventDefault();
    if (draggedVmId !== vm.id) {
      moveInCustomOrder(
        filteredVms.map((v) => v.id),
        draggedVmId,
        vm.id,
        dragOverAfter
      );
    }
    draggedVmId = null;
    dragOverVmId = null;
  }

  function onCardDragEnd() {
    draggedVmId = null;
    dragOverVmId = null;
  }

  // HA-managed workloads are driven by Pacemaker: lock the power actions and
  // use the HA controls (Move, Disable) instead of Migrate.
  const haManaged = (vm) => isHaManaged(vm, haWorkloads.workloads);

  onMount(() => {
    if (auth.isAdmin()) {
      refreshClusterModule().then(() => {
        if (clusterModule.enabled) refreshHaWorkloads();
      });
    }
    loadVMs({ localFirst: true });
    loadGroups();
    loadNodes();
    loadSshAccess();
    // Subscribe to VM state events for realtime updates
    const off = events.onVmState((e) => {
      // An in-flight snapshot may predate this event; follow it with a fresh one.
      if (listFlight) loadVMs({ silent: true });
      const idx = vms.findIndex((v) => v.id === e.vm_id);
      if (idx >= 0) {
        const prev = vms[idx];
        if (prev.state !== e.state) {
          vms = vms.map((v) =>
            v.id === e.vm_id ? { ...v, state: e.state, name: e.name || v.name } : v
          );
          if (e.state === 'running') {
            loadSparklines();
            waitForIp(e.vm_id);
          }
        }
      }
    });
    const offRemoved = events.onVmRemoved?.((e) => {
      if (listFlight) loadVMs({ silent: true });
      vms = vms.filter((v) => v.id !== e.vm_id);
    });
    // Subscribe to metrics for live sparkline updates.
    const offMetrics = events.onVmMetrics((e) => {
      metricsByVm = { ...metricsByVm, [e.vm_id]: e.data };
    });
    return () => {
      off();
      offRemoved?.();
      offMetrics();
    };
  });

  // Never leave the appliance-job poller running after this
  // page unmounts — a leaked interval would keep hitting the API (and
  // re-rendering toasts) while the user is elsewhere.
  // Set once the page is left. An in-flight load that answers afterwards
  // must drop its result: writing state and then reading a $derived of a
  // destroyed component is what Svelte reports as `derived_inert`.
  let destroyed = false;
  // The guest gets its address some seconds after it starts, and no event says so.
  const ipTimers = {};
  function waitForIp(id, delays = [4000, 6000, 10000, 20000, 40000]) {
    clearTimeout(ipTimers[id]);
    delete ipTimers[id];
    if (!delays.length) return;
    ipTimers[id] = setTimeout(() => {
      delete ipTimers[id];
      const vm = vms.find((v) => v.id === id);
      if (vm?.state !== 'running' || vmIps(vm).length) return;
      loadVMs({ silent: true });
      waitForIp(id, delays.slice(1));
    }, delays[0]);
  }
  onDestroy(() => {
    destroyed = true;
    for (const timer of Object.values(ipTimers)) clearTimeout(timer);
    stopAppPoller();
  });

  // localFirst (first load): ask for this server's VMs (?scope=local) next
  // to the federated list and render them as soon as they arrive; the full
  // list replaces them when the remote nodes have answered. Reloads after
  // an action keep the full list on screen and ask for the full list only
  // (no flicker of remote VMs). VMs just created from this browser are
  // merged in until a listing includes them (utils/pendingVms.js).
  let seenReconnect = events.reconnectVersion;
  $effect(() => {
    const version = events.reconnectVersion;
    if (version !== seenReconnect) {
      seenReconnect = version;
      untrack(() => loadVMs({ silent: true }));
    }
  });

  let listFlight = null;
  let queuedList = null;
  function loadVMs(options = {}) {
    if (destroyed) return Promise.resolve();
    if (listFlight) {
      queuedList = { silent: (queuedList?.silent ?? true) && !!options.silent };
      return listFlight;
    }
    listFlight = (async () => {
      do {
        queuedList = null;
        await loadVMSnapshot(options);
        options = queuedList;
      } while (options && !destroyed);
    })().finally(() => (listFlight = null));
    return listFlight;
  }

  async function loadVMSnapshot({ localFirst = false, silent = false } = {}) {
    if (!silent) loading = true;
    error = '';
    let fullArrived = false;
    if (localFirst) {
      api
        .listVMs({ scope: 'local' })
        .then((list) => {
          if (destroyed || fullArrived || !Array.isArray(list)) return;
          const merged = mergePendingVms(list);
          // Nothing local yet: keep the spinner rather than an empty list.
          if (merged.length === 0) return;
          vms = merged;
          applySelfMerge();
          loading = false;
          remoteLoading = true;
        })
        .catch(() => {});
    }
    try {
      const list = await api.listVMs();
      fullArrived = true;
      if (destroyed) return;
      vms = mergePendingVms(list);
      applySelfMerge();
      // Fire-and-forget sparkline load; don't block the table render.
      if (!silent) loadSparklines();
    } catch (e) {
      fullArrived = true;
      if (destroyed) return;
      error = e.message;
    } finally {
      if (!destroyed) {
        loading = false;
        remoteLoading = false;
      }
    }
  }

  async function loadSshAccess() {
    if (!auth.isAdmin()) return;
    try {
      const ov = await api.getClusterSSH();
      if (destroyed) return;
      const map = {};
      for (const n of ov?.nodes || []) {
        const code = n.last_test?.ok === false ? n.last_test?.code || '' : '';
        const hk = n.host_key?.state === 'changed' ? 'host_key_changed' : '';
        // pool_error: why the node's connection is failing right now (typed
        // code), so the banner is exact even if no test was ever run.
        const pool = n.pool_error || '';
        if (code || hk || pool) map[n.id] = { code: hk || pool || code };
      }
      sshAccess = map;
    } catch {
      sshAccess = {};
    }
  }

  const memberOffline = (vm) => vm?.member_online === false;
  // Nodes that answer but cannot be logged into over SSH yet: their VMs are
  // missing from the list, so the banner says why (never "offline").
  const healthIssues = $derived([
    ...nodeIssues(vms, remoteNodes, sshAccess),
    ...remoteNodes
      .filter((n) => n.type !== 'local' && registryHealth(n) === 'no_access')
      .map((n) => ({
        id: n.id,
        name: n.name,
        kind: 'no_access',
        stale: false,
        code: sshAccess[n.id]?.code || n.access_code || 'no_key',
        access: true,
      })),
  ]);
  function healthOf(vm) {
    const key = nodeKey(vm);
    const node = isRemoteVm(vm) ? clusterNodes.find((n) => n.id === vm.node_id) : null;
    if (node && registryHealth(node) === 'no_access') return 'no_access';
    return nodeHealth(
      node,
      vms.filter((v) => nodeKey(v) === key)
    );
  }
  // HA workloads (cluster_ha module, admin only) that the VM list does not
  // show, with the reason: unregistered node, no SSH access, offline...
  const haMissingAll = $derived(
    clusterModule.enabled && haWorkloads.loaded && !loading && !error
      ? missingHaWorkloads(haWorkloads.workloads, vms, clusterNodes)
      : []
  );
  // One notice per cause: workloads hidden by a node already in the health
  // banner are named there; the HA notice keeps only the other reasons.
  const haFold = $derived(foldHaMissing(haMissingAll, healthIssues));
  const haMissing = $derived(haFold.rest);
  async function toggleManaged(vm, managed) {
    try {
      await api.setVMManaged(vm.id, vm.node, vmHv(vm), managed);
      vms = vms.map((v) => (v.id === vm.id && v.node === vm.node ? { ...v, managed } : v));
      const name = vm.alias || vm.name;
      toast.success(
        t(managed ? 'remote.list.managedSaved' : 'remote.list.unmanagedSaved', { name })
      );
    } catch (e) {
      toast.error(remoteErrorText(t, e));
    }
  }

  async function loadGroups() {
    try {
      const res = await api.listGroups();
      if (destroyed) return;
      groups = res.groups || [];
    } catch {
      groups = [];
    }
  }

  async function loadNodes() {
    try {
      const res = await api.listNodes();
      if (destroyed) return;
      clusterNodes = res.nodes || res || [];
      applySelfMerge();
    } catch {
      clusterNodes = [];
    }
  }

  // Per-VM metric series for sparklines (Phase 21). Keyed by VM id.
  let metricsByVm = $state({});

  let sparklinesLoading = false;
  async function loadSparklines() {
    if (sparklinesLoading) return;
    sparklinesLoading = true;
    try {
      // Only request for VMs that are running; others stay empty (no chart).
      const running = vms.filter((v) => v.state === 'running');
      const updates = {};
      await Promise.all(
        running.map(async (v) => {
          try {
            const m = await api.getVMMetrics(v.id);
            updates[v.id] = m;
          } catch {
            // Don't fail the whole load on one VM.
          }
        })
      );
      if (destroyed) return;
      metricsByVm = { ...metricsByVm, ...updates };
    } finally {
      sparklinesLoading = false;
    }
  }

  const last30 = (arr) => (Array.isArray(arr) ? arr.slice(-30) : []);

  // Fleet-wide sparkline aggregation: index-wise combine each running
  // VM's metric series, aligned from the most recent sample (arrays can
  // have different lengths if a VM started polling more recently).
  function sumSeries(seriesList) {
    const trimmed = seriesList.map((s) => last30(s)).filter((s) => s.length > 0);
    if (trimmed.length === 0) return [];
    const len = Math.min(...trimmed.map((s) => s.length));
    const out = [];
    for (let i = 0; i < len; i++) {
      const offset = i - len;
      let sum = 0;
      for (const s of trimmed) sum += s[s.length + offset]?.v || 0;
      out.push({ v: sum });
    }
    return out;
  }

  function avgSeries(seriesList) {
    const summed = sumSeries(seriesList);
    const count = seriesList.filter((s) => Array.isArray(s) && s.length > 0).length || 1;
    return summed.map((p) => ({ v: p.v / count }));
  }

  const runningVms = $derived(vms.filter((v) => v.state === 'running'));
  const fleetCpu = $derived(avgSeries(runningVms.map((v) => metricsByVm[v.id]?.cpu?.points)));
  const fleetRam = $derived(avgSeries(runningVms.map((v) => metricsByVm[v.id]?.ram?.points)));
  const fleetDisk = $derived(
    sumSeries([
      ...runningVms.map((v) => metricsByVm[v.id]?.disk_read?.points),
      ...runningVms.map((v) => metricsByVm[v.id]?.disk_write?.points),
    ])
  );
  const fleetNet = $derived(
    sumSeries([
      ...runningVms.map((v) => metricsByVm[v.id]?.net_rx?.points),
      ...runningVms.map((v) => metricsByVm[v.id]?.net_tx?.points),
    ])
  );
  function stateLabel(state) {
    return (
      {
        running: t('common.running'),
        paused: t('common.paused'),
        shutoff: t('common.shutoff'),
        crashed: t('common.crashed'),
      }[state] ?? state
    );
  }
  const lastVal = (series) => (series.length ? series[series.length - 1].v : 0);

  async function openManageGroups() {
    await loadGroups();
    showManageGroups = true;
  }

  // Passed to ManageGroupsDialog as onChanged: called after create/update
  // (no args) and after delete (deletedName), so VmList can refresh its
  // own group list/VM list and clear the filter if it pointed at the
  // now-deleted group.
  async function onGroupsChanged(deletedName) {
    if (deletedName && groupFilter === deletedName) groupFilter = 'all';
    await loadGroups();
    if (deletedName) await loadVMs();
  }

  async function doDelete() {
    if (!confirmDeleteVm) return;
    confirmDeleteLoading = true;
    try {
      await api.deleteVM(confirmDeleteVm.id, false, confirmDeleteVm.node, vmHv(confirmDeleteVm));
      toast.success(t('vms.deleted'));
      confirmDeleteOpen = false;
      confirmDeleteVm = null;
      await loadVMs();
    } catch (e) {
      toast.error(e.message);
    } finally {
      confirmDeleteLoading = false;
    }
  }

  async function doMigrate() {
    if (!migrateVm || !migrateDest) return;
    migrateBusy = true;
    try {
      await api.migrateVM(
        migrateVm.id,
        migrateVm.node || 'local',
        migrateDest,
        migrateLive,
        migrateSharedStorage
      );
      toast.success(
        t('vms.migrated', { name: migrateVm.alias || migrateVm.name, node: migrateDest })
      );
      migrateOpen = false;
      migrateVm = null;
      await loadVMs();
    } catch (e) {
      toast.error(e.message);
    } finally {
      migrateBusy = false;
    }
  }

  // ---- bulk actions ----
  function askBulk(action) {
    confirmBulkAction = action;
    confirmBulkOpen = true;
  }

  async function doBulk() {
    const ids = Array.from(selectedKeys);
    if (ids.length === 0) return;
    confirmBulkLoading = true;
    let succeeded = 0,
      failed = 0,
      skipped = 0,
      protectedCount = 0;
    const vmNode = (id) => vms.find((v) => v.id === id)?.node;
    // hv keeps an Incus instance on another member off the libvirt/SSH path.
    const vmHvOf = (id) => vmHv(vms.find((v) => v.id === id));
    const isPacemakerManaged = (id) => haManaged(vms.find((v) => v.id === id));
    try {
      for (const id of ids) {
        if (isPacemakerManaged(id)) {
          skipped++;
          continue;
        }
        if (confirmBulkAction === 'delete' && vms.find((v) => v.id === id)?.protected) {
          protectedCount++;
          continue;
        }
        try {
          if (confirmBulkAction === 'start') await api.startVM(id, vmNode(id), vmHvOf(id));
          else if (confirmBulkAction === 'shutdown')
            await api.shutdownVM(id, vmNode(id), vmHvOf(id));
          else if (confirmBulkAction === 'reboot') await api.rebootVM(id, vmNode(id), vmHvOf(id));
          else if (confirmBulkAction === 'suspend') await api.suspendVM(id, vmNode(id), vmHvOf(id));
          else if (confirmBulkAction === 'resume') await api.resumeVM(id, vmNode(id), vmHvOf(id));
          else if (confirmBulkAction === 'forceoff')
            await api.forceOffVM(id, vmNode(id), vmHvOf(id));
          else if (confirmBulkAction === 'delete')
            await api.deleteVM(id, false, vmNode(id), vmHvOf(id));
          succeeded++;
        } catch (_) {
          failed++;
        }
      }
      const label =
        {
          start: t('vms.bulkActions.start'),
          shutdown: t('vms.bulkActions.shutdown'),
          reboot: t('vms.bulkActions.reboot'),
          suspend: t('vms.bulkActions.suspend'),
          resume: t('vms.bulkActions.resume'),
          forceoff: t('vms.bulkActions.forceoff'),
          delete: t('vms.bulkActions.delete'),
        }[confirmBulkAction] || t('vms.bulkActions.processed');
      if (succeeded) toast.success(t('vms.bulkActionSummary', { count: succeeded, action: label }));
      if (failed) toast.error(t('vms.bulkActionFailed', { count: failed }));
      if (skipped) toast.info(t('vms.bulkActionSkipped', { count: skipped }));
      if (protectedCount) toast.info(t('vms.bulkProtectedSkipped', { count: protectedCount }));
      confirmBulkOpen = false;
      selectedKeys = new SvelteSet();
      selectMode = false;
      await loadVMs();
    } finally {
      confirmBulkLoading = false;
    }
  }

  async function doAssignGroup() {
    if (assignGroupNames.size === 0) return;
    if (selectedKeys.size === 0) {
      // Can happen if the selection got cleared (e.g. a filter change)
      // while this dialog was open — fail loudly instead of silently
      // doing nothing, which is exactly what looked like a bug before.
      toast.error(t('vms.noVmsSelected'));
      showAssignGroup = false;
      return;
    }
    const ids = Array.from(selectedKeys);
    const namesToAdd = Array.from(assignGroupNames);
    let ok = 0,
      fail = 0;
    for (const id of ids) {
      try {
        const m = await api.getVMMeta(id);
        const groups = new SvelteSet(Array.isArray(m.groups) ? m.groups : []);
        for (const name of namesToAdd) groups.add(name);
        await api.updateVMMeta(id, { groups: Array.from(groups) });
        ok++;
      } catch (_) {
        fail++;
      }
    }
    const namesLabel = namesToAdd.map((n) => `"${n}"`).join(', ');
    if (ok) toast.success(t('vms.assignedCount', { ok, names: namesLabel }));
    if (fail) toast.error(t('uiText.assignFailed', { n: fail }));
    showAssignGroup = false;
    assignGroupNames = new SvelteSet();
    selectedKeys = new SvelteSet();
    selectMode = false;
    await loadVMs();
  }

  function vmDiskGB(vm) {
    return (vm.disks || []).reduce((acc, d) => acc + (d.size_gb || 0), 0) || 0;
  }

  // Import modal
  async function openInstantiate() {
    showInstantiate = true;
    instName = '';
    instCI = false;
    instCIUser = '';
    instCIPassword = '';
    instCISudoNoPassword = false;
    instCIKey = '';
    instCIHostname = '';
    instLinked = false;
    instNet = 'default';
    instPool = '';
    try {
      // The pool list is optional context: a failure there should still
      // let the operator instantiate onto the server's default pool.
      const [r, nets, pools] = await Promise.all([
        api.listTemplates(),
        api.listNetworks(),
        api.listPools().catch(() => []),
      ]);
      instTemplates = r.templates || [];
      instTemplateId = instTemplates[0]?.id || '';
      // A template instantiates into a VM, so only libvirt disk pools
      // are eligible. The backend has always accepted this field
      // (templates.go) — the dialog simply never sent it, so every
      // instantiation silently landed on the default pool.
      instPoolOptions = pools;
      instNetOptions = guestNetworks(nets.networks || nets || [], 'vm').map((n) => ({
        name: n.name,
        type: n.mode || n.type || '',
        bridge: n.bridge || '',
      }));
      if (!instNetOptions.some((n) => n.name === instNet)) {
        instNet = instNetOptions[0]?.name || 'default';
      }
    } catch (e) {
      const msg = e.message || '';
      toast.error(msg);
      if (/collides with a system group/i.test(msg)) {
        appErrorTitle = 'User name not available';
        appErrorMessage = msg;
        showAppError = true;
      }
      showInstantiate = false;
    }
  }

  async function doInstantiate() {
    if (!instTemplateId || !instName.trim()) {
      toast.error(t('vms.instantiateRequired'));
      return;
    }
    if (instCI) {
      if (!instCIUser.trim()) {
        return ciFail(t('vmCreate.ciUserRequired'));
      }
      if (
        /^(root|daemon|bin|sys|sync|games|man|lp|mail|news|uucp|proxy|www-data|backup|list|irc|_apt|nobody|systemd-network|systemd-timesync|dhcpcd|messagebus|syslog|systemd-resolve|uuidd|tss|sshd|pollinate|tcpdump|landscape|fwupd-refresh|polkitd|sudo|adm|admin)$/i.test(
          instCIUser
        )
      ) {
        return ciFail(t('vmCreate.ciUserReserved'));
      }
      const passwordError = getCloudInitPasswordErrorKey(instCIPassword);
      if (passwordError) return ciFail(t(passwordError));
    }
    instSaving = true;
    try {
      const sourceTemplate = instTemplates.find((template) => template.id === instTemplateId);
      const isIncusTemplate = sourceTemplate?.hypervisor === 'incus';
      const data = {
        name: instName.trim(),
        linked: !isIncusTemplate && instLinked,
      };
      if (!isIncusTemplate) data.network = instNet;
      // Empty means "server default", which the backend resolves.
      if (instPool) data.pool = instPool;
      if (instCI) {
        data.cloud_init = {
          user: instCIUser || undefined,
          password: instCIPassword || undefined,
          sudo_no_password: instCISudoNoPassword,
          ssh_key: instCIKey || undefined,
          hostname: instCIHostname || undefined,
        };
      }
      const r = await api.instantiateTemplate(instTemplateId, data);
      if (r.warning) {
        showInstantiate = false;
        appErrorTitle = 'Provisioning not possible';
        appErrorMessage = r.warning;
        showAppError = true;
        await loadVMs();
        if (r.id) navigate('/vms/' + r.id);
        return;
      }
      toast.success(t('vms.instantiated', { name: r.name || instName }));
      showInstantiate = false;
      await loadVMs();
      if (r.id) navigate('/vms/' + r.id);
    } catch (e) {
      toast.error(e.message);
    } finally {
      instSaving = false;
    }
  }

  async function openAppliances() {
    showAppliances = true;
    appDeploying = null;
    try {
      await loadAppliances();
      // Redes disponibles para el selector de despliegue.
      try {
        const nets = await api.listNetworks();
        netOptions = nets.networks || nets || [];
        const def = {};
        for (const app of appliances) {
          const usable = appNetOptions(app);
          const wanted = appNets[app.id] || 'default';
          def[app.id] = usable.some((n) => n.name === wanted)
            ? wanted
            : usable[0]?.name || 'default';
        }
        appNets = def;
      } catch (e) {
        netOptions = [];
        toast.warning(t('uiText.networksFailed', { error: e.message }));
      }
    } catch (e) {
      toast.error(e.message);
      showAppliances = false;
    }
  }

  async function loadAppliances() {
    const r = await api.listAppliances();
    appliances = r.appliances || [];
    const names = {};
    for (const app of appliances) {
      names[app.id] = suggestName(app);
    }
    appNames = names;
  }

  function openAppCreate() {
    appEditorMode = 'create';
    appEditId = '';
    appForm = {
      id: '',
      name: '',
      description: '',
      category: 'cloud',
      url: '',
      format: 'qcow2',
      compression: 'none',
      vcpus: 2,
      ram_mb: 2048,
      disk_gb: 10,
      cloud_init_supported: true,
      notes: '',
      base_image_id: '',
    };
    appScript = APP_SCRIPT_TEMPLATE;
    appScriptOrig = '';
    appIsBuiltin = false;
    appEditorError = '';
    showAppEditor = true;
  }

  function openAppEdit(app) {
    appEditorMode = 'edit';
    appEditId = app.id;
    appForm = {
      id: app.id,
      name: app.name || '',
      description: app.description || '',
      category: app.category || 'cloud',
      url: app.url || '',
      format: app.format || 'qcow2',
      compression: app.compression || 'none',
      vcpus: app.vcpus || 2,
      ram_mb: app.ram_mb || 2048,
      disk_gb: app.disk_gb || 10,
      cloud_init_supported: !!app.cloud_init_supported,
      notes: app.notes || '',
      base_image_id: app.base_image_id || '',
    };
    appEditorError = '';
    showAppEditor = true;
    loadAppScript(app);
  }

  async function loadAppScript(app) {
    appScriptLoading = true;
    try {
      const r = await api.getApplianceProvision(app.id);
      appScript = r.script || '';
      appIsBuiltin = !!r.is_builtin;
      appScriptOrig = appScript;
    } catch (e) {
      appScript = '';
      appScriptOrig = '';
      appEditorError = 'Could not load provisioning script: ' + e.message;
    } finally {
      appScriptLoading = false;
    }
  }

  function restoreOriginalScript() {
    // Empty string on a builtin = fall back to the embedded default.
    appScript = '';
  }

  // Writing a script implies cloud-init provisioning: enable it
  // automatically so the field is never silently ignored.
  function scriptInputHandler(e) {
    if (e.target.value.trim() && !appForm.cloud_init_supported) {
      appForm.cloud_init_supported = true;
      toast.info(t('vms.cloudInitAutoEnabled'));
    }
  }

  async function openViewScript(app) {
    try {
      const r = await api.getApplianceProvision(app.id);
      viewScriptApp = app;
      viewScriptText = r.script || t('vms.noProvisionScript');
      showScriptView = true;
    } catch (e) {
      toast.error(e.message);
    }
  }

  async function saveAppliance() {
    appEditorError = '';
    if (!appForm.id.trim() || !appForm.name.trim() || !appForm.url.trim()) {
      appEditorError = 'ID, name and URL are required';
      return;
    }
    appSaving = true;
    try {
      const payload = {
        id: appForm.id.trim(),
        name: appForm.name.trim(),
        description: appForm.description.trim(),
        category: appForm.category,
        url: appForm.url.trim(),
        format: appForm.format,
        compression: appForm.compression,
        vcpus: Number(appForm.vcpus) || 2,
        ram_mb: Number(appForm.ram_mb) || 2048,
        disk_gb: Number(appForm.disk_gb) || 10,
        cloud_init_supported: appForm.cloud_init_supported,
        notes: appForm.notes.trim(),
        base_image_id: appForm.base_image_id.trim(),
      };
      // Pointer semantics on the backend: omit = keep current; "" =
      // clear/restore embedded default for builtins.
      if (appEditorMode === 'create') {
        if (appScript.trim()) payload.provision_script = appScript;
      } else if (appScript !== appScriptOrig) {
        payload.provision_script = appScript;
      }
      if (appEditorMode === 'create') {
        await api.createAppliance(payload);
        toast.success(t('uiText.appAdded'));
      } else {
        await api.updateAppliance(appEditId, payload);
        toast.success(t('uiText.appUpdated'));
      }
      showAppEditor = false;
      await loadAppliances();
    } catch (e) {
      appEditorError = e.message;
    } finally {
      appSaving = false;
    }
  }

  function askDeleteApp(app) {
    appDeleteTarget = app;
    appDeleteStep = 1;
    appDeleteText = '';
    showAppDelete = true;
  }

  // Delete requires a double confirmation (two clicks) plus typing the
  // appliance name to confirm. Builtin appliances show the two-step
  // progression explicitly.
  async function confirmDeleteApp() {
    if (!appDeleteTarget) return;
    if (appDeleteStep === 1) {
      // First confirmation: advance to the second step. The button stays
      // disabled until the name is typed, so this is a genuine first click.
      appDeleteStep = 2;
      return;
    }
    // Second confirmation: require the exact appliance name.
    if (appDeleteText.trim() !== (appDeleteTarget?.name || '')) {
      appDeleteError = 'Type the appliance name to confirm';
      return;
    }
    appDeleting = true;
    appDeleteError = '';
    try {
      await api.deleteAppliance(appDeleteTarget.id);
      toast.success(t('uiText.appDeleted'));
      showAppDelete = false;
      appDeleteTarget = null;
      await loadAppliances();
    } catch (e) {
      appDeleteError = e.message;
    } finally {
      appDeleting = false;
    }
  }

  // suggestName turns an appliance id into a friendly default VM name,
  // e.g. "ubuntu-24.04" -> "ubuntu", "openwrt-23.05" -> "openwrt".
  function suggestName(app) {
    return app.id.split(/[.\-_]/)[0] || app.id;
  }

  function fmtBytes(n) {
    if (!n) return '';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) {
      n /= 1024;
      i++;
    }
    return `${n.toFixed(n >= 10 || i === 0 ? 0 : 1)} ${u[i]}`;
  }

  // applianceGroups groups the catalog by category for a friendlier UI.
  function applianceGroups(list) {
    const order = ['app', 'cloud', 'nas', 'router', 'home'];
    const groups = new SvelteMap();
    for (const a of list) {
      if (!groups.has(a.category)) groups.set(a.category, []);
      groups.get(a.category).push(a);
    }
    const out = [];
    for (const cat of order) {
      if (groups.has(cat)) out.push({ category: cat, items: groups.get(cat) });
    }
    for (const [cat, items] of groups) {
      if (!order.includes(cat)) out.push({ category: cat, items });
    }
    return out;
  }

  function categoryIcon(cat) {
    return (
      {
        router: Shield,
        home: Home,
        nas: HardDrive,
        cloud: Cloud,
        app: AppWindow,
      }[cat] || Sparkles
    );
  }

  // Validación cloud-init: toast + ErrorModal (el toast puede quedar
  // tapado por el overlay del diálogo; el modal siempre se ve).
  function ciFail(msg) {
    toast.error(msg);
    appErrorTitle = 'Provisioning not possible';
    appErrorMessage = msg;
    showAppError = true;
  }

  function openDeployConfirm(app) {
    deployApp = app;
    if (!appNames[app.id]) appNames[app.id] = suggestName(app);
    if (!appNets[app.id]) appNets[app.id] = 'default';
    // V13-DATA-02: load the caller's eligible storage pools (the backend
    // already scopes them by AllowedPools) and preselect the first one
    // so the deploy is one click away.
    if (!appPools[app.id]) {
      // The eligible pools depend on what this appliance deploys as: a
      // container lands in an Incus pool, a VM in a libvirt disk pool.
      // This used to offer libvirt disk pools unconditionally, so a
      // container appliance was preselected onto a pool it could not
      // use.
      const targetType = app.default_type || 'container';
      api
        .listPools()
        .then((all) => {
          const eligible = deployablePools(all, targetType);
          if (eligible.length > 0 && !eligible.some((p) => p.name === appPools[app.id])) {
            appPools[app.id] = eligible[0].name;
          }
          deployPools = eligible;
        })
        .catch(() => {
          /* listPools failure: fall back to the server default pool */
        });
    }
    showDeployConfirm = true;
  }

  async function deployAppliance(app, vmName) {
    // The confirm dialog stays open during the (async) API
    // call, so a double-click could otherwise fire two deploys. Set the
    // flag synchronously and clear it in finally.
    if (deployBusy) return;
    deployBusy = true;
    try {
      const body = { name: vmName };
      // If the appliance supports cloud-init and the user provided a user
      // + password, provision the guest (serial console access + guest agent).
      if (app.cloud_init_supported) {
        const user = (appCIUsers[app.id] || '').trim();
        const pass = appCIPasswords[app.id] || '';
        if (!user) return ciFail(t('vmCreate.ciUserRequired'));
        if (
          /^(root|daemon|bin|sys|sync|games|man|lp|mail|news|uucp|proxy|www-data|backup|list|irc|_apt|nobody|systemd-network|systemd-timesync|dhcpcd|messagebus|syslog|systemd-resolve|uuidd|tss|sshd|pollinate|tcpdump|landscape|fwupd-refresh|polkitd|sudo|adm|admin)$/i.test(
            user
          )
        ) {
          return ciFail(
            `"${user}" is a system group and would fail to provision; choose a different user name`
          );
        }
        const passwordError = getCloudInitPasswordErrorKey(pass);
        if (passwordError) return ciFail(t(passwordError));
        body.cloud_init = {
          user,
          password: pass,
          sudo_no_password: appCISudoNoPassword[app.id] ?? false,
          hostname: vmName || app.id,
        };
      }
      body.network = (appNets[app.id] || 'default').trim();
      // V13-DATA-02: send the chosen pool (empty = server default).
      body.pool = (appPools[app.id] || '').trim();
      const r = await api.deployAppliance(app.id, body);
      showDeployConfirm = false;
      deployApp = null;
      appDeploying = {
        jobId: r.job_id,
        name: vmName || app.id,
        status: 'queued',
        pct: 0,
        error: '',
      };
      if (appPoller) clearInterval(appPoller);
      appPoller = setInterval(pollApplianceJob, 1000);
    } catch (e) {
      const msg = e.message || '';
      toast.error(msg);
      if (/system group|password is required|password must be at (?:least|most)/i.test(msg)) {
        appErrorTitle = 'Provisioning not possible';
        appErrorMessage = msg;
        showAppError = true;
      }
    } finally {
      deployBusy = false;
    }
  }

  async function pollApplianceJob() {
    if (!appDeploying?.jobId) {
      stopAppPoller();
      return;
    }
    try {
      const job = await api.getDownloadJob(appDeploying.jobId);
      // Any successful response (even a stale job) clears the 404 streak.
      appPoller404s = 0;
      appDeploying = {
        jobId: job.id,
        name: appDeploying.name,
        status: job.status,
        pct: Math.round(job.progress || 0),
        error: job.error || '',
      };
      if (job.status === 'completed' || job.status === 'error') {
        stopAppPoller();
        if (job.status === 'completed') {
          const name = appDeploying.name;
          appDeploying = null;
          showAppliances = false;
          toast.success(t('vms.applianceDeployed', { name }));
          await loadVMs();
          const found = vms.find((v) => v.name === name);
          if (found) {
            // Show the app credentials pop-up (if any) before navigating.
            try {
              const meta = await api.getVMMeta(found.id);
              if (meta && meta.app_info) {
                appCreds = JSON.parse(meta.app_info);
                pendingNavId = found.id;
                showAppCreds = true;
                return;
              }
            } catch {
              /* no metadata — fall through to navigation */
            }
            navigate('/vms/' + found.id);
          }
        } else {
          toast.error(job.error || t('vms.applianceFailed'), { duration: 8000 });
          appDeploying = { ...appDeploying, status: 'error', error: job.error || '' };
        }
      }
    } catch (err) {
      // Only a strict run of CONSECUTIVE 404s aborts the
      // poller (the job no longer exists server-side — e.g. the 24h job
      // sweeper purged it). Generic network failures (offline, 5xx, …)
      // are transient and reset the counter instead of aborting.
      if (err && err.status === 404) {
        appPoller404s += 1;
        if (appPoller404s >= MAX_CONSECUTIVE_404) {
          stopAppPoller();
          appDeploying = {
            ...appDeploying,
            status: 'error',
            error: t('vms.applianceJobGone'),
          };
          toast.error(t('vms.applianceJobGone'), { duration: 8000 });
        }
      } else {
        appPoller404s = 0;
      }
    }
  }

  async function openImport() {
    showImport = true;
    importError = '';
    try {
      // Importing a VM archive writes disk images, so only pools that
      // can hold one. usableForDisks let container pools through, and
      // the dialog's own {#each pools} rendered the unfiltered list on
      // top of that, so even the ISO pool was offered.
      const pools = await api.listPools();
      importPools = vmDiskPools(pools || []);
      if (importPools.length > 0 && !importPools.find((p) => p.name === importPool)) {
        importPool = importPools[0].name;
      }
    } catch (e) {
      importError = t('vms.couldNotLoadPools', { error: e.message });
    }
  }

  async function doImport() {
    if (!importFile) {
      importError = t('vms.pickFile');
      return;
    }
    importing = true;
    importError = '';
    importProgress = 0;
    importPhase = t('vms.uploading');
    const taskId = 'import:' + importFile.name;
    upsertTask({
      id: taskId,
      kind: 'import',
      title: importFile.name,
      pct: 0,
      message: t('vms.uploading'),
      status: 'running',
    });
    try {
      const res = await api.importVM(importFile, importName, importPool, (pct) => {
        importProgress = pct;
        if (pct >= 100) importPhase = t('vms.processingOnServer');
        updateTask(taskId, {
          pct,
          message: pct >= 100 ? t('vms.processingOnServer') : t('vms.uploading'),
        });
      });
      finishTask(
        taskId,
        'success',
        res?.name ? t('vms.importedAs', { name: res.name }) : t('vms.imported'),
        100
      );
      if (res && res.name) {
        if (res.requested_name && res.requested_name !== res.name) {
          toast.warning(t('vms.alreadyExisted', { requested: res.requested_name, name: res.name }));
        } else if (importName && importName !== res.name) {
          toast.warning(t('vms.nameConflict', { name: res.name }));
        } else {
          toast.success(t('vms.importedAs', { name: res.name }));
        }
        // Surface non-fatal server warnings (typically a
        // CDROM ISO that was not bundled with the archive,
        // so the VM is defined but cannot start until the
        // user uploads the ISO). These are sticky so the
        // operator actually notices them.
        if (Array.isArray(res.warnings) && res.warnings.length > 0) {
          for (const w of res.warnings) {
            toast.warning(importWarning(w), { duration: 0 });
          }
        }
      } else {
        toast.success(t('vms.imported'));
      }
      showImport = false;
      importFile = null;
      importName = '';
      importProgress = 0;
      importPhase = '';
      await loadVMs();
    } catch (e) {
      finishTask(taskId, 'error', e.message, importProgress || 0);
      importError = e.message;
    } finally {
      importing = false;
    }
  }

  // --- Import LXC ---
  async function openImportLxc() {
    showImportLxc = true;
    importErrorLxc = '';
    importLxcNetwork = ''; // reset network selection
    try {
      const [poolsRes, netsRes] = await Promise.all([api.listPools(), api.listNetworks()]);
      // For LXC: only Incus pools. The name-based escape hatch for
      // webkvm-incus is gone — it carries the container purpose like
      // any other, and matching by name also skipped the state check.
      importLxcPools = containerPools(poolsRes || []);
      // Prefer webkvm-incus, then default Incus pool, then first container pool
      const preferred = ['webkvm-incus', 'default'];
      for (const pref of preferred) {
        if (importLxcPools.some((p) => p.name === pref)) {
          importLxcPool = pref;
          break;
        }
      }
      if (!importLxcPool && importLxcPools.length > 0) {
        importLxcPool = importLxcPools[0].name;
      }
      networks = netsRes.networks || netsRes || [];
      // If there's a 'default' network, select it
      if (networks.some((n) => n.name === 'default')) {
        importLxcNetwork = 'default';
      } else if (networks.length > 0) {
        importLxcNetwork = defaultNetwork(networks, { allowIncus: true });
      }
    } catch (e) {
      importErrorLxc = t('vms.couldNotLoadPools', { error: e.message });
    }
  }

  async function doImportLxc() {
    if (!importLxcFile) {
      importErrorLxc = t('vms.pickFileLxc');
      return;
    }
    if (!importLxcName.trim()) {
      importErrorLxc = t('vms.containerNameRequired');
      return;
    }
    importingLxc = true;
    importErrorLxc = '';
    importProgressLxc = 0;
    importPhaseLxc = t('vms.uploading');
    const taskId = 'import-lxc:' + importLxcFile.name;
    upsertTask({
      id: taskId,
      kind: 'import',
      title: importLxcFile.name,
      pct: 0,
      message: t('vms.uploading'),
      status: 'running',
    });
    try {
      const res = await api.importVM(
        importLxcFile,
        importLxcName,
        importLxcPool,
        (pct) => {
          importProgressLxc = pct;
          if (pct >= 100) importPhaseLxc = t('vms.processingOnServer');
          updateTask(taskId, {
            pct,
            message: pct >= 100 ? t('vms.processingOnServer') : t('vms.uploading'),
          });
        },
        importLxcNetwork,
        { mode: importLxcNetMode, ip: importLxcNetIp, gw: importLxcNetGw },
        importLxcKeepMac
      );
      finishTask(
        taskId,
        'success',
        res?.name ? t('vms.importedAs', { name: res.name }) : t('vms.imported'),
        100
      );
      if (res && res.name) {
        if (res.requested_name && res.requested_name !== res.name) {
          toast.warning(t('vms.alreadyExisted', { requested: res.requested_name, name: res.name }));
        } else if (importLxcName && importLxcName !== res.name) {
          toast.warning(t('vms.nameConflict', { name: res.name }));
        } else {
          toast.success(t('vms.importedAs', { name: res.name }));
        }
        if (Array.isArray(res.warnings) && res.warnings.length > 0) {
          for (const w of res.warnings) {
            toast.warning(importWarning(w), { duration: 0 });
          }
        }
      } else {
        toast.success(t('vms.imported'));
      }
      showImportLxc = false;
      importLxcFile = null;
      importLxcName = '';
      importProgressLxc = 0;
      importPhaseLxc = '';
      await loadVMs();
    } catch (e) {
      finishTask(taskId, 'error', e.message, importProgressLxc || 0);
      importErrorLxc = e.message;
    } finally {
      importingLxc = false;
    }
  }
</script>

{#snippet lifecycleBadges(vm)}
  {#if vm.protected}
    <span class="shrink-0 inline-flex" title={t('vmDetail.protectedDesc')}>
      <Icon name="lock" size={11} class="text-muted-foreground" />
      <span class="sr-only">{t('vmDetail.protectedBadge')}</span>
    </span>
  {/if}
  {#if vm.expires_at}
    {@const state = expiryState(vm.expires_at)}
    {#if state !== 'set'}
      <span
        class="shrink-0 px-1 rounded text-[11px] font-semibold border {state === 'expired'
          ? 'bg-destructive/10 text-destructive border-destructive/30'
          : 'bg-warning-subtle text-warning border-warning/30'}"
      >
        {state === 'expired' ? t('vms.expiredBadge') : t('vms.expiresSoonBadge')}
      </span>
    {/if}
  {/if}
{/snippet}

<svelte:window
  onclick={() => {
    if (showSortMenu) showSortMenu = false;
  }}
/>

<div class="p-3 sm:p-5 w-full max-w-[1800px] mx-auto">
  <PageHeader
    title={t('vms.title')}
    subtitle={loading && vms.length === 0
      ? t('common.loading')
      : `${vms.length} ${vms.length === 1 ? t('vms.machine') : t('vms.machines')}${vms.length > 0 ? ` · ${runningVms.length} ${t('common.running')} · ${totalVcpus} vCPU · ${totalRamGB} GB RAM` : ''}${remoteLoading ? ` · ${t('vms.loadingOtherNodes')}` : ''}`}
  >
    {#snippet actions()}
      {#if vms.length > 0}
        <!-- Gauge shape preference (rings vs bars). Per-browser, so the
             same admin can pick a different density per device. -->
        <button
          type="button"
          onclick={toggleGaugeStyle}
          title={t('vms.gaugeToggle')}
          aria-label={t('vms.gaugeToggle')}
          class="inline-flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-medium rounded-lg border border-border bg-card hover:bg-muted transition-colors"
        >
          <Icon name={gaugeStyle.mode === 'radial' ? 'gauge' : 'activity'} size={13} />
          <span class="hidden sm:inline">
            {gaugeStyle.mode === 'radial' ? t('vms.gaugeRadial') : t('vms.gaugeLinear')}
          </span>
        </button>

        <!-- VM ordering: custom drag & drop, or a smart sort criterion -->
        <div class="relative">
          <button
            type="button"
            onclick={(e) => {
              e.stopPropagation();
              showSortMenu = !showSortMenu;
            }}
            class="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-lg border border-border bg-card hover:bg-muted transition-colors"
          >
            <Icon
              name={SORT_OPTIONS.find((o) => o.id === vmOrder.sortMode)?.icon || 'mousePointer'}
              size={13}
            />
            {t(`vms.${SORT_OPTIONS.find((o) => o.id === vmOrder.sortMode)?.label}`) ||
              vmOrder.sortMode}
            <Icon name="chevronDown" size={12} class="text-muted-foreground" />
          </button>
          {#if showSortMenu}
            <div
              class="absolute right-0 top-full z-30 mt-1 w-52 rounded-lg border border-border bg-popover text-popover-foreground shadow-lg p-1"
            >
              {#each SORT_OPTIONS as opt (opt.id)}
                <button
                  type="button"
                  onclick={() => {
                    setSortMode(opt.id);
                    showSortMenu = false;
                  }}
                  class="w-full text-left text-xs px-2.5 py-1.5 rounded flex items-center gap-2 hover:bg-muted {vmOrder.sortMode ===
                  opt.id
                    ? 'text-accent font-semibold'
                    : ''}"
                >
                  <Icon name={opt.icon} size={13} />
                  {t(`vms.${opt.label}`)}
                </button>
              {/each}
            </div>
          {/if}
        </div>
      {/if}
    {/snippet}
  </PageHeader>

  <HaReleasedList hideWhenEmpty onChanged={() => loadVMs()} />

  {#if !loading && vms.length > 0}
    <details class="mb-3 rounded-lg border border-border bg-card px-3">
      <summary class="cursor-pointer py-2 text-sm font-medium"
        >{t('vms.fleetOverview')}
        <span class="ml-3 text-xs font-normal text-muted-foreground tnum"
          >CPU {fleetCpu.length ? Math.round(lastVal(fleetCpu)) + '%' : '—'} · RAM {fleetRam.length
            ? Math.round(lastVal(fleetRam)) + '%'
            : '—'}</span
        ></summary
      >
      <div class="grid grid-cols-2 lg:grid-cols-4 gap-2 pt-2">
        <StatCard
          label={t('vms.fleetCpu')}
          value={fleetCpu.length ? `${lastVal(fleetCpu).toFixed(0)}%` : '—'}
        >
          {#snippet chart()}
            <Chart points={fleetCpu} yMax={100} height={28} strokeWidth={1} fillOpacity={0.15} />
          {/snippet}
        </StatCard>
        <StatCard
          label={t('vms.fleetRam')}
          value={fleetRam.length ? `${lastVal(fleetRam).toFixed(0)}%` : '—'}
        >
          {#snippet chart()}
            <Chart
              points={fleetRam}
              yMax={100}
              height={28}
              strokeWidth={1}
              fillOpacity={0.15}
              color="var(--success)"
            />
          {/snippet}
        </StatCard>
        <StatCard
          label={t('vms.fleetDisk')}
          value={fleetDisk.length ? formatRate(lastVal(fleetDisk)) : '—'}
        >
          {#snippet chart()}
            <Chart
              points={fleetDisk}
              height={28}
              strokeWidth={1}
              fillOpacity={0.15}
              color="var(--warning)"
            />
          {/snippet}
        </StatCard>
        <StatCard
          label={t('vms.fleetNet')}
          value={fleetNet.length ? formatRate(lastVal(fleetNet)) : '—'}
        >
          {#snippet chart()}
            <Chart
              points={fleetNet}
              height={28}
              strokeWidth={1}
              fillOpacity={0.15}
              color="var(--info, var(--accent))"
            />
          {/snippet}
        </StatCard>
      </div>
    </details>
  {/if}

  <!-- Toolbar: kept on its own row so it never overlaps the title/subtitle -->
  {#if vms.length > 0 || auth.canMutate() || auth.isAdmin()}
    <div class="flex flex-wrap items-center gap-2 mb-3">
      {#if vms.length > 0}
        <div class="inline-flex items-center rounded-lg border border-border p-0.5 bg-muted/40">
          {#each [{ mode: 'grid', label: t('vms.viewGrid'), icon: LayoutGrid }, { mode: 'compact', label: t('vms.viewCompact'), icon: Rows2 }, { mode: 'table', label: t('vms.viewTable'), icon: List }] as option (option.mode)}
            <button
              type="button"
              onclick={() => setViewMode(option.mode)}
              class="inline-flex items-center gap-1.5 px-2.5 py-1 text-xs font-medium rounded-md border transition-colors {viewMode ===
              option.mode
                ? 'bg-card text-foreground shadow-xs border-border'
                : 'border-transparent text-muted-foreground hover:text-foreground'}"
              title={option.label}
              aria-label={option.label}
              aria-pressed={viewMode === option.mode}
            >
              <option.icon class="size-3.5" aria-hidden="true" />
              <span class="hidden xl:inline">{option.label}</span>
            </button>
          {/each}
        </div>

        {#if auth.canMutate()}
          <button
            type="button"
            onclick={() => {
              selectMode = !selectMode;
              if (!selectMode) selectedKeys = new SvelteSet();
            }}
            class="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-md border transition-colors {selectMode
              ? 'border-accent bg-accent/15 text-accent shadow-xs'
              : 'border-border text-muted-foreground hover:text-foreground hover:bg-muted'}"
            aria-pressed={selectMode}
            title={t('vms.selectModeTitle')}
          >
            <svg
              class="w-3.5 h-3.5"
              fill="none"
              stroke="currentColor"
              stroke-width="2"
              viewBox="0 0 24 24"
              aria-hidden="true"
            >
              <rect x="3" y="3" width="18" height="18" rx="2" />
              {#if selectMode}
                <polyline
                  points="9 12 11 14 15 10"
                  stroke-linecap="round"
                  stroke-linejoin="round"
                />
              {/if}
            </svg>
            {t('vms.selectMode')}
          </button>
        {/if}
        <SearchInput
          bind:value={search}
          placeholder={t('vms.searchPlaceholder')}
          class="order-first w-full sm:w-64"
        />
      {/if}

      {#if vms.length && auth.canMutate()}
        <Button onclick={() => navigate('/vms/new')}>
          <Plus class="w-3.5 h-3.5 mr-1.5" />
          {t('vms.create')}
        </Button>{/if}
      {#if auth.canMutate() || auth.isAdmin()}
        <div class="flex flex-wrap gap-2">
          {#if auth.isAdmin()}
            <Button variant="outline" onclick={openManageGroups}>{t('vms.manageGroups')}</Button>
          {/if}
          {#if auth.canMutate()}
            <Button variant="outline" onclick={openInstantiate}>
              <CopyPlus class="w-3.5 h-3.5 mr-1.5" />
              {t('vms.fromTemplate')}
            </Button>
            <!-- With no instances the empty state already offers create, import
           and community apps; repeating them here made a first run show the
           same six buttons twice. -->
            {#if vms.length > 0}
              <Button variant="outline" onclick={openImport}>
                <FileUp class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.importVm')}
              </Button>
              <Button variant="outline" onclick={openImportLxc}>
                <Container class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.importLxc')}
              </Button>
              <Button variant="outline" onclick={openAppliances}>
                <Download class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.communityApps')}
              </Button>
            {/if}
          {/if}
        </div>
      {/if}
    </div>
  {/if}

  <BulkActionBar
    count={selectedKeys.size}
    visible={selectMode && vms.length > 0}
    visibleCount={filteredVms.length}
    allSelected={allVisibleSelected}
    onSelectAll={selectAllVisible}
    onInvert={invertVisibleSelection}
    actions={[
      ...(auth.canMutate()
        ? [
            {
              key: 'start',
              label: t('vms.start'),
              icon: Play,
              tone: 'success',
              onClick: () => askBulk('start'),
            },
            {
              key: 'shutdown',
              label: t('vms.shutdown'),
              icon: PowerOff,
              onClick: () => askBulk('shutdown'),
            },
            {
              key: 'reboot',
              label: t('vms.reboot'),
              icon: RotateCw,
              onClick: () => askBulk('reboot'),
            },
            {
              key: 'suspend',
              label: t('vms.suspend'),
              icon: Pause,
              onClick: () => askBulk('suspend'),
            },
            {
              key: 'resume',
              label: t('vms.resume'),
              icon: PlayCircle,
              onClick: () => askBulk('resume'),
            },
          ]
        : []),
      {
        key: 'assign-group',
        label: t('vms.assignToGroup'),
        icon: FolderPlus,
        dividerBefore: auth.canMutate(),
        onClick: () => (
          (showAssignGroup = true),
          (assignGroupNames = new Set(groupFilter !== 'all' ? [groupFilter] : []))
        ),
      },
      ...(auth.canMutate()
        ? [
            {
              key: 'forceoff',
              label: t('vms.forceOff'),
              icon: Zap,
              tone: 'warning',
              dividerBefore: true,
              onClick: () => askBulk('forceoff'),
            },
          ]
        : []),
      ...(auth.isAdmin()
        ? [
            {
              key: 'delete',
              label: t('common.delete'),
              icon: Trash2,
              variant: 'destructive',
              dividerBefore: !auth.canMutate(),
              onClick: () => askBulk('delete'),
            },
          ]
        : []),
    ]}
    onClear={() => {
      selectedKeys = new SvelteSet();
      selectMode = false;
    }}
  />

  <!-- Filter bar: Instance Type, State, Clustering Nodes & Groups -->
  {#if vms.length > 0}
    <div class="flex items-center gap-x-3 gap-y-2 flex-wrap mb-4">
      <div class="flex items-center gap-1.5 flex-wrap">
        {#each [{ v: 'all', l: t('vms.allTypes'), c: '' }, { v: 'vm', l: t('vms.typeVms'), c: '' }, { v: 'container', l: t('vms.typeContainers'), c: 'text-warning' }] as f (f.v)}
          <button
            onclick={() => (typeFilter = typeFilter === f.v ? 'all' : f.v)}
            class="text-xs px-2.5 py-1 rounded-full border transition-colors {typeFilter === f.v
              ? 'border-accent bg-accent/15 text-accent font-medium'
              : 'border-border text-muted-foreground hover:text-foreground'}"
          >
            <span class="inline-flex items-center gap-1">
              {#if f.v === 'vm'}
                <Cpu class="w-3 h-3" />
              {:else if f.v === 'container'}
                <Container class="w-3 h-3 {f.c}" />
              {/if}
              {f.l}
              <span class="text-[11px] font-normal"
                >({f.v === 'all'
                  ? vms.length
                  : f.v === 'container'
                    ? vms.filter((v) => isContainer(v)).length
                    : vms.filter((v) => v.type === 'vm').length})</span
              >
            </span>
          </button>
        {/each}
      </div>

      <div class="flex items-center gap-1.5 flex-wrap">
        <button
          onclick={() => (stateFilter = 'all')}
          class="text-xs px-2.5 py-1 rounded-full border transition-colors {stateFilter === 'all'
            ? 'border-foreground text-foreground bg-muted font-medium'
            : 'border-border text-muted-foreground hover:text-foreground hover:border-border-hover'}"
        >
          {t('vms.allStates')} <span class="text-[11px] font-normal">({vms.length})</span>
        </button>
        {#each [{ v: 'running', c: 'bg-status-running', l: 'running' }, { v: 'shutoff', c: 'bg-status-shutoff', l: 'shutoff' }, { v: 'paused', c: 'bg-status-paused', l: 'paused' }, { v: 'crashed', c: 'bg-status-crashed', l: 'crashed' }] as s (s.v)}
          {@const count = vms.filter((v) => v.state === s.v).length}
          {#if count > 0 || stateFilter === s.v}
            <button
              onclick={() => (stateFilter = stateFilter === s.v ? 'all' : s.v)}
              class="text-xs px-2.5 py-1 rounded-full border transition-colors {stateFilter === s.v
                ? 'border-foreground text-foreground bg-muted font-medium'
                : 'border-border text-muted-foreground hover:text-foreground'}"
            >
              <span class="inline-block w-1.5 h-1.5 rounded-full mr-1.5 {s.c}"></span>
              {stateLabel(s.v)}
              <span class="text-[11px] font-normal">({count})</span>
            </button>
          {/if}
        {/each}
      </div>

      {#if availableNodes.length > 1}
        <div
          role="group"
          aria-label={t('nodeSelf.nodeFilterAria')}
          class="flex items-center gap-1.5 flex-wrap"
        >
          <button
            onclick={() => (nodeFilter = 'all')}
            aria-pressed={nodeFilter === 'all'}
            class="text-xs px-2.5 py-1 rounded-full border transition-colors {nodeFilter === 'all'
              ? 'border-accent bg-accent/15 text-accent font-medium'
              : 'border-border text-muted-foreground hover:text-foreground hover:border-border-hover'}"
          >
            <Server class="w-3 h-3 inline mr-1" />
            {t('vms.allNodes')}
          </button>
          {#each availableNodes as nodeName (nodeName)}
            {@const count = vms.filter((v) => nodeKey(v) === nodeName).length}
            <button
              onclick={() => (nodeFilter = nodeFilterKey === nodeName ? 'all' : nodeName)}
              aria-pressed={nodeFilterKey === nodeName}
              class="text-xs px-2.5 py-1 rounded-full border transition-colors {nodeFilterKey ===
              nodeName
                ? 'border-accent bg-accent/15 text-accent font-medium'
                : 'border-border text-muted-foreground hover:text-foreground hover:border-border-hover'}"
            >
              <Server class="w-3 h-3 inline mr-1 text-muted-foreground" />
              {nodeDisplay(nodeName)}
              {#if healthIssues.some((i) => i.name === nodeName)}
                <!-- The banner already announces the issue; keeping it out of
                     the chip's accessible name avoids "(Some nodes need
                     attention)" inside the filter label (8.29 defect 5). -->
                <span
                  class="inline-block w-1.5 h-1.5 rounded-full bg-warning ml-0.5"
                  title={t('remote.health.title')}
                  aria-hidden="true"
                ></span>
              {/if}
              <span class="text-[11px] font-normal">({count})</span>
            </button>
          {/each}
        </div>
      {/if}

      {#if availableNodes.length > 1 || vms.some((v) => v.managed === false)}
        <div class="flex items-center gap-2 flex-wrap">
          <label class="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
            <input type="checkbox" bind:checked={showUnmanaged} data-testid="show-unmanaged" />
            {t('remote.list.showUnmanaged')}
          </label>
          {#if availableNodes.length > 1}
            <label class="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
              <input type="checkbox" bind:checked={groupByNode} data-testid="group-by-node" />
              {t('remote.list.groupByNode')}
            </label>
          {/if}
        </div>
      {/if}

      {#if visibleGroups.length > 0}
        <div class="flex items-center gap-1.5 flex-wrap">
          {#each visibleGroups as g (g)}
            <button
              onclick={() => (groupFilter = groupFilter === g.name ? 'all' : g.name)}
              class="text-xs px-2.5 py-1 rounded-full border transition-colors {groupFilter ===
              g.name
                ? 'border-foreground text-foreground font-medium'
                : 'border-border text-muted-foreground hover:text-foreground'}"
              style={groupFilter === g.name
                ? `background-color: ${g.color}25; border-color: ${g.color};`
                : ''}
            >
              <span
                class="inline-block w-1.5 h-1.5 rounded-full mr-1.5"
                style="background-color: {g.color}"
              ></span>
              {g.name} <span class="text-[11px] font-normal">({g.member_count})</span>
            </button>
          {/each}
        </div>
      {/if}
    </div>
  {/if}

  {#if error}
    <Alert variant="error">{error}</Alert>
  {/if}

  <NodeHealthBanner issues={healthIssues} hiddenWorkloads={haFold.byNode} />

  {#if haMissing.length}
    <div
      role="status"
      class="rounded-md border border-info/30 bg-info/10 p-3 text-sm text-foreground"
      data-testid="ha-missing-notice"
    >
      <p class="font-semibold">{t('nodeSelf.haMissing.title')}</p>
      <ul class="mt-1 space-y-1.5">
        {#each haMissing as w (w.key)}
          <li class="flex flex-wrap items-center gap-2" data-testid="ha-missing-{w.name}">
            <span class="min-w-0 break-words"
              >{t(`nodeSelf.haMissing.${w.reason}`, { name: w.name, node: w.node })}</span
            >
            {#if w.reason === 'not_registered'}
              <button
                type="button"
                class="rounded border border-info/40 px-2 py-1 text-xs font-medium hover:bg-info/10"
                onclick={() => navigate('/nodes')}>{t('nodeSelf.haMissing.addNode')}</button
              >
            {:else if w.reason === 'no_access'}
              <button
                type="button"
                class="rounded border border-info/40 px-2 py-1 text-xs font-medium hover:bg-info/10"
                onclick={() => navigate('/nodes', { query: { focus: 'access' } })}
                >{t('nodeSelf.haMissing.setUpAccess')}</button
              >
            {:else if w.reason === 'offline' || w.reason === 'disabled'}
              <button
                type="button"
                class="rounded border border-info/40 px-2 py-1 text-xs font-medium hover:bg-info/10"
                onclick={() => navigate('/nodes')}>{t('nodeSelf.haMissing.openNodes')}</button
              >
            {/if}
          </li>
        {/each}
      </ul>
    </div>
  {/if}

  {#if remoteLoading}
    <p
      class="mb-3 flex items-center gap-2 text-xs text-muted-foreground"
      role="status"
      data-testid="vms-remote-loading"
    >
      <Spinner size="xs" />
      {t('vms.loadingOtherNodesHint')}
    </p>
  {/if}
  {#if loading}
    <div class="flex items-center justify-center py-24"><Spinner size="lg" /></div>
  {:else if vms.length === 0}
    <Card class="p-0">
      <EmptyState
        icon="server"
        title={auth.canMutate() ? t('vms.emptyDesc') : t('uiText.emptyViewer')}
      >
        {#snippet action()}
          <div class="flex items-center justify-center gap-2 flex-wrap">
            {#if auth.canMutate()}<Button onclick={() => navigate('/vms/new')}>
                <Plus class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.create')}
              </Button>
              <Button variant="outline" onclick={openAppliances}>
                <Download class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.communityApps')}
              </Button>
              <Button variant="outline" onclick={openImport}>
                <FileUp class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.importVm')}
              </Button>
              <Button variant="outline" onclick={openImportLxc}>
                <Container class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.importLxc')}
              </Button>
            {/if}{#if auth.isAdmin()}
              <Button variant="outline" onclick={() => navigate('/migration')}>
                <Server class="w-3.5 h-3.5 mr-1.5" />
                {t('vms.migrateFromProxmox')}
              </Button>
            {/if}
          </div>
        {/snippet}
      </EmptyState>
    </Card>
  {:else if filteredVms.length === 0}
    <Card class="p-0">
      <EmptyState icon="searchX" title={t('vms.noFilterMatches')}>
        {#snippet action()}
          <Button variant="outline" onclick={clearFilters}>{t('vms.clearFilters')}</Button>
        {/snippet}
      </EmptyState>
    </Card>
  {:else}
    {#if menuFor}
      <!-- Backdrop transparente para cerrar el menú de 3 puntos sin navegar por error -->
      <button
        type="button"
        class="fixed inset-0 z-40 bg-transparent cursor-default border-none outline-none"
        onclick={(e) => {
          e.stopPropagation();
          menuFor = null;
        }}
        aria-label={t('common.close')}
      ></button>
    {/if}
    {#if viewMode === 'table'}
      <!-- Dense Enterprise Table View -->
      <div class="border border-border/80 rounded-xl bg-card overflow-hidden shadow-xs">
        <div class="overflow-x-auto">
          <table class="w-full text-left text-xs border-collapse">
            <thead>
              <tr
                class="border-b border-border bg-muted/40 text-muted-foreground font-medium select-none"
              >
                {#if selectMode}
                  <th class="w-10 px-3 py-2.5 text-center">
                    <input
                      type="checkbox"
                      checked={allVisibleSelected}
                      onchange={() =>
                        allVisibleSelected ? (selectedKeys = new SvelteSet()) : selectAllVisible()}
                      class="w-3.5 h-3.5 rounded border-border text-accent focus:ring-accent"
                    />
                  </th>
                {/if}
                <th class="px-3 py-2.5">{t('common.name')}</th>
                <th class="px-3 py-2.5">{t('vms.nodeCol')}</th>
                <th class="px-3 py-2.5">{t('common.status')}</th>
                <th class="px-3 py-2.5">{t('networks.forwardMode')}</th>
                <th class="px-3 py-2.5">IP</th>
                <th class="px-3 py-2.5">vCPU / RAM</th>
                <th class="px-3 py-2.5 min-w-[110px]">CPU / RAM %</th>
                <th class="px-3 py-2.5 text-right">{t('common.actions')}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-border/60">
              {#each sortedVms as vm, vi (vm.id)}
                {#if groupByNode && (vi === 0 || nodeKey(sortedVms[vi - 1]) !== nodeKey(vm))}
                  {@const gname = nodeKey(vm)}
                  <tr class="bg-muted/60" data-testid="node-group-header">
                    <th
                      scope="colgroup"
                      colspan={selectMode ? 9 : 8}
                      class="px-3 py-1.5 text-left text-xs font-semibold text-foreground"
                    >
                      <span class="inline-flex items-center gap-2">
                        <Server class="w-3 h-3" />
                        {nodeDisplay(gname)}
                        <span class="font-normal text-muted-foreground"
                          >{t('remote.list.groupCount', {
                            count: sortedVms.filter((x) => nodeKey(x) === gname).length,
                          })}</span
                        >
                        <span class="font-normal text-muted-foreground"
                          >· {healthText(healthOf(vm))}</span
                        >
                      </span>
                    </th>
                  </tr>
                {/if}
                {@const isSelected = selectedKeys.has(vm.id)}
                {@const metrics = metricsByVm[vm.id]}
                {@const cpuPts = last30(metrics?.cpu?.points)}
                {@const ramPts = last30(metrics?.ram?.points)}
                {@const cpuNow = cpuPts.length ? Math.round(cpuPts[cpuPts.length - 1].v) : 0}
                {@const ramNow = ramPts.length ? Math.round(ramPts[ramPts.length - 1].v) : 0}
                {@const primaryIp = vmIps(vm)[0]}
                {@const pinned = isPinned(vm.id)}
                <tr
                  class="group hover:bg-muted/30 transition-colors {isSelected
                    ? 'bg-accent/5'
                    : ''} cursor-pointer"
                  onclick={() => {
                    if (selectMode) {
                      const next = new SvelteSet(selectedKeys);
                      if (next.has(vm.id)) next.delete(vm.id);
                      else next.add(vm.id);
                      selectedKeys = next;
                    } else {
                      navigate(`/vms/${vm.id}`, { query: vmQuery(vm) });
                    }
                  }}
                >
                  {#if selectMode}
                    <td class="w-10 px-3 py-2.5 text-center" onclick={(e) => e.stopPropagation()}>
                      <input
                        type="checkbox"
                        checked={isSelected}
                        onchange={() => {
                          const next = new SvelteSet(selectedKeys);
                          if (next.has(vm.id)) next.delete(vm.id);
                          else next.add(vm.id);
                          selectedKeys = next;
                        }}
                        class="w-3.5 h-3.5 rounded border-border text-accent focus:ring-accent"
                      />
                    </td>
                  {/if}
                  <td class="px-3 py-2.5">
                    <div class="flex items-center gap-2">
                      <div
                        class="w-6 h-6 rounded bg-muted/80 flex items-center justify-center font-bold text-xs text-muted-foreground shrink-0 select-none"
                      >
                        {(vm.alias || vm.name).charAt(0).toUpperCase()}
                      </div>
                      <div class="min-w-0">
                        <div class="flex items-center gap-1.5 flex-wrap">
                          <span
                            class="font-semibold text-foreground truncate max-w-[180px] sm:max-w-[220px]"
                          >
                            {vm.alias || vm.name}
                          </span>
                          {#if vm.alias}
                            <span
                              class="text-[11px] text-muted-foreground font-mono truncate max-w-[100px]"
                            >
                              ({vm.name})
                            </span>
                          {/if}
                          {#if haManaged(vm)}
                            <span
                              class="shrink-0 rounded border border-warning/40 bg-warning-subtle px-1.5 py-0.5 text-[11px] font-semibold uppercase tracking-wider text-warning"
                              title={t('vms.pacemakerManaged')}
                            >
                              {t('vms.pacemakerBadge')}
                            </span>
                          {/if}
                          <span
                            class="shrink-0"
                            role="presentation"
                            onclick={(e) => e.stopPropagation()}
                            onkeydown={(e) => e.stopPropagation()}
                          >
                            <HaToggle {vm} compact onChanged={() => loadVMs()} />
                          </span>
                          {#if pinned}
                            <Icon name="pin" size={11} class="text-accent shrink-0" />
                          {/if}
                          {@render lifecycleBadges(vm)}
                          {#if vm.template}
                            <span
                              class="px-1 py-0.2 rounded text-[11px] font-semibold uppercase tracking-wider bg-warning-subtle text-warning border border-warning/30"
                            >
                              {t('vms.templateBadge')}
                            </span>
                          {/if}
                        </div>
                      </div>
                    </div>
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <VmNodeCell
                      {vm}
                      nodeLabel={nodeKey(vm)}
                      health={healthOf(vm)}
                      onToggleManaged={toggleManaged}
                    />
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <span
                      class="inline-flex items-center gap-1.5 px-2 py-0.5 rounded text-[11px] font-medium bg-muted/50 border border-border/50"
                    >
                      <span class="w-1.5 h-1.5 rounded-full {stateDotClass(vm.state)}"></span>
                      {stateLabel(vm.state)}
                    </span>
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    <span
                      class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border text-[11px] uppercase tracking-wider font-medium {computeTypeBadgeClass(
                        vm.type
                      )}"
                    >
                      {#if isContainer(vm)}
                        <Container class="w-2.5 h-2.5" />
                      {:else}
                        <Cpu class="w-2.5 h-2.5" />
                      {/if}
                      {computeTypeLabel(vm.type)}
                    </span>
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap" onclick={(e) => e.stopPropagation()}>
                    {#if vm.state === 'running' && primaryIp}
                      <button
                        type="button"
                        onclick={(e) => copyIp(primaryIp, e)}
                        class="inline-flex items-center gap-1 font-mono text-[11px] text-accent hover:text-accent-hover bg-accent/10 hover:bg-accent/20 px-1.5 py-0.5 rounded transition-colors"
                        title="{t('vms.copyIp')}: {vmIps(vm).join(', ')}"
                      >
                        {#if copiedIp === primaryIp}
                          <Check class="w-2.5 h-2.5 text-success" />
                          <span class="text-success text-[11px]">{t('vms.ipCopied')}</span>
                        {:else}
                          <span class="tnum">{primaryIp}</span>
                          <Copy class="w-2.5 h-2.5 opacity-60" />
                        {/if}
                      </button>
                    {:else}
                      <span class="text-xs text-muted-foreground/60">—</span>
                    {/if}
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap text-muted-foreground text-[11px] tnum">
                    {formatResources(t, vm)}
                  </td>
                  <td class="px-3 py-2.5 whitespace-nowrap">
                    {#if vm.state === 'running'}
                      <div class="space-y-1 w-24">
                        <div
                          class="flex items-center justify-between text-[10px] text-muted-foreground font-mono tnum"
                        >
                          <span>CPU {cpuNow}%</span>
                          <span>RAM {ramNow}%</span>
                        </div>
                        <div
                          class="h-1.5 w-full bg-muted rounded-full overflow-hidden flex gap-0.5"
                        >
                          <div
                            class="h-full bg-accent rounded-full transition duration-300"
                            style="width: {Math.min(100, Math.max(0, cpuNow))}%"
                          ></div>
                        </div>
                      </div>
                    {:else}
                      <span class="text-[11px] text-muted-foreground/50">—</span>
                    {/if}
                  </td>
                  <td
                    class="px-3 py-2.5 text-right whitespace-nowrap"
                    onclick={(e) => e.stopPropagation()}
                  >
                    <div class="inline-flex items-center gap-1 justify-end">
                      {#if vm.state === 'running'}
                        <button
                          type="button"
                          onclick={() => quickAction(vm, isContainer(vm) ? 'serial' : 'console')}
                          disabled={memberOffline(vm)}
                          class="p-1 rounded text-muted-foreground hover:text-foreground hover:bg-muted transition-colors"
                          title={t('vms.openConsole')}
                        >
                          <SquareTerminal class="w-3.5 h-3.5" />
                        </button>
                      {/if}
                      <div class="relative shrink-0">
                        <button
                          type="button"
                          aria-label={t('vms.quickActions')}
                          class="p-1 rounded-md text-muted-foreground hover:text-foreground hover:bg-muted transition-colors {menuFor ===
                          vm.id
                            ? 'bg-muted text-foreground'
                            : ''}"
                          onclick={(e) => {
                            e.stopPropagation();
                            toggleMenu(vm.id);
                          }}
                        >
                          <svg
                            class="w-4 h-4"
                            fill="currentColor"
                            viewBox="0 0 24 24"
                            aria-hidden="true"
                          >
                            <circle cx="5" cy="12" r="1.6" />
                            <circle cx="12" cy="12" r="1.6" />
                            <circle cx="19" cy="12" r="1.6" />
                          </svg>
                        </button>
                        {#if menuFor === vm.id}
                          <div
                            role="menu"
                            tabindex="-1"
                            class="absolute right-0 top-full z-50 mt-1 w-48 rounded-xl border border-border bg-popover text-popover-foreground shadow-2xl p-1 backdrop-blur-md"
                            onclick={(e) => e.stopPropagation()}
                            onkeydown={(e) => e.stopPropagation()}
                          >
                            {#if auth.canMutate()}
                              {#if haManaged(vm)}
                                <p class="w-full px-2 py-1.5 text-xs text-muted-foreground">
                                  {t('haWorkloads.lockedByHa')}
                                </p>
                              {:else if vm.state === 'shutoff' && !vm.template}
                                <button
                                  type="button"
                                  class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                                  disabled={memberOffline(vm) || quickBusy === `${vm.id}:start`}
                                  onclick={() => quickAction(vm, 'start')}
                                >
                                  {#if quickBusy === `${vm.id}:start`}<Spinner
                                      class="w-3.5 h-3.5"
                                    />{/if}
                                  <span class="w-1.5 h-1.5 rounded-full bg-success"></span>
                                  {quickBusy === `${vm.id}:start`
                                    ? t('vms.starting')
                                    : t('vms.start')}
                                </button>
                              {:else if vm.state !== 'shutoff'}
                                <button
                                  type="button"
                                  class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                                  disabled={memberOffline(vm) || quickBusy === `${vm.id}:shutdown`}
                                  onclick={() => quickAction(vm, 'shutdown')}
                                >
                                  {#if quickBusy === `${vm.id}:shutdown`}<Spinner
                                      class="w-3.5 h-3.5"
                                    />{/if}
                                  <span class="w-1.5 h-1.5 rounded-full bg-warning"></span>
                                  {t('vms.shutdown')}
                                </button>
                                <button
                                  type="button"
                                  class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted text-destructive flex items-center gap-2"
                                  disabled={memberOffline(vm) || quickBusy === `${vm.id}:forceoff`}
                                  onclick={() => quickAction(vm, 'forceoff')}
                                >
                                  {#if quickBusy === `${vm.id}:forceoff`}<Spinner
                                      class="w-3.5 h-3.5"
                                    />{/if}
                                  <span class="w-1.5 h-1.5 rounded-full bg-destructive"></span>
                                  {t('vms.forceOff')}
                                </button>
                              {/if}
                            {/if}
                            {#if !isContainer(vm)}
                              <button
                                type="button"
                                class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                                onclick={() => quickAction(vm, 'console')}
                              >
                                <Icon name="monitor" size={14} />
                                {t('vms.openConsole')}
                              </button>
                            {/if}
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              onclick={() => quickAction(vm, 'serial')}
                            >
                              <Icon name="terminal" size={14} />
                              {isContainer(vm)
                                ? t('uiText.webTerminal')
                                : t('vmDetail.serialConsole')}
                            </button>
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              onclick={() =>
                                navigate(`/vms/${vm.id}?tab=hardware`, {
                                  query: { node: vm.node },
                                })}
                            >
                              <Icon name="settings" size={14} />
                              {t('vmDetail.hardware')}
                            </button>
                            {#if !isContainer(vm)}
                              <button
                                type="button"
                                class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                                onclick={() =>
                                  navigate(`/vms/${vm.id}?tab=snapshots`, {
                                    query: { node: vm.node },
                                  })}
                              >
                                <Icon name="camera" size={14} />
                                {t('vmDetail.snapshots')}
                              </button>
                            {/if}
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              onclick={() => togglePin(vm.id)}
                            >
                              <Icon name="pin" size={14} />
                              {isPinned(vm.id) ? t('vms.unpin') : t('vms.pin')}
                            </button>
                            {#if auth.canMutate()}
                              <button
                                type="button"
                                class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                                disabled={memberOffline(vm) || quickBusy === `${vm.id}:clone`}
                                onclick={() => quickAction(vm, 'clone')}
                              >
                                {#if quickBusy === `${vm.id}:clone`}<Spinner
                                    class="w-3.5 h-3.5"
                                  />{/if}
                                <Icon name="copy" size={14} />
                                {t('vms.clone')}
                              </button>
                            {/if}
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              onclick={() => navigate(`/vms/${vm.id}`, { query: vmQuery(vm) })}
                            >
                              <Icon name="external-link" size={14} />
                              {t('vms.details')}
                            </button>
                          </div>
                        {/if}
                      </div>
                    </div>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </div>
    {:else}
      <div
        class="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 2xl:grid-cols-5 3xl:grid-cols-6 gap-3.5"
      >
        {#each sortedVms as vm, vi (vm.id)}
          {#if groupByNode && (vi === 0 || nodeKey(sortedVms[vi - 1]) !== nodeKey(vm))}
            <div
              class="col-span-full flex items-center gap-2 pt-2 text-xs font-semibold text-foreground"
              role="heading"
              aria-level="3"
              data-testid="node-group-header"
            >
              <Server class="w-3 h-3" />
              {nodeDisplay(nodeKey(vm))}
              <span class="font-normal text-muted-foreground"
                >{t('remote.list.groupCount', {
                  count: sortedVms.filter((x) => nodeKey(x) === nodeKey(vm)).length,
                })} · {healthText(healthOf(vm))}</span
              >
            </div>
          {/if}
          {@const isSelected = selectedKeys.has(vm.id)}
          {@const metrics = metricsByVm[vm.id]}
          {@const cpuPts = last30(metrics?.cpu?.points)}
          {@const ramPts = last30(metrics?.ram?.points)}
          {@const chip = provisionChip(vm.provision_method)}
          {@const pinned = isPinned(vm.id)}
          <div
            role="button"
            tabindex="0"
            draggable={vmOrder.sortMode === 'custom' && !selectMode}
            ondragstart={(e) => onCardDragStart(e, vm)}
            ondragover={(e) => onCardDragOver(e, vm)}
            ondrop={(e) => onCardDrop(e, vm)}
            ondragend={onCardDragEnd}
            onclick={() => {
              if (selectMode) {
                const next = new SvelteSet(selectedKeys);
                if (next.has(vm.id)) next.delete(vm.id);
                else next.add(vm.id);
                selectedKeys = next;
              } else {
                navigate(`/vms/${vm.id}`, { query: vmQuery(vm) });
              }
            }}
            onkeydown={(e) => {
              if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
                e.preventDefault();
                e.currentTarget.click();
              }
            }}
            aria-pressed={selectMode ? isSelected : undefined}
            class="group relative min-w-0 text-left border rounded-lg bg-card transition-[border-color,box-shadow,transform] duration-200 ease-out {menuFor ===
            vm.id
              ? 'z-50 ring-2 ring-accent/30 shadow-xl'
              : 'z-0'} {(selectMode ? isSelected : false)
              ? 'border-accent ring-1 ring-accent/40'
              : 'border-border hover:border-border-hover'} {draggedVmId === vm.id
              ? 'opacity-40'
              : ''} {dragOverVmId === vm.id
              ? dragOverAfter
                ? 'border-r-2 border-r-accent'
                : 'border-l-2 border-l-accent'
              : ''}"
          >
            <div
              class="relative overflow-hidden rounded-t-lg border-b border-border bg-muted/40 {viewMode ===
              'grid'
                ? 'aspect-video'
                : 'h-14'}"
            >
              {#if viewMode === 'grid'}
                {#if vm.cover}
                  <img src={vm.cover} alt="" class="w-full h-full object-cover" />
                {:else}
                  <div
                    class="absolute inset-0 grid place-items-center text-5xl font-semibold text-muted-foreground/60 select-none"
                    aria-hidden="true"
                  >
                    {(vm.alias || vm.name).charAt(0).toUpperCase()}
                  </div>
                {/if}
              {/if}
              <div
                class="absolute inline-flex items-center gap-2 rounded-md px-2 py-1 text-xs font-medium {viewMode ===
                'grid'
                  ? 'top-2 left-2 bg-background/95'
                  : 'top-3 left-12'}"
              >
                <span class="size-2 rounded-full {stateDotClass(vm.state)}"></span>
                {stateLabel(vm.state)}
              </div>
              {#if !selectMode}
                <button
                  type="button"
                  title={pinned ? t('vms.unpin') : t('vms.pin')}
                  aria-label={pinned ? t('vms.unpin') : t('vms.pin')}
                  onclick={(e) => {
                    e.stopPropagation();
                    togglePin(vm.id);
                  }}
                  class="absolute bottom-1.5 left-1.5 size-8 rounded-md flex items-center justify-center transition {pinned
                    ? 'bg-primary-strong text-primary-foreground'
                    : 'bg-card text-muted-foreground hover:text-foreground'}"
                >
                  <Icon name="pin" size={12} />
                </button>
              {/if}
              <!-- v1.4 Fase 4: identity badge (PLAN-LXD 5.2) — top-right,
                 shifts left of the select checkbox when in select mode -->
              <div
                class="absolute top-2 {selectMode
                  ? 'right-9'
                  : 'right-2'} inline-flex items-center gap-1 px-1.5 py-0.5 rounded border text-[11px] uppercase tracking-wider font-medium {computeTypeBadgeClass(
                  vm.type
                )}"
                title={isContainer(vm) ? t('uiText.lxc') : t('uiText.kvm')}
              >
                {#if isContainer(vm)}
                  <Container class="w-3 h-3" />
                {:else}
                  <Cpu class="w-3 h-3" />
                {/if}
                {computeTypeLabel(vm.type)}
              </div>
              {#if selectMode}
                <div
                  class="absolute top-2 right-2 w-5 h-5 rounded border-2 flex items-center justify-center transition-colors {isSelected
                    ? 'bg-accent border-accent'
                    : 'bg-black/40 border-white/70'}"
                >
                  {#if isSelected}
                    <svg
                      class="w-3 h-3 text-white"
                      fill="none"
                      stroke="currentColor"
                      stroke-width="3"
                      viewBox="0 0 24 24"
                      aria-hidden="true"
                      ><polyline
                        points="5 12 10 17 19 7"
                        stroke-linecap="round"
                        stroke-linejoin="round"
                      /></svg
                    >
                  {/if}
                </div>
              {/if}
            </div>
            <div class="p-3 space-y-2">
              <div class="flex items-center justify-between gap-2">
                <div class="flex items-center gap-1.5 min-w-0 flex-1">
                  <div
                    class="font-semibold text-base [overflow-wrap:anywhere] min-w-0"
                    title={vm.alias || vm.name}
                  >
                    {vm.alias || vm.name}
                  </div>
                  {#if haManaged(vm)}
                    <span
                      class="shrink-0 rounded border border-warning/40 bg-warning-subtle px-1.5 py-0.5 text-[11px] font-semibold uppercase tracking-wider text-warning"
                      title={t('vms.pacemakerManaged')}
                    >
                      {t('vms.pacemakerBadge')}
                    </span>
                  {/if}
                  <span
                    class="shrink-0"
                    role="presentation"
                    onclick={(e) => e.stopPropagation()}
                    onkeydown={(e) => e.stopPropagation()}
                  >
                    <HaToggle {vm} compact onChanged={() => loadVMs()} />
                  </span>
                  {@render lifecycleBadges(vm)}
                  {#if vm.template}
                    <span
                      title={t('vms.templateBadgeTitle')}
                      class="shrink-0 inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[11px] font-semibold uppercase tracking-wider border border-warning/40 bg-warning-subtle text-warning"
                    >
                      <Icon name="layers" size={9} />
                      {t('vms.templateBadge')}
                    </span>
                  {/if}
                </div>
                <div class="flex items-center gap-1.5 shrink-0">
                  {#if vm.state === 'running' && !selectMode}
                    <button
                      type="button"
                      class="inline-flex size-7 items-center justify-center rounded-md text-muted-foreground hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
                      aria-label={t('vms.openConsole') + ' · ' + (vm.alias || vm.name)}
                      title={t('vms.openConsole')}
                      disabled={memberOffline(vm)}
                      onclick={(e) => {
                        e.stopPropagation();
                        quickAction(vm, isContainer(vm) ? 'serial' : 'console');
                      }}
                    >
                      <SquareTerminal class="size-4" aria-hidden="true" />
                    </button>
                  {/if}
                  <div class="relative shrink-0">
                    <button
                      type="button"
                      aria-label={t('vms.quickActions')}
                      class="p-1 rounded-md text-muted-foreground hover:text-foreground hover:bg-muted transition-colors {menuFor ===
                      vm.id
                        ? 'bg-muted text-foreground'
                        : ''}"
                      onclick={(e) => {
                        e.stopPropagation();
                        toggleMenu(vm.id);
                      }}
                    >
                      <svg
                        class="w-4 h-4"
                        fill="currentColor"
                        viewBox="0 0 24 24"
                        aria-hidden="true"
                      >
                        <circle cx="5" cy="12" r="1.6" />
                        <circle cx="12" cy="12" r="1.6" />
                        <circle cx="19" cy="12" r="1.6" />
                      </svg>
                    </button>
                    {#if menuFor === vm.id}
                      <div
                        role="menu"
                        tabindex="-1"
                        class="absolute right-0 top-full z-50 mt-1 w-48 rounded-xl border border-border bg-popover text-popover-foreground shadow-2xl p-1 backdrop-blur-md"
                        onclick={(e) => e.stopPropagation()}
                        onkeydown={(e) => e.stopPropagation()}
                      >
                        {#if auth.canMutate()}
                          {#if haManaged(vm)}
                            <p class="w-full px-2 py-1.5 text-xs text-muted-foreground">
                              {t('haWorkloads.lockedByHa')}
                            </p>
                          {:else if vm.state === 'shutoff' && !vm.template}
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              disabled={memberOffline(vm) || quickBusy === `${vm.id}:start`}
                              onclick={() => quickAction(vm, 'start')}
                            >
                              {#if quickBusy === `${vm.id}:start`}<Spinner
                                  class="w-3.5 h-3.5"
                                />{/if}
                              <span class="w-1.5 h-1.5 rounded-full bg-success"></span>
                              {quickBusy === `${vm.id}:start` ? t('vms.starting') : t('vms.start')}
                            </button>
                          {:else if vm.state !== 'shutoff'}
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              disabled={memberOffline(vm) || quickBusy === `${vm.id}:shutdown`}
                              onclick={() => quickAction(vm, 'shutdown')}
                            >
                              {#if quickBusy === `${vm.id}:shutdown`}<Spinner
                                  class="w-3.5 h-3.5"
                                />{/if}
                              <span class="w-1.5 h-1.5 rounded-full bg-warning"></span>
                              {t('vms.shutdown')}
                            </button>
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted text-destructive flex items-center gap-2"
                              disabled={memberOffline(vm) || quickBusy === `${vm.id}:forceoff`}
                              onclick={() => quickAction(vm, 'forceoff')}
                            >
                              {#if quickBusy === `${vm.id}:forceoff`}<Spinner
                                  class="w-3.5 h-3.5"
                                />{/if}
                              <span class="w-1.5 h-1.5 rounded-full bg-destructive"></span>
                              {t('vms.forceOff')}
                            </button>
                          {/if}
                        {/if}
                        {#if !isContainer(vm)}
                          <button
                            type="button"
                            class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                            onclick={() => quickAction(vm, 'console')}
                          >
                            <Icon name="monitor" size={14} />
                            {t('vms.openConsole')}
                          </button>
                        {/if}
                        <button
                          type="button"
                          class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                          onclick={() => quickAction(vm, 'serial')}
                        >
                          <Icon name="terminal" size={14} />
                          {isContainer(vm) ? t('uiText.webTerminal') : t('vmDetail.serialConsole')}
                        </button>
                        <button
                          type="button"
                          class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                          onclick={() =>
                            navigate(`/vms/${vm.id}?tab=hardware`, { query: vmQuery(vm) })}
                        >
                          <Icon name="settings" size={14} />
                          {t('vmDetail.hardware')}
                        </button>
                        <button
                          type="button"
                          class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                          onclick={() =>
                            navigate(`/vms/${vm.id}?tab=snapshots`, { query: vmQuery(vm) })}
                        >
                          <Icon name="camera" size={14} />
                          {t('vmDetail.snapshots')}
                        </button>
                        {#if auth.canMutate()}
                          <button
                            type="button"
                            class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                            disabled={memberOffline(vm) || quickBusy === `${vm.id}:clone`}
                            onclick={() => quickAction(vm, 'clone')}
                          >
                            {#if quickBusy === `${vm.id}:clone`}<Spinner class="w-3.5 h-3.5" />{/if}
                            <Icon name="copy" size={14} />
                            {t('vms.clone')}
                          </button>
                          <button
                            type="button"
                            class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                            onclick={() => openAssignGroupForVm(vm)}
                          >
                            <Icon name="tag" size={14} />
                            {t('vms.assignToGroup')}
                          </button>
                          {#if vm.state === 'shutoff' && !isRemoteVm(vm)}
                            <button
                              type="button"
                              class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                              disabled={memberOffline(vm) || quickBusy === `${vm.id}:template`}
                              onclick={() => quickAction(vm, 'template')}
                            >
                              {#if quickBusy === `${vm.id}:template`}<Spinner
                                  class="w-3.5 h-3.5"
                                />{/if}
                              <Icon name="box" size={14} />
                              {t('vms.makeTemplateShort')}
                            </button>
                          {/if}
                        {/if}
                        {#if clusterNodes.length > 1 && auth.isAdmin() && !haManaged(vm)}
                          <button
                            type="button"
                            class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                            disabled={memberOffline(vm)}
                            onclick={() => quickAction(vm, 'migrate')}
                          >
                            <Icon name="arrowRightLeft" size={14} />
                            {t('vms.migrate')}
                          </button>
                        {/if}
                        <button
                          type="button"
                          class="w-full text-left text-sm px-2 py-1.5 rounded hover:bg-muted flex items-center gap-2"
                          onclick={() => navigate(`/vms/${vm.id}`, { query: vmQuery(vm) })}
                        >
                          <Icon name="external-link" size={14} />
                          {t('vms.details')}
                        </button>
                      </div>
                    {/if}
                  </div>
                </div>
              </div>
              <div
                class="flex items-center justify-between gap-2 text-xs text-muted-foreground tnum"
              >
                <span class="flex flex-wrap items-center gap-1.5 min-w-0">
                  <span class="whitespace-nowrap">{formatResources(t, vm)}</span>
                  {#if vmDiskGB(vm)}
                    <span class="inline-flex items-center gap-1 shrink-0">
                      <HardDrive class="w-3 h-3" />
                      {vmDiskGB(vm)} GB
                    </span>
                  {/if}
                  <!-- v1.4 Fase 4: tertiary provisioning chip (PLAN-LXD 5.2) -->
                  {#if chip}
                    <span
                      class="inline-flex items-center gap-1 shrink-0 text-muted-foreground/70"
                      title={`Provisioning: ${chip.label}`}
                    >
                      {#if chip.icon === 'cloud-cog'}
                        <CloudCog class="w-3 h-3" />
                      {:else if chip.icon === 'square-terminal'}
                        <SquareTerminal class="w-3 h-3" />
                      {:else}
                        <Box class="w-3 h-3" />
                      {/if}
                    </span>
                  {/if}
                  <VmNodeCell
                    {vm}
                    nodeLabel={nodeKey(vm)}
                    health={healthOf(vm)}
                    onToggleManaged={toggleManaged}
                  />
                  <span
                    class="inline-flex items-center gap-1 shrink-0 text-muted-foreground/70"
                    title="{t('vms.nodeCol')}: {nodeKey(vm)}{vm.pacemaker_node
                      ? ` · ${t('vms.pacemakerNode', { name: vm.pacemaker_node })}`
                      : ''}"
                  >
                    {#if vm.pacemaker_node}
                      <span class="text-[10px] font-mono text-muted-foreground"
                        >({vm.pacemaker_node})</span
                      >
                    {/if}
                  </span>
                </span>
              </div>
              {#if vm.state === 'running' && !selectMode && vmIps(vm).length}
                {@const primaryIp = vmIps(vm)[0]}
                <button
                  type="button"
                  onclick={(e) => copyIp(primaryIp, e)}
                  class="group/ip inline-flex items-center gap-1 font-mono text-xs text-accent hover:text-accent-hover bg-accent/10 hover:bg-accent/20 px-1.5 py-0.5 rounded transition-colors"
                  title="{t('vms.copyIp')}: {vmIps(vm).join(', ')}"
                >
                  {#if copiedIp === primaryIp}
                    <Check class="w-2.5 h-2.5 text-success" />
                    <span class="text-success">{t('vms.ipCopied')}</span>
                  {:else}
                    <span class="break-all text-left">{primaryIp}</span>
                    <Copy
                      class="w-2.5 h-2.5 opacity-60 group-hover/ip:opacity-100 transition-opacity"
                    />
                  {/if}
                </button>
              {/if}
              {#if vm.state === 'running' && (cpuPts.length > 0 || ramPts.length > 0)}
                {@const cpuNow = cpuPts.length ? cpuPts[cpuPts.length - 1].v : 0}
                {@const ramNow = ramPts.length ? ramPts[ramPts.length - 1].v : 0}
                {#if gaugeStyle.mode === 'radial'}
                  <!-- Rings read faster across a grid of cards; the
                     sparkline history stays available on the detail
                     page, so it's dropped here to keep the card compact. -->
                  <div
                    class="flex items-center justify-around gap-2 pt-1.5 border-t border-border/50"
                  >
                    <Gauge value={cpuNow} label={t('vms.cpu')} size={46} />
                    <Gauge value={ramNow} label={t('common.ram')} size={46} />
                  </div>
                {:else}
                  <div
                    class="grid grid-cols-1 sm:grid-cols-2 gap-2 pt-1.5 border-t border-border/50"
                  >
                    <div>
                      <Gauge value={cpuNow} label={t('vms.cpu')} variant="linear" />
                      <Chart
                        points={cpuPts}
                        yMax={100}
                        width={80}
                        height={18}
                        strokeWidth={1}
                        fillOpacity={0.2}
                      />
                    </div>
                    <div>
                      <Gauge value={ramNow} label={t('common.ram')} variant="linear" />
                      <Chart
                        points={ramPts}
                        yMax={100}
                        width={80}
                        height={18}
                        strokeWidth={1}
                        fillOpacity={0.2}
                        color="var(--success)"
                      />
                    </div>
                  </div>
                {/if}
              {/if}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  {/if}
</div>

<!-- Delete confirmation -->
<ConfirmDialog
  bind:open={confirmDeleteOpen}
  title={t('vms.deleteConfirmTitle', { name: confirmDeleteVm?.name || '' })}
  description={t('vms.deleteConfirmDesc')}
  confirmLabel={t('common.delete')}
  variant="destructive"
  loading={confirmDeleteLoading}
  onConfirm={doDelete}
/>

<!-- Migrate (cluster) -->
<Dialog.Root bind:open={migrateOpen}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vms.migrateTitle', { name: migrateVm?.name || '' })}</Dialog.Title>
      <Dialog.Description>{t('vms.migrateDesc')}</Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3">
      <div class="space-y-1">
        <label for="migrate-destination" class="block text-xs font-semibold text-foreground"
          >{t('vms.migrateDest')}</label
        >
        <select id="migrate-destination" bind:value={migrateDest} class="input w-full min-h-11">
          {#each migrationTargets(clusterNodes, migrateVm, localNodeName) as n (n.id || n.name)}
            <option value={n.name}>{n.name === 'local' ? t('vms.localNode') : n.name}</option>
          {/each}
        </select>
      </div>
      <label class="flex min-h-11 items-center gap-2 text-sm cursor-pointer select-none">
        <input
          type="checkbox"
          bind:checked={migrateLive}
          disabled={migrateVm?.state === 'shutoff'}
          class="w-4 h-4 rounded border-border"
        />
        <span>{t('vms.migrateLive')}</span>
      </label>
      <div class="space-y-1">
        <label class="flex min-h-11 items-center gap-2 text-sm cursor-pointer select-none">
          <input
            type="checkbox"
            bind:checked={migrateSharedStorage}
            class="w-4 h-4 mt-0.5 rounded border-border"
          />
          <span>{t('vms.migrateSharedStorage')}</span>
        </label>
        <p class="pl-6 text-xs text-muted-foreground">{t('vms.migrateSharedStorageDesc')}</p>
      </div>
    </div>
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={() => (migrateOpen = false)} disabled={migrateBusy}>
        {t('common.cancel')}
      </Button>
      <Button
        variant="default"
        onclick={doMigrate}
        disabled={migrateBusy || !migrateDest || (!migrateLive && !migrateSharedStorage)}
      >
        {#if migrateBusy}<Spinner size="xs" class="mr-1" />{/if}
        {t('vms.migrate')}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Bulk action confirmation -->
<ConfirmDialog
  bind:open={confirmBulkOpen}
  title={confirmBulkAction === 'delete'
    ? t('vms.bulkDeleteTitle')
    : confirmBulkAction
      ? t(`vms.bulkConfirm.${confirmBulkAction}`, { n: selectedKeys.size })
      : ''}
  description={confirmBulkAction === 'delete'
    ? t('vms.bulkDeleteDesc', {
        names: vms
          .filter((v) => selectedKeys.has(v.id))
          .map((v) => v.alias || v.name)
          .join(', '),
      })
    : {
        start: t('vms.bulkStartDesc'),
        shutdown: t('vms.bulkShutdownDesc'),
        reboot: t('vms.bulkRebootDesc'),
        suspend: t('vms.bulkSuspendDesc'),
        resume: t('vms.bulkResumeDesc'),
        forceoff: t('vms.bulkForceoffDesc'),
      }[confirmBulkAction] || ''}
  confirmLabel={confirmBulkAction === 'delete' ? t('vms.deleteAll') : t('vms.apply')}
  variant={confirmBulkAction === 'delete' ? 'destructive' : 'default'}
  loading={confirmBulkLoading}
  onConfirm={doBulk}
/>

<!-- Group assignment dialog -->
<VmAssignGroupModal
  bind:open={showAssignGroup}
  selectedCount={selectedKeys.size}
  {groups}
  onAssign={async (names) => {
    assignGroupNames = new Set(names);
    await doAssignGroup();
  }}
  onManageGroups={openManageGroups}
/>

<!-- Import dialog -->
<VmImportModal
  bind:open={showImport}
  pools={importPools}
  {importing}
  progress={importProgress}
  phase={importPhase}
  error={importError}
  onImport={async (payload) => {
    importFile = payload.file;
    importName = payload.name;
    importPool = payload.pool;
    await doImport();
  }}
/>

<!-- Import LXC dialog -->
<VmImportLxcModal
  bind:open={showImportLxc}
  pools={importLxcPools}
  {networks}
  importing={importingLxc}
  progress={importProgressLxc}
  phase={importPhaseLxc}
  error={importErrorLxc}
  onImport={async (payload) => {
    importLxcFile = payload.file;
    importLxcName = payload.name;
    importLxcPool = payload.pool;
    importLxcNetwork = payload.network;
    importLxcNetMode = payload.netMode || 'keep';
    importLxcNetIp = payload.netIp || '';
    importLxcNetGw = payload.netGw || '';
    importLxcKeepMac = Boolean(payload.keepMac);
    await doImportLxc();
  }}
/>

<!-- Instantiate template dialog -->
<VmInstantiateModal
  bind:open={showInstantiate}
  templates={instTemplates}
  netOptions={instNetOptions}
  poolOptions={instPoolOptions}
  hasRemoteNodes={remoteNodes.some((node) => node.type !== 'local')}
  saving={instSaving}
  onInstantiate={async (payload) => {
    instTemplateId = payload.templateId;
    instName = payload.name;
    instNet = payload.net;
    instPool = payload.pool;
    instLinked = payload.linked;
    instCI = payload.ci;
    instCIUser = payload.ciUser;
    instCIPassword = payload.ciPassword;
    instCISudoNoPassword = payload.ciSudoNoPassword;
    instCIKey = payload.ciKey;
    instCIHostname = payload.ciHostname;
    await doInstantiate();
  }}
/>

<!-- Community appliances dialog -->
<Dialog.Root bind:open={showAppliances}>
  <Dialog.Content class="sm:max-w-2xl">
    <Dialog.Header>
      <Dialog.Title>{t('vms.appliancesTitle')}</Dialog.Title>
      <Dialog.Description>{t('vms.appliancesDesc')}</Dialog.Description>
    </Dialog.Header>

    {#if auth.isAdmin() && !appDeploying}
      <div class="mb-3 flex justify-end">
        <Button size="sm" variant="outline" onclick={openAppCreate}>
          <Plus class="w-3.5 h-3.5 mr-1.5" />
          {t('uiText.addApp')}
        </Button>
      </div>
    {/if}

    {#if appDeploying}
      <div class="space-y-3 border border-border rounded-lg p-4 bg-background">
        <div class="flex items-center gap-2 text-sm font-medium">
          <Spinner size="xs" />
          {t('vms.deployingAppliance', { name: appDeploying.name })}
        </div>
        {#if appDeploying.status !== 'error'}
          <ProgressBar
            value={appDeploying.status === 'downloading' || appDeploying.status === 'processing'
              ? appDeploying.pct
              : undefined}
            label={appDeploying.status === 'queued'
              ? t('vms.deployQueued')
              : appDeploying.status === 'downloading'
                ? t('vms.deployDownloading')
                : appDeploying.status === 'processing'
                  ? t('vms.deployProcessing')
                  : ''}
            showValue
          />
        {:else}
          <p class="text-sm text-destructive">{appDeploying.error}</p>
        {/if}
      </div>
    {:else}
      <div class="max-h-[60vh] overflow-y-auto pr-1 space-y-4">
        {#if appliances.length === 0}
          <p class="text-sm text-muted-foreground">{t('vms.noAppliances')}</p>
        {:else}
          {#each applianceGroups(appliances) as group (group.category)}
            {@const CatIcon = categoryIcon(group.category)}
            <div>
              <div
                class="flex items-center gap-1.5 text-xs font-medium uppercase tracking-wider text-muted-foreground mb-2"
              >
                <CatIcon class="w-3.5 h-3.5" />
                {t('vms.cat_' + group.category)}
              </div>
              <div class="space-y-2">
                {#each group.items as app (app.id)}
                  <div class="border border-border rounded-lg p-3 bg-background">
                    <div class="flex items-start justify-between gap-3">
                      <div class="min-w-0 flex-1">
                        <div class="text-sm font-medium">{app.name}</div>
                        <div class="text-xs text-muted-foreground mt-0.5">{app.description}</div>
                        <div class="flex flex-wrap gap-1.5 mt-2">
                          {#if app.category === 'app'}
                            <span
                              class="text-[10px] px-1.5 py-0.5 rounded bg-accent/10 text-accent border border-accent/30"
                              >App</span
                            >
                          {/if}
                          <span
                            class="text-[10px] px-1.5 py-0.5 rounded bg-muted text-muted-foreground"
                            >{app.vcpus} vCPU · {app.ram_mb} MB · {app.disk_gb} GB</span
                          >
                          {#if app.size_bytes}
                            <span
                              class="text-[10px] px-1.5 py-0.5 rounded bg-muted text-muted-foreground tnum"
                              >{fmtBytes(app.size_bytes)}</span
                            >
                          {/if}
                          {#if app.cloud_init_supported}
                            <span
                              class="text-[10px] px-1.5 py-0.5 rounded bg-success/10 text-success"
                              >cloud-init</span
                            >
                          {/if}
                        </div>
                        {#if app.notes}
                          <p class="text-[11px] text-muted-foreground mt-1.5">{app.notes}</p>
                        {/if}
                        {#if app.cloud_init_supported}
                          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 mt-2">
                            <div>
                              <label
                                for={'appuser-' + app.id}
                                class="text-[11px] text-muted-foreground"
                                >{t('login.username')}</label
                              >
                              <Input
                                id={'appuser-' + app.id}
                                type="text"
                                class="w-full"
                                placeholder="webkvm"
                                bind:value={appCIUsers[app.id]}
                              />
                            </div>
                            <div>
                              <label
                                for={'apppass-' + app.id}
                                class="text-[11px] text-muted-foreground"
                                >{t('common.password')}</label
                              >
                              <div class="relative">
                                <Input
                                  id={'apppass-' + app.id}
                                  type={showAppPass[app.id] ? 'text' : 'password'}
                                  minlength="6"
                                  class="w-full pr-10"
                                  placeholder={t('vmCreate.cloudInitPasswordPlaceholder')}
                                  bind:value={appCIPasswords[app.id]}
                                />
                                <button
                                  type="button"
                                  onclick={() => (showAppPass[app.id] = !showAppPass[app.id])}
                                  class="absolute right-2 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground p-1 rounded"
                                  aria-label={showAppPass[app.id]
                                    ? t('login.hidePassword')
                                    : t('login.showPassword')}
                                  aria-pressed={showAppPass[app.id] || false}
                                >
                                  {#if showAppPass[app.id]}
                                    <EyeOff class="w-4 h-4" />
                                  {:else}
                                    <Eye class="w-4 h-4" />
                                  {/if}
                                </button>
                              </div>
                            </div>
                          </div>
                          <label class="flex items-center gap-2 text-xs mt-2">
                            <input
                              type="checkbox"
                              checked={appCISudoNoPassword[app.id] ?? false}
                              onchange={(e) =>
                                (appCISudoNoPassword[app.id] = e.currentTarget.checked)}
                              class="w-4 h-4 rounded border-border"
                            />
                            {t('vmCreate.cloudInitSudoNoPassword')}
                          </label>
                          <p class="text-[10px] text-muted-foreground mt-1">
                            {t('uiText.ciHint')}
                          </p>
                        {/if}
                      </div>
                      <div class="flex flex-col items-end gap-1.5 shrink-0">
                        <div class="flex items-center gap-1.5">
                          <label
                            for={'appnet-' + app.id}
                            class="text-[11px] text-muted-foreground whitespace-nowrap"
                            >{t('vmDetail.networkLabel')}</label
                          >
                          <select
                            id={'appnet-' + app.id}
                            bind:value={appNets[app.id]}
                            class="input w-36"
                          >
                            {#if appNetOptions(app).length === 0}
                              <option value="default">default</option>
                            {/if}
                            {#each appNetOptions(app) as n (n.name)}
                              <option value={n.name}>{netDisplay(n)}</option>
                            {/each}
                          </select>
                        </div>
                        <div class="flex items-center gap-1.5">
                          <Label
                            for={'appname-' + app.id}
                            class="text-[11px] text-muted-foreground whitespace-nowrap"
                            >{t('vms.vmNameShort')}</Label
                          >
                          <Input
                            id={'appname-' + app.id}
                            type="text"
                            class="w-40"
                            bind:value={appNames[app.id]}
                          />
                        </div>
                        <Button size="sm" onclick={() => openDeployConfirm(app)}>
                          <Download class="w-3.5 h-3.5 mr-1.5" />
                          {t('vms.installAppliance')}
                        </Button>
                        {#if auth.canMutate()}
                          <button
                            type="button"
                            onclick={() => openViewScript(app)}
                            class="p-1.5 text-muted-foreground hover:text-foreground hover:bg-muted rounded-md transition-colors"
                            title={t('vms.viewProvisionScript')}
                          >
                            <FileCode2 class="w-3.5 h-3.5" />
                          </button>
                        {/if}
                        {#if auth.isAdmin()}
                          <div class="flex items-center gap-1">
                            <button
                              type="button"
                              onclick={() => openAppEdit(app)}
                              class="p-1.5 text-muted-foreground hover:text-foreground hover:bg-muted rounded-md transition-colors"
                              aria-label={t('appstore.editAppliance', { id: app.name })}
                              title={t('appstore.editAppliance', { id: app.name })}
                            >
                              <Pencil class="w-3.5 h-3.5" />
                            </button>
                            <button
                              type="button"
                              onclick={() => askDeleteApp(app)}
                              class="p-1.5 text-muted-foreground hover:text-destructive hover:bg-destructive/10 rounded-md transition-colors"
                              aria-label={t('appstore.deleteAppliance')}
                              title={t('appstore.deleteAppliance')}
                            >
                              <Trash2 class="w-3.5 h-3.5" />
                            </button>
                          </div>
                        {/if}
                      </div>
                    </div>
                  </div>
                {/each}
              </div>
            </div>
          {/each}
        {/if}
      </div>
    {/if}
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => (showAppliances = false)}
        disabled={appDeploying?.status === 'downloading' ||
          appDeploying?.status === 'processing' ||
          appDeploying?.status === 'queued'}
      >
        {t('common.close')}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Manage Groups dialog -->
<ManageGroupsDialog bind:open={showManageGroups} {groups} {palette} onChanged={onGroupsChanged} />

<!-- Appliance editor (create / edit) -->
<Dialog.Root bind:open={showAppEditor}>
  <Dialog.Content class="sm:max-w-lg">
    <Dialog.Header>
      <Dialog.Title>
        {appEditorMode === 'create'
          ? t('appstore.addAppliance')
          : t('appstore.editAppliance', { id: appEditId })}
      </Dialog.Title>
      <Dialog.Description>
        {appEditorMode === 'create'
          ? t('appstore.addApplianceDesc')
          : t('appstore.editApplianceDesc')}
      </Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3">
      {#if appEditorMode === 'create'}
        <div>
          <label for="app-id" class="text-xs font-medium text-muted-foreground"
            >{t('appstore.applianceId')}</label
          >
          <Input id="app-id" bind:value={appForm.id} placeholder="ubuntu-24.04" class="w-full" />
        </div>
      {/if}
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label for="app-name" class="text-xs font-medium text-muted-foreground"
            >{t('appstore.applianceName')}</label
          >
          <Input
            id="app-name"
            bind:value={appForm.name}
            placeholder="Ubuntu Server"
            class="w-full"
          />
        </div>
        <div>
          <label for="app-cat" class="text-xs font-medium text-muted-foreground"
            >{t('appstore.applianceCategory')}</label
          >
          <select id="app-cat" bind:value={appForm.category} class="input w-full">
            <option value="cloud">{t('uiText.catCloud')}</option>
            <option value="nas">{t('uiText.catNas')}</option>
            <option value="router">{t('uiText.catRouter')}</option>
            <option value="home">{t('uiText.catHome')}</option>
            <option value="app">{t('uiText.catApp')}</option>
          </select>
        </div>
      </div>
      <div>
        <label for="app-url" class="text-xs font-medium text-muted-foreground"
          >{t('appstore.applianceUrl')}</label
        >
        <Input
          id="app-url"
          bind:value={appForm.url}
          placeholder="https://cloud-images.ubuntu.com/..."
          class="w-full font-mono text-xs"
        />
      </div>
      <div>
        <label for="app-desc" class="text-xs font-medium text-muted-foreground"
          >{t('appstore.applianceDescription')}</label
        >
        <Input id="app-desc" bind:value={appForm.description} class="w-full" />
      </div>
      <div class="rounded-lg border border-border/80 bg-muted/20 p-3 space-y-2">
        <div class="flex items-center justify-between mb-1">
          <label for="app-script" class="text-xs font-semibold flex items-center gap-1.5">
            <FileCode2 class="w-4 h-4" />
            {t('appstore.applianceProvisionScript')}
          </label>
          {#if appEditorMode === 'edit' && appIsBuiltin && appScript !== ''}
            <button
              type="button"
              class="text-xs underline text-muted-foreground hover:text-foreground"
              onclick={restoreOriginalScript}
              title={t('appstore.applianceRestoreOriginalHint')}
            >
              {t('appstore.applianceRestoreOriginal')}
            </button>
          {/if}
        </div>
        {#if appScriptLoading}
          <div class="h-32 flex items-center justify-center"><Spinner size="sm" /></div>
        {:else}
          <textarea
            id="app-script"
            bind:value={appScript}
            oninput={scriptInputHandler}
            rows="12"
            spellcheck="false"
            placeholder={`#!/bin/bash
set -e
${t('vms.installCommandsPlaceholder')}`}
            class="input w-full font-mono text-[11px] leading-snug"
          ></textarea>
        {/if}
        <p class="text-[11px] text-muted-foreground leading-relaxed">
          {t('appstore.applianceProvisionHint')}
        </p>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <div>
          <label for="app-format" class="text-xs font-medium text-muted-foreground"
            >{t('appstore.applianceFormat')}</label
          >
          <select id="app-format" bind:value={appForm.format} class="input w-full">
            <option value="qcow2">qcow2</option>
            <option value="raw">raw</option>
          </select>
        </div>
        <div>
          <label for="app-compression" class="text-xs font-medium text-muted-foreground"
            >{t('appstore.applianceCompression')}</label
          >
          <select id="app-compression" bind:value={appForm.compression} class="input w-full">
            <option value="none">none</option>
            <option value="gz">gz</option>
            <option value="xz">xz</option>
            <option value="bz2">bz2</option>
          </select>
        </div>
        <div>
          <span class="text-xs font-medium text-muted-foreground block"
            >{t('appstore.applianceCloudInit')}</span
          >
          <label class="flex items-center gap-2 text-sm mt-1.5 cursor-pointer">
            <input
              type="checkbox"
              bind:checked={appForm.cloud_init_supported}
              class="w-4 h-4 rounded border-border"
            />
            {t('appstore.applianceSupported')}
          </label>
        </div>
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <div>
          <label for="app-vcpus" class="text-xs font-medium text-muted-foreground"
            >{t('common.vcpu')}</label
          >
          <Input id="app-vcpus" type="number" bind:value={appForm.vcpus} class="w-full" />
        </div>
        <div>
          <label for="app-ram" class="text-xs font-medium text-muted-foreground"
            >{t('common.ram')} (MB)</label
          >
          <Input id="app-ram" type="number" bind:value={appForm.ram_mb} class="w-full" />
        </div>
        <div>
          <label for="app-disk" class="text-xs font-medium text-muted-foreground"
            >{t('common.size')} (GB)</label
          >
          <Input id="app-disk" type="number" bind:value={appForm.disk_gb} class="w-full" />
        </div>
      </div>
      <div>
        <label for="app-notes" class="text-xs font-medium text-muted-foreground"
          >{t('appstore.applianceNotes')}</label
        >
        <Input id="app-notes" bind:value={appForm.notes} class="w-full" />
      </div>
      {#if appEditorError}
        <p class="text-sm text-destructive">{appEditorError}</p>
      {/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={() => (showAppEditor = false)} disabled={appSaving}>
        {t('common.cancel')}
      </Button>
      <Button onclick={saveAppliance} disabled={appSaving}>
        {#if appSaving}<Spinner size="sm" color="text-white" />{:else}{t('common.save')}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Appliance delete (double confirmation) -->
<Dialog.Root bind:open={showAppDelete}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('appstore.deleteAppliance')}</Dialog.Title>
      <Dialog.Description>
        {t('appstore.deleteApplianceConfirm', { name: appDeleteTarget?.name || '' })}
      </Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3">
      {#if appDeleteTarget?.builtin}
        <p class="text-sm text-destructive">
          {t('uiText.deleteBuiltin')}
        </p>
      {:else}
        <p class="text-sm text-muted-foreground">
          {t('uiText.deleteForGood')}
        </p>
      {/if}
      <p class="text-xs text-muted-foreground">
        {t('uiText.deleteStep', { step: appDeleteStep })}
      </p>
      <Input bind:value={appDeleteText} placeholder={appDeleteTarget?.name} class="w-full" />
      {#if appDeleteError}
        <p class="text-sm text-destructive">{appDeleteError}</p>
      {/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={() => (showAppDelete = false)} disabled={appDeleting}>
        {t('common.cancel')}
      </Button>
      <Button
        variant="destructive"
        onclick={confirmDeleteApp}
        disabled={appDeleting || appDeleteText.trim() !== appDeleteTarget?.name}
      >
        {#if appDeleting}<Spinner size="sm" color="text-white" />{:else}{t('common.delete')}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<!-- Confirm appliance deployment: name + network + CI summary -->
<Dialog.Root bind:open={showDeployConfirm}>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vms.installAppliance')}: {deployApp?.name || ''}</Dialog.Title>
      <Dialog.Description>{t('vms.appliancesDesc')}</Dialog.Description>
    </Dialog.Header>
    {#if deployApp}
      <div class="space-y-3">
        <div class="space-y-1.5">
          <Label for="deploy-name">{t('vms.vmNameShort')}</Label>
          <Input id="deploy-name" bind:value={appNames[deployApp.id]} placeholder={deployApp.id} />
        </div>
        <div class="space-y-1.5">
          <Label for="deploy-net">{t('vmDetail.networkLabel')}</Label>
          <select id="deploy-net" bind:value={appNets[deployApp.id]} class="input w-full">
            {#if appNetOptions(deployApp).length === 0}
              <option value="default">default</option>
            {/if}
            {#each appNetOptions(deployApp) as n (n.name)}
              <option value={n.name}>{netDisplay(n)}</option>
            {/each}
          </select>
        </div>
        <div class="space-y-1.5">
          <Label for="deploy-pool">{t('vms.deployPool')}</Label>
          <select
            id="deploy-pool"
            bind:value={appPools[deployApp.id]}
            class="input w-full"
            disabled={deployPools.length === 0}
          >
            {#if deployPools.length === 0}
              <option value="">{t('vms.deployPoolDefault')}</option>
            {/if}
            {#each deployPools as p (p.name)}
              <option value={p.name}>{p.name}</option>
            {/each}
          </select>
        </div>
        {#if deployApp.cloud_init_supported}
          <div class="rounded-lg border border-border p-3 text-xs space-y-1">
            <div class="font-medium text-muted-foreground">cloud-init</div>
            <div class="flex justify-between gap-2">
              <span class="text-muted-foreground">{t('vmCreate.cloudInitUser')}</span>
              <span class="font-mono">{appCIUsers[deployApp.id] || '—'}</span>
            </div>
            <div class="flex justify-between gap-2">
              <span class="text-muted-foreground">{t('common.password')}</span>
              <span class="font-mono">{appCIPasswords[deployApp.id] ? '••••••' : '—'}</span>
            </div>
          </div>
        {/if}
      </div>
    {/if}
    <Dialog.Footer class="gap-2">
      <Button
        variant="outline"
        onclick={() => {
          showDeployConfirm = false;
          deployApp = null;
        }}
      >
        {t('common.cancel')}
      </Button>
      <Button
        disabled={deployBusy}
        onclick={() => deployAppliance(deployApp, appNames[deployApp.id]?.trim() || '')}
      >
        {#if deployBusy}<Spinner size="sm" color="text-white" />{:else}{t(
            'vms.installAppliance'
          )}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<ErrorModal bind:open={showAppError} title={appErrorTitle} message={appErrorMessage} />

<CredentialsModal
  bind:open={showAppCreds}
  info={appCreds}
  onClose={() => {
    showAppCreds = false;
    if (pendingNavId) {
      navigate('/vms/' + pendingNavId);
      pendingNavId = null;
    }
  }}
/>

<Dialog.Root bind:open={showScriptView}>
  <Dialog.Content class="sm:max-w-3xl">
    <Dialog.Header>
      <Dialog.Title>
        {t('vms.scriptTitle')}{viewScriptApp ? ` — ${viewScriptApp.name || viewScriptApp.id}` : ''}
      </Dialog.Title>
      <Dialog.Description>
        {t('vms.scriptDesc')}
      </Dialog.Description>
    </Dialog.Header>
    <pre
      class="max-h-[55vh] overflow-auto rounded-lg border border-border bg-muted/50 p-4 text-[11px] font-mono leading-snug whitespace-pre-wrap">{viewScriptText}</pre>
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={() => (showScriptView = false)}>{t('common.close')}</Button
      >
      {#if auth.isAdmin() && viewScriptApp}
        <Button
          onclick={() => {
            showScriptView = false;
            openAppEdit(viewScriptApp);
          }}
        >
          <Pencil class="w-3.5 h-3.5 mr-1.5" />
          {t('common.edit')}
        </Button>
      {/if}
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>
