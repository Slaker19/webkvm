<script>
  /**
   * MoveMemberDialog — move an Incus instance to another cluster member.
   * Lists only online members other than the current one. `live` is offered
   * for virtual machines only; a running instance without live is explained
   * instead of being sent to fail with 409.
   */
  import { api } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { onOpen } from '$lib/utils/onOpen.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import ConfirmDialog from './ConfirmDialog.svelte';
  import {
    moveTargets,
    moveNeedsStop,
    isSharedIncusPool,
    instanceRootPool,
    remoteErrorText,
    vmSelector,
  } from '$lib/utils/remoteRoutes.js';

  let { open = $bindable(false), vm, members = [], pools = [], onMoved = () => {} } = $props();

  let target = $state('');
  let live = $state(false);
  let autoStopRestart = $state(false);
  let busy = $state(false);
  let error = $state('');

  const targets = $derived(moveTargets(members, vm));
  const isVm = $derived(vm?.type === 'vm');
  const rootPool = $derived(instanceRootPool(vm, pools));
  const sharedPool = $derived(isSharedIncusPool(rootPool));
  const canLive = $derived(isVm && sharedPool);
  const mustStop = $derived(moveNeedsStop(vm, canLive && live));
  const canSubmit = $derived(!!target && (!mustStop || autoStopRestart) && !busy);

  onOpen(
    () => open,
    () => {
      autoStopRestart = false;
      error = '';
    }
  );

  $effect(() => {
    if (!targets.some((m) => m.name === target)) target = targets[0]?.name || '';
    if (!canLive) live = false;
  });

  async function waitShutoff(id, node, hv) {
    for (let i = 0; i < 30; i++) {
      await new Promise((r) => setTimeout(r, 1000));
      const cur = await api.getVM(id, node, hv);
      if (cur?.state === 'shutoff') return;
    }
    throw new Error(t('remote.move.stopTimeout'));
  }

  async function submit() {
    if (!canSubmit) return;
    busy = true;
    error = '';
    try {
      const { node, hv } = vmSelector(vm);
      const hvSel = hv || 'incus';
      const useAuto = mustStop && autoStopRestart;
      if (useAuto) {
        await api.shutdownVM(vm.id, node, hvSel);
        await waitShutoff(vm.id, node, hvSel);
      }
      await api.moveVM(vm.id, target, !useAuto && canLive && live, node, hvSel);
      if (useAuto) {
        await api.startVM(vm.id, target, hvSel);
      }
      toast.success(t('remote.move.success', { name: vm.alias || vm.name, member: target }));
      open = false;
      onMoved(target);
    } catch (e) {
      error = remoteErrorText(t, e);
    } finally {
      busy = false;
    }
  }
</script>

<ConfirmDialog
  bind:open
  title={t('remote.move.title')}
  description={t('remote.move.desc', { name: vm?.alias || vm?.name || '' })}
  confirmLabel={t('remote.move.submit')}
  loading={busy}
  confirmDisabled={!canSubmit}
  onConfirm={submit}
>
  <div class="space-y-3 text-sm" data-testid="move-dialog">
    {#if targets.length === 0}
      <p class="text-muted-foreground" data-testid="move-no-targets">
        {t('remote.move.noTargets')}
      </p>
    {:else}
      <div class="rounded-md border border-border/70 bg-muted/30 px-3 py-2 text-xs space-y-1">
        <div>
          <span class="text-muted-foreground">{t('remote.migrate.routeLabel')}:</span>
          <span class="font-mono font-medium text-foreground">
            {vm?.node || '?'} → {target || '?'}
          </span>
        </div>
        {#if rootPool || vm?.disks?.[0]?.pool}
          <div>
            <span class="text-muted-foreground">{t('remote.migrate.currentStorage')}:</span>
            <span class="font-mono text-foreground">
              {rootPool?.name || vm.disks[0].pool}
              ({sharedPool ? t('remote.migrate.storageShared') : t('remote.migrate.storageLocal')})
              {#if rootPool?.path}
                · {rootPool.path}
              {/if}
            </span>
          </div>
        {/if}
        {#if vm?.networks?.length}
          <div>
            <span class="text-muted-foreground">{t('clusterMove.colNetwork')}:</span>
            <span class="font-mono text-[11px] text-foreground">
              {vm.networks
                .map((n, i) => `${n.name || `eth${i}`}: ${n.source || n.network || '—'}`)
                .join(', ')}
            </span>
          </div>
        {/if}
      </div>
      <div class="space-y-1">
        <label for="move-member" class="text-xs font-medium text-foreground"
          >{t('remote.move.member')}</label
        >
        <select
          id="move-member"
          bind:value={target}
          class="h-9 w-full rounded-md border border-border bg-background px-2 text-sm"
        >
          {#each targets as m (m.name)}
            <option value={m.name}>{m.name}</option>
          {/each}
        </select>
      </div>
      {#if isVm}
        <label class="flex items-start gap-2" class:opacity-60={!sharedPool}>
          <input
            type="checkbox"
            bind:checked={live}
            disabled={!sharedPool}
            class="mt-0.5"
            id="move-live"
          />
          <span>
            <span class="font-medium text-foreground">{t('remote.move.live')}</span>
            <span class="block text-xs text-muted-foreground">
              {sharedPool ? t('remote.move.liveHint') : t('remote.move.liveNeedsSharedPool')}
            </span>
          </span>
        </label>
      {/if}
      {#if mustStop}
        <label class="flex items-start gap-2">
          <input
            type="checkbox"
            bind:checked={autoStopRestart}
            class="mt-0.5"
            id="move-auto-stop"
          />
          <span>
            <span class="font-medium text-foreground">{t('remote.move.autoStopRestart')}</span>
            <span class="block text-xs text-muted-foreground">
              {t('remote.move.autoStopRestartHint')}
            </span>
          </span>
        </label>
        {#if !autoStopRestart}
          <p class="text-warning" role="status" data-testid="move-must-stop">
            {canLive ? t('remote.move.mustStopLive') : t('remote.move.mustStop')}
          </p>
        {/if}
      {/if}
    {/if}
    {#if error}
      <p class="text-destructive" role="alert" data-testid="move-error">{error}</p>
    {/if}
  </div>
</ConfirmDialog>
