<script>
  import { t } from '$lib/i18n.svelte.js';
  import { Button } from '$lib/components/ui/button';
  import { Badge } from '$lib/components/ui/badge';
  import Alert from '$lib/components/Alert.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';

  let {
    sources = [],
    selectedHost = '',
    busy = false,
    testingHost = '',
    removingHost = '',
    testStatus = null,
    showAddWizard = false,
    onSelect = () => {},
    onTest = () => {},
    onRemove = () => {},
    onToggleAdd = () => {},
  } = $props();

  let confirmRemoveHost = $state('');

  function fullFingerprint(source) {
    if (!source) return '';
    if (typeof source.fingerprint === 'string') return source.fingerprint;
    return source.fingerprint?.sha256 || source.tls_cert || '';
  }

  function shortFingerprint(source) {
    const raw = fullFingerprint(source);
    if (!raw) return '—';
    if (raw.length <= 24) return raw;
    return `${raw.slice(0, 16)}…${raw.slice(-6)}`;
  }

  function formatConnectedAt(value) {
    if (!value) return '—';
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return String(value);
    return d.toLocaleString();
  }
</script>

<section aria-labelledby="migration-sources-heading" class="space-y-4">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="min-w-0">
      <h2 id="migration-sources-heading" class="text-base font-semibold">
        {t('migration.sourcesTitle')}
      </h2>
      <p class="text-xs text-muted-foreground">{t('migration.sourcesDesc')}</p>
    </div>
    <Button
      type="button"
      variant={showAddWizard ? 'outline' : 'default'}
      size="sm"
      disabled={busy}
      onclick={onToggleAdd}
    >
      <Icon name={showAddWizard ? 'x' : 'plus'} size={14} />
      <span>{showAddWizard ? t('common.cancel') : t('migration.addNode')}</span>
    </Button>
  </div>

  {#if testingHost}
    <div
      role="status"
      aria-live="polite"
      class="flex items-center gap-2 text-xs text-muted-foreground bg-muted/30 rounded-md p-2.5 border border-border"
    >
      <Spinner size="sm" />
      <span>{t('migration.testing', { host: testingHost })}</span>
    </div>
  {:else if testStatus?.ok}
    <Alert variant="success">
      {t('migration.testOk', { host: testStatus.host, n: testStatus.guests ?? 0 })}
    </Alert>
  {:else if testStatus?.error}
    <Alert variant="error">{testStatus.error}</Alert>
  {/if}

  <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-3">
    {#each sources as source (source.host)}
      {@const isSelected = selectedHost === source.host}
      {@const fp = fullFingerprint(source)}
      <div
        class="rounded-lg border bg-card p-4 flex flex-col justify-between gap-3 transition-colors {isSelected
          ? 'border-accent ring-1 ring-accent bg-accent/5'
          : 'border-border'}"
      >
        <div class="space-y-2.5">
          <div class="flex items-start justify-between gap-2">
            <button
              type="button"
              disabled={busy}
              aria-pressed={isSelected}
              aria-label={t('migration.selectSourceLabel', { host: source.host })}
              onclick={() => onSelect(source.host)}
              class="min-w-0 flex-1 text-left flex items-center gap-2 rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            >
              <Icon name="server" size={16} class="shrink-0 text-muted-foreground" />
              <span class="font-semibold text-sm truncate text-foreground">
                {source.host}{#if source.port && source.port !== 8006}:{source.port}{/if}
              </span>
            </button>
            {#if isSelected}
              <Badge variant="info">{t('migration.selectedSourceBadge')}</Badge>
            {/if}
          </div>

          <dl class="space-y-1 text-xs">
            <div class="flex items-center justify-between gap-2">
              <dt class="text-muted-foreground shrink-0">{t('migration.colFingerprint')}</dt>
              <dd class="font-mono text-foreground truncate min-w-0" title={fp || undefined}>
                {shortFingerprint(source)}
              </dd>
            </div>
            <div class="flex items-center justify-between gap-2">
              <dt class="text-muted-foreground shrink-0">{t('migration.colConnectedAt')}</dt>
              <dd class="text-muted-foreground truncate min-w-0">
                {formatConnectedAt(source.connected_at)}
              </dd>
            </div>
          </dl>
        </div>

        <div class="flex items-center justify-end gap-2 pt-2 border-t border-border/60">
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={busy}
            onclick={() => onTest(source.host)}
          >
            {#if testingHost === source.host}
              <Spinner size="sm" />
            {:else}
              {t('migration.testBtn')}
            {/if}
          </Button>
          <Button
            type="button"
            variant="destructive"
            size="sm"
            disabled={busy}
            onclick={() => (confirmRemoveHost = source.host)}
          >
            {t('migration.disconnect')}
          </Button>
        </div>
      </div>
    {/each}
  </div>
</section>

<ConfirmDialog
  open={!!confirmRemoveHost}
  title={t('migration.disconnectConfirmTitle', { host: confirmRemoveHost || '' })}
  description={t('migration.disconnectConfirmDesc', { host: confirmRemoveHost || '' })}
  confirmLabel={t('migration.disconnect')}
  variant="destructive"
  loading={removingHost === confirmRemoveHost && !!confirmRemoveHost}
  onConfirm={async () => {
    const h = confirmRemoveHost;
    if (!h) return;
    await onRemove(h);
    confirmRemoveHost = '';
  }}
  onCancel={() => {
    if (!removingHost) confirmRemoveHost = '';
  }}
/>
