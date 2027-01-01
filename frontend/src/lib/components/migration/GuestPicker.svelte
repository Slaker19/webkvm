<script>
  import { onDestroy, untrack } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { upsertTask, finishTask } from '$lib/stores/tasks.svelte.js';
  import { vmDiskPools, containerPools, isIncusPool } from '$lib/purpose.js';
  import { t } from '$lib/i18n.svelte.js';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Badge } from '$lib/components/ui/badge';
  import Alert from '$lib/components/Alert.svelte';
  import Checkbox from '$lib/components/Checkbox.svelte';
  import ProgressBar from '$lib/components/ProgressBar.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import EmptyState from '$lib/components/EmptyState.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import PveFolderBrowser from '$lib/components/PveFolderBrowser.svelte';
  import { formatBytes } from '$lib/utils/format.js';
  import { defaultNetwork } from '$lib/utils/networkLabel.js';
  import PreflightChecks from './PreflightChecks.svelte';
  import ImportReport from './ImportReport.svelte';

  const TEMP_DIR_RE = /^\/[A-Za-z0-9._/-]+$/;

  let {
    host = '',
    pools = [],
    networks = [],
    disabled = false,
    onBusyChange = () => {},
    onImported = () => {},
  } = $props();

  let loadingGuests = $state(false);
  let guestsError = $state('');
  let guests = $state([]);
  let selectedKeys = $state([]);
  let focusedKey = $state('');
  let destNames = $state({});

  let destPool = $state('');
  let destNetwork = $state('');
  let keepMac = $state(false);
  let autostart = $state(false);
  let netMode = $state('keep');
  let netIp = $state('');
  let netGw = $state('');
  let mode = $state('snapshot');
  let tempDir = $state('');
  let tempDirFreeBytes = $state(null);

  let preflightMap = $state({});
  let checkingQueue = $state(false);
  let preflightProgress = $state(null);

  let queueItems = $state([]);
  let queueRunning = $state(false);
  let queueCancelRequested = $state(false);
  let showReport = $state(false);
  let retryingKey = $state('');

  let destroyed = false;
  let loadSeq = 0;
  let preflightTimer = null;

  const guestKey = (g) => `${g.node}:${g.vmid}`;
  const ownBusy = $derived(loadingGuests || checkingQueue || queueRunning || Boolean(retryingKey));
  const busy = $derived(disabled || ownBusy);

  const selectedGuests = $derived(
    selectedKeys.map((k) => guests.find((g) => guestKey(g) === k)).filter(Boolean)
  );
  const focusedGuest = $derived(guests.find((g) => guestKey(g) === focusedKey) || null);
  const allSelected = $derived(guests.length > 0 && selectedGuests.length === guests.length);
  const someSelected = $derived(selectedGuests.length > 0 && !allSelected);

  const tempDirTrimmed = $derived(tempDir.trim());
  const tempDirValid = $derived(
    tempDirTrimmed === '' || (TEMP_DIR_RE.test(tempDirTrimmed) && !tempDirTrimmed.includes('..'))
  );

  const compatibleDiskPools = $derived.by(() => {
    const d = vmDiskPools(pools).filter((p) => !isIncusPool(p));
    if (d.length > 0) return d;
    return pools.filter((p) => !isIncusPool(p));
  });

  const compatibleContainerPools = $derived(containerPools(pools));

  function computeAvailablePools(guestList) {
    const types = guestList.map((g) => g.type);
    const hasLxc = types.includes('lxc');
    const hasQemu = types.includes('qemu');
    if (hasLxc && !hasQemu) {
      return compatibleContainerPools.length > 0 ? compatibleContainerPools : pools;
    }
    if (hasQemu && !hasLxc) {
      return compatibleDiskPools.length > 0 ? compatibleDiskPools : pools;
    }
    const merged = [...compatibleDiskPools, ...compatibleContainerPools];
    const unique = [];
    for (const p of merged) {
      if (!unique.some((u) => u.name === p.name)) unique.push(p);
    }
    return unique.length > 0 ? unique : pools;
  }

  const availablePools = $derived(computeAvailablePools(selectedGuests));

  function syncDestPool(nextGuests = selectedGuests, nextFocused = focusedGuest) {
    if (nextGuests.length === 0) {
      destPool = '';
      return;
    }
    const poolChoices = computeAvailablePools(nextGuests);
    const types = nextGuests.map((g) => g.type);
    const hasLxc = types.includes('lxc');
    const hasQemu = types.includes('qemu');

    if (hasQemu && !hasLxc) {
      if (!destPool || !compatibleDiskPools.some((p) => p.name === destPool)) {
        destPool = compatibleDiskPools[0]?.name || poolChoices[0]?.name || 'webkvm-disks';
      }
      return;
    }
    if (hasLxc && !hasQemu) {
      if (!destPool || !compatibleContainerPools.some((p) => p.name === destPool)) {
        destPool = compatibleContainerPools[0]?.name || poolChoices[0]?.name || 'webkvm-disks';
      }
      return;
    }
    // Mixed selection: follow the newly focused guest type if current destPool is incompatible
    if (nextFocused?.type === 'qemu' && !compatibleDiskPools.some((p) => p.name === destPool)) {
      destPool = compatibleDiskPools[0]?.name || poolChoices[0]?.name || 'webkvm-disks';
      return;
    }
    if (nextFocused?.type === 'lxc' && !compatibleContainerPools.some((p) => p.name === destPool)) {
      destPool = compatibleContainerPools[0]?.name || poolChoices[0]?.name || 'webkvm-disks';
      return;
    }
    if (!destPool || !poolChoices.some((p) => p.name === destPool)) {
      destPool = poolChoices[0]?.name || 'webkvm-disks';
    }
  }

  const blockedGuests = $derived.by(() =>
    selectedGuests
      .map((g) => {
        const k = guestKey(g);
        const entry = preflightMap[k];
        if (!entry || entry.sig !== sigFor(g) || entry.status !== 'blocked') return null;
        const reasons = (entry.checks || []).filter((c) => !c.ok).map((c) => c.detail);
        return { key: k, name: (destNames[k] ?? g.name ?? '').trim() || `VM ${g.vmid}`, reasons };
      })
      .filter(Boolean)
  );

  const focusedPreflight = $derived.by(() => {
    if (!focusedGuest) return null;
    const entry = preflightMap[focusedKey];
    return entry && entry.sig === sigFor(focusedGuest) ? entry : { status: 'idle', checks: [] };
  });

  const importDisabledReason = $derived.by(() => {
    if (!tempDirValid) return t('migration.importDisabledTempDirHint');
    if (blockedGuests.length > 0) return t('migration.importDisabledBlockedHint');
    return '';
  });

  const queueDoneCount = $derived(
    queueItems.filter(
      (it) => it.status === 'done' || it.status === 'error' || it.status === 'cancelled'
    ).length
  );
  const queueActiveIndex = $derived(queueItems.findIndex((it) => it.status === 'importing'));
  const queueProgressPct = $derived(
    queueItems.length > 0 ? Math.round((queueDoneCount / queueItems.length) * 100) : 0
  );

  $effect(() => {
    onBusyChange(ownBusy);
  });

  $effect(() => {
    syncDestPool(selectedGuests, focusedGuest);
  });

  $effect(() => {
    if (!destNetwork && networks.length > 0) {
      destNetwork = networks.some((n) => n.name === 'default')
        ? 'default'
        : defaultNetwork(networks);
    }
  });

  $effect(() => {
    const currentHost = host;
    if (!currentHost) {
      guests = [];
      guestsError = '';
      resetSelection();
      return;
    }
    let cancelled = false;
    untrack(() => {
      resetSelection();
      void fetchGuests(currentHost, () => cancelled);
    });
    return () => {
      cancelled = true;
    };
  });

  $effect(() => {
    const g = focusedGuest;
    const k = focusedKey;
    const currentHost = host;
    const isSelected = Boolean(k && selectedKeys.includes(k));
    if (
      !currentHost ||
      !g ||
      !isSelected ||
      !tempDirValid ||
      queueRunning ||
      showReport ||
      checkingQueue
    ) {
      return;
    }
    const sig = sigFor(g);
    const cur = untrack(() => preflightMap[k]);
    if (cur && cur.sig === sig && ['ok', 'blocked', 'checking', 'error'].includes(cur.status)) {
      return;
    }
    const timer = setTimeout(() => {
      if (!destroyed && host === currentHost && focusedKey === k) {
        void runPreflightForGuest(g);
      }
    }, 500);
    preflightTimer = timer;
    return () => {
      clearTimeout(timer);
      if (preflightTimer === timer) preflightTimer = null;
    };
  });

  onDestroy(() => {
    destroyed = true;
    if (preflightTimer) clearTimeout(preflightTimer);
    onBusyChange(false);
  });

  function sigFor(g) {
    const k = guestKey(g);
    return JSON.stringify([
      host,
      g.node,
      g.vmid,
      g.type,
      (destNames[k] ?? g.name ?? '').trim(),
      destPool,
      destNetwork,
      mode,
      tempDirTrimmed,
    ]);
  }

  function resetSelection() {
    if (preflightTimer) clearTimeout(preflightTimer);
    selectedKeys = [];
    focusedKey = '';
    destPool = '';
    destNames = {};
    tempDirFreeBytes = null;
    preflightMap = {};
    queueItems = [];
    queueRunning = false;
    queueCancelRequested = false;
    showReport = false;
    checkingQueue = false;
    preflightProgress = null;
  }

  function formatRam(mb) {
    if (!Number.isFinite(mb) || mb <= 0) return '0 MB';
    if (mb >= 1024 && mb % 1024 === 0) return `${mb / 1024} GB`;
    return mb >= 1024 ? `${(mb / 1024).toFixed(1)} GB` : `${mb} MB`;
  }

  function ensureDefaultsForGuest(g) {
    const k = guestKey(g);
    if (destNames[k] === undefined) {
      destNames = { ...destNames, [k]: g.name || '' };
    }
    if (!destNetwork && networks.length > 0) {
      destNetwork = networks.some((n) => n.name === 'default')
        ? 'default'
        : defaultNetwork(networks);
    }
  }

  function toggleGuest(g) {
    if (busy) return;
    const k = guestKey(g);
    let nextKeys;
    let nextFocus;
    if (selectedKeys.includes(k)) {
      nextKeys = selectedKeys.filter((x) => x !== k);
      nextFocus = focusedKey === k ? nextKeys[nextKeys.length - 1] || '' : focusedKey;
    } else {
      ensureDefaultsForGuest(g);
      nextKeys = [...selectedKeys, k];
      nextFocus = k;
    }
    selectedKeys = nextKeys;
    focusedKey = nextFocus;
    const nextGuests = nextKeys
      .map((key) => guests.find((item) => guestKey(item) === key))
      .filter(Boolean);
    const nextFocused = guests.find((item) => guestKey(item) === nextFocus) || null;
    syncDestPool(nextGuests, nextFocused);
  }

  function focusGuest(g) {
    if (busy) return;
    const k = guestKey(g);
    ensureDefaultsForGuest(g);
    const nextKeys = selectedKeys.includes(k) ? selectedKeys : [...selectedKeys, k];
    selectedKeys = nextKeys;
    focusedKey = k;
    const nextGuests = nextKeys
      .map((key) => guests.find((item) => guestKey(item) === key))
      .filter(Boolean);
    syncDestPool(nextGuests, g);
  }

  function selectAllGuests(select) {
    if (busy) return;
    if (!select) {
      selectedKeys = [];
      focusedKey = '';
      syncDestPool([], null);
      return;
    }
    const nextNames = { ...destNames };
    const nextKeys = [];
    for (const g of guests) {
      const k = guestKey(g);
      nextKeys.push(k);
      if (nextNames[k] === undefined) nextNames[k] = g.name || '';
    }
    destNames = nextNames;
    selectedKeys = nextKeys;
    const nextFocus =
      !focusedKey || !nextKeys.includes(focusedKey) ? nextKeys[0] || '' : focusedKey;
    focusedKey = nextFocus;
    const nextFocused = guests.find((item) => guestKey(item) === nextFocus) || null;
    syncDestPool(guests, nextFocused);
  }

  async function fetchGuests(targetHost, isCancelled = () => false) {
    if (!targetHost) return;
    const seq = ++loadSeq;
    loadingGuests = true;
    guestsError = '';
    try {
      const res = await api.listPveSourceGuests(targetHost);
      if (destroyed || isCancelled() || seq !== loadSeq) return;
      guests = Array.isArray(res?.guests) ? res.guests : Array.isArray(res) ? res : [];
    } catch (err) {
      if (destroyed || isCancelled() || seq !== loadSeq) return;
      guests = [];
      guestsError = err?.message || String(err);
    } finally {
      if (!destroyed && !isCancelled() && seq === loadSeq) loadingGuests = false;
    }
  }

  async function runPreflightForGuest(g) {
    const k = guestKey(g);
    const targetHost = host;
    const sig = sigFor(g);
    preflightMap = { ...preflightMap, [k]: { status: 'checking', checks: [], error: '', sig } };
    try {
      const res = await api.preflightPveSource(targetHost, {
        node: g.node,
        vmid: g.vmid,
        type: g.type,
        name: (destNames[k] ?? g.name ?? '').trim(),
        pool: destPool || '',
        network: destNetwork || '',
        temp_dir: tempDirTrimmed,
      });
      if (destroyed || host !== targetHost || sigFor(g) !== sig) return 'stale';
      const checks = Array.isArray(res?.checks) ? res.checks : [];
      const ok =
        typeof res?.ok === 'boolean' ? res.ok : checks.length === 0 || checks.every((c) => c.ok);
      preflightMap = {
        ...preflightMap,
        [k]: { status: ok ? 'ok' : 'blocked', ok, checks, error: '', sig },
      };
      return ok ? 'ok' : 'blocked';
    } catch (err) {
      if (destroyed || host !== targetHost) return 'stale';
      preflightMap = {
        ...preflightMap,
        [k]: { status: 'error', ok: false, checks: [], error: err?.message || String(err), sig },
      };
      return 'error';
    }
  }

  async function executeImportItem(idx) {
    const item = queueItems[idx];
    if (!item || destroyed) return;
    const payload = {
      node: item.guest.node,
      vmid: item.guest.vmid,
      type: item.guest.type,
      name: item.destName,
      pool: item.pool,
      network: item.network,
      keep_mac: item.keepMac,
      autostart: item.autostart,
      net_mode: netMode,
      net_ip: netMode === 'static' ? netIp : '',
      net_gw: netMode === 'static' ? netGw : '',
      mode: item.mode,
      temp_dir: item.tempDir,
    };
    const label = payload.name || `PVE ${payload.vmid}`;
    const taskId = `pve-import:${host}:${payload.node}:${payload.vmid}`;
    queueItems[idx] = { ...item, status: 'importing', error: '' };
    upsertTask({
      id: taskId,
      kind: 'import',
      title: label,
      pct: 0,
      message: t('migration.importingTask', { name: label }),
      status: 'running',
    });

    try {
      const res = await api.importFromPveSource(host, payload);
      const doneMsg = res?.name ? t('vms.importedAs', { name: res.name }) : t('vms.imported');
      finishTask(taskId, 'success', doneMsg, 100);
      if (!destroyed) {
        queueItems[idx] = {
          ...queueItems[idx],
          status: 'done',
          result: res || { status: 'imported', name: label },
          warnings: Array.isArray(res?.warnings) ? res.warnings : [],
          error: '',
        };
        onImported(res);
      }
    } catch (err) {
      const msg = err?.message || String(err);
      finishTask(taskId, 'error', msg, 0);
      if (!destroyed) {
        queueItems[idx] = { ...queueItems[idx], status: 'error', error: msg };
      }
    }
  }

  async function handleSubmitImport(e) {
    e?.preventDefault();
    if (busy || selectedGuests.length === 0 || !tempDirValid || blockedGuests.length > 0) return;
    if (preflightTimer) clearTimeout(preflightTimer);

    const toCheck = selectedGuests.filter((g) => {
      const entry = preflightMap[guestKey(g)];
      return !entry || entry.sig !== sigFor(g) || entry.status !== 'ok';
    });

    if (toCheck.length > 0) {
      checkingQueue = true;
      let anyBlockedOrErr = false;
      for (let i = 0; i < toCheck.length; i++) {
        if (destroyed) break;
        preflightProgress = { current: i + 1, total: toCheck.length };
        const outcome = await runPreflightForGuest(toCheck[i]);
        if (outcome === 'blocked' || outcome === 'error') anyBlockedOrErr = true;
      }
      if (destroyed) return;
      checkingQueue = false;
      preflightProgress = null;
      if (anyBlockedOrErr || blockedGuests.length > 0) return;
    }

    queueItems = selectedGuests.map((g) => {
      const k = guestKey(g);
      return {
        key: k,
        guest: g,
        destName: (destNames[k] ?? g.name ?? '').trim(),
        pool: destPool || '',
        network: destNetwork || '',
        mode,
        keepMac: Boolean(keepMac),
        autostart: Boolean(autostart),
        tempDir: tempDirTrimmed,
        status: 'pending',
        result: null,
        warnings: [],
        error: '',
      };
    });

    queueRunning = true;
    queueCancelRequested = false;
    showReport = false;

    for (let i = 0; i < queueItems.length; i++) {
      if (destroyed) break;
      if (queueCancelRequested) {
        queueItems = queueItems.map((it, idx) =>
          idx >= i && it.status === 'pending' ? { ...it, status: 'cancelled' } : it
        );
        break;
      }
      await executeImportItem(i);
    }

    if (!destroyed) {
      if (queueCancelRequested) {
        queueItems = queueItems.map((it) =>
          it.status === 'pending' ? { ...it, status: 'cancelled' } : it
        );
      }
      queueRunning = false;
      queueCancelRequested = false;
      showReport = true;
    }
  }

  async function retryQueueItem(key) {
    if (busy || queueRunning || retryingKey) return;
    const idx = queueItems.findIndex((it) => it.key === key);
    if (idx < 0) return;
    retryingKey = key;
    await executeImportItem(idx);
    if (!destroyed) retryingKey = '';
  }

  function queueRowStatus(g) {
    const k = guestKey(g);
    const entry = preflightMap[k];
    if (!entry || entry.sig !== sigFor(g))
      return { type: 'idle', label: t('migration.preflightIdle') };
    if (entry.status === 'checking')
      return { type: 'checking', label: t('migration.preflightChecking') };
    if (entry.status === 'ok') return { type: 'ok', label: t('migration.preflightReady') };
    if (entry.status === 'blocked') {
      const detail = (entry.checks || []).find((c) => !c.ok)?.detail || '';
      return { type: 'blocked', label: t('migration.preflightBlocked'), detail };
    }
    if (entry.status === 'error') {
      return { type: 'error', label: t('migration.preflightError'), detail: entry.error };
    }
    return { type: 'idle', label: t('migration.preflightIdle') };
  }
