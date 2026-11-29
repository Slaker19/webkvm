<script>
  /**
   * ClusterNodeRemove — graceful single-node removal workflow for an existing
   * Pacemaker/Corosync cluster (HA Phase 3a).
   *
   * Sequence:
   *  1. Operator selects target node and types the exact node name to confirm.
   *  2. DELETE /api/modules/ha/cluster/nodes/{name} starts an async removal job
   *     (HTTP 202) after enforcing server-derived allowed_actions (remove_node).
   *  3. Polls GET /api/jobs/{id} + GET /api/jobs/{id}/log to render preflights,
   *     backup/evacuate/remove progress, and final state + rejoin guidance.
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
    validateRemoveForm,
    buildNodeRemoveBody,
    generateRemoveIdempotencyKey,
    deriveRemoveSteps,
  } from '$lib/utils/clusterRemove.js';

  const MAX_POLL_ERRORS = 5;

  let {
    existingNodes = [],
    pollMs = 1000,
    disabled = false,
    onRemoved = null,
    onCheckReadiness = null,
  } = $props();

  let selectedNode = $state('');
  let typedConfirm = $state('');
  let showErrors = $state(false);

  // 'form' | 'running' | 'done' | 'error'
  let phase = $state('form');
  let targetHost = $state('');
  let submitError = $state('');
  let submitErrorCode = $state('');
  let jobId = $state('');
  let job = $state(null);
  let jobLogText = $state('');
  let pollErrors = $state(0);
  let pollStopped = $state(false);
  let idempotencyKey = ''; // not rendered: plain state, no reactive churn
  let idempotencyNode = ''; // not rendered: plain state, no reactive churn

  let pollTimer = null;
  let polling = false;
  let destroyed = false;

  const effectiveNode = $derived(
    existingNodes.includes(selectedNode)
      ? selectedNode
      : existingNodes.length === 1
        ? existingNodes[0]
        : ''
  );
  const validation = $derived(validateRemoveForm({ node: effectiveNode, confirm: typedConfirm }));
  const busy = $derived(phase === 'running');
  const steps = $derived(deriveRemoveSteps(job));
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
  const rejoinGuidance = $derived(
    Array.isArray(job?.result?.rejoin_guidance) ? job.result.rejoin_guidance : []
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
    if (code) {
      const key = `nodes.cw.removeNode.errors.${code}`;
      const translated = t(key);
      if (translated !== key) return translated;
    }
    return fallbackMsg || t('nodes.cw.removeNode.errors.unknown');
  }

  function stepLabel(id) {
    const key = `nodes.cw.removeNode.stepIds.${id}`;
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
      /* optional enrichment */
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
        typedConfirm = '';
        phase = 'done';
        onRemoved?.(current);
      } else if (current?.status === 'error') {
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

  async function startRemove(e) {
    e?.preventDefault?.();
    showErrors = true;
    if (disabled || !validation.valid || busy || clusterModule.proxmoxManaged) return;

    const node = effectiveNode;
    targetHost = node;
    submitError = '';
    submitErrorCode = '';
    jobId = '';
    job = null;
    jobLogText = '';
    pollErrors = 0;
    pollStopped = false;

    // Reuse the key across retries so a lost response replays the same job.
    if (idempotencyNode !== node) {
      idempotencyKey = generateRemoveIdempotencyKey(node);
      idempotencyNode = node;
    }
    const body = buildNodeRemoveBody({ confirm: typedConfirm, idempotencyKey });

    phase = 'running';
    try {
      const accepted = await api.haClusterRemoveNode(node, body);
      if (destroyed) return;
      const id = accepted?.job_id || accepted?.id || '';
      jobId = id;
      job = accepted;
      if (id) {
        schedulePoll();
      } else {
        // A 2xx without a job means nothing was accepted: never claim success.
        typedConfirm = '';
        submitErrorCode = 'node_remove_failed';
        phase = 'error';
      }
    } catch (err) {
      if (destroyed) return;
      if (markProxmoxManagedError(err)) {
        submitErrorCode = 'PROXMOX_MANAGED';
        submitError = '';
      } else {
        submitErrorCode = err?.code || 'node_remove_failed';
        submitError = err?.message || String(err);
      }
      phase = 'error';
    }
  }

  function resetForm() {
    clearPoll();
    phase = 'form';
    typedConfirm = '';
    showErrors = false;
    submitError = '';
    submitErrorCode = '';
    jobId = '';
    job = null;
    jobLogText = '';
    pollErrors = 0;
    pollStopped = false;
    // Key is intentionally kept: a retry for the same node must replay the job.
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
  });
