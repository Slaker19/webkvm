<script>
  // Reads single files out of a backup archive. The server opens the backup in
  // a session of its own; this dialog polls until it is ready and closes it on
  // the way out, because an open VM backup keeps its disks in staging.
  import { onMount, onDestroy } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { localizedApiErrorMessage } from '$lib/apiErrors.js';
  import { formatBytes } from '$lib/utils/format.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import * as Dialog from '$lib/components/ui/dialog';
  import Alert from '$lib/components/Alert.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import Spinner from '$lib/components/Spinner.svelte';

  let { targetId, filename, label = '', vmLabel = (id) => id, onClose = () => {} } = $props();

  const POLL_MS = 1500;

  let sessionId = $state('');
  let phase = $state('opening'); // opening | ready | failed
  let error = $state('');
  let choices = $state([]); // instances of a PBS run with more than one
  let path = $state('/');
  let entries = $state([]);
  let truncated = $state(false);
  let loading = $state(false);
  let listError = $state('');

  let destroyed = false;
  let timer = null;
  let loadSeq = 0;

  const sorted = $derived(
    [...entries].sort(
      (a, b) => (a.type !== 'dir') - (b.type !== 'dir') || a.name.localeCompare(b.name)
    )
  );
  const crumbs = $derived.by(() => {
    const out = [{ label: '/', path: '/' }];
    let acc = '';
    for (const part of path.split('/').filter(Boolean)) {
      acc += `/${part}`;
      out.push({ label: part, path: acc });
    }
    return out;
  });

  const join = (name) => (path === '/' ? `/${name}` : `${path}/${name}`);

  function release(id) {
    if (id) api.closeBackupBrowse(id).catch(() => {});
  }

  function apply(session) {
    if (session.state === 'failed') {
      phase = 'failed';
      choices = session.choices || [];
      error = localizedApiErrorMessage(session, session.error);
    } else if (session.state === 'ready') {
      phase = 'ready';
      void load('/');
    } else {
      timer = setTimeout(poll, POLL_MS);
    }
  }

  async function start(vm = '') {
    phase = 'opening';
    error = '';
    choices = [];
    try {
      const session = await api.openBackupBrowse({ target_id: targetId, filename, vm });
      if (destroyed) return release(session.id);
      sessionId = session.id;
      apply(session);
    } catch (err) {
      if (destroyed) return;
      phase = 'failed';
      error = err?.message || String(err);
    }
  }

  async function poll() {
    try {
      const session = await api.getBackupBrowse(sessionId);
      if (!destroyed) apply(session);
    } catch (err) {
      if (destroyed) return;
      phase = 'failed';
      error = err?.message || String(err);
    }
  }

  async function load(target) {
    const seq = ++loadSeq;
    loading = true;
    listError = '';
    try {
      const res = await api.listBackupBrowse(sessionId, target);
      if (destroyed || seq !== loadSeq) return;
      path = res.path;
      entries = res.entries || [];
      truncated = !!res.truncated;
    } catch (err) {
      if (destroyed || seq !== loadSeq) return;
      listError = err?.message || String(err);
    } finally {
      if (!destroyed && seq === loadSeq) loading = false;
    }
  }

  onMount(() => void start());
  onDestroy(() => {
    destroyed = true;
    clearTimeout(timer);
    release(sessionId);
  });
</script>

