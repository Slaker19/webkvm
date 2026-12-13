<script>
  import { onMount } from 'svelte';
  import PageHeader from '$lib/components/PageHeader.svelte';
  import Alert from '$lib/components/Alert.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import CardGridSkeleton from '$lib/components/CardGridSkeleton.svelte';
  import EmptyState from '$lib/components/EmptyState.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import StatCard from '$lib/components/StatCard.svelte';
  import SearchInput from '$lib/components/SearchInput.svelte';
  import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { refreshBranding } from '$lib/stores/branding.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import { Button } from '$lib/components/ui/button';
  import * as Dialog from '$lib/components/ui/dialog';
  import { t } from '../lib/i18n.svelte.js';

  let items = $state([]);
  let loading = $state(true);
  let error = $state('');
  let search = $state('');
  let activeFilter = $state('all'); // all | custom | system
  let uploading = $state(false);
  let uploadProgress = $state(0);
  let dragActive = $state(false);
  let fileInput;

  // Preview modal
  let previewItem = $state(null);

  // Assign modal
  let assignItem = $state(null);
  let assignUsage = $state('avatar');
  let assignVMID = $state('');
  let assignBusy = $state(false);
  let vms = $state([]);

  // Delete confirm
  let confirmDeleteItem = $state(null);
  let deleteForce = $state(false);
  let inUseItem = $state(null); // { item, usages } when a delete hit a 409

  async function load() {
    loading = true;
    error = '';
    try {
      const res = await api.listMedia();
      items = res.items || [];
    } catch (e) {
      error = e.message;
    } finally {
      loading = false;
    }
  }

  async function loadVMs() {
    try {
      const res = await api.listVMs();
      vms = res.vms || res || [];
    } catch {
      vms = [];
    }
  }

  onMount(() => {
    load();
    loadVMs();
  });

  const filtered = $derived.by(() => {
    const q = search.toLowerCase().trim();
    return items.filter((it) => {
      if (activeFilter === 'custom' && it.is_system) return false;
      if (activeFilter === 'system' && !it.is_system) return false;
      if (q && !it.name.toLowerCase().includes(q)) return false;
      return true;
    });
  });

  const customCount = $derived(items.filter((i) => !i.is_system).length);
  const systemCount = $derived(items.filter((i) => i.is_system).length);
  const totalSize = $derived(items.reduce((s, i) => s + (i.size || 0), 0));

  function fmtBytes(n) {
    if (!n) return '0 B';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) {
      n /= 1024;
      i++;
    }
    return `${n.toFixed(n >= 10 || i === 0 ? 0 : 1)} ${u[i]}`;
  }

  async function handleFiles(files) {
    if (!files || files.length === 0) return;
    uploading = true;
    uploadProgress = 0;
    let ok = 0;
    let failed = 0;
    for (const file of files) {
      try {
        await api.uploadMedia(file, (p) => (uploadProgress = p));
        ok++;
      } catch (e) {
        failed++;
        toast.error(`${file.name}: ${e.message}`);
      }
    }
    uploading = false;
    uploadProgress = 0;
    if (ok > 0) {
      toast.success(t('media.uploadSuccess', { count: ok }));
      await load();
    }
    if (failed > 0 && ok === 0) {
      // individual errors already surfaced
    }
  }

  function onDrop(e) {
    e.preventDefault();
    dragActive = false;
    if (e.dataTransfer?.files?.length) {
      handleFiles(e.dataTransfer.files);
    }
  }

  function onDragOver(e) {
    e.preventDefault();
    dragActive = true;
  }

  function onDragLeave() {
    dragActive = false;
  }

  function openAssign(item, usage) {
    assignItem = item;
    assignUsage = usage;
    assignVMID = vms[0]?.id || '';
  }

  async function applyUsage() {
    if (!assignItem) return;
    assignBusy = true;
    try {
      const payload = { media_id: assignItem.id, usage: assignUsage };
      if (assignUsage === 'vm_cover') payload.vm_id = assignVMID;
      const res = await api.applyMediaUsage(payload);
      // Reflect the change in the running UI: otherwise "applied" is
      // something the user has to take on faith until the next reload.
      if (assignUsage === 'avatar') auth.setAvatar(res.url);
      else if (assignUsage === 'logo' || assignUsage === 'favicon') await refreshBranding();
      const usageLabels = {
        avatar: t('media.usageAvatar'),
        logo: t('media.usageLogo'),
        favicon: t('media.usageFavicon'),
        vm_cover: t('media.usageVmCover'),
      };
      toast.success(t('media.usageApplied', { usage: usageLabels[assignUsage] || assignUsage }));
      assignItem = null;
    } catch (e) {
      toast.error(e.message);
    } finally {
      assignBusy = false;
    }
  }

  async function copyUrl(item) {
    const url = `${window.location.origin}${item.url}`;
    try {
      await navigator.clipboard.writeText(url);
      toast.success(t('media.urlCopied'));
    } catch {
      toast.error(t('media.clipboardUnavailable'));
    }
  }

  async function doDelete() {
    if (!confirmDeleteItem) return;
    const item = confirmDeleteItem;
    try {
      await api.deleteMedia(item.id, deleteForce);
      toast.success(t('media.deleted'));
      confirmDeleteItem = null;
      deleteForce = false;
      inUseItem = null;
      await load();
    } catch (e) {
      // 409 means the image is still referenced. Rather than failing with
      // an opaque message, show exactly what would break and let the user
      // decide; deleting anyway is a deliberate second step.
      if (e.status === 409 && e.data?.usages?.length) {
        confirmDeleteItem = null;
        inUseItem = { item, usages: e.data.usages };
        return;
      }
      toast.error(deleteErrorMessage(e, item));
      confirmDeleteItem = null;
      deleteForce = false;
    }
  }

  // The backend answers delete failures with fixed English/Spanish
  // strings; map the statuses we know to the UI language.
  function deleteErrorMessage(e, item) {
    if (e?.status === 404) return t('media.notFound');
    if (e?.status === 403 && item?.id?.startsWith('system:')) return t('media.systemDeleteDenied');
    return e?.message || t('common.error');
  }

  // Second step: the user has seen the usage list and still wants it gone.
  function confirmForcedDelete() {
    const pending = inUseItem;
    inUseItem = null;
    if (!pending) return;
    confirmDeleteItem = pending.item;
    deleteForce = true;
    doDelete();
  }

  function usageLabel(u) {
    if (u.kind === 'avatar') return t('media.inUseAvatar', { name: u.name || '' });
    if (u.kind === 'logo') return t('media.inUseLogo');
    if (u.kind === 'favicon') return t('media.inUseFavicon');
    if (u.kind === 'vm_cover') return t('media.inUseVmCover', { name: u.name || u.id || '' });
    return u.kind;
  }
