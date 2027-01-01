<script>
  import * as Dialog from '$lib/components/ui/dialog';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import Spinner from '$lib/components/Spinner.svelte';
  import ProgressBar from '$lib/components/ProgressBar.svelte';
  import { t } from '$lib/i18n.svelte.js';
  import { defaultNetwork } from '$lib/utils/networkLabel.js';
  import { onOpen } from '$lib/utils/onOpen.svelte.js';

  let {
    open = $bindable(false),
    pools = [],
    networks = [],
    importing = false,
    progress = 0,
    phase = '',
    error = '',
    onImport = () => {},
  } = $props();

  let file = $state(null);
  let name = $state('');
  let pool = $state('');
  let network = $state(null); // '' is the one that the file says, null that nobody has chosen
  let netMode = $state('keep');
  let netIp = $state('');
  let netGw = $state('');
  let keepMac = $state(false);

  onOpen(
    () => open,
    () => {
      file = null;
      name = '';
      pool = '';
      network = null;
    }
  );

  $effect(() => {
    if (!pools.some((p) => p.name === pool)) pool = pools[0]?.name || '';
    if (networks.length && network !== '' && !networks.some((n) => n.name === network))
      network = defaultNetwork(networks, { allowIncus: true });
  });

  function handleSubmit() {
    if (!file || importing) return;
    onImport({ file, name, pool, network: network || '', netMode, netIp, netGw, keepMac });
  }
</script>

<Dialog.Root bind:open>
  <Dialog.Content class="sm:max-w-md">
    <Dialog.Header>
      <Dialog.Title>{t('vms.importLxcTitle')}</Dialog.Title>
      <Dialog.Description>{t('vms.importLxcDesc')}</Dialog.Description>
    </Dialog.Header>
    <div class="space-y-3">
      <div>
        <label for="import-lxc-file-comp" class="block text-sm font-medium mb-1.5"
          >{t('vms.backupOrCtar')}</label
        >
        <Input
          id="import-lxc-file-comp"
          type="file"
          accept=".tar.zst,.tar.gz,.tgz,.tar"
          onchange={(e) => (file = e.target.files?.[0] || null)}
        />
        {#if file}
          <p class="text-xs text-muted-foreground mt-1.5">
            {file.name} ({(file.size / 1024 / 1024).toFixed(1)} MB)
          </p>
        {/if}
      </div>
      <div>
        <label for="import-lxc-name-comp" class="block text-sm font-medium mb-1.5"
          >{t('vms.containerName')}</label
        >
        <Input
          id="import-lxc-name-comp"
          bind:value={name}
          placeholder={t('vms.containerNamePlaceholder')}
        />
      </div>
      {#if pools.length > 1}
        <div>
          <label for="import-lxc-pool-comp" class="block text-sm font-medium mb-1.5"
            >{t('vms.storagePoolLabel')}</label
          >
          <select id="import-lxc-pool-comp" bind:value={pool} class="input">
            {#each pools as p (p.name)}<option value={p.name}>{p.name}</option>{/each}
          </select>
        </div>
      {/if}
      {#if networks.length > 1}
        <div>
          <label for="import-lxc-net-comp" class="block text-sm font-medium mb-1.5"
            >{t('vms.networkLabel')}</label
          >
          <select id="import-lxc-net-comp" bind:value={network} class="input">
            <option value="">{t('vms.poolDefault')}</option>
            {#each networks as n (n.name)}<option value={n.name}>{n.name}</option>{/each}
          </select>
        </div>
      {/if}
      <div>
        <label for="import-lxc-net-mode" class="block text-sm font-medium mb-1.5"
          >{t('migration.netModeLabel')}</label
        >
        <select id="import-lxc-net-mode" bind:value={netMode} class="input">
          <option value="keep">{t('migration.netKeep')}</option>
          <option value="dhcp">{t('migration.netDhcp')}</option>
          <option value="static">{t('migration.netStatic')}</option>
        </select>
        {#if netMode === 'static'}
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 mt-2">
            <Input id="import-lxc-net-ip" bind:value={netIp} placeholder="192.168.1.50/24" />
            <Input id="import-lxc-net-gw" bind:value={netGw} placeholder="192.168.1.1" />
          </div>
        {/if}
        <p class="text-xs text-muted-foreground mt-1.5">{t('migration.netHint')}</p>
      </div>
      <div class="flex items-center gap-2">
        <input
          id="import-lxc-keep-mac"
          type="checkbox"
          bind:checked={keepMac}
          class="h-4 w-4 rounded border-input bg-background text-accent"
        />
        <label for="import-lxc-keep-mac" class="text-sm">{t('migration.keepMac')}</label>
      </div>
      {#if error}
        <p class="text-sm text-destructive">{error}</p>
      {/if}
      {#if importing}
        <div class="bg-muted/30 rounded-md p-3 border border-border">
          <ProgressBar value={progress} label={phase || t('vms.uploading')} showValue size="sm" />
        </div>
      {/if}
    </div>
    <Dialog.Footer class="gap-2">
      <Button variant="outline" onclick={() => (open = false)} disabled={importing}
        >{t('common.cancel')}</Button
      >
      <Button onclick={handleSubmit} disabled={importing || !file}>
        {#if importing}<Spinner size="sm" color="text-white" />{:else}{t('vms.importLxc')}{/if}
      </Button>
    </Dialog.Footer>
  </Dialog.Content>
</Dialog.Root>
