// Bridge popup diagnostic: launch a real Chrome with the built extension, watch
// the extension's own websocket, pair, and print what each side did.
//
// This is the tool that found `restartSocket` claiming "connected" with no
// socket behind it. It is deliberately runtime-neutral so it runs the same way
// under either runner:
//
//   bun  test/debug/popup.ts
//   node --experimental-strip-types test/debug/popup.ts   # Node 22.6+; 23+ plain `node`
//
// Environment:
//   API_URL       API to point the popup at   (default http://127.0.0.1:7431)
//   CDP_PORT      devtools port               (default 9448)
//   BRIDGE_STATE  bridge.json to read the code from, if you want it paired
//   TARGET        chrome-mv3 | firefox-mv3    (default chrome-mv3)
//   NO_WATCH      set to 1 to skip websocket frame logging
//
// Exit code is 1 if the popup never connects or a pairing attempt fails.

import { spawn } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
// The `.ts` extension is deliberate: Node's ESM resolver does not invent one the
// way Bun does, and `allowImportingTsExtensions` makes it valid TypeScript.
import { CDP, type CdpEvent, extensionIdFromPath, resolveChrome, sleep, waitFor } from '../cdp.ts';

const HERE = dirname(fileURLToPath(import.meta.url));
const EXT = join(HERE, '..', '..', '.output', process.env.TARGET ?? 'chrome-mv3');
const API = process.env.API_URL ?? 'http://127.0.0.1:7431';
const API_PORT = new URL(API).port || '7431';
const CDP_PORT = Number(process.env.CDP_PORT ?? 9448);
const PROFILE = join(HERE, '..', '..', '.output', `.debug-profile-${CDP_PORT}`);
const WATCH = process.env.NO_WATCH !== '1';

type TargetInfo = { targetId: string; type: string; url: string };
type Status = { connected: boolean; paired: boolean; lastError?: string };

if (!existsSync(join(EXT, 'manifest.json'))) {
  console.error(`no extension build at ${EXT} — run: bun run build`);
  process.exit(1);
}

mkdirSync(PROFILE, { recursive: true });

const chrome = spawn(
  resolveChrome(),
  [
    '--headless=new',
    '--no-sandbox',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    '--no-first-run',
    '--no-default-browser-check',
    `--user-data-dir=${PROFILE}`,
    `--remote-debugging-port=${CDP_PORT}`,
    `--disable-extensions-except=${EXT}`,
    `--load-extension=${EXT}`,
    '--disable-component-extensions-with-background-pages',
    'about:blank',
  ],
  { stdio: 'ignore' },
);

// A function declaration (not a const arrow) so TypeScript treats calls as
// `never` and narrows the value the guard was checking.
function fail(message: string): never {
  console.error(`\n✗ ${message}`);
  chrome.kill();
  process.exit(1);
}

