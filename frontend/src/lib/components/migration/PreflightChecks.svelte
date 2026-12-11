<script>
  import { t } from '$lib/i18n.svelte.js';
  import { Button } from '$lib/components/ui/button';
  import { Badge } from '$lib/components/ui/badge';
  import Alert from '$lib/components/Alert.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import Icon from '$lib/components/Icon.svelte';

  let {
    guest = null,
    destName = '',
    entry = null,
    disabled = false,
    onRetry = () => {},
  } = $props();

  const status = $derived(entry?.status || 'idle');
  const checks = $derived(Array.isArray(entry?.checks) ? entry.checks : []);
  const label = $derived(destName?.trim() || guest?.name || `VM ${guest?.vmid ?? ''}`);

  const badgeInfo = $derived.by(() => {
    switch (status) {
      case 'checking':
        return { variant: 'outline', text: t('migration.preflightChecking') };
      case 'ok':
        return { variant: 'success', text: t('migration.preflightReady') };
      case 'blocked':
        return { variant: 'destructive', text: t('migration.preflightBlocked') };
      case 'error':
        return { variant: 'warning', text: t('migration.preflightError') };
      default:
        return { variant: 'outline', text: t('migration.preflightIdle') };
    }
  });
</script>

{#if guest}
  <div
    role="region"
    aria-label={t('migration.preflightTitle', { name: label })}
    class="rounded-md border border-border bg-muted/20 p-3.5 space-y-2.5"
  >
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex items-center gap-2 min-w-0">
        <span class="text-xs font-semibold text-foreground truncate">
          {t('migration.preflightTitle', { name: label })}
        </span>
        <Badge variant={badgeInfo.variant}>{badgeInfo.text}</Badge>
      </div>
      {#if status !== 'checking'}
        <Button
          type="button"
          variant="outline"
          size="sm"
          class="min-h-11"
          {disabled}
          onclick={onRetry}
        >
          <Icon name="refresh" size={13} />
          <span>{t('migration.preflightRetry')}</span>
        </Button>
      {/if}
    </div>

    {#if status === 'checking'}
      <div
        role="status"
        aria-live="polite"
        class="flex items-center gap-2 text-xs text-muted-foreground"
      >
        <Spinner size="sm" />
        <span>{t('migration.preflightChecking')}</span>
      </div>
    {:else if status === 'error' && entry?.error}
      <Alert variant="warning">{entry.error}</Alert>
    {/if}

    {#if checks.length > 0}
      <ul class="space-y-1.5 list-none m-0 p-0 text-xs">
        {#each checks as chk, i (`${chk.id || i}:${chk.detail}`)}
          <li class="flex items-start gap-2">
            <Icon
              name={chk.ok ? 'checkCircle' : 'alertCircle'}
              size={14}
              class="mt-0.5 shrink-0 {chk.ok ? 'text-success' : 'text-destructive'}"
            />
            <span class={chk.ok ? 'text-foreground' : 'text-destructive font-medium'}>
              {chk.detail}
            </span>
          </li>
        {/each}
      </ul>
    {/if}
  </div>
{/if}
