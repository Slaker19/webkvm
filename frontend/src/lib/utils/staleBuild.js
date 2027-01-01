/**
 * An update of the server replaces every page file with a new name, so a tab
 * that was already open asks for files that are gone. Only loading the panel
 * again brings the new names; trying the same file once more never works.
 */
export function entryScript(html) {
  return html.match(/<script[^>]+src="([^"]*\/assets\/[^"]+\.js)"/)?.[1] || '';
}

/** Whether the server now serves another build than the one in this tab. */
export async function serverHasNewBuild(
  doc = document,
  load = () => fetch('/', { cache: 'no-store' })
) {
  const mine = doc.querySelector('script[src*="/assets/"]')?.getAttribute('src') || '';
  if (!mine) return false;
  try {
    const res = await load();
    if (!res.ok) return false;
    const current = entryScript(await res.text());
    return !!current && current !== mine;
  } catch {
    return false;
  }
}