let cdp: CDP | null = null;
try {
  await waitFor(async () => {
    try {
      const res = await fetch(`http://127.0.0.1:${CDP_PORT}/json/version`, {
        signal: AbortSignal.timeout(800),
      });
      return res.ok;
    } catch {
      return false;
    }
  }, 25000, 'devtools endpoint');

  const version = (await (await fetch(`http://127.0.0.1:${CDP_PORT}/json/version`)).json()) as {
    webSocketDebuggerUrl: string;
    Browser: string;
  };
  console.log(`chrome: ${version.Browser}`);

  cdp = await CDP.connect(version.webSocketDebuggerUrl);

  // The service worker is our extension only; its URL carries the id.
  const findWorker = async (): Promise<TargetInfo | undefined> => {
    const { targetInfos } = (await cdp!.send('Target.getTargets')) as { targetInfos: TargetInfo[] };
    return targetInfos.find((t) => t.type === 'service_worker' && t.url.endsWith('/background.js'));
  };
  // The worker is lazy: on a cold profile it may not exist yet. Opening the
  // popup by the id Chrome derives from the directory wakes it (same trick the
  // E2E suites use).
  let worker = await findWorker();
  if (!worker) {
    await cdp
      .send('Target.createTarget', { url: `chrome-extension://${extensionIdFromPath(EXT)}/popup.html` })
      .catch(() => undefined);
    try {
      await waitFor(async () => Boolean(await findWorker()), 15000, 'extension service worker');
    } catch {
      fail(`the extension service worker never started from ${EXT}`);
    }
    worker = await findWorker();
  }
  if (!worker) fail('the extension service worker never started');
  const extId = new URL(worker.url).host;
  console.log(`extension: ${extId}`);

  if (WATCH) {
    const session = await cdp.attach(worker.targetId);
    await cdp.send('Network.enable', {}, session);
    cdp.onEvent((event: CdpEvent) => {
      const p = event.params as Record<string, any>;
      const payload = String(p.response?.payloadData ?? '');
      switch (event.method) {
        case 'Network.webSocketCreated':
          console.log(`  ws → ${String(p.url)}`);
          break;
        case 'Network.webSocketHandshakeResponseReceived':
          console.log(`  ws ${String(p.response?.status)}`);
          break;
        case 'Network.webSocketClosed':
          console.log('  ws closed');
          break;
        case 'Network.webSocketFrameSent':
          console.log(`  →  ${payload.slice(0, 140)}`);
          break;
        case 'Network.webSocketFrameReceived':
          console.log(`  ←  ${payload.slice(0, 140)}`);
          break;
        default:
          break;
      }
    });
  }

  const popup = (await cdp.send('Target.createTarget', {
    url: `chrome-extension://${extId}/popup.html`,
  })) as { targetId: string };
  const popupSession = await cdp.attach(popup.targetId);
  await cdp.send('Page.enable', {}, popupSession);

  const evalIn = async (expression: string): Promise<unknown> =>
    cdp!.eval(popupSession, expression) as Promise<unknown>;
  const text = async (id: string): Promise<string> =>
    String((await evalIn(`document.getElementById(${JSON.stringify(id)})?.textContent ?? ''`)) ?? '');

  await waitFor(
    async () =>
      (await evalIn(`!!document.getElementById('pairBtn')`)) === true &&
      (await text('state')) !== 'Connecting…',
    15000,
    'popup to render',
  );

  await evalIn(
    `(() => { const p = document.getElementById('port'); p.value = ${JSON.stringify(API_PORT)}; ` +
      `p.dispatchEvent(new Event('input')); document.getElementById('savePort').click(); return true; })()`,
  );
  await waitFor(async () => (await text('state')).includes('Connected'), 20000, 'connection');
  console.log(`state: ${await text('state')}`);

  const statePath = process.env.BRIDGE_STATE;
  if (statePath && existsSync(statePath)) {
    const code = String((JSON.parse(readFileSync(statePath, 'utf8')) as { code?: string }).code ?? '');
    if (!code) fail(`no pairing code in ${statePath}`);
    console.log(`pairing with ${code}`);
    // A socket that has just been repointed reconnects in ~150ms, so the first
    // ask can land with no socket at all. Same retry the popup does.
    let sent = false;
    for (let attempt = 0; attempt < 12 && !sent; attempt++) {
      const reply = String(
        await evalIn(
          `chrome.runtime.sendMessage({ kind: 'pair', code: ${JSON.stringify(code)} }).then(r => JSON.stringify(r))`,
        ),
      );
      sent = reply.includes('"sent":true');
      if (!sent) {
        console.log(`  background reply: ${reply} (retrying)`);
        await sleep(250);
      }
    }
    if (!sent) fail('the pairing frame was never sent (no open socket)');
    await sleep(1200);
  }

  const status = JSON.parse(
    String(
      await evalIn(
        `chrome.runtime.sendMessage({ kind: 'status' }).then(s => JSON.stringify({ connected: s.connected, paired: s.paired, lastError: s.lastError }))`,
      ),
    ),
  ) as Status;
  console.log(`status: connected=${status.connected} paired=${status.paired}`);
  if (status.lastError) console.log(`lastError: ${status.lastError}`);
  console.log(`error line: ${(await text('err')) || '(none)'}`);
  if (!status.connected) fail('the popup never reached the API');
} finally {
  cdp?.close();
  chrome.kill();
}
