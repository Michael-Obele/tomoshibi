// Tomoshibi Bridge — service worker.
//
// One job: keep a loopback WebSocket to the local Tomoshibi API, and when it
// asks, read or drive a page inside this browser (the one you are signed into)
// and return what the page shows. Two IO layers:
//   scripting (default) — DOM events through the extension scripting API.
//                         No debugger, no infobar, works on Firefox.
//   turbo               — chrome.debugger CDP: trusted input, full-page and
//                         accessibility-tree reads. Chrome only; shows the
//                         debugging infobar.
//
// It never types credentials, never exports cookies, never reads tabs it was
// not asked about. Everything it does lands in Tomoshibi's access log.

import { defineBackground } from 'wxt/utils/define-background';
import { browser } from 'wxt/browser';
import {
  BRIDGE_PATH,
  BUILTIN_MARKERS,
  DEFAULT_PORT,
  DEFAULT_SETTINGS,
  PROTOCOL,
  SETTINGS_KEY,
  type Action,
  type BridgeState,
  type ControlSettings,
  type FetchRequest,
  type FetchResult,
  type IO,
} from '../../utils/protocol';
import {
  detectMarkers,
  isCredentialField,
  originDrift,
  stopReason,
  type FieldAttrs,
} from '../../utils/guard';
import {
  clickTarget,
  clickBySelector,
  fillTarget,
  focusTarget,
  handoffCard,
  handleWallsPage,
  pageInfo,
  pageMotion,
  pageTreeDom,
  pressKey,
  readFieldAttrs,
  readPage,
  readText,
  removeHandoffCard,
  scrollAndCollect,
  scrollPage,
  settlePage,
  snapshotPage,
  targetAttrs,
  targetRect,
  typeIntoSelector,
  typeTarget,
  waitPage,
} from '../../utils/page';

// Named built-ins this build understands. Advertised in `hello` so a server can
// refuse to ask for something the extension does not have, instead of treating
// the omission as a successful empty result. `control` is the session lane:
// scripting actions work everywhere, and the CDP-only frames report their own
// refusal on a browser without `debugger`.
const FEATURES = ['settle', 'scroll_collect', 'page_tree', 'motion', 'control'];

// auto_walls is set by the Go fetch lane; protocol.ts has not declared it yet.
type WallsFetchRequest = FetchRequest & { auto_walls?: boolean };

// Unresolved walls use the same awaiting-human path as challenge markers, but
// name what actually needs the human (not a bot challenge).
const WALL_LOGIN_MARKER = 'login-wall';
const WALL_AGE_MARKER = 'age-wall';

interface WallsResult {
  cookie?: string;
  terms?: boolean;
  age?: string;
  login?: string;
}

// Page read caps. The server's frame limit has to hold HTML, text, tree and the
// image at once, so one place decides how much of a page comes back.
const LIMIT_HTML = 8_000_000;
const LIMIT_TEXT = 2_000_000;
const LIMIT_SHOT_B64 = 8_000_000;

const HEARTBEAT = 'tomoshibi-bridge-heartbeat';

let ws: WebSocket | null = null;
let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
let reconnectDelay = 2000;
let ownToken = ''; // the token this worker wrote itself; ignore its storage echo
// lastPairCode holds the typed code only long enough to verify the server's
// reply; lastNonce is the challenge nonce the pair frame must echo.
let lastPairCode = '';
let lastNonce = '';
let paused = false;
let paired = false;
// verified means the process answering on the port proved it holds the server
// key from pairing. Nothing is sent to it and nothing runs for it until then,
// so a squatter on the port gets neither the token nor a browser it can drive.
let verified = false;
let lastError = '';
// Last ten errors, newest first. Ephemeral by design: a worker restart empties
// it, which is right for a "what happened just now" diagnostics list.
const recentErrors: string[] = [];
let connected = false;
let allowed: string[] = [];
let lastRun: BridgeState['lastRun'] = null;

const tabsByOrigin = new Map<string, number>(); // origin -> tabId (one pinned tab per origin)
const cancelled = new Set<string>(); // fetch ids the server cancelled
let queue: Promise<void> = Promise.resolve(); // serializes runs (v1: one at a time)
// Control tabs are keyed by tab id, never one global tab: the server owns one
// session per tab and unrelated sessions must not serialize behind each other.
// MV3 can sleep this worker at any moment, so the map is mirrored to
// storage.session and rehydrated before every control frame.
interface ControlTab {
  attached: boolean;
  waiting: boolean; // a handoff tab belongs to the human until it resolves
  origin: string;
  // handoffId is the card currently pending on this tab, if any.
  handoffId?: string;
  // CDP domains enabled on this tab. Persisted because an MV3 worker wake
  // loses them, and only an enabled domain's events are forwarded.
  domains?: string[];
}

// One frame cap, matching MaxMessageBytes on the Go side. A screenshot over it
// is refused with a readable error instead of killing the socket.
const MAX_FRAME_BYTES = 24 * 1024 * 1024;
// A full-page capture of an endless feed is a memory bomb; clip it and say so.
const MAX_SHOT_HEIGHT = 20000;
// eval is bounded before it goes on the wire: a returned object can be a whole
// document, and the agent's context is what pays for it.
const MAX_EVAL_BYTES = 256 * 1024;
// A notification needs an icon and the extension ships no asset, so a small
// inline PNG keeps the manifest free of an extra file. 16x16 amber ring.
const HANDOFF_ICON =
  'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAABAAAAAQEAYAAABPYyMiAAAAIGNIUk0AAHomAACAhAAA+gAAAIDoAAB1MAAA6mAAADqYAAAXcJy6UTwAAAAGYktHRP///////wlY99wAAAAHdElNRQfqDAgVJAnplm8zAAABlklEQVRIx2NgGGDASKzCr1/nzePmVlGF8OKPQejImxBa+SCEvnsGQi//AqEXzOHmTkr6+vWuPMkOgFjIMR3CmzIfQiefJM+fcy9C6JzFEAf96IXJMOGwuALCO/OSMothIFkfah4f1Px5MBkW7Bqm2EJobS/KLEYH2nVQ8+UgdAoiCiAuU34D4d0RxmXEM86Pe5kNGBja1uyQ5mdjYNiQfnER1zMGhoCZ+nHfpBgYqkI8nn78xcAg9Z3f+e8FQg5SNUJzQHMChFczH5fFZsKdeyXfEPbrqbflzs9FCDmklQMtDUSK41IK8zGxgDj1EdPRHKBshkspLKiJBcSpV05Ec8BdnA6AxTGxgDj1d4+gOWD5a1xKYYmLWECc+uWX0Ryw0AeXUlhigiUudB/C+MQlPrh9uRglISQ3zPGH8JI3EO9nUsDcJkiJmFLPhF1BjhOEvtpAXYth5uXAC0AMB0DL6nwIz+Q/1MVzKPRxJtQ8Hqj51TAZEmtD5e8QXkILhI5UhNDKVhD6Li+EXn4eQi+MgVh45xMucwE85rB6YohtUgAAAABJRU5ErkJggg==';
// Events worth forwarding: metadata for the server's buffers and dialog state,
// never response bodies (those are fetched by the Go worker, ADR 0001).
const FORWARDED_EVENTS = new Set([
  'Network.requestWillBeSent',
  'Network.responseReceived',
  'Network.loadingFinished',
  'Network.loadingFailed',
  'Runtime.consoleAPICalled',
  'Runtime.exceptionThrown',
  'Page.javascriptDialogOpening',
  'Page.javascriptDialogClosed',
]);
const controlTabs = new Map<number, ControlTab>();
let controlTabsLoaded: Promise<void> | null = null;

