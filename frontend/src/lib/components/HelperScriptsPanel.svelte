<script>
  import { zimaOS } from '$lib/platform.js';
  /**
   * Browser for the community-scripts catalog (widely known as the
   * "Proxmox VE Helper-Scripts").
   *
   * This is deliberately a read-and-inspect surface rather than a
   * one-click installer. Every entry is third-party shell that runs as
   * root inside the container it provisions, so the panel's job is to
   * make that fact impossible to miss and to let an admin read the exact
   * script before trusting it.
   */
  import { onMount } from 'svelte';
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import * as Dialog from '$lib/components/ui/dialog';
  import Icon from '$lib/components/Icon.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import EmptyState from '$lib/components/EmptyState.svelte';
  import { t } from '$lib/i18n.svelte.js';
  import { safeHref } from '$lib/utils/safeHref.js';
  import { useCopyFeedback } from '$lib/utils/copyFeedback.svelte.js';
  import { navigate } from '$lib/router.svelte.js';

  /**
   * onDeploy receives a script shaped like a catalog entry, so the App
   * Store can open its existing deploy dialog for it. Reusing that
   * dialog rather than building a second one keeps name validation,
   * network selection and progress reporting in a single place.
   */
  let { onDeploy = null } = $props();

  let loading = $state(true);
  let refreshing = $state(false);
  let scripts = $state([]);
  let fetchedAt = $state(null);
  let stale = $state(true);
  let sourceUrl = $state('');
  let search = $state('');
  let activeTag = $state('all');

  // Script inspection dialog.
  let detail = $state(null);
  let detailLoading = $state(false);

  // Deploying runs an unaudited third-party installer as root inside the
  // new container. That deserves a deliberate second step rather than a
  // single click next to "inspect", which is easy to hit by accident.
  let pendingDeploy = $state(null);

  // auth.user is the username string, not an object: "auth.user?.role"
  // silently evaluated to undefined, so every admin was treated as a
  // plain viewer and the import button never rendered — leaving the
  // catalog impossible to populate from the UI.
  const isAdmin = $derived(auth.role === 'admin');
  const copyState = useCopyFeedback();

  function terminalCommand(slug) {
    return `curl -fsSL https://raw.githubusercontent.com/community-scripts/Incus/main/ct/${slug}.sh | bash`;
  }

  function launchInHostTerminal(slug, name) {
    const cmd = terminalCommand(slug);
    copyState.copy(cmd);
    toast.info(t('helperScripts.commandCopiedForTerminal', { name }));
    navigate('/host-console');
  }

  async function load() {
    loading = true;
    try {
      const res = await api.listHelperScripts();
      scripts = res.scripts || [];
      fetchedAt = res.fetched_at || null;
      stale = !!res.stale;
      sourceUrl = res.source || '';
    } catch (err) {
      toast.error(err.message || t('helperScripts.loadError'));
    } finally {
      loading = false;
    }
  }

  async function refresh() {
    refreshing = true;
    try {
      const res = await api.refreshHelperScripts();
      scripts = res.scripts || [];
      fetchedAt = res.fetched_at || null;
      stale = false;
      toast.success(t('helperScripts.refreshed').replace('{n}', scripts.length));
    } catch (err) {
      // The importer keeps the previous catalog on failure, so the list
      // on screen is still valid — say so instead of implying data loss.
      toast.error(err.message || t('helperScripts.refreshError'));
    } finally {
      refreshing = false;
    }
  }

  async function inspect(script) {
    detail = { ...script, provision: '' };
    detailLoading = true;
    try {
      const res = await api.getHelperScriptProvision(script.slug);
      detail = { ...script, ...res };
    } catch (err) {
      toast.error(err.message || t('helperScripts.inspectError'));
      detail = null;
    } finally {
      detailLoading = false;
    }
  }

  function confirmDeploy(script) {
    pendingDeploy = script;
  }

  function acceptDeploy() {
    const script = pendingDeploy;
    pendingDeploy = null;
    if (!script || !onDeploy) return;
    // The parent's deploy dialog speaks the catalog's vocabulary, so the
    // script is handed over already shaped like an appliance. deploy_id
    // comes from the backend: rebuilding the "cs:" prefix here would put
    // the namespacing rule in two places that could drift apart.
    onDeploy({
      id: script.deploy_id,
      name: script.name,
      port: script.port,
      web_path: script.web_path,
      vcpus: script.vcpus,
      ram_mb: script.ram_mb,
      disk_gb: script.disk_gb,
      needs_gpu: script.needs_gpu,
      wants_privileged: script.privileged,
      settings: script.settings || [],
      default_type: 'container',
      is_helper_script: true,
    });
  }

  const tags = $derived.by(() => {
    // A plain object rather than a Map: this is a throwaway tally
    // recomputed inside the derived, so it never needs to be reactive.
    const seen = Object.create(null);
    for (const s of scripts) {
      for (const tag of s.tags || []) {
        seen[tag] = (seen[tag] || 0) + 1;
      }
    }
    return Object.entries(seen)
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .slice(0, 14)
      .map(([tag, count]) => ({ tag, count }));
  });

  const filtered = $derived.by(() => {
    const q = search.trim().toLowerCase();
    return scripts.filter((s) => {
      if (activeTag !== 'all' && !(s.tags || []).includes(activeTag)) return false;
      if (!q) return true;
      return (
        s.name?.toLowerCase().includes(q) ||
        s.slug?.toLowerCase().includes(q) ||
        (s.tags || []).some((tg) => tg.toLowerCase().includes(q))
      );
    });
  });

  function formatDate(value) {
    if (!value) return '';
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return '';
    // A zero timestamp is a "never happened" marker, not a date. It used
    // to render as "31/12/1" next to "last import", which reads as a
    // real event. The backend now sends null, but a stale client or an
    // older server must not resurrect it.
    if (d.getUTCFullYear() < 1990) return '';
    return d.toLocaleString();
  }

  onMount(async () => {
    await load();
    if (scripts.length === 0 && isAdmin) {
      refresh();
    }
  });
