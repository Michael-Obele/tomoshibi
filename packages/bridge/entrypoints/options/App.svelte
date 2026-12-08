<script lang="ts">
  import { onMount } from 'svelte';
  import { browser } from 'wxt/browser';
  import { PROTOCOL, DEFAULT_PORT, DEFAULT_SETTINGS, SETTINGS_KEY } from '../../utils/protocol';
  import type {
    ControlSettings,
    OpenWindow,
    TabGrouping,
    CollapseGroups,
    AgentInput,
    HandoffNotifications,
  } from '../../utils/protocol';
  import { createBridge } from '../../utils/bridge.svelte';

  const bridge = createBridge();
  let settings = $state<ControlSettings>({ ...DEFAULT_SETTINGS });
  let port = $state(DEFAULT_PORT);
  let portEl = $state<HTMLInputElement>();
  let localError = $state('');
  let copied = $state(false);

  const version = $derived(browser.runtime.getManifest().version);
  const browserName = $derived(
    navigator.userAgent.includes('Firefox') ? 'Firefox' : 'Chrome',
  );
  const errors = $derived(
    bridge.state.recentErrors && bridge.state.recentErrors.length
      ? bridge.state.recentErrors
      : bridge.state.lastError
        ? [bridge.state.lastError]
        : [],
  );

  async function load() {
    const stored = (await browser.storage.local.get([SETTINGS_KEY, 'port'])) as {
      settings?: Partial<ControlSettings>;
      port?: number;
    };
    if (stored.settings) settings = { ...DEFAULT_SETTINGS, ...stored.settings };
    port = Number(stored.port) || DEFAULT_PORT;
    if (portEl) portEl.value = String(port);
  }

  async function saveSetting(patch: Partial<ControlSettings>) {
    settings = { ...settings, ...patch };
    await browser.storage.local.set({ [SETTINGS_KEY]: settings });
  }

  async function savePort() {
    const value = Number(portEl?.value);
    if (!Number.isInteger(value) || value < 1 || value > 65535) {
      localError = 'Port must be a number between 1 and 65535.';
      return;
    }
    localError = '';
    await browser.runtime.sendMessage({ kind: 'port', port: value });
    setTimeout(bridge.refresh, 600);
  }

  function diagnosticsText() {
    return [
      'Tomoshibi Bridge diagnostics',
      `version: ${version}`,
      `protocol: ${PROTOCOL}`,
      `browser: ${browserName}`,
      `state: ${bridge.state.connected ? (bridge.state.paired ? 'paired' : 'connected, unpaired') : 'offline'}`,
      `port: ${port}`,
      '',
      'recent errors:',
      ...(errors.length ? errors.map((e) => `- ${e}`) : ['(none)']),
    ].join('\n');
  }

  async function copyDiagnostics() {
    try {
      await navigator.clipboard.writeText(diagnosticsText());
      copied = true;
      setTimeout(() => (copied = false), 1500);
    } catch {
      localError = 'Clipboard is unavailable.';
    }
  }

  onMount(() => {
    load();
    return bridge.subscribe();
  });
</script>

