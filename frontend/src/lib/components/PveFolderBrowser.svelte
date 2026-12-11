<script>
  import { onDestroy, untrack } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { formatBytes } from '$lib/utils/format.js';
  import { Button } from '$lib/components/ui/button';
  import Icon from '$lib/components/Icon.svelte';
  import Spinner from '$lib/components/Spinner.svelte';

  let {
    host = '',
    path = '',
    onSelect = () => {},
    disabled = false,
    open = $bindable(false),
    buttonLabel = '',
  } = $props();

  let currentPath = $state('');
  let parentPath = $state('');
  let entries = $state([]);
  let freeBytes = $state(null);
  let loading = $state(false);
  let errorMsg = $state('');

  let toggleBtnRef = $state(null);
  let listRef = $state(null);
  let loadSeq = 0;
  let destroyed = false;
  let prevHost = untrack(() => host);

  const canBrowse = $derived(Boolean(host) && !disabled);
  const canGoUp = $derived(Boolean(parentPath) || (Boolean(currentPath) && currentPath !== '/'));

  const breadcrumbs = $derived.by(() => {
    const raw = currentPath || '';
    if (!raw) return [{ label: '/', path: '/' }];
    const parts = raw.split('/').filter(Boolean);
    const crumbs = [{ label: '/', path: '/' }];
    let acc = '';
    for (const part of parts) {
      acc += `/${part}`;
      crumbs.push({ label: part, path: acc });
    }
    return crumbs;
  });

  $effect(() => {
    const h = host;
    if (h === prevHost) return;
    prevHost = h;
    if (!h) {
      open = false;
      currentPath = '';
      parentPath = '';
      entries = [];
      freeBytes = null;
      errorMsg = '';
      return;
    }
    if (open) {
      void load(path || '');
    }
  });

  onDestroy(() => {
    destroyed = true;
  });

  async function load(targetPath = '') {
    if (!host) return;
    const seq = ++loadSeq;
    loading = true;
    errorMsg = '';
    try {
      const res = await api.browsePveSource(host, targetPath ?? '');
      if (destroyed || seq !== loadSeq) return;
      currentPath = res?.path ?? targetPath ?? '';
      parentPath = res?.parent ?? '';
      entries = Array.isArray(res?.entries) ? res.entries : [];
      freeBytes =
        typeof res?.free_bytes === 'number' &&
        Number.isFinite(res.free_bytes) &&
        res.free_bytes >= 0
          ? res.free_bytes
          : null;
    } catch (err) {
      if (destroyed || seq !== loadSeq) return;
      errorMsg = err?.message || String(err);
      entries = [];
      freeBytes = null;
    } finally {
      if (!destroyed && seq === loadSeq) loading = false;
    }
  }

  function toggle() {
    if (!canBrowse) return;
    open = !open;
    if (open) {
      void load(path || '');
    }
  }

  function refresh() {
    if (loading || !host) return;
    void load(currentPath || path || '');
  }

  function descend(entry) {
    if (loading || !entry) return;
    const next =
      entry.path ||
      (currentPath === '/' || !currentPath
        ? `/${entry.name}`
        : `${currentPath.replace(/\/+$/, '')}/${entry.name}`);
    void load(next);
  }

  function up() {
    if (!canGoUp || loading) return;
    if (parentPath) {
      void load(parentPath);
      return;
    }
    const parts = currentPath.split('/').filter(Boolean);
    parts.pop();
    void load(parts.length ? `/${parts.join('/')}` : '/');
  }

  function choose() {
    if (loading || errorMsg || !currentPath) return;
    onSelect(currentPath, { free_bytes: freeBytes });
    open = false;
  }

  function focusEntry(idx) {
    const btn = listRef?.querySelector(`[data-pve-entry-idx="${idx}"]`);
    btn?.focus();
  }

  function handlePanelKeydown(ev) {
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      open = false;
      toggleBtnRef?.focus();
      return;
    }
    if (
      ev.key === 'Backspace' &&
      !['INPUT', 'TEXTAREA', 'SELECT'].includes(ev.target?.tagName || '')
    ) {
      if (canGoUp && !loading) {
        ev.preventDefault();
        up();
      }
    }
  }

  function handleEntryKeydown(ev, idx) {
    if (entries.length === 0) return;
    if (ev.key === 'ArrowDown') {
      ev.preventDefault();
      focusEntry(Math.min(idx + 1, entries.length - 1));
    } else if (ev.key === 'ArrowUp') {
      ev.preventDefault();
      focusEntry(Math.max(idx - 1, 0));
    } else if (ev.key === 'Home') {
      ev.preventDefault();
      focusEntry(0);
    } else if (ev.key === 'End') {
      ev.preventDefault();
      focusEntry(entries.length - 1);
    }
  }
