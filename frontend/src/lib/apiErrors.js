import { t } from './i18n.svelte.js';

const API_ERROR_KEYS = {
  invalid_password: 'apiErrors.invalidPassword',
  invalid_2fa_code: 'apiErrors.invalid2FACode',
  invalid_totp_code: 'apiErrors.invalidTOTPCode',
  quota_exceeded_after_import: 'apiErrors.quotaExceededAfterImport',
  quota_exceeded_after_materialization: 'apiErrors.quotaExceededAfterMaterialization',
  system_media_protected: 'apiErrors.systemMediaProtected',
  pacemaker_managed: 'apiErrors.pacemakerManaged',
  name_conflict: 'apiErrors.nodeExists',
  invalid_name: 'apiErrors.invalidName',
  local_node: 'apiErrors.localNode',
  install_in_progress: 'apiErrors.installInProgress',
  reserved_name: 'apiErrors.reservedName',
  invalid_uri: 'apiErrors.invalidUri',
  invalid_ui_url: 'apiErrors.invalidUiUrl',
  incus_revoke_failed: 'apiErrors.incusRevokeFailed',
  incus_healing_blocked: 'apiErrors.incusHealingBlocked',
  // RAM rule (backend/internal/api/vm_ram.go, utils/ramValidation.js).
  ram_below_minimum: 'apiErrors.ramBelowMinimum',
  ram_below_floor: 'apiErrors.ramBelowFloor',
  min_ram_above_ram: 'apiErrors.minRamAboveRam',
  ram_exceeds_host: 'apiErrors.ramExceedsHost',
  token_scope: 'apiErrors.tokenScope',
  vm_disks_busy: 'apiErrors.vmDisksBusy',
  disk_used_by_vms: 'apiErrors.diskUsedByVms',
  disk_in_use: 'apiErrors.diskInUse',
  mount_exists: 'apiErrors.mountExists',
  target_busy: 'apiErrors.targetBusy',
  share_down: 'apiErrors.shareDown',
  volumes_fixed: 'apiErrors.volumesFixed',
  vlan_unaware: 'apiErrors.vlanUnaware',
  pool_source_in_use: 'apiErrors.poolSourceInUse',
  network_stopped: 'apiErrors.networkStopped',
  network_not_at_boot: 'apiErrors.networkNotAtBoot',
  network_of_host: 'apiErrors.networkOfHost',
  network_of_omv: 'apiErrors.networkOfOmv',
  network_subnet_in_use: 'apiErrors.networkSubnetInUse',
  cdrom_locked: 'apiErrors.cdromLocked',
  no_network: 'apiErrors.noNetwork',
  firmware_running: 'vmDetail.firmwareLocked',
  secure_boot_needs_uefi: 'apiErrors.secureBootNeedsUefi',
  target_not_found: 'apiErrors.targetNotFound',
  vm_autostarts: 'apiErrors.vmAutostarts',
  vm_expired: 'vmDetail.expiryPassed',
  vm_is_template: 'apiErrors.vmIsTemplate',
  vm_being_created: 'apiErrors.vmBeingCreated',
  vm_has_snapshots: 'apiErrors.vmHasSnapshots',
  snapshot_has_children: 'apiErrors.snapshotHasChildren',
  snapshot_has_dependents: 'apiErrors.snapshotHasDependents',
  vm_protected: 'apiErrors.vmProtected',
  invalid_expiry: 'apiErrors.invalidExpiry',
  expiry_local_only: 'apiErrors.expiryLocalOnly',
  expiry_ha_managed: 'apiErrors.expiryHaManaged',
  guestfs_missing: 'apiErrors.guestfsMissing',
  no_filesystem: 'apiErrors.noFilesystem',
  browse_unsupported: 'apiErrors.browseUnsupported',
  path_not_found: 'apiErrors.pathNotFound',
  browse_no_space: 'apiErrors.browseNoSpace',
  backup_passphrase: 'apiErrors.backupPassphrase',
  backup_no_key: 'apiErrors.backupNoKey',
  backup_file_missing: 'apiErrors.backupFileMissing',
  browse_busy: 'apiErrors.browseBusy',
  browse_closed: 'apiErrors.browseClosed',
  existing_disk_in_use: 'vmCreate.existingDiskInUse',
  spice_unavailable: 'vmCreate.spiceUnavailable',
};