<main>
  <header class="head">
    <span class="brand" aria-hidden="true">灯</span>
    <div>
      <h1 id="title">Settings</h1>
      <p class="muted">Make it yours, and see exactly what it will not do.</p>
    </div>
  </header>

  <section class="card">
    <h2>Behaviour</h2>
    <p class="hint">
      Saved now, applied as the matching control features land. The API also has
      its own idle timeout for sessions.
    </p>
    <label class="row">
      <span>Open agent tabs</span>
      <select
        id="openWindow"
        value={settings.openWindow}
        onchange={(e) =>
          saveSetting({ openWindow: (e.currentTarget as HTMLSelectElement).value as OpenWindow })}
      >
        <option value="current">Current window</option>
        <option value="separate">Separate window</option>
      </select>
    </label>
    <label class="row">
      <span>Tab grouping</span>
      <select
        id="tabGrouping"
        value={settings.tabGrouping}
        onchange={(e) =>
          saveSetting({ tabGrouping: (e.currentTarget as HTMLSelectElement).value as TabGrouping })}
      >
        <option value="shared">Shared group</option>
        <option value="session">Per session</option>
        <option value="none">None</option>
      </select>
    </label>
    <label class="row">
      <span>Collapse groups</span>
      <select
        id="collapseGroups"
        value={settings.collapseGroups}
        onchange={(e) =>
          saveSetting({
            collapseGroups: (e.currentTarget as HTMLSelectElement).value as CollapseGroups,
          })}
      >
        <option value="auto">Auto</option>
        <option value="off">Off</option>
      </select>
    </label>
    <label class="row">
      <span>Close idle tabs after</span>
      <span class="inline">
        <input
          id="idleCloseMinutes"
          type="number"
          min="1"
          max="1440"
          value={settings.idleCloseMinutes}
          onchange={(e) => {
            const n = Number((e.currentTarget as HTMLInputElement).value);
            saveSetting({ idleCloseMinutes: Number.isFinite(n) && n > 0 ? n : DEFAULT_SETTINGS.idleCloseMinutes });
          }}
        />
        <span class="muted">minutes</span>
      </span>
    </label>
    <label class="row">
      <span>Agent input</span>
      <select
        id="agentInput"
        value={settings.agentInput}
        onchange={(e) =>
          saveSetting({ agentInput: (e.currentTarget as HTMLSelectElement).value as AgentInput })}
      >
        <option value="synthetic">Synthetic</option>
        <option value="trusted">Trusted (CDP)</option>
      </select>
    </label>
    <label class="row">
      <span>Mute agent tabs</span>
      <input
        id="muteAgentTabs"
        type="checkbox"
        checked={settings.muteAgentTabs}
        onchange={(e) => saveSetting({ muteAgentTabs: (e.currentTarget as HTMLInputElement).checked })}
      />
    </label>
    <label class="row">
      <span>Handoff notifications</span>
      <select
        id="handoffNotifications"
        value={settings.handoffNotifications}
        onchange={(e) =>
          saveSetting({
            handoffNotifications: (e.currentTarget as HTMLSelectElement).value as HandoffNotifications,
          })}
      >
        <option value="always">Always</option>
        <option value="recording">While recording</option>
        <option value="off">Off</option>
      </select>
    </label>
  </section>

  <section class="card">
    <h2>Connection</h2>
    <div class="row">
      <span>API address</span>
      <span class="inline">
        <span class="muted">127.0.0.1</span>
        <input
          id="port"
          bind:this={portEl}
          inputmode="numeric"
          value={port}
          aria-label="Tomoshibi port"
        />
        <button id="savePort" onclick={savePort}>Save</button>
      </span>
    </div>
    <p class="hint">
      The bridge is loopback only, so the host is always this machine. The port
      is where your Tomoshibi API listens.
    </p>
    <p id="err" class="err" role="status">{localError}</p>
  </section>

  <section class="card">
    <h2>Diagnostics</h2>
    <dl class="diag">
      <div><dt>Extension version</dt><dd>{version}</dd></div>
      <div><dt>Protocol version</dt><dd>{PROTOCOL}</dd></div>
      <div><dt>Browser</dt><dd>{browserName}</dd></div>
      <div>
        <dt>State</dt>
        <dd>{bridge.state.connected ? (bridge.state.paired ? 'Paired' : 'Connected, unpaired') : 'Offline'}</dd>
      </div>
      <div><dt>Control sessions</dt><dd>{bridge.state.controlSessions ?? 0}</dd></div>
    </dl>
    <div class="errors">
      <span class="muted">Last ten errors</span>
      {#if errors.length}
        <ul>
          {#each errors as err (err)}
            <li class="err">{err}</li>
          {/each}
        </ul>
      {:else}
        <p class="hint">None.</p>
      {/if}
    </div>
    <button id="copyDiagnostics" class="btn-ghost" onclick={copyDiagnostics}>
      {copied ? 'Copied' : 'Copy diagnostics'}
    </button>
  </section>

  <section class="card">
    <h2>What this never does</h2>
    <ul class="never">
      <li>No cookie access.</li>
      <li>No typing into passwords or codes, ever.</li>
      <li>No reading tabs it was not asked about.</li>
      <li>No remote relay — loopback only.</li>
      <li>No account, no telemetry, no analytics.</li>
    </ul>
  </section>
</main>

<style>
  main {
    max-width: 560px;
    margin: 0 auto;
    padding: 28px 20px 24px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .head {
    display: flex;
    gap: 12px;
    align-items: center;
  }
  .card {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }
  .row {
    display: grid;
    grid-template-columns: 180px 1fr;
    align-items: center;
    gap: 12px;
    font-size: 13px;
  }
  .inline {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .inline input[type="number"] {
    width: 88px;
  }
  input[type="checkbox"] {
    justify-self: start;
    width: 16px;
    height: 16px;
  }
  .diag {
    margin: 0;
    display: flex;
    flex-direction: column;
    gap: 4px;
  }
  .diag div {
    display: grid;
    grid-template-columns: 180px 1fr;
    gap: 12px;
    font-size: 13px;
  }
  .diag dt {
    color: var(--muted);
  }
  .diag dd {
    margin: 0;
  }
  .errors ul {
    margin: 6px 0 0;
    padding-left: 18px;
    display: flex;
    flex-direction: column;
    gap: 2px;
    font-size: 12px;
  }
  .never {
    margin: 0;
    padding-left: 18px;
    display: flex;
    flex-direction: column;
    gap: 4px;
    font-size: 13px;
    color: var(--muted);
  }
  #copyDiagnostics {
    align-self: flex-start;
  }
</style>
