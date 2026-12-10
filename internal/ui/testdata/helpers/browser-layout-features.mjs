import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
export function registerFeatureLayoutTests(test, ctx) {
  const { evalJS, waitFor, setViewport, serverUrl, runtimeErrors } = ctx;
  test('6. Device table default on desktop, card layout across viewports, and health detail modal', async () => {
    await evalJS(`window.location.hash = '#/devices';`);
    await new Promise(r => setTimeout(r, 100));

    // Desktop defaults cleanly to table view without horizontal overflow
    await setViewport(1280, 800, false);
    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, ctx.targetSessionId);
    const tableCheck = await evalJS(`(() => {
      const rows = document.querySelectorAll('.device-table-row');
      const container = document.getElementById('deviceContainer');
      return {
        rowCount: rows.length,
        containerScrollW: container ? container.scrollWidth : 0,
        containerClientW: container ? container.clientWidth : 0,
        pageOverflow: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1
      };
    })()`);
    assert.ok(tableCheck.rowCount > 0, 'Desktop default view must render .device-table-row rows');
    assert.ok(tableCheck.containerScrollW <= tableCheck.containerClientW + 1, 'Desktop device table must not overflow container');
    assert.equal(tableCheck.pageOverflow, false, 'Desktop device table must not overflow page');

    // Switch to card view on desktop to verify card header geometry alongside mobile viewports
    await evalJS(`document.querySelector('#deviceViewToggle [data-view="cards"]')?.click();`);
    await waitFor('document.querySelectorAll(".device-card").length > 0');

    const testViewports = [
      { width: 1280, height: 800, mobile: false, name: 'Desktop 1280x800' },
      { width: 390, height: 844, mobile: true, name: 'iPhone 390x844' },
      { width: 360, height: 640, mobile: true, name: 'Mobile Min 360x640' }
    ];

    for (const vp of testViewports) {
      await setViewport(vp.width, vp.height, vp.mobile);

      // Test under normal 100% text scale and 200% text scale
      for (const scale of [1, 2]) {
        if (scale === 2) {
          await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, ctx.targetSessionId);
        } else {
          await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, ctx.targetSessionId);
        }
        await new Promise(r => setTimeout(r, 60));

        const cardCheck = await evalJS(`
          (() => {
            const onlineBadges = document.querySelectorAll('.online-badge');
            const offlinePill = document.querySelector('[data-filter="offline"]');
            const onlinePill = document.querySelector('[data-filter="online"]');
            const cards = Array.from(document.querySelectorAll('.device-card'));
            const container = document.getElementById('deviceContainer');

            const cardResults = cards.map(card => {
              const hostnameEl = card.querySelector('.device-hostname');
              const healthBtn = card.querySelector('.btn-view-health');
              const syncBadge = card.querySelector('.header-badges .status-badge');
              const headerBadgesEl = card.querySelector('.header-badges');
              const header = card.querySelector('.device-card-header');

              const hostRect = hostnameEl ? hostnameEl.getBoundingClientRect() : null;
              const healthRect = healthBtn ? healthBtn.getBoundingClientRect() : null;
              const syncRect = syncBadge ? syncBadge.getBoundingClientRect() : null;
              const badgesRect = headerBadgesEl ? headerBadgesEl.getBoundingClientRect() : null;

              // Check overlap between healthBtn and syncBadge if both present
              let badgesOverlap = false;
              if (healthRect && syncRect && healthRect.width > 0 && syncRect.width > 0) {
                const overlapX = !(healthRect.right <= syncRect.left || healthRect.left >= syncRect.right);
                const overlapY = !(healthRect.bottom <= syncRect.top || healthRect.top >= syncRect.bottom);
                badgesOverlap = overlapX && overlapY;
              }

              // Check overlap between hostnameEl and badges container
              let hostBadgesOverlap = false;
              if (hostRect && badgesRect && hostRect.width > 0 && badgesRect.width > 0) {
                const overlapX = !(hostRect.right <= badgesRect.left || hostRect.left >= badgesRect.right);
                const overlapY = !(hostRect.bottom <= badgesRect.top || hostRect.top >= badgesRect.bottom);
                hostBadgesOverlap = overlapX && overlapY;
              }

              return {
                hasHealth: !!healthBtn,
                hasSync: !!syncBadge,
                badgesOverlap,
                hostBadgesOverlap,
                scrollW: card.scrollWidth,
                clientW: card.clientWidth,
                headerScrollW: header ? header.scrollWidth : 0,
                headerClientW: header ? header.clientWidth : 0
              };
            });

            return {
              onlineBadgesCount: onlineBadges.length,
              hasOfflinePill: !!offlinePill,
              hasOnlinePill: !!onlinePill,
              containerScrollW: container ? container.scrollWidth : 0,
              containerClientW: container ? container.clientWidth : 0,
              cardCount: cards.length,
              cardResults
            };
          })()
        `);

        assert.equal(cardCheck.onlineBadgesCount, 0, `No .online-badge should exist in DOM on ${vp.name} (scale: ${scale}x)`);
        assert.equal(cardCheck.hasOfflinePill, true, `Health filter pill data-filter="offline" must exist on ${vp.name}`);
        assert.equal(cardCheck.hasOnlinePill, false, `Filter pill data-filter="online" must NOT exist on ${vp.name}`);
        assert.ok(cardCheck.containerScrollW <= cardCheck.containerClientW + 1, `Device container must not overflow on ${vp.name} (scale: ${scale}x)`);
        assert.ok(cardCheck.cardCount > 0, `At least one device card should be present on ${vp.name}`);

        for (let i = 0; i < cardCheck.cardResults.length; i++) {
          const cr = cardCheck.cardResults[i];
          assert.equal(cr.hostBadgesOverlap, false, `Card ${i} hostname and badges must not overlap on ${vp.name} (scale: ${scale}x)`);
          assert.equal(cr.badgesOverlap, false, `Card ${i} health badge and sync badge must not overlap on ${vp.name} (scale: ${scale}x)`);
          assert.ok(cr.headerScrollW <= cr.headerClientW + 1, `Card ${i} header must not horizontally overflow on ${vp.name} (scale: ${scale}x)`);
          assert.ok(cr.scrollW <= cr.clientW + 1, `Card ${i} must not horizontally overflow on ${vp.name} (scale: ${scale}x)`);
        }

      }
    }

    // Restore default desktop table view preference
    await evalJS(`document.querySelector('#deviceViewToggle [data-view="table"]')?.click();`);
    // Reset scale
    await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, ctx.targetSessionId);
    await setViewport(360, 640, true);

    // Health-filter interaction must use the actual API-rendered device list.
    await evalJS(`document.querySelector('[data-filter="offline"]').click();`);
    await new Promise(r => setTimeout(r, 50));
    const offlineFilterCheck = await evalJS(`
      (() => {
        const offlinePill = document.querySelector('[data-filter="offline"]');
        const cards = Array.from(document.querySelectorAll('.device-card'));
        return {
          active: offlinePill?.classList.contains('active') || false,
          cardCount: cards.length,
          cardText: cards.map(card => card.innerText).join(' ')
        };
      })()
    `);
    assert.equal(offlineFilterCheck.active, true, 'clicking the offline filter must activate it');
    assert.equal(offlineFilterCheck.cardCount, 1, 'offline filter must exclude healthy and degraded devices');
    assert.match(offlineFilterCheck.cardText, /离线备份机|Offline-Backup/, 'offline filter must retain the offline device from the API response');

    // Restore the fixture ordering expected by the following health-detail checks.
    await evalJS(`document.querySelector('[data-filter="all"]').click();`);
    await new Promise(r => setTimeout(r, 50));

    // Test Health Detail Modal click hit and dismiss
    await evalJS(`
      (() => {
        const healthBtn = document.querySelector('.btn-view-health');
        if (healthBtn) healthBtn.click();
      })()
    `);
    await waitFor('!document.getElementById("deviceHealthModal").classList.contains("hidden")');

    const modalOpenCheck = await evalJS(`
      (() => {
        const modal = document.getElementById('deviceHealthModal');
        const badge = document.getElementById('healthModalStatusBadge');
        const facts = document.getElementById('healthModalFactsGrid');
        return {
          visible: modal && !modal.classList.contains('hidden'),
          badgeText: badge ? badge.innerText : '',
          factsText: facts ? facts.innerText : '',
          memoryValue: facts && facts.children[2] ? facts.children[2].lastElementChild.innerText : '',
          diskLabel: facts && facts.children[3] ? facts.children[3].firstElementChild.innerText : '',
          diskValue: facts && facts.children[3] ? facts.children[3].lastElementChild.innerText : ''
        };
      })()
    `);
    assert.equal(modalOpenCheck.visible, true, 'deviceHealthModal must open upon clicking .btn-view-health');
    assert.ok(modalOpenCheck.badgeText.length > 0, 'healthModalStatusBadge must have status text');
    assert.match(modalOpenCheck.factsText, /2 小时/, 'health modal must render uptime from the real API contract');
    assert.equal(modalOpenCheck.memoryValue, '12288 / 16384 MiB', 'health modal must render valid memory facts');
    assert.match(modalOpenCheck.diskLabel, /磁盘使用率 \[\/\] \(50%\)/, 'health modal must render valid disk percentage and mount');
    assert.equal(modalOpenCheck.diskValue, '50.0 / 100.0 GiB', 'health modal must render valid disk capacity');

    // Close modal
    await evalJS(`document.getElementById('closeHealthModalBtn').click();`);
    await waitFor('document.getElementById("deviceHealthModal").classList.contains("hidden")');

    // Open the second device, whose runtime facts intentionally omit memory and disk.
    await evalJS(`
      (() => {
        const healthButtons = document.querySelectorAll('.btn-view-health');
        if (healthButtons[1]) healthButtons[1].click();
      })()
    `);
    await waitFor('!document.getElementById("deviceHealthModal").classList.contains("hidden")');
    const missingFactsCheck = await evalJS(`
      (() => {
        const facts = document.getElementById('healthModalFactsGrid');
        return {
          uptimeText: facts && facts.children[1] ? facts.children[1].lastElementChild.innerText : '',
          memoryValue: facts && facts.children[2] ? facts.children[2].lastElementChild.innerText : '',
          diskLabel: facts && facts.children[3] ? facts.children[3].firstElementChild.innerText : '',
          diskValue: facts && facts.children[3] ? facts.children[3].lastElementChild.innerText : ''
        };
      })()
    `);
    assert.equal(missingFactsCheck.uptimeText, '1 小时', 'uptime must remain visible when memory facts are missing');
    assert.equal(missingFactsCheck.memoryValue, '-', 'missing memory facts must render as unknown');
    assert.doesNotMatch(missingFactsCheck.diskLabel, /\(0%\)/, 'missing disk facts must not render 0%');
    assert.equal(missingFactsCheck.diskValue, '-', 'missing disk facts must render as unknown hyphen');
    await evalJS(`document.getElementById('closeHealthModalBtn').click();`);
    await waitFor('document.getElementById("deviceHealthModal").classList.contains("hidden")');
  });

  test('7. File relay API render, dialog, upload callback, and geometry', async (t) => {
    await setViewport(390, 844, true);
    await evalJS(`window.location.hash = '#/files';`);
    await waitFor('document.querySelectorAll("#filesTableBody tr").length === 1');

    const geometry = await evalJS(`(() => {
      const page = document.getElementById('pageFiles');
      const input = document.getElementById('fileUploadInput');
      const upload = document.getElementById('fileUploadBtn');
      const actions = Array.from(document.querySelectorAll('.file-actions button'));
      return {
        pageOverflow: page.scrollWidth > page.clientWidth + 1,
        nativeInputHidden: input.getBoundingClientRect().width <= 1 && input.getBoundingClientRect().height <= 1,
        uploadControlButtonCount: document.querySelectorAll('.files-upload-control button').length,
        uploadUsesPrimaryStyle: upload.classList.contains('btn') && upload.classList.contains('btn-primary'),
        uploadWidth: upload.getBoundingClientRect().width,
        uploadHeight: upload.getBoundingClientRect().height,
        actionCount: actions.length,
        actionsHit: actions.every(button => {
          const rect = button.getBoundingClientRect();
          const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
          return hit === button || button.contains(hit);
        })
      };
    })()`);
    assert.equal(geometry.pageOverflow, false, 'file page must not overflow on mobile');
    assert.equal(geometry.nativeInputHidden, true, 'native file input must be visually hidden');
    assert.equal(geometry.uploadControlButtonCount, 1, 'file selection and upload must use one visible button');
    assert.equal(geometry.uploadUsesPrimaryStyle, true, 'combined upload button must use the console primary style');
    assert.ok(geometry.uploadWidth >= 44 && geometry.uploadHeight >= 44, 'upload button must meet touch target size');
    assert.equal(geometry.actionCount, 3, 'file row must expose download, link, and delete actions');
    assert.equal(geometry.actionsHit, true, 'file actions must be clickable at their center');

    await evalJS(`document.querySelector('.file-actions button:nth-child(2)').click()`);
    await waitFor('document.getElementById("fileLinksDialog").open');
    const dialogGeometry = await evalJS(`(() => {
      const rect = document.getElementById('fileLinksDialog').getBoundingClientRect();
      return {
        centerDeltaX: Math.abs(rect.left + rect.width / 2 - innerWidth / 2),
        centerDeltaY: Math.abs(rect.top + rect.height / 2 - innerHeight / 2)
      };
    })()`);
    assert.ok(dialogGeometry.centerDeltaX <= 2, `file links dialog must be horizontally centered, delta=${dialogGeometry.centerDeltaX}`);
    assert.ok(dialogGeometry.centerDeltaY <= 2, `file links dialog must be vertically centered, delta=${dialogGeometry.centerDeltaY}`);
    await evalJS(`document.getElementById('closeFileLinksBtn').click()`);
    await waitFor('!document.getElementById("fileLinksDialog").open');

    const uploadPath = path.join(ctx.chromeTempDir, 'browser-upload.txt');
    fs.writeFileSync(uploadPath, 'browser upload');
    const documentNode = await ctx.cdp.send('DOM.getDocument', {}, ctx.targetSessionId);
    const inputNode = await ctx.cdp.send('DOM.querySelector', { nodeId: documentNode.root.nodeId, selector: '#fileUploadInput' }, ctx.targetSessionId);
    await evalJS(`(() => {
      window.uploadLabels = [];
      window.uploadLabelObserver = new MutationObserver(records => {
        for (const record of records) {
          for (const node of record.addedNodes) window.uploadLabels.push(node.textContent);
        }
      });
      window.uploadLabelObserver.observe(document.getElementById('fileUploadBtn'), { childList: true, subtree: true });
    })()`);
    t.after(async () => { await evalJS('window.uploadLabelObserver?.disconnect()'); });
    await ctx.cdp.send('DOM.setFileInputFiles', { nodeId: inputNode.nodeId, files: [uploadPath] }, ctx.targetSessionId);
    await waitFor('document.getElementById("fileUploadSelection").innerText === "browser-upload.txt"');
    // Observe transitions before starting the upload so a successful fast
    // response cannot erase the saving state between two CDP polling samples.
    await waitFor('window.uploadLabels.some(label => label.includes("正在保存"))').catch(async error => {
      const observed = await evalJS('({labels:window.uploadLabels, current:document.getElementById("fileUploadBtn").innerText, toast:document.getElementById("toastMsg").innerText})');
      throw new Error(error.message + ': ' + JSON.stringify(observed));
    });
    await waitFor('document.getElementById("toastMsg").innerText.includes("上传成功")');
    await waitFor('document.querySelectorAll("#filesTableBody tr").length === 2');
    const uploadResult = await evalJS(`({
      names: document.getElementById('filesTableBody').innerText,
      usage: document.getElementById('fileUsageText').innerText,
      selection: document.getElementById('fileUploadSelection').innerText,
      buttonText: document.getElementById('fileUploadBtn').innerText
    })`);
    assert.match(uploadResult.names, /browser-upload\.txt/, 'uploaded file must appear in the list immediately');
    assert.match(uploadResult.usage, /1\.0 MiB/, 'capacity usage must refresh after upload');
    assert.equal(uploadResult.selection, '未选择文件', 'file selection must reset after a successful upload');
    assert.equal(uploadResult.buttonText, '选择并上传文件', 'combined upload button must reset after success');
    const labels = await evalJS('window.uploadLabels');
    const uploading = labels.findIndex(label => label.startsWith('上传中'));
    const saving = labels.findIndex(label => label.includes('正在保存'));
    const reset = labels.lastIndexOf('选择并上传文件');
    assert.ok(uploading >= 0 && saving > uploading && reset > saving, `upload states must progress in order: ${JSON.stringify(labels)}`);
    assert.equal(runtimeErrors.length, 0, `File relay interaction must have no uncaught errors: ${runtimeErrors.join('; ')}`);
  });

  test('8. Version panel keeps component boundaries and mobile overflow contract', async () => {
    await ctx.cdp.send('Page.navigate', { url: `${serverUrl}/` }, ctx.targetSessionId);
    await waitFor('document.readyState === "complete"');
    await waitFor('document.getElementById("loginOverlay")');
    const needsLogin = await evalJS('!document.getElementById("loginOverlay").classList.contains("hidden")');
    if (needsLogin) {
      await evalJS(`
        (() => {
          document.getElementById('loginUsername').value = 'admin';
          document.getElementById('loginPassword').value = 'admin123';
          document.getElementById('loginSubmitBtn').click();
        })()
      `);
      await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');
    }
    await evalJS(`window.location.hash = '#/settings/version';`);
    await waitFor('document.querySelector("#pageSettings.active .version-status-panel")');

    for (const viewport of [{ width: 1280, height: 800, mobile: false }, { width: 360, height: 640, mobile: true }]) {
      await setViewport(viewport.width, viewport.height, viewport.mobile);
      const geometry = await evalJS(`
        (() => {
          const container = document.querySelector('#pageSettings > .settings-container');
          const panels = [...container.children].filter(node => node.classList.contains('content-panel'));
          const panel = document.querySelector('.version-status-panel');
          const form = panel.querySelector('.version-status-form');
          const channels = [...panel.querySelectorAll('.version-channel')];
          const rects = channels.map(ch => ch.getBoundingClientRect());
          return {
            panelIndex: panels.indexOf(panel),
            channelCount: channels.length,
            rects: rects.map(r => ({ left: r.left, right: r.right, top: r.top, bottom: r.bottom })),
            formWidth: form.getBoundingClientRect().width,
            panelScrollWidth: panel.scrollWidth,
            panelClientWidth: panel.clientWidth,
            pageScrollWidth: document.documentElement.scrollWidth,
            pageClientWidth: document.documentElement.clientWidth
          };
        })()
      `);
      assert.equal(geometry.panelIndex, 0, 'Version panel must be the first settings panel under general');
      assert.equal(geometry.channelCount, 2, 'Server and Agent must render as two independent regions');
      assert.ok(geometry.formWidth <= 960.5, `Version form must keep max 960px alignment at ${viewport.width}px`);
      if (!viewport.mobile) {
        assert.ok(geometry.rects[0].right <= geometry.rects[1].left + 1, 'Desktop 1280px must show 2-column version channels side by side');
      } else {
        assert.ok(geometry.rects[0].bottom <= geometry.rects[1].top + 1, 'Mobile 360px must stack version channels in 1 column');
      }
      assert.ok(geometry.panelScrollWidth <= geometry.panelClientWidth + 1, `Version panel must not overflow at ${viewport.width}px`);
      assert.ok(geometry.pageScrollWidth <= geometry.pageClientWidth + 1, `Settings page must not overflow at ${viewport.width}px`);
    }

    await evalJS(`document.getElementById('versionRefreshBtn').click();`);
    await waitFor('document.getElementById("versionRefreshBtn").textContent === "检查更新"');
    const labels = await evalJS(`({ server: document.getElementById('serverVersionState').textContent, agent: document.getElementById('agentVersionState').textContent })`);
    assert.ok(labels.server.length > 0 && labels.agent.length > 0, 'Both channel states must remain visible after refresh');
  });

  test('9. Server network resolves interface and IPv6 automatically without editable selectors', async () => {
    await evalJS(`window.location.hash = '#/settings/network';`);
    await waitFor('Boolean(document.querySelector("#settingsSecNetwork.active")) && document.getElementById("serverNetworkResolvedInterface").textContent === "en0" && document.getElementById("serverNetworkResolvedAddress").textContent === "240e:390:1::100"');
    const result = await evalJS(`(() => ({
      legacyInput: Boolean(document.getElementById('serverNetworkInterfaceInput')),
      legacyRecordsInput: Boolean(document.getElementById('serverNetworkRecordsInput')),
      iface: document.getElementById('serverNetworkResolvedInterface').textContent,
      address: document.getElementById('serverNetworkResolvedAddress').textContent,
      endpoint: document.getElementById('serverIPv6EndpointInput') ? document.getElementById('serverIPv6EndpointInput').value : '',
      copyBtn: Boolean(document.getElementById('copyServerIPv6EndpointBtn')),
      message: document.getElementById('serverNetworkDetectionMessage').textContent
    }))()`);
    assert.equal(result.legacyInput, false, 'network interface input must be removed');
    assert.equal(result.legacyRecordsInput, false, 'network records input must be removed');
    assert.equal(result.iface, 'en0');
    assert.equal(result.address, '240e:390:1::100');
    assert.match(result.endpoint, /\/api\/v1\/server\/ipv6$/);
    assert.equal(result.copyBtn, true);
    assert.match(result.message, /自动确定/);
  });

  test('10. Runtime health: Zero uncaught exceptions and zero console errors', async () => {
    assert.equal(runtimeErrors.length, 0, `Runtime errors detected during tests: ${runtimeErrors.join('; ')}`);
  });
}
