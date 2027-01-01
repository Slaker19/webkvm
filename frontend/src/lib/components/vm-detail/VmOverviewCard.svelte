<script>
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import BlockCard from '$lib/components/BlockCard.svelte';
  import { Button } from '$lib/components/ui/button';
  import { Pencil, Cpu, MemoryStick, Clock } from '@lucide/svelte';

  let {
    vm = {},
    vmId = '',
    isContainerVm = false,
    bootDevice = $bindable('hd'),
    openEditTab,
    load,
    // The last sample of the memory chart, which is newer than what vm has.
    ramPct = null,
  } = $props();

  const running = $derived(vm?.state === 'running');
  const ramUsedMB = $derived(
    !running
      ? 0
      : ramPct != null && vm.ram_mb
        ? Math.round((vm.ram_mb * ramPct) / 100)
        : vm.ram_used_mb || 0
  );

  // vm is only read again when its state changes; the clock goes on.
  let uptime = $state(0);
  $effect(() => {
    const [since, sec] = [Date.now(), running ? vm?.uptime_sec || 0 : 0];
    const tick = () => (uptime = sec && sec + Math.floor((Date.now() - since) / 1000));
    tick();
    const timer = setInterval(tick, 10_000);
    return () => clearInterval(timer);
  });

  function formatUptime(sec) {
    if (!sec || sec < 0) return '—';
    const d = Math.floor(sec / 86400);
    const h = Math.floor((sec % 86400) / 3600);
    const m = Math.floor((sec % 3600) / 60);
    if (d > 0) return `${d}d ${h}h ${m}m`;
    if (h > 0) return `${h}h ${m}m`;
    return `${m}m`;
  }
</script>