</script>

<div class="p-3 sm:p-5 w-full max-w-[1700px] mx-auto">
  <PageHeader title={t('media.title')} subtitle={t('media.subtitle')}>
    {#snippet actions()}
      <div class="flex items-center gap-2">
        <Button variant="outline" size="sm" onclick={load}>
          <Icon name="refresh" size={14} class="mr-1.5" />
          {t('common.refresh')}
        </Button>
        {#if auth.canMutate()}
          <Button size="sm" onclick={() => fileInput?.click()} disabled={uploading}>
            {#if uploading}
              <Spinner size="xs" color="text-white" />
            {:else}
              <Icon name="upload" size={14} class="mr-1.5" />
            {/if}
            {t('media.upload')}
          </Button>
        {/if}
      </div>
    {/snippet}
  </PageHeader>

  <input
    bind:this={fileInput}
    type="file"
    accept=".png,.jpg,.jpeg,.webp,.svg,.ico,.gif"
    multiple
    class="hidden"
    onchange={(e) => {
      handleFiles(e.target.files);
      e.target.value = '';
    }}
  />

  {#if !loading && items.length > 0}
    <div class="grid grid-cols-1 sm:grid-cols-3 gap-3 mb-4">
      <StatCard label={t('media.totalAssets')} value={String(items.length)} />
      <StatCard label={t('media.customAssets')} value={String(customCount)} />
      <StatCard label={t('common.size')} value={fmtBytes(totalSize)} />
    </div>
  {/if}

  <!-- Drag & Drop upload zone -->
  {#if auth.canMutate()}
    <div
      role="button"
      tabindex="0"
      ondragover={onDragOver}
      ondragleave={onDragLeave}
      ondrop={onDrop}
      onclick={() => fileInput?.click()}
      onkeydown={(e) => {
        if (e.key === 'Enter' || e.key === ' ') fileInput?.click();
      }}
      class="mb-4 rounded-2xl border-2 border-dashed p-5 text-center cursor-pointer transition-all {dragActive
        ? 'border-accent bg-accent/10 scale-[1.005]'
        : 'border-border/80 bg-card/40 hover:border-accent/50 hover:bg-muted/25'}"
    >
      {#if uploading}
        <div class="flex flex-col items-center gap-2 max-w-xs mx-auto">
          <Spinner size="md" />
          <div class="w-full h-1.5 rounded-full bg-muted overflow-hidden">
            <div
              class="h-full bg-accent transition-all duration-200"
              style="width: {uploadProgress}%"
            ></div>
          </div>
          <span class="text-xs font-medium text-muted-foreground tnum">{uploadProgress}%</span>
        </div>
      {:else}
        <div
          class="w-10 h-10 rounded-xl bg-accent/10 border border-accent/20 text-accent flex items-center justify-center mx-auto mb-2"
        >
          <Icon name="upload" size={18} />
        </div>
        <p class="text-sm font-medium text-foreground">{t('media.dropHint')}</p>
        <p class="text-[11px] text-muted-foreground mt-1">{t('media.allowedFormats')}</p>
      {/if}
    </div>
  {/if}

  <!-- Filters -->
  <div
    class="rounded-2xl border border-border/80 bg-card/70 p-3 flex flex-wrap items-center justify-between gap-3 mb-4 shadow-2xs"
  >
    <div
      class="inline-flex items-center bg-muted/60 border border-border rounded-xl p-1 text-xs font-medium gap-1"
    >
      <button
        type="button"
        onclick={() => (activeFilter = 'all')}
        class="px-3 py-1.5 rounded-lg transition-colors tnum {activeFilter === 'all'
          ? 'bg-background text-foreground shadow-xs font-semibold'
          : 'text-muted-foreground hover:text-foreground'}"
      >
        {t('media.filterAll')} ({items.length})
      </button>
      <button
        type="button"
        onclick={() => (activeFilter = 'custom')}
        class="px-3 py-1.5 rounded-lg transition-colors tnum {activeFilter === 'custom'
          ? 'bg-background text-foreground shadow-xs font-semibold'
          : 'text-muted-foreground hover:text-foreground'}"
      >
        {t('media.filterCustom')} ({customCount})
      </button>
      <button
        type="button"
        onclick={() => (activeFilter = 'system')}
        class="px-3 py-1.5 rounded-lg transition-colors tnum {activeFilter === 'system'
          ? 'bg-background text-foreground shadow-xs font-semibold'
          : 'text-muted-foreground hover:text-foreground'}"
      >
        {t('media.filterSystem')} ({systemCount})
      </button>
    </div>
    <SearchInput
      bind:value={search}
      placeholder={t('media.searchPlaceholder')}
      class="w-full sm:w-64"
    />
  </div>

  {#if error}
    <div class="mb-4"><Alert variant="error">{error}</Alert></div>
  {/if}

  <!-- System protection notice -->
  {#if activeFilter !== 'custom' && systemCount > 0}
    <div
      class="mb-4 rounded-xl border border-warning/30 bg-warning/10 px-3.5 py-2.5 flex items-center gap-2.5 text-xs"
    >
      <Icon name="warning" size={16} class="text-warning shrink-0" />
      <div class="min-w-0">
        <span class="font-semibold text-warning">{t('media.systemProtectedTitle')}</span>
        <span class="text-muted-foreground ml-1.5">{t('media.systemProtectedNotice')}</span>
      </div>
    </div>
  {/if}

  {#if loading}
    <CardGridSkeleton count={8} cols="grid-cols-2 sm:grid-cols-3 lg:grid-cols-4" />
  {:else if filtered.length === 0}
    <EmptyState title={t('media.empty')} description={t('media.emptyHint')} icon="empty" />
  {:else}
    <div class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-4">
      {#each filtered as item (item.id)}
        {@const fmtTag =
          (item.mime_type || '').split('/').pop()?.replace('+xml', '').toUpperCase() || 'IMG'}
        <div
          class="group rounded-2xl border bg-card/90 overflow-hidden flex flex-col transition duration-200 hover:shadow-md hover:-translate-y-0.5 {item.is_system
            ? 'border-warning/30 hover:border-warning/50'
            : 'border-border/80 hover:border-accent/45'}"
        >
          <!-- Thumbnail -->
          <button
            type="button"
            onclick={() => (previewItem = item)}
            class="relative aspect-video bg-muted/20 flex items-center justify-center overflow-hidden cursor-pointer group-hover:bg-muted/30 transition-colors"
            title={t('media.preview')}
          >
            <div class="absolute inset-0 opacity-40 checkerboard-bg pointer-events-none"></div>
            <img
              src={item.url}
              alt={item.name}
              loading="lazy"
              class="w-full h-full object-contain p-3 relative z-10 transition-transform duration-200 group-hover:scale-105"
            />
            {#if item.is_system}
              <span
                class="absolute top-2 right-2 px-2 py-0.5 rounded-md bg-warning/90 text-warning-foreground text-[10px] font-semibold flex items-center gap-1 z-20 shadow-2xs"
              >
                <Icon name="lock" size={9} />
                {t('media.protected')}
              </span>
            {/if}
            <span
              class="absolute bottom-2 right-2 px-2 py-0.5 rounded-md bg-background/85 backdrop-blur-sm border border-border/70 text-[10px] font-medium text-foreground opacity-0 group-hover:opacity-100 transition-opacity flex items-center gap-1 z-20"
            >
              <Icon name="eye" size={10} />
              {t('media.preview')}
            </span>
          </button>

          <!-- Meta -->
          <div class="px-3.5 py-2.5 flex-1 flex flex-col justify-between gap-1.5">
            <p class="text-xs font-semibold text-foreground truncate" title={item.name}>
              {item.name}
            </p>
            <div
              class="flex items-center justify-between gap-2 text-[11px] text-muted-foreground tnum"
            >
              <span>{item.size_human || fmtBytes(item.size)}</span>
              <span
                class="px-1.5 py-0.5 rounded bg-muted/60 border border-border/60 font-mono text-[10px] font-medium text-muted-foreground"
              >
                {fmtTag}
              </span>
            </div>
          </div>

          <!-- Actions. flex-wrap: five 44 px touch targets do not fit in a
               phone-width card and used to spill into the next card. -->
          <div
            class="border-t border-border/60 bg-muted/15 px-2.5 py-2 flex flex-wrap items-center gap-1"
          >
            <button
              type="button"
              title={t('media.setAvatar')}
              onclick={() => openAssign(item, 'avatar')}
              class="w-7 h-7 rounded-lg inline-flex items-center justify-center hover:bg-accent/10 text-muted-foreground hover:text-accent transition-colors"
            >
              <Icon name="users" size={14} />
            </button>
            <button
              type="button"
              title={t('media.setCover')}
              onclick={() => openAssign(item, 'vm_cover')}
              class="w-7 h-7 rounded-lg inline-flex items-center justify-center hover:bg-accent/10 text-muted-foreground hover:text-accent transition-colors"
            >
              <Icon name="monitor" size={14} />
            </button>
            <button
              type="button"
              title={t('media.setLogo')}
              onclick={() => openAssign(item, 'logo')}
              class="w-7 h-7 rounded-lg inline-flex items-center justify-center hover:bg-accent/10 text-muted-foreground hover:text-accent transition-colors"
            >
              <Icon name="sparkles" size={14} />
            </button>
            <button
              type="button"
              title={t('media.setFavicon')}
              onclick={() => openAssign(item, 'favicon')}
              class="w-7 h-7 rounded-lg inline-flex items-center justify-center hover:bg-accent/10 text-muted-foreground hover:text-accent transition-colors"
            >
              <Icon name="globe" size={14} />
            </button>
            <button
              type="button"
              title={t('media.copyUrl')}
              onclick={() => copyUrl(item)}
              class="w-7 h-7 rounded-lg inline-flex items-center justify-center hover:bg-accent/10 text-muted-foreground hover:text-accent transition-colors"
            >
              <Icon name="copy" size={14} />
            </button>
            {#if auth.canMutate() && !item.is_system}
              <button
                type="button"
                aria-label={t('common.delete')}
                title={t('common.delete')}
                onclick={() => (confirmDeleteItem = item)}
                class="ml-auto w-7 h-7 rounded-lg inline-flex items-center justify-center hover:bg-destructive/10 text-muted-foreground hover:text-destructive transition-colors"
              >
                <Icon name="trash" size={14} />
              </button>
            {/if}
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

<!-- Preview modal -->
<Dialog.Root open={!!previewItem} onOpenChange={(o) => !o && (previewItem = null)}>
  <Dialog.Content class="sm:max-w-2xl [&>*]:min-w-0">
    <Dialog.Header>
      <Dialog.Title>{previewItem?.name}</Dialog.Title>
      <Dialog.Description>
        {previewItem?.size_human || fmtBytes(previewItem?.size)} · {previewItem?.mime_type}
      </Dialog.Description>
    </Dialog.Header>
    {#if previewItem}
      <div class="rounded-lg bg-muted/30 p-4 flex items-center justify-center max-h-[60vh]">
        <img src={previewItem.url} alt={previewItem.name} class="max-w-full max-h-[55vh]" />
      </div>
    {/if}
  </Dialog.Content>
</Dialog.Root>

<!-- Assign usage modal -->
<Dialog.Root open={!!assignItem} onOpenChange={(o) => !o && (assignItem = null)}>
  <Dialog.Content class="sm:max-w-md [&>*]:min-w-0">
    <Dialog.Header>
      <Dialog.Title>
        {#if assignUsage === 'avatar'}{t('media.setAvatar')}
        {:else if assignUsage === 'vm_cover'}{t('media.setCover')}
        {:else if assignUsage === 'logo'}{t('media.setLogo')}
        {:else}{t('media.setFavicon')}{/if}
      </Dialog.Title>
      <Dialog.Description>{assignItem?.name}</Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3 my-2">
      {#if assignItem}
        <div class="flex items-center gap-3 p-2.5 rounded-xl border border-border bg-muted/20">
          <div
            class="w-12 h-12 rounded-lg bg-muted/40 overflow-hidden shrink-0 flex items-center justify-center border border-border/60"
          >
            <img src={assignItem.url} alt="" class="w-full h-full object-contain" />
          </div>
          <div class="min-w-0 flex-1">
            <p class="text-xs font-semibold truncate text-foreground">{assignItem.name}</p>
            <p class="text-[11px] text-muted-foreground">
              {assignItem.size_human || fmtBytes(assignItem.size)} · {assignItem.mime_type}
            </p>
          </div>
        </div>
      {/if}

      {#if assignUsage === 'vm_cover'}
        <div>
          <label for="assign-vm" class="text-xs font-semibold block mb-1"
            >{t('media.selectVM')}</label
          >
          <select id="assign-vm" bind:value={assignVMID} class="input w-full text-xs">
            {#each vms as vm (vm.id)}
              <option value={vm.id}>{vm.alias || vm.name} ({vm.type || 'vm'})</option>
            {/each}
          </select>
        </div>
      {/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={() => (assignItem = null)} disabled={assignBusy}>
        {t('common.cancel')}
      </Button>
      <Button
        onclick={applyUsage}
        disabled={assignBusy || (assignUsage === 'vm_cover' && !assignVMID)}
      >
        {#if assignBusy}<Spinner size="xs" color="text-white" />{:else}{t('media.apply')}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>

<ConfirmDialog
  open={!!confirmDeleteItem}
  title={t('media.deleteTitle')}
  message={t('media.deleteMessage', { name: confirmDeleteItem?.name || '' })}
  confirmLabel={t('common.delete')}
  variant="destructive"
  onConfirm={doDelete}
  onCancel={() => {
    confirmDeleteItem = null;
    deleteForce = false;
  }}
/>

<!-- The image is still referenced somewhere. Name every usage so the
     consequence of deleting is visible before it happens. -->
<Dialog.Root open={!!inUseItem} onOpenChange={(o) => !o && (inUseItem = null)}>
  <Dialog.Content class="sm:max-w-md [&>*]:min-w-0">
    <Dialog.Header>
      <Dialog.Title>{t('media.inUseTitle')}</Dialog.Title>
      <Dialog.Description>
        {t('media.inUseDesc', { name: inUseItem?.item?.name || '' })}
      </Dialog.Description>
    </Dialog.Header>
    <ul class="text-sm space-y-1 my-2 max-h-48 overflow-y-auto">
      {#each inUseItem?.usages || [] as u, i (i)}
        <li class="flex items-center gap-2">
          <Icon name="alert-triangle" size={14} class="text-warning shrink-0" />
          <span>{usageLabel(u)}</span>
        </li>
      {/each}
    </ul>
    <Dialog.Footer>
      <Button variant="outline" onclick={() => (inUseItem = null)}>{t('common.cancel')}</Button>
      <Button variant="destructive" onclick={confirmForcedDelete}>
        {t('media.inUseDeleteAnyway')}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>
