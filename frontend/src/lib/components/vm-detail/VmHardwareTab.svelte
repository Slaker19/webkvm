<script>
  import { api, auth } from '$lib/stores/auth.svelte.js';
  import { capabilities, supports, unavailableReason } from '$lib/stores/capabilities.svelte.js';
  import { t } from '$lib/i18n.svelte.js';
  import { getRoute, navigate } from '$lib/router.svelte.js';
  import { toast } from '$lib/components/ui/toast';
  import BlockCard from '$lib/components/BlockCard.svelte';
  import SettingRow from '$lib/components/SettingRow.svelte';
  import CpuPrioritySelector from '$lib/components/CpuPrioritySelector.svelte';
  import CpuFlagPicker from '$lib/components/CpuFlagPicker.svelte';
  import Switch from '$lib/components/Switch.svelte';
  import Spinner from '$lib/components/Spinner.svelte';
  import Icon from '$lib/components/Icon.svelte';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Pencil } from '@lucide/svelte';
  import { nicModels } from '$lib/utils/nicModels.js';
  import { networkOptionLabel } from '$lib/utils/networkLabel.js';
  import { formatRAM } from '$lib/utils/format.js';
  import {
    ramIssue,
    ramIssueText,
    MIN_VM_RAM_MB,
    LOW_RAM_FLOOR_MB,
  } from '$lib/utils/ramValidation.js';

  let {
    vm = {},
    vmId = '',
    isContainerVm = false,
    vmNetworks = [],
    groupsList = [],
    hwEditing = $bindable(false),
    editTab = $bindable('general'),
    load,
  } = $props();

  let eName = $state('');
  let cpuSavedWhileRunning = $state(false);
  $effect(() => {
    if (vm.state !== 'running') cpuSavedWhileRunning = false;
  });
  let eVcpus = $state(2);
  let eRamMB = $state(2048);
  let eMinRamMB = $state(0);
  // Without a floor of its own the server reports all the RAM as the floor; shown
  // as one, it would not let the RAM go down.
  const floorOf = (v) => (v?.min_ram_mb < v?.ram_mb ? v.min_ram_mb : 0);
  // Explicit advanced override for less than 512 MB (sent as allow_low_ram).
  let eAllowLowRam = $state(false);
  // Same RAM rule as the wizard and the backend. Only checked when RAM or
  // its floor changes: a VM that already has less can still be edited.
  const ramChanged = $derived(
    (eRamMB || 0) !== (vm?.ram_mb || 0) || (!isContainerVm && eMinRamMB !== floorOf(vm))
  );
  const eRamIssue = $derived(
    hwEditing && ramChanged
      ? ramIssue({
          ramMB: eRamMB,
          minRamMB: isContainerVm ? 0 : eMinRamMB,
          allowLow: eAllowLowRam,
        })
      : ''
  );
  const eRamError = $derived(ramIssueText(t, eRamIssue));
  let eIOThreads = $state(0);
  let eCPUMode = $state('host-passthrough');
  let eCPUModel = $state('');
  let eCPUUnits = $state(1024);
  let eKVMHidden = $state(false);
  let eCPUFlags = $state([]);

  const COMMON_CPU_FLAGS = [
    { value: 'aes', label: 'aes', desc: 'AES-NI Hardware Encryption' },
    { value: 'avx2', label: 'avx2', desc: 'Advanced Vector Extensions 2' },
    { value: 'topoext', label: 'topoext', desc: 'AMD SMT / Core Topology' },
    { value: 'pdpe1gb', label: 'pdpe1gb', desc: '1 GB Hugepages Support' },
    { value: 'pcid', label: 'pcid', desc: 'Process-Context Identifiers (faster TLB)' },
    {
      value: 'hypervisor',
      label: 'hypervisor',
      desc: 'Hide Hypervisor Feature Bit (default: off)',
    },
  ];

  const cpuModelPresets = [
    'EPYC-Genoa',
    'EPYC-Milan',
    'EPYC-Rome',
    'EPYC',
    'SapphireRapids',
    'Icelake-Server',
    'Cascadelake-Server',
    'Skylake-Server',
    'Skylake-Client',
    'Broadwell-noTSX',
    'Broadwell',
    'Haswell-noTSX',
    'Haswell',
    'IvyBridge',
    'SandyBridge',
    'Nehalem',
    'Westmere',
    'Penryn',
    'Conroe',
    'core2duo',
    'Opteron_G5',
    'athlon',
    'phenom',
    'kvm64',
    'qemu64',
  ];

  let eVideoModel = $state('virtio');
  let eAccel3D = $state(false);
  let eAudioModel = $state('none');
  let eSerialPort = $state(true);
  let eGraphicsType = $state('both');
  const spiceUnavailable = $derived(
    !vm.node_id && capabilities.loaded && capabilities.parsed && !capabilities.spiceSupported
  );
  let eAutostart = $state(false);
  let eSelectedGroups = $state([]);
  let eNetwork = $state('default');
  let eNetworkModel = $state('virtio');
  let eChipset = $state('q35');
  let eSecureBoot = $state(false);
  let eTPM = $state(false);
  let eTPMVersion = $state('2.0');
  let eWatchdog = $state(false);
  let eFirmware = $state('uefi');
  // The firmware of a VM in use does not change.
  let firmwareLocked = $derived(!['shutoff', 'crashed'].includes(vm?.state));
  let eOSType = $state('');
  let eOSVersion = $state('');
  let eBootOrder = $state('disk');
  let ePrivileged = $state(false);
  let eNesting = $state(false);
  let eGPU = $state(false);
  let eProfiles = $state(['default']);
  let incusProfiles = $state([]);
  let editSaving = $state(false);

  const networkModels = $derived(nicModels(t));

  const audioModels = $derived([
    { value: 'none', label: t('vmCreate.audioModelNone') },
    { value: 'ich9', label: t('vmCreate.audioModelIch9') },
    { value: 'ac97', label: t('vmCreate.audioModelAc97') },
    { value: 'es1370', label: 'Ensoniq ES1370' },
  ]);

  const bootOrderOptions = $derived([
    { value: 'disk', label: t('vmCreate.bootOrderDisk') },
    { value: 'cdrom', label: t('vmCreate.bootOrderCdrom') },
    { value: 'network', label: t('vmCreate.bootOrderNetwork') },
  ]);

  const quickRamPresets = [1024, 2048, 4096, 8192, 16384, 32768, 65536];

  export function openEdit(tab = 'general') {
    editTab = tab;
    eName = vm.name || '';
    // A container without limits has none here either: a made-up figure would be
    // saved as its limit with whatever else is changed.
    eVcpus = vm.vcpus || (isContainerVm ? null : 2);
    eRamMB = vm.ram_mb || (isContainerVm ? null : 2048);
    eMinRamMB = floorOf(vm);
    eAllowLowRam = false;
    eIOThreads = vm.iothreads || 0;
    eCPUMode = vm.cpu_mode || 'host-passthrough';
    eCPUModel = vm.cpu_model || '';
    eCPUUnits = vm.cpu_units || 1024;
    eKVMHidden = !!vm.kvm_hidden;
    eCPUFlags = Array.isArray(vm.cpu_flags) ? [...vm.cpu_flags] : [];
    eVideoModel = vm.video_model || 'virtio';
    eAccel3D = !!vm.accel_3d;
    eAudioModel = vm.audio_model || 'none';
    eSerialPort = vm.serial_port !== false;
    eGraphicsType = vm.graphics_type || 'both';
    eNetwork = vm.networks?.[0]?.network || vmNetworks[0]?.name || 'default';
    eNetworkModel = vm.networks?.[0]?.model || 'virtio';
    eChipset = vm.chipset || 'q35';
    eSecureBoot = !!vm.secure_boot;
    eTPM = !!vm.tpm_enabled;
    eTPMVersion = vm.tpm_version || '2.0';
    eWatchdog = vm.watchdog_enabled || false;
    eFirmware = vm.chipset === 'i440fx' ? 'seabios' : vm.firmware || 'seabios';
    if (eChipset === 'i440fx') {
      eSecureBoot = false;
      eTPM = false;
    }
    eOSType = vm.os_type || '';
    eOSVersion = vm.os_version || '';
    eBootOrder = vm.boot_order || 'disk';
    eAutostart = !!vm.autostart;
    eSelectedGroups = Array.isArray(vm.groups) ? [...vm.groups] : [];
    ePrivileged = vm.privileged;
    eNesting = vm.nesting;
    eGPU = !!vm.gpu;
    eProfiles = vm.profiles?.length ? vm.profiles : ['default'];
    if (isContainerVm && !incusProfiles.length) {
      api
        .listIncusProfiles()
        .then((pr) => {
          if (pr?.profiles?.length) incusProfiles = pr.profiles;
        })
        .catch(() => {});
    }
    hwEditing = true;
  }

  export function openEditTab(tab = 'general') {
    openEdit(tab);
  }

  async function saveEdit() {
    if (eRamIssue) {
      toast.error(eRamError);
      return;
    }
    editSaving = true;
    try {
      const data = {};
      if (eName !== vm.name) data.name = eName;
      if ((eVcpus || 0) !== (vm.vcpus || 0)) data.vcpus = eVcpus || 0;
      if ((eRamMB || 0) !== (vm.ram_mb || 0)) {
        data.ram_mb = eRamMB || 0;
        if (eAllowLowRam && eRamMB < MIN_VM_RAM_MB) data.allow_low_ram = true;
      }
      if (eAutostart !== !!vm.autostart) data.autostart = eAutostart;
      if (!isContainerVm) {
        // A change of the RAM alone takes the floor away.
        if (eMinRamMB !== floorOf(vm) || (eMinRamMB && data.ram_mb)) data.min_ram_mb = eMinRamMB;
        if (eIOThreads !== (vm.iothreads || 0)) data.iothreads = eIOThreads;

        if (eCPUMode !== (vm.cpu_mode || 'host-passthrough')) data.cpu_mode = eCPUMode;
        if (eCPUMode === 'custom' && eCPUModel !== (vm.cpu_model || '')) data.cpu_model = eCPUModel;
        if (eCPUUnits !== (vm.cpu_units || 1024)) data.cpu_units = eCPUUnits;
        if (eKVMHidden !== !!vm.kvm_hidden) data.kvm_hidden = eKVMHidden;
        if (JSON.stringify(eCPUFlags) !== JSON.stringify(vm.cpu_flags || []))
          data.cpu_flags = eCPUFlags;
        if (eVideoModel !== (vm.video_model || 'virtio')) data.video_model = eVideoModel;
        const effAccel3D = eVideoModel === 'virtio' ? eAccel3D : false;
        if (effAccel3D !== !!vm.accel_3d) data.accel_3d = effAccel3D;
        if (eAudioModel !== (vm.audio_model || 'none')) data.audio_model = eAudioModel;
        if (eSerialPort !== (vm.serial_port !== false)) data.serial_port = eSerialPort;
        if (eGraphicsType !== (vm.graphics_type || 'both')) data.graphics_type = eGraphicsType;
        if (eNetwork !== (vm.networks?.[0]?.network || vmNetworks[0]?.name || 'default'))
          data.network = eNetwork;
        if (eNetworkModel !== (vm.networks?.[0]?.model || 'virtio'))
          data.network_model = eNetworkModel;
        if (eOSType !== (vm.os_type || '')) data.os_type = eOSType;
        if (eOSVersion !== (vm.os_version || '')) data.os_version = eOSVersion;
        const effSecureBoot = eFirmware === 'uefi' ? eSecureBoot : false;
        const effTPM = eFirmware === 'uefi' ? eTPM : false;
        if (effSecureBoot !== !!vm.secure_boot) data.secure_boot = effSecureBoot;
        if (effTPM !== !!vm.tpm_enabled) data.tpm_enabled = effTPM;
        if (effTPM && eTPMVersion !== (vm.tpm_version || '2.0')) data.tpm_version = eTPMVersion;
        if (eWatchdog !== (vm.watchdog_enabled || false)) data.watchdog_enabled = eWatchdog;
        if (eFirmware !== (vm.chipset === 'i440fx' ? 'seabios' : vm.firmware || 'seabios'))
          data.firmware = eFirmware;
        if (eBootOrder !== (vm.boot_order || 'disk')) data.boot_order = eBootOrder;
      } else {
        if (ePrivileged !== vm.privileged) data.privileged = ePrivileged;
        if (eNesting !== vm.nesting) data.nesting = eNesting;
        if (eGPU !== !!vm.gpu) data.gpu = eGPU;
        const curProfiles = JSON.stringify(vm.profiles?.length ? vm.profiles : ['default']);
        if (JSON.stringify(eProfiles || []) !== curProfiles) data.profiles = eProfiles;
      }

      // The ID of a container is its name: renamed, it lives at another address.
      const id = (await api.updateVM(vmId, data))?.id || vmId;
      if (!isContainerVm && vm.state === 'running' && data.vcpus !== undefined) {
        cpuSavedWhileRunning = true;
      }

      const oldGroups = Array.isArray(vm.groups) ? vm.groups : [];
      if (JSON.stringify([...oldGroups].sort()) !== JSON.stringify([...eSelectedGroups].sort())) {
        await api.updateVMMeta(id, { groups: eSelectedGroups });
      }

      hwEditing = false;
      toast.success(t('vmDetail.settingsUpdated'));
      if (id !== vmId) {
        navigate(`/vms/${encodeURIComponent(id)}`, { query: getRoute().query });
        return;
      }
      await load?.();
    } catch (e) {
      toast.error(e.message);
    } finally {
      editSaving = false;
    }
  }
