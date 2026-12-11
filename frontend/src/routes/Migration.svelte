<script>
  import { onDestroy, onMount } from 'svelte';
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { t } from '$lib/i18n.svelte.js';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import {
    Card,
    CardContent,
    CardDescription,
    CardHeader,
    CardTitle,
  } from '$lib/components/ui/card';
  import PageHeader from '$lib/components/PageHeader.svelte';
  import Alert from '$lib/components/Alert.svelte';
  import Checkbox from '$lib/components/Checkbox.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import PveFolderBrowser from '$lib/components/PveFolderBrowser.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import { formatBytes } from '$lib/utils/format.js';
  import { upsertTask, finishTask } from '$lib/stores/tasks.svelte.js';
  import AccessDenied from './AccessDenied.svelte';
  import SourceList from '$lib/components/migration/SourceList.svelte';
  import ConnectWizard from '$lib/components/migration/ConnectWizard.svelte';
  import GuestPicker from '$lib/components/migration/GuestPicker.svelte';

  const isAdmin = $derived(
    auth.role === 'admin' || (typeof auth.isAdmin === 'function' && auth.isAdmin())
  );

  let loadingSources = $state(true);
  let sourcesError = $state('');
  let sources = $state([]);
  let pools = $state([]);
  let networks = $state([]);

  let selectedHost = $state('');
  let showAddWizard = $state(false);
  let testingHost = $state('');
  let removingHost = $state('');
  let testStatus = $state(null);
  let actionError = $state('');

  let wizardBusy = $state(false);
  let guestBusy = $state(false);
  let destroyed = false;

  const EXPORT_DIR_RE = /^\/[A-Za-z0-9._/-]+$/;
  let localVms = $state([]);
  let vmsError = $state('');
  let exportHost = $state('');
  let exportGuest = $state('');
  let exportDir = $state('');
  let exportDirFreeBytes = $state(null);
  let exportVmid = $state('');
  let exportCompress = $state(true);
  let exporting = $state(false);
  let exportError = $state('');
  let exportResult = $state(null);

  const isIncusContainer = (vm) =>
    Boolean(vm && (vm.type === 'container' || vm.hypervisor === 'incus'));
  const exportableContainers = $derived(localVms.filter(isIncusContainer));
  const kvmGuests = $derived(localVms.filter((vm) => !isIncusContainer(vm)));

  const exportDirTrimmed = $derived(exportDir.trim());
  const exportDirSyntaxValid = $derived(
    exportDirTrimmed === '' ||
      (EXPORT_DIR_RE.test(exportDirTrimmed) && !exportDirTrimmed.includes('..'))
  );
  const exportDirValid = $derived(exportDirTrimmed !== '' && exportDirSyntaxValid);

  const exportVmidParsed = $derived.by(() => {
    const raw = String(exportVmid ?? '').trim();
    if (!raw) return { valid: true, value: 0 };
    if (!/^\d+$/.test(raw)) return { valid: false, value: 0 };
    const n = Number.parseInt(raw, 10);
    if (!Number.isFinite(n) || (n !== 0 && n < 100)) return { valid: false, value: 0 };
    return { valid: true, value: n };
  });

  const busy = $derived(
    loadingSources ||
      Boolean(testingHost) ||
      Boolean(removingHost) ||
      wizardBusy ||
      guestBusy ||
      exporting
  );

  const canExport = $derived(
    !busy && Boolean(exportHost) && Boolean(exportGuest) && exportDirValid && exportVmidParsed.valid
  );

  onMount(() => {
    if (isAdmin) {
      void loadInitial();
    } else {
      loadingSources = false;
    }
  });

  onDestroy(() => {
    destroyed = true;
  });

  async function loadInitial() {
    loadingSources = true;
    sourcesError = '';
    try {
      const [sourcesRes, poolsRes, netsRes, vmsRes] = await Promise.all([
        api.listPveSources(),
        api.listPools().catch(() => []),
        api.listNetworks().catch(() => []),
        api.listVMs().then(
          (data) => ({ ok: true, data }),
          (err) => ({ ok: false, error: err?.message || String(err) })
        ),
      ]);
      if (destroyed) return;
      const list = Array.isArray(sourcesRes?.sources)
        ? sourcesRes.sources
        : Array.isArray(sourcesRes)
          ? sourcesRes
          : [];
      sources = list;
      pools = Array.isArray(poolsRes) ? poolsRes : poolsRes?.pools || [];
      networks = netsRes?.networks || (Array.isArray(netsRes) ? netsRes : []);
      if (vmsRes.ok) {
        localVms = Array.isArray(vmsRes.data) ? vmsRes.data : vmsRes.data?.vms || [];
        vmsError = '';
      } else {
        localVms = [];
        vmsError = vmsRes.error;
      }
      if (list.length > 0 && !list.some((s) => s.host === selectedHost)) {
        selectedHost = list[0].host;
      }
      syncExportDefaults();
    } catch (err) {
      if (destroyed) return;
      sourcesError = err?.message || String(err);
    } finally {
      if (!destroyed) loadingSources = false;
    }
  }

  function handleConnected(source) {
    if (!source?.host) return;
    const idx = sources.findIndex((s) => s.host.toLowerCase() === source.host.toLowerCase());
    if (idx >= 0) {
      sources = sources.map((s, i) => (i === idx ? source : s));
    } else {
      sources = [...sources, source];
    }
    selectedHost = source.host;
    showAddWizard = false;
    testStatus = null;
    actionError = '';
    syncExportDefaults();
    toast.success(t('migration.sourceAdded', { host: source.host }));
  }

  function syncExportDefaults() {
    if (sources.length > 0 && !sources.some((s) => s.host === exportHost)) {
      exportHost = selectedHost || sources[0].host;
    } else if (sources.length === 0) {
      exportHost = '';
    }
    if (
      exportableContainers.length > 0 &&
      !exportableContainers.some((vm) => (vm.id || vm.name) === exportGuest)
    ) {
      exportGuest = exportableContainers[0].id || exportableContainers[0].name;
    } else if (exportableContainers.length === 0) {
      exportGuest = '';
    }
  }

  async function handleExport() {
    if (!canExport) return;
    exporting = true;
    exportError = '';
    exportResult = null;
    const payload = {
      host: exportHost,
      guest: exportGuest,
      dir: exportDirTrimmed,
      vmid: exportVmidParsed.value,
      compress: Boolean(exportCompress),
    };
    const taskId = `pve-export:${payload.host}:${payload.guest}`;
    upsertTask({
      id: taskId,
      kind: 'export',
      title: payload.guest,
      pct: 0,
      message: t('migration.exportingTask', { guest: payload.guest, host: payload.host }),
      status: 'running',
    });

    try {
      const res = await api.exportToPveSource(payload);
      finishTask(
        taskId,
        'success',
        t('migration.exportSuccessTask', { guest: payload.guest }),
        100
      );
      if (!destroyed) {
        exportResult = res || { path: payload.dir, size: 0, vmid: payload.vmid, warnings: [] };
        toast.success(
          t('migration.exportSuccessToast', { guest: payload.guest, host: payload.host })
        );
      }
    } catch (err) {
      const msg = err?.message || String(err);
      finishTask(taskId, 'error', msg, 0);
      if (!destroyed) {
        exportError = msg;
      }
    } finally {
      if (!destroyed) exporting = false;
    }
  }

  async function handleTestSource(host) {
    if (busy || !host) return;
    testingHost = host;
    testStatus = null;
    actionError = '';
    try {
      const res = await api.testPveSource(host);
      if (destroyed) return;
      testStatus = { host, ok: !!res?.ok, guests: res?.guests ?? 0 };
    } catch (err) {
      if (destroyed) return;
      testStatus = { host, ok: false, error: err?.message || String(err) };
    } finally {
      if (!destroyed) testingHost = '';
    }
  }

  async function handleRemoveSource(host) {
    if (busy || !host) return;
    removingHost = host;
    actionError = '';
    try {
      await api.removePveSource(host);
      if (destroyed) return;
      sources = sources.filter((s) => s.host !== host);
      if (testStatus?.host === host) testStatus = null;
      if (selectedHost === host) {
        selectedHost = sources[0]?.host || '';
      }
      syncExportDefaults();
      toast.success(t('migration.disconnected', { host }));
    } catch (err) {
      if (destroyed) return;
      actionError = err?.message || String(err);
    } finally {
      if (!destroyed) removingHost = '';
    }
  }