export default defineBackground(() => {
  // ------------------------------------------------------------- connection

  function badge(text: string, color?: string) {
    try {
      browser.action.setBadgeText({ text });
      if (color) browser.action.setBadgeBackgroundColor({ color });
    } catch {
      /* badge is cosmetic; never let it break the bridge */
    }
  }

  // One place records a bridge error, so `lastError` and the diagnostics ring
  // buffer can never drift apart.
  function recordError(message: string) {
    lastError = message;
    recentErrors.unshift(message);
    if (recentErrors.length > 10) recentErrors.length = 10;
  }

  function send(msg: Record<string, unknown>): boolean {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(msg));
      return true;
    }
    return false;
  }

  interface Settings {
    token: string;
    serverKey: string;
    port: number;
    paused: boolean;
  }

  async function getSettings(): Promise<Settings> {
    const stored = (await browser.storage.local.get(['token', 'serverKey', 'port', 'paused'])) as
      | { token?: string; serverKey?: string; port?: number; paused?: boolean }
      | undefined;
    return {
      token: stored?.token || '',
      serverKey: stored?.serverKey || '',
      port: Number(stored?.port) || DEFAULT_PORT,
      paused: !!stored?.paused,
    };
  }

  async function connect() {
    if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) return;
    const { port } = await getSettings();
    // Re-check after the await: two callers (alarm, close handler, popup) both
    // pass the guard above and would open two sockets. The server keeps one and
    // closes the other without a close frame, so the loser reconnects and
    // replaces the winner every 2s, forever.
    if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) return;
    let socket: WebSocket;
    try {
      socket = new WebSocket(`ws://127.0.0.1:${port}${BRIDGE_PATH}`);
    } catch {
      scheduleReconnect();
      return;
    }
    ws = socket;
    // Every handler ignores events from a socket that is no longer current: a
    // late `close` from a replaced socket must not flip the badge off or queue
    // another reconnect.
    socket.onopen = () => {
      if (socket !== ws) return;
      connected = true;
      reconnectDelay = 2000;
      lastError = '';
      // The token is deliberately NOT in the hello: anything can bind a port
      // while Tomoshibi is down, and a squatter must not be handed the
      // credential just for answering. It goes out only after the server has
      // proved it knows the key saved at pairing (see onChallenge).
      verified = false;
      send({
        type: 'hello',
        protocol: PROTOCOL,
        browser: navigator.userAgent.includes('Firefox') ? 'firefox' : 'chrome',
        version: browser.runtime.getManifest().version,
        features: FEATURES,
      });
      broadcast();
    };

    socket.onmessage = (ev) => {
      if (socket !== ws) return;
      let msg: Record<string, unknown>;
      try {
        msg = JSON.parse(String(ev.data));
      } catch {
        return;
      }
      handleFrame(msg).catch((e) => console.warn('[bridge] frame failed', e));
    };

    socket.onclose = () => {
      if (socket !== ws) return;
      connected = false;
      paired = false;
      verified = false;
      badge('off', '#b91c1c');
      broadcast();
      // A control tab belongs to the server that opened it. That server is
      // gone with this socket, so close the tabs it left behind (a handoff tab
      // is the one exception: it waits for the human).
      closeControlTabs().catch(() => {
        /* best effort; a tab that cannot close is dropped from the map anyway */
      });
      scheduleReconnect();
    };

    socket.onerror = () => {
      try {
        socket.close();
      } catch {
        /* onclose handles it */
      }
    };
  }

  function scheduleReconnect() {
    if (reconnectTimer) clearTimeout(reconnectTimer);
    reconnectTimer = setTimeout(connect, reconnectDelay);
    reconnectDelay = Math.min(reconnectDelay * 2, 30000);
  }

  // Drop the current socket and come back promptly with fresh settings.
  // Deliberate changes (new port, revoked token) must not wait out a backoff
  // that has already grown to 30s, and `close()` on an already-closed socket
  // fires no event at all, so the reconnect is scheduled here rather than
  // hoped for.
  function restartSocket(delay = 150) {
    reconnectDelay = 2000;
    const old = ws;
    ws = null;
    if (reconnectTimer) clearTimeout(reconnectTimer);
    // The old socket's onclose cannot report this: it sees `socket !== ws` and
    // returns. Without clearing the flags here the popup keeps claiming
    // "Connected" while there is no socket at all, so a Pair click is sent to
    // nothing (send() finds no OPEN socket) and the user sees it do nothing.
    connected = false;
    verified = false;
    paired = false;
    broadcast();
    // Same ownership rule as onclose: the tabs went with the server we are
    // leaving (a port change or an unpair), so release them here too.
    closeControlTabs().catch(() => {
      /* best effort */
    });
    if (old) {
      try {
        old.close();
      } catch {
        /* already gone */
      }
    }
    reconnectTimer = setTimeout(connect, delay);
  }

  // -------------------------------------------------------------- handshake

  // hmacHex is the extension's half of the pairing handshake: HMAC-SHA256 in
  // the exact shape the server uses, so both sides can check each other.
  async function hmacHex(key: string, message: string): Promise<string> {
    const enc = new TextEncoder();
    const k = await crypto.subtle.importKey('raw', enc.encode(key), { name: 'HMAC', hash: 'SHA-256' }, false, [
      'sign',
    ]);
    const sig = await crypto.subtle.sign('HMAC', k, enc.encode(message));
    return [...new Uint8Array(sig)].map((b) => b.toString(16).padStart(2, '0')).join('');
  }

  // challenge answers hello. If we hold a server key we verify the proof before
  // sending the token; if we do not (never paired), there is nothing to release
  // and nothing to verify, so we wait to be told whether pairing is needed.
  async function onChallenge(raw: Record<string, unknown>) {
    const nonce = String(raw.nonce || '');
    const proof = String(raw.proof || '');
    lastNonce = nonce;
    const { token, serverKey } = await getSettings();
    if (!serverKey) return; // unpaired: the token slot is empty anyway
    const want = await hmacHex(serverKey, `tomoshibi-srv|${nonce}`);
    if (want !== proof) {
      // Something else is answering the port, or the pairing was revoked and
      // the server minted a new key. Either way: no token, no fetches. The
      // socket stays open so the user can pair again from the popup — pairing
      // is verified against the code they type, which is the only proof
      // available before any key is shared.
      verified = false;
      paired = false;
      recordError(`unverified server on port ${(await getSettings()).port}: it does not hold our pairing key. If Tomoshibi was reinstalled or its state deleted, pair again.`);
      badge('err', '#b91c1c');
      broadcast();
      return;
    }
    verified = true;
    send({ type: 'auth', token, nonce });
  }

  async function handleFrame(msg: Record<string, any>) {
    switch (msg.type) {
      case 'challenge':
        await onChallenge(msg);
        break;
      case 'pair.required':
        paired = false;
        badge('pair', '#b45309');
        broadcast();
        break;
      case 'pair.ok': {
        // Verify the server knew the code the user typed. Without this,
        // whatever answered the port could hand us a token and claim a
        // successful pairing.
        const code = lastPairCode;
        lastPairCode = '';
        const want = await hmacHex(code, `tomoshibi-pair|${msg.nonce}|${msg.token}|${msg.server_key}`);
        if (!code || want !== msg.proof) {
          verified = false;
          paired = false;
          ownToken = '';
          recordError('refused to pair: the process answering the port does not know the pairing code');
          badge('err', '#b91c1c');
          broadcast();
          if (ws)
            try {
              ws.close();
            } catch {
              /* reconnect */
            }
          break;
        }
        // Remember what we wrote so the storage echo below is not mistaken for
        // a settings change (which would close the socket we just paired on).
        ownToken = msg.token;
        await browser.storage.local.set({ token: msg.token, serverKey: msg.server_key });
        verified = true;
        paired = true;
        if (Array.isArray(msg.allowed)) allowed = msg.allowed.map(String);
        lastError = '';
        badge('on', '#15803d');
        broadcast();
        break;
      }
      case 'status':
        paired = !!msg.paired && verified;
        if (Array.isArray(msg.allowed)) allowed = msg.allowed.map(String);
        badge(paired ? 'on' : 'pair', paired ? '#15803d' : '#b45309');
        broadcast();
        break;
      case 'ping':
        send({ type: 'pong' });
        break;
      case 'error':
        recordError(String(msg.message || msg.code || 'bridge error'));
        badge('err', '#b91c1c');
        broadcast();
        break;
      case 'fetch':
        // Only an authenticated, paired server gets to drive this browser.
        if (!verified || !paired) {
          send({
            type: 'fetch.result',
            id: msg.id,
            status: 'error',
            message: 'extension is not paired with this server',
          });
          break;
        }
        queueRun(msg as FetchRequest);
        break;
      case 'cancel':
        cancelled.add(String(msg.id));
        break;
      case 'control.open':
        await onControlOpen(msg);
        break;
      case 'control.cdp':
        await onControlCDP(msg);
        break;
      case 'control.act':
        await onControlAct(msg);
        break;
      case 'control.handoff':
        await onControlHandoff(msg);
        break;
      case 'control.close':
        await onControlClose(msg);
        break;
      default:
        break;
    }
  }

  function queueRun(req: FetchRequest) {
    queue = queue
      .then(() => runFetch(req))
      .catch((e) => {
        send({
          type: 'fetch.result',
          id: req.id,
          status: 'error',
          message: String((e && e.message) || e),
        });
      });
  }

  // -------------------------------------------------------------- popup API

  browser.runtime.onMessage.addListener((msg: any, _sender, reply) => {
    (async () => {
      // The in-page card reports through here; it is the only sender of these.
      if (msg?.action === 'handoff.complete' || msg?.action === 'handoff.timeout') {
        reply(await onHandoffAnswer(msg));
        return;
      }
      switch (msg.kind) {
        case 'status': {
          // Load control tabs first so the count is the worker's real state,
          // not the empty map of a worker that just woke up.
          await loadControlTabs();
          const { port } = await getSettings();
          reply({
            connected,
            paired,
            paused,
            lastError,
            port,
            allowed,
            lastRun,
            controlSessions: controlTabs.size,
            recentErrors: [...recentErrors],
          } satisfies BridgeState);
          break;
        }
        case 'pair': {
          lastPairCode = String(msg.code || '').trim(); // kept only until pair.ok verifies it
          const sent = send({ type: 'pair', code: lastPairCode, nonce: lastNonce });
          if (!sent) recordError('not connected to Tomoshibi; the code was not sent');
          reply({ sent });
          break;
        }
        case 'forget':
          // The documented way to revoke is deleting the server's state file,
          // which mints a new server key. Without this the extension would hold
          // a key the server no longer has and never authenticate again.
          ownToken = '';
          verified = false;
          paired = false;
          allowed = [];
          lastError = '';
          await browser.storage.local.remove(['token', 'serverKey']);
          restartSocket();
          reply({ forgotten: true });
          break;
        case 'clear-history':
          await browser.storage.local.remove('history');
          broadcast();
          reply({ cleared: true });
          break;
        case 'pause':
          paused = !!msg.on;
          await browser.storage.local.set({ paused });
          broadcast();
          reply({ paused });
          break;
        case 'port':
          await browser.storage.local.set({ port: Number(msg.port) || DEFAULT_PORT });
          restartSocket();
          reply({ saved: true });
          break;
        default:
          reply({ error: 'unknown message kind' });
      }
    })();
    return true; // async reply
  });

  function broadcast() {
    browser.runtime
      .sendMessage({
        kind: 'state',
        connected,
        paired,
        paused,
        lastError,
        allowed,
        lastRun,
        controlSessions: controlTabs.size,
      })
      .catch(() => {
        /* no popup open */
      });
  }

  // -------------------------------------------------------------- fetch run

  async function runFetch(req: WallsFetchRequest) {
    const started = Date.now();
    let fetchTabId = 0;
    const reply = (extra: Partial<FetchResult>) =>
      send({ type: 'fetch.result', id: req.id, ms: Date.now() - started, tab_id: fetchTabId || undefined, ...extra });
    const isCancelled = () => cancelled.has(req.id);

    try {
      if (paused) {
        reply({ status: 'paused', message: 'bridge is paused' });
        return;
      }
      if (!verified || !paired) {
        reply({ status: 'error', message: 'extension is not paired with this server' });
        return;
      }
      // A queued run may have been cancelled while it waited its turn; do not
      // navigate the user's tab for work nobody is waiting for.
      if (isCancelled()) {
        reply({ status: 'error', message: 'cancelled' });
        return;
      }
      const io: IO = req.io === 'turbo' ? 'turbo' : 'scripting';
      const origin = new URL(req.url).origin;
      const tabId = await tabFor(req.url, req.timeout_ms);
      fetchTabId = tabId;
      if (isCancelled()) {
        reply({ status: 'error', message: 'cancelled' });
        return;
      }

      const out =
        io === 'turbo'
          ? await runTurbo(req, tabId, isCancelled, origin)
          : await runScripting(req, tabId, isCancelled, origin);

      // The page may have navigated itself (a redirect, a meta refresh, a click
      // that leads somewhere else). Driving on into a different origin, or
      // reading it back as if it were the requested page, is exactly the
      // cross-origin step this bridge must not take quietly. The per-action
      // checks inside the layers catch it during the run; this is the last word.
      const drift = originDrift(origin, out.final_url);
      if (drift) {
        reply({ status: 'error', message: drift });
        return;
      }
      lastRun = { origin, ms: Date.now() - started, actions: out.actions_run?.length || 0, at: Date.now() };
      reply(out);
      broadcast();
    } catch (e) {
      const message = String((e as { message?: unknown })?.message || e);
      // "paused" is a distinct outcome, not an error: the server reports it as
      // the paused code rather than a failure to fetch.
      reply({ status: message === 'paused' ? 'paused' : 'error', message });
    } finally {
      cancelled.delete(req.id);
    }
  }

  // assertSameOrigin throws when the tab has left the origin the fetch was
  // allowed to drive. Called between actions, not only at the end: by the time
  // the read-back happens, the typing has already happened.
  async function assertSameOrigin(tabId: number, wantOrigin: string) {
    let tab;
    try {
      tab = await browser.tabs.get(tabId);
    } catch {
      throw new Error('tab closed');
    }
    const drift = originDrift(wantOrigin, tab && tab.url);
    if (drift) throw new Error(drift);
  }

  // One pinned tab per origin, reused across fetches, left open on a handoff so
  // the human can clear whatever it is and retry.
  async function tabFor(rawUrl: string, timeoutMs?: number): Promise<number> {
    const origin = new URL(rawUrl).origin;
    const existingId = tabsByOrigin.get(origin);
    if (existingId != null) {
      try {
        await browser.tabs.get(existingId);
        await browser.tabs.update(existingId, { url: rawUrl, active: true });
        await waitTabComplete(existingId, timeoutMs);
        return existingId;
      } catch {
        // The pinned tab is unusable (closed, or it never finished loading).
        // Drop it rather than leaving it in the window for the next fetch to
        // duplicate.
        tabsByOrigin.delete(origin);
        try {
          await browser.tabs.remove(existingId);
        } catch {
          /* already gone */
        }
      }
    }
    const tab = await browser.tabs.create({ url: rawUrl, active: true });
    if (tab.id == null) throw new Error('tab could not be created');
    tabsByOrigin.set(origin, tab.id);
    await waitTabComplete(tab.id, timeoutMs);
    return tab.id;
  }

  async function waitTabComplete(tabId: number, timeoutMs = 45000) {
    const deadline = Date.now() + timeoutMs;
    // Give the navigation a moment to leave the previous 'complete' state.
    await sleep(150);
    while (Date.now() < deadline) {
      let tab;
      try {
        tab = await browser.tabs.get(tabId);
      } catch {
        throw new Error('tab closed');
      }
      if (!tab) throw new Error('tab closed');
      if (tab.status === 'complete') return;
      await sleep(200);
    }
    throw new Error('tab did not finish loading in time');
  }

  // --------------------------------------------------------- shared tail

  // One definition of wall handling for both IO layers: handleWallsPage() is
  // passed by reference to scripting, and toString() to turbo's evaluate.
  // Returns markers for walls that need a human; acted steps land in actionsRun.
  async function runWalls(
    exec: () => Promise<unknown>,
    actionsRun: NonNullable<FetchResult['actions_run']>,
  ): Promise<string[]> {
    let result: WallsResult;
    try {
      result = (await exec()) as WallsResult;
    } catch {
      return [];
    }
    if (!result || typeof result !== 'object') return [];
    let acted = false;
    if (result.cookie) {
      actionsRun.push({ type: 'wall:cookie', ok: true });
      acted = true;
    }
    if (result.terms === true) {
      actionsRun.push({ type: 'wall:terms', ok: true });
      acted = true;
    }
    if (result.age === 'affirmed') {
      actionsRun.push({ type: 'wall:age', ok: true });
      acted = true;
    }
    if (result.login === 'dismissed') {
      actionsRun.push({ type: 'wall:login', ok: true });
      acted = true;
    }
    // A dismissed overlay can remove itself asynchronously; give the DOM a beat.
    if (acted) await sleep(200);
    const markers: string[] = [];
    if (result.login === 'needs-credentials') markers.push(WALL_LOGIN_MARKER);
    if (result.age === 'needs-data') markers.push(WALL_AGE_MARKER);
    return markers;
  }

  // Everything both layers do after the actions have run: settle, collect,
  // read, marker detection, tree and motion. One implementation so the two
  // layers cannot drift apart on the part the server actually consumes.
  async function readViaInject(
    tabId: number,
    req: WallsFetchRequest,
    isCancelled: () => boolean,
    origin: string,
    actionsRun: FetchResult['actions_run'],
  ): Promise<FetchResult> {
    const out: FetchResult = { status: 'ok', io: 'scripting', actions_run: actionsRun, settled_ms: -1 };

    // scroll_collect runs before settle and before the read: the whole point is
    // that the content does not exist until you have scrolled to it.
    if (req.scroll_collect) {
      const collected = (await inject(tabId, scrollAndCollect as (...a: any[]) => any, [
        req.scroll_collect,
      ])) as FetchResult['collected'];
      out.collected = collected;
      if (stopReason(isCancelled(), paused)) {
        out.status = stopReason(isCancelled(), paused) as FetchResult['status'];
        return out;
      }
      await assertSameOrigin(tabId, origin);
    }

    if (req.settle) {
      const settled = (await inject(tabId, settlePage as (...a: any[]) => any, [req.settle])) as {
        settled: boolean;
        ms: number;
        reason: string;
      };
      out.settled_ms = settled?.ms ?? -1;
    } else {
      await sleep(req.settle_ms || 300);
    }
    await assertSameOrigin(tabId, origin);

    let wallMarkers: string[] = [];
    if (req.auto_walls) {
      wallMarkers = await runWalls(
        () => inject(tabId, handleWallsPage as (...a: any[]) => any),
        actionsRun!,
      );
      if (wallMarkers.length) await assertSameOrigin(tabId, origin);
    }

    const page = (await inject(tabId, readPage as (...a: any[]) => any, [LIMIT_HTML, LIMIT_TEXT])) as {
      url: string;
      title: string;
      text: string;
      html: string;
      truncated: boolean;
      status: number;
    };
    out.final_url = page.url;
    out.title = page.title;
    out.text = page.text;
    out.html = page.html;
    out.html_truncated = page.truncated;
    if (page.status) out.http_status = page.status;

    const markers = detectMarkers(page, BUILTIN_MARKERS);
    markers.push(...wallMarkers);
    if (markers.length) {
      out.status = 'awaiting-human';
      out.markers = markers;
    }

    if (req.page_tree === 'dom' || req.page_tree === 'both') {
      out.tree = (await inject(tabId, pageTreeDom as (...a: any[]) => any, [
        req.page_tree_options || {},
      ])) as FetchResult['tree'];
    }
    if (req.motion) {
      out.motion = (await inject(tabId, pageMotion as (...a: any[]) => any, [])) as FetchResult['motion'];
    }

    if (req.screenshot) {
      await scriptingScreenshot(tabId, out, actionsRun!);
    }
    return out;
  }

  function sleep(ms: number) {
    return new Promise((r) => setTimeout(r, ms));
  }

  async function inject(tabId: number, func: (...args: any[]) => any, args: any[] = []): Promise<unknown> {
    const results = await browser.scripting.executeScript({ target: { tabId }, func, args });
    const first = results && results[0];
    if (!first) throw new Error('script injection returned nothing');
    // Chrome rejects on a throwing injection; Firefox reports it on the result.
    const injected = first as { result?: unknown; error?: unknown };
    if (injected.error) {
      const err = injected.error as { message?: unknown } | string;
      throw new Error(String(typeof err === 'string' ? err : err?.message || err));
    }
    return injected.result;
  }

  // ---------------------------------------------------------- scripting layer

  async function runScripting(
    req: WallsFetchRequest,
    tabId: number,
    isCancelled: () => boolean,
    origin: string,
  ): Promise<FetchResult> {
    const actionsRun: NonNullable<FetchResult['actions_run']> = [];

    if (req.wait_selector) {
      // The request-level wait is the assertion that the page it wants has
      // loaded. It is fatal on both layers: returning a page that never
      // rendered is the silent failure the recipes exist to prevent. Inside
      // `actions`, a wait stays advisory (a missed click should not lose a page).
      await scriptingWaitSelector(tabId, req.wait_selector, req.timeout_ms);
    }
    for (const action of req.actions || []) {
      const stop = stopReason(isCancelled(), paused);
      if (stop) return { status: stop, io: 'scripting', actions_run: actionsRun, message: stop };
      // Between actions, not just at the end: by the time the read-back happens
      // the typing has already happened.
      await assertSameOrigin(tabId, origin);
      actionsRun.push(await runScriptingAction(tabId, action, req.timeout_ms, origin));
    }

    return readViaInject(tabId, req, isCancelled, origin, actionsRun);
  }

  async function runScriptingAction(
    tabId: number,
    action: Action,
    timeoutMs: number | undefined,
    origin: string,
  ) {
    const done = (ok: boolean, error?: unknown) => ({
      type: action.type,
      ok,
      error: error ? String((error as any)?.message || error) : undefined,
    });
    try {
      switch (action.type) {
        case 'wait_ms':
          await sleep(action.ms || 1000);
          return done(true);
        case 'wait_selector': {
          const [ok, error] = await toTuple(scriptingWaitSelector(tabId, action.selector!, timeoutMs));
          return done(ok, error);
        }
        case 'wait_for_function':
          return done(false, 'wait_for_function requires io: turbo');
        case 'evaluate':
          return done(false, 'evaluate requires io: turbo');
        case 'scroll_to_bottom':
          await inject(tabId, () => window.scrollTo(0, document.body.scrollHeight));
          return done(true);
        case 'scroll_by':
          await inject(tabId, (px: number) => window.scrollBy(0, px), [action.px || 800]);
          return done(true);
        case 'scroll_down':
          await inject(tabId, (px: number) => window.scrollBy(0, px || window.innerHeight), [action.px || 0]);
          return done(true);
        case 'click':
          await inject(tabId, clickBySelector as (...a: any[]) => any, [action.selector]);
          return done(true);
        case 'type': {
          // The bridge drives pages, never accounts: a password, one-time code
          // or card field is refused outright rather than trusted to a recipe.
          const field = (await inject(tabId, readFieldAttrs as (...a: any[]) => any, [
            action.selector,
          ])) as FieldAttrs & { missing?: boolean };
          if (field && !field.missing && isCredentialField(field)) {
            return done(
              false,
              `refusing to type into a credential field (${action.selector}): the bridge never enters passwords or codes`,
            );
          }
          await inject(tabId, typeIntoSelector as (...a: any[]) => any, [action.selector, action.text || '']);
          return done(true);
        }
        case 'press':
          await inject(tabId, pressKey as (...a: any[]) => any, [action.key || 'Enter']);
          return done(true);
        case 'navigate': {
          // A navigate that leaves the origin would be driving another site with
          // the user's session; the request declares the origin it may touch.
          const drift = originDrift(origin, action.url);
          if (drift) return done(false, drift);
          await browser.tabs.update(tabId, { url: action.url });
          await waitTabComplete(tabId, timeoutMs);
          return done(true);
        }
        default:
          return done(false, `unknown action ${action.type}`);
      }
    } catch (e) {
      // Actions warn and continue: one failed click must not lose a page that is
      // otherwise readable.
      return done(false, e);
    }
  }

  async function scriptingWaitSelector(tabId: number, selector: string, timeoutMs = 20000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const found = await inject(tabId, (sel: string) => !!document.querySelector(sel), [selector]).catch(
        () => false,
      );
      if (found) return { type: 'wait_selector', ok: true };
      await sleep(250);
    }
    throw new Error(`selector ${selector} did not appear`);
  }

  async function scriptingScreenshot(
    tabId: number,
    out: FetchResult,
    actionsRun: NonNullable<FetchResult['actions_run']>,
  ) {
    try {
      await browser.tabs.update(tabId, { active: true });
      // captureVisibleTab captures the ACTIVE tab of a window, so a human
      // switching tabs between the two calls would put an unrelated page on the
      // wire. Re-read the active tab and refuse rather than screenshot the wrong
      // thing.
      const [active] = await browser.tabs.query({ active: true, lastFocusedWindow: true });
      if (!active || active.id !== tabId) {
        actionsRun.push({ type: 'screenshot', ok: false, error: 'another tab became active; screenshot skipped' });
        return;
      }
      const dataUrl = await browser.tabs.captureVisibleTab({ format: 'png' });
      const b64 = dataUrl.slice(dataUrl.indexOf(',') + 1);
      if (b64.length > LIMIT_SHOT_B64) {
        // A frame over the server's read limit closes the socket, which would
        // take the whole fetch down with it. Drop the image and say so.
        actionsRun.push({
          type: 'screenshot',
          ok: false,
          error: `screenshot too large (${b64.length} bytes); use full_page: false`,
        });
        return;
      }
      out.screenshot_b64 = b64;
      actionsRun.push({ type: 'screenshot', ok: true });
    } catch (e) {
      actionsRun.push({ type: 'screenshot', ok: false, error: String((e as any)?.message || e) });
    }
  }

  function toTuple<T>(promise: Promise<T>): Promise<[true, undefined] | [false, unknown]> {
    return promise.then<[true, undefined]>(() => [true, undefined]).catch((e) => [false, e] as [false, unknown]);
  }

  // --------------------------------------------------------------- turbo layer

  async function runTurbo(
    req: WallsFetchRequest,
    tabId: number,
    isCancelled: () => boolean,
    origin: string,
  ): Promise<FetchResult> {
    const actionsRun: NonNullable<FetchResult['actions_run']> = [];
    // Firefox has no chrome.debugger: fail with the reason a person can act on
    // rather than "cannot read properties of undefined".
    const dbg = (browser as any).debugger;
    if (!dbg || !dbg.attach) {
      throw new Error('io: turbo needs Chrome (this browser has no debugger API); use io: scripting');
    }
    const target = { tabId };
    await dbg.attach(target, '1.3');
    try {
      const sendCmd = (method: string, params?: Record<string, unknown>) => dbg.sendCommand(target, method, params);
      const evaluate = async (expression: string) => {
        const r = await sendCmd('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true });
        if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || 'evaluate failed');
        return r.result ? r.result.value : undefined;
      };

      if (req.wait_selector) {
        const waited = await turboWait(
          evaluate,
          `!!document.querySelector(${JSON.stringify(req.wait_selector)})`,
          req.timeout_ms,
          'wait_selector',
        );
        if (!waited.ok) throw new Error(`selector ${req.wait_selector} did not appear`);
      }

      for (const action of req.actions || []) {
        const stop = stopReason(isCancelled(), paused);
        if (stop) return { status: stop, io: 'turbo', actions_run: actionsRun, message: stop };
        await assertSameOrigin(tabId, origin);
        actionsRun.push(await runTurboAction(sendCmd, evaluate, action, req.timeout_ms, origin));
      }

      // scroll_collect and settle run in the page, through CDP. Same functions
      // as the scripting layer: one definition of "collected" and "settled".
      let collected: FetchResult['collected'];
      if (req.scroll_collect) {
        const raw = await evaluate(`(${scrollAndCollect.toString()})(${JSON.stringify(req.scroll_collect)})`);
        collected = raw as FetchResult['collected'];
        await assertSameOrigin(tabId, origin);
      }

      let settledMs = -1;
      if (req.settle) {
        const raw = await evaluate(`(${settlePage.toString()})(${JSON.stringify(req.settle)})`);
        settledMs = (raw as { ms?: number })?.ms ?? -1;
      } else {
        await sleep(req.settle_ms || 300);
      }
      await assertSameOrigin(tabId, origin);

      let wallMarkers: string[] = [];
      if (req.auto_walls) {
        wallMarkers = await runWalls(
          () => evaluate(`(${handleWallsPage.toString()})()`),
          actionsRun,
        );
        if (wallMarkers.length) await assertSameOrigin(tabId, origin);
      }

      // Same fields, same caps as the scripting layer: readPage() is the single
      // source of that contract, serialised the same way.
      const page = (await evaluate(
        `(${readPage.toString()})(${LIMIT_HTML},${LIMIT_TEXT})`,
      )) as {
        url: string;
        title: string;
        text: string;
        html: string;
        truncated: boolean;
        status: number;
      };
      const out: FetchResult = {
        status: 'ok',
        io: 'turbo',
        actions_run: actionsRun,
        settled_ms: settledMs,
        collected,
        final_url: page.url,
        title: page.title,
        text: page.text,
        html: page.html,
        html_truncated: page.truncated,
      };
      if (page.status) out.http_status = page.status;

      const markers = detectMarkers(page, BUILTIN_MARKERS);
      markers.push(...wallMarkers);
      if (markers.length) {
        out.status = 'awaiting-human';
        out.markers = markers;
      }

      if (req.page_tree === 'ax' || req.page_tree === 'both') {
        out.tree = await turboA11yTree(sendCmd);
      }
      if (req.page_tree === 'dom') {
        out.tree = (await evaluate(
          `(${pageTreeDom.toString()})(${JSON.stringify(req.page_tree_options || {})})`,
        )) as FetchResult['tree'];
      }
      if (req.motion) {
        out.motion = (await evaluate(`(${pageMotion.toString()})()`)) as FetchResult['motion'];
      }

      if (req.screenshot) {
        try {
          const shot = await sendCmd('Page.captureScreenshot', {
            format: 'png',
            captureBeyondViewport: !!req.full_page,
          });
          if (shot.data && shot.data.length > LIMIT_SHOT_B64) {
            actionsRun.push({
              type: 'screenshot',
              ok: false,
              error: `screenshot too large (${shot.data.length} bytes); use full_page: false`,
            });
          } else {
            out.screenshot_b64 = shot.data;
            actionsRun.push({ type: 'screenshot', ok: true });
          }
        } catch (e) {
          actionsRun.push({ type: 'screenshot', ok: false, error: String((e as any)?.message || e) });
        }
      }
      return out;
    } finally {
      try {
        await dbg.detach(target);
      } catch {
        /* already gone */
      }
    }
  }

  // turboA11yTree reads the real accessibility tree and folds the flat node
  // list into something a model can walk. This is the layer that knows a nav is
  // a navigation and a carousel is a list, which the DOM outline can only
  // guess at.
  async function turboA11yTree(sendCmd: (m: string, p?: Record<string, unknown>) => Promise<any>) {
    await sendCmd('Accessibility.enable');
    const { nodes } = await sendCmd('Accessibility.getFullAXTree');
    const byId = new Map<string, any>();
    for (const n of nodes || []) byId.set(n.nodeId, n);
    const seen = new Set<string>();
    let budget = 1200;

    const walk = (node: any, depth: number): any => {
      if (!node || seen.has(node.nodeId) || budget <= 0 || depth > 16) return null;
      seen.add(node.nodeId);
      budget--;
      const role = node.role?.value || 'generic';
      const name = node.name?.value || '';
      if (node.ignored && role === 'generic' && !name) return null;
      const kids: any[] = [];
      for (const childId of node.childIds || []) {
        const child = walk(byId.get(childId), depth + 1);
        if (child) kids.push(child);
      }
      const out: Record<string, unknown> = { tag: role, role, path: role, text_len: name.length, visible: !node.ignored };
      if (name) out.text = name.slice(0, 200);
      if (kids.length) out.children = kids;
      return out;
    };

    const root = (nodes || []).find((n: any) => !n.parentId) || nodes?.[0];
    return walk(root, 0);
  }

  async function runTurboAction(
    sendCmd: (m: string, p?: Record<string, unknown>) => Promise<any>,
    evaluate: (e: string) => Promise<any>,
    action: Action,
    timeoutMs: number | undefined,
    origin: string,
  ) {
    const done = (ok: boolean, error?: unknown) => ({
      type: action.type,
      ok,
      error: error ? String((error as any)?.message || error) : undefined,
    });
    try {
      switch (action.type) {
        case 'wait_ms':
          await sleep(action.ms || 1000);
          return done(true);
        case 'wait_selector':
          return turboWait(
            evaluate,
            `!!document.querySelector(${JSON.stringify(action.selector)})`,
            timeoutMs,
            'wait_selector',
          );
        case 'wait_for_function':
          return turboWait(evaluate, `(${action.script})`, timeoutMs, 'wait_for_function');
        case 'evaluate': {
          await evaluate(`(${action.script})`);
          return done(true);
        }
        case 'scroll_to_bottom':
          await evaluate('window.scrollTo(0, document.body.scrollHeight)');
          return done(true);
        case 'scroll_by':
          await evaluate(`window.scrollBy(0, ${action.px || 800})`);
          return done(true);
        case 'scroll_down':
          await evaluate(`window.scrollBy(0, ${action.px || 0} || window.innerHeight)`);
          return done(true);
        case 'click': {
          const rectRaw = await evaluate(
            `(() => { const el = document.querySelector(${JSON.stringify(action.selector)}); if (!el) return null; el.scrollIntoView({block:'center'}); const r = el.getBoundingClientRect(); return JSON.stringify({x: r.left + r.width/2, y: r.top + r.height/2}); })()`,
          );
          if (!rectRaw) throw new Error(`click: no element for ${action.selector}`);
          const { x, y } = JSON.parse(rectRaw);
          await sleep(150);
          await sendCmd('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', clickCount: 1 });
          await sendCmd('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', clickCount: 1 });
          return done(true);
        }
        case 'type': {
          const fieldRaw = await evaluate(
            `(() => { const el = document.querySelector(${JSON.stringify(action.selector)}); if (!el) return null; return JSON.stringify({tag: el.tagName, type: el.getAttribute('type'), name: el.getAttribute('name') || el.name, id: el.id, autocomplete: el.getAttribute('autocomplete')}); })()`,
          );
          if (fieldRaw && isCredentialField(JSON.parse(fieldRaw))) {
            return done(
              false,
              `refusing to type into a credential field (${action.selector}): the bridge never enters passwords or codes`,
            );
          }
          await evaluate(
            `(() => { const el = document.querySelector(${JSON.stringify(action.selector)}); if (!el) throw new Error('type: no element'); el.focus(); return true; })()`,
          );
          await sendCmd('Input.insertText', { text: action.text || '' });
          return done(true);
        }
        case 'press': {
          const key = action.key || 'Enter';
          const base = { key, code: key, windowsVirtualKeyCode: keyCode(key), nativeVirtualKeyCode: keyCode(key) };
          const down = key === 'Enter' ? { ...base, text: '\r', unmodifiedText: '\r' } : base;
          await sendCmd('Input.dispatchKeyEvent', { type: 'keyDown', ...down });
          await sendCmd('Input.dispatchKeyEvent', { type: 'keyUp', ...base });
          return done(true);
        }
        case 'navigate': {
          const drift = originDrift(origin, action.url);
          if (drift) return done(false, drift);
          await sendCmd('Page.navigate', { url: action.url });
          await turboWait(evaluate, `document.readyState === 'complete'`, timeoutMs, 'navigate');
          return done(true);
        }
        default:
          return done(false, `unknown action ${action.type}`);
      }
    } catch (e) {
      return done(false, e);
    }
  }

  async function turboWait(
    evaluate: (e: string) => Promise<any>,
    expression: string,
    timeoutMs = 20000,
    label = 'wait',
  ) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const ok = await evaluate(expression).catch(() => false);
      if (ok) return { type: label, ok: true };
      await sleep(250);
    }
    return { type: label, ok: false, error: `${label}: condition not met in ${timeoutMs}ms` };
  }

  function keyCode(key: string) {
    switch (key) {
      case 'Enter':
        return 13;
      case 'Tab':
        return 9;
      case 'Escape':
        return 27;
      default:
        return 0;
    }
  }

  // ------------------------------------------------------------ control lane

  // storage.session survives an MV3 worker sleep; the in-memory map is only
  // the fast copy. Older browsers without it still work for the life of the
  // worker, which is the best that can be done without a storage API.
  async function controlStore(): Promise<any | null> {
    try {
      return (browser as any).storage?.session ?? null;
    } catch {
      return null;
    }
  }

  // Read at use time, never cached: the options page writes storage.local and
  // this worker may have slept since.
  async function getControlSettings(): Promise<ControlSettings> {
    const stored = (await browser.storage.local.get(SETTINGS_KEY)) as {
      settings?: Partial<ControlSettings>;
    };
    return { ...DEFAULT_SETTINGS, ...(stored.settings || {}) };
  }

  // The agent window is remembered in storage.session: it should outlive a
  // worker sleep but not a browser restart, which is exactly that lifetime.
  async function openAgentTab(url: string): Promise<any> {
    const store = await controlStore();
    const saved = store ? Number((await store.get('agentWindow'))?.agentWindow) : 0;
    if (saved) {
      try {
        await browser.windows.get(saved);
        return browser.tabs.create({ url, active: false, windowId: saved });
      } catch {
        /* the window was closed since */
      }
    }
    const win = await browser.windows.create({ url, focused: false });
    const tab = win?.tabs?.[0];
    if (win?.id == null || tab?.id == null) throw new Error('agent window could not be created');
    if (store) await store.set({ agentWindow: win.id });
    return tab;
  }

  // Grouping: shared is one "Tomoshi" group per window; session is one group
  // per control session so two agents are distinguishable. No tabGroups (or
  // no grouping support) is a quiet no-op, never a failed open.
  async function groupControlTab(tabId: number, windowId: number, title: string, collapse: boolean) {
    const tabsApi = browser.tabs as any;
    const groupsApi = (browser as any).tabGroups;
    if (!tabsApi?.group || !groupsApi?.update) return;
    try {
      let groupId: number | undefined;
      if (groupsApi.query) {
        const found = await groupsApi.query({ title, windowId });
        groupId = found?.[0]?.id;
      }
      if (groupId == null) {
        groupId = await tabsApi.group({ tabIds: [tabId], createProperties: { windowId } });
        await groupsApi.update(groupId, { title });
      } else {
        await tabsApi.group({ tabIds: [tabId], groupId });
      }
      if (collapse) await groupsApi.update(groupId, { collapsed: true });
    } catch {
      /* cosmetic: an ungrouped tab still works */
    }
  }

  async function ungroupControlTab(tabId: number) {
    try {
      await (browser.tabs as any).ungroup?.(tabId);
    } catch {
      /* not grouped, or no tab groups in this browser */
    }
  }

  // A collapsed group is not rendered, and CDP input/screenshots need a
  // rendered tab. Expand it when the agent needs the tab; the user can
  // collapse it again afterwards.
  async function expandTabGroup(tabId: number) {
    const groupsApi = (browser as any).tabGroups;
    try {
      const tab = await browser.tabs.get(tabId);
      if (tab?.groupId == null || tab.groupId < 0 || !groupsApi?.get) return;
      const group = await groupsApi.get(tab.groupId);
      if (group?.collapsed) await groupsApi.update(tab.groupId, { collapsed: false });
    } catch {
      /* not grouped, or no tab groups */
    }
  }

  // Everything the options page can change about a tab, applied in one place.
  async function applyTabSettings(
    tab: any,
    settings: ControlSettings,
    sessionID: string,
  ) {
    if (settings.muteAgentTabs) {
      await browser.tabs.update(tab.id, { muted: true }).catch(() => {});
    }
    if (settings.tabGrouping === 'none' || tab.windowId == null) return;
    const title =
      settings.tabGrouping === 'session'
        ? `Tomoshi ${(sessionID.replace(/^ctl_/, '') || String(tab.id)).slice(0, 6)}`
        : 'Tomoshi';
    await groupControlTab(tab.id, tab.windowId, title, settings.collapseGroups === 'auto');
  }

  function handoffNotificationID(tabId: number, handoffId: string): string {
    return `handoff:${tabId}:${handoffId}`;
  }

  // A handoff is the one moment the agent is blocked on a person, so it is the
  // one event worth a notification. Best effort: the in-page card is the real
  // handoff and a browser without the API still shows it.
  async function notifyHandoff(tabId: number, handoffId: string, origin: string, message: string) {
    const notes = (browser as any).notifications;
    if (!notes?.create) return;
    try {
      await notes.create(handoffNotificationID(tabId, handoffId), {
        type: 'basic',
        iconUrl: HANDOFF_ICON,
        title: 'Tomoshi needs your help',
        message: message || 'Continue in the agent tab',
        contextMessage: origin,
      });
    } catch {
      /* notifications are an affordance, never a requirement */
    }
  }

  async function clearHandoffNotification(tabId: number, handoffId?: string) {
    const notes = (browser as any).notifications;
    if (!notes?.clear || !handoffId) return;
    try {
      await notes.clear(handoffNotificationID(tabId, handoffId));
    } catch {
      /* never shown */
    }
  }

  async function focusTab(tabId: number) {
    try {
      await expandTabGroup(tabId);
      const tab = await browser.tabs.update(tabId, { active: true });
      if (tab?.windowId != null) await browser.windows.update(tab.windowId, { focused: true });
    } catch {
      /* the tab is gone */
    }
  }

  async function loadControlTabs(): Promise<void> {
    if (!controlTabsLoaded) {
      controlTabsLoaded = (async () => {
        try {
          const store = await controlStore();
          const raw = store ? (await store.get('controlTabs'))?.controlTabs : null;
          if (Array.isArray(raw)) {
            for (const entry of raw) {
              const id = Number(entry?.[0]);
              const st = entry?.[1] || {};
              if (Number.isFinite(id)) {
                controlTabs.set(id, {
                  attached: !!st.attached,
                  waiting: !!st.waiting,
                  origin: String(st.origin || ''),
                  handoffId: st.handoffId ? String(st.handoffId) : undefined,
                  domains: Array.isArray(st.domains) ? st.domains.map(String) : [],
                });
              }
            }
          }
        } catch {
          /* an empty map is still a working lane */
        }
      })();
    }
    return controlTabsLoaded;
  }

  async function saveControlTabs(): Promise<void> {
    try {
      const store = await controlStore();
      if (store) await store.set({ controlTabs: [...controlTabs.entries()] });
    } catch {
      /* best effort: the in-memory map is authoritative for this worker */
    }
  }

  // Control run history, metadata only: origin, open/close and a timestamp. No
  // URLs, titles or page text. Owned by the background (the single state owner),
  // read and cleared by the side panel.
  async function recordHistory(state: 'open' | 'close', origin: string): Promise<void> {
    const stored = (await browser.storage.local.get('history')) as { history?: unknown };
    const list = Array.isArray(stored.history) ? (stored.history as Record<string, unknown>[]) : [];
    list.push({ origin, state, at: Date.now() });
    await browser.storage.local.set({ history: list.slice(-50) });
  }

  async function dropControlTab(tabId: number): Promise<void> {
    await loadControlTabs();
    const st = controlTabs.get(tabId);
    if (!st) return;
    // A tab the human closed while a handoff was pending still has to answer
    // the blocked call, or the agent waits out its whole timeout for nothing.
    if (st.waiting && st.handoffId) {
      send({ type: 'handoff.complete', handoff_id: st.handoffId, cancelled: true });
    }
    controlTabs.delete(tabId);
    await saveControlTabs();
    broadcast();
  }

  async function markControlDetached(tabId: number): Promise<void> {
    await loadControlTabs();
    const st = controlTabs.get(tabId);
    if (!st || !st.attached) return;
    st.attached = false;
    await saveControlTabs();
    broadcast();
  }

  // A control tab belongs to the server that opened it. When that socket dies
  // the tab is orphaned, so close it. A handoff tab is the exception twice
  // over: the card is withdrawn and the tab is left open for the human, who
  // now owns it.
  async function closeControlTabs(): Promise<void> {
    await loadControlTabs();
    const dbg = (browser as any).debugger;
    let changed = false;
    for (const [tabId, st] of [...controlTabs.entries()]) {
      if (st.waiting) {
        await inject(tabId, removeHandoffCard as (...a: any[]) => any, [st.handoffId || '']).catch(() => {});
        await clearHandoffNotification(tabId, st.handoffId);
        // The tab is the human's now: leave it outside the agent's group.
        await ungroupControlTab(tabId);
        // The agent is gone; release the debugger so the human keeps the tab
        // without an infobar. The tab itself is never closed here.
        if (st.attached && dbg?.detach) {
          try {
            await dbg.detach({ tabId });
          } catch {
            /* already detached */
          }
        }
        controlTabs.delete(tabId);
        changed = true;
        continue;
      }
      if (st.attached && dbg?.detach) {
        try {
          await dbg.detach({ tabId });
        } catch {
          /* already detached */
        }
      }
      try {
        await browser.tabs.remove(tabId);
      } catch {
        /* already closed */
      }
      controlTabs.delete(tabId);
      changed = true;
    }
    await saveControlTabs();
    if (changed) broadcast();
  }

  // One background tab per control.open; the server owns what runs in it.
  async function onControlOpen(msg: Record<string, any>) {
    const id = String(msg.id || '');
    let tabId: number | null = null;
    try {
      await loadControlTabs();
      if (!verified || !paired) throw new Error('extension is not paired with this server');
      const url = String(msg.url || 'about:blank');
      const settings = await getControlSettings();
      const tab =
        settings.openWindow === 'separate'
          ? await openAgentTab(url)
          : await browser.tabs.create({ url, active: false });
      if (tab.id == null) throw new Error('tab could not be created');
      tabId = tab.id;
      let origin = '';
      try {
        origin = new URL(tab.url || url).origin;
      } catch {
        origin = '';
      }
      controlTabs.set(tab.id, { attached: false, waiting: false, origin, domains: [] });
      // The group title uses the Go session id when the server sent one; the
      // M0 one-shot open has no session, so its request id is the label.
      await applyTabSettings(tab, settings, String(msg.session_id || id));
      await saveControlTabs();
      await recordHistory('open', origin);
      broadcast();
      // The API takes its first snapshot immediately after open, so the page
      // has to be there before control.opened says it is ready.
      await waitTabComplete(tab.id, 15000);
      send({ type: 'control.opened', id, tab_id: tab.id, window_id: tab.windowId, url: tab.url || url });
      pageStatus(tab.id, 'attached', 'session');
    } catch (e) {
      if (tabId != null) {
        controlTabs.delete(tabId);
        await saveControlTabs();
        broadcast();
        try {
          await browser.tabs.remove(tabId);
        } catch {
          /* already gone */
        }
      }
      send({ type: 'control.result', id, ok: false, error: String((e as any)?.message || e) });
    }
  }

  // Attach once per tab and remember it. The debugger infobar is per tab, so a
  // second attach is both an error and a visible flicker.
  async function ensureAttached(tabId: number, st: ControlTab): Promise<any> {
    const dbg = (browser as any).debugger;
    if (!dbg || !dbg.attach) {
      throw new Error('this action needs Chrome (this browser has no debugger API)');
    }
    await expandTabGroup(tabId);
    if (st.attached) return dbg;
    await dbg.attach({ tabId }, '1.3');
    st.attached = true;
    await saveControlTabs();
    // Page carries dialog events, which block the tab whatever action caused
    // them, so it is worth subscribing the moment a debugger is attached.
    await dbg.sendCommand({ tabId }, 'Page.enable', {});
    await setDomain(st, 'Page', true);
    // The server re-subscribes its active captures after this: a re-attach
    // loses Chrome's domain state, and only it knows what was active.
    send({ type: 'control.event', tab_id: tabId, method: 'debugger.attached', params: {} });
    return dbg;
  }

  async function setDomain(st: ControlTab, domain: string, on: boolean): Promise<void> {
    const domains = new Set(st.domains || []);
    if (on) domains.add(domain);
    else domains.delete(domain);
    st.domains = [...domains];
    await saveControlTabs();
  }

  // Raw CDP, but only the trusted Go server can ask: there is no caller JS in
  // this path, the same trust model as the turbo layer's evaluate action.
  async function onControlCDP(msg: Record<string, any>) {
    const id = String(msg.id || '');
    const tabId = Number(msg.tab_id);
    try {
      await loadControlTabs();
      const st = controlTabs.get(tabId);
      if (!st) throw new Error(`tab ${tabId} is not an open control tab`);
      const method = String(msg.method || '');
      const dbg = await ensureAttached(tabId, st);
      const result = await dbg.sendCommand({ tabId }, method, msg.params || {});
      // Track subscriptions from the commands the server sends, so events
      // after a worker wake are still forwarded for an already-enabled domain.
      const domain = method.split('.')[0] || '';
      if (method.endsWith('.enable')) await setDomain(st, domain, true);
      else if (method.endsWith('.disable')) await setDomain(st, domain, false);
      send({ type: 'control.result', id, ok: true, result });
    } catch (e) {
      send({ type: 'control.result', id, ok: false, error: String((e as any)?.message || e) });
    }
  }

  // Events are metadata only. This listener never awaits a CDP call: the Go
  // worker fetches bodies, which is ADR 0001's deadlock rule applied here.
  async function forwardCDPEvent(tabId: number, method: string, params: unknown): Promise<void> {
    await loadControlTabs();
    const st = controlTabs.get(tabId);
    if (!st) return;
    if (!FORWARDED_EVENTS.has(method)) return;
    const domain = method.split('.')[0] || '';
    if (!(st.domains || []).includes(domain)) return;
    send({ type: 'control.event', tab_id: tabId, method, params: (params as Record<string, unknown>) || {} });
  }

  function originOf(raw?: string): string {
    try {
      return raw ? new URL(raw).origin : '';
    } catch {
      return '';
    }
  }

  // The extension's half of the in-page mirror. Best effort: the Go side owns
  // the session state, this only tells it what the tab is showing.
  function pageStatus(
    tabId: number,
    state: 'attached' | 'running' | 'waiting',
    owner: 'session' | 'user',
    extra: Record<string, unknown> = {},
  ) {
    send({ type: 'page.status', tab_id: tabId, state, owner, ...extra });
  }

  // The server records the tab's origin from every act result, so a navigation
  // mid-session is followed rather than silently mislabelled.
  function withOrigin(result: unknown, origin: string): unknown {
    const base =
      result && typeof result === 'object' && !Array.isArray(result)
        ? (result as Record<string, unknown>)
        : { value: result };
    return origin ? { ...base, origin } : base;
  }

  // One selector for a control target, so the trusted CDP path and the
  // synthetic page functions drive exactly the same element.
  function targetSelector(target: { ref?: string; selector?: string }): string {
    return target.ref
      ? `[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`
      : target.selector || '';
  }

  // Trusted input: real CDP mouse events and Input.insertText, so the page sees
  // isTrusted=true. Only used when the agentInput setting says so.
  async function trustedClick(
    tabId: number,
    st: ControlTab,
    target: { ref?: string; selector?: string },
  ): Promise<void> {
    const dbg = await ensureAttached(tabId, st);
    const box = (await inject(tabId, targetRect as (...a: any[]) => any, [target])) as {
      ok: boolean;
      x?: number;
      y?: number;
      error?: string;
    };
    if (!box?.ok) throw new Error(box?.error || 'click: no element');
    const x = Number(box.x) || 0;
    const y = Number(box.y) || 0;
    // The rect is read from the page; give layout a frame before hit-testing.
    await sleep(60);
    const at = { x, y };
    await dbg.sendCommand({ tabId }, 'Input.dispatchMouseEvent', { type: 'mouseMoved', ...at });
    await dbg.sendCommand({ tabId }, 'Input.dispatchMouseEvent', {
      type: 'mousePressed', button: 'left', clickCount: 1, ...at,
    });
    await dbg.sendCommand({ tabId }, 'Input.dispatchMouseEvent', {
      type: 'mouseReleased', button: 'left', clickCount: 1, ...at,
    });
  }

  // Returns false when the target is not a text field CDP input can drive (a
  // select), so the caller can fall back to the synthetic path.
  async function trustedType(
    tabId: number,
    st: ControlTab,
    target: { ref?: string; selector?: string },
    text: string,
    mode: 'fill' | 'type',
  ): Promise<boolean> {
    const dbg = await ensureAttached(tabId, st);
    const focused = (await inject(tabId, focusTarget as (...a: any[]) => any, [target, mode])) as {
      ok: boolean;
      kind?: string;
      error?: string;
    };
    if (!focused?.ok) throw new Error(focused?.error || `${mode}: no element`);
    if (focused.kind !== 'editable') return false;
    await dbg.sendCommand({ tabId }, 'Input.insertText', { text });
    // insertText fires input but not change; fill's contract includes both.
    await inject(
      tabId,
      (selector: string) => {
        const el = document.querySelector(selector);
        el?.dispatchEvent(new Event('change', { bubbles: true }));
        return true;
      },
      [targetSelector(target)],
    );
    return true;
  }

  // eval's result is serialized and capped here, before it can cross the wire:
  // the point of the cap is the agent's context, not the socket.
  function boundEval(result: any) {
    const value =
      result?.value !== undefined
        ? result.value
        : (result?.unserializableValue ?? result?.description ?? null);
    let serialized: string;
    try {
      serialized = JSON.stringify(value) ?? String(value);
    } catch {
      serialized = String(value);
    }
    const enc = new TextEncoder();
    const truncated = enc.encode(serialized).length > MAX_EVAL_BYTES;
    let kept = serialized;
    if (truncated) {
      // Largest char prefix under the byte cap: a multibyte char must not push
      // the result over 256 KiB just because it was counted as one.
      let lo = 0;
      let hi = serialized.length;
      while (lo < hi) {
        const mid = Math.ceil((lo + hi) / 2);
        if (enc.encode(serialized.slice(0, mid)).length <= MAX_EVAL_BYTES) lo = mid;
        else hi = mid - 1;
      }
      kept = serialized.slice(0, lo);
    }
    return { value: kept, type: result?.type || 'unknown', truncated };
  }

  // One named action in one tab. The vocabulary is closed: every branch below
  // is a fixed function from utils/page.ts or a fixed CDP call, never caller JS.
  async function onControlAct(msg: Record<string, any>) {
    const id = String(msg.id || '');
    const tabId = Number(msg.tab_id);
    try {
      await loadControlTabs();
      const st = controlTabs.get(tabId);
      if (!st) throw new Error(`tab ${tabId} is not an open control tab`);
      // The human owns a waiting tab: the agent must not act underneath the card.
      if (st.waiting) throw new Error(`tab ${tabId} is waiting for the human`);
      let tab = await browser.tabs.get(tabId).catch(() => null);
      if (!tab) throw new Error(`tab ${tabId} is closed`);
      // Never act mid-navigation: the old document is still the one injected
      // into, and its refs are about to disappear.
      if (tab.status === 'loading') {
        await waitTabComplete(tabId, 15000);
        tab = await browser.tabs.get(tabId).catch(() => null);
        if (!tab) throw new Error(`tab ${tabId} is closed`);
      }
      // A consented tab is the gate; the allow-list only gates opening a
      // session. Follow a navigation instead of refusing it, and keep the
      // stored origin true so the server's record matches the tab.
      const before = originOf(tab.url);
      if (before && before !== st.origin) {
        st.origin = before;
        await saveControlTabs();
      }
      pageStatus(tabId, 'running', 'session');
      const result = await runControlAction(tabId, st, msg);
      const after = await browser.tabs.get(tabId).catch(() => null);
      const origin = originOf(after?.url) || st.origin;
      if (origin && origin !== st.origin) {
        st.origin = origin;
        await saveControlTabs();
      }
      send({ type: 'control.result', id, ok: true, result: withOrigin(result, origin) });
      pageStatus(tabId, 'attached', 'session');
    } catch (e) {
      send({
        type: 'control.result',
        id,
        ok: false,
        code: 'refused',
        error: String((e as any)?.message || e),
      });
    }
  }

  async function runControlAction(tabId: number, st: ControlTab, msg: Record<string, any>): Promise<unknown> {
    const action = String(msg.action || '');
    const target = {
      ref: msg.ref ? String(msg.ref) : undefined,
      selector: msg.selector ? String(msg.selector) : undefined,
    };
    const info = () => inject(tabId, pageInfo as (...a: any[]) => any, []) as Promise<{ url: string; title: string }>;
    switch (action) {
      case 'snapshot':
        return inject(tabId, snapshotPage as (...a: any[]) => any, [{}]);
      case 'click': {
        const before = await info();
        const settings = await getControlSettings();
        if (settings.agentInput === 'trusted' && (browser as any).debugger?.attach) {
          await trustedClick(tabId, st, target);
        } else {
          const out = (await inject(tabId, clickTarget as (...a: any[]) => any, [target])) as {
            ok: boolean;
            error?: string;
          };
          if (!out?.ok) throw new Error(out?.error || 'click refused');
        }
        return afterClick(tabId, before.url);
      }
      case 'fill':
      case 'type': {
        // Same red line as the fetch lane: the bridge drives pages, never
        // accounts, so a password or one-time-code field is refused before any
        // text is written.
        const field = (await inject(tabId, targetAttrs as (...a: any[]) => any, [target])) as FieldAttrs & {
          missing?: boolean;
        };
        if (field && !field.missing && isCredentialField(field)) {
          throw new Error(
            `refusing to type into a credential field${target.ref ? ` (${target.ref})` : target.selector ? ` (${target.selector})` : ''}: the bridge never enters passwords or codes`,
          );
        }
        const settings = await getControlSettings();
        // Trusted input is Chrome's CDP lane. On a browser without a debugger
        // the setting cannot be honoured, so the working synthetic path runs
        // instead of failing the action outright.
        const trusted =
          settings.agentInput === 'trusted' &&
          !!(browser as any).debugger?.attach &&
          (await trustedType(tabId, st, target, String(msg.text ?? ''), action === 'fill' ? 'fill' : 'type'));
        if (!trusted) {
          const out = (await inject(
            tabId,
            (action === 'fill' ? fillTarget : typeTarget) as (...a: any[]) => any,
            [target, String(msg.text ?? '')],
          )) as { ok: boolean; error?: string };
          if (!out?.ok) throw new Error(out?.error || `${action} refused`);
        }
        return info();
      }
      case 'press':
        await inject(tabId, pressKey as (...a: any[]) => any, [msg.key ? String(msg.key) : 'Enter']);
        return info();
      case 'scroll':
        await inject(tabId, scrollPage as (...a: any[]) => any, [Number(msg.px) || 0]);
        return info();
      case 'wait': {
        const waited = (await inject(tabId, waitPage as (...a: any[]) => any, [
          {
            selector: target.selector,
            text: msg.text ? String(msg.text) : undefined,
            ms: Number(msg.ms) || undefined,
          },
        ])) as { ok: boolean; reason: string };
        if (!waited?.ok) throw new Error(waited?.reason || 'wait did not settle');
        return info();
      }
      case 'text': {
        const sel =
          target.selector ||
          (target.ref ? `[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]` : undefined);
        const out = (await inject(tabId, readText as (...a: any[]) => any, sel ? [sel] : [])) as {
          ok: boolean;
          text?: string;
          error?: string;
        };
        if (!out?.ok) throw new Error(out?.error || 'text refused');
        return { text: out.text ?? '' };
      }
      case 'eval': {
        // The one documented exception to the closed vocabulary, and the Go
        // side only sends it when CONTROL_ALLOW_EVAL is on. Turbo only.
        const dbg = (browser as any).debugger;
        if (!dbg?.attach) throw new Error('eval is turbo only: this browser has no debugger API');
        const expression = String(msg.text ?? '');
        if (!expression.trim()) throw new Error('eval needs an expression in text');
        const attached = await ensureAttached(tabId, st);
        const raw: any = await attached.sendCommand({ tabId }, 'Runtime.evaluate', {
          expression,
          returnByValue: true,
          awaitPromise: true,
        });
        if (raw?.exceptionDetails) {
          throw new Error(String(raw.exceptionDetails.text || 'eval threw'));
        }
        return boundEval(raw?.result);
      }
      case 'screenshot': {
        const dbg = await ensureAttached(tabId, st);
        const fullPage = !!msg.full_page;
        const params: Record<string, unknown> = { format: 'png' };
        let truncated = false;
        if (fullPage) {
          const metrics: any = await dbg.sendCommand({ tabId }, 'Page.getLayoutMetrics', {});
          const size = metrics?.cssContentSize || metrics?.contentSize || {};
          const height = Math.max(1, Math.ceil(Number(size.height) || 0));
          const clipped = Math.min(height, MAX_SHOT_HEIGHT);
          truncated = height > clipped;
          params.captureBeyondViewport = true;
          params.clip = {
            x: 0,
            y: 0,
            width: Math.max(1, Math.ceil(Number(size.width) || 0)),
            height: clipped,
            scale: 1,
          };
        }
        const shot: any = await dbg.sendCommand({ tabId }, 'Page.captureScreenshot', params);
        const b64 = String(shot?.data || '');
        if (!b64) throw new Error('screenshot came back empty');
        if (b64.length + 4096 > MAX_FRAME_BYTES) {
          throw new Error(
            `screenshot is ${b64.length} base64 chars, over the 24 MiB frame cap; take a viewport shot or use a smaller window`,
          );
        }
        return {
          screenshot_b64: b64,
          format: 'png',
          full_page: fullPage,
          ...(truncated ? { truncated: true } : {}),
        };
      }
      case 'dialog': {
        const dbg = await ensureAttached(tabId, st);
        const accept = msg.accept === undefined ? true : !!msg.accept;
        await dbg.sendCommand({ tabId }, 'Page.handleJavaScriptDialog', {
          accept,
          ...(msg.text ? { promptText: String(msg.text) } : {}),
        });
        return { accepted: accept };
      }
      case 'upload': {
        const dbg = await ensureAttached(tabId, st);
        const selector =
          target.selector ||
          (target.ref ? `[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]` : '');
        if (!selector) throw new Error('upload needs a ref or selector');
        const files = Array.isArray(msg.files) ? msg.files.map(String) : [];
        if (files.length === 0) throw new Error('upload needs at least one file');
        const doc: any = await dbg.sendCommand({ tabId }, 'DOM.getDocument', { depth: 0 });
        const found: any = await dbg.sendCommand({ tabId }, 'DOM.querySelector', {
          nodeId: doc?.root?.nodeId,
          selector,
        });
        if (!found?.nodeId) throw new Error(`upload: no element for ${selector}`);
        await dbg.sendCommand({ tabId }, 'DOM.setFileInputFiles', { nodeId: found.nodeId, files });
        return { uploaded: files.length };
      }
      case 'emulate': {
        const dbg = await ensureAttached(tabId, st);
        const width = Number(msg.width) || 0;
        const height = Number(msg.height) || 0;
        const dsf = Number(msg.device_scale_factor) || 0;
        const scheme = msg.color_scheme ? String(msg.color_scheme) : '';
        if (!width && !height && !dsf && !scheme) {
          await dbg.sendCommand({ tabId }, 'Emulation.clearDeviceMetricsOverride', {});
          await dbg.sendCommand({ tabId }, 'Emulation.setEmulatedMedia', { features: [] });
          return { emulated: false };
        }
        if (width && height) {
          await dbg.sendCommand({ tabId }, 'Emulation.setDeviceMetricsOverride', {
            width,
            height,
            deviceScaleFactor: dsf || 1,
            mobile: false,
          });
        }
        if (scheme) {
          await dbg.sendCommand({ tabId }, 'Emulation.setEmulatedMedia', {
            features: [{ name: 'prefers-color-scheme', value: scheme }],
          });
        }
        return { emulated: true };
      }
      case 'network.start':
      case 'network.stop':
      case 'console.start':
      case 'console.stop':
        // Capture is server state: the Go lane owns the buffers and sends the
        // CDP subscribe itself, so a direct enable here would bypass them.
        throw new Error(`${action} is managed by the server capture, not the page`);
      default:
        throw new Error(`unknown action ${action}`);
    }
  }

  // A click may start a navigation that finishes after the events return. If
  // the URL changed, wait for the load so the result is the new page (and the
  // old refs are already gone). A click that does not navigate returns after a
  // short grace period.
  async function afterClick(tabId: number, beforeURL: string): Promise<{ url: string; title: string }> {
    const deadline = Date.now() + 5000;
    let navigated = false;
    while (Date.now() < deadline) {
      const tab = await browser.tabs.get(tabId).catch(() => null);
      if (!tab) break;
      if (tab.url && tab.url !== beforeURL) navigated = true;
      if (navigated && tab.status === 'complete') break;
      if (!navigated && Date.now() > deadline - 4000) break;
      await sleep(100);
    }
    return inject(tabId, pageInfo as (...a: any[]) => any, []) as Promise<{ url: string; title: string }>;
  }

  // Detach first (the debugger infobar is per tab), then close or release.
  async function onControlClose(msg: Record<string, any>) {
    const id = String(msg.id || '');
    const tabId = Number(msg.tab_id);
    await loadControlTabs();
    const st = controlTabs.get(tabId);
    // A close ends whatever card was up; the server's blocked call is resolved
    // separately (the session is gone), but the page must not keep the card.
    if (st?.waiting) {
      await inject(tabId, removeHandoffCard as (...a: any[]) => any, [st.handoffId || '']).catch(() => {});
      await clearHandoffNotification(tabId, st.handoffId);
    }
    // A released tab goes back to the human outside the agent's group.
    await ungroupControlTab(tabId);
    const dbg = (browser as any).debugger;
    if (st?.attached && dbg?.detach) {
      try {
        await dbg.detach({ tabId });
      } catch {
        /* already detached */
      }
    }
    controlTabs.delete(tabId);
    await saveControlTabs();
    if (!msg.release) {
      try {
        await browser.tabs.remove(tabId);
      } catch {
        /* already closed */
      }
    }
    await recordHistory('close', st?.origin || '');
    broadcast();
    send({ type: 'control.closed', id, tab_id: tabId });
  }

  // Server -> extension: show the card and block the agent. control.result says
  // the card is up; the human's answer arrives later as handoff.complete.
  async function onControlHandoff(msg: Record<string, any>) {
    const id = String(msg.id || '');
    const tabId = Number(msg.tab_id);
    const handoffId = String(msg.handoff_id || '');
    let marked = false;
    try {
      await loadControlTabs();
      const st = controlTabs.get(tabId);
      if (!st) throw new Error(`tab ${tabId} is not an open control tab`);
      if (st.waiting) throw new Error(`tab ${tabId} already has a handoff pending`);
      const tab = await browser.tabs.get(tabId).catch(() => null);
      if (!tab) throw new Error(`tab ${tabId} is closed`);
      st.waiting = true;
      st.handoffId = handoffId;
      marked = true;
      await saveControlTabs();
      broadcast();
      // Bring the tab forward: a card in a tab nobody sees is not a handoff.
      await expandTabGroup(tabId);
      await browser.tabs.update(tabId, { active: true }).catch(() => {});
      await inject(tabId, handoffCard as (...a: any[]) => any, [
        {
          handoffId,
          message: String(msg.message || ''),
          origin: originOf(tab.url) || st.origin,
          timeoutMs: Number(msg.timeout_ms) || 0,
        },
      ]);
      send({ type: 'control.result', id, ok: true });
      pageStatus(tabId, 'waiting', 'session', {
        handoff_id: handoffId,
        message: String(msg.message || ''),
      });
      // "recording" behaves like "always" until a recording feature exists.
      const settings = await getControlSettings();
      if (settings.handoffNotifications !== 'off') {
        await notifyHandoff(
          tabId,
          handoffId,
          originOf(tab.url) || st.origin,
          String(msg.message || ''),
        );
      }
      scheduleHandoffTimeout(tabId, handoffId, Number(msg.timeout_ms) || 0);
    } catch (e) {
      if (marked) {
        const st = controlTabs.get(tabId);
        if (st) {
          st.waiting = false;
          st.handoffId = undefined;
          await saveControlTabs();
          broadcast();
        }
      }
      send({ type: 'control.result', id, ok: false, code: 'refused', error: String((e as any)?.message || e) });
    }
  }

  // The card's answer. Continue keeps the tab with the agent; take back (or a
  // navigation) releases the debugger and gives the tab to the human. A timeout
  // only clears the card: the server's own wait produces the 408.
  async function onHandoffAnswer(msg: Record<string, any>): Promise<{ ok: boolean }> {
    await loadControlTabs();
    const handoffId = String(msg.handoff_id || '');
    let tabId = 0;
    let st: ControlTab | undefined;
    for (const [candidate, state] of controlTabs.entries()) {
      if (state.handoffId && state.handoffId === handoffId) {
        tabId = candidate;
        st = state;
        break;
      }
    }
    if (!st) return { ok: false };
    const cancelled = !!msg.cancelled;
    st.waiting = false;
    st.handoffId = undefined;
    await saveControlTabs();
    await clearHandoffNotification(tabId, handoffId);
    if (msg.action === 'handoff.complete') {
      send({ type: 'handoff.complete', handoff_id: handoffId, ...(cancelled ? { cancelled: true } : {}) });
    }
    if (cancelled) {
      const dbg = (browser as any).debugger;
      if (st.attached && dbg?.detach) {
        try {
          await dbg.detach({ tabId });
        } catch {
          /* already detached */
        }
        st.attached = false;
        await saveControlTabs();
      }
      await browser.tabs.update(tabId, { active: true }).catch(() => {});
    }
    await inject(tabId, removeHandoffCard as (...a: any[]) => any, [handoffId]).catch(() => {});
    broadcast();
    pageStatus(tabId, 'attached', cancelled ? 'user' : 'session');
    return { ok: true };
  }

  // Withdraw the card and the waiting flag when the server's wait ends, even
  // if the page navigated and the card's own timer died with the document.
  function scheduleHandoffTimeout(tabId: number, handoffId: string, timeoutMs: number) {
    if (timeoutMs <= 0) return;
    setTimeout(() => {
      loadControlTabs()
        .then(async () => {
          const cur = controlTabs.get(tabId);
          if (!cur || cur.handoffId !== handoffId) return;
          cur.waiting = false;
          cur.handoffId = undefined;
          await saveControlTabs();
          await clearHandoffNotification(tabId, handoffId);
          broadcast();
          await inject(tabId, removeHandoffCard as (...a: any[]) => any, [handoffId]).catch(() => {});
        })
        .catch(() => {});
    }, timeoutMs + 500);
  }

  // ---------------------------------------------------------------- lifecycle

  browser.runtime.onStartup.addListener(() => connect());
  browser.runtime.onInstalled.addListener((details: any) => {
    connect();
    // Open onboarding once, on a fresh install — never on an update or a
    // browser-triggered reload.
    if (details?.reason === 'install') {
      browser.tabs.create({ url: browser.runtime.getURL('/onboarding.html') }).catch(() => {
        /* a courtesy tab; never let it break startup */
      });
    }
  });
  // Attach can be lost without the tab going away (Chrome detaches on some
  // navigations, and the infobar has a Cancel). Keep the tab owned: only the
  // attachment is gone, and the next CDP frame re-attaches.
  (browser as any).debugger?.onDetach?.addListener((source: any) => {
    if (source?.tabId != null) markControlDetached(Number(source.tabId)).catch(() => {});
  });
  // Forward only the event families a control session subscribed to. The
  // listener itself never calls sendCommand: bodies are the Go worker's job.
  (browser as any).debugger?.onEvent?.addListener((source: any, method: string, params: unknown) => {
    if (source?.tabId == null) return;
    forwardCDPEvent(Number(source.tabId), String(method), params).catch(() => {});
  });
  // A notification is a door back to the tab that needs the human.
  (browser as any).notifications?.onClicked?.addListener((notificationId: string) => {
    const tabId = Number(String(notificationId).split(':')[1]);
    if (Number.isFinite(tabId) && tabId > 0) focusTab(tabId).catch(() => {});
  });
  browser.tabs.onRemoved.addListener((tabId: number) => {
    dropControlTab(tabId).catch(() => {});
  });
  browser.storage.onChanged.addListener((changes: any, area: string) => {
    if (area !== 'local') return;
    if (changes.paused) paused = !!changes.paused.newValue;
    const tokenChanged = changes.token && changes.token.newValue !== changes.token.oldValue;
    const portChanged = changes.port && changes.port.newValue !== changes.port.oldValue;
    if (tokenChanged && changes.token.newValue !== ownToken) restartSocket();
    else if (portChanged) restartSocket();
  });

  // A service worker is killed when it goes idle. While the socket is up the
  // server's 20s pings keep it alive, but a window with no Tomoshibi running (or
  // a restarted API) must not leave the bridge silently dead until the user
  // happens to open the popup: the alarm wakes the worker and reconnects.
  async function heartbeat() {
    await browser.alarms.create(HEARTBEAT, { periodInMinutes: 0.5 });
  }
  browser.alarms.onAlarm.addListener((alarm: any) => {
    if (alarm.name === HEARTBEAT) connect();
  });

  (async () => {
    const { paused: wasPaused } = await getSettings();
    paused = wasPaused;
    await heartbeat().catch(() => {
      /* alarms are best effort; the socket itself is the real work */
    });
    connect();
  })();
});