</script>

<section aria-labelledby="migration-guests-heading" class="space-y-4">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="min-w-0">
      <h2 id="migration-guests-heading" class="text-base font-semibold">
        {t('migration.guestsTitle', { host })}
      </h2>
      <p class="text-xs text-muted-foreground">{t('migration.selectGuest')}</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if guests.length > 0 && !queueRunning && !showReport}
        <Button
          type="button"
          variant="outline"
          size="sm"
          class="min-h-11"
          disabled={busy || allSelected}
          onclick={() => selectAllGuests(true)}
        >
          {t('migration.selectAll')}
        </Button>
        <Button
          type="button"
          variant="outline"
          size="sm"
          class="min-h-11"
          disabled={busy || selectedGuests.length === 0}
          onclick={() => selectAllGuests(false)}
        >
          {t('migration.selectNone')}
        </Button>
      {/if}
      <Button
        type="button"
        variant="outline"
        size="sm"
        class="min-h-11"
        disabled={busy || !host}
        onclick={() => fetchGuests(host)}
      >
        <Icon name="refresh" size={14} />
        <span>{t('migration.refreshGuests')}</span>
      </Button>
    </div>
  </div>

  {#if loadingGuests}
    <div
      role="status"
      aria-live="polite"
      class="flex items-center gap-2 text-xs text-muted-foreground bg-muted/30 rounded-md p-3 border border-border"
    >
      <Spinner size="sm" />
      <span>{t('migration.loadingGuests')}</span>
    </div>
  {:else if guestsError}
    <div class="space-y-2">
      <Alert variant="error">{guestsError}</Alert>
      <div class="flex justify-end">
        <Button
          type="button"
          variant="outline"
          size="sm"
          class="min-h-11"
          disabled={busy}
          onclick={() => fetchGuests(host)}
        >
          {t('migration.retry')}
        </Button>
      </div>
    </div>
  {:else if guests.length === 0}
    <div class="rounded-lg border border-border bg-card">
      <EmptyState compact icon="server" title={t('migration.noGuests')} />
    </div>
  {:else if showReport}
    <ImportReport
      items={queueItems}
      {busy}
      {retryingKey}
      onRetryItem={retryQueueItem}
      onReset={resetSelection}
    />
  {:else}
    <div class="rounded-lg border border-border bg-card overflow-x-auto">
      <table class="w-full text-left text-sm border-collapse">
        <thead>
          <tr class="border-b border-border bg-muted/40 text-xs font-medium text-muted-foreground">
            <th scope="col" class="px-3 py-2.5 w-10">
              <label class="inline-flex items-center justify-center cursor-pointer">
                <input
                  type="checkbox"
                  checked={allSelected}
                  indeterminate={someSelected}
                  disabled={busy}
                  aria-label={allSelected ? t('migration.selectNone') : t('migration.selectAll')}
                  onchange={(e) => selectAllGuests(e.currentTarget.checked)}
                  class="h-4 w-4 accent-accent cursor-pointer disabled:cursor-not-allowed"
                />
                <span class="sr-only">{t('migration.selectCol')}</span>
              </label>
            </th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colGuest')}</th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colType')}</th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colStatus')}</th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colVcpus')}</th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colRam')}</th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colDisks')}</th>
            <th scope="col" class="px-3 py-2.5">{t('migration.colSnapshots')}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-border">
          {#each guests as g (guestKey(g))}
            {@const key = guestKey(g)}
            {@const isSelected = selectedKeys.includes(key)}
            {@const isFocused = focusedKey === key}
            {@const guestLabel = g.name || `VM ${g.vmid}`}
            <tr
              aria-selected={isSelected}
              class="transition-colors {isFocused
                ? 'bg-accent/15 ring-1 ring-inset ring-accent/40'
                : isSelected
                  ? 'bg-accent/5'
                  : 'hover:bg-muted/40'}"
            >
              <td class="px-3 py-2.5">
                <label class="inline-flex items-center justify-center cursor-pointer">
                  <input
                    type="checkbox"
                    id="mig-guest-{g.node}-{g.vmid}"
                    checked={isSelected}
                    disabled={busy}
                    aria-label={t('migration.selectGuestLabel', { name: guestLabel, vmid: g.vmid })}
                    onchange={() => toggleGuest(g)}
                    class="h-4 w-4 accent-accent cursor-pointer disabled:cursor-not-allowed"
                  />
                </label>
              </td>
              <td class="px-3 py-2.5">
                <button
                  type="button"
                  disabled={busy}
                  aria-pressed={isFocused}
                  aria-label={t('migration.focusGuestLabel', { name: guestLabel, vmid: g.vmid })}
                  onclick={() => focusGuest(g)}
                  class="text-left flex items-center gap-2 flex-wrap focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent rounded"
                >
                  <span class="font-medium text-foreground">{guestLabel}</span>
                  <span class="text-xs font-mono text-muted-foreground">#{g.vmid}</span>
                  {#if g.node}
                    <span class="text-xs font-mono text-muted-foreground">{g.node}</span>
                  {/if}
                  {#if isFocused}
                    <Badge variant="info">{t('migration.focusedBadge')}</Badge>
                  {/if}
                </button>
              </td>
              <td class="px-3 py-2.5">
                <Badge variant="secondary"
                  >{g.type === 'lxc' ? t('migration.typeCt') : t('migration.typeVm')}</Badge
                >
              </td>
              <td class="px-3 py-2.5">
                <Badge variant={g.status === 'running' ? 'success' : 'outline'}>
                  {g.status === 'running'
                    ? t('migration.statusRunning')
                    : t('migration.statusStopped')}
                </Badge>
              </td>
              <td class="px-3 py-2.5 font-mono text-xs">{g.vcpus}</td>
              <td class="px-3 py-2.5 font-mono text-xs">{formatRam(g.memory_mb)}</td>
              <td class="px-3 py-2.5 font-mono text-xs">{g.disks_gb ?? 0} GB</td>
              <td class="px-3 py-2.5 font-mono text-xs">{g.snapshots ?? 0}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>

    {#if queueRunning}
      <div class="rounded-lg border border-border bg-card p-4 space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h3 class="text-sm font-semibold">{t('migration.queueRunningTitle')}</h3>
            <p class="text-xs text-muted-foreground">{t('migration.importing')}</p>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            class="min-h-11"
            disabled={queueCancelRequested}
            onclick={() => (queueCancelRequested = true)}
          >
            {queueCancelRequested ? t('migration.cancellingQueue') : t('migration.cancelQueue')}
          </Button>
        </div>

        <div role="status" aria-live="polite" class="space-y-1.5">
          <ProgressBar
            value={queueProgressPct}
            label={t('migration.queueProgress', {
              current: queueActiveIndex >= 0 ? queueActiveIndex + 1 : queueDoneCount,
              total: queueItems.length,
            })}
            showValue={true}
          />
        </div>

        <ul class="space-y-2 list-none m-0 p-0">
          {#each queueItems as it (it.key)}
            {@const label = it.destName || it.guest.name || `VM ${it.guest.vmid}`}
            <li
              class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-muted/20 px-3 py-2.5 text-xs"
            >
              <div class="min-w-0 flex-1 space-y-0.5">
                <div class="flex items-center gap-2 font-medium text-foreground">
                  {#if it.status === 'importing'}
                    <Spinner size="sm" />
                  {:else if it.status === 'done'}
                    <Icon name="checkCircle" size={14} class="text-success shrink-0" />
                  {:else if it.status === 'error'}
                    <Icon name="alertCircle" size={14} class="text-destructive shrink-0" />
                  {:else}
                    <Icon name="clock" size={14} class="text-muted-foreground shrink-0" />
                  {/if}
                  <span class="truncate">{label}</span>
                </div>
                {#if it.status === 'error' && it.error}
                  <p class="text-destructive break-words">{it.error}</p>
                {/if}
              </div>
              <div class="flex items-center gap-2">
                <Badge
                  variant={it.status === 'done'
                    ? 'success'
                    : it.status === 'error'
                      ? 'destructive'
                      : 'outline'}
                >
                  {#if it.status === 'pending'}{t('migration.rowStatusPending')}
                  {:else if it.status === 'importing'}{t('migration.rowStatusImporting')}
                  {:else if it.status === 'done'}{t('migration.rowStatusDone', {
                      name: it.result?.name || label,
                    })}
                  {:else if it.status === 'error'}{t('migration.rowStatusError')}
                  {:else}{t('migration.rowStatusCancelled')}
                  {/if}
                </Badge>
                {#if it.status === 'error'}
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    class="min-h-11"
                    disabled={queueRunning || Boolean(retryingKey)}
                    onclick={() => retryQueueItem(it.key)}
                  >
                    {t('migration.retry')}
                  </Button>
                {/if}
              </div>
            </li>
          {/each}
        </ul>
      </div>
    {:else if selectedGuests.length > 0}
      <form
        onsubmit={handleSubmitImport}
        class="rounded-lg border border-border bg-card p-4 space-y-4"
      >
        <h3 class="text-sm font-semibold">{t('migration.destTitle')}</h3>

        {#if selectedGuests.some((g) => (g.snapshots || 0) > 0)}
          <Alert variant="warning">{t('migration.snapshotsWarning')}</Alert>
        {/if}
        {#if selectedGuests.some((g) => g.type === 'lxc')}
          <Alert variant="warning">{t('migration.lxcMpWarning')}</Alert>
        {/if}

        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label for="pve-dest-pool" class="block text-sm font-medium mb-1.5"
              >{t('vms.storagePoolLabel')}</label
            >
            <select
              id="pve-dest-pool"
              bind:value={destPool}
              class="input"
              disabled={busy || availablePools.length === 0}
            >
              {#if availablePools.length === 0}
                <option value="webkvm-disks">webkvm-disks</option>
              {/if}
              {#each availablePools as p (p.name)}
                <option value={p.name}>{p.name}</option>
              {/each}
            </select>
          </div>

          <div>
            <label for="pve-dest-network" class="block text-sm font-medium mb-1.5"
              >{t('vms.networkLabel')}</label
            >
            <select id="pve-dest-network" bind:value={destNetwork} class="input" disabled={busy}>
              <option value="">{t('vms.poolDefault')}</option>
              {#each networks as n (n.name)}
                <option value={n.name}>{n.name}</option>
              {/each}
            </select>
          </div>

          <div>
            <label for="pve-mode" class="block text-sm font-medium mb-1.5"
              >{t('migration.modeLabel')}</label
            >
            <select id="pve-mode" bind:value={mode} class="input" disabled={busy}>
              <option value="snapshot">{t('migration.modeSnapshot')}</option>
              <option value="stop">{t('migration.modeStop')}</option>
            </select>
          </div>

          <div>
            <label for="pve-temp-dir" class="block text-sm font-medium mb-1.5"
              >{t('migration.tempDirLabel')}</label
            >
            <Input
              id="pve-temp-dir"
              bind:value={tempDir}
              oninput={() => (tempDirFreeBytes = null)}
              placeholder="/var/tmp"
              disabled={busy}
              aria-invalid={!tempDirValid ? 'true' : undefined}
              aria-describedby={!tempDirValid ? 'pve-temp-dir-err' : 'pve-temp-dir-hint'}
            />
            <PveFolderBrowser
              {host}
              path={tempDir}
              disabled={busy}
              onSelect={(selectedPath, meta) => {
                tempDir = selectedPath;
                tempDirFreeBytes =
                  typeof meta?.free_bytes === 'number' && meta.free_bytes >= 0
                    ? meta.free_bytes
                    : null;
              }}
            />
            {#if !tempDirValid}
              <p id="pve-temp-dir-err" class="text-xs text-destructive mt-1">
                {t('migration.tempDirInvalid')}
              </p>
            {:else}
              <p id="pve-temp-dir-hint" class="text-xs text-muted-foreground mt-1">
                {t('migration.tempDirHint')}
              </p>
              {#if tempDirFreeBytes !== null}
                <p class="text-xs text-muted-foreground mt-1">
                  {t('migration.tempDirFreeSpace', { size: formatBytes(tempDirFreeBytes) })}
                </p>
              {/if}
            {/if}
          </div>
        </div>

        <div class="space-y-2">
          <label for="pve-net-mode" class="block text-sm font-medium"
            >{t('migration.netModeLabel')}</label
          >
          <select id="pve-net-mode" bind:value={netMode} class="input" disabled={busy}>
            <option value="keep">{t('migration.netKeep')}</option>
            <option value="dhcp">{t('migration.netDhcp')}</option>
            <option value="static">{t('migration.netStatic')}</option>
          </select>
          {#if netMode === 'static'}
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <Input
                id="pve-net-ip"
                bind:value={netIp}
                placeholder="192.168.1.50/24"
                disabled={busy}
              />
              <Input id="pve-net-gw" bind:value={netGw} placeholder="192.168.1.1" disabled={busy} />
            </div>
          {/if}
          <p class="text-xs text-muted-foreground">{t('migration.netHint')}</p>
        </div>

        <div class="flex flex-wrap gap-4 pt-1">
          <Checkbox
            id="pve-keep-mac"
            bind:checked={keepMac}
            disabled={busy}
            label={t('migration.keepMac')}
          />
          <Checkbox
            id="pve-autostart"
            bind:checked={autostart}
            disabled={busy}
            label={t('migration.autostart')}
            description={t('migration.autostartHelp')}
          />
        </div>

        <Alert variant="info">{t('migration.sourceUntouchedNotice')}</Alert>

        <div class="space-y-2 border-t border-border/60 pt-3">
          <h4 class="text-xs font-semibold text-foreground">
            {t('migration.queueTitle', { n: selectedGuests.length })}
          </h4>
          <ul class="space-y-2 list-none m-0 p-0">
            {#each selectedGuests as g (guestKey(g))}
              {@const k = guestKey(g)}
              {@const isFocused = k === focusedKey}
              {@const st = queueRowStatus(g)}
              {@const inputId = isFocused ? 'pve-dest-name' : `pve-dest-name-${g.node}-${g.vmid}`}
              <li
                class="rounded-md border p-3 space-y-2 {isFocused
                  ? 'border-accent bg-accent/5'
                  : 'border-border bg-muted/15'}"
              >
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="flex items-center gap-2 flex-wrap min-w-0">
                    <button
                      type="button"
                      disabled={busy}
                      onclick={() => (focusedKey = k)}
                      class="text-xs font-semibold text-foreground hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent rounded"
                    >
                      {g.name || `VM ${g.vmid}`} (#{g.vmid})
                    </button>
                    <Badge variant="secondary"
                      >{g.type === 'lxc' ? t('migration.typeCt') : t('migration.typeVm')}</Badge
                    >
                    <Badge
                      variant={st.type === 'ok'
                        ? 'success'
                        : st.type === 'blocked'
                          ? 'destructive'
                          : st.type === 'error'
                            ? 'warning'
                            : 'outline'}
                    >
                      {st.label}
                    </Badge>
                  </div>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    class="min-h-11"
                    disabled={busy}
                    aria-label={t('migration.removeFromQueue', { name: g.name || `VM ${g.vmid}` })}
                    onclick={() => toggleGuest(g)}
                  >
                    <Icon name="x" size={14} />
                  </Button>
                </div>

                <div>
                  <label for={inputId} class="block text-xs font-medium text-muted-foreground mb-1">
                    {t('migration.destName')}
                  </label>
                  <Input
                    id={inputId}
                    value={destNames[k] ?? ''}
                    oninput={(e) => (destNames = { ...destNames, [k]: e.currentTarget.value })}
                    placeholder={t('vms.leaveEmpty')}
                    disabled={busy}
                    aria-label={t('migration.destNameFor', { name: g.name || `VM ${g.vmid}` })}
                  />
                </div>

                {#if st.detail}
                  <p class="text-xs {st.type === 'blocked' ? 'text-destructive' : 'text-warning'}">
                    {st.detail}
                  </p>
                {/if}
              </li>
            {/each}
          </ul>
        </div>

        {#if focusedGuest}
          <PreflightChecks
            guest={focusedGuest}
            destName={destNames[focusedKey] ?? ''}
            entry={focusedPreflight}
            disabled={busy || !tempDirValid}
            onRetry={() => void runPreflightForGuest(focusedGuest)}
          />
        {/if}

        {#if checkingQueue && preflightProgress}
          <div
            role="status"
            aria-live="polite"
            class="flex items-center gap-2 text-xs text-muted-foreground bg-muted/30 rounded-md p-2.5 border border-border"
          >
            <Spinner size="sm" />
            <span>{t('migration.preflightProgress', preflightProgress)}</span>
          </div>
        {/if}

        {#if blockedGuests.length > 0}
          <Alert variant="error" title={t('migration.blockedSummaryTitle')}>
            <ul class="list-disc pl-4 mt-1 space-y-0.5 text-xs">
              {#each blockedGuests as b (b.key)}
                <li>
                  <span class="font-semibold">{b.name}:</span>
                  {b.reasons.join('; ')}
                </li>
              {/each}
            </ul>
          </Alert>
        {/if}

        <div class="flex flex-col items-end gap-1.5 pt-1">
          {#if importDisabledReason}
            <p id="pve-import-disabled-reason" class="text-xs text-muted-foreground">
              {importDisabledReason}
            </p>
          {/if}
          <Button
            type="submit"
            class="min-h-11"
            disabled={busy ||
              selectedGuests.length === 0 ||
              !tempDirValid ||
              blockedGuests.length > 0}
            aria-describedby={importDisabledReason ? 'pve-import-disabled-reason' : undefined}
          >
            {#if checkingQueue}
              <Spinner size="sm" color="text-white" />
            {:else}
              {t('migration.importBtn')}
            {/if}
          </Button>
        </div>
      </form>
    {/if}
  {/if}
</section>
