// E2E-B: the real extension in real Chrome, end to end.
//
// Launches headless Chrome for Testing with the extension loaded, points it
// at the test API through the popup UI, pairs it the same way a person would,
// then asks the API to scrape through the bridge:
//   - scripting recipe: types into a search box, clicks, returns the result
//   - turbo recipe:     same flow through chrome.debugger, full-page screenshot
//   - challenge page:   reported as blocked, never as content
//
// This is the test that proves "the browser you are signed into" works with no
// debug toggle, no CDP port the extension depends on, and no manual steps.

import { spawn } from 'bun';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import {
  resetRunDir, buildBinaries, startFixtureSite, startAPI, writePack, installPack,
  scrape, apiPost, readState, RUN_DIR, STATE_DIR, SITE_PORT, CDP_PORT, API_PORT, API_KEY, check,
  assertAllPassed,
} from './harness';
import { CDP, resolveChrome, extensionIdFromPath, waitFor } from './cdp';
import { ensureExtensionBuild } from './harness';

const EXT_DIR = ensureExtensionBuild('chrome-mv3');

const CHROME_BIN = resolveChrome();

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// controlGet reads one control endpoint the way an agent client would.
async function controlGet(path: string): Promise<any> {
  const res = await fetch(`http://127.0.0.1:${API_PORT}${path}`, { headers: { 'x-api-key': API_KEY } });
  return res.json();
}

// -------------------------------------------------------------------- main

console.log('== E2E-B: real extension in real Chrome ==');
resetRunDir();
const site = startFixtureSite();
await buildBinaries();
writePack();
// The main instance has eval on: its round trip is the browser proof. A second
// instance with the flag off proves the refusal (Part B needs both).
const api = await startAPI({ CONTROL_ALLOW_EVAL: 'true' });
await installPack();

const chromeDir = join(RUN_DIR, 'chrome');
mkdirSync(chromeDir, { recursive: true });
const chrome = spawn([
  CHROME_BIN,
  '--headless=new',
  '--no-sandbox',
  '--disable-gpu',
  '--disable-dev-shm-usage',
  '--hide-scrollbars',
  '--no-first-run',
  '--no-default-browser-check',
  `--user-data-dir=${chromeDir}`,
  `--remote-debugging-port=${CDP_PORT}`,
  `--disable-extensions-except=${EXT_DIR}`,
  `--load-extension=${EXT_DIR}`,
  // The recipes that are not on localhost own their host names; resolving them
  // here keeps the test on the recipe's declared host instead of special-casing
  // the recipe. Everything still lands on the fixture site.
  `--host-resolver-rules=MAP turbo.test 127.0.0.1,MAP challenge.test 127.0.0.1,MAP link.test 127.0.0.1,MAP login.test 127.0.0.1`,
  // Keeps built-in component extensions (and their workers) out of the way so
  // "a chrome-extension:// worker" unambiguously means ours.
  '--disable-component-extensions-with-background-pages',
  'about:blank',
], { stdout: 'pipe', stderr: 'pipe' });

