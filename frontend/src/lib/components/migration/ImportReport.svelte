<script>
  import { navigate } from '$lib/router.svelte.js';
  import { importWarning } from '$lib/apiErrors.js';
  import { t } from '$lib/i18n.svelte.js';
  import { Button } from '$lib/components/ui/button';
  import { Badge } from '$lib/components/ui/badge';
  import { Card, CardContent, CardHeader, CardTitle } from '$lib/components/ui/card';
  import Spinner from '$lib/components/Spinner.svelte';
  import Icon from '$lib/components/Icon.svelte';

  let {
    items = [],
    busy = false,
    retryingKey = '',
    onRetryItem = () => {},
    onReset = () => {},
  } = $props();

  const doneItems = $derived(items.filter((it) => it.status === 'done'));
  const failedItems = $derived(
    items.filter((it) => it.status === 'error' || it.status === 'cancelled')
  );

  const notMigratedItems = $derived.by(() => {
    const out = [];
    const push = (text) => {
      if (text && !out.includes(text)) out.push(text);
    };

    for (const it of doneItems) {
      for (const w of it.warnings || []) push(importWarning(w));
    }
    if (doneItems.some((it) => (it.guest?.snapshots || 0) > 0)) {
      push(t('migration.limitSnapshots'));
    }
    if (doneItems.some((it) => it.guest?.type === 'qemu')) {
      push(t('migration.limitEfi'));
      push(t('migration.limitTpm'));
    }
    return out;
  });
</script>

<Card>
  <CardHeader>
    <div class="flex flex-wrap items-center justify-between gap-2">
      <CardTitle>{t('migration.reportTitle')}</CardTitle>
      <Badge variant={failedItems.length > 0 ? 'warning' : 'success'}>
        {t('migration.reportSummary', { done: doneItems.length, failed: failedItems.length })}
      </Badge>
    </div>
  </CardHeader>

  <CardContent class="space-y-5">
    {#if doneItems.length > 0}
      <div class="space-y-2">
        <h3 class="text-sm font-semibold text-foreground">{t('migration.reportCreated')}</h3>
        <ul class="space-y-2 list-none m-0 p-0">
          {#each doneItems as it (it.key)}
            {@const finalName =
              it.result?.name || it.destName || it.guest?.name || `VM ${it.guest?.vmid}`}
            {@const usedPool = it.pool || 'webkvm-disks'}
            {@const usedNet = it.network || t('vms.poolDefault')}
            <li
              class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-success/30 bg-success/10 text-foreground px-3.5 py-2.5"
            >
              <div class="min-w-0">
                <div class="flex items-center gap-2 text-sm font-medium text-foreground">
                  <Icon name="checkCircle" size={16} class="text-success shrink-0" />
                  <span class="truncate">{finalName}</span>
                </div>
                <p class="text-xs text-muted-foreground mt-0.5">
                  {t('migration.reportCreatedDetail', { pool: usedPool, network: usedNet })}
                </p>
              </div>
              {#if it.result?.id}
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  class="min-h-11"
                  onclick={() => navigate(`/vms/${it.result.id}`)}
                >
                  <span>{t('migration.openVm')}</span>
                  <Icon name="externalLink" size={14} />
                </Button>
              {/if}
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    {#if notMigratedItems.length > 0}
      <div class="space-y-2">
        <h3 class="text-sm font-semibold text-foreground">{t('migration.reportNotMigrated')}</h3>
        <ul
          class="space-y-1.5 list-none m-0 rounded-md border border-warning/30 bg-warning/10 p-3 text-xs text-foreground"
        >
          {#each notMigratedItems as item (item)}
            <li class="flex items-start gap-2">
              <Icon name="warning" size={14} class="text-warning mt-0.5 shrink-0" />
              <span>{item}</span>
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    {#if failedItems.length > 0}
      <div class="space-y-2">
        <h3 class="text-sm font-semibold text-destructive">{t('migration.reportFailed')}</h3>
        <ul class="space-y-2 list-none m-0 p-0">
          {#each failedItems as it (it.key)}
            {@const label = it.destName || it.guest?.name || `VM ${it.guest?.vmid}`}
            {@const isRetrying = retryingKey === it.key}
            <li
              class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-destructive/30 bg-destructive/10 px-3.5 py-2.5"
            >
              <div class="min-w-0 flex-1">
                <div class="flex items-center gap-2 text-sm font-medium text-foreground">
                  <Icon name="alertCircle" size={16} class="text-destructive shrink-0" />
                  <span class="truncate">{label}</span>
                </div>
                <p class="text-xs text-destructive mt-0.5 break-words">
                  {it.status === 'cancelled' ? t('migration.reportCancelledNote') : it.error}
                </p>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                class="min-h-11"
                disabled={busy}
                onclick={() => onRetryItem(it.key)}
              >
                {#if isRetrying}
                  <Spinner size="sm" />
                {:else}
                  <Icon name="refresh" size={14} />
                {/if}
                <span>{t('migration.retry')}</span>
              </Button>
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    <div class="flex flex-wrap items-center justify-end gap-2 pt-2 border-t border-border/60">
      <Button type="button" variant="outline" class="min-h-11" disabled={busy} onclick={onReset}>
        {t('migration.migrateMore')}
      </Button>
      <Button type="button" class="min-h-11" disabled={busy} onclick={() => navigate('/vms')}>
        {t('migration.viewVms')}
      </Button>
    </div>
  </CardContent>
</Card>
