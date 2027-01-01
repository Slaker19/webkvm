<script>
  import { onMount } from 'svelte';
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { navigate } from '$lib/router.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import * as Card from '$lib/components/ui/card';
  import Alert from '$lib/components/Alert.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import IncusMemberOps from '$lib/components/IncusMemberOps.svelte';
  import { haWorkloads, refreshHaWorkloads } from '$lib/stores/haWorkloads.svelte.js';
  import { isHaManaged } from '$lib/utils/haWorkloads.js';
  import {
    isRemoteVm,
    isSharedIncusPool,
    instanceRootPool,
    vmUsesSharedStorage,
    remoteErrorText,
  } from '$lib/utils/remoteRoutes.js';
  import { vmNodeName, withoutSelfDuplicates } from '$lib/utils/nodes.js';

  let vms = $state([]);
  let nodes = $state([]);
  let pools = $state([]);
  let networks = $state([]);
  let nodePools = $state({});
  let nodeNetworks = $state({});
  let incusMembers = $state([]);
  let haModule = $state(null);
  let loading = $state(true);
  let loadError = $state('');

  let search = $state('');
  let filterNode = $state('all');
  let filterType = $state('all');
  let filterState = $state('all');

  let selectedKeys = $state([]);
  let destTarget = $state('');
  let kvmLive = $state(true);
  let kvmMoveToShared = $state(true);
  let incusAutoStopRestart = $state(false);
  let allowStorageStop = $state(false);
  let incusLive = $state(false);

  let runningBatch = $state(false);
  let rowStatus = $state({});

  const localNodeName = $derived(
    nodes.find((n) => n.type === 'local' || n.id === 'local')?.name || 'local'
  );

  const sharedNetfsPools = $derived(
    pools.filter((p) => String(p.type || '').toLowerCase() === 'netfs')
  );
  const defaultSharedNetfs = $derived(sharedNetfsPools[0] || null);
  const defaultSharedNetfsName = $derived(defaultSharedNetfs?.name || '');

  const haEnabled = $derived(!!haModule?.enabled);

  function vmKey(vm) {
    return `${vm.hypervisor || 'kvm'}:${vm.node || localNodeName}:${vm.id}`;
  }

  function vmCurrentNode(vm) {
    return vmNodeName(vm, nodes, localNodeName);
  }

  function nodeIp(nodeName) {
    const m = incusMembers.find((x) => x.name === nodeName);
    if (m?.url) {
      const match = String(m.url).match(/https?:\/\/([^:/]+)/);
      if (match) return match[1];
    }
    const n = nodes.find((x) => x.name === nodeName);
    if (n?.uri) {
      const match = String(n.uri).match(/@([^:/]+)/);
      if (match) return match[1];
    }
    return '';
  }

  function poolsForNode(nodeName) {
    if (!nodeName || nodeName === localNodeName) return pools;
    return nodePools[nodeName] || pools;
  }

  function netsForNode(nodeName) {
    if (!nodeName || nodeName === localNodeName) return networks;
    return nodeNetworks[nodeName] || [];
  }

  function hasNetworkOnNode(netName, nodeName, isIncus) {
    if (!netName) return true;
    const list = netsForNode(nodeName);
    const found = list.find(
      (n) => n.name === netName || n.bridge === netName || n.interface === netName
    );
    if (found) {
      if (!isIncus && found.type === 'nat' && found.active === false) return false;
      return true;
    }
    // Remote /api/networks?node= only lists libvirt virtual networks (not host
    // bridges like br0), so also check if any workload on nodeName uses it.
    if (
      vms.some(
        (v) =>
          vmCurrentNode(v) === nodeName &&
          Array.isArray(v.networks) &&
          v.networks.some((nic) => (nic.source || nic.network || nic.bridge) === netName)
      )
    ) {
      return true;
    }

    return false;
  }

  function vmDiskDetails(vm) {
    const srcNode = vmCurrentNode(vm);
    const srcPools = poolsForNode(srcNode);
    if (vm.hypervisor === 'incus') {
      const rp = instanceRootPool(vm, srcPools);
      const name = rp?.name || vm.disks?.[0]?.pool || 'webkvm-incus';
      const path = rp?.path || `/opt/webkvm/pools/${name}`;
      const shared = isSharedIncusPool(rp);
      return { name, path, shared, isos: [] };
    }
    const disks = Array.isArray(vm.disks) ? vm.disks : [];
    const hardDisks = disks.filter((d) => d.device !== 'cdrom');
    const isos = disks.filter((d) => d.device === 'cdrom' && (d.source || d.path));
    const srcPath = String(hardDisks[0]?.source || hardDisks[0]?.path || '');
    const match = srcPools.find(
      (p) => p.path && srcPath.startsWith(String(p.path).replace(/\/+$/, '') + '/')
    );
    const shared = vmUsesSharedStorage(vm, srcPools);
    return {
      name: match?.name || (shared ? 'netfs' : 'local'),
      path: srcPath || match?.path || '—',
      shared,
      isos: isos.map((d) => d.source || d.path),
    };
  }

  function vmRoutePlan(vm) {
    const srcNode = vmCurrentNode(vm);
    const dstNode = destTarget;
    const srcIp = nodeIp(srcNode);
    const dstIp = nodeIp(dstNode);
    const disk = vmDiskDetails(vm);
    const isIncus = vm.hypervisor === 'incus';
    const isRun = vm.state === 'running' || vm.state === 'paused';
    const ha = isHaManaged(vm, haWorkloads.workloads);

    const nics = (Array.isArray(vm.networks) ? vm.networks : []).map((nic, idx) => {
      const br = nic.source || nic.network || nic.bridge || '—';
      const okOnDest = dstNode ? hasNetworkOnNode(br, dstNode, isIncus) : true;
      return {
        name: nic.name || `nic${idx}`,
        bridge: br,
        mac: nic.mac || '',
        okOnDest,
      };
    });

    let destDiskPath = disk.path;
    let destPoolName = disk.name;
    const steps = [];
    let blockedReason = '';

    if (dstNode && srcNode === dstNode) {
      blockedReason = t('clusterMove.alreadyOnTarget');
    } else if (ha) {
      steps.push(t('clusterMove.planHa'));
    } else if (isIncus) {
      const dstPools = poolsForNode(dstNode);
      const dstPoolObj = dstPools.find((p) => p.name === disk.name);
      destPoolName = dstPoolObj?.name || disk.name;
      destDiskPath = dstPoolObj?.path || disk.path;
      const canLive = vm.type === 'vm' && disk.shared && incusLive;
      if (isRun && !canLive) {
        if (incusAutoStopRestart && vm.state === 'running') {
          steps.push(
            t('clusterMove.planStop'),
            t('clusterMove.planTransfer'),
            t('clusterMove.planStart')
          );
        } else {
          blockedReason = t('remote.move.mustStop');
        }
      } else {
        steps.push(canLive ? t('clusterMove.planLive') : t('clusterMove.planTransfer'));
      }
    } else {
      // KVM
      const dstPools = poolsForNode(dstNode);
      const dstShared = dstPools.find((p) => p.name === defaultSharedNetfsName);
      const willMoveStorage =
        !isRun && !disk.shared && kvmMoveToShared && !!defaultSharedNetfsName && !isRemoteVm(vm);
      if (willMoveStorage) {
        const fileName = disk.path.split('/').pop() || `${vm.name}.qcow2`;
        const sharedBase = (
          dstShared?.path ||
          defaultSharedNetfs?.path ||
          '/mnt/kvm-shared'
        ).replace(/\/+$/, '');
        destPoolName = defaultSharedNetfsName;
        destDiskPath = `${sharedBase}/${fileName}`;
        steps.push(
          t('clusterMove.planMoveStorage', { pool: defaultSharedNetfsName }),
          t('clusterMove.planOfflineMigrate')
        );
      } else if (isRun) {
        if (!kvmLive) blockedReason = t('remote.move.mustStop');
        steps.push(
          kvmLive
            ? disk.shared
              ? t('clusterMove.planLiveShared')
              : t('clusterMove.planLiveCopy')
            : t('clusterMove.planOfflineMigrate')
        );
      } else if (disk.shared) {
        steps.push(t('clusterMove.planOfflineMigrate'));
      } else {
        blockedReason = t('remote.migrate.offlineNeedsShared');
      }
      if (disk.isos.length > 0 && !blockedReason) {
        blockedReason = t('clusterMove.warnLocalIso');
      }
    }

    return {
      srcNode,
      dstNode,
      srcIp,
      dstIp,
      disk,
      destPoolName,
      destDiskPath,
      nics,
      steps,
      blockedReason,
      hasMissingNet: nics.some((n) => !n.okOnDest),
    };
  }

  function haRecord(vm) {
    const kind = vm.hypervisor === 'incus' ? 'incus' : 'kvm';
    const id = vm.name || vm.id;
    return (haWorkloads.workloads || []).find((w) => w.kind === kind && w.name === id) || null;
  }

  const allNodesList = $derived.by(() => {
    const list = [];
    for (const n of nodes) {
      if (n.enabled !== false && n.name && !list.includes(n.name)) list.push(n.name);
    }
    for (const m of incusMembers) {
      if (m.name && !list.includes(m.name)) list.push(m.name);
    }
    return list;
  });

  const targetChoices = $derived.by(() => {
    const byName = {};
    for (const n of nodes) {
      if (n.enabled === false || (n.backend && n.backend !== 'libvirt')) continue;
      byName[n.name] = {
        name: n.name,
        ip: nodeIp(n.name),
        kvm: true,
        incus: incusMembers.some((m) => m.name === n.name && m.status === 'Online'),
        online: n.status !== 'offline' && !n.draining,
      };
    }
    for (const m of incusMembers) {
      const cur = byName[m.name] || {
        name: m.name,
        ip: nodeIp(m.name),
        kvm: false,
        incus: false,
        online: false,
      };
      cur.incus = m.status === 'Online';
      if (!byName[m.name]) cur.online = cur.incus;
      byName[m.name] = cur;
    }
    return Object.values(byName);
  });

  const filteredVms = $derived.by(() => {
    const q = search.trim().toLowerCase();
    return vms.filter((vm) => {
      if (q) {
        const hay = `${vm.name || ''} ${vm.alias || ''} ${vmCurrentNode(vm)}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      if (filterNode !== 'all' && vmCurrentNode(vm) !== filterNode) return false;
      if (filterType === 'kvm' && vm.hypervisor === 'incus') return false;
      if (filterType === 'incus' && vm.hypervisor !== 'incus') return false;
      const isRun = vm.state === 'running' || vm.state === 'paused';
      if (filterState === 'running' && !isRun) return false;
      if (filterState === 'stopped' && isRun) return false;
      return true;
    });
  });

  const selectedVms = $derived(vms.filter((vm) => selectedKeys.includes(vmKey(vm))));
  const selectedMovableToShared = $derived(
    selectedVms.filter(
      (vm) =>
        vm.hypervisor !== 'incus' &&
        !isRemoteVm(vm) &&
        !vmUsesSharedStorage(vm, pools) &&
        !isHaManaged(vm, haWorkloads.workloads) &&
        (vm.state === 'shutoff' || (allowStorageStop && vm.state === 'running'))
    )
  );
  const allFilteredSelected = $derived(
    filteredVms.length > 0 && filteredVms.every((vm) => selectedKeys.includes(vmKey(vm)))
  );

  async function loadAll() {
    loading = true;
    loadError = '';
    try {
      const [vmRes, nodeRes, poolRes, netRes, memberRes, haRes] = await Promise.all([
        api.listVMs().catch((e) => {
          loadError = remoteErrorText(t, e);
          return [];
        }),
        api.listNodes(),
        api.listPools().catch(() => []),
        api.listNetworks().catch(() => []),
        api.getIncusClusterMembers().catch(() => ({ members: [] })),
        api.getHAModule().catch(() => null),
      ]);
      vms = Array.isArray(vmRes) ? vmRes : vmRes?.vms || [];
      nodes = withoutSelfDuplicates(Array.isArray(nodeRes) ? nodeRes : nodeRes?.nodes);
      pools = Array.isArray(poolRes) ? poolRes : poolRes?.pools || [];
      networks = Array.isArray(netRes) ? netRes : netRes?.networks || [];
      incusMembers = Array.isArray(memberRes?.members) ? memberRes.members : [];
      haModule = haRes;

      const remoteNodes = nodes.filter(
        (n) => n.enabled !== false && n.type !== 'local' && n.id !== 'local'
      );
      const np = {};
      const nn = {};
      await Promise.all(
        remoteNodes.map(async (n) => {
          const [p, nw] = await Promise.all([
            api.listPools(n.name).catch(() => []),
            api.listNetworks(n.name).catch(() => []),
          ]);
          np[n.name] = Array.isArray(p) ? p : p?.pools || [];
          nn[n.name] = Array.isArray(nw) ? nw : nw?.networks || [];
        })
      );
      nodePools = np;
      nodeNetworks = nn;

      if (haRes?.enabled) {
        await refreshHaWorkloads();
      }
      if (!destTarget && targetChoices.length > 0) {
        destTarget = targetChoices[0].name;
      }
    } catch (e) {
      vms = [];
      loadError = remoteErrorText(t, e);
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    if (auth.isAdmin()) loadAll();
  });

  function toggleOne(vm) {
    const k = vmKey(vm);
    if (selectedKeys.includes(k)) {
      selectedKeys = selectedKeys.filter((x) => x !== k);
    } else {
      selectedKeys = [...selectedKeys, k];
    }
  }

  function toggleAllFiltered() {
    const keys = filteredVms.map(vmKey);
    if (allFilteredSelected) {
      selectedKeys = selectedKeys.filter((k) => !keys.includes(k));
    } else {
      selectedKeys = [...new Set([...selectedKeys, ...keys])];
    }
  }

  function selectByNode(nodeName) {
    const keys = vms.filter((v) => vmCurrentNode(v) === nodeName).map(vmKey);
    selectedKeys = [...new Set([...selectedKeys, ...keys])];
  }

  function setStatus(key, state, detail = '') {
    rowStatus = { ...rowStatus, [key]: { state, detail } };
  }

  async function afterStop(vm, action) {
    try {
      await action();
    } catch (error) {
      // A transport failure can mean a completed move. Never start a second copy.
      const current = await api.listVMs().catch(() => null);
      const rows = Array.isArray(current) ? current : current?.vms;
      const matches = rows?.filter((v) => v.id === vm.id && v.hypervisor === vm.hypervisor);
      const observed = matches?.length === 1 ? matches[0] : null;
      const detail = observed ? ' (' + vmCurrentNode(observed) + ' / ' + observed.state + ')' : '';
      throw new Error(remoteErrorText(t, error) + ' ' + t('clusterMove.checkLocation') + detail);
    }
  }

  async function waitShutoff(id, node, hv) {
    for (let i = 0; i < 30; i++) {
      await new Promise((r) => setTimeout(r, 1000));
      const cur = await api.getVM(id, node, hv);
      if (cur?.state === 'shutoff') return;
    }
    throw new Error(t('remote.move.stopTimeout'));
  }

  async function moveOne(vm, targetName) {
    const key = vmKey(vm);
    const curNode = vmCurrentNode(vm);
    if (curNode === targetName) {
      setStatus(key, 'skipped', t('clusterMove.alreadyOnTarget'));
      return false;
    }

    const plan = vmRoutePlan(vm);
    const dest = targetChoices.find((c) => c.name === targetName);
    if (
      !dest?.online ||
      !(vm.hypervisor === 'incus' ? dest.incus : dest.kvm) ||
      plan.blockedReason ||
      plan.hasMissingNet
    ) {
      throw new Error(
        plan.blockedReason ||
          t('clusterMove.colNetwork') + ' / ' + targetName + ' (' + (vm.hypervisor || 'kvm') + ')'
      );
    }
    const ha = isHaManaged(vm, haWorkloads.workloads);
    if (ha) {
      setStatus(key, 'working', t('clusterMove.stepHaMove'));
      const rec = haRecord(vm);
      const kind = vm.hypervisor === 'incus' ? 'incus' : 'kvm';
      await api.moveHAWorkload(kind, rec?.name || vm.name || vm.id, rec?.project || '', targetName);
      setStatus(key, 'done', `${curNode} → ${targetName}`);
      return;
    }

    if (vm.hypervisor === 'incus') {
      const node = vm.node || '';
      const isRun = vm.state === 'running' || vm.state === 'paused';
      const rp = instanceRootPool(vm, poolsForNode(curNode));
      const canLive = vm.type === 'vm' && isSharedIncusPool(rp) && incusLive;
      if (isRun && !canLive) {
        if (!incusAutoStopRestart) {
          throw new Error(t('remote.move.mustStop'));
        }
        setStatus(key, 'working', t('clusterMove.stepStop'));
        await api.shutdownVM(vm.id, node, 'incus');
        await afterStop(vm, async () => {
          await waitShutoff(vm.id, node, 'incus');
          setStatus(key, 'working', t('clusterMove.stepMove'));
          await api.moveVM(vm.id, targetName, false, node, 'incus');
          setStatus(key, 'working', t('clusterMove.stepStart'));
          await api.startVM(vm.id, targetName, 'incus');
        });
      } else {
        setStatus(key, 'working', t('clusterMove.stepMove'));
        await api.moveVM(vm.id, targetName, canLive, node, 'incus');
      }
      setStatus(key, 'done', `${curNode} → ${targetName}`);
      return;
    }

    // KVM / libvirt
    const isRun = vm.state === 'running' || vm.state === 'paused';
    const shared = vmUsesSharedStorage(vm, poolsForNode(curNode));
    const sourceNode = isRemoteVm(vm) ? vm.node || '' : '';
    const destNodeObj = nodes.find((n) => n.name === targetName);
    const destArg =
      destNodeObj?.type === 'local' || destNodeObj?.id === 'local' ? 'local' : targetName;

    let effectiveShared = shared;
    if (!isRun && !shared && kvmMoveToShared && defaultSharedNetfsName && !isRemoteVm(vm)) {
      setStatus(key, 'working', t('clusterMove.stepMoveStorage', { pool: defaultSharedNetfsName }));
      const job = await api.moveVMStorage(vm.id, defaultSharedNetfsName);
      if (job?.id) {
        await api.waitJob(job.id, {
          title: t('vms.movingStorage', { name: vm.name || vm.id, pool: defaultSharedNetfsName }),
          kind: 'storage',
        });
      }
      effectiveShared = true;
    }

    if (!isRun && !effectiveShared) {
      throw new Error(t('remote.migrate.offlineNeedsShared'));
    }

    setStatus(key, 'working', t('clusterMove.stepMigrate'));
    await api.migrateVM(vm.id, sourceNode, destArg, isRun && kvmLive, effectiveShared);
    setStatus(key, 'done', `${curNode} → ${targetName}`);
  }

  async function moveOneToShared(vm) {
    const key = vmKey(vm);
    if (!defaultSharedNetfsName) {
      setStatus(key, 'error', t('clusterMove.optKvmNoShared'));
      return;
    }
    if (vm.hypervisor === 'incus') {
      setStatus(key, 'skipped', t('clusterMove.sharedKvmOnly'));
      return;
    }
    if (isRemoteVm(vm)) {
      setStatus(key, 'error', t('clusterMove.sharedLocalOnly', { node: vmCurrentNode(vm) }));
      return;
    }
    if (vmUsesSharedStorage(vm, pools)) {
      setStatus(key, 'skipped', t('clusterMove.alreadyShared', { pool: defaultSharedNetfsName }));
      return;
    }
    const wasRunning = vm.state === 'running' || vm.state === 'paused';
    if (wasRunning) {
      setStatus(key, 'working', t('clusterMove.stepStop'));
      await api.shutdownVM(vm.id, '', 'kvm');
    }
    const transfer = async () => {
      if (wasRunning) await waitShutoff(vm.id, '', 'kvm');
      setStatus(key, 'working', t('clusterMove.stepMoveStorage', { pool: defaultSharedNetfsName }));
      const job = await api.moveVMStorage(vm.id, defaultSharedNetfsName);
      if (job?.id) {
        await api.waitJob(job.id, {
          title: t('vms.movingStorage', { name: vm.name || vm.id, pool: defaultSharedNetfsName }),
          kind: 'storage',
        });
      }
      if (wasRunning) {
        setStatus(key, 'working', t('clusterMove.stepStart'));
        await api.startVM(vm.id, '', 'kvm');
      }
    };
    if (wasRunning) await afterStop(vm, transfer);
    else await transfer();

    const sharedBase = (defaultSharedNetfs?.path || '/mnt/kvm-shared').replace(/\/+$/, '');
    setStatus(key, 'done', `${defaultSharedNetfsName} (${sharedBase})`);
  }

  async function runMoveToSharedBatch() {
    if (runningBatch || selectedMovableToShared.length === 0 || !defaultSharedNetfsName) return;
    runningBatch = true;
    let okCount = 0;
    let failCount = 0;
    for (const vm of selectedMovableToShared) {
      setStatus(vmKey(vm), 'pending', '');
    }
    for (const vm of selectedMovableToShared) {
      const k = vmKey(vm);
      try {
        await moveOneToShared(vm);
        okCount++;
      } catch (e) {
        failCount++;
        setStatus(k, 'error', remoteErrorText(t, e));
      }
    }
    runningBatch = false;
    if (failCount === 0) {
      toast.success(
        t('clusterMove.sharedBatchDone', { ok: okCount, pool: defaultSharedNetfsName })
      );
    } else {
      toast.error(t('clusterMove.batchPartial', { ok: okCount, fail: failCount }));
    }
    await loadAll();
  }

  async function runBatch() {
    if (runningBatch || selectedVms.length === 0 || !destTarget) return;
    runningBatch = true;
    let okCount = 0;
    let failCount = 0;
    for (const vm of selectedVms) {
      const k = vmKey(vm);
      setStatus(k, 'pending', '');
    }
    for (const vm of selectedVms) {
      const k = vmKey(vm);
      try {
        if ((await moveOne(vm, destTarget)) !== false) okCount++;
      } catch (e) {
        failCount++;
        setStatus(k, 'error', remoteErrorText(t, e));
      }
    }
    runningBatch = false;
    if (failCount === 0) {
      toast.success(t('clusterMove.batchDone', { ok: okCount, target: destTarget }));
    } else {
      toast.error(t('clusterMove.batchPartial', { ok: okCount, fail: failCount }));
    }
    await loadAll();
  }
</script>

<div class="p-6 max-w-7xl mx-auto space-y-6">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h1 class="text-2xl font-bold tracking-tight text-foreground">{t('clusterMove.title')}</h1>
      <p class="text-sm text-muted-foreground">{t('clusterMove.subtitle')}</p>
    </div>
    <div class="flex items-center gap-2">
      <Button variant="outline" size="sm" onclick={() => navigate('/nodes')}>
        <Icon name="server" size={15} class="mr-1.5" />
        {t('clusterMove.manageNodesHa')}
      </Button>
      <Button variant="outline" size="sm" onclick={loadAll} disabled={loading || runningBatch}>
        <Icon name="refreshCw" size={15} class="mr-1.5" />
        {t('common.refresh')}
      </Button>
    </div>
  </div>

  {#if loadError}
    <Alert variant="error">{loadError}</Alert>
  {/if}

  <!-- Compact Cluster & HA Status Strip -->
  <div
    class="rounded-lg border border-border/80 bg-card px-4 py-2.5 flex flex-wrap items-center justify-between gap-3 text-xs"
  >
    <div class="flex flex-wrap items-center gap-x-4 gap-y-1.5">
      <div class="flex items-center gap-1.5">
        <span class="font-semibold text-foreground">{t('clusterMove.cardKvmTitle')}:</span>
        <span>
          {nodes.filter((n) => n.enabled !== false && n.status !== 'offline').length}/{nodes.filter(
            (n) => n.enabled !== false
          ).length}
        </span>
        {#if sharedNetfsPools.length}
          <span class="text-muted-foreground">·</span>
          <span class="font-mono text-foreground">
            {sharedNetfsPools.map((p) => p.name).join(', ')}
          </span>
        {/if}
      </div>

      {#if incusMembers.length > 0}
        <div class="flex flex-wrap items-center gap-1.5">
          <span class="font-semibold text-foreground">{t('clusterMove.cardIncusTitle')}:</span>
          {#each incusMembers as member (member.name)}
            <span
              class="inline-flex items-center gap-1 rounded-md border border-border/70 bg-muted/40 px-1.5 py-0.5"
            >
              <button
                type="button"
                class="font-medium hover:underline"
                title={t('clusterMove.selectNode')}
                onclick={() => selectByNode(member.name)}
              >
                {member.name}
              </button>
              <span class="text-[11px] text-muted-foreground">({member.status})</span>
              <IncusMemberOps {member} onDone={loadAll} />
            </span>
          {/each}
        </div>
      {/if}
    </div>

    <div class="flex items-center gap-2">
      <span class="text-muted-foreground">{t('clusterMove.cardHaTitle')}:</span>
      <span
        class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium {haEnabled
          ? 'bg-emerald-500/15 text-emerald-500'
          : 'bg-muted text-muted-foreground'}"
      >
        {haEnabled ? t('clusterMove.haEnabled') : t('clusterMove.haDisabled')}
        ({(haWorkloads.workloads || []).length})
      </span>
    </div>
  </div>

  <!-- Bulk Action Bar -->
  <Card.Root>
    <Card.Content class="pt-4 space-y-3">
      <div class="grid grid-cols-1 md:grid-cols-3 gap-4 items-end">
        <div class="space-y-1">
          <label for="bulk-dest" class="text-xs font-medium text-foreground">
            {t('clusterMove.targetNode')}
          </label>
          <select
            id="bulk-dest"
            bind:value={destTarget}
            disabled={runningBatch}
            class="h-9 w-full rounded-md border border-border bg-background px-2 text-sm"
          >
            {#each targetChoices as c (c.name)}
              <option value={c.name}>
                {c.name}{c.ip ? ` (${c.ip})` : ''} — {[c.kvm ? 'KVM' : '', c.incus ? 'Incus' : '']
                  .filter(Boolean)
                  .join(' + ')}
              </option>
            {/each}
          </select>
        </div>

        <div class="space-y-2 text-xs">
          <label class="flex items-center gap-2">
            <input type="checkbox" bind:checked={kvmLive} disabled={runningBatch} />
            <span>{t('clusterMove.optKvmLive')}</span>
          </label>
          <label class="flex items-center gap-2" class:opacity-60={!defaultSharedNetfsName}>
            <input
              type="checkbox"
              bind:checked={kvmMoveToShared}
              disabled={runningBatch || !defaultSharedNetfsName}
            />
            <span>
              {defaultSharedNetfsName
                ? t('clusterMove.optKvmShared', { pool: defaultSharedNetfsName })
                : t('clusterMove.optKvmNoShared')}
            </span>
          </label>
        </div>

        <div class="space-y-2 text-xs">
          <label class="flex items-center gap-2">
            <input type="checkbox" bind:checked={allowStorageStop} disabled={runningBatch} />
            <span>{t('clusterMove.allowStorageStop')}</span>
          </label>
          <label class="flex items-center gap-2">
            <input type="checkbox" bind:checked={incusAutoStopRestart} disabled={runningBatch} />
            <span>{t('clusterMove.optIncusAuto')}</span>
          </label>
          <label class="flex items-center gap-2">
            <input type="checkbox" bind:checked={incusLive} disabled={runningBatch} />
            <span>{t('clusterMove.optIncusLive')}</span>
          </label>
        </div>
      </div>

      <div class="flex flex-wrap items-center justify-between gap-3 pt-2 border-t border-border/60">
        <span class="text-xs text-muted-foreground">
          {t('clusterMove.selectedCount', { count: selectedVms.length })}
        </span>
        <div class="flex flex-wrap items-center gap-2">
          {#if defaultSharedNetfsName}
            <Button
              variant="outline"
              onclick={runMoveToSharedBatch}
              disabled={runningBatch || selectedMovableToShared.length === 0}
            >
              <Icon name="hardDrive" size={15} class="mr-1.5" />
              {t('clusterMove.moveToSharedBtn', {
                pool: defaultSharedNetfsName,
                count: selectedMovableToShared.length,
              })}
            </Button>
          {/if}
          <Button
            onclick={runBatch}
            disabled={runningBatch || selectedVms.length === 0 || !destTarget}
          >
            <Icon name="arrowRightLeft" size={15} class="mr-1.5" />
            {runningBatch
              ? t('clusterMove.movingBtn')
              : t('clusterMove.moveSelectedBtn', { count: selectedVms.length })}
          </Button>
        </div>
      </div>
    </Card.Content>
  </Card.Root>

  <!-- Workload Table -->
  <Card.Root>
    <Card.Header class="pb-3">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <Card.Title class="text-base">{t('clusterMove.tableTitle')}</Card.Title>
        <div class="flex flex-wrap items-center gap-2">
          <input
            type="text"
            bind:value={search}
            placeholder={t('clusterMove.searchPlaceholder')}
            class="h-8 rounded-md border border-border bg-background px-2.5 text-xs w-44"
          />
          <select
            bind:value={filterNode}
            class="h-8 rounded-md border border-border bg-background px-2 text-xs"
          >
            <option value="all">{t('clusterMove.filterAllNodes')}</option>
            {#each allNodesList as n (n)}
              <option value={n}>{n}</option>
            {/each}
          </select>
          <select
            bind:value={filterType}
            class="h-8 rounded-md border border-border bg-background px-2 text-xs"
          >
            <option value="all">{t('clusterMove.filterAllTypes')}</option>
            <option value="kvm">KVM</option>
            <option value="incus">Incus</option>
          </select>
          <select
            bind:value={filterState}
            class="h-8 rounded-md border border-border bg-background px-2 text-xs"
          >
            <option value="all">{t('clusterMove.filterAllStates')}</option>
            <option value="running">{t('clusterMove.stateRunning')}</option>
            <option value="stopped">{t('clusterMove.stateStopped')}</option>
          </select>
        </div>
      </div>
    </Card.Header>
    <Card.Content class="p-0 overflow-x-auto">
      <table class="w-full text-sm">
        <thead class="border-y border-border bg-muted/30 text-xs text-muted-foreground">
          <tr>
            <th class="p-3 w-10 text-left">
              <input
                type="checkbox"
                checked={allFilteredSelected}
                onchange={toggleAllFiltered}
                disabled={runningBatch || filteredVms.length === 0}
              />
            </th>
            <th class="p-3 text-left">{t('clusterMove.colInstance')}</th>
            <th class="p-3 text-left">{t('clusterMove.colRoute')}</th>
            <th class="p-3 text-left">{t('clusterMove.colStorage')}</th>
            <th class="p-3 text-left">{t('clusterMove.colNetwork')}</th>
            <th class="p-3 text-left">{t('clusterMove.colStatus')}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-border/60">
          {#if loadError}
            <tr><td colspan="6">{loadError}</td></tr>
          {:else if filteredVms.length === 0}
            <tr>
              <td colspan="6" class="p-6 text-center text-xs text-muted-foreground">
                {loading ? t('common.loading') : t('clusterMove.empty')}
              </td>
            </tr>
          {:else}
            {#each filteredVms as vm (vmKey(vm))}
              {@const key = vmKey(vm)}
              {@const st = rowStatus[key]}
              {@const plan = vmRoutePlan(vm)}
              {@const managed = isHaManaged(vm, haWorkloads.workloads)}
              <tr class="hover:bg-muted/20 align-top">
                <td class="p-3">
                  <input
                    type="checkbox"
                    checked={selectedKeys.includes(key)}
                    onchange={() => toggleOne(vm)}
                    disabled={runningBatch}
                  />
                </td>
                <td class="p-3">
                  <div class="font-medium text-foreground">{vm.alias || vm.name}</div>
                  <div class="text-[11px] text-muted-foreground">
                    {vm.hypervisor === 'incus' ? (vm.type === 'vm' ? 'Incus VM' : 'LXC') : 'KVM'}
                    · {['running', 'shutoff', 'paused'].includes(vm.state)
                      ? t('common.' + vm.state)
                      : vm.state}
                    {#if vm.ip}· {vm.ip}{/if}
                  </div>
                  {#if managed}
                    <span
                      class="mt-1 inline-block rounded bg-accent/15 text-accent px-1.5 py-0.5 text-[10px]"
                    >
                      Pacemaker HA
                    </span>
                  {/if}
                </td>
                <td class="p-3 text-xs space-y-1">
                  <div class="font-mono font-medium text-foreground">
                    {plan.srcNode}{plan.srcIp ? ` (${plan.srcIp})` : ''} →
                    {plan.dstNode || '?'}{plan.dstIp ? ` (${plan.dstIp})` : ''}
                  </div>
                  {#if plan.steps.length > 0}
                    <div class="text-[11px] text-muted-foreground">
                      {plan.steps.join(' → ')}
                    </div>
                  {/if}
                  {#if plan.blockedReason}
                    <div class="text-[11px] text-warning">{plan.blockedReason}</div>
                  {/if}
                </td>
                <td class="p-3 text-xs space-y-1">
                  <div>
                    <span class="font-medium">{plan.disk.name}</span>
                    <span
                      class="ml-1 inline-block rounded px-1.5 py-0.5 text-[10px] {plan.disk.shared
                        ? 'bg-emerald-500/15 text-emerald-500'
                        : 'bg-muted text-muted-foreground'}"
                    >
                      {plan.disk.shared
                        ? t('remote.migrate.storageShared')
                        : t('remote.migrate.storageLocal')}
                    </span>
                  </div>
                  <div class="text-[11px] font-mono text-muted-foreground break-all">
                    {plan.disk.path}
                    {#if plan.dstNode && plan.srcNode !== plan.dstNode && plan.destDiskPath !== plan.disk.path}
                      <span class="block text-foreground">→ {plan.destDiskPath}</span>
                    {/if}
                  </div>
                </td>
                <td class="p-3 text-xs space-y-1">
                  {#if plan.nics.length === 0}
                    <span class="text-muted-foreground">—</span>
                  {:else}
                    {#each plan.nics as nic (nic.name)}
                      <div class="flex flex-wrap items-center gap-1 font-mono text-[11px]">
                        <span>{nic.name}: {nic.bridge}</span>
                        {#if nic.mac}
                          <span class="text-muted-foreground">({nic.mac})</span>
                        {/if}
                        {#if plan.dstNode && plan.srcNode !== plan.dstNode}
                          <span
                            class="rounded px-1 py-0.5 text-[10px] {nic.okOnDest
                              ? 'bg-emerald-500/15 text-emerald-500'
                              : 'bg-destructive/15 text-destructive'}"
                          >
                            {nic.okOnDest
                              ? t('clusterMove.netOk')
                              : t('clusterMove.netMissing', {
                                  net: nic.bridge,
                                  node: plan.dstNode,
                                })}
                          </span>
                        {/if}
                      </div>
                    {/each}
                  {/if}
                </td>
                <td class="p-3 text-xs">
                  {#if st}
                    <span
                      class={st.state === 'error'
                        ? 'text-destructive font-medium'
                        : st.state === 'done'
                          ? 'text-emerald-500 font-medium'
                          : 'text-muted-foreground'}
                    >
                      {st.detail || st.state}
                    </span>
                  {:else}
                    <span class="text-muted-foreground">—</span>
                  {/if}
                </td>
              </tr>
            {/each}
          {/if}
        </tbody>
      </table>
    </Card.Content>
  </Card.Root>
</div>