</script>

{#if !isAdmin}
  <AccessDenied />
{:else}
  <div class="p-3 sm:p-6 pb-8 sm:pb-6 max-w-6xl mx-auto space-y-4 sm:space-y-6">
    <PageHeader title={t('migration.title')} subtitle={t('migration.subtitle')} />

    {#if loadingSources}
      <div
        role="status"
        aria-live="polite"
        class="flex items-center gap-2 text-sm text-muted-foreground bg-muted/30 rounded-lg p-4 border border-border"
      >
        <Spinner size="sm" />
        <span>{t('migration.loadingSources')}</span>
      </div>
    {:else if sourcesError}
      <div class="space-y-3">
        <Alert variant="error">{sourcesError}</Alert>
        <div class="flex justify-end">
          <Button type="button" variant="outline" size="sm" onclick={loadInitial}>
            {t('migration.retry')}
          </Button>
        </div>
      </div>
    {:else if sources.length === 0}
      <Card class="overflow-visible sm:overflow-hidden pb-0 sm:pb-4">
        <CardHeader>
          <CardTitle>{t('migration.addNodeTitle')}</CardTitle>
        </CardHeader>
        <CardContent>
          <ConnectWizard
            disabled={busy}
            showCancel={false}
            onConnected={handleConnected}
            onBusyChange={(v) => (wizardBusy = v)}
          />
        </CardContent>
      </Card>
    {:else}
      {#if actionError}
        <Alert variant="error">{actionError}</Alert>
      {/if}

      <SourceList
        {sources}
        {selectedHost}
        {busy}
        {testingHost}
        {removingHost}
        {testStatus}
        {showAddWizard}
        onSelect={(h) => {
          selectedHost = h;
        }}
        onTest={handleTestSource}
        onRemove={handleRemoveSource}
        onToggleAdd={() => (showAddWizard = !showAddWizard)}
      />

      {#if showAddWizard}
        <Card class="overflow-visible sm:overflow-hidden pb-0 sm:pb-4">
          <CardHeader>
            <CardTitle>{t('migration.addNodeTitle')}</CardTitle>
          </CardHeader>
          <CardContent>
            <ConnectWizard
              disabled={busy}
              showCancel={true}
              onConnected={handleConnected}
              onCancel={() => (showAddWizard = false)}
              onBusyChange={(v) => (wizardBusy = v)}
            />
          </CardContent>
        </Card>
      {/if}

      {#if selectedHost}
        <GuestPicker
          host={selectedHost}
          {pools}
          {networks}
          disabled={busy}
          onBusyChange={(v) => (guestBusy = v)}
        />
      {/if}

      <Card data-testid="pve-export-card" aria-labelledby="pve-export-heading">
        <CardHeader>
          <CardTitle id="pve-export-heading">{t('migration.exportTitle')}</CardTitle>
          <CardDescription>{t('migration.exportDesc')}</CardDescription>
        </CardHeader>
        <CardContent class="space-y-4">
          {#if vmsError}
            <Alert variant="warning">{vmsError}</Alert>
          {/if}

          <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label for="pve-export-host" class="block text-sm font-medium mb-1.5"
                >{t('migration.exportHostLabel')}</label
              >
              <select
                id="pve-export-host"
                value={exportHost}
                onchange={(e) => {
                  exportHost = e.currentTarget.value;
                  exportDirFreeBytes = null;
                  exportError = '';
                  exportResult = null;
                }}
                class="input"
                disabled={busy || sources.length === 0}
              >
                {#each sources as s (s.host)}
                  <option value={s.host}>
                    {s.host}{#if s.port && s.port !== 8006}:{s.port}{/if}
                  </option>
                {/each}
              </select>
            </div>

            <div>
              <label for="pve-export-guest" class="block text-sm font-medium mb-1.5"
                >{t('migration.exportGuestLabel')}</label
              >
              <select
                id="pve-export-guest"
                value={exportGuest}
                onchange={(e) => (exportGuest = e.currentTarget.value)}
                class="input"
                disabled={busy || localVms.length === 0}
              >
                {#if exportableContainers.length === 0}
                  <option value="">{t('migration.exportNoContainers')}</option>
                {/if}
                {#each exportableContainers as vm (vm.id || vm.name)}
                  <option value={vm.id || vm.name}>{vm.alias || vm.name || vm.id}</option>
                {/each}
                {#each kvmGuests as vm (vm.id || vm.name)}
                  <option value={vm.id || vm.name} disabled>
                    {vm.alias || vm.name || vm.id} (KVM — {t('migration.exportRequiresVma')})
                  </option>
                {/each}
              </select>
              {#if kvmGuests.length > 0}
                <p class="text-xs text-muted-foreground mt-1">{t('migration.exportKvmNote')}</p>
              {/if}
            </div>

            <div>
              <label for="pve-export-dir" class="block text-sm font-medium mb-1.5"
                >{t('migration.exportDirLabel')}</label
              >
              <Input
                id="pve-export-dir"
                bind:value={exportDir}
                oninput={() => (exportDirFreeBytes = null)}
                placeholder="/var/lib/vz/dump"
                disabled={busy}
                aria-invalid={!exportDirSyntaxValid ? 'true' : undefined}
                aria-describedby={!exportDirSyntaxValid
                  ? 'pve-export-dir-err'
                  : 'pve-export-dir-hint'}
              />
              <PveFolderBrowser
                host={exportHost}
                path={exportDir}
                disabled={busy}
                onSelect={(selectedPath, meta) => {
                  exportDir = selectedPath;
                  exportDirFreeBytes =
                    typeof meta?.free_bytes === 'number' && meta.free_bytes >= 0
                      ? meta.free_bytes
                      : null;
                }}
              />
              {#if !exportDirSyntaxValid}
                <p id="pve-export-dir-err" class="text-xs text-destructive mt-1">
                  {t('migration.tempDirInvalid')}
                </p>
              {:else}
                <p id="pve-export-dir-hint" class="text-xs text-muted-foreground mt-1">
                  {t('migration.exportDirHint')}
                </p>
                {#if exportDirFreeBytes !== null}
                  <p class="text-xs text-muted-foreground mt-1">
                    {t('migration.tempDirFreeSpace', { size: formatBytes(exportDirFreeBytes) })}
                  </p>
                {/if}
              {/if}
            </div>

            <div>
              <label for="pve-export-vmid" class="block text-sm font-medium mb-1.5"
                >{t('migration.exportVmidLabel')}</label
              >
              <Input
                id="pve-export-vmid"
                type="number"
                min="100"
                step="1"
                bind:value={exportVmid}
                placeholder={t('migration.exportVmidPlaceholder')}
                disabled={busy}
                aria-invalid={!exportVmidParsed.valid ? 'true' : undefined}
                aria-describedby={!exportVmidParsed.valid
                  ? 'pve-export-vmid-err'
                  : 'pve-export-vmid-hint'}
              />
              {#if !exportVmidParsed.valid}
                <p id="pve-export-vmid-err" class="text-xs text-destructive mt-1">
                  {t('migration.exportVmidInvalid')}
                </p>
              {:else}
                <p id="pve-export-vmid-hint" class="text-xs text-muted-foreground mt-1">
                  {t('migration.exportVmidHint')}
                </p>
              {/if}
            </div>
          </div>

          <div class="pt-1">
            <Checkbox
              id="pve-export-compress"
              bind:checked={exportCompress}
              disabled={busy}
              label={t('migration.exportCompress')}
              description={t('migration.exportCompressHint')}
            />
          </div>

          {#if exporting}
            <div
              role="status"
              aria-live="polite"
              class="flex items-center gap-2 text-xs text-muted-foreground bg-muted/30 rounded-md p-3 border border-border"
            >
              <Spinner size="sm" />
              <span>
                {t('migration.exportingStatus', { guest: exportGuest, host: exportHost })}
              </span>
            </div>
          {/if}

          {#if exportError}
            <Alert variant="error">{exportError}</Alert>
          {/if}

          {#if exportResult}
            <div
              data-testid="pve-export-result"
              class="rounded-md border border-success/30 bg-success/10 p-3.5 space-y-2.5 text-xs"
            >
              <div class="flex items-center gap-2 text-sm font-medium text-foreground">
                <Icon name="checkCircle" size={16} class="text-success shrink-0" />
                <span>{t('migration.exportResultTitle')}</span>
              </div>
              <dl class="grid grid-cols-1 sm:grid-cols-3 gap-2">
                <div>
                  <dt class="text-muted-foreground">{t('migration.exportResultPath')}</dt>
                  <dd class="font-mono text-foreground break-all">{exportResult.path || '—'}</dd>
                </div>
                <div>
                  <dt class="text-muted-foreground">{t('migration.exportResultSize')}</dt>
                  <dd class="font-mono text-foreground">
                    {exportResult.size != null ? formatBytes(exportResult.size) : '—'}
                  </dd>
                </div>
                <div>
                  <dt class="text-muted-foreground">{t('migration.exportResultVmid')}</dt>
                  <dd class="font-mono text-foreground">{exportResult.vmid || '—'}</dd>
                </div>
              </dl>
              {#if Array.isArray(exportResult.warnings) && exportResult.warnings.length > 0}
                <Alert variant="warning" title={t('migration.exportWarningsTitle')}>
                  <ul class="list-disc pl-4 mt-1 space-y-0.5">
                    {#each exportResult.warnings as w, i (`${i}:${w}`)}
                      <li>{w}</li>
                    {/each}
                  </ul>
                </Alert>
              {/if}
            </div>
          {/if}

          <div class="flex justify-end pt-1">
            <Button type="button" class="min-h-11" disabled={!canExport} onclick={handleExport}>
              {#if exporting}
                <Spinner size="sm" color="text-white" />
                <span>{t('migration.exportingBtn')}</span>
              {:else}
                <Icon name="upload" size={14} />
                <span>{t('migration.exportBtn')}</span>
              {/if}
            </Button>
          </div>
        </CardContent>
      </Card>
    {/if}
  </div>
{/if}
