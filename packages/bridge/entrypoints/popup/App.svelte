<script lang="ts">
  import { onMount } from "svelte";
  import { browser } from "wxt/browser";
  import { DEFAULT_PORT, type BridgeState } from "../../utils/protocol";

  const EMPTY: BridgeState = {
    connected: false,
    paired: false,
    paused: false,
    lastError: "",
    port: DEFAULT_PORT,
    allowed: [],
    lastRun: null,
  };

  // Deliberately not called `state`: Svelte reads `$name` as "the store in
  // variable `name`", so `let state = $state(...)` makes `$state` resolve to a
  // subscription of the variable being declared — a circular initializer that
  // TypeScript reports as "used before its declaration".
  let view = $state<BridgeState>({ ...EMPTY });
  let codeEl = $state<HTMLInputElement>();
  let portEl = $state<HTMLInputElement>();
  let localError = $state("");

  const dot = $derived(!view.connected ? "off" : view.paired ? "on" : "pair");
  const headline = $derived(
    !view.connected
      ? "Not connected — is Tomoshibi running?"
      : view.paired
        ? "Connected and paired."
        : "Connected, not paired.",
  );
  const showPair = $derived(view.connected && !view.paired);
  const error = $derived(localError || view.lastError);
  const pill = $derived(
    !view.connected ? "Offline" : view.paired ? "Ready" : "Pairing",
  );
  // Control sessions the background is hosting (M3). Undefined on an older
  // worker, so default to zero rather than a NaN count.
  const sessions = $derived(view.controlSessions ?? 0);
  const onboardingUrl = $derived(browser.runtime.getURL('/onboarding.html'));
  const optionsUrl = $derived(browser.runtime.getURL('/options.html'));

  let fetching = $state(false);

  async function refresh() {
    try {
      const next = (await browser.runtime.sendMessage({ kind: "status" })) as
        | BridgeState
        | undefined;
      if (next) view = { ...EMPTY, ...next };
      if (portEl && document.activeElement !== portEl)
        portEl.value = String(view.port || DEFAULT_PORT);
    } catch {
      /* the worker is asleep; the next broadcast wakes the popup */
    }
  }

  async function pair() {
    // Read the element rather than a bound copy: a paste, an autofill or a
    // scripted click must send what is actually in the box.
    const code = (codeEl?.value || '').trim();
    if (!/^\d{6}$/.test(code)) {
      localError = "The code is the 6 digits from `tomoshibi bridge code`.";
      return;
    }
    localError = "";
    // A socket that has just been pointed at a new port reconnects in ~150ms,
    // and the page can outlive the service worker. Ask again rather than
    // dropping the click on the floor: nothing is sent while there is no open
    // socket, so a retry costs no pairing attempt.
    let sent = false;
    for (let attempt = 0; attempt < 12 && !sent; attempt++) {
      const reply = (await browser.runtime.sendMessage({ kind: "pair", code })) as
        | { sent?: boolean }
        | undefined;
      sent = !!reply?.sent;
      if (!sent) await new Promise((resolve) => setTimeout(resolve, 250));
    }
    if (!sent) localError = "Tomoshibi is not answering yet — try Pair again in a moment.";
    setTimeout(refresh, 400);
  }

  async function togglePause(event: Event) {
    const on = (event.currentTarget as HTMLInputElement).checked;
    await browser.runtime.sendMessage({ kind: "pause", on });
  }

  async function savePort() {
    const port = Number(portEl?.value) || DEFAULT_PORT;
    await browser.runtime.sendMessage({ kind: "port", port });
    setTimeout(refresh, 600);
  }

  async function forget() {
    await browser.runtime.sendMessage({ kind: "forget" });
    setTimeout(refresh, 600);
  }

  // The code lives on the API, so the popup can ask for it directly instead of
  // making the user run a CLI command in another window. /v1/bridge?code=1 is
  // the same endpoint the CLI and the MCP read.
  async function fetchCode() {
    if (fetching) return;
    fetching = true;
    localError = "";
    try {
      const port = Number(portEl?.value) || view.port || DEFAULT_PORT;
      const res = await fetch(`http://127.0.0.1:${port}/v1/bridge?code=1`, {
        cache: "no-store",
      });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const body = (await res.json()) as { pairing_code?: string };
      if (!body.pairing_code) throw new Error("no code in the response");
      if (codeEl) codeEl.value = body.pairing_code;
    } catch {
      localError =
        "Could not ask Tomoshibi for a code — run `tomoshibi bridge code` and type it instead.";
    } finally {
      fetching = false;
    }
  }

  onMount(() => {
    refresh();
    const listener = (msg: { kind?: string; connected?: boolean }) => {
      if (msg?.kind === "state") refresh();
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
    if (!n) return "—";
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
    {#if sessions > 0}
      <span id="sessions" class="tag">{sessions} session{sessions === 1 ? '' : 's'}</span>
    {/if}
    <span id="dot" class="dot {dot}" title={pill} aria-label={pill}></span>
  </header>

  <!-- Rendered always and hidden with the attribute, rather than {#if}: the
       E2E harness uses #pairBtn's presence as its "module script has run"
       signal, and a conditional element makes that wait time out before the
       socket connects. `hidden` also keeps the DOM stable for a11y tools. -->
  <section id="pairBox" class="card" hidden={!showPair}>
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
      {fetching ? "Asking Tomoshibi…" : "Get the code from Tomoshibi"}
    </button>
    <p class="hint">
      No code? <code>tomoshibi bridge code</code>. It is used once and lasts
      weeks.
    </p>
  </section>

  <section class="card">
    <div class="kv">
      <span class="k">Port</span>
      <span class="v portRow">
        <input
          id="port"
          bind:this={portEl}
          inputmode="numeric"
          value={DEFAULT_PORT}
          aria-label="Tomoshibi port"
        />
        <button id="savePort" onclick={savePort}>Save</button>
      </span>
    </div>
    <label class="kv">
      <span class="k">Pause</span>
      <span class="v">
        <input
          id="pause"
          type="checkbox"
          checked={view.paused}
          onchange={togglePause}
        />
      </span>
    </label>
    <p class="hint">Paused: the browser stops answering Tomoshibi's fetches.</p>
  </section>

  {#if view.paired && view.allowed && view.allowed.length}
    <section class="card">
      <div class="cardHead">
        <h2>Allowed origins</h2>
        <span class="tag">{view.allowed.length}</span>
      </div>
      <ul class="chips">
        {#each view.allowed.slice(0, 6) as origin (origin)}
          <li class="chip">{origin}</li>
        {/each}
        {#if view.allowed.length > 6}
          <li class="chip more">+{view.allowed.length - 6}</li>
        {/if}
      </ul>
    </section>
  {/if}

  {#if view.lastRun}
    <section class="card lastRun">
      <span class="k">Last run</span>
      <span class="v">{view.lastRun.origin}</span>
      <span class="dim">
        {view.lastRun.actions} actions · {ms(view.lastRun.ms)}
      </span>
    </section>
  {/if}

  <footer>
    <nav class="links">
      <a id="openOnboarding" href={onboardingUrl}>Setup</a>
      <a id="openOptions" href={optionsUrl}>Settings</a>
    </nav>
    <button id="forgetBtn" class="danger" onclick={forget}>
      Forget this browser
    </button>
    <p class="hint">
      Forget only if Tomoshibi was reinstalled or its state deleted.
    </p>
  </footer>
  <p id="err" class="err" role="status">{error}</p>
</main>

<style>
  /* Dark only, by design: a popup is a small lamp in a corner of the screen,
     and following the OS into a white sheet undoes the whole point. Every
     colour is a token, so contrast is decided here rather than by opacity
     over an unknown background. */
  :global(:root) {
    color-scheme: dark;
    --bg: #131110;
    --panel: #1c1917;
    --field: #262220;
    --line: rgba(255, 255, 255, 0.1);
    --line-strong: rgba(255, 255, 255, 0.16);
    --text: #f2ece5;
    --muted: #a8a09a;
    --lantern: #f5a524;
    --ok: #34d399;
    --warn: #f5a524;
    --bad: #f87171;
  }
  :global(body) {
    margin: 0;
    background: var(--bg);
    color: var(--text);
    font:
      13px/1.45 system-ui,
      -apple-system,
      "Segoe UI",
      sans-serif;
  }
  main {
    width: 340px;
    padding: 14px 14px 12px;
    box-sizing: border-box;
    background: var(--bg);
    color: var(--text);
  }
  h1 {
    font-size: 13px;
    font-weight: 600;
    margin: 0 0 2px;
    letter-spacing: 0.01em;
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
    color: var(--muted);
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    flex: none;
    margin-top: 5px;
    background: var(--muted);
  }
  .dot.on {
    background: var(--ok);
    box-shadow: 0 0 0 3px color-mix(in srgb, var(--ok) 22%, transparent);
  }
  .dot.off {
    background: var(--bad);
  }
  .dot.pair {
    background: var(--warn);
  }
  p {
    margin: 6px 0;
  }
  .err {
    color: var(--bad);
    min-height: 1em;
  }
  input:not([type="checkbox"]) {
    width: 100%;
    box-sizing: border-box;
    padding: 7px 8px;
    margin: 4px 0;
    font: inherit;
    color: var(--text);
    background: var(--field);
    border: 1px solid var(--line-strong);
    border-radius: 7px;
  }
  button {
    padding: 7px 10px;
    margin: 4px 0;
    font: inherit;
    cursor: pointer;
    color: var(--text);
    background: rgba(255, 255, 255, 0.06);
    border: 1px solid var(--line-strong);
    border-radius: 7px;
  }
  button:hover {
    background: rgba(255, 255, 255, 0.11);
  }
  code {
    font-size: 11.5px;
  }
  .card {
    border: 1px solid var(--line);
    background: var(--panel);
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
    color: var(--muted);
  }
  .tag {
    font-size: 10px;
    padding: 1px 7px;
    border-radius: 999px;
    color: var(--muted);
    background: rgba(255, 255, 255, 0.08);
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
    background: var(--lantern);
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
    color: var(--muted);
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
    border: 1px solid var(--line-strong);
    color: var(--text);
  }
  .chip.more {
    color: var(--muted);
  }
  .lastRun {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .dim {
    font-size: 11px;
    color: var(--muted);
  }
  footer {
    margin-top: 10px;
  }
  .links {
    display: flex;
    gap: 14px;
    margin-bottom: 10px;
  }
  .links a {
    color: var(--muted);
    font-size: 12px;
    text-decoration: none;
  }
  .links a:hover {
    color: var(--text);
    text-decoration: underline;
  }
  .danger {
    width: 100%;
    background: transparent;
    color: var(--bad);
    border-color: color-mix(in srgb, var(--bad) 40%, transparent);
  }
  .danger:hover {
    background: color-mix(in srgb, var(--bad) 12%, transparent);
  }
  .hint {
    margin: 6px 0 0;
    font-size: 10.5px;
    color: var(--muted);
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
  /* The popup is sized by its own content, so no scroll chaining to the page. */
  :global(html) {
    background: var(--bg);
  }
</style>
