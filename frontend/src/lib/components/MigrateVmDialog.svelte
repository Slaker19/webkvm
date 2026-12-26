<script>
  /**
   * MigrateVmDialog — migrate a KVM virtual machine to another libvirt node.
   * Live migration works with or without shared storage (block copy when
   * sharedStorage is false). Offline migration requires sharedStorage=true.
   */
  import { api } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { onOpen } from '$lib/utils/onOpen.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import {
    isRemoteVm,
    kvmMigrateTargets,
    vmUsesSharedStorage,
    remoteErrorText,
  } from '$lib/utils/remoteRoutes.js';

  let { open = $bindable(false), vm, nodes = [], pools = [], onMigrated = () => {} } = $props();

  let target = $state('');
  let live = $state(true);
  let sharedStorage = $state(false);
  let moveToShared = $state(false);
  let targetSharedPool = $state('');
  let busy = $state(false);
  let error = $state('');
  let cpuBlocked = $state(false);
  let networkMissing = $state('');
  let preflightSeq = 0;
  let lastPreflightKey = '';

  const targets = $derived(kvmMigrateTargets(nodes, vm));
  const selectedNode = $derived(targets.find((n) => n.name === target) || null);
  const isRunning = $derived(vm?.state === 'running' || vm?.state === 'paused');
  const sharedPools = $derived(
    (Array.isArray(pools) ? pools : []).filter(
      (p) => String(p.type || '').toLowerCase() === 'netfs'
    )
  );
  const alreadyShared = $derived(vmUsesSharedStorage(vm, pools));
  const currentNodeLabel = $derived(
    isRemoteVm(vm)
      ? vm?.node || ''
      : (Array.isArray(nodes) ? nodes : []).find((n) => n.type === 'local' || n.id === 'local')
          ?.name || 'local'
  );
  const currentPoolObj = $derived.by(() => {
    const disks = Array.isArray(vm?.disks) ? vm.disks : [];
    const src = String(disks[0]?.source || disks[0]?.path || '');
    if (!src) return null;
    return (Array.isArray(pools) ? pools : []).find(
      (p) => p.path && src.startsWith(String(p.path).replace(/\/+$/, '') + '/')
    );
  });
  const canMoveToShared = $derived(
    !isRemoteVm(vm) && !isRunning && !alreadyShared && sharedPools.length > 0
  );
  const effectiveShared = $derived(sharedStorage || (canMoveToShared && moveToShared));
  const accel3dBlocked = $derived(isRunning && !!vm?.accel_3d);
  const offlineNeedsStop = $derived(isRunning && !live);
  const offlineBlocked = $derived(!live && !effectiveShared);
  const targetUnavailable = $derived(
    selectedNode?.status === 'offline' || !!selectedNode?.draining
  );
  const canSubmit = $derived(
    !!target &&
      !offlineBlocked &&
      !offlineNeedsStop &&
      !targetUnavailable &&
      !cpuBlocked &&
      !networkMissing &&
      !busy
  );
  const preflightKey = $derived.by(() => {
    if (!open || !target || !selectedNode || (live && accel3dBlocked)) return '';
    const sourceNode = isRemoteVm(vm) ? vm.node || '' : '';
    const destArg =
      selectedNode.type === 'local' || selectedNode.id === 'local' ? 'local' : selectedNode.name;
    return `${vm?.id || ''}|${sourceNode}|${destArg}|${live}|${effectiveShared}`;
  });

  onOpen(
    () => open,
    () => {
      error = '';
      cpuBlocked = false;
      networkMissing = '';
      lastPreflightKey = '';
    }
  );

  $effect(() => {
    if (!open) return;
    live = isRunning;
    sharedStorage = alreadyShared;
    moveToShared = canMoveToShared;
  });

  $effect(() => {
    if (!targets.some((n) => n.name === target)) target = targets[0]?.name || '';
    if (!sharedPools.some((p) => p.name === targetSharedPool)) {
      targetSharedPool = sharedPools[0]?.name || '';
    }
  });

  $effect(() => {
    const key = preflightKey;
    if (!key || key === lastPreflightKey) return;
    lastPreflightKey = key;
    void runPreflight();
  });

  async function runPreflight() {
    const seq = ++preflightSeq;
    cpuBlocked = false;
    networkMissing = '';
    if (!selectedNode) return;
    const sourceNode = isRemoteVm(vm) ? vm.node || '' : '';
    const destArg =
      selectedNode.type === 'local' || selectedNode.id === 'local' ? 'local' : selectedNode.name;
    try {
      await api.preflightMigrateVM(vm.id, sourceNode, destArg, live, effectiveShared);
    } catch (e) {
      if (seq !== preflightSeq) return;
      if (e?.code === 'migration_dest_cpu_incompatible') {
        cpuBlocked = true;
      } else if (e?.code === 'migration_dest_network_missing') {
        networkMissing = remoteErrorText(t, e);
      }
    }
  }

  async function submit() {
    if (!canSubmit || !selectedNode) return;
    if (live && accel3dBlocked) {
      error = t('remote.errors.migration_virgl_not_migratable');
      return;
    }
    busy = true;
    error = '';
    try {
      if (canMoveToShared && moveToShared && targetSharedPool) {
        const job = await api.moveVMStorage(vm.id, targetSharedPool);
        if (job?.id) {
          await api.waitJob(job.id, {
            title: t('vms.movingStorage', { name: vm.name || vm.id, pool: targetSharedPool }),
            kind: 'storage',
          });
        }
      }
      const sourceNode = isRemoteVm(vm) ? vm.node || '' : '';
      const destArg =
        selectedNode.type === 'local' || selectedNode.id === 'local' ? 'local' : selectedNode.name;
      await api.migrateVM(vm.id, sourceNode, destArg, live, effectiveShared);
      toast.success(
        t('remote.migrate.success', { name: vm.alias || vm.name, node: selectedNode.name })
      );
      open = false;
      onMigrated(selectedNode);
    } catch (e) {
      error = remoteErrorText(t, e);
    } finally {
      busy = false;
    }
  }
