<script lang="ts">
  import { onMount } from 'svelte';
  import { browser } from 'wxt/browser';
  import { createBridge } from '../../utils/bridge.svelte';

  const bridge = createBridge();
  let tab = $state<'ask' | 'diy'>('ask');
  let copied = $state('');
  let code = $state('');
  let pairing = $state(false);
  let localError = $state('');
  let showAgentNote = $state(false);

  // The two copyable prompts. The agent prompt names the tool; the example
  // prompt shows what a first request looks like.
  const agentPrompt =
    'Use tomoshi_control to drive my real browser: open a tab, look at it, act on it, and read the result back. When something needs a human (a login, a captcha, a payment), stop and ask me instead of trying to solve it.';
  const examplePrompt = 'Open news.ycombinator.com and tell me the top story.';

  const chip = $derived(bridge.state.connected ? 'Connected' : 'Not connected');
  const chipDot = $derived(
    !bridge.state.connected ? 'off' : bridge.state.paired ? 'on' : 'pair',
  );
  const sessionOpen = $derived((bridge.state.controlSessions ?? 0) > 0);

  async function copy(text: string, label: string) {
    try {
      await navigator.clipboard.writeText(text);
      copied = label;
      setTimeout(() => {
        if (copied === label) copied = '';
      }, 1500);
    } catch {
      localError = 'Clipboard is unavailable — copy the text by hand.';
    }
  }

  async function connect() {
    const value = code.trim();
    if (!/^\d{6}$/.test(value)) {
      localError = 'The code is the 6 digits from `tomoshibi bridge code`.';
      return;
    }
    localError = '';
    pairing = true;
    // Same retry the popup uses: nothing is sent while the socket is down, so
    // a retry costs no pairing attempt.
    let sent = false;
    for (let attempt = 0; attempt < 12 && !sent; attempt++) {
      const reply = (await browser.runtime.sendMessage({ kind: 'pair', code: value })) as
        | { sent?: boolean }
        | undefined;
      sent = !!reply?.sent;
      if (!sent) await new Promise((r) => setTimeout(r, 250));
    }
    pairing = false;
    if (!sent) localError = 'Tomoshibi is not answering yet — try Connect again in a moment.';
    setTimeout(bridge.refresh, 400);
  }

  // Arrow keys move between the two tabs; Enter and Space activate on their own
  // because each tab is a real button.
  function tabKey(event: KeyboardEvent) {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
    event.preventDefault();
    tab = event.key === 'ArrowRight' ? 'diy' : 'ask';
  }

  onMount(() => bridge.subscribe());
</script>

