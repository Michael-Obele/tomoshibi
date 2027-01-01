import { getConfig } from "./config.js";

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Scrape types
// ---------------------------------------------------------------------------

export interface ScreenshotOpts {
  width?: number;
  height?: number;
  /** Capture the whole scrollable page. Defaults to true; false = viewport only. */
  full_page?: boolean;
  format?: "jpeg" | "png";
  quality?: number;
  wait_selector?: string;
  scale?: "device" | "css";
}

export interface ImageProcessOpts {
  format?: "jpeg" | "png";
  max_width?: number;
  quality?: number;
}

export type ScrapeActionType =
  | "wait_ms"
  | "wait_selector"
  | "click"
  | "scroll_down"
  | "scroll_to_bottom"
  | "wait_for_function"
  | "evaluate";

export interface ScrapeAction {
  type: ScrapeActionType;
  ms?: number;
  selector?: string;
  /** JS for evaluate (expression) or wait_for_function (predicate). */
  script?: string;
}

export interface ExtractField {
  selector: string;
  attr?: string;
  multiple?: boolean;
}

export interface ImageData {
  url?: string;
  blob?: string;
  format?: string;
  alt?: string;
  title?: string;
  source?: string;
  width?: number;
  height?: number;
  size_bytes?: number;
}

export interface ScreenshotData {
  blob?: string;
  url?: string;
  format?: string;
  full_page?: boolean;
  /** True when the page exceeded the server's height cap and was clipped. */
  truncated?: boolean;
  width?: number;
  height?: number;
  size_bytes?: number;
  captured_at?: string;
}


/**
 * The API takes an options object for the bridge built-ins; the tool surface also
 * accepts a bare `true` because that is how a caller writes "yes, please". This is
 * the one place the two shapes are reconciled, so every scrape path shares it —
 * sending `settle: true` verbatim failed gin's strict bind with a generic 400.
 */
export function coerceBuiltins<T extends Record<string, unknown>>(params: T): T {
  const out = { ...params } as Record<string, unknown>;
  if (out.settle === true) out.settle = {};
  if (out.scroll_collect === true) out.scroll_collect = {};
  return out as T;
}

export interface ScrapeParams {
  url: string;
  mode?: "smart" | "static" | "dynamic";
  screenshot?: boolean;
  screenshot_opts?: ScreenshotOpts;
  images?: boolean;
  image_format?: "url" | "blob";
  max_images?: number;
  max_image_size_kb?: number;
  image_process?: ImageProcessOpts;
  actions?: ScrapeAction[];
  extract_schema?: Record<string, ExtractField>;
  summary?: boolean;
  summary_sentences?: number;
  redact_pii?: boolean;
  block_ads?: boolean;
  remove_base64_images?: boolean;
  include_links?: boolean;
  auto_extract?: boolean;
  capture_network?: boolean;
  /** Serve through an installed recipe by id (wins over the host auto-match). */
  recipe?: string;
  /**
   * Whose network and session answer: "anonymous" (default), "bridge" (your
   * signed-in browser, no recipe needed), or "auto" (cheap lanes first, then the
   * browser for an allowed origin).
   */
  transport?: "anonymous" | "bridge" | "auto";
  /** Poll challenged bridge tabs and retry until the human clears them. */
  wait_for_human?: boolean;
  human_timeout_ms?: number;
  /** Wait until the page stops moving instead of sleeping a guessed duration.
   * `true` is shorthand for the defaults. */
  settle?: boolean | { quiet_ms?: number; max_ms?: number; poll_ms?: number };
  /** Walk a page that grows as you scroll (infinite feeds, lazy loading).
   * `true` is shorthand for the defaults. */
  scroll_collect?:
    | boolean
    | {
        max_rounds?: number;
        quiet_rounds?: number;
        step_px?: number;
        pause_ms?: number;
        item_selector?: string;
      };
  /** Structural outline of the page: "dom" (works on Firefox), "ax" (real a11y tree), or "both". */
  page_tree?: "dom" | "ax" | "both";
  page_tree_options?: { max_nodes?: number; max_depth?: number; min_text_len?: number };
  /** Report what is animating, what is pinned, and which element owns scrolling. */
  motion?: boolean;
  /** @deprecated Use `mode: "dynamic"` instead. */
  render?: boolean;
}

/** One node of the page outline, from either the DOM or the accessibility tree. */
export interface PageNode {
  tag: string;
  role: string;
  path: string;
  text_len: number;
  text?: string;
  box?: number[];
  visible: boolean;
  children?: PageNode[];
}

/** What is animating and what is pinned on a page. */
export interface MotionReport {
  animations: { play_state: string; infinite: boolean; duration_ms?: number; target?: string }[];
  pinned: { path: string; position: string; box?: number[] }[];
  scroll_container?: string;
}