// Typed errors of the remote-node / Incus-cluster surface: translated
// everywhere so a raw backend sentence never reaches the user.
const REMOTE_CODES = new Set([
  'node_unreachable',
  'node_timeout',
  'ssh_auth_denied',
  'host_key_unpinned',
  'host_key_changed',
  'node_disabled',
  'transport_unsupported',
  'no_key',
  'libvirt_unavailable',
  'remote_unsupported',
  'invalid_hv',
  'vm_not_running',
  'ticket_scope',
  'console_busy',
  'console_forward_denied',
  'incus_only',
  'member_not_found',
  'member_offline',
  'needs_stop',
  'same_member',
  'not_clustered',
  'invalid_bridge',
  // Create-on-node media (ISO / existing disk from the node's own pools).
  'cloud_init_remote_unsupported',
  'invalid_media_name',
  'media_not_found',
  'media_ambiguous',
  'existing_disk_not_found',
  'existing_disk_pool_invalid',
  'node_storage_unavailable',
  // Volume listing of one pool (inactive / missing / unreadable).
  'pool_inactive',
  'pool_not_found',
  'volumes_unavailable',
]);

export function backupFailure(message) {
  if (!message) return message;
  const key = message.includes('thaw guest filesystems:')
    ? 'thawFailed'
    : message.includes('not enough free space to copy the disks')
      ? 'liveCopyNoSpace'
      : message.includes('not enough free space on target')
        ? 'diskFull'
        : message.includes('restore requires zstd')
          ? 'missingZstd'
          : message.includes('libvirt would wait for its storage')
            ? 'stopNeedsStorage'
            : message.includes('storage does not answer')
              ? 'storageDown'
              : message.includes('cannot determine whether other disks')
                ? 'clonesUnchecked'
                : null;
  return key ? t('apiErrors.' + key) + ' ' + message : message;
}

// importWarning translates what the server says it could not restore.
export function importWarning(message) {
  const snapshots = /^snapshots not restored: (.+)$/.exec(message);
  if (snapshots) return t('backup.snapshotsNotRestored', { snapshots: snapshots[1] });
  const layer = /^the archive lacks (.+), a layer of the disk/.exec(message);
  if (layer) return t('backup.layerMissing', { layer: layer[1] });
  return message;
}

export function localizedApiErrorMessage(data, fallback = 'Request failed') {
  if (
    data?.code === 'migration_location_unknown' &&
    data.warning === 'residual_definition' &&
    data.running_node &&
    data.residual_node
  )
    return t('apiErrors.residual', { active: data.running_node, inactive: data.residual_node });
  if (data?.code === 'vm_has_linked_clones')
    return t('apiErrors.vmHasLinkedClones', { clones: data.error.split(': ').pop() });
  if (data?.code === 'snapshot_parent_first')
    return t('apiErrors.snapshotParentFirst', { name: data.error.split(': ').pop() });
  if (typeof data?.error === 'string' && backupFailure(data.error) !== data.error)
    return backupFailure(data.error);
  if (REMOTE_CODES.has(data?.code)) {
    const key = `remote.errors.${data.code}`;
    const out = t(key);
    if (out !== key) return out;
  }
  const key = Object.hasOwn(API_ERROR_KEYS, data?.code) ? API_ERROR_KEYS[data.code] : null;
  return key ? t(key, { path: data.path, vms: data.vms?.join?.(', ') }) : data?.error || fallback;
}
