// Protocol v1, pinned on both halves of the seam.
//
// The Go side is `packages/api/internal/bridge/protocol.go` (`ProtocolVersion`).
// A mismatch is refused, not guessed, so bump both or neither.

export const PROTOCOL = 1;
export const DEFAULT_PORT = 7431;
export const BRIDGE_PATH = '/bridge';

// Built-in challenge hints. A page containing one of these stops the run as
// awaiting-human: the human clears the check in the open tab, then the fetch is
// retried. These are hints, not a solver; recipes may add their own via
// expect.absent (checked server-side).
export const BUILTIN_MARKERS = [
  'Just a moment...',
  'Enable JavaScript and cookies to continue',
  'Checking your browser before accessing',
  'Verifying you are human',
  'Attention Required!',
  'cf-challenge-running',
] as const;

/** The bridge's input layers. */
export type IO = 'scripting' | 'turbo';

/** Actions the server may name. The scripting layer refuses the last two. */
export type ActionType =
  | 'wait_ms'
  | 'wait_selector'
  | 'wait_for_function'
  | 'scroll_to_bottom'
  | 'scroll_by'
  | 'scroll_down'
  | 'click'
  | 'type'
  | 'press'
  | 'navigate'
  | 'evaluate';

export interface Action {
  type: ActionType;
  selector?: string;
  text?: string;
  key?: string;
  url?: string;
  script?: string;
  ms?: number;
  px?: number;
}

/** Named built-ins the server may ask for (D33). Closed vocabulary: no caller
 * JS crosses into a signed-in tab, and every one of these is a fixed function
 * the bridge ships. */
export interface SettleOptions {
  quiet_ms?: number;
  max_ms?: number;
  poll_ms?: number;
}

export interface ScrollCollectOptions {
  max_rounds?: number;
  quiet_rounds?: number;
  step_px?: number;
  pause_ms?: number;
  item_selector?: string;
}

export interface PageTreeOptions {
  max_nodes?: number;
  max_depth?: number;
  min_text_len?: number;
}

export interface FetchRequest {
  id: string;
  url: string;
  actions?: Action[];
  wait_selector?: string;
  settle_ms?: number;
  timeout_ms?: number;
  screenshot?: boolean;
  full_page?: boolean;
  io?: IO;
  /** Named built-ins (D33). Absent means "do not run it". */
  settle?: SettleOptions;
  scroll_collect?: ScrollCollectOptions;
  page_tree?: 'dom' | 'ax' | 'both';
  page_tree_options?: PageTreeOptions;
  motion?: boolean;
  recipe?: string;
  lane?: string;
}

export interface ActionResult {
  type: string;
  ok: boolean;
  error?: string;
}

export interface PageNode {
  tag: string;
  role: string;
  path: string;
  text_len: number;
  text?: string;
  box?: [number, number, number, number];
  visible: boolean;
  children?: PageNode[];
  truncated?: boolean;
}

export interface MotionReport {
  animations: Array<{
    play_state: string;
    infinite: boolean;
    duration_ms: number | null;
    target: string | null;
  }>;
  pinned: Array<{ path: string; position: string; box: [number, number, number, number] }>;
  scroll_container: string | null;
}

export interface ScrollHarvest {
  rounds: Array<{ round: number; scroll_y: number; text_len: number; items: number; grew: boolean }>;
  at_bottom: boolean;
  text_len: number;
  items: number;
}

export interface FetchResult {
  status: 'ok' | 'awaiting-human' | 'blocked' | 'paused' | 'cancelled' | 'error';
  final_url?: string;
  title?: string;
  text?: string;
  html?: string;
  html_truncated?: boolean;
  screenshot_b64?: string;
  markers?: string[];
  actions_run?: ActionResult[];
  tab_id?: number;
  io?: IO;
  http_status?: number;
  error?: string;
  message?: string;
  ms?: number;
  /** How long the page took to go quiet. -1 when settle was not requested. */
  settled_ms?: number;
  tree?: PageNode;
  motion?: MotionReport;
  collected?: ScrollHarvest;
}

/** Control lane frames (M0). The server opens one tab, relays raw CDP and
 * closes it; `id` correlates every reply. The frames are additive, so a peer
 * that never sends them sees the same protocol as before. */
export interface ControlOpen {
  id: string;
  url?: string;
  keep_open?: boolean;
  /** The Go session id, for per-session groups and notifications. */
  session_id?: string;
}

export interface ControlOpened {
  id: string;
  tab_id: number;
  window_id: number;
  url: string;
}

export interface ControlCDP {
  id: string;
  tab_id: number;
  method: string;
  params?: Record<string, unknown>;
}

