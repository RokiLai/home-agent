import assert from 'node:assert/strict';
import { readStyleCSSSync } from './assets.mjs';
export function registerBindingLayoutTests(test, ctx) {
  const { evalJS, waitFor, setViewport, serverUrl, runtimeErrors } = ctx;
  test('11. Server domain binding actions remain visible and clickable across viewports', async () => {
    const panel = { dataset: {} };
    const list = { innerHTML: '' };
    globalThis.window = { location: { origin: serverUrl } };
    globalThis.localStorage = { getItem() { return null; } };
    globalThis.document = { getElementById(id) { return { serverDomainBindings: panel, serverDomainBindingList: list }[id] || null; } };
    globalThis.fetch = async () => new Response(JSON.stringify({ revision: 3, bindings: [
      { binding_id: 'binding-1', fqdn: `${'a'.repeat(60)}.rokilai.online`, config_state: 'disabled', runtime_state: 'waiting_report', revision: 2 }
    ] }), { status: 200, headers: { 'Content-Type': 'application/json' } });
    const { loadServerDomainBindings } = await import('../../static/js/settings.js');
    await loadServerDomainBindings();
    assert.match(list.innerHTML, /重新启用/);
    assert.match(list.innerHTML, /删除/);

    const stylesheet = readStyleCSSSync();
    const fixture = `<meta name="viewport" content="width=device-width, initial-scale=1"><style>${stylesheet}</style><main class="domain-bindings-panel" style="padding:16px"><div id="serverDomainBindingList">${list.innerHTML}</div></main><script>window.deleteServerDomainBinding=(id,revision)=>{window.clicked={id,revision}};<\/script>`;
    await ctx.cdp.send('Page.navigate', { url: `data:text/html;charset=utf-8,${encodeURIComponent(fixture)}` }, ctx.targetSessionId);
    await waitFor('document.readyState === "complete" && document.styleSheets.length > 0');

    for (const viewport of [{ width: 1280, height: 800, mobile: false, scale: 1 }, { width: 360, height: 640, mobile: true, scale: 1 }, { width: 360, height: 640, mobile: true, scale: 2 }]) {
      await setViewport(viewport.width, viewport.height, viewport.mobile);
      await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: viewport.scale }, ctx.targetSessionId);
      await evalJS(`document.querySelector('#serverDomainBindingList .btn-primary').focus()`);
      await ctx.cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 }, ctx.targetSessionId);
      await ctx.cdp.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 }, ctx.targetSessionId);
      const layout = await evalJS(`(() => {
        const buttons = [...document.querySelectorAll('#serverDomainBindingList button')];
        const rectangles = buttons.map(button => button.getBoundingClientRect());
        const hits = buttons.map((button, index) => {
          const rect = rectangles[index];
          return document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2) === button;
        });
        return {
          names: buttons.map(button => button.textContent),
          types: buttons.map(button => button.type),
          focusable: document.activeElement === buttons[1],
          outline: getComputedStyle(buttons[1]).outlineWidth,
          rowDisplay: getComputedStyle(document.querySelector('.detail-row')).display,
          hits,
          bounds: rectangles.map(rect => ({ left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom })),
          scrollWidth: document.documentElement.scrollWidth,
          clientWidth: document.documentElement.clientWidth,
          rowScrollWidth: document.querySelector('.detail-row').scrollWidth,
          rowClientWidth: document.querySelector('.detail-row').clientWidth
        };
      })()`);
      assert.deepEqual(layout.names, ['重新启用', '删除']);
      assert.deepEqual(layout.types, ['button', 'button']);
      assert.equal(layout.focusable, true);
      assert.equal(layout.rowDisplay, 'flex');
      assert.equal(layout.outline, '2px');
      assert.deepEqual(layout.hits, [true, true]);
      assert.ok(layout.scrollWidth <= layout.clientWidth + 1, `page overflow at ${viewport.width}px / ${viewport.scale}x`);
      assert.ok(layout.rowScrollWidth <= layout.rowClientWidth + 1, `binding row overflow at ${viewport.width}px / ${viewport.scale}x`);
      assert.ok(layout.bounds.every(rect => rect.left >= 0 && rect.right <= viewport.width + 1));
      assert.ok(layout.bounds[0].right <= layout.bounds[1].left || layout.bounds[0].bottom <= layout.bounds[1].top);
    }

    await evalJS(`document.querySelector('#serverDomainBindingList .btn-danger').click()`);
    assert.deepEqual(await evalJS('window.clicked'), { id: 'binding-1', revision: 2 });
    assert.equal(runtimeErrors.length, 0, `Binding layout must not emit runtime errors: ${runtimeErrors.join('; ')}`);
  });

  test('12. Server binding delete click performs revision-safe request and refreshes the real page', async () => {
    await ctx.cdp.send('Page.navigate', { url: `${serverUrl}/` }, ctx.targetSessionId);
    await waitFor('document.readyState === "complete" && document.getElementById("loginOverlay")');
    if (await evalJS('!document.getElementById("loginOverlay").classList.contains("hidden")')) {
      await evalJS(`(() => {
        document.getElementById('loginUsername').value = 'admin';
        document.getElementById('loginPassword').value = 'admin123';
        document.getElementById('loginSubmitBtn').click();
      })()`);
      await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');
    }

    await evalJS(`(() => {
      window.bindingRequests = [];
      window.confirm = () => true;
      const originalFetch = window.fetch;
      let bindings = [{ binding_id: 'binding-1', fqdn: 'files.rokilai.online', config_state: 'disabled', runtime_state: 'waiting_report', revision: 4 }];
      window.fetch = (url, options = {}) => {
        const target = String(url);
        if (!target.includes('/api/v1/server/domain-bindings')) return originalFetch(url, options);
        window.bindingRequests.push({ url: target, method: options.method || 'GET', body: options.body || '' });
        if (options.method === 'DELETE') bindings = [];
        return Promise.resolve(new Response(JSON.stringify({ revision: 9, provider: { diagnostic: 'ready' }, bindings }), {
          status: 200, headers: { 'Content-Type': 'application/json' }
        }));
      };
      window.location.hash = '#/settings/network';
    })()`);
    await waitFor('document.querySelector("#serverDomainBindingList .btn-danger")');
    assert.match(await evalJS('document.getElementById("serverDomainBindingList").textContent'), /files\.rokilai\.online/);
    await evalJS(`document.querySelector('#serverDomainBindingList .btn-danger').click()`);
    await waitFor('document.getElementById("serverDomainBindingList").textContent.includes("暂无受管域名")');

    const requests = await evalJS('window.bindingRequests');
    const deletion = requests.filter(request => request.method === 'DELETE');
    assert.equal(deletion.length, 1);
    assert.match(deletion[0].url, /\/api\/v1\/server\/domain-bindings\/binding-1$/);
    assert.deepEqual(JSON.parse(deletion[0].body), { expected_revision: 4 });
    assert.ok(requests.filter(request => request.method === 'GET').length >= 2);
    assert.equal(runtimeErrors.length, 0, `Delete interaction must not emit runtime errors: ${runtimeErrors.join('; ')}`);
  });

  test('13. Device action menu keeps a shared icon/text grid and fits a short viewport', async () => {
    await ctx.cdp.send('Page.navigate', { url: `${serverUrl}/` }, ctx.targetSessionId);
    await waitFor('document.readyState === "complete" && document.getElementById("loginOverlay")');
    if (await evalJS('!document.getElementById("loginOverlay").classList.contains("hidden")')) {
      await evalJS(`(() => {
        document.getElementById('loginUsername').value = 'admin';
        document.getElementById('loginPassword').value = 'admin123';
        document.getElementById('loginSubmitBtn').click();
      })()`);
      await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');
    }
    await evalJS(`window.location.hash = '#/devices';`);
    await waitFor('document.querySelectorAll(".device-card").length === 3');

    for (const viewport of [
      { width: 1280, height: 800, mobile: false, scale: 1 },
      { width: 360, height: 640, mobile: true, scale: 1 },
      { width: 360, height: 480, mobile: true, scale: 2 }
    ]) {
      await setViewport(viewport.width, viewport.height, viewport.mobile);
      await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: viewport.scale }, ctx.targetSessionId);
      await evalJS(`(() => {
        const button = document.querySelector('.device-card .btn-more-actions');
        button.scrollIntoView({ block: 'end' });
        button.click();
      })()`);
      await waitFor('document.querySelector(".device-card .device-dropdown-menu.is-open")');

      const layout = await evalJS(`(() => {
        const menu = document.querySelector('.device-card .device-dropdown-menu.is-open');
        const items = [...menu.querySelectorAll('.dropdown-item')];
        const bounds = menu.getBoundingClientRect();
        const columns = items.map(item => ({
          iconLeft: item.querySelector('svg').getBoundingClientRect().left,
          textLeft: item.querySelector('span').getBoundingClientRect().left,
          height: item.getBoundingClientRect().height,
          justify: getComputedStyle(item).justifyContent
        }));
        menu.scrollTop = menu.scrollHeight;
        const last = items.at(-1).getBoundingClientRect();
        const hit = document.elementFromPoint(last.left + last.width / 2, last.top + last.height / 2);
        items[0].focus({ focusVisible: true });
        return {
          count: items.length,
          columns,
          focusOutline: getComputedStyle(items[0]).outlineWidth,
          coloredRowBackgrounds: ['.btn-menu-sync', '.btn-menu-upgrade', '.btn-menu-shutdown', '.btn-menu-del']
            .map(selector => getComputedStyle(menu.querySelector(selector)).backgroundColor),
          top: bounds.top,
          bottom: bounds.bottom,
          left: bounds.left,
          right: bounds.right,
          lastVisible: last.top >= bounds.top - 1 && last.bottom <= bounds.bottom + 1,
          lastHit: hit === items.at(-1) || items.at(-1).contains(hit),
          pageWidth: document.documentElement.scrollWidth,
          clientWidth: document.documentElement.clientWidth,
          expanded: document.querySelector('.device-card .btn-more-actions').getAttribute('aria-expanded')
        };
      })()`);
      const context = `${viewport.width}x${viewport.height} at ${viewport.scale}x text scale`;
      assert.equal(layout.count, 7, `all menu actions must render at ${context}`);
      assert.equal(layout.expanded, 'true', `menu trigger must report expanded at ${context}`);
      assert.ok(parseFloat(layout.focusOutline) >= 2, `keyboard focus must be visible at ${context}: ${layout.focusOutline}`);
      assert.ok(layout.coloredRowBackgrounds.every(color => color === 'rgba(0, 0, 0, 0)'), `semantic rows must use a common transparent resting surface at ${context}`);
      // Chromium can serialize flex-start as the equivalent flow-start.
      assert.ok(layout.columns.every(item => ['flex-start', 'flow-start'].includes(item.justify)), `menu items must align left at ${context}`);
      assert.ok(Math.max(...layout.columns.map(item => item.iconLeft)) - Math.min(...layout.columns.map(item => item.iconLeft)) <= 1, `icons must share a column at ${context}`);
      assert.ok(Math.max(...layout.columns.map(item => item.textLeft)) - Math.min(...layout.columns.map(item => item.textLeft)) <= 1, `labels must share a column at ${context}`);
      if (viewport.mobile) assert.ok(layout.columns.every(item => item.height >= 43.5), `touch targets must be at least 44px at ${context}: ${JSON.stringify(layout.columns)}`);
      assert.ok(layout.top >= 7 && layout.left >= 7 && layout.right <= viewport.width - 7 && layout.bottom <= viewport.height - 7, `menu must fit viewport at ${context}: ${JSON.stringify(layout)}`);
      assert.ok(layout.lastVisible && layout.lastHit, `last menu action must remain reachable at ${context}`);
      assert.ok(layout.pageWidth <= layout.clientWidth + 1, `menu must not cause page overflow at ${context}`);
      await evalJS(`document.querySelector('.device-card .btn-more-actions').click()`);
    }
    const offlineShutdownDisabled = await evalJS(`document.querySelector('#dropdown-dev-test-3 .btn-menu-shutdown').disabled`);
    assert.equal(offlineShutdownDisabled, true, 'offline device shutdown must remain disabled');
    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, ctx.targetSessionId);
    assert.equal(runtimeErrors.length, 0, `menu interaction must not emit runtime errors: ${runtimeErrors.join('; ')}`);
  });

  test('Router monitor renders snapshots without overflow and refreshes by click', async () => {
    await evalJS(`(() => {
      const original = window.fetch;
      window.routerMonitorRequests = 0;
      window.fetch = (url, options) => {
        if (url === '/api/v1/router-monitor/events') {
          return Promise.resolve(new Response(JSON.stringify({ items: [] })));
        }
        if (url !== '/api/v1/router-monitor') return original(url, options);
        const n = ++window.routerMonitorRequests;
        return Promise.resolve(new Response(JSON.stringify({
          state: n === 1 ? 'monitoring' : 'collection_failed',
          received: '2026-11-18T08:00:05Z',
          last_success: '2026-11-18T08:00:00Z',
          snapshot: {
            mode: 'monitoring',
            current_uptime: 1000,
            checked_uptime: 995,
            checks: [
              { component: 'learned_sets', status: 'healthy', detail: 'x'.repeat(160) },
              { component: 'lan', status: 'healthy', detail: 'ok' },
              { component: 'custom_service', status: 'unknown_status', detail: 'custom info' }
            ]
          }
        })));
      };
      const routerNav = document.getElementById('navRouterMonitor');
      if (!routerNav.querySelector('.nav-icon') || !routerNav.querySelector('.nav-text')) {
        throw new Error('navRouterMonitor must contain .nav-icon and .nav-text for visual alignment');
      }
      routerNav.click();
    })()`);
    await waitFor('document.getElementById("routerMonitorOverviewHealth").textContent.includes("检查不完整")');
    for (const width of [1440, 768, 375]) {
      await setViewport(width, 850, width < 500);
      const layout = await evalJS(`(() => {
        window.scrollTo(0, 0);
        const page = document.getElementById('pageRouterMonitor');
        const panel = page.querySelector('.router-monitor-panel');
        const overview = document.getElementById('routerMonitorSummary');
        const flow = document.getElementById('routerMonitorFlow');
        const recovery = document.getElementById('routerMonitorRecovery');
        const refreshBtn = document.getElementById('routerMonitorRefresh');

        const pRect = panel.getBoundingClientRect();
        const oRect = overview.getBoundingClientRect();
        const fRect = flow.getBoundingClientRect();
        const rRect = recovery.getBoundingClientRect();

        // 验证兼容旧节点的 visually-hidden 属性（尺寸不超过 1px 且不占用文档正常高度）
        const legacyStatus = document.getElementById('routerMonitorStatus').getBoundingClientRect();
        const legacyChecks = document.getElementById('routerMonitorChecks').getBoundingClientRect();
        const legacyHiddenOk = legacyStatus.width <= 1 && legacyStatus.height <= 1 && legacyChecks.width <= 1 && legacyChecks.height <= 1;

        // 验证左边缘偏差不超过 1 CSS 像素
        const leftDiffOverview = Math.abs(oRect.left - pRect.left - parseFloat(getComputedStyle(panel).paddingLeft));
        const leftDiffFlow = Math.abs(fRect.left - pRect.left - parseFloat(getComputedStyle(panel).paddingLeft));
        const leftDiffRecovery = Math.abs(rRect.left - pRect.left - parseFloat(getComputedStyle(panel).paddingLeft));

        // 验证区域顺序：Overview 在 Flow 上方，Flow 在 Recovery 上方
        const orderOk = oRect.top <= fRect.top && fRect.top <= rRect.top;

        const refreshRect = refreshBtn.getBoundingClientRect();
        const hitElement = document.elementFromPoint(refreshRect.left + refreshRect.width / 2, refreshRect.top + refreshRect.height / 2);
        const btnHitOk = hitElement === refreshBtn || refreshBtn.contains(hitElement);

        return {
          active: page.classList.contains('active'),
          clientWidth: page.clientWidth,
          scrollWidth: page.scrollWidth,
          leftDiffOverview,
          leftDiffFlow,
          leftDiffRecovery,
          orderOk,
          legacyHiddenOk,
          btnHitOk,
          hitTag: hitElement ? hitElement.tagName + '.' + hitElement.className : 'null',
          sidebar: {
            classes: document.getElementById('appSidebar').className,
            rect: document.getElementById('appSidebar').getBoundingClientRect().toJSON(),
            transform: getComputedStyle(document.getElementById('appSidebar')).transform,
            scrollTop: document.getElementById('appSidebar').scrollTop
          },
          viewport: {width:innerWidth, height:innerHeight, scrollY, visual:visualViewport?.toJSON?.() || {width:visualViewport?.width, offsetTop:visualViewport?.offsetTop}},
          refreshRect: { top: refreshRect.top, left: refreshRect.left, width: refreshRect.width, height: refreshRect.height },
          cardsCount: document.querySelectorAll('#routerMonitorCards .component-card').length,
          pipelineCount: document.querySelectorAll('#routerMonitorPipeline .pipeline-step').length
        };
      })()`);

      assert.equal(layout.active, true, `page must be active at ${width}`);
      assert.ok(layout.clientWidth > 0, `clientWidth must be positive at ${width}`);
      assert.ok(layout.scrollWidth <= layout.clientWidth + 1, `router page must not horizontally overflow at ${width}: ${layout.scrollWidth} vs ${layout.clientWidth}`);
      assert.equal(layout.legacyHiddenOk, true, `legacy status and checks must be visually hidden without consuming layout space at ${width}`);
      assert.ok(layout.leftDiffOverview <= 1, `overview left alignment diff must be <= 1px at ${width}: ${layout.leftDiffOverview}`);
      assert.ok(layout.leftDiffFlow <= 1, `flow left alignment diff must be <= 1px at ${width}: ${layout.leftDiffFlow}`);
      assert.ok(layout.leftDiffRecovery <= 1, `recovery left alignment diff must be <= 1px at ${width}: ${layout.leftDiffRecovery}`);
      assert.equal(layout.orderOk, true, `sections vertical order must be intact at ${width}`);
      assert.equal(layout.btnHitOk, true, `refresh button must be clickable at ${width}, but hit ${layout.hitTag}: ${JSON.stringify(layout)}`);
      assert.ok(layout.cardsCount >= 11, `must render all expected cards at ${width}`);
      assert.equal(layout.pipelineCount, 5, `must render 5 pipeline steps at ${width}`);
    }

    // 验证键盘 Tab 焦点与刷新行为
    await evalJS(`document.getElementById('routerMonitorRefresh').focus()`);
    const focusOutline = await evalJS(`getComputedStyle(document.getElementById('routerMonitorRefresh')).outlineWidth`);
    assert.ok(parseFloat(focusOutline) >= 2, `refresh button keyboard focus must be visible: ${focusOutline}`);

    await evalJS('document.getElementById("routerMonitorRefresh").click()');
    await waitFor('document.getElementById("routerMonitorStatus").textContent === "采集失败"');
    assert.match(await evalJS('document.getElementById("routerMonitorChecks").textContent'), /上次 正常/);
    assert.match(await evalJS('document.getElementById("routerMonitorRecoveryNotice").textContent'), /暂无恢复事件|恢复事件尚未接入/);

    const focusedAfterRefresh = await evalJS(`document.activeElement === document.getElementById('routerMonitorRefresh')`);
    assert.equal(focusedAfterRefresh, true, 'refresh button must retain focus after refresh');

    assert.deepEqual(ctx.runtimeErrors, []);
  });
}
