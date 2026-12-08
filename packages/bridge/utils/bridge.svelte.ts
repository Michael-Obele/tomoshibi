import { browser } from 'wxt/browser';
import { DEFAULT_PORT, type BridgeState } from './protocol';

const EMPTY: BridgeState = {
  connected: false,
  paired: false,
  paused: false,
  lastError: '',
  port: DEFAULT_PORT,
  allowed: [],
  lastRun: null,
};

// createBridge returns rune-backed state shared by the onboarding, options and
// side panel. The background is the single owner; each page is a subscriber
// that re-reads it on mount and whenever the background broadcasts a change.
export function createBridge() {
  let state = $state<BridgeState>({ ...EMPTY });

  async function refresh() {
    try {
      const next = (await browser.runtime.sendMessage({ kind: 'status' })) as
        | BridgeState
        | undefined;
      if (next) state = { ...EMPTY, ...next };
    } catch {
      /* the worker is asleep; the next broadcast wakes this page */
    }
  }

  function subscribe() {
    const listener = (msg: { kind?: string }) => {
      if (msg?.kind === 'state') refresh();
    };
    browser.runtime.onMessage.addListener(listener as never);
    refresh();
    return () => browser.runtime.onMessage.removeListener(listener as never);
  }

  return {
    get state() {
      return state;
    },
    refresh,
    subscribe,
  };
}
