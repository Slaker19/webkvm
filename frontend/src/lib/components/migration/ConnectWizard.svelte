<script>
  import { onDestroy, tick } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Badge } from '$lib/components/ui/badge';
  import Alert from '$lib/components/Alert.svelte';
  import Checkbox from '$lib/components/Checkbox.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import Icon from '$lib/components/Icon.svelte';

  const PVEUM_COMMANDS = [
    'pveum role add WebKVMMigrate -privs "VM.Audit VM.Backup Datastore.Audit Datastore.AllocateSpace Sys.Audit"',
    'pveum user add webkvm-migrate@pve --comment "WebKVM migration"',
    'pveum user token add webkvm-migrate@pve migrate --privsep 0',
    'pveum acl modify / --users webkvm-migrate@pve --roles WebKVMMigrate --propagate 1',
    'pveum acl modify /vms --users webkvm-migrate@pve --roles WebKVMMigrate --propagate 1',
  ].join('\n');
  // ssh-keygen takes one -f per run: the glob expands to several keys and
  // fails with "Too many arguments", which is exactly what the operator saw.
  const VERIFY_CMD = 'for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$f"; done';

  let {
    disabled = false,
    showCancel = false,
    onConnected = () => {},
    onCancel = () => {},
    onBusyChange = () => {},
  } = $props();

  let step = $state(1);
  let connectMode = $state('password'); // 'password' | 'token' | 'manual'
  let clusterSsh = $state(null);
  let loadingClusterSsh = $state(false);
  let clusterSshError = $state('');
  let generatingKey = $state(false);
  let copiedKey = $state('');
  let copyError = $state('');
  let copyTimer = null;

  let host = $state('');
  let password = $state('');
  let tokenId = $state('');
  let tokenSecret = $state('');
  let sshPort = $state(22);
  let apiPort = $state(8006);
  let sshKeyPath = $state('');
  let showPorts = $state(false);
  let touched = $state({ host: false, password: false, tokenId: false, tokenSecret: false });
  let attemptedStep2 = $state(false);

  let discovering = $state(false);
  let discoverAttempted = $state(false);
  let discoverError = $state('');
  let discoveredHosts = $state([]);

  let probing = $state(false);
  let probeError = $state('');
  let probeResult = $state(null);
  let probedSig = $state('');

  // The manual setup is two tasks the operator ticks off; once both are
  // done the commands fold away, and stay folded across steps 1 and 2.
  let manualTask1Done = $state(false);
  let manualTask2Done = $state(false);
  let showManualAgain = $state(false);

  let fingerprintVerified = $state(false);
  let tokenKeyConfirmed = $state(false);
  let connecting = $state(false);
  let connectError = $state('');
  let connectedSource = $state(null);

  let hostInputEl = $state(null);
  let passwordInputEl = $state(null);
  let step3HeadingEl = $state(null);
  let step4HeadingEl = $state(null);
  let destroyed = false;

  const isPasswordMode = $derived(connectMode === 'password');
  const manualDone = $derived(manualTask1Done && manualTask2Done && !showManualAgain);
  const ownBusy = $derived(probing || connecting || discovering || generatingKey);
  const busy = $derived(disabled || ownBusy);

  const hostError = $derived(!host.trim() ? t('migration.errHostEmpty') : '');
  const passwordError = $derived(
    isPasswordMode && !password.trim() ? t('migration.errPasswordEmpty') : ''
  );
  const tokenIdError = $derived(
    !isPasswordMode && !tokenId.trim() ? t('migration.errTokenIdEmpty') : ''
  );
  const tokenSecretError = $derived(
    !isPasswordMode && !tokenSecret.trim() ? t('migration.errTokenSecretEmpty') : ''
  );
  const step2Valid = $derived(
    !hostError && (isPasswordMode ? !passwordError : !tokenIdError && !tokenSecretError)
  );
  const canContinueStep3 = $derived(
    !busy && !probing && !probeError && Boolean(probeResult?.fingerprint)
  );
  const canConnect = $derived(
    !busy && !connectedSource && (isPasswordMode ? fingerprintVerified : tokenKeyConfirmed)
  );

  const steps = $derived([
    { num: 1, label: t('migration.stepMode'), skipped: false },
    { num: 2, label: t('migration.stepDetails'), skipped: false },
    { num: 3, label: t('migration.stepProbe'), skipped: !isPasswordMode },
    { num: 4, label: t('migration.stepConfirm'), skipped: false },
  ]);

  const sshAuthCommand = $derived.by(() => {
    const pub = (clusterSsh?.public_key || '').trim();
    if (!pub) return '';
    const safe = pub.replace(/'/g, "'\\''");
    return `mkdir -p /root/.ssh && chmod 700 /root/.ssh && grep -qxF '${safe}' /root/.ssh/authorized_keys 2>/dev/null || echo '${safe}' >> /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys`;
  });

  const probeChecks = $derived.by(() => {
    const ver = probeResult?.pve_version;
    const pveLabel = ver
      ? t('migration.checkPveNode', { version: ver })
      : t('migration.checkPveNodePending');
    if (probing) {
      return [
        { key: 'ssh', state: 'loading', label: t('migration.checkSshAuth') },
        { key: 'pve', state: 'loading', label: pveLabel },
        { key: 'fp', state: 'loading', label: t('migration.checkHostKey') },
      ];
    }
    if (probeResult?.fingerprint) {
      return [
        { key: 'ssh', state: 'ok', label: t('migration.checkSshAuth') },
        { key: 'pve', state: 'ok', label: pveLabel },
        { key: 'fp', state: 'ok', label: t('migration.checkHostKey') },
      ];
    }
    if (probeError) {
      const isNotPve = /proxmox|pveversion/i.test(probeError);
      const isHostKey = /host key/i.test(probeError);
      return [
        {
          key: 'ssh',
          state: isNotPve || isHostKey ? 'ok' : 'fail',
          label: t('migration.checkSshAuth'),
        },
        { key: 'pve', state: isNotPve ? 'fail' : 'pending', label: pveLabel },
        { key: 'fp', state: isHostKey ? 'fail' : 'pending', label: t('migration.checkHostKey') },
      ];
    }
    return [
      { key: 'ssh', state: 'pending', label: t('migration.checkSshAuth') },
      { key: 'pve', state: 'pending', label: pveLabel },
      { key: 'fp', state: 'pending', label: t('migration.checkHostKey') },
    ];
  });

  const successItems = $derived(
    isPasswordMode
      ? [
          t('migration.createdRole'),
          t('migration.createdUser'),
          t('migration.createdToken'),
          t('migration.createdAuthKey'),
          t('migration.createdHostFingerprint'),
          t('migration.createdApiCert'),
        ]
      : [
          t('migration.verifiedToken'),
          t('migration.createdApiCert'),
          t('migration.verifiedSshAccess'),
        ]
  );

  $effect(() => {
    onBusyChange(ownBusy);
  });

  onDestroy(() => {
    destroyed = true;
    if (copyTimer) clearTimeout(copyTimer);
    onBusyChange(false);
  });

  function currentProbeSig() {
    return `${host.trim()}|${Number(sshPort) || 22}|${password}`;
  }

  // The confirmation is about one host and one token: changing either means
  // the operator must confirm again.
  function invalidateTokenConfirm() {
    tokenKeyConfirmed = false;
    connectError = '';
  }

  function invalidateProbe() {
    probeResult = null;
    probeError = '';
    probedSig = '';
    fingerprintVerified = false;
    connectError = '';
  }

  async function focusStepField(targetStep) {
    await tick();
    if (destroyed) return;
    if (targetStep === 2) hostInputEl?.focus();
    else if (targetStep === 3) step3HeadingEl?.focus();
    else if (targetStep === 4) step4HeadingEl?.focus();
  }

  async function goToStep(nextStep) {
    connectError = '';
    step = nextStep;
    if (nextStep === 3 && probedSig !== currentProbeSig()) {
      void runProbe();
    }
    await focusStepField(nextStep);
  }

  async function loadClusterSsh() {
    loadingClusterSsh = true;
    clusterSshError = '';
    try {
      const res = await api.getClusterSSH();
      if (!destroyed) clusterSsh = res;
    } catch (err) {
      if (!destroyed) clusterSshError = err?.message || String(err);
    } finally {
      if (!destroyed) loadingClusterSsh = false;
    }
  }

  function handleModeSelect(nextMode) {
    connectMode = nextMode;
    connectError = '';
    if (nextMode === 'manual' && !clusterSsh && !loadingClusterSsh) {
      void loadClusterSsh();
    }
  }

  async function handleCreateClusterKey() {
    if (busy) return;
    generatingKey = true;
    clusterSshError = '';
    try {
      await api.generateClusterSSHKey();
      if (destroyed) return;
      await loadClusterSsh();
    } catch (err) {
      if (!destroyed) clusterSshError = err?.message || String(err);
    } finally {
      if (!destroyed) generatingKey = false;
    }
  }

  async function copyText(key, text) {
    if (!text) return;
    copyError = '';
    let ok = false;
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
        ok = true;
      }
    } catch {
      ok = false;
    }
    if (!ok) {
      try {
        const ta = document.createElement('textarea');
        ta.value = text;
        ta.setAttribute('readonly', '');
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        ok = Boolean(document.execCommand?.('copy'));
        ta.remove();
      } catch {
        ok = false;
      }
    }
    if (!ok) {
      copyError = t('migration.copyFailed');
      return;
    }
    copiedKey = key;
    if (copyTimer) clearTimeout(copyTimer);
    copyTimer = setTimeout(() => {
      if (!destroyed) copiedKey = '';
    }, 2000);
  }

  async function handleDiscover() {
    if (busy || !isPasswordMode) return;
    discovering = true;
    discoverAttempted = true;
    discoverError = '';
    try {
      const res = await api.discoverPveHosts();
      if (destroyed) return;
      discoveredHosts = Array.isArray(res?.hosts) ? res.hosts : [];
    } catch (err) {
      if (destroyed) return;
      discoveredHosts = [];
      discoverError = err?.message || String(err);
    } finally {
      if (!destroyed) discovering = false;
    }
  }

  async function pickDiscoveredHost(addr) {
    host = addr;
    touched = { ...touched, host: true };
    invalidateProbe();
    await tick();
    if (!destroyed) passwordInputEl?.focus();
  }

  async function runProbe() {
    if (probing || !isPasswordMode) return;
    const sig = currentProbeSig();
    probing = true;
    probeError = '';
    probeResult = null;
    fingerprintVerified = false;
    try {
      const res = await api.probePve({
        host: host.trim(),
        ssh_port: Number(sshPort) || 22,
        password,
      });
      if (destroyed) return;
      probeResult = res;
      probedSig = sig;
    } catch (err) {
      if (destroyed) return;
      probeError = err?.message || String(err);
      probedSig = '';
    } finally {
      if (!destroyed) probing = false;
    }
  }

  async function handleConnect(e) {
    e?.preventDefault();
    if (!canConnect) return;
    const trimmedHost = host.trim();
    const parsedPort = Number(apiPort);
    const parsedSshPort = Number(sshPort) || 22;

    connecting = true;
    connectError = '';
    try {
      const payload = isPasswordMode
        ? {
            host: trimmedHost,
            ...(parsedPort > 0 && parsedPort !== 8006 ? { port: parsedPort } : {}),
            ssh_port: parsedSshPort,
            password,
            fingerprint: probeResult.fingerprint,
          }
        : {
            host: trimmedHost,
            ...(parsedPort > 0 && parsedPort !== 8006 ? { port: parsedPort } : {}),
            ssh_port: parsedSshPort,
            token_id: tokenId.trim(),
            token_secret: tokenSecret,
            ...(sshKeyPath.trim() ? { ssh_key_path: sshKeyPath.trim() } : {}),
          };
      const res = await api.addPveSource(payload);
      if (destroyed) return;
      password = '';
      tokenSecret = '';
      connectedSource = res?.source || { host: trimmedHost };
    } catch (err) {
      if (destroyed) return;
      connectError = err?.message || String(err);
    } finally {
      if (!destroyed) connecting = false;
    }
  }

  function handleStepContinue() {
    if (busy) return;
    if (step === 1) void goToStep(2);
    else if (step === 2) {
      attemptedStep2 = true;
      if (!step2Valid) return;
      void goToStep(isPasswordMode ? 3 : 4);
    } else if (step === 3 && canContinueStep3) {
      void goToStep(4);
    }
  }

  function handleStepBack() {
    if (busy || connectedSource) return;
    if (step === 2) void goToStep(1);
    else if (step === 3) void goToStep(2);
    else if (step === 4) void goToStep(isPasswordMode ? 3 : 2);
  }