/** A query and the pages behind it, from POST /v1/research. */
export interface ResearchParams {
  query: string;
  /** How many SERP results to ask for (default 10). */
  limit?: number;
  /** How many of those to actually read (default 5, capped at 20). */
  pages?: number;
  /** `browser:ddg` | `browser:google` | `browser:bing`, or empty for the chain. */
  engine?: string;
  transport?: "anonymous" | "bridge" | "auto";
  mode?: string;
  wait_for_human?: boolean;
  human_timeout_ms?: number;
  summary?: boolean;
  page_tree?: "dom" | "ax" | "both";
  motion?: boolean;
  scroll_collect?: boolean;
}

export interface ResearchPage {
  url: string;
  title?: string;
  markdown?: string;
  summary?: string;
  word_count?: number;
  provenance?: Provenance;
  page_tree?: PageNode;
  motion?: MotionReport;
  error?: string;
}

/** One tab waiting on a human to clear a bot check in their browser. */
export interface ChallengeItem {
  url: string;
  origin?: string;
  markers?: string[];
  tab_id?: number;
  engine?: string;
}

export interface ResearchResult {
  query: string;
  results: { title: string; url: string; description?: string; engine?: string }[];
  pages: ResearchPage[];
  failures: ResearchPage[];
  challenges?: ChallengeItem[];
  elapsed_ms: number;
  paid_api_used: boolean;
}

export interface EvaluationResult {
  type: string;
  result?: unknown;
  error?: string;
  truncated?: boolean;
}export interface DataSource {
  source: string;
  data: unknown;
}

export interface ExtractedData {
  sources: DataSource[];
  canvases?: number;
  truncated?: boolean;
}

export interface CapturedResponse {
  url: string;
  method: string;
  status: number;
  content_type?: string;
  resource_type?: string;
  body?: string;
  size_bytes?: number;
  truncated?: boolean;
  from_cache?: boolean;
  redirected?: boolean;
  count?: number;
  body_error?: string;
}

export interface NetworkCapture {
  responses: CapturedResponse[];
  truncated?: boolean;
  dropped?: number;
}

/**
 * How a page was fetched. Present only when a recipe routed the request
 * (currently the browser-bridge lane); absent for the plain HTTP/headless path.
 * Field names match the JSON the API sends (actions_run, not actions).
 */
export interface Provenance {
  transport?: string;
  lane?: string;
  recipe?: string;
  io?: string;
  actions_run?: number;
  /** Actions the browser refused or could not run, with the reason. */
  actions_failed?: string[];
  markers?: string[];
  pages?: number;
  ms?: number;
  untrusted?: boolean;
}

export interface ScrapeResult {
  url: string;
  markdown: string;
  html?: string;
  metadata: Record<string, string>;
  images?: ImageData[];
  screenshot?: ScreenshotData;
  summary?: string;
  extracted?: Record<string, unknown>;
  links?: LinkData[];
  evaluations?: EvaluationResult[];
  extracted_data?: ExtractedData;
  network?: NetworkCapture;
  provenance?: Provenance;
}

export interface MultiScrapeParams {
  urls: string[];
  mode?: "smart" | "static" | "dynamic";
  screenshot?: boolean;
  screenshot_opts?: ScreenshotOpts;
  images?: boolean;
  image_format?: "url" | "blob";
  max_images?: number;
  max_image_size_kb?: number;
  image_process?: ImageProcessOpts;
  actions?: ScrapeAction[];
  extract_schema?: Record<string, ExtractField>;
  summary?: boolean;
  summary_sentences?: number;
  redact_pii?: boolean;
  block_ads?: boolean;
  remove_base64_images?: boolean;
  include_links?: boolean;
  auto_extract?: boolean;
  capture_network?: boolean;
  /** Serve through an installed recipe by id (applies to every URL). */
  recipe?: string;
  transport?: "anonymous" | "bridge" | "auto";
  wait_for_human?: boolean;
  human_timeout_ms?: number;
  /** @deprecated Use `mode: "dynamic"` instead. */
  render?: boolean;
}

export interface MultiScrapeItem {
  url: string;
  title?: string;
  word_count?: number;
  markdown?: string;
  html?: string;
  metadata?: Record<string, string>;
  screenshot?: ScreenshotData;
  images?: ImageData[];
  links?: LinkData[];
  extracted?: Record<string, unknown>;
  summary?: string;
  error?: string;
  evaluations?: EvaluationResult[];
  extracted_data?: ExtractedData;
  network?: NetworkCapture;
  provenance?: Provenance;
}

