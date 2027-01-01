<script>
  import { zimaOS } from '$lib/platform.js';
  import { SvelteMap } from 'svelte/reactivity';
  /**
   * Settings — the configuration UI.
   *
   * Schema-driven, four-tab layout, Proxmox-style.
   *
   *   - Save commits pending changes to the config store. The
   *     response tells us which fields are live-applied and which
   *     require a restart. A banner invites the user to restart
   *     when the latter set is non-empty.
   *   - Live fields (e.g. logging.level, backup.retention_count)
   *     are also pushed through POST /api/settings/apply-live so
   *     the running backend picks them up without restart.
   *   - "Apply & restart" hits POST /api/system/apply-restart and
   *     reloads the page after 3s once the new version is back.
   */
  import { onMount } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import PageHeader from '$lib/components/PageHeader.svelte';
  import SettingsTab from '$lib/components/SettingsTab.svelte';
  import NotificationsTab from '$lib/components/NotificationsTab.svelte';
  import SnippetsTab from '$lib/components/SnippetsTab.svelte';
  import SecurityJailTab from '$lib/components/SecurityJailTab.svelte';
  import HardwareVfioTab from '$lib/components/HardwareVfioTab.svelte';
  import HostUpdatesTab from '$lib/components/HostUpdatesTab.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import { Skeleton } from '$lib/components/ui/skeleton';
  import { t } from '../lib/i18n.svelte.js';

  let schema = $state(null);
  let values = $state({});
  let pendingRestart = $state([]);
  let editing = $state({});
  let errors = $state({});
  let loading = $state(true);
  let saving = $state(false);
  let restarting = $state(false);
  let confirmingReset = $state(false);
  let resetting = $state(false);
  let activeTab = $state('server');
  let copiedUrl = $state(false);
  let copiedYaml = $state(false);
  let copiedAlertRules = $state(false);

  function downloadGrafanaDashboard() {
    window.open('/api/metrics/grafana-dashboard', '_blank');
  }

  function downloadAlertRules() {
    window.open('/api/metrics/alert-rules', '_blank');
  }

  async function copyAlertRules() {
    try {
      const res = await fetch('/api/metrics/alert-rules');
      const text = await res.text();
      await navigator.clipboard.writeText(text);
      copiedAlertRules = true;
      setTimeout(() => (copiedAlertRules = false), 2000);
    } catch {
      toast.error(t('uiText.copyFailed'));
    }
  }

  function copyEndpointUrl() {
    const url = `${window.location.origin}/metrics`;
    navigator.clipboard.writeText(url).then(() => {
      copiedUrl = true;
      setTimeout(() => (copiedUrl = false), 2000);
    });
  }

  function copyPrometheusYaml() {
    const host = window.location.host;
    const yaml = `scrape_configs:
  - job_name: 'webkvm'
    metrics_path: '/metrics'
    scheme: 'https'
    tls_config:
      insecure_skip_verify: true
    bearer_token: 'YOUR_API_TOKEN'
    static_configs:
      - targets: ['${host}']`;
    navigator.clipboard.writeText(yaml).then(() => {
      copiedYaml = true;
      setTimeout(() => (copiedYaml = false), 2000);
    });
  }

  onMount(async () => {
    try {
      const [s, g] = await Promise.all([api.getSettingsSchema(), api.getSettings()]);
      schema = s.schema;
      values = g.values;
      pendingRestart = g.pending_restart || [];
    } catch (err) {
      toast.error(t('settings.loadError', { error: err.message }));
    } finally {
      loading = false;
    }
  });

  // Group fields by Section, preserving schema order. Defensive:
  // a malformed schema (missing section name) must never crash the page.
  const sections = $derived.by(() => {
    if (!schema?.fields) return [];
    const order = [];
    const map = new SvelteMap();
    for (const f of schema.fields) {
      const section = f.section || 'general';
      // ZimaOS has no host firewall page, so its options would do nothing.
      if (zimaOS && section.toLowerCase() === 'firewall') continue;
      if (!map.has(section)) {
        order.push(section);
        map.set(section, []);
      }
      map.get(section).push(f);
    }
    return order.map((name) => ({ name: name || '', fields: map.get(name) || [] }));
  });

  // Field labels come from the backend schema in English. Translate them
  // client-side, keyed by setting name (server.bind_addr →
  // settings.field_server_bind_addr), falling back to the schema label for
  // any field the frontend doesn't know yet.
  function fieldLabel(f) {
    const key = `settings.field_${(f.key || '').replace(/[^a-zA-Z0-9]/g, '_')}`;
    const translated = t(key);
    return translated !== key ? translated : f.label || f.key;
  }

  const activeFields = $derived(
    (sections.find((s) => (s.name || '').toLowerCase() === activeTab)?.fields || []).map((f) => ({
      ...f,
      label: fieldLabel(f),
    }))
  );

  // True if the user has unsaved changes.
  const isDirty = $derived(Object.keys(editing).length > 0);

  function setEdit(key, value) {
    editing = { ...editing, [key]: value };
    // Clear this field's server-side error as soon as the user touches it.
    if (errors[key]) {
      const next = { ...errors };
      delete next[key];
      errors = next;
    }
  }

  async function save() {
    if (!isDirty) return;
    saving = true;
    try {
      const result = await api.setSettings(editing);
      if (result.failed && Object.keys(result.failed).length > 0) {
        // Per-field reasons are rendered inline under each offending input.
        errors = result.failed;
        toast.error(t('settings.valuesRejected'));
        return;
      }
      errors = {};
      // Refresh from server.
      const g = await api.getSettings();
      values = g.values;
      pendingRestart = g.pending_restart || [];

      // Push live fields to the running backend. The response
      // tells us which keys were applied — the server may have
      // decided some don't need explicit action (e.g. token_ttl,
      // which is read per request).
      const liveKeys = Object.keys(editing).filter((k) => {
        const f = schema?.fields?.find((f) => f.key === k);
        return f && f.hot_reload;
      });
      if (liveKeys.length > 0) {
        try {
          const r = await api.applyLiveSettings(liveKeys);
          toast.success(
            t('settings.savedLive', {
              applied: result.applied.length,
              live: r.applied.length,
              restart: pendingRestart.length,
            })
          );
        } catch (err) {
          toast.warning(t('settings.liveApplyFailed', { error: err.message }));
        }
      } else {
        toast.success(
          t('settings.savedRestart', {
            applied: result.applied.length,
            restart: pendingRestart.length,
          })
        );
      }
      editing = {};
    } catch (err) {
      toast.error(t('settings.saveFailed', { error: err.message }));
    } finally {
      saving = false;
    }
  }

  function discard() {
    editing = {};
    errors = {};
  }

  async function resetAll() {
    resetting = true;
    try {
      await api.resetSettings();
      const g = await api.getSettings();
      values = g.values;
      pendingRestart = g.pending_restart || [];
      editing = {};
      errors = {};
      confirmingReset = false;
      toast.success(t('settings.resetAllDone'));
    } catch (err) {
      toast.error(t('settings.resetAllFailed', { error: err.message }));
    } finally {
      resetting = false;
    }
  }

  async function applyAndRestart() {
    if (pendingRestart.length === 0) return;
    restarting = true;
    try {
      await api.applyRestart(pendingRestart);
      toast.success(t('settings.restartingMsg'));
      // Reload once the new version is up. 3s gives the
      // systemd/Docker supervisor time to bring the new process
      // back listening.
      setTimeout(() => location.reload(), 3000);
    } catch (err) {
      toast.error(t('settings.restartFailed', { error: err.message }));
      restarting = false;
    }
  }

  function sectionLabel(name) {
    const key = `settings.section_${(name || '').toLowerCase().replaceAll(' ', '_')}`;
    const translated = t(key);
    return translated !== key ? translated : name || '';
  }

  function tabIcon(name) {
    const map = {
      server: 'server',
      auth: 'lock',
      security: 'shield',
      tls: 'lock',
      storage: 'hardDrive',
      network: 'network',
      metrics: 'activity',
      logging: 'fileText',
      audit: 'fileText',
      backup: 'archive',
      notifications: 'bell',
      snippets: 'code',
      jail: 'shield',
      hardware: 'cpu',
      updates: 'download',
    };
    return map[(name || '').toLowerCase()] || 'settings';
  }

  const tabs = $derived([
    ...sections.map((s) => ({
      name: (s.name || '').toLowerCase(),
      label: sectionLabel(s.name),
      icon: tabIcon(s.name),
    })),
    { name: 'notifications', label: t('settings.notifications'), icon: 'bell' },
    { name: 'snippets', label: t('settings.snippets'), icon: 'code' },
    { name: 'jail', label: t('settings.securityJail'), icon: 'shield' },
    ...(zimaOS ? [] : [{ name: 'hardware', label: t('settings.hardwareVfio'), icon: 'cpu' }]),
    ...(zimaOS ? [] : [{ name: 'updates', label: t('settings.hostUpdates'), icon: 'download' }]),
  ]);

  const activeTabObj = $derived(tabs.find((tab) => tab.name === activeTab) || tabs[0]);
