<script>
  /**
   * Layout — sidebar + top bar + main area.
   *
   * The top bar keeps a single line with:
   *   - the current page title (from viewNames below),
   *   - a small connection-status pill (live SSE state),
   *   - the global command-palette trigger on the right.
   *
   * The <title> is updated on every route change so the browser tab
   * matches what the user is looking at. Without that, the tab
   * would always read the static index.html title.
   */
  import { tick } from 'svelte';
  import { auth } from '../stores/auth.svelte.js';
  import { events } from '../stores/events.svelte.js';
  import { getRoute } from '../router.svelte.js';
  import { t } from '../i18n.svelte.js';
  import Sidebar from './Sidebar.svelte';
  import Icon from './Icon.svelte';
  import Avatar from './Avatar.svelte';
  import TaskDrawer from './TaskDrawer.svelte';
  import { theme, cycleTheme } from '../stores/theme.svelte.js';
  import { SITE_NAME } from '../brand.js';
  import { sidebarMode, cycleSidebarMode } from '../stores/sidebarMode.svelte.js';

  const isMac =
    typeof navigator !== 'undefined' &&
    /mac/i.test(
      navigator.userAgentData?.platform || navigator.platform || navigator.userAgent || ''
    );

  let { children } = $props();

  const route = $derived(getRoute());

  let mobileNavOpen = $state(false);
  let menuButtonEl = $state(null);
  let drawerEl = $state(null);

  const FOCUSABLE =
    'a[href], button:not([disabled]), input:not([disabled]), select, textarea, [tabindex]:not([tabindex="-1"])';

  async function openMobileNav() {
    mobileNavOpen = true;
    await tick();
    drawerEl?.querySelector(FOCUSABLE)?.focus();
  }

  async function closeMobileNav() {
    mobileNavOpen = false;
    await tick();
    menuButtonEl?.focus();
  }

  // Escape closes the drawer, and Tab stays inside it while it is open:
  // without both, a keyboard user gets stuck behind the backdrop.
  function onWindowKeydown(e) {
    if (!mobileNavOpen) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      void closeMobileNav();
      return;
    }
    if (e.key !== 'Tab' || !drawerEl) return;
    if (
      [...document.querySelectorAll('[role="dialog"]')].some(
        (d) => d !== drawerEl && !drawerEl.contains(d)
      )
    ) {
      return;
    }
    const items = [...drawerEl.querySelectorAll(FOCUSABLE)].filter(
      (el) => el.offsetParent !== null
    );
    if (items.length === 0) return;
    const first = items[0];
    const last = items[items.length - 1];
    if (e.shiftKey && document.activeElement === first) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault();
      first.focus();
    }
  }

  const sidebarModeLabelKey = {
    full: 'layout.sidebarFull',
    rail: 'layout.sidebarRail',
    hover: 'layout.sidebarHover',
  };
  // Short labels for the header toggle button itself (the long
  // descriptions above are for the tooltip/aria-label only).
  const sidebarModeShortKey = {
    full: 'layout.sidebarFullShort',
    rail: 'layout.sidebarRailShort',
    hover: 'layout.sidebarHoverShort',
  };

  const viewNames = {
    vms: () => t('vms.title'),
    'vms-new': () => t('vms.create'),
    'vm-detail': () => t('vmDetail.overview'),
    storage: () => t('storage.title'),
    networks: () => t('networks.title'),
    users: () => t('users.title'),
    nodes: () => t('nodes.title'),
    snapshots: () => t('snapshots.title'),
    backup: () => t('backup.title'),
    firewall: () => t('firewall.title'),
    settings: () => t('settings.title'),
    status: () => t('nav.systemStatus'),
    account: () => t('account.title'),
    migration: () => t('nav.migration'),
    // Same labels as the sidebar entries, so the top bar never falls
    // back to the bare brand name on these pages.
    apps: () => t('nav.apps'),
    images: () => t('nav.images'),
    media: () => t('nav.media'),
    audit: () => t('nav.audit'),
    multiview: () => t('nav.multiview'),
    'host-console': () => t('nav.hostTerminal'),
    'not-found': () => t('common.notFound'),
    'access-denied': () => t('common.accessDenied'),
  };

  const title = $derived((viewNames[route.name] || (() => SITE_NAME))());

  // Sync the document title with the current route so browser tabs
  // and history entries are accurate. " · " separates the page from
  // the brand (matches GitHub / Linear / Proxmox style).
  $effect(() => {
    if (typeof document !== 'undefined') {
      document.title = route.name === 'vms' ? SITE_NAME : `${title} · ${SITE_NAME}`;
    }
  });

  // Close mobile nav on route change.
  $effect(() => {
    void route.name;
    mobileNavOpen = false;
  });

  // Reset scroll on route change. #main (not window) is what scrolls,
  // so a lingering deep scroll position from the previous page (e.g.
  // a long DataTable) could make a freshly-mounted page look wrong or,
  // combined with a slow re-render, make navigation look like it did
  // nothing at all.
  $effect(() => {
    void route.name;
    document.getElementById('main')?.scrollTo(0, 0);
  });
</script>

<svelte:window onkeydown={onWindowKeydown} />

<a
  href="#main"
  class="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 focus:px-3 focus:py-1.5 focus:rounded focus:bg-primary-strong focus:text-primary-foreground focus:shadow"
>
  {t('layout.skip')}
</a>