/** One named action in a control session. Fixed vocabulary: nothing here is
 * caller JavaScript, so the extension ships each action as a page function or
 * a fixed CDP call. */
export type ControlActionName =
  | 'snapshot'
  | 'click'
  | 'fill'
  | 'type'
  | 'press'
  | 'scroll'
  | 'wait'
  | 'text'
  | 'screenshot'
  | 'network.start'
  | 'network.stop'
  | 'console.start'
  | 'console.stop'
  | 'dialog'
  | 'upload'
  | 'emulate'
  | 'eval';

export interface ControlAct {
  id: string;
  tab_id: number;
  action: ControlActionName;
  ref?: string;
  selector?: string;
  text?: string;
  key?: string;
  px?: number;
  ms?: number;
  // CDP powers (M2). accept is optional because false is a real value; an
  // emulate with none of these set resets.
  full_page?: boolean;
  accept?: boolean;
  files?: string[];
  width?: number;
  height?: number;
  color_scheme?: string;
  device_scale_factor?: number;
}

/** One CDP event forwarded from a control tab. Only the families the session
 * subscribed to are sent, and never a page body: events are metadata. */
export interface ControlEvent {
  tab_id: number;
  method: string;
  params?: Record<string, unknown>;
}

/** The server asks the tab to show a card and wait for the human. The reply is
 * a plain control.result {ok:true}; the resolution arrives later as
 * handoff.complete, keyed by handoff_id. timeout_ms lets the card withdraw
 * itself when the server's wait ends. */
export interface ControlHandoff {
  id: string;
  tab_id: number;
  handoff_id: string;
  message: string;
  timeout_ms?: number;
}

/** The human's answer: continued, or took the tab back (cancelled). */
export interface HandoffComplete {
  handoff_id: string;
  cancelled?: boolean;
}

/** What the tab is doing, mirrored from the in-page card. */
export type PageStatusState = 'attached' | 'running' | 'waiting';

export interface PageStatus {
  tab_id: number;
  state: PageStatusState;
  owner: 'session' | 'user';
  message?: string;
  handoff_id?: string;
}

/** One actionable node a snapshot named. Refs are opaque to the caller. */
export interface SnapshotRef {
  ref: string;
  role: string;
  name: string;
  tag: string;
  visible: boolean;
}

export interface Snapshot {
  url: string;
  title: string;
  outline: string;
  refs: SnapshotRef[];
  ref_count: number;
  truncated: boolean;
}

export interface ControlResult {
  id: string;
  ok: boolean;
  code?: string;
  result?: unknown;
  error?: string;
}

export interface ControlClose {
  id: string;
  tab_id: number;
  release?: boolean;
}

export interface ControlClosed {
  id: string;
  tab_id: number;
}

/** Popup <-> background messages. */
export type PopupMessage =
  | { kind: 'status' }
  | { kind: 'pair'; code: string }
  | { kind: 'forget' }
  | { kind: 'pause'; on: boolean }
  | { kind: 'port'; port: number }
  | { kind: 'clear-history' };

export interface BridgeState {
  connected: boolean;
  paired: boolean;
  paused: boolean;
  lastError: string;
  port: number;
  /** Origins the server says it will ask for. Empty on an older server. */
  allowed?: string[];
  lastRun?: { origin: string; ms: number; actions: number; at: number } | null;
  /** Control sessions the background is hosting right now (M3). */
  controlSessions?: number;
  /** Last ten bridge errors, newest first, for the options diagnostics. */
  recentErrors?: string[];
}

// Control behaviour settings (M3). Persisted by the options page under the
// `settings` key in storage.local; the background reads them at the moment a
// setting applies (tab open, action, handoff). Defaults are the plan's table in
// section 11. Idle close is not here: it is the API's CONTROL_IDLE_MINUTES.
export type OpenWindow = 'current' | 'separate';
export type TabGrouping = 'shared' | 'session' | 'none';
export type CollapseGroups = 'auto' | 'off';
export type AgentInput = 'trusted' | 'synthetic';
export type HandoffNotifications = 'always' | 'recording' | 'off';

export interface ControlSettings {
  openWindow: OpenWindow;
  tabGrouping: TabGrouping;
  collapseGroups: CollapseGroups;
  agentInput: AgentInput;
  muteAgentTabs: boolean;
  handoffNotifications: HandoffNotifications;
}

export const SETTINGS_KEY = 'settings';

export const DEFAULT_SETTINGS: ControlSettings = {
  openWindow: 'current',
  tabGrouping: 'shared',
  collapseGroups: 'auto',
  agentInput: 'synthetic',
  muteAgentTabs: false,
  handoffNotifications: 'always',
};