</script>

<div class="p-4 sm:p-6 w-full max-w-7xl mx-auto">
  <PageHeader title={t('settings.title')} subtitle={t('settings.subtitle', { n: tabs.length })}>
    {#snippet actions()}
      {#if isDirty}
        <Button variant="outline" onclick={discard} disabled={saving}
          >{t('settings.discard')}</Button
        >
        <Button onclick={save} disabled={saving}>
          {saving ? t('settings.saving') : t('settings.saveChanges')}
        </Button>
      {:else if activeTab !== 'notifications' && activeTab !== 'snippets' && activeTab !== 'jail' && activeTab !== 'hardware' && activeTab !== 'updates'}
        <Button variant="outline" onclick={() => (confirmingReset = true)} disabled={loading}>
          {t('settings.resetAll')}
        </Button>
      {/if}
    {/snippet}
  </PageHeader>

  {#if loading}
    <div
      class="border border-border rounded-lg bg-card divide-y divide-border"
      role="presentation"
      aria-hidden="true"
    >
      {#each Array(6) as _, i (i)}
        <div class="flex items-center justify-between gap-4 p-4">
          <div class="space-y-1.5">
            <Skeleton class="h-3.5 w-32" />
            <Skeleton class="h-3 w-48" />
          </div>
          <Skeleton class="h-8 w-40 rounded-md" />
        </div>
      {/each}
    </div>
  {:else if !schema}
    <p class="text-sm text-destructive">{t('settings.loadFailed')}</p>
  {:else}
    {#if confirmingReset}
      <div
        class="mb-4 border border-destructive/40 bg-destructive/10 rounded-lg p-4 flex items-center gap-4"
      >
        <div class="flex-1">
          <p class="text-sm font-medium">{t('settings.resetAllTitle')}</p>
          <p class="text-xs text-muted-foreground mt-0.5">{t('settings.resetAllDesc')}</p>
        </div>
        <Button variant="outline" onclick={() => (confirmingReset = false)} disabled={resetting}
          >{t('common.cancel')}</Button
        >
        <Button variant="destructive" onclick={resetAll} disabled={resetting}
          >{t('settings.resetAll')}</Button
        >
      </div>
    {/if}

    {#if pendingRestart.length > 0}
      <div
        class="mb-4 border border-warning/40 bg-warning/10 text-foreground rounded-lg p-4 flex items-center gap-4"
      >
        <div class="flex-1">
          <p class="text-sm font-medium">
            {t('settings.pendingRestartCount', {
              n: pendingRestart.length,
              s: pendingRestart.length === 1 ? '' : 's',
            })}
          </p>
          <p class="text-xs text-muted-foreground mt-0.5">
            {pendingRestart.map((k) => k.split('.').slice(-1)[0]).join(', ')}
          </p>
        </div>
        {#if !zimaOS}<Button onclick={applyAndRestart} disabled={restarting}>
            {restarting ? t('settings.restarting') : t('settings.applyRestart')}
          </Button>{/if}
      </div>
    {/if}

    <div class="grid grid-cols-1 lg:grid-cols-[15rem_minmax(0,1fr)] gap-6 items-start">
      <select
        aria-label={t('nav.settings')}
        class="lg:hidden w-full h-11 rounded-xl border border-input bg-card px-3 text-sm"
        bind:value={activeTab}
      >
        {#each tabs as tab (tab.name)}<option value={tab.name}>{tab.label}</option>{/each}
      </select>
      <nav
        aria-label={t('nav.settings')}
        class="hidden lg:flex flex-col gap-1 rounded-2xl border border-border/80 bg-card/70 p-2 shadow-2xs sticky top-4"
      >
        {#each tabs as tab (tab.name)}
          {@const isActive = activeTab === tab.name}
          <button
            class="flex items-center gap-2.5 px-3 py-2 text-xs font-medium rounded-xl text-left transition-colors break-words shrink-0 {isActive
              ? 'bg-accent/15 text-accent font-semibold border border-accent/25 shadow-2xs'
              : 'text-muted-foreground hover:bg-muted/50 hover:text-foreground border border-transparent'}"
            onclick={() => (activeTab = tab.name)}
          >
            <Icon
              name={tab.icon}
              size={14}
              class={isActive ? 'text-accent shrink-0' : 'shrink-0'}
            />
            <span class="truncate">{tab.label}</span>
          </button>
        {/each}
      </nav>

      <div class="min-w-0">
        {#if activeTab === 'notifications'}
          <NotificationsTab />
        {:else if activeTab === 'snippets'}
          <SnippetsTab />
        {:else if activeTab === 'jail'}
          <SecurityJailTab />
        {:else if activeTab === 'hardware'}
          <HardwareVfioTab />
        {:else if activeTab === 'updates'}
          <HostUpdatesTab />
        {:else}
          <div class="flex items-center gap-2.5 mb-3 px-1">
            <div
              class="w-8 h-8 rounded-xl bg-accent/10 border border-accent/20 text-accent flex items-center justify-center shrink-0"
            >
              <Icon name={activeTabObj?.icon || 'settings'} size={16} />
            </div>
            <div class="min-w-0">
              <h2 class="text-base font-semibold tracking-tight text-foreground truncate">
                {activeTabObj?.label}
              </h2>
            </div>
          </div>
          <SettingsTab fields={activeFields} {values} {editing} {errors} onChange={setEdit} />
          {#if activeTab === 'metrics'}
            <div class="mt-6 border border-border rounded-lg p-5 bg-card space-y-4">
              <div>
                <h3 class="text-sm font-semibold text-foreground flex items-center gap-2">
                  <Icon name="activity" size={16} class="text-accent" />
                  {t('settings.prometheusHelperTitle')}
                </h3>
                <p class="text-xs text-muted-foreground mt-1">
                  {t('settings.prometheusHelperDesc')}
                </p>
              </div>

              <div class="space-y-1.5">
                <label for="metrics-url-input" class="text-xs font-medium text-muted-foreground"
                  >{t('settings.prometheusEndpointUrl')}</label
                >
                <div class="flex items-center gap-2">
                  <input
                    id="metrics-url-input"
                    type="text"
                    readonly
                    class="input text-xs font-mono bg-muted/30 flex-1"
                    value={typeof window !== 'undefined'
                      ? `${window.location.origin}/metrics`
                      : '/metrics'}
                  />
                  <Button size="sm" variant="outline" onclick={copyEndpointUrl}>
                    <Icon name={copiedUrl ? 'check' : 'copy'} size={14} class="mr-1.5" />
                    {copiedUrl ? t('common.copied') : t('common.copy')}
                  </Button>
                </div>
              </div>

              <div class="space-y-1.5">
                <div class="flex items-center justify-between">
                  <span class="text-xs font-medium text-muted-foreground"
                    >{t('settings.prometheusSampleConfig')}</span
                  >
                  <Button size="xs" variant="ghost" onclick={copyPrometheusYaml}>
                    <Icon name={copiedYaml ? 'check' : 'copy'} size={12} class="mr-1" />
                    {copiedYaml ? t('common.copied') : t('common.copy')}
                  </Button>
                </div>
                <pre
                  class="p-3 rounded-md bg-muted/40 border border-border text-xs font-mono overflow-x-auto text-foreground/90 leading-relaxed"><code
                    >{`scrape_configs:
  - job_name: 'webkvm'
    metrics_path: '/metrics'
    scheme: 'https'
    tls_config:
      insecure_skip_verify: true
    bearer_token: 'YOUR_API_TOKEN' # omit if unauthenticated scraping is enabled
    static_configs:
      - targets: ['${typeof window !== 'undefined' ? window.location.host : 'localhost:8080'}']`}</code
                  ></pre>
                <p class="text-xs text-muted-foreground">
                  {t('settings.prometheusAuthNote')}
                </p>
              </div>

              <!-- Observability Assets (Grafana & Alertmanager) -->
              <div class="pt-4 border-t border-border grid grid-cols-1 md:grid-cols-2 gap-4">
                <!-- Grafana card -->
                <div class="p-4 rounded-md border border-border bg-card/60 space-y-2">
                  <div class="flex items-center gap-2">
                    <Icon name="activity" size={16} class="text-accent" />
                    <span class="text-xs font-semibold text-foreground"
                      >{t('settings.grafanaDashboardTitle')}</span
                    >
                  </div>
                  <p class="text-xs text-muted-foreground leading-relaxed">
                    {t('settings.grafanaDashboardDesc')}
                  </p>
                  <Button
                    size="sm"
                    variant="outline"
                    class="w-full mt-2"
                    onclick={downloadGrafanaDashboard}
                  >
                    <Icon name="download" size={14} class="mr-1.5" />
                    {t('settings.grafanaDashboardDownload')}
                  </Button>
                </div>

                <!-- Alertmanager rules card -->
                <div class="p-4 rounded-md border border-border bg-card/60 space-y-2">
                  <div class="flex items-center gap-2">
                    <Icon name="alertCircle" size={16} class="text-accent" />
                    <span class="text-xs font-semibold text-foreground"
                      >{t('settings.alertRulesTitle')}</span
                    >
                  </div>
                  <p class="text-xs text-muted-foreground leading-relaxed">
                    {t('settings.alertRulesDesc')}
                  </p>
                  <div class="flex items-center gap-2 mt-2">
                    <Button size="sm" variant="outline" class="flex-1" onclick={downloadAlertRules}>
                      <Icon name="download" size={14} class="mr-1.5" />
                      {t('settings.alertRulesDownload')}
                    </Button>
                    <Button size="sm" variant="ghost" onclick={copyAlertRules}>
                      <Icon name={copiedAlertRules ? 'check' : 'copy'} size={14} class="mr-1" />
                      {copiedAlertRules ? t('common.copied') : t('common.copy')}
                    </Button>
                  </div>
                </div>
              </div>
            </div>
          {/if}
        {/if}
      </div>
    </div>
  {/if}
</div>