<main>
  <header class="head">
    <span class="brand" aria-hidden="true">灯</span>
    <div>
      <h1 id="title">Tomoshibi Bridge</h1>
      <p class="muted">Your browser, driven by your agent — loopback only.</p>
    </div>
  </header>

  <section class="card connect" aria-label="Connect your agent">
    <h2>Connect your agent</h2>
    <div class="chip-row">
      <span id="connectChip" class="chip" role="status">
        <span class="dot {chipDot}"></span>
        {chip}
      </span>
      {#if bridge.state.connected && bridge.state.paired}
        <span class="muted">Paired with this browser.</span>
      {:else if bridge.state.connected}
        <span class="muted">Connected, not paired yet.</span>
      {/if}
    </div>
  </section>

  <div class="tabs" role="tablist" aria-label="How to get started">
    <button
      role="tab"
      id="tab-ask"
      aria-selected={tab === 'ask'}
      aria-controls="panel-ask"
      class="tab {tab === 'ask' ? 'active' : ''}"
      onclick={() => (tab = 'ask')}
      onkeydown={tabKey}
    >
      Ask your agent
    </button>
    <button
      role="tab"
      id="tab-diy"
      aria-selected={tab === 'diy'}
      aria-controls="panel-diy"
      class="tab {tab === 'diy' ? 'active' : ''}"
      onclick={() => (tab = 'diy')}
      onkeydown={tabKey}
    >
      Do it yourself
    </button>
  </div>

  {#if tab === 'ask'}
    <div
      id="panel-ask"
      role="tabpanel"
      aria-labelledby="tab-ask"
      class="card steps"
    >
      <div class="step">
        <span class="stepNo">1</span>
        <div>
          <p>Tell your agent which tool to use.</p>
          <div class="prompt">
            <code>{agentPrompt}</code>
            <button
              class="btn-ghost copyBtn"
              onclick={() => copy(agentPrompt, 'agent')}
            >
              {copied === 'agent' ? 'Copied' : 'Copy'}
            </button>
          </div>
        </div>
      </div>
      <div class="step">
        <span class="stepNo">2</span>
        <div>
          <p>Then ask it something it needs a real browser for.</p>
          <div class="prompt">
            <code>{examplePrompt}</code>
            <button
              class="btn-ghost copyBtn"
              onclick={() => copy(examplePrompt, 'example')}
            >
              {copied === 'example' ? 'Copied' : 'Copy'}
            </button>
          </div>
        </div>
      </div>
      <p id="watching" class="muted" role="status">
        {#if sessionOpen}
          Your agent opened a tab. Watch the side panel for the live run.
        {:else}
          Watching for your agent's first tab…
        {/if}
      </p>
    </div>
  {:else}
    <div
      id="panel-diy"
      role="tabpanel"
      aria-labelledby="tab-diy"
      class="card steps"
    >
      <div class="step">
        <span class="stepNo">1</span>
        <div>
          <p>Start the local API.</p>
          <pre class="cmd"><code>cd packages/api && go run ./cmd/api</code></pre>
        </div>
      </div>
      <div class="step">
        <span class="stepNo">2</span>
        <div>
          <p>Get a one-time pairing code.</p>
          <pre class="cmd"><code>tomoshibi bridge code</code></pre>
        </div>
      </div>
      <div class="step">
        <span class="stepNo">3</span>
        <div>
          <p>Enter the code and connect.</p>
          <div class="pairRow">
            <input
              id="code"
              bind:value={code}
              inputmode="numeric"
              maxlength="6"
              placeholder="000000"
              aria-label="Pairing code"
            />
            <button
              id="connectBtn"
              class="btn-primary"
              onclick={connect}
              disabled={pairing}
            >
              {pairing ? 'Connecting…' : 'Connect'}
            </button>
          </div>
        </div>
      </div>
      <p id="err" class="err" role="status">{localError}</p>
    </div>
  {/if}

  <footer class="foot">
    <button
      class="btn-ghost linklike"
      aria-expanded={showAgentNote}
      onclick={() => (showAgentNote = !showAgentNote)}
    >
      Agent on another computer?
    </button>
    {#if showAgentNote}
      <p class="hint">
        Not yet. The bridge talks to the API over loopback only, so both must run
        on this machine for now. A remote relay is a later decision, not this
        release.
      </p>
    {/if}
    <button id="finishBtn" class="btn-primary wide" onclick={() => window.close()}>
      Finish
    </button>
  </footer>
</main>

<style>
  main {
    max-width: 560px;
    margin: 0 auto;
    padding: 32px 20px 24px;
  }
  .head {
    display: flex;
    gap: 12px;
    align-items: center;
    margin-bottom: 18px;
  }
  .connect {
    margin-bottom: 14px;
  }
  .chip-row {
    display: flex;
    align-items: center;
    gap: 10px;
    margin-top: 10px;
  }
  .tabs {
    display: flex;
    gap: 4px;
    border-bottom: 1px solid var(--line);
  }
  .tab {
    background: transparent;
    border: none;
    border-bottom: 2px solid transparent;
    border-radius: 0;
    color: var(--muted);
    padding: 8px 14px;
  }
  .tab:hover {
    background: transparent;
    color: var(--text);
  }
  .tab.active {
    color: var(--text);
    border-bottom-color: var(--lantern);
  }
  .steps {
    margin-top: 14px;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .step {
    display: flex;
    gap: 12px;
  }
  .stepNo {
    width: 22px;
    height: 22px;
    flex: none;
    border-radius: 50%;
    display: grid;
    place-items: center;
    font-size: 12px;
    color: var(--lantern);
    border: 1px solid color-mix(in srgb, var(--lantern) 50%, transparent);
  }
  .prompt {
    margin-top: 6px;
    display: flex;
    gap: 8px;
    align-items: flex-start;
  }
  .prompt code {
    flex: 1;
    padding: 8px 10px;
    white-space: pre-wrap;
    word-break: break-word;
  }
  .copyBtn {
    flex: none;
    padding: 6px 10px;
    font-size: 12px;
  }
  .cmd {
    margin: 6px 0 0;
    padding: 8px 10px;
    background: var(--field);
    border: 1px solid var(--line-strong);
    border-radius: 7px;
    overflow-x: auto;
  }
  .cmd code {
    background: transparent;
    border: none;
    padding: 0;
  }
  .pairRow {
    margin-top: 6px;
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 8px;
  }
  .pairRow input {
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 17px;
    letter-spacing: 0.35em;
    text-align: center;
  }
  .foot {
    margin-top: 18px;
    display: flex;
    flex-direction: column;
    gap: 10px;
    align-items: flex-start;
  }
  .linklike {
    background: transparent;
    border: none;
    color: var(--muted);
    padding: 0;
    text-decoration: underline;
    text-underline-offset: 2px;
  }
  .linklike:hover {
    background: transparent;
    color: var(--text);
  }
  .wide {
    width: 100%;
  }
  .err {
    min-height: 1em;
  }
</style>
