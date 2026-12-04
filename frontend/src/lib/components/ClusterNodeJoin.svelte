<script>
  /**
   * ClusterNodeJoin — "Add a node" workflow for an existing Pacemaker cluster
   * (HA Phase 1b).
   *
   * Sequence:
   *  1. Operator enters host, optional IP, pcsd user (default hacluster), password
   *     and the SHA-256 fingerprint of the node's pcsd certificate read on the
   *     node itself (required unless the server already holds an approved one).
   *  2. POST /api/modules/ha/cluster/auth: the server exchanges the password for a
   *     pcsd token only over a TLS connection pinned to that approved identity and
   *     registers the token through the local pcsd; the password is cleared from
   *     memory here right after the call and never saved to stores or localStorage.
   *     Replacing an approved fingerprint needs the explicit rotation checkbox.
   *  3. POST /api/modules/ha/cluster/nodes starts the async join job (HTTP 202),
   *     which runs the 8 blocking preflights, `pcs cluster node add`, and online check.
   *  4. Polls GET /api/jobs/{id} + GET /api/jobs/{id}/log until done/error.
   */
  import { onDestroy } from 'svelte';
  import { api } from '$lib/stores/auth.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Badge } from '$lib/components/ui/badge';
  import Alert from '$lib/components/Alert.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import { codeText } from '$lib/utils/nodes.js';
  import { clusterModule, markProxmoxManagedError } from '$lib/stores/clusterModule.svelte.js';
  import {
    validateJoinForm,
    buildAuthBody,
    buildNodeJoinBody,
    generateJoinIdempotencyKey,
    deriveJoinSteps,
  } from '$lib/utils/clusterJoin.js';

  const MAX_POLL_ERRORS = 5;

  let {
    existingNodes = [],
    pollMs = 1000,
    disabled = false,
    onJoined = null,
    onCheckReadiness = null,
  } = $props();

  let host = $state('');
  let address = $state('');
  let username = $state('hacluster');
  let password = $state('');
  let pcsdFingerprint = $state('');
  let rotatePcsdPin = $state(false);
  let showErrors = $state(false);

  // 'form' | 'authenticating' | 'running' | 'done' | 'error'
  let phase = $state('form');
  let authenticatedHost = $state('');
  let submitError = $state('');
  let submitErrorCode = $state('');
  let jobId = $state('');
  let job = $state(null);
  let jobLogText = $state('');
  let pollErrors = $state(0);
  let pollStopped = $state(false);
  let idempotencyKey = ''; // not rendered: plain state, no reactive churn
  let idempotencyHost = ''; // not rendered: plain state, no reactive churn

  let pollTimer = null;
  let polling = false;
  let destroyed = false;

  const validation = $derived(
    validateJoinForm({ host, address, username, password, pcsdFingerprint })
  );
  const busy = $derived(phase === 'authenticating' || phase === 'running');
  const steps = $derived(deriveJoinSteps(job));
  const progressPct = $derived(
    phase === 'done' ? 100 : Math.min(100, Math.max(0, Math.round(Number(job?.progress || 0))))
  );
  const effectiveErrorCode = $derived(
    job?.error_code || job?.result?.error_code || submitErrorCode || ''
  );
  const effectiveErrorDetail = $derived(job?.error || job?.result?.error || submitError || '');
  const remainingCommands = $derived(
    Array.isArray(job?.result?.commands_remaining) ? job.result.commands_remaining : []
  );
  const displayLog = $derived.by(() => {
    if (jobLogText) return jobLogText;
    if (Array.isArray(job?.logs) && job.logs.length) {
      return job.logs.map((l) => `${l.ts} ${l.msg}`).join('\n');
    }
    if (Array.isArray(job?.result?.log) && job.result.log.length) {
      return job.result.log.join('\n');
    }
    return '';
  });

  function clearPassword() {
    password = '';
  }

  function clearPoll() {
    if (pollTimer) clearTimeout(pollTimer);
    pollTimer = null;
  }

  function schedulePoll() {
    clearPoll();
    if (destroyed) return;
    pollTimer = setTimeout(pollJob, pollMs);
  }

  function errorText(code, fallbackMsg = '') {
    if (code === 'PROXMOX_MANAGED') {
      return t('nodes.clusterModule.proxmoxManagedBody');
    }
    if (code === 'PACEMAKER_RUNNING') {
      return t('nodes.clusterModule.disablePacemakerRunning');
    }
    if (code) {
      const key = `nodes.cw.join.errors.${code}`;
      const translated = t(key);
      if (translated !== key) return translated;
    }
    return fallbackMsg || t('nodes.cw.join.errors.unknown');
  }

  function stepLabel(id) {
    const key = `nodes.cw.join.stepIds.${id}`;
    const out = t(key);
    return out === key ? id : out;
  }

  const stepStateText = (s) => codeText(t, 'nodes.cw.stepState', s, 'nodes.cw.stepStateUnknown');

  async function fetchJobLog(id) {
    if (!api.getJobLogText) return;
    try {
      const text = await api.getJobLogText(id);
      if (!destroyed && typeof text === 'string' && text.trim()) {
        jobLogText = text;
      }
    } catch {
      /* optional enrichment: job.logs / job.result.log remain available */
    }
  }

  async function pollJob() {
    if (destroyed || polling || !jobId) return;
    polling = true;
    try {
      const current = await api.getJob(jobId);
      if (destroyed) return;
      pollErrors = 0;
      job = current;
      await fetchJobLog(jobId);
      if (destroyed) return;

      if (current?.status === 'done' || current?.status === 'completed') {
        clearPassword();
        phase = 'done';
        onJoined?.(current);
      } else if (current?.status === 'error') {
        clearPassword();
        const code = current?.error_code || current?.result?.error_code || '';
        if (code === 'PROXMOX_MANAGED') {
          markProxmoxManagedError({ code });
        }
        phase = 'error';
      } else {
        schedulePoll();
      }
    } catch (e) {
      if (destroyed) return;
      if (markProxmoxManagedError(e)) {
        clearPassword();
        phase = 'error';
        submitErrorCode = 'PROXMOX_MANAGED';
        submitError = e?.message || '';
        return;
      }
      pollErrors += 1;
      if (pollErrors >= MAX_POLL_ERRORS) pollStopped = true;
      else schedulePoll();
    } finally {
      polling = false;
    }
  }

  function retryPoll() {
    pollErrors = 0;
    pollStopped = false;
    pollJob();
  }

  async function startJoin(e) {
    e?.preventDefault?.();
    showErrors = true;
    if (disabled || !validation.valid || busy || clusterModule.proxmoxManaged) return;

    submitError = '';
    submitErrorCode = '';
    authenticatedHost = '';
    jobId = '';
    job = null;
    jobLogText = '';
    pollErrors = 0;
    pollStopped = false;

    const authBody = buildAuthBody({
      host,
      address,
      username,
      password,
      pcsdFingerprint,
      rotatePcsdPin,
    });
    // Reuse the key across retries so a lost response replays the same job
    // instead of queueing a second join.
    if (idempotencyHost !== host) {
      idempotencyKey = generateJoinIdempotencyKey(host);
      idempotencyHost = host;
    }
    const joinBody = buildNodeJoinBody({ host, address, idempotencyKey });

    phase = 'authenticating';
    try {
      const authRes = await api.haClusterAuth(authBody);
      if (destroyed) return;
      // Clear password from memory as soon as auth completes so it cannot linger.
      clearPassword();
      // A rotation is a one-shot confirmation, never sticky across requests.
      rotatePcsdPin = false;
      authenticatedHost = authRes?.authenticated?.[0] || authBody.host;
    } catch (err) {
      if (destroyed) return;
      clearPassword();
      phase = 'form';
      if (markProxmoxManagedError(err)) {
        submitErrorCode = 'PROXMOX_MANAGED';
        submitError = '';
      } else {
        submitErrorCode = err?.code || 'pcs_host_auth_failed';
        submitError = err?.message || String(err);
      }
      return;
    }

    phase = 'running';
    try {
      const accepted = await api.haClusterAddNode(joinBody);
      if (destroyed) return;
      const id = accepted?.job_id || accepted?.id || '';
      jobId = id;
      job = accepted;
      if (id) {
        schedulePoll();
      } else {
        // A 2xx without a job means nothing was accepted: never claim success.
        submitErrorCode = 'node_add_failed';
        phase = 'error';
      }
    } catch (err) {
      if (destroyed) return;
      clearPassword();
      if (markProxmoxManagedError(err)) {
        submitErrorCode = 'PROXMOX_MANAGED';
        submitError = '';
      } else {
        submitErrorCode = err?.code || 'node_add_failed';
        submitError = err?.message || String(err);
      }
      phase = 'error';
    }
  }

  function resetForm() {
    clearPoll();
    clearPassword();
    rotatePcsdPin = false;
    phase = 'form';
    showErrors = false;
    submitError = '';
    submitErrorCode = '';
    authenticatedHost = '';
    jobId = '';
    job = null;
    jobLogText = '';
    pollErrors = 0;
    pollStopped = false;
    // Key is intentionally kept: a retry for the same host must replay the job.
  }

  async function copy(text) {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(t('nodes.cw.copied'));
    } catch {
      toast.error(t('nodes.cw.copyFailed'));
    }
  }

  onDestroy(() => {
    destroyed = true;
    clearPoll();
    clearPassword();
  });