<div class="flex h-screen overflow-hidden bg-background text-foreground">
  <!-- Desktop sidebar -->
  <div
    class="hidden md:flex shrink-0 relative h-full"
    style="width: {sidebarMode.value === 'full' ? '224px' : '56px'}"
  >
    <Sidebar mode={sidebarMode.value} />
  </div>

  <!-- Mobile drawer -->
  {#if mobileNavOpen}
    <button
      type="button"
      aria-label={t('layout.closeMenu')}
      onclick={() => void closeMobileNav()}
      class="md:hidden fixed inset-0 z-40 bg-black/50"
    ></button>
    <div
      id="mobile-nav-drawer"
      bind:this={drawerEl}
      role="dialog"
      aria-modal="true"
      aria-label={t('layout.navLabel')}
      class="md:hidden fixed inset-y-0 left-0 z-50 shadow-2xl"
    >
      <Sidebar onNavigate={() => void closeMobileNav()} />
    </div>
  {/if}

  <div class="flex-1 flex flex-col overflow-hidden">
    <header
      class="h-12 border-b border-border flex items-center justify-between px-4 sm:px-6 shrink-0 gap-3"
    >
      <div class="flex items-center gap-3 min-w-0 flex-1">
        <button
          type="button"
          bind:this={menuButtonEl}
          onclick={() => void openMobileNav()}
          class="md:hidden -ml-1 p-1.5 text-muted-foreground hover:text-foreground rounded"
          aria-label={t('layout.openMenu')}
          aria-expanded={mobileNavOpen}
          aria-controls="mobile-nav-drawer"
        >
          <Icon name="menu" size={18} />
        </button>
        <span class="text-sm font-medium truncate min-w-0">{title}</span>

        {#if events.reconnecting}
          <span
            class="hidden sm:inline-flex items-center gap-1.5 text-xs text-warning border border-warning/30 bg-warning/10 rounded-full px-2 py-0.5"
            role="status"
            aria-live="polite"
          >
            <span class="w-1.5 h-1.5 rounded-full bg-warning animate-pulse"></span>
            {t('layout.reconnecting')}
          </span>
        {:else if !events.connected}
          <span
            class="hidden sm:inline-flex items-center gap-1.5 text-xs text-muted-foreground border border-border rounded-full px-2 py-0.5"
            role="status"
            aria-live="polite"
          >
            <span class="w-1.5 h-1.5 rounded-full bg-muted-foreground"></span>
            {t('layout.offline')}
          </span>
        {/if}
      </div>

      <div class="flex items-center gap-1.5 sm:gap-2 shrink-0">
        <button
          onclick={cycleSidebarMode}
          class="hidden md:flex items-center gap-1.5 px-2 py-1.5 text-muted-foreground hover:text-foreground hover:bg-muted rounded-md transition-colors"
          title={t('layout.toggleSidebar', { mode: t(sidebarModeLabelKey[sidebarMode.value]) })}
          aria-label={t('layout.toggleSidebar', {
            mode: t(sidebarModeLabelKey[sidebarMode.value]),
          })}
        >
          <Icon name="panelLeft" size={16} />
          <span class="text-xs font-medium">{t(sidebarModeShortKey[sidebarMode.value])}</span>
        </button>

        <button
          onclick={cycleTheme}
          class="flex items-center gap-1 px-2 py-1.5 text-muted-foreground hover:text-foreground hover:bg-muted rounded-md transition-colors"
          title={t('theme.toggle', { current: t(`theme.${theme.mode}`) })}
          aria-label={t('theme.toggle', { current: t(`theme.${theme.mode}`) })}
        >
          {#if theme.mode === 'light'}
            <Icon name="sun" size={15} />
          {:else if theme.mode === 'oled'}
            <Icon name="sparkles" size={15} />
          {:else}
            <Icon name="moon" size={15} />
          {/if}
          <span class="hidden xl:inline text-xs whitespace-nowrap">{t(`theme.${theme.mode}`)}</span>
        </button>

        <button
          onclick={() => window.dispatchEvent(new CustomEvent('open-command-palette'))}
          class="flex items-center gap-2 text-xs text-muted-foreground hover:text-foreground transition-colors px-2 py-1 rounded border border-border hover:border-border-hover"
          aria-label={t('layout.openPalette')}
        >
          <Icon name="search" size={14} />
          <span class="hidden sm:inline">{t('nav.search')}</span>
          <kbd
            class="hidden md:inline [@media(pointer:coarse)]:hidden text-[10px] font-mono px-1 py-0.5 rounded bg-muted text-muted-foreground"
            >{isMac ? '⌘K' : 'Ctrl+K'}</kbd
          >
        </button>

        <span class="hidden md:flex items-center gap-2 text-sm text-muted-foreground px-1.5">
          <Avatar src={auth.avatar} name={auth.user} size={22} />
          <span class="truncate max-w-[120px]">{auth.user}</span>
        </span>

        <button
          onclick={() => auth.logout()}
          class="flex items-center gap-1.5 text-xs text-muted-foreground hover:text-destructive transition-colors px-2 py-1 rounded-md hover:bg-destructive/10"
          aria-label={t('layout.logOut')}
        >
          <Icon name="logOut" size={14} />
          <span class="hidden sm:inline">{t('layout.logOut')}</span>
        </button>
      </div>
    </header>

    <main
      id="main"
      tabindex="-1"
      class="flex-1 min-h-0 overflow-y-auto flex flex-col focus:outline-none"
    >
      {#if children}
        {@render children()}
      {/if}
    </main>

    <!-- Dockable Bottom Task Drawer (Ctrl+J / ⌘J) -->
    <TaskDrawer />
  </div>
</div>