{#snippet downloadLink(target, name)}
  <Button
    size="xs"
    variant="outline"
    href={api.backupBrowseDownloadUrl(sessionId, target)}
    download
    aria-label={t('backup.browse.downloadName', { name })}
    onclick={() => toast.info(t('backup.browse.preparing'))}
  >
    <Icon name="download" size={14} aria-hidden="true" />
    {t('backup.browse.download')}
  </Button>
{/snippet}

<Dialog.Root open onOpenChange={(v) => !v && onClose()}>
  <Dialog.Content class="sm:max-w-2xl [&>*]:min-w-0">
    <Dialog.Header>
      <Dialog.Title>{t('backup.browse.title')}</Dialog.Title>
      <Dialog.Description class="break-all">{label || filename}</Dialog.Description>
    </Dialog.Header>

    {#if phase === 'opening'}
      <div role="status" class="flex items-center gap-3 py-8 text-sm text-muted-foreground">
        <Spinner size="sm" />
        <span>{t('backup.browse.opening')}</span>
      </div>
    {:else if choices.length > 0}
      <p class="text-sm">{t('backup.browse.pickVm')}</p>
      <div class="flex flex-wrap gap-2">
        {#each choices as id (id)}
          <Button size="sm" variant="outline" onclick={() => start(id)}>{vmLabel(id)}</Button>
        {/each}
      </div>
    {:else if phase === 'failed'}
      <Alert variant="error">{error}</Alert>
    {:else}
      <div class="flex flex-wrap items-center justify-between gap-2">
        <nav
          aria-label={t('backup.browse.path')}
          class="flex min-w-0 flex-1 flex-wrap items-center gap-0.5 font-mono text-xs"
        >
          {#each crumbs as crumb, idx (crumb.path)}
            {#if idx > 1}<span aria-hidden="true" class="text-muted-foreground">/</span>{/if}
            <button
              type="button"
              disabled={loading}
              aria-current={idx === crumbs.length - 1 ? 'location' : undefined}
              onclick={() => load(crumb.path)}
              class="rounded px-1 py-0.5 break-all hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none {idx ===
              crumbs.length - 1
                ? 'font-semibold text-foreground'
                : 'text-muted-foreground'}">{crumb.label}</button
            >
          {/each}
        </nav>
        {#if path !== '/'}
          <Button
            size="xs"
            variant="outline"
            href={api.backupBrowseDownloadUrl(sessionId, path)}
            download
            onclick={() => toast.info(t('backup.browse.preparing'))}
          >
            <Icon name="archive" size={14} aria-hidden="true" />
            {t('backup.browse.downloadFolder')}
          </Button>
        {/if}
      </div>

      {#if listError}<Alert variant="error">{listError}</Alert>{/if}
      {#if truncated}
        <p class="text-xs text-warning">{t('backup.browse.truncated', { n: entries.length })}</p>
      {/if}

      <div class="max-h-[50vh] overflow-y-auto rounded-md border border-border" aria-busy={loading}>
        {#if entries.length === 0}
          <p class="p-4 text-sm text-muted-foreground">
            {loading ? t('common.loading') : t('backup.browse.empty')}
          </p>
        {:else}
          <ul class="m-0 list-none divide-y divide-border p-0">
            {#each sorted as entry (entry.name)}
              <li class="flex items-center gap-2 px-2 py-1.5 text-sm">
                <Icon
                  name={entry.type === 'dir' ? 'folder' : 'fileText'}
                  size={14}
                  class="shrink-0 text-muted-foreground"
                  aria-hidden="true"
                />
                {#if entry.type === 'dir'}
                  <button
                    type="button"
                    disabled={loading}
                    onclick={() => load(join(entry.name))}
                    title={entry.name}
                    class="min-w-0 flex-1 truncate rounded text-left hover:underline focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
                    >{entry.name}</button
                  >
                {:else}
                  <span class="min-w-0 flex-1 truncate" title={entry.name}>{entry.name}</span>
                {/if}
                <span class="hidden shrink-0 text-xs text-muted-foreground sm:inline">
                  {entry.modified ? new Date(entry.modified * 1000).toLocaleString() : ''}
                </span>
                {#if entry.type === 'file'}
                  <span class="shrink-0 text-xs text-muted-foreground tabular-nums">
                    {entry.size >= 0 ? formatBytes(entry.size) : ''}
                  </span>
                  {@render downloadLink(join(entry.name), entry.name)}
                {:else if entry.type === 'link'}
                  <span class="shrink-0 text-xs text-muted-foreground">
                    {t('backup.browse.link')}
                  </span>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {/if}

    <Dialog.Footer>
      <Button variant="outline" onclick={() => onClose()}>{t('common.close')}</Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>