</script>

<ConfirmDialog
  bind:open
  title={t('remote.migrate.title')}
  description={t('remote.migrate.desc', { name: vm?.alias || vm?.name || '' })}
  confirmLabel={t('remote.migrate.submit')}
  loading={busy}
  confirmDisabled={!canSubmit}
  onConfirm={submit}
>
  <div class="space-y-3 text-sm" data-testid="migrate-dialog">
    {#if targets.length === 0}
      <p class="text-muted-foreground" data-testid="migrate-no-targets">
        {t('remote.migrate.noTargets')}
      </p>
    {:else}
      <div
        class="rounded-md border border-border/70 bg-muted/30 px-3 py-2 text-xs space-y-1"
        data-testid="migrate-status-summary"
      >
        <div>
          <span class="text-muted-foreground">{t('remote.migrate.routeLabel')}:</span>
          <span class="font-mono font-medium text-foreground">
            {currentNodeLabel} → {target || '?'}
          </span>
        </div>
        <div>
          <span class="text-muted-foreground">{t('remote.migrate.currentStorage')}:</span>
          <span class="font-medium text-foreground">
            {currentPoolObj
              ? `${currentPoolObj.name} (${alreadyShared ? t('remote.migrate.storageShared') : t('remote.migrate.storageLocal')})`
              : alreadyShared
                ? t('remote.migrate.storageShared')
                : t('remote.migrate.storageLocal')}
          </span>
          {#if vm?.disks?.length}
            <span class="block font-mono text-[11px] text-muted-foreground break-all">
              {vm.disks[0].source || vm.disks[0].path || '—'}
              {#if canMoveToShared && moveToShared && targetSharedPool}
                {@const sp = sharedPools.find((p) => p.name === targetSharedPool)}
                {@const fn =
                  String(vm.disks[0].source || vm.disks[0].path || '')
                    .split('/')
                    .pop() || `${vm.name}.qcow2`}
                <span class="block text-foreground">
                  → {(sp?.path || '/mnt/kvm-shared').replace(/\/+$/, '')}/{fn}
                </span>
              {/if}
            </span>
          {/if}
        </div>
        {#if vm?.networks?.length}
          <div>
            <span class="text-muted-foreground">{t('clusterMove.colNetwork')}:</span>
            <span class="font-mono text-[11px] text-foreground">
              {vm.networks
                .map((n, i) => `${n.name || `nic${i}`}: ${n.source || n.network || '—'}`)
                .join(', ')}
            </span>
          </div>
        {/if}
      </div>
      <div class="space-y-1">
        <label for="migrate-node" class="text-xs font-medium text-foreground">
          {t('remote.migrate.node')}
        </label>
        <select
          id="migrate-node"
          bind:value={target}
          class="h-9 w-full rounded-md border border-border bg-background px-2 text-sm"
        >
          {#each targets as n (n.id)}
            <option value={n.name}>
              {n.name}{n.status && n.status !== 'online' ? ` (${n.status})` : ''}
            </option>
          {/each}
        </select>
      </div>

      <label class="flex items-start gap-2" class:opacity-60={!isRunning}>
        <input
          type="checkbox"
          bind:checked={live}
          disabled={!isRunning}
          class="mt-0.5"
          id="migrate-live"
        />
        <span>
          <span class="font-medium text-foreground">{t('remote.migrate.live')}</span>
          <span class="block text-xs text-muted-foreground">
            {isRunning ? t('remote.migrate.liveHint') : t('remote.migrate.liveDisabled')}
          </span>
        </span>
      </label>

      {#if accel3dBlocked}
        <p class="text-warning" role="status" data-testid="migrate-3d-warning">
          {t('remote.migrate.live3DBlocked')}
        </p>
      {/if}
      {#if cpuBlocked}
        <p class="text-warning" role="status" data-testid="migrate-cpu-warning">
          {t('remote.migrate.cpuIncompatible')}
        </p>
      {/if}
      {#if networkMissing}
        <p class="text-warning" role="status" data-testid="migrate-network-warning">
          {networkMissing}
        </p>
      {/if}

      {#if canMoveToShared}
        <label class="flex items-start gap-2">
          <input
            type="checkbox"
            bind:checked={moveToShared}
            class="mt-0.5"
            id="migrate-move-shared"
          />
          <span class="flex-1">
            <span class="font-medium text-foreground">
              {t('remote.migrate.moveToShared', { pool: targetSharedPool })}
            </span>
            <span class="block text-xs text-muted-foreground">
              {t('remote.migrate.moveToSharedHint')}
            </span>
            {#if sharedPools.length > 1 && moveToShared}
              <select
                bind:value={targetSharedPool}
                class="mt-1.5 h-8 w-full rounded-md border border-border bg-background px-2 text-xs"
              >
                {#each sharedPools as p (p.name)}
                  <option value={p.name}>{p.name} ({p.path})</option>
                {/each}
              </select>
            {/if}
          </span>
        </label>
      {:else}
        <label class="flex items-start gap-2">
          <input type="checkbox" bind:checked={sharedStorage} class="mt-0.5" id="migrate-shared" />
          <span>
            <span class="font-medium text-foreground">{t('remote.migrate.sharedStorage')}</span>
            <span class="block text-xs text-muted-foreground">
              {t('remote.migrate.sharedStorageHint')}
            </span>
          </span>
        </label>
      {/if}

      {#if offlineNeedsStop}
        <p class="text-warning" role="status" data-testid="migrate-offline-needs-stop">
          {t('remote.migrate.offlineNeedsStop')}
        </p>
      {:else if offlineBlocked}
        <p class="text-warning" role="status" data-testid="migrate-offline-blocked">
          {t('remote.migrate.offlineNeedsShared')}
        </p>
      {/if}
      {#if targetUnavailable}
        <p class="text-warning" role="status" data-testid="migrate-target-unavailable">
          {selectedNode?.draining
            ? t('remote.migrate.targetDraining')
            : t('remote.migrate.targetOffline')}
        </p>
      {/if}
    {/if}
    {#if error}
      <p class="text-destructive" role="alert" data-testid="migrate-error">{error}</p>
    {/if}
  </div>
</ConfirmDialog>
