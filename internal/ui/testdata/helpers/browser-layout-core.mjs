import assert from 'node:assert/strict';

export function registerCoreLayoutTests(test, ctx) {
  const { evalJS, waitFor, setViewport, serverUrl } = ctx;

  test('1. Viewport matrix: No page-level horizontal overflow and #/ / #/dashboard land on Devices', async () => {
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

    for (const vp of viewports) {
      await setViewport(vp.width, vp.height, vp.width < 900);
      await new Promise(r => setTimeout(r, 50));

      const checkOverlay = await evalJS(`(() => ({
        scrollW: document.documentElement.scrollWidth,
        clientW: document.documentElement.clientWidth,
        overlayVisible: !document.getElementById('loginOverlay').classList.contains('hidden')
      }))()`);

      assert.ok(checkOverlay.overlayVisible, `Login overlay should be visible on ${vp.name}`);
      assert.ok(checkOverlay.scrollW <= checkOverlay.clientW + 1, `Login must not overflow on ${vp.name}`);
    }

    await evalJS(`(() => {
      document.getElementById('loginUsername').value = 'admin';
      document.getElementById('loginPassword').value = 'admin123';
      document.getElementById('loginSubmitBtn').click();
    })()`);
    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');

    const routes = ['#/', '#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];
    for (const vp of viewports) {
      await setViewport(vp.width, vp.height, vp.width < 900);
      for (const r of routes) {
        await evalJS(`window.location.hash = '${r}';`);
        await new Promise(r2 => setTimeout(r2, 60));
        const overflow = await evalJS(`(() => ({
          scrollW: document.documentElement.scrollWidth,
          clientW: document.documentElement.clientWidth,
          bodyScrollW: document.body.scrollWidth,
          bodyClientW: document.body.clientWidth,
          devicesActive: document.getElementById('pageDevices').classList.contains('active')
        }))()`);
        assert.ok(overflow.scrollW <= overflow.clientW + 1, `Route ${r} overflowed on ${vp.name}: ${overflow.scrollW} > ${overflow.clientW}`);
        assert.ok(overflow.bodyScrollW <= overflow.bodyClientW + 1, `Route ${r} body overflowed on ${vp.name}`);
        if (r === '#/' || r === '#/dashboard') {
          assert.equal(overflow.devicesActive, true, `Route ${r} must render Devices as default landing`);
        }
      }
    }
  });

  test('2. State activation matrix: 44px touch target geometry & click hit closure (Diff Set = 0)', async () => {
    await setViewport(360, 640, true);

    const pageTargets = [
      '#themeToggleBtn', '#refreshBtn', '#userMenuToggleBtn',
      '#mobileNavDevices', '#mobileNavFiles', '#mobileNavCommands', '#mobileNavSettings',
      '#btnAddDevice', '#batchActionsToggleBtn', '#deviceSortSelect', '#deviceSearchInput',
      '#copyCommandBtn', '#btnRefreshClaimToken',
      '#settingsSaveBtn', '#settingsClearBtn',
      '#fileUploadBtn'
    ];
    const menuTargets = [
      '#btnOpenChangePassword', '#btnLogout',
      '#btnExportSSHConfig', '#btnSyncAll', '#btnUpgradeAll'
    ];
    const modalTargets = [
      '#closeRenameModalBtn', '#cancelRenameModalBtn', '#saveRenameBtn',
      '#closeIpModalBtn', '#doneIpModalBtn', '#savePasswordBtn'
    ];
    const authTargets = ['#loginUsername', '#loginPassword', '#loginSubmitBtn'];
    const contractInteractiveTargets = [...pageTargets, ...menuTargets, ...modalTargets, ...authTargets];
    const testedTargets = new Set();

    async function inspectAndHitTest(selector) {
      const result = await evalJS(`(() => {
        const el = document.querySelector('${selector}');
        if (!el) return { found: false };
        const isVisible = (elem) => {
          if (!elem) return false;
          if (elem.checkVisibility && !elem.checkVisibility()) return false;
          const r = elem.getBoundingClientRect();
          return r.width > 0 && r.height > 0;
        };
        if (!isVisible(el)) return { found: true, visible: false };
        if (el.scrollIntoView && !el.closest('#mobileBottomNav') && !el.closest('.top-header') && !el.closest('.header-dropdown-menu')) {
          el.scrollIntoView({ block: 'center', inline: 'center' });
        }
        const rect = el.getBoundingClientRect();
        const cx = rect.left + rect.width / 2;
        const cy = rect.top + rect.height / 2;
        const hit = document.elementFromPoint(cx, cy);
        const hitMatch = el === hit || el.contains(hit) || (hit && hit.contains(el));
        return { found: true, visible: true, width: rect.width, height: rect.height, hitMatch };
      })()`);

      if (result.found && result.visible) {
        assert.ok(result.width >= 43.5, `Touch target ${selector} width ${result.width}px must be >= 44px`);
        assert.ok(result.height >= 43.5, `Touch target ${selector} height ${result.height}px must be >= 44px`);
        assert.ok(result.hitMatch, `Touch target ${selector} center must be clickable`);
        testedTargets.add(selector);
      }
      return result;
    }

    for (const r of ['#/devices', '#/onboarding', '#/commands', '#/files', '#/settings']) {
      await evalJS(`window.location.hash = '${r}';`);
      await new Promise(r2 => setTimeout(r2, 60));
      for (const target of pageTargets) await inspectAndHitTest(target);

      if (r === '#/devices') {
        const pillsCount = await evalJS(`document.querySelectorAll('#deviceFilterPills .filter-pill').length`);
        for (let i = 0; i < pillsCount; i++) await inspectAndHitTest(`#deviceFilterPills .filter-pill:nth-child(${i + 1})`);
      }
      if (r === '#/onboarding') {
        const tabCount = await evalJS(`document.querySelectorAll('.tab-btn').length`);
        for (let i = 0; i < tabCount; i++) await inspectAndHitTest(`.tab-btn:nth-child(${i + 1})`);
      }
    }

    await evalJS(`window.location.hash = '#/devices';`);
    await new Promise(r2 => setTimeout(r2, 60));

    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await inspectAndHitTest('#btnOpenChangePassword');
    await inspectAndHitTest('#btnLogout');
    assert.equal(await evalJS('document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1'), true);
    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);

    await evalJS(`document.getElementById('batchActionsToggleBtn').click();`);
    await waitFor('document.getElementById("batchActionsMenu").classList.contains("is-open")');
    await inspectAndHitTest('#btnExportSSHConfig');
    await inspectAndHitTest('#btnSyncAll');
    await inspectAndHitTest('#btnUpgradeAll');
    assert.equal(await evalJS('document.documentElement.scrollWidth <= document.documentElement.clientWidth + 1'), true);
    await evalJS(`document.getElementById('batchActionsToggleBtn').click();`);

    // Open Rename Modal via device card action dropdown
    await evalJS(`(() => {
      const moreBtn = document.querySelector('.device-card .btn-more-actions');
      moreBtn.scrollIntoView({ block: 'center' });
      moreBtn.click();
    })()`);
    await waitFor('document.querySelector(".device-card .device-dropdown-menu.is-open")');
    await evalJS(`document.querySelector('.device-card .device-dropdown-menu.is-open .btn-menu-rename').click();`);
    await waitFor('!document.getElementById("renameModal").classList.contains("hidden")');
    for (const t of ['#closeRenameModalBtn', '#cancelRenameModalBtn', '#saveRenameBtn']) await inspectAndHitTest(t);
    await evalJS(`document.getElementById('cancelRenameModalBtn').click();`);
    await waitFor('document.getElementById("renameModal").classList.contains("hidden")');

    // IP Modal
    await evalJS(`document.querySelector('.ip-more-btn')?.click();`);
    await waitFor('!document.getElementById("ipModal").classList.contains("hidden")');
    for (const t of ['#closeIpModalBtn', '#doneIpModalBtn']) await inspectAndHitTest(t);
    await evalJS(`document.getElementById('doneIpModalBtn').click();`);
    await waitFor('document.getElementById("ipModal").classList.contains("hidden")');

    // Change Password Modal
    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await evalJS(`document.getElementById('btnOpenChangePassword').click();`);
    await waitFor('!document.getElementById("changePasswordModal").classList.contains("hidden")');
    await inspectAndHitTest('#savePasswordBtn');
    await evalJS(`window.closeChangePasswordModal();`);
    await waitFor('document.getElementById("changePasswordModal").classList.contains("hidden")');

    // Login Overlay
    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await evalJS(`document.getElementById('btnLogout').click();`);
    await waitFor('!document.getElementById("loginOverlay").classList.contains("hidden")');
    for (const target of authTargets) await inspectAndHitTest(target);

    await evalJS(`(() => {
      document.getElementById('loginUsername').value = 'admin';
      document.getElementById('loginPassword').value = 'admin123';
      document.getElementById('loginSubmitBtn').click();
    })()`);
    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');

    const missing = contractInteractiveTargets.filter(t => !testedTargets.has(t));
    assert.equal(missing.length, 0, `All contract targets must be tested and hit (missing: ${missing.join(', ')})`);
  });

  test('3. 200% OS text scale: Full journey interaction and wrapping without overflow', async () => {
    await setViewport(360, 640, true);
    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, ctx.targetSessionId);

    for (const r of ['#/', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings']) {
      await evalJS(`window.location.hash = '${r}';`);
      await new Promise(r2 => setTimeout(r2, 60));
      const check = await evalJS(`(() => ({
        scrollW: document.documentElement.scrollWidth,
        clientW: document.documentElement.clientWidth,
        headerHeight: document.querySelector('.top-header')?.getBoundingClientRect().height || 0
      }))()`);
      assert.ok(check.scrollW <= check.clientW + 1, `200% text scale on ${r} must not overflow`);
      assert.ok(check.headerHeight > 0, 'Top header must be visible');
    }

    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, ctx.targetSessionId);
  });

  test('4. Theme toggle (Light/Dark) and modal Escape + scroll lock closure', async () => {
    await setViewport(360, 640, true);
    await evalJS(`window.location.hash = '#/devices';`);
    await new Promise(r2 => setTimeout(r2, 60));

    const initialTheme = await evalJS(`({
      theme: document.documentElement.dataset.theme,
      scheme: getComputedStyle(document.documentElement).colorScheme
    })`);
    assert.equal(initialTheme.theme, 'light');
    assert.match(initialTheme.scheme, /light/);

    await evalJS(`document.getElementById('themeToggleBtn').click();`);
    const darkTheme = await evalJS(`({
      theme: document.documentElement.dataset.theme,
      stored: localStorage.getItem('homeagent_theme'),
      pressed: document.getElementById('themeToggleBtn').getAttribute('aria-pressed'),
      scheme: getComputedStyle(document.documentElement).colorScheme
    })`);
    assert.equal(darkTheme.theme, 'dark');
    assert.equal(darkTheme.stored, 'dark');
    assert.equal(darkTheme.pressed, 'true');
    assert.match(darkTheme.scheme, /dark/);

    await evalJS(`document.getElementById('themeToggleBtn').click();`);
    assert.equal(await evalJS(`document.documentElement.dataset.theme`), 'light');

    await evalJS(`document.getElementById('userMenuToggleBtn').click();`);
    await waitFor('document.getElementById("userProfileMenu").classList.contains("is-open")');
    await evalJS(`document.getElementById('btnOpenChangePassword').click();`);
    await waitFor('!document.getElementById("changePasswordModal").classList.contains("hidden")');
    assert.equal(await evalJS(`document.body.classList.contains("modal-open")`), true);

    await ctx.cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 }, ctx.targetSessionId);
    await ctx.cdp.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 }, ctx.targetSessionId);
    await waitFor('document.getElementById("changePasswordModal").classList.contains("hidden")');
    assert.equal(await evalJS(`document.body.classList.contains("modal-open")`), false);
  });

  test('5. AXTree Accessibility: Commands table maintains header name association on cardified rows', async () => {
    await evalJS(`window.location.hash = '#/commands';`);
    await new Promise(r2 => setTimeout(r2, 60));

    const axTree = await ctx.cdp.send('Accessibility.getFullAXTree', {}, ctx.targetSessionId);
    const nodes = axTree.nodes || axTree.result?.nodes || [];
    assert.ok(nodes.length > 0, 'Accessibility tree must contain nodes');

    for (const h of ['时间', '设备', '类型', '状态', '结果']) {
      const found = nodes.some(n => n.name?.value?.includes(h));
      assert.ok(found, `Accessibility tree must contain table header name ${h}`);
    }
  });
}