export interface MultiScrapeResponse {
  results: MultiScrapeItem[];
  challenges?: ChallengeItem[];
}

// ---------------------------------------------------------------------------
// Crawl types
// ---------------------------------------------------------------------------

export interface CrawlParams {
  url: string;
  mode?: "smart" | "static" | "dynamic";
  render?: boolean;
  screenshot?: boolean;
  images?: boolean;
  image_format?: "url" | "blob";
  maxDepth?: number;
  limit?: number;
  include_paths?: string[];
  exclude_paths?: string[];
  webhook_url?: string;
  webhook_secret?: string;
}

export interface CrawlResponse {
  id: string;
  url: string;
  render: boolean;
  screenshot: boolean;
  images: boolean;
  maxDepth: number;
  limit: number;
  image_format?: string;
}

export interface CrawlPageResult {
  url: string;
  /** May be absent — the backend omits it when the page has no H1 heading. */
  title?: string;
  preview?: string;
}

export interface CrawlResultData {
  status: "completed" | "partial" | "failed" | "cancelled";
  total_pages: number;
  max_depth: number;
  limit: number;
  pages: CrawlPageResult[];
  failed_urls?: { url: string; error: string }[];
}

export interface CrawlStatusResponse {
  id: string;
  queue?: string;
  state: "pending" | "active" | "completed" | "failed" | "retry" | "cancelled";
  crawl?: CrawlResultData;
  failed_urls?: { url: string; error: string }[];
}

// ---------------------------------------------------------------------------
// Search types
// ---------------------------------------------------------------------------

export interface SearchParams {
  query: string;
  offset?: number;
  limit?: number;
  mode?: "fast";
  includeDomains?: string[];
  excludeDomains?: string[];
  requiredText?: string[];
  maxAge?: 1 | 7 | 30;
  category?: "general" | "news" | "code";
  rerank?: boolean;
  /**
   * Pick the backend by name: `browser:ddg`, `browser:google`, `browser:bing`.
   * Those read the engine's results page inside your signed-in browser, which is
   * the way an engine that blocks a datacenter address still answers.
   */
  engine?: string;
  wait_for_human?: boolean;
  human_timeout_ms?: number;
}

export interface SearchResult {
  title: string;
  url: string;
  description: string;
  domain?: string;
  id?: string;
  relevance?: number;
  highlights?: string[];
}

export interface SearchResponse {
  query: string;
  results: SearchResult[];
  hasMore: boolean;
  nextOffset: number;
  count: number;
}

// ---------------------------------------------------------------------------
// Link types (mirrors domain.LinkData)
// ---------------------------------------------------------------------------

export interface LinkData {
  url: string;
  text?: string;
  isInternal: boolean;
}

// ---------------------------------------------------------------------------
// Map types (POST /v1/map)
// ---------------------------------------------------------------------------

export interface MapParams {
  url: string;
  search?: string;
  limit?: number;
}

export interface MapLink {
  url: string;
  source: string;
}

export interface MapResponse {
  url: string;
  count: number;
  links: MapLink[];
}

// ---------------------------------------------------------------------------
// Batch types (POST /v1/batch/scrape + GET /v1/batch/:id)
// ---------------------------------------------------------------------------

export interface BatchParams {
  urls: string[];
}

export interface BatchTask {
  id: string;
  url: string;
}

export interface BatchResponse {
  batch_id: string;
  tasks: BatchTask[];
}

export interface BatchStatusResponse {
  batch_id: string;
  total: number;
  completed: number;
  failed: number;
  tasks: BatchTask[];
}

// ---------------------------------------------------------------------------
// Monitor types
// ---------------------------------------------------------------------------

export interface MonitorParams {
  url: string;
  interval_seconds?: number;
  webhook_url?: string;
  webhook_secret?: string;
}

export interface MonitorResponse {
  id: string;
  url: string;
  interval_seconds: number;
  next_check: string;
}

export interface MonitorStatusResponse {
  id: string;
  url: string;
  interval_seconds: number;
  next_check: string;
  last_hash?: string;
}

// ---------------------------------------------------------------------------
// Browser bridge types (GET /v1/bridge, POST /v1/bridge/*)
// ---------------------------------------------------------------------------

/** One paired browser, minus its token hash. */
export interface BridgeDevice {
  name: string;
  paired_at: string;
  last_seen?: string;
  /** First few hex chars of the stored hash — an identifier, not a credential. */
  token_hint?: string;
}

export interface BridgeStatus {
  enabled: boolean;
  port?: string;
  paired: BridgeDevice[];
  allowed_origins: string[];
  /** Present only when the status call asked for the code. */
  pairing_code?: string;
  hint?: string;
}

