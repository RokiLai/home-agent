import test, { before, after } from 'node:test';
import { createBrowserContext, setupBrowser, teardownBrowser } from './helpers/browser-cdp.mjs';
import { registerCoreLayoutTests } from './helpers/browser-layout-core.mjs';
import { registerFeatureLayoutTests } from './helpers/browser-layout-features.mjs';
import { registerBindingLayoutTests } from './helpers/browser-layout-bindings.mjs';

const ctx = createBrowserContext();

before(async () => {
  await setupBrowser(ctx);
});

after(async () => {
  await teardownBrowser(ctx);
});

registerCoreLayoutTests(test, ctx);
registerFeatureLayoutTests(test, ctx);
registerBindingLayoutTests(test, ctx);
