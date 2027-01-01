<script>
  /**
   * SettingsTab — renders a section's fields with a clean
   * Proxmox-style two-column layout.
   *
   * The parent (Settings.svelte) hands us the field list and the
   * combined `values ∪ editing` map; we render each field with a
   * type-aware editor. Under each input we show:
   *   - the i18n "live" / "restart required" badge,
   *   - a "modified" marker when the field has an unsaved edit,
   *   - and, when the value differs from its stock default, a
   *     one-click "reset to default" affordance.
   * Server-side validation failures arrive as `errors` (keyed by
   * field key) and are rendered inline in red.
   */
  import { Input } from '$lib/components/ui/input';
  import { Card } from '$lib/components/ui/card';
  import Switch from '$lib/components/Switch.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import { getLocale, t } from '$lib/i18n.svelte.js';

  let { fields, values, editing, errors = {}, onChange } = $props();
  const locale = $derived(getLocale());

  function currentValue(f) {
    // A pending edit wins even when it is empty (the operator cleared it).
    if (editing[f.key] !== undefined) return editing[f.key];
    // A stored empty/null value means "unset", not "blank": show the
    // effective default (24h, 0, 30) instead of an input with no value.
    const v = values[f.key];
    if (v !== undefined && v !== null && v !== '') return v;
    return f.default;
  }

  function stringValue(f) {
    const v = currentValue(f);
    if (v == null) return '';
    if (f.type === 'list') return Array.isArray(v) ? v.join(', ') : '';
    return String(v);
  }

  // Loose equality that treats lists structurally and numeric strings
  // like their number (the int editor round-trips through a string).
  function sameValue(a, b) {
    if (Array.isArray(a) || Array.isArray(b)) {
      return JSON.stringify(a ?? []) === JSON.stringify(b ?? []);
    }
    if (a == null && b == null) return true;
    return a === b || String(a) === String(b);
  }

  function isPending(f) {
    return editing[f.key] !== undefined;
  }

  function isModified(f) {
    return !sameValue(currentValue(f), f.default);
  }

  function resetField(f) {
    onChange(f.key, f.default);
  }

  function handleChange(f, raw) {
    switch (f.type) {
      case 'bool':
        onChange(f.key, raw === true || raw === 'true' || raw === 'on');
        return;
      case 'int':
        onChange(f.key, Number.isFinite(+raw) ? Math.trunc(+raw) : raw);
        return;
      case 'list':
        onChange(
          f.key,
          raw
            .split(',')
            .map((s) => s.trim())
            .filter(Boolean)
        );
        return;
      default:
        onChange(f.key, raw);
    }
  }
</script>

<Card
  class="gap-0 py-0 rounded-2xl border border-border/80 bg-card shadow-2xs divide-y divide-border/60 max-w-4xl overflow-hidden"
>
  {#each fields as f (f.key)}
    {@const label = f[`label_${locale}`] || f.label}
    {@const description = f[`description_${locale}`] || f.description}
    <div
      class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_minmax(14rem,22rem)] gap-3 md:gap-6 px-5 py-4 items-start hover:bg-muted/20 transition-colors {errors[
        f.key
      ]
        ? 'bg-destructive/5'
        : ''}"
    >
      <div class="min-w-0 space-y-1">
        <div class="flex items-center gap-2">
          <label for={f.key} class="text-sm font-medium text-foreground">{label}</label>
          {#if isModified(f)}
            <button
              type="button"
              title={t('settings.resetToDefault')}
              aria-label={t('settings.resetToDefault')}
              onclick={() => resetField(f)}
              class="text-muted-foreground hover:text-accent transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/50 rounded p-0.5"
            >
              <Icon name="resetDefault" size={13} />
            </button>
          {/if}
        </div>
        {#if description}
          <p class="text-xs text-muted-foreground leading-relaxed" title={description}>
            {description}
          </p>
        {/if}
      </div>
      <div class="flex flex-col gap-1.5">
        {#if f.type === 'bool'}
          <Switch
            id={f.key}
            checked={!!currentValue(f)}
            onchange={(next) => handleChange(f, next)}
            label={currentValue(f) ? t('common.enabled') : t('common.disabled')}
          />
        {:else if f.type === 'enum'}
          <select
            id={f.key}
            value={currentValue(f)}
            onchange={(e) => handleChange(f, e.currentTarget.value)}
            class="h-9 rounded-lg border border-border bg-background px-2 text-sm"
          >
            {#each f.enum || [] as opt (opt)}
              <option value={opt}>{opt}</option>
            {/each}
          </select>
        {:else if f.type === 'int'}
          <Input
            id={f.key}
            type="number"
            value={stringValue(f)}
            placeholder={f.placeholder}
            min={f.min ?? undefined}
            max={f.max ?? undefined}
            oninput={(e) => handleChange(f, e.currentTarget.value)}
          />
        {:else if f.type === 'duration'}
          <Input
            id={f.key}
            type="text"
            value={stringValue(f)}
            placeholder="5m, 1h30m"
            oninput={(e) => handleChange(f, e.currentTarget.value)}
            class="font-mono"
          />
        {:else if f.type === 'list'}
          <Input
            id={f.key}
            type="text"
            value={stringValue(f)}
            placeholder={t('uiText.listPlaceholder')}
            oninput={(e) => handleChange(f, e.currentTarget.value)}
          />
        {:else}
          <Input
            id={f.key}
            type="text"
            value={stringValue(f)}
            placeholder={f.placeholder}
            oninput={(e) => handleChange(f, e.currentTarget.value)}
          />
        {/if}
        <div class="flex items-center gap-2 text-[11px] text-muted-foreground">
          {#if f.hot_reload}
            <span class="text-success">{t('settings.badgeLive')}</span>
          {:else}
            <span class="text-warning">{t('settings.badgeRestart')}</span>
          {/if}
          {#if isPending(f)}
            <span class="text-accent">• {t('settings.modified')}</span>
          {/if}
        </div>
        {#if errors[f.key]}
          <p class="text-[11px] text-destructive">{errors[f.key]}</p>
        {/if}
      </div>
    </div>
  {/each}
</Card>
