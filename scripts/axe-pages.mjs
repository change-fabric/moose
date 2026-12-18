// Runs axe-core over every .html file in a directory, in headless Chromium, at a
// desktop width and at 320px (WCAG reflow, the same layout as 400% zoom on a
// desktop). It runs inside ghcr.io/browserless/chromium, which ships
// playwright-core, a matching Chromium and axe-core:
//
//   docker run --rm --entrypoint node -v "$PWD/dist/axe:/pages:ro" \
//     -v "$PWD/scripts/axe-pages.mjs:/axe-pages.mjs:ro" ghcr.io/browserless/chromium:v2.38.1 \
//     /axe-pages.mjs /pages
//
// With --spa <base url> it instead drives the React workspace served by the
// local test stack (test/web/fixture) through the states a violation can hide
// in (a dialog open, a sheet open, a row expanded, select mode, bulk review),
// at the same two widths and in both color schemes:
//
//   node /axe-pages.mjs --spa http://localhost:8110
//
// It exits 1 when any page has a violation of WCAG 2.0/2.1/2.2 A or AA or an
// axe best practice.
import { createRequire } from 'node:module';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';

const require = createRequire('/usr/src/app/');
const { chromium } = require('playwright-core');
const axeSource = readFileSync(require.resolve('axe-core/axe.min.js'), 'utf8');

const spa = process.argv[2] === '--spa' ? process.argv[3] : '';
const dir = spa ? '' : process.argv[2];
if (!dir && !spa) {
  console.error('usage: axe-pages.mjs <dir of .html files> | --spa <base url>');
  process.exit(2);
}
const files = spa ? [] : readdirSync(dir).filter((f) => f.endsWith('.html')).sort();
if (!spa && files.length === 0) {
  console.error(`no .html files in ${dir}`);
  process.exit(2);
}

const viewports = [
  { name: '1280x800', width: 1280, height: 800 },
  { name: '320x640', width: 320, height: 640 },
];
const tags = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice'];

const browser = await chromium.launch({ args: ['--no-sandbox'] });
let failed = 0;

// The workspace states. Each gets a fresh signed-in context at a width and a
// color scheme and reaches the screen the way an owner does.
const row = (page, text) => page.getByRole('list', { name: /Pending approvals|History/ }).getByRole('button', { name: text });
const accountsOpen = async (page) => {
  await page.goto(spa + '/connect/google');
  await page.getByRole('list', { name: 'Connected accounts' }).waitFor();
};
const approvalsOpen = async (page, path = '/approve/queue') => {
  await page.goto(spa + path);
  await page.getByRole('tablist', { name: 'Approvals' }).waitFor();
};
const spaStates = [
  { name: 'sign-in (queue)', signedIn: false, open: async (page) => { await page.goto(spa + '/approve/queue'); await page.getByRole('button', { name: 'Sign in with passkey' }).waitFor(); } },
  { name: 'sign-in (dashboard)', signedIn: false, open: async (page) => { await page.goto(spa + '/connect/login'); await page.getByRole('link', { name: 'Sign in with passkey' }).waitFor(); } },
  { name: 'accounts', open: accountsOpen },
  { name: 'accounts, row expanded', open: async (page) => { await accountsOpen(page); await page.getByRole('button', { name: /dana@gmail\.example/ }).click(); await page.getByRole('region', { name: 'dana@gmail.example details' }).waitFor(); } },
  { name: 'accounts, needs reconnect expanded', open: async (page) => { await accountsOpen(page); await page.getByRole('button', { name: /bookings@whitfield\.example/ }).click(); await page.getByRole('region', { name: 'bookings@whitfield.example details' }).waitFor(); } },
  { name: 'accounts, picker dialog open', open: async (page) => { await accountsOpen(page); await page.getByRole('button', { name: 'Connect', exact: true }).click(); await page.getByRole('dialog', { name: 'Connect an account' }).waitFor(); } },
  { name: 'accounts, custom color dialog open', open: async (page) => { await accountsOpen(page); await page.getByRole('button', { name: /studio@whitfield\.example/ }).click(); await page.getByRole('button', { name: 'Custom color' }).click(); await page.getByRole('dialog', { name: 'Custom color' }).waitFor(); } },
  { name: 'approvals, pending', open: async (page) => { await approvalsOpen(page); await row(page, /Friday lunch/).waitFor(); } },
  { name: 'approvals, request open', open: async (page) => { await approvalsOpen(page); await row(page, /Proposal with all recipients/).click(); await page.getByRole('region', { name: 'Request detail' }).waitFor(); } },
  { name: 'approvals, look-alike warning', open: async (page) => { await approvalsOpen(page); await row(page, /Wire details/).click(); await page.getByRole('group', { name: /Look-alike of/ }).waitFor(); } },
  { name: 'approvals, filter sheet open', open: async (page) => { await approvalsOpen(page); await page.getByRole('button', { name: 'Filters' }).click(); await page.getByRole('dialog', { name: 'Filters' }).waitFor(); } },
  { name: 'approvals, select mode', open: async (page) => { await approvalsOpen(page); await page.getByRole('button', { name: 'Select', exact: true }).click(); await page.getByRole('checkbox', { name: /Friday lunch/ }).check(); } },
  { name: 'approvals, bulk review sheet open', open: async (page) => { await approvalsOpen(page); await page.getByRole('button', { name: 'Select', exact: true }).click(); await page.getByRole('checkbox', { name: /Friday lunch/ }).check(); await page.getByRole('checkbox', { name: /Press kit/ }).check(); await page.getByRole('button', { name: /Review 2 selected/ }).click(); await page.getByRole('dialog', { name: /Review 2 selected/ }).getByText('Content shown in full').first().waitFor(); } },
  { name: 'approvals, history', open: async (page) => { await approvalsOpen(page, '/approve/queue/history'); await page.getByRole('status').filter({ hasText: /Search covers all/ }).waitFor(); } },
  { name: 'approvals, history entry open', open: async (page) => { await approvalsOpen(page, '/approve/queue/history'); await page.getByRole('status').filter({ hasText: /Search covers all/ }).waitFor(); await row(page, /Budget approval/).click(); await page.getByRole('region', { name: 'Request detail' }).waitFor(); } },
  // Last: the batch it creates stays pending for the states after it.
  { name: 'approvals, batch open with a message left out', open: async (page) => { const r = await page.request.post(spa + '/__fixture/batch', { data: { key: 'axe-batch', subjects: ['Batch first', 'Batch second'] } }); if (!r.ok()) throw new Error('/__fixture/batch: ' + r.status() + ' ' + (await r.text())); await approvalsOpen(page); await row(page, /2 emails/).click(); await page.getByRole('checkbox', { name: 'Include this message' }).nth(1).uncheck(); await page.getByRole('status').filter({ hasText: '1 of 2 messages will be sent.' }).waitFor(); } },
];

