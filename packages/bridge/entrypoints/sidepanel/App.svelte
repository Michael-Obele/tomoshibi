<script lang="ts">
  import { onMount } from 'svelte';
  import { browser } from 'wxt/browser';
  import { createBridge } from '../../utils/bridge.svelte';

  const bridge = createBridge();

  // A control tab, read straight from storage.session plus the tab's own title
  // and url. The panel owns nothing: every value is the background's.
  interface ControlTabView {
    tabId: number;
    windowId: number;
    attached: boolean;
    waiting: boolean;
    origin: string;
    title: string;
    url: string;
  }

  interface HistoryEntry {
    origin: string;
    state: 'open' | 'close';
    at: number;
  }

  let tabs = $state<ControlTabView[]>([]);
  let history = $state<HistoryEntry[]>([]);

  const waiting = $derived(tabs.filter((t) => t.waiting));
  const active = $derived(tabs.filter((t) => !t.waiting && t.attached));
  const idle = $derived(tabs.filter((t) => !t.waiting && !t.attached));

  async function loadTabs() {
    const session = (browser as any).storage?.session;
    const raw = session ? (await session.get('controlTabs'))?.controlTabs : null;
    const views: ControlTabView[] = [];
    if (Array.isArray(raw)) {
      for (const [id, st] of raw) {
        const tabId = Number(id);
        if (!Number.isFinite(tabId)) continue;
        views.push({
          tabId,
          windowId: 0,
          attached: !!st?.attached,
          waiting: !!st?.waiting,
          origin: String(st?.origin || ''),
          title: '',
          url: '',
        });
      }
    }
    // Titles and urls live on the tab, not in the control record.
    await Promise.all(
      views.map(async (v) => {
        const tab = await browser.tabs.get(v.tabId).catch(() => null);
        if (!tab) return;
        v.windowId = tab.windowId ?? 0;
        v.title = tab.title || '';
        v.url = tab.url || '';
      }),
    );
    tabs = views;
  }

  async function loadHistory() {
    const stored = (await browser.storage.local.get('history')) as { history?: HistoryEntry[] };
    history = Array.isArray(stored.history) ? stored.history : [];
  }

  async function openTab(tabId: number, windowId: number) {
    if (windowId) await browser.windows.update(windowId, { focused: true }).catch(() => {});
    await browser.tabs.update(tabId, { active: true }).catch(() => {});
  }

  async function clearHistory() {
    await browser.runtime.sendMessage({ kind: 'clear-history' });
    history = [];
  }

  function when(at: number) {
    const s = Math.max(0, Math.round((Date.now() - at) / 1000));
    if (s < 60) return `${s}s ago`;
    if (s < 3600) return `${Math.round(s / 60)}m ago`;
    return `${Math.round(s / 3600)}h ago`;
  }

  onMount(() => {
    const unsub = bridge.subscribe();
    const listener = (msg: { kind?: string }) => {
      if (msg?.kind === 'state') {
        loadTabs();
        loadHistory();
      }
    };
    browser.runtime.onMessage.addListener(listener as never);
    loadTabs();
    loadHistory();
    // Attach/detach happens between broadcasts; a slow poll keeps the state
    // fresh without adding a message per CDP call.
    const interval = setInterval(loadTabs, 2000);
    return () => {
      unsub();
      browser.runtime.onMessage.removeListener(listener as never);
      clearInterval(interval);
    };
  });
</script>

<main>
  <header class="head">
    <span class="brand" aria-hidden="true">灯</span>
    <div>
      <h1>Tomoshibi Bridge</h1>
      <p class="muted">
        {bridge.state.connected ? (bridge.state.paired ? 'Paired' : 'Connected, unpaired') : 'Offline'}
      </p>
    </div>
  </header>

  {#if waiting.length}
    {#each waiting as t (t.tabId)}
      <section class="card waiting" aria-label="Waiting for you">
        <div class="waitHead">
          <span class="dot pair"></span>
          <h2>Waiting for you</h2>
        </div>
        <p>{t.title || t.origin}</p>
        <p class="hint">
          The agent is waiting. Clear the login, captcha or payment in the tab,
          then tell your agent to continue.
        </p>
        <button class="btn-primary" onclick={() => openTab(t.tabId, t.windowId)}>
          Open the tab
        </button>
      </section>
    {/each}
  {/if}

  {#if active.length}
    <section class="card">
      <h2>Live</h2>
      <ul class="tabs">
        {#each active as t (t.tabId)}
          <li class="tabRow">
            <span class="dot on"></span>
            <span class="tabTitle">{t.title || t.origin}</span>
            <span class="muted">driving</span>
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  {#if idle.length}
    <section class="card">
      <h2>Open tabs</h2>
      <ul class="tabs">
        {#each idle as t (t.tabId)}
          <li class="tabRow">
            <span class="dot"></span>
            <button class="tabTitle linklike" onclick={() => openTab(t.tabId, t.windowId)}>
              {t.title || t.origin}
            </button>
          </li>
        {/each}
      </ul>
    </section>
  {/if}

  {#if !waiting.length && !active.length && !idle.length}
    <p class="idle" role="status">
      The bridge is idle. When your agent asks for a tab, it opens here and the
      live run shows up in this panel.
    </p>
  {/if}

  <section class="card">
    <div class="histHead">
      <h2>Last runs</h2>
      {#if history.length}
        <button id="clearHistory" class="btn-ghost small" onclick={clearHistory}>
          Clear
        </button>
      {/if}
    </div>
    {#if history.length}
      <ul class="history">
        {#each history as h (h.at + h.state)}
          <li class="histRow">
            <span class="dot {h.state === 'open' ? 'on' : ''}"></span>
            <span class="histOrigin">{h.origin || '(tab)'}</span>
            <span class="muted">{h.state === 'open' ? 'opened' : 'closed'} · {when(h.at)}</span>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="hint">No runs yet. Open a control session from your agent.</p>
    {/if}
  </section>
</main>

<style>
  main {
    padding: 14px;
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .head {
    display: flex;
    gap: 10px;
    align-items: center;
  }
  .waiting {
    border-color: color-mix(in srgb, var(--warn) 45%, transparent);
  }
  .waitHead {
    display: flex;
    align-items: center;
    gap: 8px;
    margin-bottom: 6px;
  }
  .waitHead h2 {
    color: var(--warn);
  }
  .waiting .btn-primary {
    margin-top: 10px;
  }
  .tabs {
    list-style: none;
    margin: 8px 0 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .tabRow {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
  }
  .tabTitle {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .linklike {
    background: transparent;
    border: none;
    color: var(--text);
    padding: 0;
    text-align: left;
    font-size: 13px;
  }
  .linklike:hover {
    background: transparent;
    text-decoration: underline;
  }
  .idle {
    color: var(--muted);
    font-size: 13px;
  }
  .histHead {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }
  .small {
    padding: 3px 9px;
    font-size: 12px;
  }
  .history {
    list-style: none;
    margin: 8px 0 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }
  .histRow {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12px;
  }
  .histOrigin {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
</style>
