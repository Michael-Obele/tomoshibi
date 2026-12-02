<script lang="ts">
  import { onMount } from 'svelte';
  import { browser } from 'wxt/browser';
  import { DEFAULT_PORT, type BridgeState } from '../../utils/protocol';

  const EMPTY: BridgeState = {
    connected: false,
    paired: false,
    paused: false,
    lastError: '',
    port: DEFAULT_PORT,
    allowed: [],
    lastRun: null,
  };

  let state = $state<BridgeState>({ ...EMPTY });
  let codeEl = $state<HTMLInputElement>();
  let portEl = $state<HTMLInputElement>();
  let localError = $state('');

  const dot = $derived(!state.connected ? 'off' : state.paired ? 'on' : 'pair');
  const headline = $derived(
    !state.connected
      ? 'Not connected — is Tomoshibi running?'
      : state.paired
        ? 'Connected and paired.'
        : 'Connected, not paired.',
  );
  const showPair = $derived(state.connected && !state.paired);
  const error = $derived(localError || state.lastError);
  const pill = $derived(!state.connected ? 'Offline' : state.paired ? 'Ready' : 'Pairing');

  let fetching = $state(false);

  async function refresh() {
    try {
      const next = (await browser.runtime.sendMessage({ kind: 'status' })) as BridgeState | undefined;
      if (next) state = { ...EMPTY, ...next };
      if (portEl && document.activeElement !== portEl) portEl.value = String(state.port || DEFAULT_PORT);
    } catch {
      /* the worker is asleep; the next broadcast wakes the popup */
    }
  }

  async function pair() {
    // Read the element rather than a bound copy: a paste, an autofill or a
    // scripted click must send what is actually in the box.
    const code = (codeEl?.value || '').trim();
    if (!/^\d{6}$/.test(code)) {
      localError = 'The code is the 6 digits from `tomoshibi bridge code`.';
      return;
    }
    localError = '';
    await browser.runtime.sendMessage({ kind: 'pair', code });
    setTimeout(refresh, 400);
  }

  async function togglePause(event: Event) {
    const on = (event.currentTarget as HTMLInputElement).checked;
    await browser.runtime.sendMessage({ kind: 'pause', on });
  }

  async function savePort() {
    const port = Number(portEl?.value) || DEFAULT_PORT;
    await browser.runtime.sendMessage({ kind: 'port', port });
    setTimeout(refresh, 600);
  }

  async function forget() {
    await browser.runtime.sendMessage({ kind: 'forget' });
    setTimeout(refresh, 600);
  }

  // The code lives on the API, so the popup can ask for it directly instead of
  // making the user run a CLI command in another window. /v1/bridge?code=1 is
  // the same endpoint the CLI and the MCP read.
  async function fetchCode() {
    if (fetching) return;
    fetching = true;
    localError = '';
    try {
      const port = Number(portEl?.value) || state.port || DEFAULT_PORT;
      const res = await fetch(`http://127.0.0.1:${port}/v1/bridge?code=1`, { cache: 'no-store' });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const body = (await res.json()) as { pairing_code?: string };
      if (!body.pairing_code) throw new Error('no code in the response');
      if (codeEl) codeEl.value = body.pairing_code;
    } catch {
      localError = 'Could not ask Tomoshibi for a code — run `tomoshibi bridge code` and type it instead.';
    } finally {
      fetching = false;
    }
  }

  onMount(() => {
    refresh();
    const listener = (msg: { kind?: string; connected?: boolean }) => {
      if (msg?.kind === 'state') refresh();
    };
    browser.runtime.onMessage.addListener(listener as never);
    // Once the socket is up and nothing is paired, fetch the code so the box is
    // already filled: one click to pair, no trip to the terminal.
    const auto = window.setTimeout(() => {
      if (showPair) fetchCode();
    }, 500);
    return () => {
      window.clearTimeout(auto);
      browser.runtime.onMessage.removeListener(listener as never);
    };
  });

  function ms(n: number | undefined) {
    if (!n) return '—';
    return n < 1000 ? `${n} ms` : `${(n / 1000).toFixed(1)} s`;
  }
</script>