export interface BridgeMutationResult {
  added?: string[];
  already?: string[];
  removed?: string[];
  invalid?: string[];
  allowed_origins?: string[];
  paired?: BridgeDevice[];
}

// ---------------------------------------------------------------------------
// Browser control types (GET/POST /v1/control/*)
// ---------------------------------------------------------------------------

/** One live agent-controlled tab, owned by the Go API's control registry. */
export interface ControlSession {
  id: string;
  tab_id: number;
  url: string;
  title: string;
  origin: string;
  state: "idle" | "running" | "waiting";
  io?: "scripting" | "turbo";
  created_at?: string;
  last_used_at?: string;
}

/** One ref a snapshot handed out: the agent names it, the page resolves it. */
export interface ControlRef {
  ref: string;
  role?: string;
  name?: string;
  tag?: string;
  visible?: boolean;
}

/** The agent's compact view of a page. `outline` is what the model reads. */
export interface ControlSnapshot {
  url: string;
  title: string;
  outline: string;
  refs?: ControlRef[];
  ref_count?: number;
  truncated?: boolean;
}

export interface ControlStatus {
  enabled: boolean;
  extension_connected: boolean;
  sessions: ControlSession[];
  limits?: Record<string, number>;
}

/** One named interaction the extension runs in the tab. Closed vocabulary. */
export interface ControlAction {
  action: string;
  ref?: string;
  selector?: string;
  text?: string;
  key?: string;
  px?: number;
  ms?: number;
  full_page?: boolean;
  accept?: boolean;
  files?: string[];
  width?: number;
  height?: number;
  color_scheme?: string;
  device_scale_factor?: number;
}

export interface ControlActionResult {
  ok: boolean;
  action: string;
  result?: unknown;
  error?: string;
}

/** One captured response from a control session's network buffer. */
export interface ControlNetworkResponse {
  url: string;
  method: string;
  status: number;
  content_type?: string;
  resource_type?: string;
  body?: string;
  size_bytes?: number;
  truncated?: boolean;
}

export interface ControlNetworkCapture {
  responses: ControlNetworkResponse[];
  truncated?: boolean;
  dropped?: number;
}

/** One console call or uncaught exception captured in a control session. */
export interface ControlConsoleEntry {
  level: string;
  text: string;
  ts: number;
}

export interface ControlConsoleCapture {
  entries: ControlConsoleEntry[];
  truncated?: boolean;
}

/** A PNG of the session's tab, base64 like every screenshot on this API. */
export interface ControlScreenshot {
  screenshot_b64: string;
  format: string;
  full_page: boolean;
  truncated?: boolean;
}

/** The human's answer to a handoff. Cancelled means they took the tab back. */
export interface ControlHandoffResult {
  resolved: boolean;
  cancelled?: boolean;
}

// ---------------------------------------------------------------------------
// SSRF Prevention
// ---------------------------------------------------------------------------

/**
 * Validate a URL to prevent Server-Side Request Forgery attacks.
 * Blocks private IPs, localhost, and non-HTTP(S) protocols.
 */
function validateUrl(url: string): boolean {
  try {
    const parsed = new URL(url);

    // Must be HTTP or HTTPS
    if (!["http:", "https:"].includes(parsed.protocol)) {
      return false;
    }

    // Block private/internal hosts
    const hostname = parsed.hostname.toLowerCase();
    if (
      hostname === "localhost" ||
      hostname === "127.0.0.1" ||
      hostname === "0.0.0.0" ||
      hostname.startsWith("10.") ||
      hostname.startsWith("172.16.") ||
      hostname.startsWith("192.168.") ||
      hostname.endsWith(".local") ||
      hostname.endsWith(".internal")
    ) {
      return false;
    }

    return true;
  } catch {
    return false;
  }
}

// ---------------------------------------------------------------------------
// Tomoshibi API Client (formerly Cinder)
// ---------------------------------------------------------------------------

/**
 * Timeout configuration per endpoint type (milliseconds).
 *
 * These are deliberately generous: the Tomoshibi backend runs on Fly.io with
 * scale-to-zero, so a request may first trigger a ~10-15s cold start before
 * the actual work begins. Tight timeouts turn cold starts into hard failures.
 */
export const TOMOSHI_TIMEOUT = {
  scrape: 60_000,
  crawl: 30_000,
  crawlStatus: 15_000,
  search: 30_000,
  monitor: 30_000,
  monitorStatus: 15_000,
  monitorDelete: 15_000,
  map: 30_000,
  batch: 30_000,
  batchStatus: 15_000,
  links: 60_000,
  bridge: 15_000,
  control: 120_000,
} as const;

/** Header the backend accepts per-request env overrides on (JSON object of NAME → value). */
export const ENV_HEADER = "X-Tomoshi-Env";

