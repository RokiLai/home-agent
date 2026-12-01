import test from 'node:test';
import assert from 'node:assert/strict';
import { startPolling } from '../static/js/polling.js';

function harness() {
  const state = { isAuthenticated: true, currentPage: 'devices', currentUser: { role: 'owner' } };
  const calls = { devices: 0, commands: 0, github: 0, users: 0 };
  const listeners = new Map();
  let tick, time = 0, cleared = false;
  const document = {
    visibilityState: 'visible',
    addEventListener(name, fn) { listeners.set(name, fn); },
    removeEventListener(name, fn) { assert.equal(listeners.get(name), fn); listeners.delete(name); }
  };
  const controller = startPolling({
    state,
    fetchDevices: () => { calls.devices++; },
    fetchCommands: () => { calls.commands++; },
    fetchGitHubStatus: () => { calls.github++; },
    fetchUsersList: () => { calls.users++; }
  }, {
    document, now: () => time,
    setInterval(fn, ms) { assert.equal(ms, 4000); tick = fn; return 42; },
    clearInterval(id) { assert.equal(id, 42); cleared = true; }
  });
  return { state, calls, controller, document, listeners, tick: () => tick(), setTime: t => { time = t; }, isCleared: () => cleared };
}
const flush = () => new Promise(resolve => setImmediate(resolve));

test('background and unauthenticated pages pause; foreground refreshes immediately', async () => {
  const h = harness();
  h.document.visibilityState = 'hidden';
  h.tick(); await h.controller.refresh({ force: true });
  assert.deepEqual(h.calls, { devices: 0, commands: 0, github: 0, users: 0 });
  h.document.visibilityState = 'visible';
  h.listeners.get('visibilitychange')(); await flush();
  assert.deepEqual(h.calls, { devices: 1, commands: 1, github: 1, users: 0 });
  h.state.isAuthenticated = false;
  h.tick(); await flush();
  assert.equal(h.calls.devices, 1);
  h.controller.stop();
  assert.ok(h.isCleared()); assert.equal(h.listeners.size, 0);
  h.state.isAuthenticated = true;
  await h.controller.refresh();
  assert.equal(h.calls.devices, 1);
});

test('GitHub slows to one minute off its page and users remain owner/page gated', async () => {
  const h = harness();
  await h.controller.refresh();
  h.setTime(4000); await h.controller.refresh();
  assert.equal(h.calls.github, 1); assert.equal(h.calls.devices, 2);
  h.setTime(60000); await h.controller.refresh(); assert.equal(h.calls.github, 2);
  h.state.currentPage = 'settings'; h.state.currentSettingsSection = 'github';
  await h.controller.refresh(); assert.equal(h.calls.github, 3); assert.equal(h.calls.users, 0);
  h.state.currentSettingsSection = 'users';
  await h.controller.refresh(); assert.equal(h.calls.users, 1);
  h.state.currentUser.role = 'admin';
  await h.controller.refresh(); assert.equal(h.calls.users, 1);
  h.state.currentUser.role = 'owner'; h.state.currentPage = 'users';
  await h.controller.refresh(); assert.equal(h.calls.users, 2);
  await h.controller.refresh({ force: true }); assert.equal(h.calls.github, 4);
  h.controller.stop();
});

test('slow or rejected requests do not overlap or stop future refreshes', async () => {
  let release, calls = 0;
  const slow = new Promise(resolve => { release = resolve; });
  const h = harness(); h.controller.stop();
  const state = { isAuthenticated: true, currentPage: 'devices' };
  const controller = startPolling({ state,
    fetchDevices: () => { calls++; return calls === 1 ? slow : Promise.reject(new Error('offline')); },
    fetchCommands: () => { throw new Error('offline'); },
    fetchGitHubStatus() {}, fetchUsersList() {}
  }, { document: h.document, setInterval: () => 42, clearInterval() {} });
  const first = controller.refresh(); await flush();
  const second = controller.refresh({ force: true }); await flush();
  assert.equal(calls, 1);
  release(); await Promise.all([first, second]);
  await controller.refresh(); assert.equal(calls, 2);
  await controller.refresh(); assert.equal(calls, 3);
  controller.stop();
});
