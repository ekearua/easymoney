(() => {
  const layout = document.querySelector('[data-admin-layout]');
  const sidebar = document.querySelector('[data-admin-sidebar]');
  const openButton = document.querySelector('[data-admin-menu-open]');
  const closeButton = document.querySelector('.admin-sidebar-close');
  const overlay = document.querySelector('.admin-sidebar-overlay');
  if (!layout || !sidebar || !openButton) return;

  const mobile = window.matchMedia('(max-width: 899px)');
  let isOpen = false;
  let focusMainAfterSwap = false;

  const readStored = (key) => {
    try { return window.localStorage.getItem(key); } catch { return null; }
  };
  const writeStored = (key, value) => {
    try { window.localStorage.setItem(key, value); } catch { /* storage disabled */ }
  };

  const focusable = () => Array.from(sidebar.querySelectorAll(
    'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
  )).filter((element) => !element.hasAttribute('hidden') && element.offsetParent !== null);

  const syncInert = () => {
    if (mobile.matches && layout.classList.contains('admin-menu-ready')) {
      if (isOpen) sidebar.removeAttribute('inert');
      else sidebar.setAttribute('inert', '');
    } else {
      sidebar.removeAttribute('inert');
    }
  };

  const openMenu = () => {
    if (!mobile.matches) return;
    isOpen = true;
    layout.classList.add('admin-menu-ready', 'admin-menu-open');
    document.body.classList.add('admin-menu-open');
    openButton.setAttribute('aria-expanded', 'true');
    syncInert();
    if (closeButton) closeButton.focus();
  };

  const closeMenu = (returnFocus = true) => {
    if (!isOpen) return;
    isOpen = false;
    layout.classList.remove('admin-menu-open');
    document.body.classList.remove('admin-menu-open');
    openButton.setAttribute('aria-expanded', 'false');
    syncInert();
    if (returnFocus) openButton.focus();
  };

  const syncActiveNav = () => {
    const path = window.location.pathname;
    const search = window.location.search;
    document.querySelectorAll('.sidebar-link').forEach((link) => {
      const candidates = [link.getAttribute('href'), ...(link.dataset.navAlias || '').split(/\s+/)]
        .filter(Boolean);
      const active = candidates.includes(path);
      link.classList.toggle('active', active);
      if (active) {
        link.setAttribute('aria-current', 'page');
        const section = link.closest('details[data-sidebar-section]');
        if (section && !section.open) {
          section.open = true;
          writeStored(`faya-admin:${section.dataset.sidebarSection}`, 'open');
        }
      } else {
        link.removeAttribute('aria-current');
      }
    });
    // Filter tabs are persistent (outside <main>), so their server-rendered
    // aria-current goes stale after a boosted swap; resync from the URL.
    document.querySelectorAll('.admin-filter-link').forEach((link) => {
      const href = link.getAttribute('href') || '';
      let active = false;
      try {
        const url = new URL(href, window.location.origin);
        active = url.pathname + url.search === path + search;
      } catch { active = href === path + search; }
      if (active) link.setAttribute('aria-current', 'page');
      else link.removeAttribute('aria-current');
    });
  };

  document.querySelectorAll('details[data-sidebar-section]').forEach((section) => {
    const key = `faya-admin:${section.dataset.sidebarSection}`;
    const stored = readStored(key);
    if (stored !== null) section.open = stored === 'open';
    section.addEventListener('toggle', () => writeStored(key, section.open ? 'open' : 'closed'));
  });
  syncActiveNav();

  const announce = (message) => {
    const region = document.querySelector('[data-admin-announcer]');
    if (!region) return;
    region.textContent = '';
    window.requestAnimationFrame(() => { region.textContent = message; });
  };

  const updateDocumentTitle = (main) => {
    const heading = main.querySelector('h1');
    if (!heading) return;
    const suffix = document.title.includes(' · ') ? document.title.split(' · ').pop() : '';
    const next = heading.textContent.trim();
    document.title = suffix ? `${next} · ${suffix}` : next;
    announce(`${next} loaded`);
  };

  document.body.addEventListener('htmx:afterSwap', (event) => {
    const swapped = event.detail && event.detail.target;
    // Filter tabs and sidebar links can live outside the swapped region
    // (the payments list swaps only #payments-list), so resync their
    // active state on every swap, not just main swaps.
    syncActiveNav();
    if (!swapped || swapped.tagName !== 'MAIN') return;
    const main = document.querySelector('main');
    if (!main) return;
    // Keep htmx history scoped to the page region so the sidebar DOM (and its
    // listeners and collapsed state) survives Back and Forward.
    main.setAttribute('hx-history-elt', '');
    syncActiveNav();
    updateDocumentTitle(main);
    window.fayaEnhanceDatePickers?.(main);
    if (focusMainAfterSwap) {
      closeMenu(false);
      focusMainAfterSwap = false;
      const heading = main.querySelector('h1');
      heading?.setAttribute('tabindex', '-1');
      heading?.focus({ preventScroll: true });
    }
    window.scrollTo({ top: 0, behavior: 'auto' });
  });

  document.body.addEventListener('htmx:historyRestore', () => {
    const main = document.querySelector('main');
    if (!main) return;
    // htmx restores the cached inner HTML into the current <main>, so a
    // page-specific class (metrics uses one) has to come back with it.
    const marker = main.querySelector('[data-admin-page-class]');
    main.className = marker ? marker.getAttribute('data-admin-page-class') : 'admin-main';
    main.setAttribute('hx-history-elt', '');
    closeMenu(false);
    syncActiveNav();
    updateDocumentTitle(main);
    window.fayaEnhanceDatePickers?.(main);
  });

  openButton.addEventListener('click', openMenu);
  closeButton?.addEventListener('click', () => closeMenu());
  overlay?.addEventListener('click', () => closeMenu());

  sidebar.querySelectorAll('a[href]').forEach((link) => {
    link.addEventListener('click', () => {
      if (window.htmx) {
        // Let htmx finish the navigation before the drawer is made inert.
        focusMainAfterSwap = mobile.matches;
        return;
      }
      closeMenu(false);
    });
  });

  document.addEventListener('keydown', (event) => {
    if (!isOpen) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      closeMenu();
      return;
    }
    if (event.key !== 'Tab') return;
    const items = focusable();
    if (items.length === 0) return;
    const first = items[0];
    const last = items[items.length - 1];
    if (event.shiftKey && document.activeElement === first) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && document.activeElement === last) {
      event.preventDefault();
      first.focus();
    }
  });

  const syncViewport = () => {
    layout.classList.add('admin-menu-ready');
    if (!mobile.matches) closeMenu(false);
    syncInert();
  };
  if (typeof mobile.addEventListener === 'function') mobile.addEventListener('change', syncViewport);
  else mobile.addListener(syncViewport);
  syncViewport();
})();
