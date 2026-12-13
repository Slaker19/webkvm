<script>
  import { t } from '../i18n.svelte.js';
  import { Button } from './ui/button';
  import { CheckSquare, X } from '@lucide/svelte';

  /**
   * @typedef {Object} BulkAction
   * @property {string} key
   * @property {string} label
   * @property {'default'|'outline'|'destructive'} [variant]
   * @property {'success'|'warning'} [tone]
   * @property {any} [icon]
   * @property {boolean} [dividerBefore]
   * @property {() => void} onClick
   */
  /**
   * @typedef {Object} Props
   * @property {number} count
   * @property {BulkAction[]} [actions]
   * @property {() => void} onClear
   * @property {boolean} [visible] - force-show the bar even at count 0
   *   (used while select mode is on, so "select all" is reachable
   *   before anything has been picked).
   * @property {number} [visibleCount] - how many rows are currently
   *   selectable, for the "N of M" hint.
   * @property {boolean} [allSelected]
   * @property {() => void} [onSelectAll]
   * @property {() => void} [onInvert]
   */
  /** @type {Props} */
  let {
    count,
    actions = [],
    onClear,
    visible = false,
    visibleCount = 0,
    allSelected = false,
    onSelectAll,
    onInvert,
  } = $props();

  function toneClass(tone) {
    if (tone === 'success') {
      return 'border-emerald-500/35 text-emerald-600 dark:text-emerald-400 hover:bg-emerald-500/10 hover:text-emerald-700 dark:hover:text-emerald-300';
    }
    if (tone === 'warning') {
      return 'border-amber-500/35 text-amber-600 dark:text-amber-400 hover:bg-amber-500/10 hover:text-amber-700 dark:hover:text-amber-300';
    }
    return '';
  }
</script>

{#if count > 0 || visible}
  <div
    role="region"
    aria-label={count > 0 ? t('vms.selected', { n: count }) : t('vms.selectNone')}
    class="flex flex-wrap items-center justify-between gap-2.5 mb-3 px-3.5 py-2.5 rounded-xl border border-accent/25 bg-card/95 backdrop-blur-sm shadow-sm"
  >
    <div class="flex items-center gap-2 flex-wrap">
      <span
        class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg bg-accent/12 border border-accent/25 text-xs font-semibold text-accent tnum"
      >
        <CheckSquare class="w-3.5 h-3.5 shrink-0" />
        <span>{count > 0 ? t('vms.selected', { n: count }) : t('vms.selectNone')}</span>
        {#if visibleCount > 0}
          <span class="text-accent/60 font-normal">/ {visibleCount}</span>
        {/if}
      </span>
      {#if onSelectAll}
        <button
          type="button"
          onclick={onSelectAll}
          disabled={allSelected}
          class="text-xs font-medium px-2.5 py-1 rounded-lg border border-border/80 bg-background/60 text-foreground/85 hover:bg-muted/70 hover:text-foreground transition-colors disabled:opacity-40 disabled:cursor-not-allowed focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          {t('vms.selectAll')}
        </button>
      {/if}
      {#if onInvert}
        <button
          type="button"
          onclick={onInvert}
          class="text-xs font-medium px-2.5 py-1 rounded-lg border border-border/80 bg-background/60 text-foreground/85 hover:bg-muted/70 hover:text-foreground transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          {t('vms.invertSelection')}
        </button>
      {/if}
    </div>
    <div class="flex items-center gap-1.5 flex-wrap">
      {#each actions as a (a.key)}
        {#if a.dividerBefore}
          <span class="hidden sm:inline-block h-5 w-px bg-border/80 mx-0.5" aria-hidden="true"
          ></span>
        {/if}
        <Button
          size="sm"
          variant={a.variant || 'outline'}
          disabled={count === 0}
          onclick={a.onClick}
          class="h-8 gap-1.5 rounded-lg text-xs font-medium {toneClass(a.tone)}"
        >
          {#if a.icon}
            {@const IconComp = a.icon}
            <IconComp class="w-3.5 h-3.5 shrink-0" />
          {/if}
          <span>{a.label}</span>
        </Button>
      {/each}
      <span class="hidden sm:inline-block h-5 w-px bg-border/80 mx-0.5" aria-hidden="true"></span>
      <button
        type="button"
        onclick={onClear}
        class="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground hover:bg-muted/60 px-2 py-1.5 rounded-lg transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
      >
        <X class="w-3.5 h-3.5 shrink-0" />
        <span>{t('vms.clear')}</span>
      </button>
    </div>
  </div>
{/if}