/** True when TOMOSHI_FORWARD_ENV turns env forwarding off entirely. */
export function forwardEnvDisabled(setting: string): boolean {
  const s = setting.trim().toLowerCase();
  return s === "false" || s === "0" || s === "off" || s === "never";
}

/**
 * Build the X-Tomoshi-Env header value: the backend-wanted names that exist
 * in `env`, restricted to TOMOSHI_FORWARD_ENV when it is a comma list.
 * Returns undefined when there is nothing (safe) to send. The backend
 * re-validates against its own allowlist — we never need to know it.
 */
export function buildForwardEnvHeader(
  wanted: string[],
  setting: string,
  env: Record<string, string | undefined>,
): string | undefined {
  if (forwardEnvDisabled(setting)) return undefined;
  let names = wanted;
  const trimmed = setting.trim();
  if (trimmed !== "") {
    const allow = new Set(
      trimmed
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean),
    );
    names = wanted.filter((n) => allow.has(n));
  }
  const out: Record<string, string> = {};
  for (const name of names) {
    const value = env[name];
    if (value) out[name] = value;
  }
  if (Object.keys(out).length === 0) return undefined;
  const json = JSON.stringify(out);
  // Defensive cap: stay well under common 16 KiB header limits.
  return json.length > 6144 ? undefined : json;
}

/**
 * HTTP client for the Tomoshibi API (formerly Cinder).
 * Wraps all Tomoshibi endpoints with type-safe methods, error handling, and SSRF prevention.
 */
export class TomoshiClient {
  private baseUrl: string;
  private apiKey: string;
  /** Cached GET /v1/env: undefined = not fetched yet, null = unsupported. */
  private envWanted: string[] | null | undefined = undefined;
  private envDiscover: Promise<string[] | null> | null = null;

  constructor() {
    const config = getConfig();
    const rawUrl = (config as any).TOMOSHI_API_URL || config.CINDER_API_URL;
    this.baseUrl = rawUrl.replace(/\/+$/, "");
    this.apiKey = config.TOMOSHI_API_KEY || config.CINDER_API_KEY;
  }

  private get headers(): Record<string, string> {
    const h: Record<string, string> = {
      "Content-Type": "application/json",
    };
    if (this.apiKey) {
      // Tomoshibi expects the API key as `X-API-Key` (see API docs §8).
      h["X-API-Key"] = this.apiKey;
    }
    return h;
  }

  /**
   * Base headers plus X-Tomoshi-Env: the allowlisted search API keys this
   * backend asked for (GET /v1/env) that are present in our own env. This is
   * the "configure the key once, in the MCP env" path — the backend resolves
   * them per request and never stores them.
   */
  private async requestHeaders(): Promise<Record<string, string>> {
    const setting = getConfig().TOMOSHI_FORWARD_ENV;
    if (forwardEnvDisabled(setting)) return this.headers;
    const wanted = await this.wantedEnvNames();
    const forwarded = wanted
      ? buildForwardEnvHeader(wanted, setting, process.env)
      : undefined;
    if (!forwarded) return this.headers;
    return { ...this.headers, [ENV_HEADER]: forwarded };
  }

  /** Env var names the backend accepts per request; null = unsupported. */
  private wantedEnvNames(): Promise<string[] | null> {
    if (this.envWanted !== undefined) return Promise.resolve(this.envWanted);
    if (!this.envDiscover) this.envDiscover = this.discoverEnvNames();
    return this.envDiscover;
  }

  private async discoverEnvNames(): Promise<string[] | null> {
    try {
      const res = await fetch(`${this.baseUrl}/v1/env`, {
        method: "GET",
        headers: this.headers,
        signal: AbortSignal.timeout(5000),
      });
      if (!res.ok) {
        this.envWanted = null;
        return null;
      }
      const data = (await res.json()) as { env?: unknown };
      const names = Array.isArray(data.env)
        ? data.env.filter((n): n is string => typeof n === "string")
        : [];
      this.envWanted = names;
      return names;
    } catch {
      // Older backend (404), unreachable, or timeout: stop asking for the
      // lifetime of this process. Forwarding is an enhancement — a dead
      // discovery endpoint must not tax every call.
      this.envWanted = null;
      return null;
    }
  }