</script>

{#snippet hwRow(icon, label, value, _tab, badge = '', accent = false, badgeVariant = '')}
  <div class="flex items-center justify-between gap-3 py-2.5 px-3.5">
    <div class="flex items-center gap-3 min-w-0">
      <div
        class="w-7 h-7 rounded-md flex items-center justify-center shrink-0 {accent
          ? 'bg-accent/15 text-accent'
          : 'bg-muted text-muted-foreground'}"
      >
        <Icon name={icon} size={14} />
      </div>
      <div class="min-w-0">
        <p
          class="text-[11px] font-medium text-muted-foreground uppercase tracking-wide leading-tight"
        >
          {label}
        </p>
        <div class="flex items-center gap-2 mt-0.5">
          <p class="text-sm font-semibold text-foreground truncate">{value}</p>
          {#if badge}
            {@const variant =
              badgeVariant ||
              (['active', 'on', 'yes', 'ich9', 'virtio', 'uefi', 'true'].includes(
                String(badge).toLowerCase()
              )
                ? 'success'
                : ['disabled', 'off', 'no', 'false'].includes(String(badge).toLowerCase())
                  ? 'muted'
                  : 'accent')}
            <span
              class="text-[10px] font-mono px-1.5 py-0.5 rounded border uppercase font-medium {variant ===
              'success'
                ? 'bg-success/10 text-success border-success/20'
                : variant === 'muted'
                  ? 'bg-muted text-muted-foreground border-border'
                  : 'bg-accent/10 text-accent border-accent/20'}"
            >
              {badge}
            </span>
          {/if}
        </div>
      </div>
    </div>
  </div>
{/snippet}