async function runSpa() {
  const schemes = ['light', 'dark'];
  const boot = await browser.newContext();
  // The stack starts alongside this script; wait for it.
  for (let i = 0; ; i++) {
    try {
      if ((await boot.request.get(spa + '/__fixture/info')).ok()) break;
    } catch {
      // not listening yet
    }
    if (i >= 60) throw new Error('the test stack at ' + spa + ' did not start');
    await new Promise((r) => setTimeout(r, 500));
  }
  const info = await (await boot.request.post(spa + '/__fixture/reset?providers=' + (process.env.MOOSE_AXE_PROVIDERS || 'google') + '&corpus=small')).json();
  await boot.close();
  console.log(`axe: workspace states on ${spa} (providers ${info.providers}, corpus ${info.corpus})`);
  for (const st of spaStates) {
    for (const vp of viewports) {
      for (const scheme of schemes) {
        const context = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, colorScheme: scheme, bypassCSP: true });
        if (st.signedIn !== false) {
          const r = await context.request.get(spa + '/__fixture/session');
          if (r.status() !== 204) throw new Error('could not sign in to the fixture: ' + r.status());
        }
        const page = await context.newPage();
        await st.open(page);
        await page.waitForTimeout(150);
        await page.addScriptTag({ content: axeSource });
        const result = await page.evaluate((runOnlyTags) => axe.run(document, { runOnly: { type: 'tag', values: runOnlyTags } }), tags);
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        const problems = result.violations.length + (overflow > 0 ? 1 : 0);
        console.log(`${problems === 0 ? 'ok  ' : 'FAIL'} ${st.name} @ ${vp.name} ${scheme} (${result.passes.length} rules passed)`);
        for (const v of result.violations) {
          failed++;
          console.log(`  - ${v.id} [${v.impact}] ${v.help}`);
          for (const n of v.nodes.slice(0, 3)) console.log(`      ${n.target.join(' ')}: ${n.failureSummary.split('\n').slice(1).join(' ')}`);
        }
        if (overflow > 0) {
          failed++;
          console.log(`  - horizontal scroll: the page is ${overflow}px wider than the viewport`);
        }
        await context.close();
      }
    }
  }
  await browser.close();
  console.log(failed === 0 ? `axe: no violations in ${spaStates.length} workspace states` : `axe: ${failed} problems`);
  process.exit(failed === 0 ? 0 : 1);
}
if (spa) await runSpa();

for (const file of files) {
  for (const vp of viewports) {
    const context = await browser.newContext({ viewport: { width: vp.width, height: vp.height }, bypassCSP: true });
    const page = await context.newPage();
    await page.goto('file://' + join(dir, file));
    await page.addScriptTag({ content: axeSource });
    const result = await page.evaluate((runOnlyTags) => axe.run(document, { runOnly: { type: 'tag', values: runOnlyTags } }), tags);
    // No horizontal page scroll at the narrow width.
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    const problems = result.violations.length + (overflow > 0 ? 1 : 0);
    console.log(`${problems === 0 ? 'ok  ' : 'FAIL'} ${file} @ ${vp.name} (${result.passes.length} rules passed)`);
    for (const v of result.violations) {
      failed++;
      console.log(`  - ${v.id} [${v.impact}] ${v.help}`);
      for (const n of v.nodes.slice(0, 3)) console.log(`      ${n.target.join(' ')}: ${n.failureSummary.split('\n').slice(1).join(' ')}`);
    }
    if (overflow > 0) {
      failed++;
      console.log(`  - horizontal scroll: the page is ${overflow}px wider than the viewport`);
    }
    await context.close();
  }
}
await browser.close();
console.log(failed === 0 ? `axe: no violations in ${files.length} pages` : `axe: ${failed} problems`);
process.exit(failed === 0 ? 0 : 1);
