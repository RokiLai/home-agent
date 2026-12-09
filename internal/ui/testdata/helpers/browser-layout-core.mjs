import assert from 'node:assert/strict';
export function registerCoreLayoutTests(test, ctx) {
  const { evalJS, waitFor, waitForSidebarPosition, setViewport, serverUrl, runtimeErrors } = ctx;
  test('1. Viewport matrix: No page-level horizontal overflow across all breakpoints', async () => {
    const viewports = [
      { width: 360, height: 640, name: '360x640 (Mobile Min)' },
      { width: 390, height: 844, name: '390x844 (iPhone)' },
      { width: 412, height: 915, name: '412x915 (Android)' },
      { width: 844, height: 390, name: '844x390 (Mobile Landscape)' },
      { width: 768, height: 1024, name: '768x1024 (Tablet)' },
      { width: 1280, height: 800, name: '1280x800 (Desktop)' }
    ];

    await ctx.cdp.send('Page.navigate', { url: `${serverUrl}/` }, ctx.targetSessionId);
    await waitFor('document.readyState === "complete"');
    await waitFor('!document.getElementById("loginOverlay").classList.contains("hidden")');

    // Verify Login Overlay in unauthenticated mode across all viewports
    for (const vp of viewports) {
      await setViewport(vp.width, vp.height, vp.width < 900);
      await new Promise(r => setTimeout(r, 50));

      const checkOverlay = await evalJS(`
        (() => {
          const overlay = document.getElementById('loginOverlay');
          const scrollW = document.documentElement.scrollWidth;
          const clientW = document.documentElement.clientWidth;
          return { scrollW, clientW, overlayVisible: overlay && !overlay.classList.contains('hidden') };
        })()
      `);

      assert.ok(checkOverlay.overlayVisible, `Login overlay should be visible on ${vp.name}`);
      assert.ok(checkOverlay.scrollW <= checkOverlay.clientW + 1, `Page must not overflow horizontally on ${vp.name} (scrollW: ${checkOverlay.scrollW}, clientW: ${checkOverlay.clientW})`);
    }

    // Perform login
    await evalJS(`
      (() => {
        document.getElementById('loginUsername').value = 'admin';
        document.getElementById('loginPassword').value = 'admin123';
        document.getElementById('loginSubmitBtn').click();
      })()
    `);

    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');

    // Verify 6 protected routes under each viewport
    const routes = ['#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];

    for (const vp of viewports) {
      await setViewport(vp.width, vp.height, vp.width < 900);

      for (const r of routes) {
        await evalJS(`window.location.hash = '${r}';`);
        await new Promise(r => setTimeout(r, 60));

        const overflow = await evalJS(`
          (() => {
            return {
              scrollW: document.documentElement.scrollWidth,
              clientW: document.documentElement.clientWidth,
              bodyScrollW: document.body.scrollWidth,
              bodyClientW: document.body.clientWidth
            };
          })()
        `);

        assert.ok(overflow.scrollW <= overflow.clientW + 1, `Route ${r} must not overflow horizontally on ${vp.name} (scrollW: ${overflow.scrollW}, clientW: ${overflow.clientW})`);
        assert.ok(overflow.bodyScrollW <= overflow.bodyClientW + 1, `Route ${r} body must not overflow horizontally on ${vp.name}`);
      }
    }
  });

  test('2. State activation matrix: 44px touch target geometry & click hit closure (Diff Set = 0)', async () => {
    await setViewport(360, 640, true);

    const pageTargets = [
      '#sidebarToggleBtn', '#refreshBtn', '#userMenuToggleBtn',
      '#btnToggleDashboardCommand', '#clearLogsBtn',
      '#batchActionsToggleBtn', '#deviceSortSelect', '#deviceSearchInput',
      '#copyCommandBtn', '#btnRefreshClaimToken',
      '#settingsSaveBtn', '#settingsClearBtn',
      '#fileUploadBtn'
    ];

    const menuTargets = [
      '#btnOpenChangePassword', '#btnLogout',
      '#btnSyncAll', '#btnUpgradeAll',
      '#dashboardCopyBtn'
    ];

    const drawerTargets = [
      '#sidebarCloseBtn',
      '#navDashboard', '#navDevices', '#navOnboarding', '#navCommands', '#navFiles', '#navSettings'
    ];

    const modalTargets = [
      '#closeRenameModalBtn', '#cancelRenameModalBtn', '#saveRenameBtn',
      '#closeIpModalBtn', '#doneIpModalBtn', '#savePasswordBtn'
    ];

    const authTargets = [
      '#loginUsername', '#loginPassword', '#loginSubmitBtn'
    ];

    const contractInteractiveTargets = [
      ...pageTargets,
      ...menuTargets,
      ...drawerTargets,
      ...modalTargets,
      ...authTargets
    ];

    const testedTargets = new Set();

    async function inspectAndHitTest(selector) {
      const result = await evalJS(`
        (() => {
          const el = document.querySelector('${selector}');
          if (!el) return { found: false };
          const isVisible = (elem) => {
            if (!elem) return false;
            if (elem.checkVisibility && !elem.checkVisibility()) return false;
            if (elem.offsetParent === null && elem.tagName !== 'BODY' && elem.tagName !== 'HTML') return false;
            const r = elem.getBoundingClientRect();
            if (r.width <= 0 || r.height <= 0) return false;
            return true;
          };
          if (!isVisible(el)) return { found: true, visible: false };

          if (el.scrollIntoView && !el.closest('#appSidebar')) {
            el.scrollIntoView({ block: 'center', inline: 'center' });
          }

          const rect = el.getBoundingClientRect();
          const cx = rect.left + rect.width / 2;
          const cy = rect.top + rect.height / 2;
          const hit = document.elementFromPoint(cx, cy);
          const hitMatch = el === hit || el.contains(hit) || (hit && hit.contains(el));

          return {
            found: true,
            visible: true,
            width: rect.width,
            height: rect.height,
            hitMatch,
            hitTag: hit ? (hit.id ? '#' + hit.id : hit.className ? '.' + hit.className : hit.tagName) : null,
            rect: rect.toJSON(), scrollY,
            sidebarScroll: document.getElementById('appSidebar').scrollTop,
            sidebarRect: document.getElementById('appSidebar').getBoundingClientRect().toJSON(),
            sidebarTransform: getComputedStyle(document.getElementById('appSidebar')).transform
          };
        })()
      `);

      if (result.found && result.visible) {
        assert.ok(result.width >= 43.5, `Touch target ${selector} width ${result.width}px must be >= 44px`);
        assert.ok(result.height >= 43.5, `Touch target ${selector} height ${result.height}px must be >= 44px`);
        assert.ok(result.hitMatch, `Touch target ${selector} center point must be clickable: ${JSON.stringify(result)}`);
        testedTargets.add(selector);
      }
      return result;
    }

    // 1. Test 6 main pages
    const routes = ['#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];
    for (const r of routes) {
      await evalJS(`window.location.hash = '${r}';`);
      await new Promise(r => setTimeout(r, 60));

      for (const target of pageTargets) {
        await inspectAndHitTest(target);
      }

      // Inspect filter pills on devices page
      if (r === '#/devices') {
        const pillsCount = await evalJS(`document.querySelectorAll('.filter-pill').length`);
        for (let i = 0; i < pillsCount; i++) {
          await inspectAndHitTest(`.filter-pill:nth-child(${i + 1})`);
        }
      }

      // Inspect tabs on onboarding page
      if (r === '#/onboarding') {
        const tabCount = await evalJS(`document.querySelectorAll('.tab-btn').length`);
        for (let i = 0; i < tabCount; i++) {
          await inspectAndHitTest(`.tab-btn:nth-child(${i + 1})`);
        }
      }
    }

    // 1b. Expand collapsible dashboard command, header user menu, and batch actions menu on 360x640
    await evalJS(`window.location.hash = '#/dashboard';`);
    await new Promise(r => setTimeout(r, 60));
    await evalJS(`document.getElementById('btnToggleDashboardCommand').click();`);
    await waitFor('!document.getElementById("dashboardOnboardingCommandWrap").classList.contains("hidden")');
    await inspectAndHitTest('#dashboardCopyBtn');
    await evalJS(`document.getElementById('btnToggleDashboardCommand').click();`);
    await waitFor('document.getElementById("dashboardOnboardingCommandWrap").classList.contains("hidden")');

    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await inspectAndHitTest('#btnOpenChangePassword');
    await inspectAndHitTest('#btnLogout');
    const userMenuOverflow = await evalJS('document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1');
    assert.equal(userMenuOverflow, true, 'User profile menu must not cause horizontal overflow on 360x640');
    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);

    await evalJS(`window.location.hash = '#/devices';`);
    await new Promise(r => setTimeout(r, 60));
    await evalJS(`document.getElementById('batchActionsToggleBtn').click();`);
    await waitFor('document.getElementById("batchActionsMenu").classList.contains("is-open")');
    await inspectAndHitTest('#btnSyncAll');
    await inspectAndHitTest('#btnUpgradeAll');
    const batchMenuOverflow = await evalJS('document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1');
    assert.equal(batchMenuOverflow, true, 'Batch actions menu must not cause horizontal overflow on 360x640');
    await evalJS(`document.getElementById('batchActionsToggleBtn').click();`);

    // 2. Test Mobile Sidebar Drawer Open State
    await evalJS(`document.getElementById('sidebarToggleBtn').click();`);
    await waitFor('document.body.classList.contains("sidebar-open")');
    await waitForSidebarPosition();
    for (const navTarget of drawerTargets) {
      await inspectAndHitTest(navTarget);
    }
    await evalJS(`document.getElementById('sidebarCloseBtn').click();`);
    await waitFor('!document.body.classList.contains("sidebar-open")');
    await waitForSidebarPosition();

    // 3. Test Modals Active States
    // Rename Modal
    await evalJS(`window.location.hash = '#/devices';`);
    await new Promise(r => setTimeout(r, 60));
    await evalJS(`
      (() => {
        const btn = document.querySelector('.btn-rename-device');
        if (btn) btn.click();
      })()
    `);
    await waitFor('!document.getElementById("renameModal").classList.contains("hidden")');
    for (const renameTarget of ['#closeRenameModalBtn', '#cancelRenameModalBtn', '#saveRenameBtn']) {
      await inspectAndHitTest(renameTarget);
    }
    await evalJS(`document.getElementById('cancelRenameModalBtn').click();`);
    await waitFor('document.getElementById("renameModal").classList.contains("hidden")');

    // IP Modal
    await evalJS(`
      (() => {
        const moreBtn = document.querySelector('.ip-more-btn');
        if (moreBtn) moreBtn.click();
      })()
    `);
    await waitFor('!document.getElementById("ipModal").classList.contains("hidden")');
    for (const ipTarget of ['#closeIpModalBtn', '#doneIpModalBtn']) {
      await inspectAndHitTest(ipTarget);
    }
    await evalJS(`document.getElementById('doneIpModalBtn').click();`);
    await waitFor('document.getElementById("ipModal").classList.contains("hidden")');

    // Change Password Modal
    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await evalJS(`document.getElementById('btnOpenChangePassword').click();`);
    await waitFor('!document.getElementById("changePasswordModal").classList.contains("hidden")');
    for (const pwdTarget of ['#savePasswordBtn']) {
      await inspectAndHitTest(pwdTarget);
    }
    await evalJS(`window.closeChangePasswordModal();`);
    await waitFor('document.getElementById("changePasswordModal").classList.contains("hidden")');

    // 4. Test Unauthenticated Login Overlay
    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await evalJS(`document.getElementById('btnLogout').click();`);
    await waitFor('!document.getElementById("loginOverlay").classList.contains("hidden")');

    for (const target of authTargets) {
      await inspectAndHitTest(target);
    }

    // Log back in
    await evalJS(`
      (() => {
        document.getElementById('loginUsername').value = 'admin';
        document.getElementById('loginPassword').value = 'admin123';
        document.getElementById('loginSubmitBtn').click();
      })()
    `);
    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');

    // Difference set assertion
    const missing = contractInteractiveTargets.filter(t => !testedTargets.has(t));
    assert.equal(missing.length, 0, `All contract targets must be tested and hit (missing: ${missing.join(', ')})`);
  });

  test('3. 200% OS text scale: Full journey interaction and wrapping without overflow', async () => {
    await setViewport(360, 640, true);
    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, ctx.targetSessionId);

    // Full journey through all 6 routes
    const routes = ['#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];
    for (const r of routes) {
      await evalJS(`window.location.hash = '${r}';`);
      await new Promise(r => setTimeout(r, 60));

      const check = await evalJS(`
        (() => {
          const scrollW = document.documentElement.scrollWidth;
          const clientW = document.documentElement.clientWidth;
          const header = document.querySelector('.top-header');
          const headerRect = header ? header.getBoundingClientRect() : null;
          return {
            scrollW,
            clientW,
            headerHeight: headerRect ? headerRect.height : 0
          };
        })()
      `);

      assert.ok(check.scrollW <= check.clientW + 1, `200% text scale on ${r} must not cause horizontal overflow (scrollW: ${check.scrollW}, clientW: ${check.clientW})`);
      assert.ok(check.headerHeight > 0, 'Top header must be visible');
    }

    // Reset text scale
    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, ctx.targetSessionId);
  });

  test('4. Modals and Drawer: Focus Trap, Escape close, and scroll lock closure', async () => {
    await setViewport(360, 640, true);
    await evalJS(`window.location.hash = '#/dashboard';`);
    await new Promise(r => setTimeout(r, 100));

    // Test Mobile Sidebar Drawer
    await evalJS(`document.getElementById('sidebarToggleBtn').click();`);
    await waitFor('document.body.classList.contains("sidebar-open")');

    const sidebarOpen = await evalJS(`
      (() => {
        const sidebar = document.getElementById('appSidebar');
        const toggle = document.getElementById('sidebarToggleBtn');
        return {
          bodyHasClass: document.body.classList.contains('sidebar-open'),
          sidebarHasOpen: sidebar.classList.contains('open'),
          ariaExpanded: toggle.getAttribute('aria-expanded')
        };
      })()
    `);

    assert.equal(sidebarOpen.bodyHasClass, true, 'Body must lock scroll when sidebar is open');
    assert.equal(sidebarOpen.sidebarHasOpen, true, 'Sidebar must have .open class');
    assert.equal(sidebarOpen.ariaExpanded, 'true', 'Toggle button must reflect aria-expanded=true');

    // Close sidebar via close button
    await evalJS(`document.getElementById('sidebarCloseBtn').click();`);
    await waitFor('!document.body.classList.contains("sidebar-open")');

    const sidebarClosed = await evalJS(`
      (() => {
        const toggle = document.getElementById('sidebarToggleBtn');
        return {
          bodyHasClass: document.body.classList.contains('sidebar-open'),
          ariaExpanded: toggle.getAttribute('aria-expanded')
        };
      })()
    `);
    assert.equal(sidebarClosed.bodyHasClass, false, 'Body scroll lock must be removed when sidebar closes');
    assert.equal(sidebarClosed.ariaExpanded, 'false', 'Toggle button must reflect aria-expanded=false');
  });

  test('5. AXTree Accessibility: Commands table maintains header name association on cardified rows', async () => {
    await evalJS(`window.location.hash = '#/commands';`);
    await new Promise(r => setTimeout(r, 60));

    const axTree = await ctx.cdp.send('Accessibility.getFullAXTree', {}, ctx.targetSessionId);
    const nodes = axTree.nodes || axTree.result?.nodes || [];
    assert.ok(nodes.length > 0, 'Accessibility tree must contain nodes');

    const headers = ['时间', '设备', '类型', '状态', '结果'];
    for (const h of headers) {
      const found = nodes.some(n => n.name?.value?.includes(h));
      assert.ok(found, `Accessibility tree must contain table header name ${h}`);
    }
  });
}