</script>

<div
  class="space-y-3 rounded border border-border bg-card/50 p-3"
  data-testid="cluster-node-remove"
>
  <div class="space-y-1">
    <h4 class="text-xs font-semibold text-foreground">{t('nodes.cw.removeNode.title')}</h4>
    <p class="text-xs text-muted-foreground">{t('nodes.cw.removeNode.hint')}</p>
  </div>

  {#if disabled}
    <div data-testid="remove-disabled-notice">
      <Alert variant="warning">
        {t('nodes.clusterLifecycle.actionNotAllowed')}
      </Alert>
    </div>
  {/if}

  {#if phase === 'form'}
    <form class="space-y-3" onsubmit={startRemove} data-testid="remove-form" novalidate>
      <div class="grid gap-3 sm:grid-cols-2">
        <div class="space-y-1">
          <label class="text-xs font-medium text-foreground" for="cnr-node">
            {t('nodes.cw.removeNode.nodeLabel')}
          </label>
          <select
            id="cnr-node"
            class="h-9 w-full rounded-lg border border-input bg-background px-2 text-sm"
            value={effectiveNode}
            onchange={(e) => {
              selectedNode = e.currentTarget.value;
              typedConfirm = '';
            }}
            disabled={disabled ||
              busy ||
              clusterModule.proxmoxManaged ||
              existingNodes.length === 0}
          >
            {#if existingNodes.length !== 1}
              <option value="">{t('nodes.cw.removeNode.chooseNode')}</option>
            {/if}
            {#each existingNodes as n (n)}
              <option value={n}>{n}</option>
            {/each}
          </select>
        </div>

        <div class="space-y-1">
          <label class="text-xs font-medium text-foreground" for="cnr-confirm">
            {t('nodes.cw.removeNode.confirmLabel', {
              node: effectiveNode || '<node>',
            })}
          </label>
          <Input
            id="cnr-confirm"
            name="confirm"
            bind:value={typedConfirm}
            placeholder={effectiveNode || t('nodes.cw.removeNode.confirmPlaceholder')}
            autocomplete="off"
            disabled={disabled || busy || clusterModule.proxmoxManaged || !effectiveNode}
            aria-invalid={showErrors && !!validation.errors.confirm}
            aria-describedby="cnr-confirm-hint"
          />
          <p
            id="cnr-confirm-hint"
            class="text-[11px] {showErrors && validation.errors.confirm
              ? 'text-destructive'
              : 'text-muted-foreground'}"
          >
            {showErrors && validation.errors.confirm
              ? t('nodes.cw.removeNode.confirmMismatch')
              : t('nodes.cw.removeNode.confirmHint')}
          </p>
        </div>
      </div>

      <div class="flex flex-wrap gap-2">
        <Button
          type="submit"
          size="sm"
          variant="destructive"
          class="min-h-11"
          data-testid="cnr-submit"
          disabled={disabled || busy || clusterModule.proxmoxManaged || !validation.valid}
        >
          {t('nodes.cw.removeNode.submit')}
        </Button>
      </div>
    </form>
  {:else}
    <div class="space-y-3" aria-live="polite" data-testid="remove-progress">
      <div class="flex flex-wrap items-center justify-between gap-2 text-xs">
        <div class="flex flex-wrap items-center gap-2">
          <span class="font-medium">{targetHost || effectiveNode}</span>
          {#if jobId}
            <code class="rounded bg-muted px-1.5 py-0.5 text-[11px]">{jobId}</code>
          {/if}
        </div>
        <span class="text-muted-foreground">{progressPct}%</span>
      </div>

      <div
        class="h-2 w-full overflow-hidden rounded-full bg-muted"
        role="progressbar"
        aria-label={t('nodes.cw.removeNode.progressLabel')}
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
          {job?.message || t('nodes.cw.removeNode.removing', { host: targetHost })}
        </p>
      {/if}

      {#if steps.length}
        <div class="space-y-1">
          <h4 class="text-xs font-semibold text-foreground">
            {t('nodes.cw.removeNode.stepsTitle')}
          </h4>
          <ol class="space-y-1 text-xs" data-testid="remove-steps">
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
          <p>{t('nodes.cw.removeNode.pollStopped')}</p>
          <Button size="sm" variant="outline" class="mt-2 min-h-11" onclick={retryPoll}>
            {t('nodes.cw.removeNode.retryPoll')}
          </Button>
        </Alert>
      {/if}

      {#if phase === 'error'}
        <div data-testid="remove-error">
          <Alert variant="error" title={t('nodes.cw.removeNode.failedTitle')}>
            {#if job?.result?.failed_step}
              <p>
                {t('nodes.cw.removeNode.failedStep', {
                  step: stepLabel(job.result.failed_step),
                })}
              </p>
            {/if}
            <p class="mt-1 font-medium">
              {errorText(effectiveErrorCode, effectiveErrorDetail)}
            </p>
            {#if effectiveErrorDetail && errorText(effectiveErrorCode, effectiveErrorDetail) !== effectiveErrorDetail}
              <p class="mt-1 text-xs break-words opacity-90">{effectiveErrorDetail}</p>
            {/if}
            {#if job?.result?.backup_path}
              <p class="mt-1 text-xs">
                {t('nodes.cw.removeNode.backupPath', { path: job.result.backup_path })}
              </p>
            {/if}
            <p class="mt-1 text-xs opacity-90">{t('nodes.cw.removeNode.noRollbackHint')}</p>
          </Alert>
        </div>

        {#if remainingCommands.length}
          <div class="space-y-1">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <h4 class="text-xs font-semibold">{t('nodes.cw.removeNode.remainingTitle')}</h4>
              <Button
                size="sm"
                variant="outline"
                class="min-h-11"
                aria-label={t('nodes.cw.removeNode.copyRemaining')}
                onclick={() => copy(remainingCommands.join('\n'))}
              >
                {t('nodes.cw.copy')}
              </Button>
            </div>
            <pre
              class="overflow-x-auto rounded bg-muted p-2 text-[11px] leading-relaxed"
              data-testid="remove-commands-remaining">{remainingCommands.join('\n')}</pre>
          </div>
        {/if}
      {/if}

      {#if phase === 'done'}
        <div class="space-y-2" data-testid="remove-success">
          <Alert variant="success">
            <p>
              {job?.result?.idempotent
                ? t('nodes.cw.removeNode.doneIdempotent', { host: targetHost })
                : t('nodes.cw.removeNode.doneBody', { host: targetHost })}
            </p>
            {#if job?.result?.nodes_online != null && job?.result?.nodes_configured != null}
              <p class="mt-1 text-xs">
                {t('nodes.cw.removeNode.finalQuorum', {
                  online: job.result.nodes_online,
                  configured: job.result.nodes_configured,
                })}
              </p>
            {/if}
            {#if job?.result?.backup_path}
              <p class="mt-1 text-xs">
                {t('nodes.cw.removeNode.backupPath', { path: job.result.backup_path })}
              </p>
            {/if}
          </Alert>

          <div
            class="space-y-1 rounded border border-border bg-muted/40 p-2 text-xs"
            data-testid="remove-rejoin-guidance"
          >
            <p class="font-medium">{t('nodes.cw.removeNode.rejoinTitle')}</p>
            <p class="text-muted-foreground">{t('nodes.cw.removeNode.rejoinBody')}</p>
            {#if rejoinGuidance.length}
              <pre
                class="overflow-x-auto rounded bg-muted p-2 text-[11px] leading-relaxed">{rejoinGuidance.join(
                  '\n'
                )}</pre>
            {/if}
          </div>
        </div>
      {/if}

      {#if displayLog}
        <details
          class="rounded border border-border p-2"
          open={phase === 'running' || phase === 'error'}
          data-testid="remove-log"
        >
          <summary class="cursor-pointer text-xs font-medium"
            >{t('nodes.cw.removeNode.log')}</summary
          >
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
            {phase === 'done' ? t('nodes.cw.removeNode.doneReset') : t('nodes.cw.removeNode.retry')}
          </Button>
        </div>
      {/if}
    </div>
  {/if}
</div>