  private async request<T>(
    method: string,
    path: string,
    body?: unknown,
    timeout?: number,
  ): Promise<T> {
    const url = `${this.baseUrl}${path}`;
    const controller = new AbortController();
    const timer = timeout
      ? setTimeout(() => controller.abort(), timeout)
      : null;

    try {
      const headers = await this.requestHeaders();
      const response = await fetch(url, {
        method,
        headers,
        body: body ? JSON.stringify(body) : undefined,
        signal: controller.signal,
      });

      // 204 No Content (e.g. DELETE /v1/monitor/:id) has no body to parse.
      if (response.status === 204) {
        return undefined as T;
      }

      if (!response.ok) {
        const errorBody = await response.text().catch(() => "");
        throw new TomoshiError(
          `Tomoshibi API error: ${response.status} ${response.statusText}`,
          response.status,
          errorBody,
        );
      }

      return (await response.json()) as T;
    } catch (err) {
      if (err instanceof TomoshiError) throw err;
      if (err instanceof DOMException && err.name === "AbortError") {
        throw new TomoshiError(`Request timed out after ${timeout}ms`, 408, "");
      }
      throw new TomoshiError(
        err instanceof Error ? err.message : "Unknown error",
        0,
        "",
      );
    } finally {
      if (timer) clearTimeout(timer);
    }
  }

  /**
   * Scrape a single webpage.
   * POST /v1/scrape
   */
  async scrape(params: ScrapeParams): Promise<ScrapeResult> {
    if (!validateUrl(params.url)) {
      throw new TomoshiError(
        "Invalid or blocked URL. Only HTTP(S) URLs to public hosts are allowed.",
        400,
        "",
      );
    }
    return this.request<ScrapeResult>(
      "POST",
      "/v1/scrape",
      coerceBuiltins(params as unknown as Record<string, unknown>),
      TOMOSHI_TIMEOUT.scrape,
    );
  }

  /**
   * Search plus the pages behind it, in one call and one budget.
   * POST /v1/research — the query goes to `engine` (or the configured chain),
   * then the top `pages` results are read with `transport`.
   */
  async research(params: ResearchParams): Promise<ResearchResult> {
    return this.request<ResearchResult>(
      "POST",
      "/v1/research",
      params,
      TOMOSHI_TIMEOUT.scrape * 3,
    );
  }

  /**
   * Scrape multiple URLs synchronously (no Redis).
   * POST /v1/scrape with { urls: [...] } — mirrors web_fetch_exa and
   * Firecrawl POST /v2/batch/scrape sync. Max 10 URLs, errgroup limit 5.
   */
  async scrapeMulti(params: MultiScrapeParams): Promise<MultiScrapeResponse> {
    for (const u of params.urls) {
      if (!validateUrl(u)) {
        throw new TomoshiError(
          `Invalid or blocked URL in multi-scrape: ${u}. Only HTTP(S) URLs to public hosts are allowed.`,
          400,
          "",
        );
      }
    }
    return this.request<MultiScrapeResponse>(
      "POST",
      "/v1/scrape",
      params,
      TOMOSHI_TIMEOUT.scrape,
    );
  }

  /**
   * Enqueue an asynchronous crawl job.
   * POST /v1/crawl
   */
  async crawl(params: CrawlParams): Promise<CrawlResponse> {
    if (!validateUrl(params.url)) {
      throw new TomoshiError(
        "Invalid or blocked URL. Only HTTP(S) URLs to public hosts are allowed.",
        400,
        "",
      );
    }
    return this.request<CrawlResponse>(
      "POST",
      "/v1/crawl",
      params,
      TOMOSHI_TIMEOUT.crawl,
    );
  }

  /**
   * Get crawl job status.
   * GET /v1/crawl/:id
   */
  async getCrawlStatus(id: string): Promise<CrawlStatusResponse> {
    return this.request<CrawlStatusResponse>(
      "GET",
      `/v1/crawl/${encodeURIComponent(id)}`,
      undefined,
      TOMOSHI_TIMEOUT.crawlStatus,
    );
  }

  /**
   * Search the web via SearXNG (primary) or Brave Search (fallback).
   * POST /v1/search
   */
  async search(params: SearchParams): Promise<SearchResponse> {
    return this.request<SearchResponse>(
      "POST",
      "/v1/search",
      params,
      TOMOSHI_TIMEOUT.search,
    );
  }

  /**
   * Discover URLs on a site via sitemap/link traversal.
   * POST /v1/map
   */
  async map(params: MapParams): Promise<MapResponse> {
    if (!validateUrl(params.url)) {
      throw new TomoshiError(
        "Invalid or blocked URL. Only HTTP(S) URLs to public hosts are allowed.",
        400,
        "",
      );
    }
    return this.request<MapResponse>(
      "POST",
      "/v1/map",
      params,
      TOMOSHI_TIMEOUT.map,
    );
  }