let cdp: CDP | null = null;
try {
  // 1. Chrome + CDP up.
  await waitFor(async () => {
    try {
      const res = await fetch(`http://127.0.0.1:${CDP_PORT}/json/version`, { signal: AbortSignal.timeout(1000) });
      return res.ok;
    } catch {
      return false;
    }
  }, 20000, 'chrome devtools endpoint');
  const version = await (await fetch(`http://127.0.0.1:${CDP_PORT}/json/version`)).json();
  cdp = await CDP.connect(version.webSocketDebuggerUrl);
  check('chrome launched with the extension', true, `${version.Browser} (${CHROME_BIN})`);

  // 2. Find OUR service worker by its file name (never just "some extension").
  //    The worker may not have started yet, so as a fallback open the popup,
  //    which pings the background and wakes it.
  let extIdReal = '';
  let swTargetId = '';
  const findSW = async (): Promise<boolean> => {
    const { targetInfos } = await cdp!.send('Target.getTargets');
    const sw = targetInfos.find((t: any) => t.type === 'service_worker' && String(t.url).endsWith('/background.js'));
    if (sw) {
      extIdReal = String(sw.url).split('/')[2] ?? '';
      swTargetId = String(sw.targetId);
      return true;
    }
    return false;
  };
  if (!(await findSW())) {
    const guessed = extensionIdFromPath(EXT_DIR);
    await cdp.send('Target.createTarget', { url: `chrome-extension://${guessed}/popup.html` }).catch(() => {});
    const found = await waitFor(findSW, 15000, 'bridge service worker target').then(() => true).catch(() => false);
    if (!found) {
      const { targetInfos } = await cdp.send('Target.getTargets');
      const workers = targetInfos.filter((t: any) => String(t.url).startsWith('chrome-extension://')).map((t: any) => `${t.type} ${t.url}`);
      throw new Error(
        `bridge service worker never appeared on ${version.Browser} (${CHROME_BIN}).\n` +
          `Extension workers seen:\n${workers.join('\n') || '(none)'}\n` +
          `The extension is registered — its popup page has an id — but no worker started. ` +
          `That is a browser behaviour, not a protocol one (see D21).`,
      );
    }
  }
  check('bridge extension loaded in Chrome', !!extIdReal, extIdReal);

  // 2b. The M3 product surfaces render, opened directly the way a person
  //     reaches them. Neither needs pairing to appear.
  const onboarding = await cdp.send('Target.createTarget', {
    url: `chrome-extension://${extIdReal}/onboarding.html`,
  });
  const onboardingSession = await cdp.attach(onboarding.targetId);
  await cdp.send('Page.enable', {}, onboardingSession);
  await waitFor(
    () => cdp!.eval(onboardingSession, `!!document.getElementById('connectChip')`).catch(() => false),
    15000,
    'onboarding module script to render',
  );
  const onboardingTitle = await cdp.eval(onboardingSession, `document.querySelector('h1')?.textContent || ''`);
  const chipText = await cdp.eval(onboardingSession, `document.getElementById('connectChip')?.textContent || ''`);
  check(
    'onboarding renders its title and a Connected/Not-connected chip',
    String(onboardingTitle).includes('Tomoshibi') && /Connected|Not connected/.test(String(chipText)),
    JSON.stringify({ title: onboardingTitle, chip: chipText }),
  );
  await cdp.send('Target.closeTarget', { targetId: onboarding.targetId });

  const options = await cdp.send('Target.createTarget', {
    url: `chrome-extension://${extIdReal}/options.html`,
  });
  const optionsSession = await cdp.attach(options.targetId);
  await cdp.send('Page.enable', {}, optionsSession);
  await waitFor(
    () => cdp!.eval(optionsSession, `!!document.getElementById('openWindow')`).catch(() => false),
    15000,
    'options module script to render',
  );
  check(
    'options renders a setting control',
    await cdp.eval(
      optionsSession,
      `!!document.getElementById('openWindow') && document.getElementById('openWindow').tagName === 'SELECT'`,
    ),
    'openWindow select',
  );
  check(
    'options no longer offers an idle-close control',
    await cdp.eval(
      optionsSession,
      `!document.getElementById('idleCloseMinutes') && document.body.textContent.includes('CONTROL_IDLE_MINUTES')`,
    ),
    'idle close belongs to the API',
  );
  await cdp.send('Target.closeTarget', { targetId: options.targetId });

  // 3. Pair through the real popup UI.
  const code = readState().code;
  const popup = await cdp.send('Target.createTarget', { url: `chrome-extension://${extIdReal}/popup.html` });
  const popupSession = await cdp.attach(popup.targetId);
  await cdp.send('Page.enable', {}, popupSession);
  // The DOM exists as soon as the HTML is parsed, but the click handlers live
  // in a module script: clicking before the first render reaches the element is
  // a no-op, which is exactly the flake this wait removes.
  await waitFor(
    () => cdp!.eval(popupSession, `!!document.getElementById('pairBtn') && document.getElementById('state').textContent !== 'Connecting\u2026'`).catch(() => false),
    15000,
    'popup module script to render',
  );
  // 3a. Point the extension at the E2E API port through the popup UI (the
  //     shipped default is 7431, which is the user's real instance).
  await cdp.eval(
    popupSession,
    `(() => { const p = document.getElementById('port'); p.value = ${JSON.stringify(String(API_PORT))}; p.dispatchEvent(new Event('input')); document.getElementById('savePort').click(); return true; })()`,
  );
  await waitFor(
    () => cdp!.eval(popupSession, `document.getElementById('state').textContent.includes('Connected')`).catch(() => false),
    20000,
    'popup to report a connection',
  );
  check(
    'extension reached the API through the popup port field',
    (await cdp.eval(popupSession, `chrome.storage.local.get(['port']).then((s) => s.port)`)) === API_PORT,
    `port ${API_PORT}`,
  );
  // The pair box only appears once the background is actually connected.
  await waitFor(
    () => cdp!.eval(popupSession, `!document.getElementById('pairBox').hidden`).catch(() => false),
    10000,
    'pair box to appear',
  );
  await cdp.eval(
    popupSession,
    `(() => { document.getElementById('code').value = ${JSON.stringify(code)}; document.getElementById('pairBtn').click(); return true; })()`,
  );
  await waitFor(() => {
    try {
      return (readState().devices || []).length >= 1;
    } catch {
      return false;
    }
  }, 15000, 'pairing to complete');
  check('paired through the popup UI', (readState().devices || []).length === 1);
  // The state file is written before pair.ok reaches the extension; wait for
  // the popup to report the extension's own paired flag, or the first scrape
  // races it and is told "not paired".
  await waitFor(
    () => cdp!.eval(popupSession, `document.body.textContent.includes('Connected and paired')`).catch(() => false),
    10000,
    'popup to report paired',
  );
  await cdp.send('Target.closeTarget', { targetId: popup.targetId });

  // 4. Scripting layer: type + click in real Chrome, read the result back.
  const search = await scrape({ url: `http://localhost:${SITE_PORT}/search` });
  const searchJSON = JSON.stringify(search.json)?.slice(0, 400);
  check('scripting scrape returns 200', search.status === 200, searchJSON);
  check('recipe auto-matched by host', search.json?.provenance?.recipe === 'e2e-search@1', JSON.stringify(search.json?.provenance));
  check('result carries bridge provenance and untrusted mark',
    search.json?.provenance?.transport === 'bridge' && search.json?.provenance?.untrusted === true,
    JSON.stringify(search.json?.provenance));
  check('real Chrome ran type+click (post-action text present)',
    String(search.json?.markdown || '').includes('Echo: hello bridge'),
    String(search.json?.markdown || '').slice(0, 200));
  check('recipe schema extraction ran', search.json?.extracted?.heading === 'Fixture Search',
    JSON.stringify(search.json?.extracted));

  // 5. Turbo layer: trusted input through chrome.debugger + full-page shot.
  // 5. Turbo layer: trusted input through chrome.debugger + full-page shot.
  //    Fetched through the recipe's own host (turbo.test), which the browser is
  //    told to resolve locally, so the recipe's declared host is the one the
  //    request actually uses.
  const turbo = await scrape({ url: `http://turbo.test:${SITE_PORT}/search`, recipe: 'e2e-turbo', screenshot: true, screenshot_opts: { full_page: true } });
  check('turbo scrape returns 200', turbo.status === 200, JSON.stringify(turbo.json)?.slice(0, 400));
  check('turbo used the debugger layer', turbo.json?.provenance?.io === 'turbo', JSON.stringify(turbo.json?.provenance));
  check('turbo typed trusted input through the debugger (text present)', String(turbo.json?.markdown || '').includes('Echo: hello bridge'));
  check('turbo captured a full-page screenshot',
    typeof turbo.json?.screenshot?.blob === 'string' && turbo.json.screenshot.blob.length > 1000,
    JSON.stringify({ hasBlob: !!turbo.json?.screenshot?.blob, size: turbo.json?.screenshot?.size_bytes }));

  // 6. A link click runs the browser's own navigation. This settles two things
  //    at once: a synthetic click really does follow an <a href>, and following
  //    it INSIDE the origin the fetch was allowed to drive does not trip the
  //    cross-origin guard.
  const link = await scrape({ url: `http://link.test:${SITE_PORT}/search`, recipe: 'e2e-link' });
  check('click followed the link to the next page', link.status === 200 && String(link.json?.markdown || '').includes('Arrived by clicking the link'),
    JSON.stringify(link.json)?.slice(0, 300));
  check('same-origin navigation is allowed and recorded', String(link.json?.provenance?.recipe || '') === 'e2e-link@1',
    JSON.stringify(link.json?.provenance));

  // 7. The credential red line: a recipe that asks the bridge to type into a
  //    password field must be refused, and the field must stay empty.
  const login = await scrape({ url: `http://login.test:${SITE_PORT}/login`, recipe: 'e2e-login' });
  const failed = (login.json?.provenance?.actions_failed || []) as string[];
  check('typing into a password field is refused',
    failed.some((f) => f.toLowerCase().includes('credential')),
    JSON.stringify({ failed, provenance: login.json?.provenance }));

  // 8. The M1b evidence the plan asks for: the browser the bridge drives is not
  //    reporting itself as automated.
  check('the driven browser reports navigator.webdriver = false',
    String(login.json?.markdown || '').includes('webdriver: false'),
    String(login.json?.markdown || '').slice(0, 200));

  // 9. A challenge page stops the run: blocked, never content.
  const blocked = await scrape({ url: `http://challenge.test:${SITE_PORT}/challenge`, recipe: 'e2e-challenge' });
  check('challenge page is blocked, not content',
    blocked.status === 502 && blocked.json?.code === 'blocked',
    JSON.stringify(blocked.json)?.slice(0, 300));

  // 10. Audit log carries the runs with recipe, lane, origin.
  const audit = readFileSync(join(STATE_DIR, 'access.log.jsonl'), 'utf8')
    .trim().split('\n').map((l) => JSON.parse(l)).filter((e) => e.event === 'fetch');
  check('audit log recorded the bridged fetches',
    audit.length >= 3 && audit.some((e) => e.lane === 'borrow' && e.recipe === 'e2e-turbo'),
    JSON.stringify(audit.slice(-3)));

  // 11. Control session through the real extension: the API opens a tab,
  //     snapshots it, fills, clicks, reads, navigates, refuses a stale ref and
  //     closes. This is the M1a browser proof; no Go test stands in for it.
  const allow = await apiPost('/v1/bridge/allow', { hosts: ['localhost'] });
  check('control: fixture origin allowed', allow.status === 200, JSON.stringify(allow.json));

  // The options page writes these; the background must read them at use time.
  // The worker session is the shortest path to the same storage a person's
  // settings page would write.
  const swSession = await cdp.attach(swTargetId);
  const settingsJSON = JSON.stringify({
    openWindow: 'current',
    tabGrouping: 'shared',
    collapseGroups: 'auto',
    agentInput: 'trusted',
    muteAgentTabs: true,
    handoffNotifications: 'off',
  });
  await cdp.eval(swSession, `chrome.storage.local.set({ settings: ${settingsJSON} }).then(() => true)`);

  const opened = await apiPost('/v1/control/sessions', { url: `http://localhost:${SITE_PORT}/search` });
  const sessionId = opened.json?.session?.id;
  const firstSnap = opened.json?.snapshot;
  check('control session opens with a snapshot',
    opened.status === 200 && !!sessionId && Array.isArray(firstSnap?.refs) && firstSnap.refs.length > 0,
    JSON.stringify(opened.json)?.slice(0, 400));

  const openTabId = Number(opened.json?.session?.tab_id);
  const tabState = JSON.parse(String(await cdp.eval(swSession, `(async () => {
    const t = await chrome.tabs.get(${openTabId});
    const g = t.groupId >= 0 ? await chrome.tabGroups.get(t.groupId) : null;
    return JSON.stringify({ id: g && g.id, muted: !!(t.mutedInfo && t.mutedInfo.muted), group: g && g.title, collapsed: !!(g && g.collapsed) });
  })()`)));
  check('the settings muted, grouped and collapsed the agent tab',
    tabState.muted === true && tabState.group === 'Tomoshi' && tabState.collapsed === true,
    JSON.stringify(tabState));

  const inputRef = firstSnap?.refs?.find((r: any) => r.tag === 'input')?.ref;
  const buttonRef = firstSnap?.refs?.find((r: any) => r.tag === 'button')?.ref;
  const linkRef = firstSnap?.refs?.find((r: any) => r.tag === 'a')?.ref;
  check('control snapshot named the form targets', !!inputRef && !!buttonRef && !!linkRef,
    JSON.stringify(firstSnap?.refs));

  const filled = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'fill', ref: inputRef, text: 'hello control' });
  check('control fill ran in the real page', filled.status === 200 && filled.json?.ok === true, JSON.stringify(filled.json));

  // The fixture records isTrusted on every input event, so this is what says
  // the agentInput=trusted setting really reached CDP input and not the
  // synthetic page path.
  const trust = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'text', selector: '#trust' });
  check('trusted input produced a trusted input event',
    String(trust.json?.result?.text || '').includes('trusted'),
    JSON.stringify(trust.json)?.slice(0, 200));

  const waited = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'wait', selector: '#q', ms: 2000 });
  check('control wait sees the selector', waited.status === 200 && waited.json?.ok === true, JSON.stringify(waited.json));

  const clicked = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'click', ref: buttonRef });
  check('control click ran in the real page', clicked.status === 200 && clicked.json?.ok === true, JSON.stringify(clicked.json));

  // Back to the synthetic path for the rest of the run: the trusted lane is
  // proven above, and the later blocks (dialogs, handoff) expect today's
  // behaviour. Grouping stays on so every later tab exercises it too.
  await cdp.eval(swSession, `chrome.storage.local.set({ settings: ${JSON.stringify({
    openWindow: 'current',
    tabGrouping: 'none',
    collapseGroups: 'auto',
    agentInput: 'synthetic',
    muteAgentTabs: false,
    handoffNotifications: 'off',
  })} }).then(() => true)`);

  const read = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'text' });
  check('control text reads the click result back',
    read.status === 200 && String(read.json?.result?.text || '').includes('Echo: hello control'),
    JSON.stringify(read.json)?.slice(0, 300));

  const navigated = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'click', ref: linkRef });
  check('control click follows the link',
    navigated.status === 200 && String(navigated.json?.result?.url || '').endsWith('/results'),
    JSON.stringify(navigated.json));

  // Before any new snapshot: navigation alone must invalidate the old refs.
  const stale = await apiPost(`/v1/control/sessions/${sessionId}/act`, { action: 'click', ref: buttonRef });
  check('a ref from before navigation is refused as stale',
    stale.status === 400 && stale.json?.code === 'action-refused' && String(stale.json?.error || '').includes('expired'),
    JSON.stringify(stale.json));

  const afterNav = await (await fetch(`http://127.0.0.1:${API_PORT}/v1/control/sessions/${sessionId}/snapshot`, {
    headers: { 'x-api-key': API_KEY },
  })).json();
  const oldRefsLeft = (afterNav?.snapshot?.refs || []).some((r: any) => r.ref === buttonRef);
  check('control snapshot after navigation no longer carries the old refs', !oldRefsLeft,
    JSON.stringify(afterNav?.snapshot?.refs));

  const closed = await fetch(`http://127.0.0.1:${API_PORT}/v1/control/sessions/${sessionId}`, {
    method: 'DELETE',
    headers: { 'x-api-key': API_KEY },
  });
  check('control session closes', closed.status === 204, `status ${closed.status}`);

  const { targetInfos: afterClose } = await cdp.send('Target.getTargets');
  check('control tab is gone with the session',
    !afterClose.some((t: any) => String(t.url) === `http://localhost:${SITE_PORT}/results`),
    JSON.stringify(afterClose.filter((t: any) => String(t.url).includes(`localhost:${SITE_PORT}`))));

  // 12. The credential red line holds in the control lane too: a password
  //     field is refused before any text reaches the page.
  const loginOpen = await apiPost('/v1/control/sessions', { url: `http://localhost:${SITE_PORT}/login` });
  const loginId = loginOpen.json?.session?.id;
  const passRef = loginOpen.json?.snapshot?.refs?.find((r: any) =>
    String(r.name || '').toLowerCase().includes('password'))?.ref;
  const credential = await apiPost(`/v1/control/sessions/${loginId}/act`, {
    action: 'fill', ref: passRef, text: 'hunter2',
  });
  check('control fill refuses a password field',
    credential.status === 400 && credential.json?.code === 'action-refused' &&
      String(credential.json?.error || '').toLowerCase().includes('credential'),
    JSON.stringify({ passRef, response: credential.json }));
  await fetch(`http://127.0.0.1:${API_PORT}/v1/control/sessions/${loginId}`, {
    method: 'DELETE',
    headers: { 'x-api-key': API_KEY },
  });

  // 13. CDP powers in a control session: network + console capture, a full-page
  //     screenshot, a dialog, a file upload and emulation. The Go half has its
  //     own tests, but no Go test stands in for this browser proof.
  const cdpOpen = await apiPost('/v1/control/sessions', { url: `http://localhost:${SITE_PORT}/control` });
  const cdpId = cdpOpen.json?.session?.id;
  check('control: CDP session opens', cdpOpen.status === 200 && !!cdpId,
    JSON.stringify(cdpOpen.json)?.slice(0, 300));

  const netStart = await apiPost(`/v1/control/sessions/${cdpId}/network`, { op: 'start' });
  check('control network capture starts', netStart.status === 200 && netStart.json?.active === true,
    JSON.stringify(netStart.json));
  const conStart = await apiPost(`/v1/control/sessions/${cdpId}/console`, { op: 'start' });
  check('control console capture starts', conStart.status === 200 && conStart.json?.active === true,
    JSON.stringify(conStart.json));

  const xhrClick = await apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'click', selector: '#xhr' });
  check('control click ran the XHR trigger', xhrClick.status === 200 && xhrClick.json?.ok === true,
    JSON.stringify(xhrClick.json));

  // The body is fetched by the Go worker after loadingFinished, so poll.
  let netBody: any = null;
  for (let i = 0; i < 50 && !netBody; i++) {
    const net = await controlGet(`/v1/control/sessions/${cdpId}/network`);
    netBody = (net?.responses || []).find((r: any) => String(r.url).includes('/api/data'));
    if (!netBody) await wait(100);
  }
  check('network capture recorded the XHR with its JSON body',
    !!netBody && netBody.status === 200 && String(netBody.body).includes('"ok":true'),
    JSON.stringify(netBody)?.slice(0, 300));

  let conEntry: any = null;
  for (let i = 0; i < 50 && !conEntry; i++) {
    const con = await controlGet(`/v1/control/sessions/${cdpId}/console`);
    conEntry = (con?.entries || []).find((e: any) => String(e.text).includes('fixture log'));
    if (!conEntry) await wait(100);
  }
  check('console capture recorded the log line', !!conEntry, JSON.stringify(conEntry));

  const shot = await apiPost(`/v1/control/sessions/${cdpId}/screenshot`, { full_page: true });
  const shotB64 = String(shot.json?.screenshot_b64 || '');
  const pngMagic = Buffer.from(shotB64.slice(0, 24), 'base64').subarray(0, 8);
  check('full-page screenshot is a non-empty PNG',
    shot.status === 200 && shot.json?.format === 'png' && shot.json?.full_page === true &&
      shotB64.length > 1000 && pngMagic.equals(Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])),
    JSON.stringify({ status: shot.status, b64: shotB64.length, error: shot.json?.error }));

  const uploadPath = join(RUN_DIR, 'upload-fixture.txt');
  writeFileSync(uploadPath, 'hello upload\n');
  const uploaded = await apiPost(`/v1/control/sessions/${cdpId}/act`, {
    action: 'upload', selector: '#file', files: [uploadPath],
  });
  check('control upload set the file input', uploaded.status === 200 && uploaded.json?.ok === true,
    JSON.stringify(uploaded.json));
  const uploadText = await apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'text', selector: '#results' });
  check('the page saw the uploaded file',
    String(uploadText.json?.result?.text || '').includes('upload-fixture.txt'),
    JSON.stringify(uploadText.json)?.slice(0, 300));

  // Click Confirm without awaiting: the page's confirm() blocks the tab until
  // the dialog action answers it.
  const confirmClick = apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'click', selector: '#confirm' });
  let waiting = '';
  for (let i = 0; i < 50; i++) {
    const one = await controlGet(`/v1/control/sessions/${cdpId}`);
    waiting = one?.session?.state || '';
    if (waiting === 'waiting') break;
    await wait(100);
  }
  check('an open dialog puts the session in waiting', waiting === 'waiting', waiting);
  const accepted = await apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'dialog', accept: true });
  check('control accepts the confirm dialog', accepted.status === 200 && accepted.json?.ok === true,
    JSON.stringify(accepted.json));
  const clickDone = await confirmClick;
  check('the blocked click completes once the dialog is answered', clickDone.status === 200,
    JSON.stringify(clickDone.json));
  const confirmText = await apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'text', selector: '#results' });
  check('confirm returned true to the page',
    String(confirmText.json?.result?.text || '').includes('Confirm: true'),
    JSON.stringify(confirmText.json)?.slice(0, 300));

  const emulated = await apiPost(`/v1/control/sessions/${cdpId}/act`, {
    action: 'emulate', width: 800, height: 600, color_scheme: 'dark', device_scale_factor: 1,
  });
  check('control emulate applied', emulated.status === 200 && emulated.json?.ok === true,
    JSON.stringify(emulated.json));
  const emulatedReset = await apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'emulate' });
  check('control emulate reset', emulatedReset.status === 200 && emulatedReset.json?.ok === true,
    JSON.stringify(emulatedReset.json));

  // eval behind CONTROL_ALLOW_EVAL (this API runs with it on).
  const evalValue = await apiPost(`/v1/control/sessions/${cdpId}/act`, {
    action: 'eval', text: '({ sum: 1 + 1, title: document.title })',
  });
  const evalText = String(evalValue.json?.result?.value || '');
  check('control eval returned a value from the tab',
    evalValue.status === 200 && evalText.includes('"sum":2') && evalText.includes('Fixture Control'),
    JSON.stringify(evalValue.json)?.slice(0, 300));

  const evalBig = await apiPost(`/v1/control/sessions/${cdpId}/act`, {
    action: 'eval', text: `'x'.repeat(${300 * 1024})`,
  });
  check('control eval truncates at 256 KiB and flags it',
    evalBig.status === 200 && evalBig.json?.result?.truncated === true &&
      String(evalBig.json?.result?.value || '').length === 256 * 1024,
    JSON.stringify({ status: evalBig.status, len: String(evalBig.json?.result?.value || '').length, truncated: evalBig.json?.result?.truncated }));

  // The same action on an API that did not opt in: refused, and the message
  // names the flag instead of pretending the action does not exist.
  const evalOffApi = await startAPI({
    SERVER_PORT: '7440',
    CONTROL_ALLOW_EVAL: 'false',
    BRIDGE_STATE_DIR: join(RUN_DIR, 'state-eval-off'),
  });
  try {
    const offRes = await fetch('http://127.0.0.1:7440/v1/control/sessions/ctl_missing/act', {
      method: 'POST',
      headers: { 'content-type': 'application/json', 'x-api-key': API_KEY },
      body: JSON.stringify({ action: 'eval', text: '1+1' }),
    });
    const offBody: any = await offRes.json();
    check('control eval is refused when CONTROL_ALLOW_EVAL is off',
      offRes.status === 400 && offBody?.code === 'action-refused' &&
        String(offBody?.error || '').includes('CONTROL_ALLOW_EVAL'),
      JSON.stringify(offBody));
  } finally {
    evalOffApi.kill();
  }

  const netStop = await apiPost(`/v1/control/sessions/${cdpId}/network`, { op: 'stop' });
  check('control network capture stops', netStop.status === 200 && netStop.json?.active === false,
    JSON.stringify(netStop.json));
  const conStop = await apiPost(`/v1/control/sessions/${cdpId}/console`, { op: 'stop' });
  check('control console capture stops', conStop.status === 200 && conStop.json?.active === false,
    JSON.stringify(conStop.json));

  // 14. Origin drift: the allow-list gated opening the session, and the tab is
  //     consented, so a cross-origin navigation is followed and recorded
  //     instead of refused. 127.0.0.1 and localhost are different origins.
  const drifted = `http://127.0.0.1:${SITE_PORT}`;
  const crossed = await apiPost(`/v1/control/sessions/${cdpId}/act`, { action: 'click', selector: '#cross' });
  check('control follows a cross-origin navigation and reports the new origin',
    crossed.status === 200 && crossed.json?.result?.origin === drifted,
    JSON.stringify(crossed.json)?.slice(0, 300));
  const crossedSession = await controlGet(`/v1/control/sessions/${cdpId}`);
  check('the session records the drifted origin',
    crossedSession?.session?.origin === drifted,
    JSON.stringify(crossedSession?.session));

  await fetch(`http://127.0.0.1:${API_PORT}/v1/control/sessions/${cdpId}`, {
    method: 'DELETE',
    headers: { 'x-api-key': API_KEY },
  });

  // 15. Human handoff (M3a): the card appears in the real page, the blocking
  //     HTTP call resolves when Continue is clicked with trusted input, and a
  //     session closed while waiting answers handoff-cancelled. The card lives
  //     in an open shadow root on purpose, so this side can reach it; the
  //     isTrusted guard is what stops the page from answering for the human.
  const pageTarget = async (needle: string) => {
    const { targetInfos } = await cdp!.send('Target.getTargets');
    return targetInfos.find((t: any) => t.type === 'page' && String(t.url).includes(needle));
  };
  const cardText = async (session: string) =>
    String(
      await cdp!.eval(
        session,
        `(() => { const h = document.querySelector('tomoshi-handoff'); return h && h.shadowRoot ? h.shadowRoot.textContent : ''; })()`,
      ),
    );
  const waitCard = async (session: string, needle: string): Promise<string> => {
    let text = '';
    for (let i = 0; i < 100; i++) {
      text = await cardText(session).catch(() => '');
      if (text.includes(needle)) return text;
      await wait(100);
    }
    return text;
  };

  const handoffURL = `http://localhost:${SITE_PORT}/control?h=1`;
  const hOpen = await apiPost('/v1/control/sessions', { url: handoffURL });
  const hId = hOpen.json?.session?.id;
  check('control: handoff session opens', hOpen.status === 200 && !!hId,
    JSON.stringify(hOpen.json)?.slice(0, 300));

  const hCall = apiPost(`/v1/control/sessions/${hId}/handoff`, {
    message: 'Please sign in to the fixture', timeout_ms: 30000,
  });
  let hTarget: any = null;
  for (let i = 0; i < 100 && !hTarget; i++) {
    hTarget = await pageTarget('h=1');
    if (!hTarget) await wait(100);
  }
  const hSession = hTarget ? await cdp.attach(hTarget.targetId) : '';
  if (hSession) await cdp.send('Page.enable', {}, hSession);
  const card = await waitCard(hSession, 'Your turn');
  check('handoff card appears in the page',
    card.includes('Your turn') && card.includes('Please sign in to the fixture') &&
      card.includes('Continue') && card.includes('Take back tab'),
    card.slice(0, 200));

  const rectRaw = await cdp.eval(hSession,
    `(() => {
      const h = document.querySelector('tomoshi-handoff');
      const root = h && h.shadowRoot;
      const b = root && [...root.querySelectorAll('button')].find((x) => (x.textContent || '') === 'Continue');
      if (!b) return '';
      const r = b.getBoundingClientRect();
      return JSON.stringify({ x: r.left + r.width / 2, y: r.top + r.height / 2 });
    })()`);
  check('handoff Continue is reachable from the page side', !!rectRaw, String(rectRaw));
  if (rectRaw) {
    const stillUp = () => cdp!.eval(hSession, `!!document.querySelector('tomoshi-handoff')`);
    // Fresh rect plus focus each attempt: a missed mouse click moves focus to
    // the page body, so the Enter fallback has to re-focus the button.
    const aim = async (): Promise<string> =>
      cdp!.eval(hSession,
        `(() => {
          const h = document.querySelector('tomoshi-handoff');
          const b = h && h.shadowRoot && [...h.shadowRoot.querySelectorAll('button')].find((x) => (x.textContent || '') === 'Continue');
          if (!b) return '';
          b.focus();
          const r = b.getBoundingClientRect();
          return JSON.stringify({ x: r.left + r.width / 2, y: r.top + r.height / 2 });
        })()`);
    // Mouse hit-testing can lag a just-injected shadow card; a few trusted
    // attempts (click, then Enter on the refocused button) are still a person's
    // gestures, unlike a synthetic click the isTrusted guard would refuse.
    for (let attempt = 0; attempt < 3 && (await stillUp()); attempt++) {
      const raw = await aim();
      if (!raw) break;
      const { x, y } = JSON.parse(raw);
      await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y }, hSession);
      await cdp.send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', clickCount: 1 }, hSession);
      await cdp.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', clickCount: 1 }, hSession);
      await wait(300);
      if (await stillUp()) {
        await aim();
        await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13, text: '\r' }, hSession);
        await cdp.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Enter', code: 'Enter', windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13 }, hSession);
        await wait(300);
      }
    }
  }

  const hDone = await hCall;
  check('the blocking handoff call resolves after Continue',
    hDone.status === 200 && hDone.json?.resolved === true && !hDone.json?.cancelled,
    JSON.stringify(hDone.json));
  check('the card is withdrawn after Continue', !(await cardText(hSession)).includes('Your turn'),
    String(await cardText(hSession)).slice(0, 120));

  await fetch(`http://127.0.0.1:${API_PORT}/v1/control/sessions/${hId}`, {
    method: 'DELETE',
    headers: { 'x-api-key': API_KEY },
  });

  // The second case: the session goes away while the human is still deciding.
  const h2URL = `http://localhost:${SITE_PORT}/control?h=2`;
  const h2Open = await apiPost('/v1/control/sessions', { url: h2URL });
  const h2Id = h2Open.json?.session?.id;
  const h2Call = apiPost(`/v1/control/sessions/${h2Id}/handoff`, {
    message: 'Second handoff', timeout_ms: 30000,
  });
  let h2Target: any = null;
  for (let i = 0; i < 100 && !h2Target; i++) {
    h2Target = await pageTarget('h=2');
    if (!h2Target) await wait(100);
  }
  const h2Session = h2Target ? await cdp.attach(h2Target.targetId) : '';
  if (h2Session) await cdp.send('Page.enable', {}, h2Session);
  const card2 = await waitCard(h2Session, 'Second handoff');
  check('the second handoff card appears', card2.includes('Your turn'), card2.slice(0, 200));

  await fetch(`http://127.0.0.1:${API_PORT}/v1/control/sessions/${h2Id}`, {
    method: 'DELETE',
    headers: { 'x-api-key': API_KEY },
  });
  const h2Done = await h2Call;
  check('closing the session while waiting answers handoff-cancelled',
    h2Done.status === 409 && h2Done.json?.code === 'handoff-cancelled',
    JSON.stringify(h2Done.json));
} finally {
  cdp?.close();
  chrome.kill();
  api.kill();
  site.stop();
}

assertAllPassed('E2E-B');
