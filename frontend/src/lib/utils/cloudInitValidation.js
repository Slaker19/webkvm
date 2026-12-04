export const SYSTEM_RESERVED_USERS = new Set([
  'root',
  'daemon',
  'bin',
  'sys',
  'sync',
  'games',
  'man',
  'lp',
  'mail',
  'news',
  'uucp',
  'proxy',
  'www-data',
  'backup',
  'list',
  'irc',
  '_apt',
  'nobody',
  'systemd-network',
  'systemd-timesync',
  'dhcpcd',
  'messagebus',
  'syslog',
  'systemd-resolve',
  'uuidd',
  'tss',
  'sshd',
  'pollinate',
  'tcpdump',
  'landscape',
  'fwupd-refresh',
  'polkitd',
  'sudo',
  'adm',
  'admin',
]);

/**
 * Checks whether a given username is a reserved Linux system group/user.
 * @param {string} username
 * @returns {boolean}
 */
export function isSystemReservedUser(username) {
  if (!username) return false;
  return SYSTEM_RESERVED_USERS.has(username.trim().toLowerCase());
}

export function getCloudInitPasswordErrorKey(password) {
  if (!password) return 'vmCreate.ciPasswordRequired';
  const length = [...password].length;
  if (length < 6) return 'vmCreate.ciPasswordMin';
  if (length > 64) return 'vmCreate.ciPasswordMax';
  return '';
}

/**
 * Validates cloud-init credentials and returns an i18n translation key, or '' if valid.
 *
 * @param {Object} options
 * @param {boolean} options.enabled - whether cloud-init is active
 * @param {'vm'|'container'|'cloudinit'|string} options.instanceType
 * @param {string} [options.user]
 * @param {string} [options.password]
 * @returns {string}
 */
export function getCloudInitErrorKey({ enabled, instanceType, user, password }) {
  if (!enabled && instanceType !== 'cloudinit') {
    return '';
  }

  const trimmedUser = (user || '').trim();
  const isContainer = instanceType === 'container';
  const isCloudInit = instanceType === 'cloudinit';

  if (isContainer || isCloudInit) {
    const passwordError = getCloudInitPasswordErrorKey(password);
    if (passwordError) return passwordError;
    if (trimmedUser && isSystemReservedUser(trimmedUser)) {
      return 'vmCreate.ciUserReserved';
    }
    return '';
  }

  // Regular KVM VM with cloud-init
  if (!trimmedUser) {
    return 'vmCreate.ciUserRequired';
  }
  if (isSystemReservedUser(trimmedUser)) {
    return 'vmCreate.ciUserReserved';
  }
  return getCloudInitPasswordErrorKey(password);
}