  /**
   * Enqueue a batch scrape job (requires Redis).
   * POST /v1/batch/scrape
   */
  async batchScrape(params: BatchParams): Promise<BatchResponse> {
    for (const u of params.urls) {
      if (!validateUrl(u)) {
        throw new TomoshiError(
          `Invalid or blocked URL in batch: ${u}. Only HTTP(S) URLs to public hosts are allowed.`,
          400,
          "",
        );
      }
    }
    return this.request<BatchResponse>(
      "POST",
      "/v1/batch/scrape",
      params,
      TOMOSHI_TIMEOUT.batch,
    );
  }

  /**
   * Get batch scrape status (requires Redis).
   * GET /v1/batch/:id
   */
  async getBatchStatus(batchId: string): Promise<BatchStatusResponse> {
    return this.request<BatchStatusResponse>(
      "GET",
      `/v1/batch/${encodeURIComponent(batchId)}`,
      undefined,
      TOMOSHI_TIMEOUT.batchStatus,
    );
  }

  /**
   * Extract links from a page (via scrape with include_links).
   * Reuses POST /v1/scrape — same SSRF/timeouts as scrape.
   */
  async links(url: string): Promise<ScrapeResult> {
    if (!validateUrl(url)) {
      throw new TomoshiError(
        "Invalid or blocked URL. Only HTTP(S) URLs to public hosts are allowed.",
        400,
        "",
      );
    }
    return this.request<ScrapeResult>(
      "POST",
      "/v1/scrape",
      { url, include_links: true },
      TOMOSHI_TIMEOUT.links,
    );
  }