<BlockCard bid="overview" title={t('vmDetail.overview')}>
  {#snippet headerActions()}
    {#if auth.canMutate()}
      <Button
        size="sm"
        variant="outline"
        class="!h-7 !text-xs"
        onclick={() => openEditTab?.('general')}
      >
        <Pencil class="w-3 h-3 mr-1.5" />
        {t('vmDetail.editSettings')}
      </Button>
    {/if}
  {/snippet}

  {#if vm?.cover}
    <div
      class="relative w-full h-32 rounded-xl overflow-hidden border border-border bg-muted/40 shadow-2xs mb-4"
    >
      <img src={vm.cover} alt="" class="w-full h-full object-cover" />
      <div
        class="absolute inset-0 bg-gradient-to-t from-background/90 via-background/20 to-transparent flex items-end p-3"
      >
        <div class="flex items-center gap-2">
          <span
            class="text-xs font-semibold px-2.5 py-0.5 rounded-full bg-background/80 backdrop-blur border border-border/80"
          >
            {vm.alias || vm.name}
          </span>
          {#if vm.os_type}
            <span
              class="text-[11px] px-2 py-0.5 rounded-full bg-accent/20 text-accent font-medium backdrop-blur"
            >
              {vm.os_type}
            </span>
          {/if}
        </div>
      </div>
    </div>
  {/if}

  <div class="grid grid-cols-1 sm:grid-cols-3 gap-3 mb-4">
    <div
      class="min-w-0 rounded-xl border border-border/80 bg-background/55 px-4 py-3 flex items-start justify-between gap-3 shadow-2xs"
    >
      <div class="min-w-0">
        <p class="text-xs font-medium text-muted-foreground">{t('common.vcpu')}</p>
        <p class="text-2xl font-semibold tracking-tight tnum mt-1">
          {vm?.vcpus || t('common.noLimit')}
        </p>
        {#if vm?.cpu_usage != null}
          <p class="text-xs text-accent font-medium mt-1 tnum">
            {t('vmDetail.usageValue', { value: vm.cpu_usage.toFixed(1) + '%' })}
          </p>
        {/if}
      </div>
      <div
        class="w-9 h-9 rounded-lg bg-accent/10 border border-accent/20 text-accent flex items-center justify-center shrink-0"
      >
        <Cpu class="w-4 h-4" />
      </div>
    </div>

    <div
      class="min-w-0 rounded-xl border border-border/80 bg-background/55 px-4 py-3 flex items-start justify-between gap-3 shadow-2xs"
    >
      <div class="min-w-0">
        <p class="text-xs font-medium text-muted-foreground">{t('vmDetail.ramLabel')}</p>
        <p class="text-2xl font-semibold tracking-tight tnum mt-1">
          {vm?.ram_mb || t('common.noLimit')}
        </p>
        {#if ramUsedMB}
          <p class="text-xs text-accent font-medium mt-1 tnum">
            {t('vmDetail.usageValue', { value: ramUsedMB + ' MB' })}
          </p>
        {/if}
      </div>
      <div
        class="w-9 h-9 rounded-lg bg-accent/10 border border-accent/20 text-accent flex items-center justify-center shrink-0"
      >
        <MemoryStick class="w-4 h-4" />
      </div>
    </div>

    <div
      class="min-w-0 rounded-xl border border-border/80 bg-background/55 px-4 py-3 flex items-start justify-between gap-3 shadow-2xs"
    >
      <div class="min-w-0">
        <p class="text-xs font-medium text-muted-foreground">{t('vmDetail.uptime')}</p>
        <p class="text-2xl font-semibold tracking-tight tnum mt-1">
          {formatUptime(uptime)}
        </p>
      </div>
      <div
        class="w-9 h-9 rounded-lg bg-muted/70 border border-border/70 text-muted-foreground flex items-center justify-center shrink-0"
      >
        <Clock class="w-4 h-4" />
      </div>
    </div>
  </div>

  {#if !isContainerVm || vm?.os_type}
    <div
      class="rounded-xl border border-border/60 bg-muted/20 px-4 py-3 grid grid-cols-1 sm:grid-cols-2 gap-x-8 gap-y-2 text-sm"
    >
      {#if !isContainerVm && vm?.hypervisor !== 'incus'}
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.typeLabel')}</span>
          <span
            class="px-2 py-0.5 rounded-md border text-[10px] tracking-wider font-semibold border-accent/30 bg-accent/10 text-accent"
            >KVM</span
          >
        </div>
      {/if}
      {#if vm?.os_type}
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.os')}</span>
          <span class="truncate font-medium text-foreground/90"
            >{vm.os_type}{vm.os_version ? ' ' + vm.os_version : ''}</span
          >
        </div>
      {/if}
      {#if !isContainerVm}
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.chipset')}</span>
          <span class="font-mono text-xs text-foreground/90">{vm?.chipset || '—'}</span>
        </div>
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.secureBoot')}</span>
          <span
            class="inline-flex items-center px-2 py-0.5 rounded-full text-[11px] font-medium border {vm?.secure_boot
              ? 'border-success/30 bg-success/10 text-success'
              : 'border-border/70 bg-muted/50 text-muted-foreground'}"
          >
            {vm?.secure_boot ? t('common.yes') : t('common.no')}
          </span>
        </div>
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.tpm')}</span>
          <span
            class="inline-flex items-center px-2 py-0.5 rounded-full text-[11px] font-medium border {vm?.tpm_enabled
              ? 'border-success/30 bg-success/10 text-success'
              : 'border-border/70 bg-muted/50 text-muted-foreground'}"
          >
            {vm?.tpm_enabled ? t('common.yes') : t('common.no')}
          </span>
        </div>
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.bios')}</span>
          <span class="font-mono text-xs capitalize text-foreground/90">{vm?.firmware || '?'}</span>
        </div>
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.cpuMode')}</span>
          <span class="font-mono text-xs text-foreground/90"
            >{vm?.cpu_mode || 'host-passthrough'}</span
          >
        </div>
        <div class="flex items-center justify-between gap-3 py-1 border-b border-border/40">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.video')}</span>
          <span class="font-mono text-xs text-foreground/90">{vm?.video_model || 'virtio'}</span>
        </div>
        <div class="flex items-center justify-between gap-3 py-1 sm:col-span-2">
          <span class="text-xs text-muted-foreground shrink-0">{t('vmDetail.boot')}</span>
          <select
            bind:value={bootDevice}
            onchange={() =>
              api
                .setBootDevice(vmId, bootDevice)
                .then(() => load?.())
                .catch((e) => toast.error(e.message))}
            class="input !py-1 !text-xs w-auto"
          >
            <option value="hd">{t('vmDetail.hardDisk')}</option>
            <option value="cdrom">{t('vmDetail.cdrom')}</option>
            <option value="network">{t('vmDetail.network')}</option>
          </select>
        </div>
      {/if}
    </div>
  {/if}
</BlockCard>