<main>
  <header class="head">
    <span class="brand" aria-hidden="true">灯</span>
    <div class="titles">
      <h1>Tomoshibi Bridge</h1>
      <p id="state" class="lead">{headline}</p>
    </div>
    <span id="dot" class="dot {dot}" title={pill} aria-label={pill}></span>
  </header>

  {#if showPair}
    <section id="pairBox" class="card">
      <div class="cardHead">
        <h2>Pair this browser</h2>
        <span class="tag">one-time</span>
      </div>
      <div class="codeRow">
        <input
          id="code"
          bind:this={codeEl}
          inputmode="numeric"
          maxlength="6"
          placeholder="000000"
          aria-label="Pairing code"
        />
        <button id="pairBtn" class="primary" onclick={pair}>Pair</button>
      </div>
      <button class="ghost" onclick={fetchCode} disabled={fetching}>
        {fetching ? 'Asking Tomoshibi…' : 'Get the code from Tomoshibi'}
      </button>
      <p class="hint">No code? <code>tomoshibi bridge code</code>. It is used once and lasts weeks.</p>
    </section>
  {/if}

  <section class="card">
    <div class="kv">
      <span class="k">Port</span>
      <span class="v portRow">
        <input id="port" bind:this={portEl} inputmode="numeric" value={DEFAULT_PORT} aria-label="Tomoshibi port" />
        <button id="savePort" onclick={savePort}>Save</button>
      </span>
    </div>
    <label class="kv">
      <span class="k">Pause</span>
      <span class="v">
        <input id="pause" type="checkbox" checked={state.paused} onchange={togglePause} />
      </span>
    </label>
    <p class="hint">Paused: the browser stops answering Tomoshibi's fetches.</p>
  </section>

  {#if state.paired && state.allowed && state.allowed.length}
    <section class="card">
      <div class="cardHead">
        <h2>Allowed origins</h2>
        <span class="tag">{state.allowed.length}</span>
      </div>
      <ul class="chips">
        {#each state.allowed.slice(0, 6) as origin (origin)}
          <li class="chip">{origin}</li>
        {/each}
        {#if state.allowed.length > 6}
          <li class="chip more">+{state.allowed.length - 6}</li>
        {/if}
      </ul>
    </section>
  {/if}

  {#if state.lastRun}
    <section class="card lastRun">
      <span class="k">Last run</span>
      <span class="v">{state.lastRun.origin}</span>
      <span class="dim">{state.lastRun.actions} actions · {ms(state.lastRun.ms)}</span>
    </section>
  {/if}

  <footer>
    <button id="forgetBtn" class="danger" onclick={forget}>Forget this browser</button>
    <p class="hint">Forget only if Tomoshibi was reinstalled or its state deleted.</p>
  </footer>
  <p id="err" class="err" role="status">{error}</p>
</main>

<style>
  :global(:root) {
    color-scheme: light dark;
  }
  :global(body) {
    font: 13px/1.45 system-ui, sans-serif;
    margin: 0;
  }
  main {
    width: 340px;
    padding: 14px 14px 12px;
    box-sizing: border-box;
  }
  h1 {
    font-size: 13px;
    margin: 0 0 2px;
    letter-spacing: 0.01em;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: #9ca3af;
    flex: none;
  }
  .dot.on {
    background: #16a34a;
  }
  .dot.off {
    background: #dc2626;
  }
  .dot.pair {
    background: #d97706;
  }
  p {
    margin: 6px 0;
  }
  .muted {
    opacity: 0.72;
  }
  .small {
    font-size: 11.5px;
  }
  .err {
    color: #dc2626;
    min-height: 1em;
  }
  input:not([type='checkbox']) {
    width: 100%;
    box-sizing: border-box;
    padding: 6px;
    margin: 4px 0;
    font: inherit;
    border-radius: 4px;
    border: 1px solid rgba(128, 128, 128, 0.45);
    background: transparent;
    color: inherit;
  }
  button {
    padding: 6px;
    font: inherit;
    cursor: pointer;
    margin: 4px 0;
    border-radius: 4px;
    border: 1px solid rgba(128, 128, 128, 0.45);
    background: rgba(128, 128, 128, 0.12);
    color: inherit;
  }
  button:hover {
    background: rgba(128, 128, 128, 0.22);
  }
  .split {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 6px;
  }
  .row {
    display: flex;
    gap: 6px;
    align-items: center;
    margin-top: 8px;
  }
  hr {
    border: none;
    border-top: 1px solid rgba(128, 128, 128, 0.3);
    margin: 10px 0;
  }
  code {
    font-size: 11.5px;
  }

  /* --- lantern theme: warm accent, quiet surfaces, one clear action --- */
  :global(:root) {
    --lantern: #f0a020;
    --ok: #17a34a;
    --warn: #d97706;
    --bad: #dc2626;
    --line: rgba(128, 128, 128, 0.25);
    --surface: rgba(128, 128, 128, 0.06);
  }
  .head {
    display: flex;
    gap: 10px;
    align-items: flex-start;
    margin-bottom: 10px;
  }
  .brand {
    width: 28px;
    height: 28px;
    border-radius: 8px;
    display: grid;
    place-items: center;
    flex: none;
    font-size: 15px;
    color: var(--lantern);
    background: color-mix(in srgb, var(--lantern) 16%, transparent);
  }
  .titles {
    flex: 1;
    min-width: 0;
  }
  .lead {
    margin: 0;
    font-size: 11.5px;
    opacity: 0.75;
  }
  .dot {
    margin-top: 4px;
  }
  .dot.on {
    background: var(--ok);
  }
  .dot.off {
    background: var(--bad);
  }
  .dot.pair {
    background: var(--warn);
  }
  .card {
    border: 1px solid var(--line);
    background: var(--surface);
    border-radius: 10px;
    padding: 10px;
    margin: 8px 0;
  }
  .cardHead {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-bottom: 8px;
  }
  .cardHead h2 {
    margin: 0;
    font-size: 10.5px;
    font-weight: 600;
    letter-spacing: 0.06em;
    text-transform: uppercase;
    opacity: 0.66;
  }
  .tag {
    font-size: 10px;
    padding: 1px 7px;
    border-radius: 999px;
    background: rgba(128, 128, 128, 0.18);
    opacity: 0.85;
  }
  .codeRow {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 6px;
  }
  #code {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 17px;
    letter-spacing: 0.35em;
    text-align: center;
    font-variant-numeric: tabular-nums;
    padding: 8px 6px;
  }
  .primary {
    background: var(--lantern);
    border-color: transparent;
    color: #1a1205;
    font-weight: 600;
    padding: 8px 14px;
  }
  .primary:hover {
    filter: brightness(1.07);
  }
  .ghost {
    width: 100%;
    margin-top: 6px;
    background: transparent;
  }
  .kv {
    display: grid;
    grid-template-columns: 70px 1fr;
    align-items: center;
    gap: 8px;
    margin: 4px 0;
  }
  .k {
    font-size: 11px;
    opacity: 0.62;
  }
  .v {
    font-size: 12px;
    min-width: 0;
  }
  .portRow {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 6px;
    align-items: center;
  }
  .portRow input {
    margin: 0;
  }
  .chips {
    list-style: none;
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    margin: 0;
    padding: 0;
  }
  .chip {
    font-size: 10.5px;
    padding: 2px 7px;
    border-radius: 999px;
    border: 1px solid var(--line);
  }
  .chip.more {
    opacity: 0.6;
  }
  .lastRun {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .dim {
    font-size: 11px;
    opacity: 0.6;
  }
  footer {
    margin-top: 10px;
  }
  .danger {
    width: 100%;
    background: transparent;
    color: var(--bad);
    border-color: color-mix(in srgb, var(--bad) 40%, transparent);
  }
  .danger:hover {
    background: color-mix(in srgb, var(--bad) 10%, transparent);
  }
  .hint {
    margin: 6px 0 0;
    font-size: 10.5px;
    opacity: 0.6;
  }
  button:disabled {
    opacity: 0.55;
    cursor: default;
  }
  input:focus-visible,
  button:focus-visible {
    outline: 2px solid var(--lantern);
    outline-offset: 1px;
  }
</style>
