<script>
  /**
   * ClusterStateBadge — displays the server-derived cluster lifecycle state
   * with a coloured badge, localised reason chips, and an optional job link.
   *
   * Props:
   *   clusterState  {object|null}  The `cluster_state` object from GET /api/modules/ha/cluster/status
   *   class         {string}       Extra classes forwarded to the wrapper
   */
  import { t } from '$lib/i18n.svelte.js';
  import { Badge } from '$lib/components/ui/badge';

  let { clusterState = null, class: extraClass = '' } = $props();

  const BADGE_VARIANT = {
    absent: 'secondary',
    forming: 'outline',
    formed: 'default',
    degraded: 'destructive',
    removing: 'outline',
    unknown: 'destructive',
  };

  const state = $derived(clusterState?.state || 'unknown');
  const reasons = $derived(Array.isArray(clusterState?.reasons) ? clusterState.reasons : []);
  const jobId = $derived(clusterState?.job_id || '');
  const nodesOnline = $derived(clusterState?.nodes_online ?? null);
  const nodesConfigured = $derived(clusterState?.nodes_configured ?? null);
  const clusterName = $derived(clusterState?.cluster_name || '');
  const pins = $derived(clusterState?.pcsd_pins || null);
  const pinnedCount = $derived(pins ? Object.values(pins).filter(Boolean).length : null);
  const pinsTotal = $derived(pins ? Object.keys(pins).length : null);
  const unpinned = $derived(
    pins
      ? Object.entries(pins)
          .filter(([, ok]) => !ok)
          .map(([h]) => h)
      : []
  );

  const badgeVariant = $derived(BADGE_VARIANT[state] || 'secondary');
  const stateLabel = $derived.by(() => {
    const key = `nodes.clusterLifecycle.states.${state}`;
    const out = t(key);
    return out === key ? t('nodes.clusterLifecycle.unknownState', { code: state }) : out;
  });

  function reasonLabel(reason) {
    const key = `nodes.clusterLifecycle.reasons.${reason.code}`;
    const out = t(key);
    const label = out === key ? reason.text || reason.code : out;
    const rawText = String(reason.text || '');
    const colonIdx = rawText.indexOf(': ');
    if (out !== key && colonIdx > 0) {
      const detail = rawText.slice(colonIdx + 2).trim();
      if (detail) return `${label.replace(/\.$/, '')} (${detail})`;
    }
    return label;
  }
</script>

<div class="flex flex-col gap-1 {extraClass}" data-testid="cluster-state-badge">
  <div class="flex items-center gap-2">
    <Badge variant={badgeVariant} data-state={state}>
      {stateLabel}
    </Badge>
    {#if clusterName}
      <span class="text-xs text-muted-foreground font-mono">{clusterName}</span>
    {/if}
    {#if nodesOnline !== null && nodesConfigured !== null}
      <span class="text-xs text-muted-foreground">
        {t('nodes.clusterLifecycle.nodeCount', {
          online: nodesOnline,
          configured: nodesConfigured,
        })}
      </span>
    {/if}
    {#if pinnedCount !== null && pinsTotal > 0}
      <span
        class="text-xs text-muted-foreground"
        title={unpinned.length
          ? t('nodes.clusterLifecycle.pcsdPinsMissing', { hosts: unpinned.join(', ') })
          : t('nodes.clusterLifecycle.pcsdPinsOk')}
        data-testid="cluster-pcsd-pins"
      >
        {t('nodes.clusterLifecycle.pcsdPins', { pinned: pinnedCount, total: pinsTotal })}
      </span>
    {/if}
    {#if jobId}
      <span class="text-xs text-muted-foreground">
        {t('nodes.clusterLifecycle.jobInProgress')}
        <code class="rounded bg-muted px-1 py-0.5 text-[10px]">{jobId}</code>
      </span>
    {/if}
  </div>
  {#if reasons.length > 0}
    <ul class="flex flex-wrap gap-1" aria-label={t('nodes.clusterLifecycle.reasonsLabel')}>
      {#each reasons as reason (reason.code)}
        <li>
          <span
            class="inline-flex items-center rounded-full border border-amber-500/40 bg-amber-50 px-2 py-0.5 text-[11px] text-amber-800 dark:bg-amber-950/40 dark:text-amber-300"
            title={reason.text}
          >
            {reasonLabel(reason)}
          </span>
        </li>
      {/each}
    </ul>
  {/if}
</div>