</script>

<div class="mt-1.5">
  <Button
    bind:ref={toggleBtnRef}
    size="sm"
    variant="outline"
    type="button"
    class="min-h-11"
    onclick={toggle}
    disabled={!canBrowse}
    aria-expanded={open}
  >
    <Icon name="folderOpen" size={14} />
    <span>{open ? t('pveBrowse.hide') : buttonLabel || t('pveBrowse.browse')}</span>
  </Button>

  {#if open}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="mt-2 border border-border rounded-lg p-2.5 bg-background max-w-md space-y-2"
      onkeydown={handlePanelKeydown}
    >
      <div class="flex items-center justify-between gap-1.5">
        <div class="flex items-center gap-1 min-w-0 flex-1">
          <Button
            size="sm"
            variant="ghost"
            type="button"
            onclick={up}
            disabled={!canGoUp || loading}
            aria-label={t('pveBrowse.up')}
            title={t('pveBrowse.up')}
          >
            ..
          </Button>
          <nav
            aria-label={t('pveBrowse.breadcrumbsLabel')}
            class="flex items-center flex-wrap gap-0.5 text-xs font-mono min-w-0"
          >
            {#each breadcrumbs as crumb, idx (crumb.path)}
              {@const isLast = idx === breadcrumbs.length - 1}
              {#if idx > 1}
                <span aria-hidden="true" class="text-muted-foreground">/</span>
              {/if}
              <button
                type="button"
                disabled={loading}
                aria-current={isLast ? 'location' : undefined}
                onclick={() => load(crumb.path)}
                class="px-1 py-0.5 rounded hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring {isLast
                  ? 'font-semibold text-foreground'
                  : 'text-muted-foreground'}"
              >
                {crumb.label}
              </button>
            {/each}
          </nav>
        </div>

        <Button
          size="sm"
          variant="ghost"
          type="button"
          onclick={refresh}
          disabled={loading || !host}
          aria-label={t('pveBrowse.refresh')}
          title={t('pveBrowse.refresh')}
        >
          <Icon name="refresh" size={14} />
        </Button>
      </div>

      {#if loading}
        <div
          role="status"
          aria-live="polite"
          class="flex items-center justify-center gap-2 py-4 text-xs text-muted-foreground"
        >
          <Spinner size="sm" />
          <span>{t('pveBrowse.loading')}</span>
        </div>
      {:else if errorMsg}
        <p role="alert" class="text-xs text-destructive py-2 px-1 break-words">{errorMsg}</p>
      {:else if entries.length === 0}
        <p class="text-xs text-muted-foreground py-2 px-1">{t('pveBrowse.empty')}</p>
      {:else}
        <ul
          bind:this={listRef}
          aria-label={t('pveBrowse.foldersLabel')}
          class="max-h-48 overflow-y-auto divide-y divide-border list-none m-0 p-0"
        >
          {#each entries as entry, idx (entry.path || entry.name)}
            <li>
              <button
                type="button"
                data-pve-entry-idx={idx}
                class="w-full text-left px-2 py-1.5 text-sm hover:bg-muted/50 rounded flex items-center gap-2 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                onclick={() => descend(entry)}
                onkeydown={(ev) => handleEntryKeydown(ev, idx)}
              >
                <Icon name="folder" size={14} class="shrink-0 text-muted-foreground" />
                <span class="truncate">{entry.name}</span>
              </button>
            </li>
          {/each}
        </ul>
      {/if}

      <div class="pt-1 border-t border-border/60 flex items-center justify-between gap-2">
        <span class="text-xs text-muted-foreground truncate">
          {#if freeBytes !== null}
            {t('pveBrowse.freeSpace', { size: formatBytes(freeBytes) })}
          {/if}
        </span>
        <Button
          size="sm"
          type="button"
          onclick={choose}
          disabled={loading || Boolean(errorMsg) || !currentPath}
        >
          {t('pveBrowse.selectFolder')}
        </Button>
      </div>
    </div>
  {/if}
</div>