</script>

<div class="space-y-3 pt-1" data-testid="cluster-node-join">
  <p class="text-xs text-muted-foreground">{t('nodes.cw.join.hint')}</p>

  {#if phase === 'form' || phase === 'authenticating'}
    <form class="space-y-3" onsubmit={startJoin} data-testid="join-form" novalidate>
      <div class="grid gap-3 sm:grid-cols-2">
        <div class="space-y-1">
          <label class="text-xs font-medium text-foreground" for="cnj-host">
            {t('nodes.cw.join.host')}
          </label>
          <Input
            id="cnj-host"
            name="host"
            bind:value={host}
            placeholder={t('nodes.cw.join.hostPlaceholder')}
            autocomplete="off"
            disabled={disabled || busy || clusterModule.proxmoxManaged}
            aria-invalid={showErrors && !!validation.errors.host}
            aria-describedby="cnj-host-hint"
          />
          <p
            id="cnj-host-hint"
            class="text-[11px] {showErrors && validation.errors.host
              ? 'text-destructive'
              : 'text-muted-foreground'}"
          >
            {showErrors && validation.errors.host
              ? t(`nodes.cw.join.fieldErrors.${validation.errors.host}`)
              : t('nodes.cw.join.hostHint')}
          </p>
        </div>

        <div class="space-y-1">
          <label class="text-xs font-medium text-foreground" for="cnj-address">
            {t('nodes.cw.join.address')}
          </label>
          <Input
            id="cnj-address"
            name="address"
            bind:value={address}
            placeholder={t('nodes.cw.join.addressPlaceholder')}
            autocomplete="off"
            disabled={disabled || busy || clusterModule.proxmoxManaged}
            aria-invalid={showErrors && !!validation.errors.address}
            aria-describedby="cnj-address-hint"
          />
          <p
            id="cnj-address-hint"
            class="text-[11px] {showErrors && validation.errors.address
              ? 'text-destructive'
              : 'text-muted-foreground'}"
          >
            {showErrors && validation.errors.address
              ? t(`nodes.cw.join.fieldErrors.${validation.errors.address}`)
              : t('nodes.cw.join.addressHint')}
          </p>
        </div>

        <div class="space-y-1">
          <label class="text-xs font-medium text-foreground" for="cnj-username">
            {t('nodes.cw.join.username')}
          </label>
          <Input
            id="cnj-username"
            name="username"
            bind:value={username}
            autocomplete="off"
            disabled={disabled || busy || clusterModule.proxmoxManaged}
            aria-invalid={showErrors && !!validation.errors.username}
            aria-describedby="cnj-username-hint"
          />
          <p
            id="cnj-username-hint"
            class="text-[11px] {showErrors && validation.errors.username
              ? 'text-destructive'
              : 'text-muted-foreground'}"
          >
            {showErrors && validation.errors.username
              ? t(`nodes.cw.join.fieldErrors.${validation.errors.username}`)
              : t('nodes.cw.join.usernameHint')}
          </p>
        </div>

        <div class="space-y-1">
          <label class="text-xs font-medium text-foreground" for="cnj-password">
            {t('nodes.cw.join.password')}
          </label>
          <Input
            id="cnj-password"
            name="password"
            type="password"
            bind:value={password}
            placeholder={t('nodes.cw.join.passwordPlaceholder')}
            autocomplete="new-password"
            disabled={disabled || busy || clusterModule.proxmoxManaged}
            aria-invalid={showErrors && !!validation.errors.password}
            aria-describedby="cnj-password-hint"
          />
          <p
            id="cnj-password-hint"
            class="text-[11px] {showErrors && validation.errors.password
              ? 'text-destructive'
              : 'text-muted-foreground'}"
          >
            {showErrors && validation.errors.password
              ? t(`nodes.cw.join.fieldErrors.${validation.errors.password}`)
              : t('nodes.cw.join.passwordHint')}
          </p>
        </div>

        <div class="space-y-1 sm:col-span-2">
          <label class="text-xs font-medium text-foreground" for="cnj-pcsd-fp">
            {t('nodes.cw.join.pcsdFingerprint')}
          </label>
          <Input
            id="cnj-pcsd-fp"
            name="pcsd_fingerprint"
            bind:value={pcsdFingerprint}
            placeholder={t('nodes.cw.join.pcsdFingerprintPlaceholder')}
            autocomplete="off"
            spellcheck="false"
            class="font-mono text-xs"
            disabled={disabled || busy || clusterModule.proxmoxManaged}
            aria-invalid={showErrors && !!validation.errors.pcsdFingerprint}
            aria-describedby="cnj-pcsd-fp-hint"
          />
          <p
            id="cnj-pcsd-fp-hint"
            class="text-[11px] {showErrors && validation.errors.pcsdFingerprint
              ? 'text-destructive'
              : 'text-muted-foreground'}"
          >
            {showErrors && validation.errors.pcsdFingerprint
              ? t(`nodes.cw.join.fieldErrors.${validation.errors.pcsdFingerprint}`)
              : t('nodes.cw.join.pcsdFingerprintHint')}
          </p>
          <code class="block rounded bg-muted px-2 py-1 text-[11px] break-all"
            >openssl x509 -in /var/lib/pcsd/pcsd.crt -noout -fingerprint -sha256</code
          >
          <label class="flex items-start gap-2 pt-1 text-xs">
            <input
              id="cnj-rotate-pin"
              type="checkbox"
              bind:checked={rotatePcsdPin}
              class="mt-0.5 h-4 w-4 rounded border-border"
              disabled={disabled || busy || clusterModule.proxmoxManaged}
            />
            <span>
              <span class="block font-medium">{t('nodes.cw.join.rotatePcsdPin')}</span>
              <span class="block text-muted-foreground">{t('nodes.cw.join.rotatePcsdPinHint')}</span
              >
            </span>
          </label>
        </div>
      </div>

      {#if existingNodes.length}
        <p class="text-[11px] text-muted-foreground">
          {t('nodes.cw.join.currentMembers', { nodes: existingNodes.join(', ') })}
        </p>
      {/if}

      {#if submitError || submitErrorCode}
        <div data-testid="join-auth-error">
          <Alert variant="error">
            <p class="font-medium">{errorText(submitErrorCode, submitError)}</p>
            {#if submitError && errorText(submitErrorCode, submitError) !== submitError}
              <p class="mt-1 text-xs break-words opacity-90">{submitError}</p>
            {/if}
          </Alert>
        </div>
      {/if}

      <div class="flex flex-wrap gap-2">
        <Button
          type="submit"
          size="sm"
          class="min-h-11"
          disabled={disabled || busy || clusterModule.proxmoxManaged}
        >
          {#if phase === 'authenticating'}<Spinner size="sm" />{/if}
          {phase === 'authenticating'
            ? t('nodes.cw.join.authenticating')
            : t('nodes.cw.join.submit')}
        </Button>
      </div>
    </form>
  {:else}
    <div class="space-y-3" aria-live="polite" data-testid="join-progress">
      <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
        <div class="flex flex-wrap items-center gap-2">
          <span class="font-medium">{host}</span>
          {#if authenticatedHost}
            <Badge variant="success">{t('nodes.cw.join.authenticatedBadge')}</Badge>
          {/if}
          {#if jobId}
            <code class="rounded bg-muted px-1.5 py-0.5 text-[11px]">{jobId}</code>
          {/if}
        </div>
        <span class="text-muted-foreground">{progressPct}%</span>
      </div>

      <div
        class="h-2 w-full overflow-hidden rounded-full bg-muted"
        role="progressbar"
        aria-label={t('nodes.cw.join.progressLabel')}
        aria-valuemin="0"
        aria-valuemax="100"
        aria-valuenow={progressPct}
      >
        <div
          class="h-full transition-transform duration-200 {phase === 'error'
            ? 'bg-destructive'
            : phase === 'done'
              ? 'bg-success'
              : 'bg-primary'}"
          style="width: {progressPct}%"
        ></div>
      </div>

      {#if phase === 'running'}
        <p class="flex items-center gap-2 text-xs text-muted-foreground" role="status">
          <Spinner size="sm" />
          {job?.message || t('nodes.cw.join.joining', { host })}
        </p>
      {/if}

      {#if steps.length}
        <div class="space-y-1">
          <h4 class="text-xs font-semibold text-foreground">{t('nodes.cw.join.stepsTitle')}</h4>
          <ol class="space-y-1 text-xs" data-testid="join-steps">
            {#each steps as s (s.id)}
              <li class="flex flex-wrap items-baseline gap-2">
                <span aria-hidden="true">
                  {s.state === 'done'
                    ? '✓'
                    : s.state === 'failed'
                      ? '✗'
                      : s.state === 'running'
                        ? '…'
                        : s.state === 'skipped'
                          ? '–'
                          : '○'}
                </span>
                <span class="font-medium">{stepLabel(s.id)}</span>
                <span class="sr-only">{stepStateText(s.state)}</span>
                <Badge
                  variant={s.state === 'done'
                    ? 'success'
                    : s.state === 'failed'
                      ? 'destructive'
                      : s.state === 'running'
                        ? 'info'
                        : 'secondary'}>{stepStateText(s.state)}</Badge
                >
                {#if s.detail}
                  <span class="text-muted-foreground break-words">{s.detail}</span>
                {/if}
              </li>
            {/each}
          </ol>
        </div>
      {/if}

      {#if pollStopped}
        <Alert variant="error">
          <p>{t('nodes.cw.join.pollStopped')}</p>
          <Button size="sm" variant="outline" class="mt-2 min-h-11" onclick={retryPoll}>
            {t('nodes.cw.join.retryPoll')}
          </Button>
        </Alert>
      {/if}

      {#if phase === 'error'}
        <div data-testid="join-error">
          <Alert variant="error" title={t('nodes.cw.join.failedTitle')}>
            {#if job?.result?.failed_step}
              <p>{t('nodes.cw.join.failedStep', { step: stepLabel(job.result.failed_step) })}</p>
            {/if}
            <p class="mt-1 font-medium">
              {errorText(effectiveErrorCode, effectiveErrorDetail)}
            </p>
            {#if effectiveErrorDetail && errorText(effectiveErrorCode, effectiveErrorDetail) !== effectiveErrorDetail}
              <p class="mt-1 text-xs break-words opacity-90">{effectiveErrorDetail}</p>
            {/if}
          </Alert>
        </div>

        {#if remainingCommands.length}
          <div class="space-y-1">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <h4 class="text-xs font-semibold">{t('nodes.cw.join.remainingTitle')}</h4>
              <Button
                size="sm"
                variant="outline"
                class="min-h-11"
                aria-label={t('nodes.cw.join.copyRemaining')}
                onclick={() => copy(remainingCommands.join('\n'))}
              >
                {t('nodes.cw.copy')}
              </Button>
            </div>
            <pre
              class="overflow-x-auto rounded bg-muted p-2 text-[11px] leading-relaxed"
              data-testid="join-commands-remaining">{remainingCommands.join('\n')}</pre>
          </div>
        {/if}
      {/if}

      {#if phase === 'done'}
        <div data-testid="join-success">
          <Alert variant="success">
            <p>
              {job?.result?.idempotent
                ? t('nodes.cw.join.doneIdempotent', { host })
                : t('nodes.cw.join.doneBody', { host })}
            </p>
            {#if job?.result?.backup_path}
              <p class="mt-1 text-xs">
                {t('nodes.cw.join.backupPath', { path: job.result.backup_path })}
              </p>
            {/if}
          </Alert>
        </div>
      {/if}

      {#if displayLog}
        <details
          class="rounded border border-border p-2"
          open={phase === 'running' || phase === 'error'}
          data-testid="join-log"
        >
          <summary class="cursor-pointer text-xs font-medium">{t('nodes.cw.join.log')}</summary>
          <pre
            class="mt-2 max-h-56 overflow-auto text-[11px] whitespace-pre-wrap">{displayLog}</pre>
        </details>
      {/if}

      {#if phase === 'done' || phase === 'error'}
        <div class="flex flex-wrap gap-2">
          {#if phase === 'done' && onCheckReadiness}
            <Button size="sm" class="min-h-11" onclick={() => onCheckReadiness()}>
              {t('nodes.cw.checkReadiness')}
            </Button>
          {/if}
          <Button size="sm" variant="outline" class="min-h-11" onclick={resetForm}>
            {phase === 'done' ? t('nodes.cw.join.addAnother') : t('nodes.cw.join.retry')}
          </Button>
        </div>
      {/if}
    </div>
  {/if}
</div>