<BlockCard bid="hardware" title={t('vmDetail.hardware')}>
  {#if cpuSavedWhileRunning}
    <p
      role="status"
      class="mb-3 p-2.5 rounded-lg border border-warning/30 bg-warning-subtle text-warning text-xs"
    >
      {t('vmDetail.cpuSavedWhileRunning')}
    </p>
  {/if}
  {#snippet headerActions()}
    {#if auth.canMutate()}
      {#if hwEditing}
        <Button
          size="sm"
          variant="outline"
          class="!h-7 !text-xs"
          onclick={() => (hwEditing = false)}
          disabled={editSaving}
        >
          {t('common.cancel')}
        </Button>
        <Button
          size="sm"
          class="!h-7 !text-xs min-w-[100px]"
          onclick={saveEdit}
          disabled={editSaving || !!eRamIssue}
        >
          {#if editSaving}
            <Spinner size="sm" color="text-white" />
          {:else}
            <Icon name="check" size={14} class="mr-1.5" />
            {t('common.save')}
          {/if}
        </Button>
      {:else}
        <Button size="sm" class="!h-7 !text-xs" onclick={() => openEditTab('general')}>
          <Pencil class="w-3 h-3 mr-1.5" />
          {t('vmDetail.editAllSettings')}
        </Button>
      {/if}
    {/if}
  {/snippet}

  {#if hwEditing}
    {#if vm?.state === 'running'}
      <div
        class="mb-3 p-2.5 rounded-lg border border-warning/30 bg-warning-subtle text-warning text-xs flex items-center gap-2"
      >
        <Icon name="alert-triangle" size={14} class="shrink-0" />
        <span>{t('vmDetail.someChangesRequireRestart')}</span>
      </div>
    {/if}

    <!-- Horizontal Tab Selector -->
    <div
      class="flex items-center gap-1 overflow-x-auto pt-2 border-b border-border mb-3 no-scrollbar"
    >
      <button
        type="button"
        onclick={() => (editTab = 'general')}
        class="flex items-center gap-1.5 px-3 py-2 text-xs font-medium border-b-2 -mb-px transition cursor-pointer whitespace-nowrap {editTab ===
        'general'
          ? 'border-accent text-accent'
          : 'border-transparent text-muted-foreground hover:text-foreground'}"
      >
        <Icon name="tag" size={13} />
        {t('vmCreate.general')}
      </button>

      <button
        type="button"
        onclick={() => (editTab = 'cpu')}
        class="flex items-center gap-1.5 px-3 py-2 text-xs font-medium border-b-2 -mb-px transition cursor-pointer whitespace-nowrap {editTab ===
        'cpu'
          ? 'border-accent text-accent'
          : 'border-transparent text-muted-foreground hover:text-foreground'}"
      >
        <Icon name="cpu" size={13} />
        CPU & RAM
      </button>

      {#if !isContainerVm}
        <button
          type="button"
          onclick={() => (editTab = 'display')}
          class="flex items-center gap-1.5 px-3 py-2 text-xs font-medium border-b-2 -mb-px transition cursor-pointer whitespace-nowrap {editTab ===
          'display'
            ? 'border-accent text-accent'
            : 'border-transparent text-muted-foreground hover:text-foreground'}"
        >
          <Icon name="monitor" size={13} />
          {t('vmCreate.graphicsAudio')}
        </button>

        <button
          type="button"
          onclick={() => (editTab = 'boot')}
          class="flex items-center gap-1.5 px-3 py-2 text-xs font-medium border-b-2 -mb-px transition cursor-pointer whitespace-nowrap {editTab ===
          'boot'
            ? 'border-accent text-accent'
            : 'border-transparent text-muted-foreground hover:text-foreground'}"
        >
          <Icon name="lock" size={13} />
          {t('vmCreate.bootSecurity')}
        </button>
      {:else}
        <button
          type="button"
          onclick={() => (editTab = 'container')}
          class="flex items-center gap-1.5 px-3 py-2 text-xs font-medium border-b-2 -mb-px transition cursor-pointer whitespace-nowrap {editTab ===
          'container'
            ? 'border-accent text-accent'
            : 'border-transparent text-muted-foreground hover:text-foreground'}"
        >
          <Icon name="box" size={13} />
          Incus / LXC
        </button>
      {/if}

      <button
        type="button"
        onclick={() => (editTab = 'os')}
        class="flex items-center gap-1.5 px-3 py-2 text-xs font-medium border-b-2 -mb-px transition cursor-pointer whitespace-nowrap {editTab ===
        'os'
          ? 'border-accent text-accent'
          : 'border-transparent text-muted-foreground hover:text-foreground'}"
      >
        <Icon name="layers" size={13} />
        {t('vmDetail.os')}
      </button>
    </div>

    <!-- Tab Content Body -->
    <div class="space-y-4 divide-y divide-border/40">
      {#if editTab === 'general'}
        <div class="space-y-3 pt-1">
          <SettingRow
            label={t('common.name')}
            helper={vm.state === 'shutoff'
              ? t('vmCreate.nameHelper')
              : t('vmDetail.renameNeedsShutoff')}
          >
            <Input
              id="edit-name"
              bind:value={eName}
              type="text"
              class="max-w-xs font-medium"
              disabled={vm.state !== 'shutoff'}
            />
          </SettingRow>

          <SettingRow
            label={t('vmDetail.groupsLabel')}
            helper={t('vmCreate.groupAssignmentHelper')}
          >
            {#if groupsList.length > 0}
              <div class="flex flex-wrap gap-1.5 max-w-sm justify-end pt-1">
                {#each groupsList as g (g.name)}
                  {@const active = eSelectedGroups.includes(g.name)}
                  <button
                    type="button"
                    onclick={() => {
                      if (active) {
                        eSelectedGroups = eSelectedGroups.filter((x) => x !== g.name);
                      } else {
                        eSelectedGroups = [...eSelectedGroups, g.name];
                      }
                    }}
                    class="text-xs px-2.5 py-1 rounded-full border transition cursor-pointer font-medium select-none {active
                      ? 'border-transparent text-white shadow-sm ring-1 ring-white/20'
                      : 'hover:bg-muted/60 opacity-80 hover:opacity-100'}"
                    style={active
                      ? `background-color: ${g.color}`
                      : `border-color: ${g.color}50; color: ${g.color}; background-color: ${g.color}15`}
                  >
                    {g.name}
                  </button>
                {/each}
              </div>
            {:else}
              <span class="text-xs text-muted-foreground">{t('vmDetail.noGroups')}</span>
            {/if}
          </SettingRow>

          <SettingRow label={t('vmCreate.startAtBoot')} helper={t('vmCreate.startAtBootHelper')}>
            <Switch bind:checked={eAutostart} ariaLabel={t('vmCreate.startAtBoot')} />
          </SettingRow>

          {#if !isContainerVm}
            <SettingRow label={t('vmDetail.networkLabel')} helper={t('vmCreate.networkHelper')}>
              <select id="edit-net" bind:value={eNetwork} class="input max-w-xs">
                {#if !vmNetworks.some((net) => net.name === eNetwork)}
                  <option value={eNetwork}>{eNetwork}</option>
                {/if}
                {#each vmNetworks as net (net.name)}
                  <option value={net.name}>{networkOptionLabel(t, net)}</option>
                {/each}
              </select>
            </SettingRow>
            <SettingRow label={t('vmDetail.adapter')} helper={t('vmCreate.adapterHelper')}>
              <select id="edit-netmodel" bind:value={eNetworkModel} class="input max-w-xs">
                {#each networkModels as m (m.value)}
                  <option value={m.value} disabled={!supports('network', m.value)}>
                    {m.label}{!supports('network', m.value)
                      ? ' — ' + unavailableReason('network', m.value)
                      : ''}
                  </option>
                {/each}
              </select>
            </SettingRow>
          {/if}
        </div>
      {:else if editTab === 'cpu'}
        <div class="space-y-3 pt-1">
          <SettingRow label={t('common.vcpu')} helper={t('vmCreate.vcpusHelper')}>
            <div class="flex items-center gap-2">
              <Input
                id="edit-vcpus"
                type="number"
                min="1"
                max="64"
                bind:value={eVcpus}
                placeholder={t('common.noLimit')}
                class="tnum w-24 text-center font-medium"
                aria-label={t('common.vcpu')}
              />
              <span class="text-xs text-muted-foreground">vCPU</span>
            </div>
          </SettingRow>

          {#if !isContainerVm}
            <SettingRow label={t('vmDetail.cpuModeLabel')} helper={t('vmCreate.cpuModeHelper')}>
              <select id="edit-cpu" bind:value={eCPUMode} class="input max-w-xs">
                <option value="host-passthrough">{t('vmCreate.cpuModeHostPassthrough')}</option>
                <option value="host-model">{t('vmCreate.cpuModeHostModel')}</option>
                <option value="max">{t('vmCreate.cpuModeMax')}</option>
                <option value="custom">custom</option>
              </select>
            </SettingRow>

            {#if eCPUMode === 'custom'}
              <SettingRow label={t('vmCreate.cpuModel')} helper={t('vmCreate.cpuModelHelper')}>
                <select bind:value={eCPUModel} class="input max-w-xs">
                  {#each cpuModelPresets as m (m)}
                    <option value={m} disabled={!supports('cpu', m)}
                      >{m}{!supports('cpu', m) ? ' — ' + unavailableReason('cpu', m) : ''}</option
                    >
                  {/each}
                </select>
              </SettingRow>
            {/if}

            <SettingRow
              label={t('vmDetail.cpuPriorityLabel')}
              helper={t('vmDetail.cpuPriorityHelper')}
              stacked={true}
            >
              <CpuPrioritySelector bind:value={eCPUUnits} />
            </SettingRow>

            <SettingRow label={t('vmDetail.kvmHidden')} helper={t('vmDetail.kvmHiddenHelper')}>
              <Switch bind:checked={eKVMHidden} ariaLabel={t('vmDetail.kvmHidden')} />
            </SettingRow>

            <SettingRow
              label={t('vmDetail.cpuFlags')}
              helper={t('vmDetail.cpuFlagsHelper')}
              stacked={true}
            >
              <CpuFlagPicker
                bind:flags={eCPUFlags}
                available={capabilities.cpuFlags}
                common={COMMON_CPU_FLAGS}
              />
            </SettingRow>
          {/if}

          <SettingRow
            label={t('vmDetail.ramLabel')}
            helper={vm?.state === 'running'
              ? `${t('vmCreate.ramHelper')} • ${t('vmDetail.liveBallooningActive')}`
              : t('vmCreate.ramHelper')}
            error={eRamError}
          >
            <div class="space-y-2 max-w-md flex flex-col items-end">
              <div class="flex flex-wrap items-center justify-end gap-2">
                <Input
                  id="edit-ram"
                  type="number"
                  min={eAllowLowRam ? LOW_RAM_FLOOR_MB : MIN_VM_RAM_MB}
                  step="1"
                  bind:value={eRamMB}
                  placeholder={t('common.noLimit')}
                  class="tnum w-32 text-center font-medium"
                  aria-label={t('vmDetail.ramLabel')}
                />
                <span class="text-xs text-muted-foreground"
                  >MB{eRamMB >= 1024 ? ` (${(eRamMB / 1024).toFixed(1)} GB)` : ''}</span
                >
              </div>
              <!-- Quick RAM pills -->
              <div class="flex flex-wrap gap-1 justify-end">
                {#each quickRamPresets as p (p)}
                  <button
                    type="button"
                    onclick={() => (eRamMB = p)}
                    class="text-[11px] px-2 py-0.5 rounded border transition-colors {eRamMB === p
                      ? 'border-accent bg-accent/15 text-accent font-semibold'
                      : 'border-border bg-background text-muted-foreground hover:bg-muted/60'}"
                  >
                    {p >= 1024 ? `${p / 1024} GB` : `${p} MB`}
                  </button>
                {/each}
              </div>
              {#if eRamMB && eRamMB < MIN_VM_RAM_MB && ramChanged}
                <label
                  class="flex items-start gap-2 text-xs text-muted-foreground cursor-pointer select-none max-w-xs"
                >
                  <input
                    id="edit-allow-low-ram"
                    type="checkbox"
                    bind:checked={eAllowLowRam}
                    class="w-4 h-4 mt-0.5 rounded border-border"
                  />
                  <span>
                    <span class="font-medium text-foreground"
                      >{t('vmRam.allowLow', { min: MIN_VM_RAM_MB })}</span
                    >
                    <span class="block"
                      >{t('vmRam.allowLowHelp', {
                        min: MIN_VM_RAM_MB,
                        floor: LOW_RAM_FLOOR_MB,
                      })}</span
                    >
                  </span>
                </label>
              {/if}
            </div>
          </SettingRow>

          {#if !isContainerVm}
            <SettingRow label={t('vmDetail.minRamLabel')} helper={t('vmDetail.minRamHelper')}>
              <div class="flex items-center gap-2">
                <Input
                  id="edit-min-ram"
                  type="number"
                  min="0"
                  max={eRamMB}
                  step="1"
                  bind:value={eMinRamMB}
                  class="tnum w-32 text-center font-medium"
                  aria-label={t('vmDetail.minRamLabel')}
                />
                <span class="text-xs text-muted-foreground">
                  {eMinRamMB > 0
                    ? eMinRamMB >= 1024
                      ? `MB (${(eMinRamMB / 1024).toFixed(1)} GB)`
                      : 'MB'
                    : t('vmDetail.minRamDynamic')}
                </span>
              </div>
            </SettingRow>

            <SettingRow label={t('vmDetail.iothreadsLabel')} helper={t('vmDetail.iothreadsHelper')}>
              <div class="flex items-center gap-2">
                <Input
                  id="edit-iothreads"
                  type="number"
                  min="0"
                  max="16"
                  bind:value={eIOThreads}
                  class="tnum w-24 text-center font-medium"
                />
                <span class="text-xs text-muted-foreground"
                  >{eIOThreads > 0
                    ? t('vmDetail.iothreadsDedicated')
                    : t('vmDetail.iothreadsDisabled')}</span
                >
              </div>
            </SettingRow>
          {/if}
        </div>
      {:else if editTab === 'display' && !isContainerVm}
        <div class="space-y-3 pt-1">
          <SettingRow label={t('vmDetail.videoModelLabel')} helper={t('vmCreate.videoModelHelper')}>
            <select id="edit-video" bind:value={eVideoModel} class="input max-w-xs">
              <option value="virtio" disabled={!supports('video', 'virtio')}
                >{t('vmCreate.videoVirtio')}</option
              >
              <option value="qxl" disabled={!supports('video', 'qxl')}
                >{t('vmCreate.videoQxl')}{!supports('video', 'qxl')
                  ? ' — ' + unavailableReason('video', 'qxl')
                  : ''}</option
              >
              <option value="vga" disabled={!supports('video', 'vga')}
                >{t('vmCreate.videoVga')}</option
              >
              <option value="cirrus" disabled={!supports('video', 'cirrus')}>Cirrus</option>
              <option value="vmvga" disabled={!supports('video', 'vmvga')}>VMware SVGA II</option>
              <option value="bochs" disabled={!supports('video', 'bochs')}>Bochs Display</option>
              <option value="none">{t('vmCreate.serialOnly')}</option>
            </select>
          </SettingRow>

          <SettingRow
            label={t('vmDetail.accel3dLabel')}
            helper={capabilities.supports3D
              ? t('vmDetail.accel3dHelper')
              : t('vmDetail.accel3dUnavailable')}
          >
            <div class="flex flex-col gap-1 items-end">
              <Switch
                bind:checked={eAccel3D}
                disabled={!capabilities.supports3D || eVideoModel !== 'virtio'}
                ariaLabel={t('vmDetail.accel3dLabel')}
              />
              {#if capabilities.supports3D}
                <span class="text-[11px] text-muted-foreground font-mono">
                  {capabilities.gpuRenderNodes[0]}
                </span>
              {/if}
            </div>
          </SettingRow>

          <SettingRow label={t('vmCreate.audioDevice')} helper={t('vmCreate.audioDeviceHelper')}>
            <select bind:value={eAudioModel} class="input max-w-xs">
              {#each audioModels as m (m.value)}
                <option value={m.value} disabled={!supports('sound', m.value)}>
                  {m.label}{!supports('sound', m.value)
                    ? ' — ' + unavailableReason('sound', m.value)
                    : ''}
                </option>
              {/each}
            </select>
          </SettingRow>

          <SettingRow
            label={t('vmCreate.graphicsServerLabel')}
            helper={t(
              spiceUnavailable ? 'vmCreate.spiceUnavailable' : 'vmCreate.graphicsServerHelper'
            )}
          >
            <select
              bind:value={eGraphicsType}
              class="input max-w-xs"
              aria-label={t('vmCreate.graphicsServerLabel')}
            >
              <option value="both" disabled={spiceUnavailable}>{t('vmCreate.graphicsBoth')}</option>
              <option value="vnc">{t('vmCreate.graphicsVNC')}</option>
              <option value="spice" disabled={spiceUnavailable}
                >{t('vmCreate.graphicsSPICE')}</option
              >
              <option value="none">{t('vmCreate.graphicsNone')}</option>
            </select>
          </SettingRow>

          <SettingRow label={t('vmCreate.serialPort')} helper={t('vmCreate.serialPortHelper')}>
            <Switch bind:checked={eSerialPort} ariaLabel={t('vmCreate.serialPort')} />
          </SettingRow>

          <SettingRow label={t('vmCreate.watchdog')} helper={t('vmCreate.watchdogHelper')}>
            <Switch bind:checked={eWatchdog} ariaLabel={t('vmCreate.watchdog')} />
          </SettingRow>
        </div>
      {:else if editTab === 'boot' && !isContainerVm}
        <div class="space-y-3 pt-1">
          <SettingRow label={t('vmCreate.bootOrder')} helper={t('vmCreate.bootOrderHelper')}>
            <select id="edit-boot" bind:value={eBootOrder} class="input max-w-xs">
              {#each bootOrderOptions as opt (opt.value)}
                <option value={opt.value}>{opt.label}</option>
              {/each}
            </select>
          </SettingRow>

          <SettingRow label={t('vmDetail.chipset')} helper={t('vmDetail.chipsetLocked')}>
            <select
              id="edit-chipset"
              bind:value={eChipset}
              disabled
              class="input max-w-xs opacity-60"
            >
              <option value="q35">Q35 (PCIe)</option>
              <option value="i440fx">i440fx (PCI)</option>
            </select>
          </SettingRow>

          <SettingRow
            label={t('vmDetail.firmwareLabel')}
            helper={eChipset === 'i440fx'
              ? t('vmDetail.i440fxRequiresSeabios')
              : firmwareLocked
                ? t('vmDetail.firmwareLocked')
                : t('vmDetail.firmwareHelperDesc')}
          >
            <select
              id="edit-firmware"
              bind:value={eFirmware}
              disabled={eChipset === 'i440fx' || firmwareLocked}
              class="input max-w-xs {eChipset === 'i440fx' || firmwareLocked ? 'opacity-60' : ''}"
            >
              <option value="uefi">{t('vmDetail.uefiRecommended')}</option>
              <option value="seabios">{t('vmDetail.biosTraditional')}</option>
            </select>
          </SettingRow>

          {#if eFirmware === 'uefi'}
            <SettingRow
              label={t('vmDetail.secureBootLabel')}
              helper={firmwareLocked
                ? t('vmDetail.firmwareLocked')
                : t('vmCreate.secureBootHelper')}
            >
              <Switch
                bind:checked={eSecureBoot}
                disabled={firmwareLocked}
                ariaLabel={t('vmDetail.secureBootLabel')}
              />
            </SettingRow>

            <SettingRow label={t('vmDetail.tpm2')} helper={t('vmCreate.tpmHelper')}>
              <div class="flex items-center gap-3">
                <Switch bind:checked={eTPM} ariaLabel={t('vmDetail.tpm2')} />
                <select
                  bind:value={eTPMVersion}
                  disabled={!eTPM}
                  class="input !py-1 !text-xs w-28 {!eTPM ? 'opacity-50' : ''}"
                >
                  <option value="2.0">v2.0 (Win11)</option>
                  <option value="1.2">v1.2 (Legacy)</option>
                </select>
              </div>
            </SettingRow>
          {/if}
        </div>
      {:else if editTab === 'container' && isContainerVm}
        <div class="space-y-3 pt-1">
          <SettingRow label={t('vmCreate.privileged')} helper={t('vmCreate.privilegedHelper')}>
            <Switch
              bind:checked={ePrivileged}
              ariaLabel={t('vmCreate.privileged')}
              disabled={!auth.isAdmin()}
            />
          </SettingRow>

          <SettingRow label={t('vmCreate.nesting')} helper={t('vmCreate.nestingHelper')}>
            <Switch bind:checked={eNesting} ariaLabel={t('vmCreate.nesting')} />
          </SettingRow>

          <SettingRow
            label={t('vmCreate.gpuAcceleration')}
            helper={t('vmCreate.gpuAccelerationHelper')}
          >
            <Switch bind:checked={eGPU} ariaLabel={t('vmCreate.gpuAcceleration')} />
          </SettingRow>

          <SettingRow label={t('vmCreate.profiles')} helper={t('vmCreate.profilesHelper')}>
            <select id="edit-profiles" bind:value={eProfiles} multiple class="input h-28 max-w-xs">
              {#each incusProfiles as p (p)}
                <option value={p}>{p}</option>
              {/each}
            </select>
          </SettingRow>
        </div>
      {:else if editTab === 'os'}
        <div class="space-y-3 pt-1">
          <SettingRow label={t('vmDetail.osTypeLabel')} helper={t('vmCreate.guestOSFamilyHelper')}>
            <select id="edit-ostype" bind:value={eOSType} class="input max-w-xs">
              <option value="">{t('vmDetail.auto')}</option>
              <option value="linux">{t('vmDetail.linux')}</option>
              <option value="windows">{t('vmDetail.windows')}</option>
              <option value="freebsd">{t('vmDetail.freebsd')}</option>
              <option value="other">{t('vmDetail.other')}</option>
            </select>
          </SettingRow>

          <SettingRow
            label={t('vmDetail.osVersionLabel')}
            helper={t('vmCreate.guestOSVersionHelper')}
          >
            <Input
              id="edit-osver"
              bind:value={eOSVersion}
              placeholder="ubuntu24.04"
              class="max-w-xs"
            />
          </SettingRow>
        </div>
      {/if}
    </div>

    <div class="flex items-center justify-end gap-2 pt-4 mt-2 border-t border-border">
      <Button variant="outline" onclick={() => (hwEditing = false)} disabled={editSaving}>
        {t('common.cancel')}
      </Button>
      <Button onclick={saveEdit} disabled={editSaving || !!eRamIssue} class="min-w-[130px]">
        {#if editSaving}
          <Spinner size="sm" color="text-white" /> {t('vmDetail.saving')}
        {:else}
          <Icon name="check" size={14} class="mr-1.5" />
          {t('common.save')}
        {/if}
      </Button>
    </div>
  {:else}
    <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
      <!-- Cómputo -->
      <div class="rounded-xl border border-border bg-card/60 overflow-hidden flex flex-col">
        <div class="px-4 py-2.5 bg-muted/30 border-b border-border flex items-center gap-2">
          <Icon name="cpu" size={14} class="text-accent" />
          <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
            {t('vmCreate.compute')}
          </span>
        </div>
        <div class="divide-y divide-border/50 flex-1">
          {@render hwRow(
            'cpu',
            t('common.vcpu'),
            vm.vcpus ? `${vm.vcpus} vCPU` : t('common.noLimit'),
            'cpu',
            vm.vcpus ? `${vm.vcpus} cores` : '',
            true
          )}
          {@render hwRow(
            'activity',
            t('vmDetail.ramLabel'),
            vm.ram_mb
              ? `${vm.ram_mb} MB${vm.ram_mb >= 1024 ? ` (${(vm.ram_mb / 1024).toFixed(1)} GB)` : ''}`
              : t('common.noLimit'),
            'cpu',
            vm.ram_mb ? formatRAM(vm.ram_mb) : '',
            true
          )}
          {#if !isContainerVm}
            {@render hwRow(
              'settings',
              t('vmDetail.cpuMode'),
              vm.cpu_mode === 'custom' && vm.cpu_model
                ? `custom (${vm.cpu_model})`
                : vm.cpu_mode || 'host-passthrough',
              'cpu',
              vm.cpu_mode === 'host-passthrough' ? 'passthrough' : ''
            )}
            {#if vm.cpu_units && vm.cpu_units !== 1024}
              {@render hwRow(
                'gauge',
                t('vmDetail.cpuPriorityLabel'),
                vm.cpu_units === 512
                  ? t('vmDetail.cpuPriorityLow')
                  : vm.cpu_units === 2048
                    ? t('vmDetail.cpuPriorityHigh')
                    : `${vm.cpu_units} shares`,
                'cpu'
              )}
            {/if}
            {#if vm.kvm_hidden}
              {@render hwRow(
                'shield',
                t('vmDetail.kvmHidden'),
                t('vmDetail.kvmHiddenActive'),
                'cpu',
                'hidden'
              )}
            {/if}
            {#if vm.cpu_flags && vm.cpu_flags.length > 0}
              {@render hwRow('zap', t('vmDetail.cpuFlags'), vm.cpu_flags.join(', '), 'cpu')}
            {/if}
          {/if}
        </div>
      </div>

      <!-- Pantalla & Audio / Periféricos -->
      {#if !isContainerVm}
        <div class="rounded-xl border border-border bg-card/60 overflow-hidden flex flex-col">
          <div class="px-4 py-2.5 bg-muted/30 border-b border-border flex items-center gap-2">
            <Icon name="monitor" size={14} class="text-accent" />
            <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
              {t('vmCreate.graphicsAudio')}
            </span>
          </div>
          <div class="divide-y divide-border/50 flex-1">
            {@render hwRow(
              'monitor',
              t('vmDetail.video'),
              (vm.video_model || 'virtio').toUpperCase(),
              'display',
              vm.video_model || 'virtio',
              true
            )}
            {@render hwRow(
              'tv',
              t('vmCreate.graphicsServerLabel'),
              vm.graphics_type === 'vnc'
                ? t('vmCreate.graphicsVNC')
                : vm.graphics_type === 'spice'
                  ? t('vmCreate.graphicsSPICE')
                  : vm.graphics_type === 'none'
                    ? t('vmCreate.graphicsNone')
                    : t('vmCreate.graphicsBoth'),
              'display',
              vm.graphics_type === 'none' ? t('common.off') : vm.graphics_type || 'both',
              false,
              vm.graphics_type === 'none' ? 'muted' : 'accent'
            )}
            {@render hwRow(
              'volume-2',
              t('vmCreate.audioDevice'),
              !vm.audio_model || vm.audio_model === 'none'
                ? t('common.disabled')
                : vm.audio_model.toUpperCase(),
              'display',
              !vm.audio_model || vm.audio_model === 'none' ? t('common.off') : vm.audio_model,
              false,
              !vm.audio_model || vm.audio_model === 'none' ? 'muted' : 'accent'
            )}
            {@render hwRow(
              'terminal',
              t('vmCreate.serialPort'),
              vm.serial_port !== false
                ? `${t('common.enabled')} (ttyS0 PTY)`
                : t('common.disabled'),
              'display',
              vm.serial_port !== false ? t('common.on') : t('common.off'),
              vm.serial_port !== false,
              vm.serial_port !== false ? 'success' : 'muted'
            )}
            {@render hwRow(
              'shield',
              t('vmCreate.watchdog'),
              vm.watchdog_enabled ? t('vmDetail.watchdogModel') : t('common.disabled'),
              'display',
              vm.watchdog_enabled ? t('common.on') : t('common.off'),
              false,
              vm.watchdog_enabled ? 'success' : 'muted'
            )}
          </div>
        </div>

        <!-- Arranque & Seguridad -->
        <div class="rounded-xl border border-border bg-card/60 overflow-hidden flex flex-col">
          <div class="px-4 py-2.5 bg-muted/30 border-b border-border flex items-center gap-2">
            <Icon name="lock" size={14} class="text-accent" />
            <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
              {t('vmCreate.bootSecurity')}
            </span>
          </div>
          <div class="divide-y divide-border/50 flex-1">
            {@render hwRow(
              'play',
              t('vmCreate.bootOrder'),
              vm.boot_order === 'cdrom'
                ? t('vmCreate.bootOrderCdrom')
                : vm.boot_order === 'network'
                  ? t('vmCreate.bootOrderNetwork')
                  : t('vmCreate.bootOrderDisk'),
              'boot',
              vm.boot_order || 'disk',
              true
            )}
            {@render hwRow(
              'server',
              t('vmDetail.chipset'),
              vm.chipset || 'q35',
              'boot',
              vm.chipset || 'q35'
            )}
            {@render hwRow(
              'zap',
              t('vmDetail.bios'),
              vm.firmware === 'uefi' ? 'UEFI OVMF (x86_64)' : 'SeaBIOS (Legacy)',
              'boot',
              (vm.firmware || 'seabios').toUpperCase()
            )}
            {@render hwRow(
              'lock',
              t('vmDetail.secureBoot'),
              vm.secure_boot ? t('common.yes') : t('common.no'),
              'boot',
              vm.secure_boot ? t('common.yes') : t('common.no'),
              vm.secure_boot,
              vm.secure_boot ? 'success' : 'muted'
            )}
            {@render hwRow(
              'key',
              t('vmDetail.tpm'),
              vm.tpm_enabled ? `TPM ${vm.tpm_version || '2.0'} (swtpm)` : t('common.disabled'),
              'boot',
              vm.tpm_enabled ? t('common.on') : t('common.off'),
              vm.tpm_enabled,
              vm.tpm_enabled ? 'success' : 'muted'
            )}
          </div>
        </div>
      {:else}
        <!-- Contenedor Incus / LXC -->
        <div class="rounded-xl border border-border bg-card/60 overflow-hidden flex flex-col">
          <div class="px-4 py-2.5 bg-muted/30 border-b border-border flex items-center gap-2">
            <Icon name="box" size={14} class="text-accent" />
            <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
              Incus / LXC
            </span>
          </div>
          <div class="divide-y divide-border/50 flex-1">
            {@render hwRow(
              'shield',
              t('vmCreate.privileged'),
              vm.privileged ? t('vmDetail.privilegedRoot') : t('vmDetail.privilegedIsolated'),
              'container',
              vm.privileged ? t('common.yes') : t('common.no'),
              vm.privileged,
              vm.privileged ? 'success' : 'muted'
            )}
            {@render hwRow(
              'box',
              t('vmCreate.nesting'),
              vm.nesting ? t('vmDetail.nestingEnabled') : t('common.disabled'),
              'container',
              vm.nesting ? t('common.yes') : t('common.no'),
              vm.nesting,
              vm.nesting ? 'success' : 'muted'
            )}
            {@render hwRow(
              'cpu',
              t('vmCreate.gpuAcceleration'),
              vm.gpu ? t('vmDetail.gpuEnabled') : t('common.disabled'),
              'container',
              vm.gpu ? t('common.on') : t('common.off'),
              vm.gpu,
              vm.gpu ? 'success' : 'muted'
            )}
            {@render hwRow(
              'layers',
              t('vmCreate.profiles'),
              (vm.profiles || ['default']).join(', '),
              'container',
              `${(vm.profiles || ['default']).length} profiles`
            )}
          </div>
        </div>
      {/if}

      <!-- Sistema & Identidad -->
      <div class="rounded-xl border border-border bg-card/60 overflow-hidden flex flex-col">
        <div class="px-4 py-2.5 bg-muted/30 border-b border-border flex items-center gap-2">
          <Icon name="tag" size={14} class="text-accent" />
          <span class="text-xs font-semibold uppercase tracking-wider text-foreground">
            {t('vmCreate.general')}
          </span>
        </div>
        <div class="divide-y divide-border/50 flex-1">
          {@render hwRow('tag', t('common.name'), vm.name, 'general', '', true)}
          {@render hwRow(
            'layers',
            t('vmDetail.os'),
            vm.os_type
              ? `${vm.os_type}${vm.os_version ? ' (' + vm.os_version + ')' : ''}`
              : t('vmDetail.auto'),
            'os',
            vm.os_type || 'auto'
          )}
          {@render hwRow(
            'network',
            t('vmDetail.networkLabel'),
            vm.networks?.[0]?.network || vm.networks?.[0]?.bridge || 'default',
            'general',
            vm.networks?.[0]?.model || 'virtio'
          )}
          {@render hwRow(
            'power',
            t('vmCreate.startAtBoot'),
            vm.autostart ? t('vmDetail.autostart') : t('vmDetail.manual'),
            'general',
            vm.autostart ? 'yes' : 'no',
            vm.autostart
          )}
          <!-- Groups row with actual colored chips -->
          <div class="flex items-center justify-between gap-3 py-2.5 px-3.5">
            <div class="flex items-center gap-3 min-w-0">
              <div
                class="w-7 h-7 rounded-md flex items-center justify-center shrink-0 bg-muted text-muted-foreground"
              >
                <Icon name="tag" size={14} />
              </div>
              <div class="min-w-0">
                <p
                  class="text-[11px] font-medium text-muted-foreground uppercase tracking-wide leading-tight"
                >
                  {t('vmDetail.groupsLabel')}
                </p>
                <div class="flex flex-wrap items-center gap-1.5 mt-1">
                  {#if Array.isArray(vm.groups) && vm.groups.length > 0}
                    {#each vm.groups as gName (gName)}
                      {@const groupObj = groupsList.find((x) => x.name === gName)}
                      <span
                        class="text-xs px-2 py-0.5 rounded-full border font-medium"
                        style={groupObj?.color
                          ? `border-color: ${groupObj.color}50; color: ${groupObj.color}; background-color: ${groupObj.color}15`
                          : 'border-border bg-muted text-muted-foreground'}
                      >
                        {gName}
                      </span>
                    {/each}
                  {:else}
                    <span class="text-xs text-muted-foreground">{t('vmDetail.noGroups')}</span>
                  {/if}
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  {/if}
</BlockCard>