  /**
   * Browser-bridge pairing state: port, paired browsers, allowed origins.
   * GET /v1/bridge — pass includeCode to get the 6-digit pairing code.
   */
  async bridgeStatus(includeCode = false): Promise<BridgeStatus> {
    return this.request<BridgeStatus>(
      "GET",
      `/v1/bridge${includeCode ? "?code=1" : ""}`,
      undefined,
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /**
   * Add hosts to the recipe-free bridge allowlist.
   * POST /v1/bridge/allow
   */
  async bridgeAllow(hosts: string[]): Promise<BridgeMutationResult> {
    return this.request<BridgeMutationResult>(
      "POST",
      "/v1/bridge/allow",
      { hosts },
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /**
   * Remove hosts from the bridge allowlist.
   * POST /v1/bridge/deny
   */
  async bridgeDeny(hosts: string[]): Promise<BridgeMutationResult> {
    return this.request<BridgeMutationResult>(
      "POST",
      "/v1/bridge/deny",
      { hosts },
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /**
   * Revoke one paired browser, or every browser when name is empty/"all".
   * POST /v1/bridge/unpair
   */
  async bridgeUnpair(name?: string): Promise<BridgeMutationResult> {
    return this.request<BridgeMutationResult>(
      "POST",
      "/v1/bridge/unpair",
      { name: name ?? "" },
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  // ── Browser control ──────────────────────────────────────────────────
  // These call the control lane of the bridge: a live, persistent tab on the
  // same loopback API. Off when the bridge is not connected.

  /** Extension, sessions and limits. GET /v1/control */
  async controlStatus(): Promise<ControlStatus> {
    return this.request<ControlStatus>(
      "GET",
      "/v1/control",
      undefined,
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /** Open a controlled tab and take its first snapshot. POST /v1/control/sessions */
  async controlOpen(
    url: string,
    keepOpen?: boolean,
  ): Promise<{ session: ControlSession; snapshot: ControlSnapshot }> {
    return this.request(
      "POST",
      "/v1/control/sessions",
      { url, keep_open: keepOpen },
      TOMOSHI_TIMEOUT.control,
    );
  }

  /** List live sessions. GET /v1/control/sessions */
  async controlSessions(): Promise<{ sessions: ControlSession[] }> {
    return this.request(
      "GET",
      "/v1/control/sessions",
      undefined,
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /** One session. GET /v1/control/sessions/:id */
  async controlSession(id: string): Promise<{ session: ControlSession }> {
    return this.request(
      "GET",
      `/v1/control/sessions/${encodeURIComponent(id)}`,
      undefined,
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /** Run one named action in the session's tab. POST /v1/control/sessions/:id/act */
  async controlAct(
    id: string,
    action: ControlAction,
  ): Promise<ControlActionResult> {
    return this.request(
      "POST",
      `/v1/control/sessions/${encodeURIComponent(id)}/act`,
      action,
      TOMOSHI_TIMEOUT.control,
    );
  }

  /** Fresh snapshot with refs. GET /v1/control/sessions/:id/snapshot */
  async controlSnapshot(id: string): Promise<{ snapshot: ControlSnapshot }> {
    return this.request(
      "GET",
      `/v1/control/sessions/${encodeURIComponent(id)}/snapshot`,
      undefined,
      TOMOSHI_TIMEOUT.control,
    );
  }

  /** PNG of the session's tab. POST /v1/control/sessions/:id/screenshot */
  async controlScreenshot(id: string, fullPage?: boolean): Promise<ControlScreenshot> {
    return this.request(
      "POST",
      `/v1/control/sessions/${encodeURIComponent(id)}/screenshot`,
      { full_page: fullPage ?? false },
      TOMOSHI_TIMEOUT.control,
    );
  }

  /** Start/stop the network buffer, or read it. POST/GET .../network */
  async controlNetwork(id: string, op: "start" | "stop"): Promise<{ active: boolean }>;
  async controlNetwork(id: string, op: "get"): Promise<ControlNetworkCapture>;
  async controlNetwork(
    id: string,
    op: "start" | "stop" | "get",
  ): Promise<{ active: boolean } | ControlNetworkCapture> {
    const path = `/v1/control/sessions/${encodeURIComponent(id)}/network`;
    if (op === "get") {
      return this.request<ControlNetworkCapture>("GET", path, undefined, TOMOSHI_TIMEOUT.bridge);
    }
    return this.request<{ active: boolean }>("POST", path, { op }, TOMOSHI_TIMEOUT.control);
  }

  /** Start/stop the console buffer, or read it. POST/GET .../console */
  async controlConsole(id: string, op: "start" | "stop"): Promise<{ active: boolean }>;
  async controlConsole(id: string, op: "get"): Promise<ControlConsoleCapture>;
  async controlConsole(
    id: string,
    op: "start" | "stop" | "get",
  ): Promise<{ active: boolean } | ControlConsoleCapture> {
    const path = `/v1/control/sessions/${encodeURIComponent(id)}/console`;
    if (op === "get") {
      return this.request<ControlConsoleCapture>("GET", path, undefined, TOMOSHI_TIMEOUT.bridge);
    }
    return this.request<{ active: boolean }>("POST", path, { op }, TOMOSHI_TIMEOUT.control);
  }

  /** Close the session, or release the tab back to the user. DELETE /v1/control/sessions/:id */
  async controlClose(id: string, release?: boolean): Promise<void> {
    await this.request<void>(
      "DELETE",
      `/v1/control/sessions/${encodeURIComponent(id)}`,
      { release: release ?? false },
      TOMOSHI_TIMEOUT.bridge,
    );
  }

  /**
   * Ask the human in the tab and block until they answer.
   * POST /v1/control/sessions/:id/handoff
   *
   * No client-side timeout: the server owns the wait (CONTROL_HANDOFF_TIMEOUT
   * or timeout_ms), and aborting early would leave the card up with nobody
   * listening. A timeout comes back as a 408 from the server.
   */
  async controlHandoff(
    id: string,
    message: string,
    timeoutMs?: number,
  ): Promise<ControlHandoffResult> {
    return this.request(
      "POST",
      `/v1/control/sessions/${encodeURIComponent(id)}/handoff`,
      { message, ...(timeoutMs === undefined ? {} : { timeout_ms: timeoutMs }) },
    );
  }

  /**
   * Create a change-tracking monitor (requires Redis).
   * POST /v1/monitor
   */
  async createMonitor(params: MonitorParams): Promise<MonitorResponse> {
    if (!validateUrl(params.url)) {
      throw new TomoshiError(
        "Invalid or blocked URL. Only HTTP(S) URLs to public hosts are allowed.",
        400,
        "",
      );
    }
    return this.request<MonitorResponse>(
      "POST",
      "/v1/monitor",
      params,
      TOMOSHI_TIMEOUT.monitor,
    );
  }

  /**
   * Get monitor status (config + last hash + next check).
   * GET /v1/monitor/:id
   */
  async getMonitor(id: string): Promise<MonitorStatusResponse> {
    return this.request<MonitorStatusResponse>(
      "GET",
      `/v1/monitor/${encodeURIComponent(id)}`,
      undefined,
      TOMOSHI_TIMEOUT.monitorStatus,
    );
  }

  /**
   * Stop monitoring and remove the monitor record.
   * DELETE /v1/monitor/:id
   */
  async deleteMonitor(id: string): Promise<void> {
    await this.request<void>(
      "DELETE",
      `/v1/monitor/${encodeURIComponent(id)}`,
      undefined,
      TOMOSHI_TIMEOUT.monitorDelete,
    );
  }
}

// ---------------------------------------------------------------------------
// Custom Error
// ---------------------------------------------------------------------------

export class TomoshiError extends Error {
  constructor(
    message: string,
    public readonly statusCode: number,
    public readonly body: string,
  ) {
    super(message);
    this.name = "TomoshiError";
  }
}
