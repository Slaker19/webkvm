<script>
  import { t } from '$lib/i18n.svelte.js';
  import BlockCard from '$lib/components/BlockCard.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import Switch from '$lib/components/Switch.svelte';
  import CronPicker from '$lib/components/CronPicker.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { expiryState, localInputToUnix, unixToLocalInput } from '$lib/utils/expiry.js';
  import RemoteUnsupportedNotice from '$lib/components/RemoteUnsupportedNotice.svelte';

  let {
    schedStart = $bindable(''),
    schedStop = $bindable(''),
    schedSnap = $bindable(''),
    schedSnapMax = $bindable(3),
    schedSaving = $bindable(false),
    saveSchedule,
    // unsupported: the VM lives on another node; its power/snapshot
    // schedule runs in that node's own WebKVM (GET/PUT /schedule are 501).
    unsupported = false,
    node = null,
    nodeName = '',
    // expiresAt: unix seconds, 0 = never. saveExpiry(seconds) persists it.
    expiresAt = 0,
    expirySaving = false,
    expiryLocked = false,
    saveExpiry = () => {},
  } = $props();

  let expiryInput = $derived(unixToLocalInput(expiresAt));
  const expirySeconds = $derived(localInputToUnix(expiryInput));
  const expired = $derived(expiryState(expiresAt) === 'expired');
  const nowInput = unixToLocalInput(Math.floor(Date.now() / 1000));
</script>

<BlockCard bid="schedule" title={t('vmDetail.scheduleTitle')} anchor="schedule">
  {#if unsupported}
    <RemoteUnsupportedNotice {node} {nodeName} />
  {:else}
    <div class="space-y-4 mb-4">
      <!-- Encendido Programado -->
      <div class="p-4 rounded-xl border border-border bg-card/40 space-y-3">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <Icon name="play" size={14} class="text-success" />
            <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
              {t('vmDetail.scheduleStart')}
            </span>
          </div>
          <Switch
            size="sm"
            checked={schedStart !== ''}
            onchange={(v) => (schedStart = v ? '0 8 * * 1-5' : '')}
          />
        </div>
        {#if !schedStart}
          <p class="text-xs text-muted-foreground py-1">
            {t('vmDetail.noActiveSchedule')}
          </p>
        {:else}
          <CronPicker bind:expression={schedStart} />
        {/if}
      </div>

      <!-- Apagado Programado -->
      <div class="p-4 rounded-xl border border-border bg-card/40 space-y-3">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <Icon name="power" size={14} class="text-destructive" />
            <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
              {t('vmDetail.scheduleStop')}
            </span>
          </div>
          <Switch
            size="sm"
            checked={schedStop !== ''}
            onchange={(v) => (schedStop = v ? '0 20 * * 1-5' : '')}
          />
        </div>
        {#if !schedStop}
          <p class="text-xs text-muted-foreground py-1">
            {t('vmDetail.noActiveSchedule')}
          </p>
        {:else}
          <CronPicker bind:expression={schedStop} />
        {/if}
      </div>

      <!-- Instantáneas Automáticas -->
      <div class="p-4 rounded-xl border border-border bg-card/40 space-y-3">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <Icon name="camera" size={14} class="text-accent" />
            <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
              {t('vmDetail.snapScheduleTitle')}
            </span>
          </div>
          <Switch
            size="sm"
            checked={schedSnap !== ''}
            onchange={(v) => (schedSnap = v ? '0 2 * * *' : '')}
          />
        </div>
        {#if !schedSnap}
          <p class="text-xs text-muted-foreground py-1">
            {t('vmDetail.noSnapshotsScheduled')}
          </p>
        {:else}
          <CronPicker bind:expression={schedSnap} />
          <div class="pt-3 border-t border-border/50 space-y-2">
            <label for="sched-snap-max-tab" class="text-xs text-muted-foreground block">
              {t('vmDetail.snapMaxKeep')}
            </label>
            <div class="flex flex-wrap items-center gap-2">
              <select
                value={schedSnapMax}
                onchange={(e) => (schedSnapMax = Number(e.target.value) || 3)}
                class="input !h-8 text-xs w-auto"
              >
                <option value={1}>1</option>
                <option value={3}>3</option>
                <option value={5}>5</option>
                <option value={7}>7</option>
                <option value={14}>14</option>
                <option value={30}>30</option>
              </select>
              <span class="text-xs text-muted-foreground">·</span>
              <Input
                id="sched-snap-max-tab"
                type="number"
                min="1"
                max="999"
                bind:value={schedSnapMax}
                placeholder={t('vmDetail.retentionCustom')}
                class="!h-8 w-24 tnum text-xs"
              />
              <span class="text-xs text-muted-foreground">
                {t('vmDetail.retentionCount', { n: schedSnapMax })}
              </span>
            </div>
          </div>
        {/if}
      </div>
    </div>

    <p class="text-xs text-muted-foreground mb-3">{t('vmDetail.scheduleHint')}</p>
    <Button size="sm" onclick={saveSchedule} disabled={schedSaving}>
      {#if schedSaving}<Spinner size="xs" color="text-white" />{:else}{t('common.save')}{/if}
    </Button>

    <div class="mt-6 pt-4 border-t border-border space-y-2" data-testid="vm-expiry">
      <label
        for="vm-expiry-input"
        class="flex items-center gap-2 text-xs font-semibold text-foreground"
      >
        <Icon
          name="calendarClock"
          size={14}
          class={expired ? 'text-destructive' : 'text-warning'}
        />
        {t('vmDetail.expiryTitle')}
      </label>
      <p class="text-xs text-muted-foreground">
        {expiryLocked ? t('apiErrors.expiryHaManaged') : t('vmDetail.expiryHint')}
      </p>
      <div class="flex flex-wrap items-center gap-2">
        <Input
          id="vm-expiry-input"
          type="datetime-local"
          min={nowInput}
          bind:value={expiryInput}
          disabled={expirySaving || expiryLocked}
          class="!h-8 w-auto tnum text-xs"
        />
        <Button
          size="sm"
          onclick={() => saveExpiry(expirySeconds)}
          disabled={expirySaving || expiryLocked || !expirySeconds || expirySeconds === expiresAt}
        >
          {t('common.save')}
        </Button>
        {#if expiresAt > 0}
          <Button size="sm" variant="outline" onclick={() => saveExpiry(0)} disabled={expirySaving}>
            {t('vmDetail.expiryRemove')}
          </Button>
        {/if}
      </div>
      {#if expired}
        <p class="text-xs text-destructive" role="status">{t('vmDetail.expiryPassed')}</p>
      {/if}
    </div>
  {/if}
</BlockCard>