</script>

{#snippet manualHelp()}
  {#if manualDone}
    <div
      class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-success/30 bg-success/10 text-foreground p-3.5"
      role="status"
      aria-live="polite"
    >
      <span class="flex items-center gap-2 text-sm text-foreground">
        <Icon name="checkCircle" size={16} class="text-success shrink-0" />
        {t('migration.manualDoneTitle')}
      </span>
      <Button
        type="button"
        variant="outline"
        size="sm"
        class="min-h-11"
        onclick={() => (showManualAgain = true)}
      >
        {t('migration.manualShowAgain')}
      </Button>
    </div>
  {:else}
    <div class="space-y-2.5">
      {#if copyError}
        <Alert variant="error">{copyError}</Alert>
      {/if}

      <div class="rounded-lg border border-border bg-muted/20 p-4 space-y-2">
        <div class="flex flex-wrap items-start justify-between gap-2">
          <h3 class="text-xs font-semibold text-foreground">
            {t('migration.manualCommandsTitle')}
          </h3>
          <div class="flex items-center gap-2">
            <Checkbox
              id="pve-manual-task-1"
              bind:checked={manualTask1Done}
              label={t('migration.manualTaskDone')}
            />
            {@render copyBtn('pveum', PVEUM_COMMANDS)}
          </div>
        </div>
        <p class="text-xs text-muted-foreground">{t('migration.manualCommandsHint')}</p>
        <pre
          class="rounded-md border border-border bg-background p-2.5 text-xs font-mono overflow-x-auto whitespace-pre-wrap break-all">{PVEUM_COMMANDS}</pre>
      </div>

      <div class="rounded-lg border border-border bg-muted/20 p-4 space-y-2">
        <div class="flex flex-wrap items-start justify-between gap-2">
          <h3 class="text-xs font-semibold text-foreground">{t('migration.manualSshTitle')}</h3>
          {#if clusterSsh?.configured && clusterSsh?.public_key}
            <Checkbox
              id="pve-manual-task-2"
              bind:checked={manualTask2Done}
              label={t('migration.manualTaskDone')}
            />
          {/if}
        </div>
        {#if loadingClusterSsh}
          <div
            role="status"
            aria-live="polite"
            class="flex items-center gap-2 text-xs text-muted-foreground"
          >
            <Spinner size="sm" />
            <span>{t('migration.loadingClusterKey')}</span>
          </div>
        {:else if clusterSshError}
          <Alert variant="error">{clusterSshError}</Alert>
        {:else if !clusterSsh?.configured || !clusterSsh?.public_key}
          <div class="space-y-2">
            <p class="text-xs text-muted-foreground">{t('migration.noClusterKey')}</p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              class="min-h-11"
              disabled={busy}
              onclick={handleCreateClusterKey}
            >
              {#if generatingKey}
                <Spinner size="sm" />
                <span>{t('migration.creatingClusterKey')}</span>
              {:else}
                <Icon name="key" size={14} />
                <span>{t('migration.createClusterKey')}</span>
              {/if}
            </Button>
          </div>
        {:else}
          <div class="space-y-1.5">
            <p class="text-xs text-muted-foreground">{t('migration.clusterPubKeyLabel')}</p>
            <code
              class="block rounded border border-border bg-background px-2.5 py-1.5 text-[11px] font-mono break-all"
            >
              {clusterSsh.public_key}
            </code>
          </div>
          <div class="flex justify-end">
            {@render copyBtn('ssh', sshAuthCommand)}
          </div>
          <pre
            class="rounded-md border border-border bg-background p-2.5 text-xs font-mono overflow-x-auto whitespace-pre-wrap break-all">{sshAuthCommand}</pre>
        {/if}
      </div>

      {#if manualTask1Done && manualTask2Done}
        <div class="flex justify-end">
          <Button
            type="button"
            variant="outline"
            size="sm"
            class="min-h-11"
            onclick={() => (showManualAgain = false)}
          >
            {t('migration.manualHide')}
          </Button>
        </div>
      {/if}
    </div>
  {/if}
{/snippet}

{#snippet copyBtn(key, text)}
  <Button
    type="button"
    variant="outline"
    size="sm"
    class="min-h-11"
    onclick={() => copyText(key, text)}
  >
    <Icon name={copiedKey === key ? 'check' : 'copy'} size={14} />
    <span>{copiedKey === key ? t('migration.copied') : t('migration.copyBtn')}</span>
  </Button>
{/snippet}

<form
  onsubmit={(e) => {
    e.preventDefault();
    if (step === 4) void handleConnect(e);
    else handleStepContinue();
  }}
  class="space-y-3.5 sm:space-y-5"
  novalidate
>
  <nav aria-label={t('migration.wizardStepsLabel')}>
    <ol class="grid grid-cols-2 sm:grid-cols-4 gap-2 list-none m-0 p-0">
      {#each steps as s (s.num)}
        {@const isCurrent = step === s.num}
        {@const isDone = (step > s.num && !s.skipped) || (s.num === 4 && Boolean(connectedSource))}
        <li
          aria-current={isCurrent ? 'step' : undefined}
          class="flex items-center gap-2 h-full rounded-lg border px-3 py-2 text-xs font-medium {isCurrent
            ? 'border-accent bg-accent/10 text-foreground'
            : s.skipped
              ? 'border-border/50 bg-muted/20 text-muted-foreground opacity-55'
              : isDone
                ? 'border-success/40 bg-success/10 text-foreground'
                : 'border-border bg-muted/20 text-muted-foreground'}"
        >
          <span
            class="h-5 w-5 shrink-0 rounded-full flex items-center justify-center text-[11px] font-semibold {isCurrent
              ? 'bg-primary-strong text-primary-foreground'
              : isDone
                ? 'bg-success text-white'
                : 'bg-muted text-muted-foreground'}"
            aria-hidden="true"
          >
            {#if isDone}
              <Icon name="check" size={12} />
            {:else}
              {s.num}
            {/if}
          </span>
          <span class="min-w-0 leading-tight">
            {s.label}
            {#if s.skipped}
              <span class="sr-only">({t('migration.stepSkipped')})</span>
            {/if}
          </span>
        </li>
      {/each}
    </ol>
  </nav>

  {#if step === 1}
    <div class="space-y-4 transition-opacity duration-150">
      <fieldset class="space-y-2.5" disabled={busy}>
        <legend class="text-sm font-medium mb-2">{t('migration.modeLegend')}</legend>
        {#each [{ id: 'password', title: t('migration.modePasswordTitle'), desc: t('migration.modePasswordDesc'), rec: true }, { id: 'token', title: t('migration.modeTokenTitle'), desc: t('migration.modeTokenDesc'), rec: false }, { id: 'manual', title: t('migration.modeManualTitle'), desc: t('migration.modeManualDesc'), rec: false }] as opt (opt.id)}
          {@const checked = connectMode === opt.id}
          <label
            class="flex items-start gap-3 rounded-lg border p-3 sm:p-3.5 cursor-pointer transition-colors min-h-11 focus-within:ring-2 focus-within:ring-accent {checked
              ? 'border-accent bg-accent/5'
              : 'border-border hover:bg-muted/30'}"
          >
            <input
              type="radio"
              name="pve-connect-mode"
              value={opt.id}
              {checked}
              onchange={() => handleModeSelect(opt.id)}
              class="mt-1 h-4 w-4 accent-accent cursor-pointer shrink-0"
            />
            <span class="flex-1 min-w-0 space-y-1">
              <span class="flex flex-wrap items-center gap-2">
                <span class="text-sm font-semibold text-foreground">{opt.title}</span>
                {#if opt.rec}
                  <Badge variant="info">{t('migration.recommendedBadge')}</Badge>
                {/if}
              </span>
              <span class="block text-xs text-muted-foreground leading-relaxed">{opt.desc}</span>
            </span>
          </label>
        {/each}
      </fieldset>

      {#if connectMode === 'manual'}
        {@render manualHelp()}
      {/if}
    </div>
  {:else if step === 2}
    <div class="space-y-4 transition-opacity duration-150">
      {#if isPasswordMode}
        <div class="rounded-lg border border-border bg-muted/20 p-3 space-y-2.5">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <p class="text-xs text-muted-foreground">{t('migration.discoverNotice')}</p>
            <Button
              type="button"
              variant="outline"
              size="sm"
              class="min-h-11"
              disabled={busy}
              onclick={handleDiscover}
            >
              {#if discovering}
                <Spinner size="sm" />
              {:else}
                <Icon name="search" size={14} />
              {/if}
              <span>{t('migration.discoverBtn')}</span>
            </Button>
          </div>

          {#if discovering}
            <div
              role="status"
              aria-live="polite"
              class="flex items-center gap-2 text-xs text-muted-foreground"
            >
              <Spinner size="sm" />
              <span>{t('migration.discovering')}</span>
            </div>
          {:else if discoverError}
            <Alert variant="error">{discoverError}</Alert>
          {:else if discoverAttempted}
            {#if discoveredHosts.length === 0}
              <p role="status" aria-live="polite" class="text-xs text-muted-foreground">
                {t('migration.discoverEmpty')}
              </p>
            {:else}
              <ul class="space-y-1.5 list-none m-0 p-0">
                {#each discoveredHosts as d (d.address)}
                  <li>
                    <button
                      type="button"
                      disabled={busy}
                      onclick={() => pickDiscoveredHost(d.address)}
                      class="w-full min-h-11 text-left rounded-md border border-border bg-background px-3 py-2 text-xs font-mono hover:border-accent hover:bg-accent/5 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent flex items-center justify-between gap-2"
                    >
                      <span>
                        {d.version
                          ? t('migration.discoveredRow', { address: d.address, version: d.version })
                          : t('migration.discoveredRowNoVer', { address: d.address })}
                      </span>
                      <Icon name="chevronRight" size={14} class="text-muted-foreground shrink-0" />
                    </button>
                  </li>
                {/each}
              </ul>
            {/if}
          {/if}
        </div>
      {/if}

      <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label for="pve-host" class="block text-sm font-medium mb-1.5"
            >{t('migration.host')}</label
          >
          <Input
            id="pve-host"
            bind:ref={hostInputEl}
            bind:value={host}
            oninput={() => {
              invalidateProbe();
              invalidateTokenConfirm();
            }}
            onblur={() => (touched = { ...touched, host: true })}
            placeholder="192.168.1.10"
            disabled={busy}
            autocomplete="off"
            aria-invalid={(touched.host || attemptedStep2) && Boolean(hostError)
              ? 'true'
              : undefined}
            aria-describedby={(touched.host || attemptedStep2) && hostError
              ? 'pve-host-err'
              : undefined}
            required
          />
          {#if (touched.host || attemptedStep2) && hostError}
            <p id="pve-host-err" class="text-xs text-destructive mt-1">{hostError}</p>
          {/if}
        </div>

        {#if isPasswordMode}
          <div>
            <label for="pve-password" class="block text-sm font-medium mb-1.5">
              {t('migration.password')}
            </label>
            <Input
              id="pve-password"
              type="password"
              bind:ref={passwordInputEl}
              bind:value={password}
              oninput={invalidateProbe}
              onblur={() => (touched = { ...touched, password: true })}
              disabled={busy}
              autocomplete="off"
              aria-invalid={(touched.password || attemptedStep2) && Boolean(passwordError)
                ? 'true'
                : undefined}
              aria-describedby={(touched.password || attemptedStep2) && passwordError
                ? 'pve-password-err'
                : undefined}
              required
            />
            {#if (touched.password || attemptedStep2) && passwordError}
              <p id="pve-password-err" class="text-xs text-destructive mt-1">{passwordError}</p>
            {/if}
          </div>
        {:else}
          <div>
            <label for="pve-token-id" class="block text-sm font-medium mb-1.5">
              {t('migration.tokenId')}
            </label>
            <Input
              id="pve-token-id"
              bind:value={tokenId}
              oninput={invalidateTokenConfirm}
              onblur={() => (touched = { ...touched, tokenId: true })}
              placeholder="webkvm-migrate@pve!migrate"
              disabled={busy}
              autocomplete="off"
              aria-invalid={(touched.tokenId || attemptedStep2) && Boolean(tokenIdError)
                ? 'true'
                : undefined}
              aria-describedby={(touched.tokenId || attemptedStep2) && tokenIdError
                ? 'pve-token-id-err'
                : undefined}
              required
            />
            {#if (touched.tokenId || attemptedStep2) && tokenIdError}
              <p id="pve-token-id-err" class="text-xs text-destructive mt-1">{tokenIdError}</p>
            {/if}
          </div>

          <div class="sm:col-span-2">
            <label for="pve-token-secret" class="block text-sm font-medium mb-1.5">
              {t('migration.tokenSecret')}
            </label>
            <Input
              id="pve-token-secret"
              type="password"
              bind:value={tokenSecret}
              oninput={invalidateTokenConfirm}
              onblur={() => (touched = { ...touched, tokenSecret: true })}
              disabled={busy}
              autocomplete="off"
              aria-invalid={(touched.tokenSecret || attemptedStep2) && Boolean(tokenSecretError)
                ? 'true'
                : undefined}
              aria-describedby={(touched.tokenSecret || attemptedStep2) && tokenSecretError
                ? 'pve-token-secret-err'
                : undefined}
              required
            />
            {#if (touched.tokenSecret || attemptedStep2) && tokenSecretError}
              <p id="pve-token-secret-err" class="text-xs text-destructive mt-1">
                {tokenSecretError}
              </p>
            {/if}
          </div>
        {/if}
      </div>

      <div>
        <button
          type="button"
          class="inline-flex items-center gap-1.5 min-h-11 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent rounded px-1"
          aria-expanded={showPorts}
          aria-controls="pve-other-ports"
          disabled={busy}
          onclick={() => (showPorts = !showPorts)}
        >
          <Icon name={showPorts ? 'chevronDown' : 'chevronRight'} size={14} />
          <span>{t('migration.otherPorts')}</span>
        </button>

        {#if showPorts}
          <div
            id="pve-other-ports"
            class="mt-2 rounded-lg border border-border bg-muted/20 p-3.5 space-y-3"
          >
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <label for="pve-ssh-port" class="block text-sm font-medium mb-1.5">
                  {t('migration.sshPort')}
                </label>
                <Input
                  id="pve-ssh-port"
                  type="number"
                  min="1"
                  max="65535"
                  bind:value={sshPort}
                  oninput={invalidateProbe}
                  disabled={busy}
                />
              </div>
              <div>
                <label for="pve-api-port" class="block text-sm font-medium mb-1.5">
                  {t('migration.apiPort')}
                </label>
                <Input
                  id="pve-api-port"
                  type="number"
                  min="1"
                  max="65535"
                  bind:value={apiPort}
                  oninput={() => (connectError = '')}
                  disabled={busy}
                />
              </div>
            </div>
            {#if !isPasswordMode}
              <div>
                <label for="pve-ssh-key-path" class="block text-sm font-medium mb-1.5">
                  {t('migration.sshKeyPath')}
                </label>
                <Input
                  id="pve-ssh-key-path"
                  bind:value={sshKeyPath}
                  oninput={invalidateTokenConfirm}
                  placeholder="/opt/webkvm/ssh/id_ed25519"
                  disabled={busy}
                  autocomplete="off"
                />
              </div>
            {/if}
          </div>
        {/if}
      </div>

      {#if connectMode === 'manual'}
        <p class="text-xs text-muted-foreground">{t('migration.manualSecretHint')}</p>
        {@render manualHelp()}
      {/if}
    </div>
  {:else if step === 3}
    <div class="space-y-4 transition-opacity duration-150">
      <h3 bind:this={step3HeadingEl} tabindex="-1" class="text-sm font-semibold focus:outline-none">
        {t('migration.stepProbe')}
      </h3>

      {#if probing}
        <div
          role="status"
          aria-live="polite"
          class="flex items-center gap-2 text-xs text-muted-foreground bg-muted/30 rounded-md p-2.5 border border-border"
        >
          <Spinner size="sm" />
          <span>{t('migration.probing')}</span>
        </div>
      {/if}

      <ul class="space-y-2 list-none m-0 p-0 rounded-lg border border-border bg-muted/20 p-3.5">
        {#each probeChecks as c (c.key)}
          <li class="flex items-center gap-2.5 text-sm">
            {#if c.state === 'loading'}
              <Spinner size="sm" />
            {:else if c.state === 'ok'}
              <Icon name="checkCircle" size={16} class="text-success shrink-0" />
            {:else if c.state === 'fail'}
              <Icon name="alertCircle" size={16} class="text-destructive shrink-0" />
            {:else}
              <span class="h-4 w-4 rounded-full border border-border shrink-0" aria-hidden="true"
              ></span>
            {/if}
            <span class={c.state === 'fail' ? 'text-destructive font-medium' : 'text-foreground'}>
              {c.label}
            </span>
          </li>
        {/each}
      </ul>

      {#if probeError}
        <Alert variant="error">{probeError}</Alert>
        <div class="flex flex-wrap gap-2">
          <Button
            type="button"
            variant="outline"
            class="min-h-11"
            disabled={busy}
            onclick={() => void goToStep(2)}
          >
            {t('migration.backToDetails')}
          </Button>
          <Button
            type="button"
            variant="outline"
            class="min-h-11"
            disabled={busy}
            onclick={() => void runProbe()}
          >
            <Icon name="refresh" size={14} />
            <span>{t('migration.retry')}</span>
          </Button>
        </div>
      {/if}
    </div>
  {:else}
    <div class="space-y-4 transition-opacity duration-150">
      <h3 bind:this={step4HeadingEl} tabindex="-1" class="text-sm font-semibold focus:outline-none">
        {t('migration.stepConfirm')}
      </h3>

      {#if connectedSource}
        <div
          role="status"
          aria-live="polite"
          class="rounded-lg border border-success/40 bg-success/10 text-foreground p-4 space-y-3"
        >
          <div class="flex items-center gap-2 text-sm font-semibold text-success">
            <Icon name="checkCircle" size={18} />
            <span>{t('migration.connectSuccessTitle', { host: connectedSource.host })}</span>
          </div>
          <ul class="space-y-1.5 list-none m-0 p-0 text-xs text-foreground">
            {#each successItems as item (item)}
              <li class="flex items-center gap-2">
                <Icon name="check" size={14} class="text-success shrink-0" />
                <span>{item}</span>
              </li>
            {/each}
          </ul>
          <div class="pt-1 flex justify-end">
            <Button type="button" class="min-h-11" onclick={() => onConnected(connectedSource)}>
              <span>{t('migration.nextChooseGuest')}</span>
              <Icon name="arrowRight" size={15} />
            </Button>
          </div>
        </div>
      {:else}
        {#if copyError}
          <Alert variant="error">{copyError}</Alert>
        {/if}

        {#if isPasswordMode}
          <div class="rounded-lg border border-border bg-muted/20 p-4 space-y-3 text-xs">
            <div class="space-y-1.5">
              <div class="flex items-center justify-between gap-2">
                <span class="text-muted-foreground font-medium"
                  >{t('migration.fingerprintLabel')}</span
                >
                {@render copyBtn('fp', probeResult?.fingerprint?.sha256 || '')}
              </div>
              <code
                class="block font-mono text-xs bg-background border border-border rounded px-2.5 py-2 break-all text-foreground"
              >
                {probeResult?.fingerprint?.sha256}
              </code>
            </div>

            <div class="space-y-1.5">
              <div class="flex items-center justify-between gap-2">
                <span class="text-muted-foreground">{t('migration.fingerprintHint')}</span>
                {@render copyBtn('verifyCmd', VERIFY_CMD)}
              </div>
              <code
                class="block font-mono text-[11px] bg-background border border-border rounded px-2.5 py-1.5"
              >
                {VERIFY_CMD}
              </code>
            </div>

            <div class="pt-1">
              <Checkbox
                id="pve-verify-fingerprint"
                bind:checked={fingerprintVerified}
                disabled={busy}
                label={t('migration.verifyFingerprint')}
              />
            </div>
          </div>
        {:else}
          <div class="rounded-lg border border-border bg-muted/20 p-4 space-y-3 text-xs">
            <p class="font-medium text-foreground">{t('migration.tokenSummaryTitle')}</p>
            <ul class="space-y-1.5 list-none m-0 p-0 text-muted-foreground">
              <li class="flex items-center gap-2">
                <Icon name="check" size={14} class="text-accent shrink-0" />
                <span>{t('migration.tokenSummaryValid', { tokenId: tokenId.trim() })}</span>
              </li>
              <li class="flex items-center gap-2">
                <Icon name="check" size={14} class="text-accent shrink-0" />
                <span>
                  {t('migration.tokenSummaryCert', {
                    endpoint: `${host.trim()}:${Number(apiPort) || 8006}`,
                  })}
                </span>
              </li>
              <li class="flex items-center gap-2">
                <Icon name="check" size={14} class="text-accent shrink-0" />
                <span>{t('migration.tokenSummarySsh')}</span>
              </li>
            </ul>
            <div class="pt-1">
              <Checkbox
                id="pve-confirm-token-ssh"
                bind:checked={tokenKeyConfirmed}
                disabled={busy}
                label={t('migration.confirmTokenKey')}
              />
            </div>
          </div>
        {/if}

        {#if connecting}
          <div
            role="status"
            aria-live="polite"
            class="flex items-center gap-2 text-xs text-muted-foreground bg-muted/30 rounded-md p-2.5 border border-border"
          >
            <Spinner size="sm" />
            <span>
              {isPasswordMode ? t('migration.connectingPrepare') : t('migration.connectingVerify')}
            </span>
          </div>
        {/if}

        {#if connectError}
          <Alert variant="error">{connectError}</Alert>
          <div class="flex flex-wrap gap-2">
            <Button
              type="button"
              variant="outline"
              class="min-h-11"
              disabled={!canConnect}
              onclick={() => void handleConnect()}
            >
              {t('migration.retryConnect')}
            </Button>
            <Button
              type="button"
              variant="outline"
              class="min-h-11"
              disabled={busy}
              onclick={() => void goToStep(2)}
            >
              {t('migration.fixDetails')}
            </Button>
          </div>
        {/if}
      {/if}
    </div>
  {/if}

  {#if !connectedSource}
    <div
      class="sticky bottom-0 z-10 -mx-4 px-4 py-3 bg-card/95 backdrop-blur border-t border-border rounded-b-lg space-y-2 sm:static sm:mx-0 sm:px-0 sm:py-0 sm:pt-3 sm:bg-transparent sm:backdrop-blur-none sm:rounded-none sm:border-border/60"
    >
      {#if step === 2 && !step2Valid}
        <p id="pve-step2-disabled-reason" class="text-xs text-muted-foreground text-right">
          {isPasswordMode
            ? t('migration.step2DisabledPasswordHint')
            : t('migration.step2DisabledTokenHint')}
        </p>
      {:else if step === 3 && !canContinueStep3}
        <p id="pve-step3-disabled-reason" class="text-xs text-muted-foreground text-right">
          {probeError ? t('migration.step3FailedHint') : t('migration.step3DisabledHint')}
        </p>
      {:else if step === 4 && !canConnect && !connecting}
        <p id="pve-step4-disabled-reason" class="text-xs text-muted-foreground text-right">
          {isPasswordMode ? t('migration.verifyRequired') : t('migration.confirmTokenKeyRequired')}
        </p>
      {/if}

      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex gap-2">
          {#if showCancel}
            <Button
              type="button"
              variant="outline"
              class="min-h-11"
              onclick={onCancel}
              disabled={busy}
            >
              {t('common.cancel')}
            </Button>
          {/if}
          {#if step > 1}
            <Button
              type="button"
              variant="outline"
              class="min-h-11"
              onclick={handleStepBack}
              disabled={busy}
            >
              {t('migration.back')}
            </Button>
          {/if}
        </div>

        <div class="flex justify-end">
          {#if step < 4}
            <Button
              type="submit"
              class="min-h-11"
              disabled={busy || (step === 2 && !step2Valid) || (step === 3 && !canContinueStep3)}
              aria-describedby={step === 2 && !step2Valid
                ? 'pve-step2-disabled-reason'
                : step === 3 && !canContinueStep3
                  ? 'pve-step3-disabled-reason'
                  : undefined}
            >
              {t('migration.continue')}
            </Button>
          {:else}
            <Button
              type="submit"
              class="min-h-11"
              disabled={!canConnect}
              aria-describedby={!canConnect && !connecting
                ? 'pve-step4-disabled-reason'
                : undefined}
            >
              {#if connecting}
                <Spinner size="sm" color="text-white" />
              {:else}
                {isPasswordMode ? t('migration.connectAndPrepare') : t('migration.connect')}
              {/if}
            </Button>
          {/if}
        </div>
      </div>
    </div>
  {/if}
</form>
