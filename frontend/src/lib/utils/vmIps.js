/**
 * All IPv4 addresses of a VM/container, in display order. Containers with
 * several NICs expose one IP per interface (vm.ips); older payloads only
 * carried the primary (vm.ip). Falls back gracefully to that.
 */
export function vmIps(vm) {
  if (vm?.ips?.length) return vm.ips;
  return vm?.ip ? [vm.ip] : [];
}

const HTTPS_PORTS = new Set(['443', '8006', '8443', '9443']);

/**
 * Address of the app in an instance, from its IP and the ":port/path" the
 * server keeps. Empty without an IP or when the app has no web (port 22).
 */
export function appUrl(ip, path) {
  const m = /^(?::(\d+))?(\/.*)?$/.exec(path || '');
  if (!ip || !path || !m || m[1] === '22') return '';
  const host = ip.includes(':') ? `[${ip}]` : ip;
  return `${HTTPS_PORTS.has(m[1]) ? 'https' : 'http'}://${host}${m[1] ? ':' + m[1] : ''}${m[2] || '/'}`;
}