</script>

<div class="space-y-4">
  <!--
    The security notice is shown unconditionally and before the list.
    Burying it behind a "details" toggle would defeat its purpose: the
    user needs it while deciding, not after.
  -->
  <div
    class="rounded-xl border border-warning/40 bg-warning/10 p-4 text-sm"
    role="note"
    aria-label={t('helperScripts.securityTitle')}
  >
    <div class="flex items-start gap-3">
      <Icon name="alert-triangle" size={18} class="text-warning mt-0.5 shrink-0" />
      <div class="space-y-1">
        <p class="font-semibold text-foreground">{t('helperScripts.securityTitle')}</p>
        <p class="text-muted-foreground">{t('helperScripts.securityBody')}</p>
        {#if sourceUrl}
          <a
            href={safeHref(sourceUrl)}
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex items-center gap-1 text-accent hover:underline"
          >
            {t('helperScripts.viewUpstream')}
            <Icon name="external-link" size={12} />
          </a>
        {/if}
      </div>
    </div>
  </div>

  <div class="flex flex-wrap items-center gap-3">
    <div class="relative flex-1 min-w-[220px]">
      <Input
        bind:value={search}
        placeholder={t('helperScripts.searchPlaceholder')}
        aria-label={t('helperScripts.searchPlaceholder')}
      />
    </div>

    <div class="text-xs text-muted-foreground">
      {#if formatDate(fetchedAt)}
        {t('helperScripts.lastImport')}: {formatDate(fetchedAt)}
      {:else}
        {t('helperScripts.neverImported')}
      {/if}
    </div>

    {#if isAdmin}
      <!-- A stale or missing catalog is the one case where importing is
           the obvious next action, so the button stops being secondary. -->
      <Button
        variant={stale ? 'default' : 'outline'}
        size="sm"
        onclick={refresh}
        disabled={refreshing}
      >
        {#if refreshing}
          <Spinner size={14} />
          <span class="ml-2">{t('helperScripts.refreshing')}</span>
        {:else}
          <Icon name="refresh-cw" size={14} />
          <span class="ml-2">{t('helperScripts.refresh')}</span>
        {/if}
      </Button>
    {/if}
  </div>

  {#if refreshing}
    <p class="text-xs text-muted-foreground">{t('helperScripts.refreshSlow')}</p>
  {/if}

  {#if tags.length > 0}
    <div class="flex items-center gap-1.5 overflow-x-auto pb-1 scrollbar-none text-xs">
      <button
        onclick={() => (activeTag = 'all')}
        class="px-3 py-1.5 rounded-xl shrink-0 font-medium transition {activeTag === 'all'
          ? 'bg-primary-strong text-primary-foreground font-semibold shadow-sm'
          : 'bg-card text-muted-foreground hover:text-foreground hover:bg-muted border border-border'}"
      >
        {t('helperScripts.allTags')}
      </button>
      {#each tags as { tag, count } (tag)}
        <button
          onclick={() => (activeTag = tag)}
          class="px-3 py-1.5 rounded-xl shrink-0 font-medium transition {activeTag === tag
            ? 'bg-primary-strong text-primary-foreground font-semibold shadow-sm'
            : 'bg-card text-muted-foreground hover:text-foreground hover:bg-muted border border-border'}"
        >
          {tag} <span class="opacity-60">{count}</span>
        </button>
      {/each}
    </div>
  {/if}

  {#if loading}
    <div class="flex justify-center py-12"><Spinner /></div>
  {:else if scripts.length === 0}
    <EmptyState
      icon="package"
      title={t('helperScripts.emptyTitle')}
      description={isAdmin ? t('helperScripts.emptyAdminDesc') : t('helperScripts.emptyUserDesc')}
    />
  {:else if filtered.length === 0}
    <EmptyState icon="search" title={t('helperScripts.noMatches')} />
  {:else}
    <p class="text-xs text-muted-foreground">
      {t('helperScripts.showing')
        .replace('{shown}', filtered.length)
        .replace('{total}', scripts.length)}
    </p>

    <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
      {#each filtered as s (s.slug)}
        <div
          class="rounded-xl border border-border bg-card p-4 flex flex-col gap-2.5 hover:border-accent/40 transition-colors shadow-xs"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="flex items-center gap-2.5 min-w-0">
              <div
                class="w-8 h-8 rounded-lg bg-accent/10 border border-accent/20 flex items-center justify-center font-bold text-accent text-xs shrink-0 select-none"
              >
                {(s.name || 'AP').slice(0, 2).toUpperCase()}
              </div>
              <h3 class="font-semibold text-foreground leading-tight truncate">{s.name}</h3>
            </div>
            {#if s.needs_gpu}
              <span
                class="text-[10px] px-1.5 py-0.5 rounded bg-warning/15 text-warning border border-warning/30 font-semibold shrink-0"
                title={t('helperScripts.needsGpuHint')}
              >
                GPU
              </span>
            {/if}
          </div>

          <div class="text-xs text-muted-foreground flex flex-wrap items-center gap-x-2 gap-y-1.5">
            {#if s.vcpus}<span
                class="inline-flex items-center font-mono bg-muted/60 px-1.5 py-0.5 rounded text-[11px]"
                >{s.vcpus} vCPU</span
              >{/if}
            {#if s.ram_mb}<span
                class="inline-flex items-center font-mono bg-muted/60 px-1.5 py-0.5 rounded text-[11px]"
                >{s.ram_mb} MB</span
              >{/if}
            {#if s.disk_gb}<span
                class="inline-flex items-center font-mono bg-muted/60 px-1.5 py-0.5 rounded text-[11px]"
                >{s.disk_gb} GB</span
              >{/if}
            {#if s.port}
              <span
                class="inline-flex items-center font-mono bg-accent/15 text-accent font-semibold px-2 py-0.5 rounded text-[11px] border border-accent/20"
              >
                :{s.port}{s.web_path || ''}
              </span>
            {/if}
          </div>

          <div class="text-xs text-muted-foreground flex items-center justify-between gap-2 mt-0.5">
            {#if s.os}
              <span class="text-[11px] text-muted-foreground/80 font-medium capitalize"
                >{s.os} {s.version || ''}</span
              >
            {/if}
            {#if (s.tags || []).length > 0}
              <span class="text-[10px] text-muted-foreground/60 truncate max-w-[150px]">
                {s.tags.slice(0, 2).join(' · ')}
              </span>
            {/if}
          </div>

          <div
            class="mt-auto pt-3 border-t border-border/50 flex flex-wrap items-center justify-between gap-2"
          >
            <div class="flex items-center gap-1.5">
              {#if !zimaOS}<Button
                  size="sm"
                  variant="primary"
                  onclick={() => launchInHostTerminal(s.slug, s.name)}
                  class="h-8 shadow-xs text-xs font-semibold"
                  title={t('helperScripts.openHostTerminal')}
                >
                  <Icon name="terminal" size={13} />
                  <span class="ml-1.5">Terminal Host (TUI)</span>
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  onclick={() => {
                    copyState.copy(terminalCommand(s.slug));
                    toast.success(t('common.copied'));
                  }}
                  class="h-8 px-2"
                  title={t('helperScripts.copyInteractiveCommand')}
                >
                  <Icon name="copy" size={13} />
                </Button>{/if}
              {#if onDeploy}
                <!-- ZimaOS has no host terminal, so this is the only way to
                     install and it says so instead of being a bare icon. -->
                <Button
                  variant={zimaOS ? 'default' : 'ghost'}
                  size="sm"
                  onclick={() => confirmDeploy(s)}
                  class="h-8 px-2 text-xs {zimaOS
                    ? 'font-semibold'
                    : 'text-muted-foreground hover:text-foreground'}"
                  title={t('helperScripts.backgroundDeployTitle')}
                  aria-label={`${t('vms.installAppliance')}: ${s.name}`}
                >
                  <Icon name="play" size={13} />
                  {#if zimaOS}<span class="ml-1.5">{t('vms.installAppliance')}</span>{/if}
                </Button>
              {/if}
              <Button
                variant="ghost"
                size="sm"
                onclick={() => inspect(s)}
                class="h-8 px-2 text-muted-foreground hover:text-foreground"
                title={t('helperScripts.inspect')}
              >
                <Icon name="file-text" size={13} />
              </Button>
            </div>
            {#if s.website}
              <a
                href={safeHref(s.website)}
                target="_blank"
                rel="noopener noreferrer"
                class="text-xs text-accent hover:underline inline-flex items-center gap-1 shrink-0 ml-auto"
              >
                {t('helperScripts.project')}
                <Icon name="external-link" size={11} />
              </a>
            {/if}
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

<Dialog.Root open={!!pendingDeploy} onOpenChange={(v) => !v && (pendingDeploy = null)}>
  <Dialog.Content class="sm:max-w-xl">
    <Dialog.Header>
      <Dialog.Title>{t('helperScripts.confirmTitle')}</Dialog.Title>
      <Dialog.Description>
        {t('helperScripts.confirmDesc').replace('{name}', pendingDeploy?.name || '')}
      </Dialog.Description>
    </Dialog.Header>

    {#if pendingDeploy}
      <div class="space-y-3 text-sm">
        <div class="rounded-lg border border-warning/40 bg-warning/10 p-3 text-xs">
          {t('helperScripts.confirmWarning')}
        </div>
        <div class="text-xs text-muted-foreground space-y-1">
          {#if pendingDeploy.os}
            <div>
              {t('helperScripts.confirmBase')}: {pendingDeploy.os}
              {pendingDeploy.version || ''}
            </div>
          {/if}
          {#if pendingDeploy.install_url}
            <div>
              {t('helperScripts.confirmInstaller')}:
              <a
                href={safeHref(pendingDeploy.install_url)}
                target="_blank"
                rel="noopener noreferrer"
                class="text-accent hover:underline break-all">{pendingDeploy.slug}-install.sh</a
              >
            </div>
          {/if}
        </div>
      </div>
    {/if}

    <Dialog.Footer>
      <Button variant="outline" onclick={() => (pendingDeploy = null)}>
        {t('common.cancel')}
      </Button>
      <Button onclick={acceptDeploy}>{t('helperScripts.confirmAccept')}</Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<Dialog.Root open={!!detail} onOpenChange={(v) => !v && (detail = null)}>
  <Dialog.Content
    class="flex h-[88dvh] max-h-[60rem] flex-col gap-3 sm:max-w-[min(72rem,94vw)] sm:p-6"
  >
    <Dialog.Header class="pr-8">
      <Dialog.Title class="text-lg">{detail?.name || ''}</Dialog.Title>
      <Dialog.Description>{t('helperScripts.inspectDesc')}</Dialog.Description>
    </Dialog.Header>

    {#if detailLoading}
      <div class="flex justify-center py-8"><Spinner /></div>
    {:else if detail}
      <div class="flex min-h-0 flex-1 flex-col gap-3 text-sm">
        <div class="flex flex-wrap gap-x-4 gap-y-1 text-sm">
          {#if detail.install_url}
            <a
              href={safeHref(detail.install_url)}
              target="_blank"
              rel="noopener noreferrer"
              class="text-accent hover:underline"
            >
              {t('helperScripts.installer')}
            </a>
          {/if}
          {#if detail.launcher_url}
            <a
              href={safeHref(detail.launcher_url)}
              target="_blank"
              rel="noopener noreferrer"
              class="text-accent hover:underline"
            >
              {t('helperScripts.launcher')}
            </a>
          {/if}
          {#if detail.license}
            <span class="text-muted-foreground">{detail.license}</span>
          {/if}
        </div>

        <div class="rounded-lg bg-muted/60 p-3 border border-border space-y-1.5">
          <span class="text-[11px] font-semibold text-foreground uppercase tracking-wider block">
            {t('helperScripts.interactiveCommandLabel')}
          </span>
          <code
            class="text-sm font-mono text-foreground block select-all [overflow-wrap:anywhere] bg-background/80 p-2 rounded border border-border"
          >
            curl -fsSL {detail.launcher_url ||
              `https://raw.githubusercontent.com/community-scripts/Incus/main/ct/${detail.slug}.sh`} |
            bash
          </code>
        </div>

        <pre
          class="min-h-40 flex-1 overflow-auto rounded-lg border border-border bg-background p-3 font-mono text-sm leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere] sm:p-4"><code
            >{detail.provision || ''}</code
          ></pre>
      </div>
    {/if}
  </Dialog.Content>
</Dialog.Root>
