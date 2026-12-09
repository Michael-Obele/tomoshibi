import { describe, expect, test } from "bun:test";
import { TomoshiJsonSchemaAdapter } from "../adapter.js";
import { ControlSchema, createControlHandler } from "./control.js";
import type { TomoshiClient } from "../client.js";

const adapter = new TomoshiJsonSchemaAdapter();

type Result = {
  content: { type: string; text?: string; data?: string; mimeType?: string }[];
  isError?: boolean;
};

const SNAPSHOT = {
  url: "https://example.com/login",
  title: "Example login",
  outline: "# Example login\n- textbox \"Email\" @1a1\n- button \"Sign in\" @1a2",
  refs: [
    { ref: "@1a1", role: "textbox", name: "Email", tag: "input", visible: true },
    { ref: "@1a2", role: "button", name: "Sign in", tag: "button", visible: true },
  ],
  ref_count: 2,
  truncated: false,
};

/** Stub client that records calls so tests can assert what crossed the seam. */
function stubClient() {
  const calls: { method: string; params: unknown }[] = [];
  const client = {
    async controlStatus() {
      calls.push({ method: "controlStatus", params: null });
      return {
        enabled: true,
        extension_connected: true,
        sessions: [
          {
            id: "ctl_1",
            tab_id: 7,
            url: "https://example.com",
            title: "Example",
            origin: "https://example.com",
            state: "idle",
          },
        ],
        limits: { max_sessions: 8 },
      };
    },
    async controlOpen(url: string, keepOpen?: boolean) {
      calls.push({ method: "controlOpen", params: { url, keepOpen } });
      return {
        session: {
          id: "ctl_1",
          tab_id: 7,
          url,
          title: "Example login",
          origin: "https://example.com",
          state: "idle",
        },
        snapshot: SNAPSHOT,
      };
    },
    async controlSessions() {
      calls.push({ method: "controlSessions", params: null });
      return { sessions: [] };
    },
    async controlAct(id: string, action: Record<string, unknown>) {
      calls.push({ method: "controlAct", params: { id, action } });
      if (action.action === "text") {
        return { ok: true, action: "text", result: { text: "hello" } };
      }
      if (action.action === "fill" && action.ref === "@missing") {
        return { ok: false, action: "fill", error: "stale ref" };
      }
      if (action.action === "eval") {
        return {
          ok: true,
          action: "eval",
          result: { value: '"Fixture Search"', type: "string", truncated: false },
        };
      }
      return {
        ok: true,
        action: String(action.action),
        result: { url: "https://example.com", title: "Example" },
      };
    },
    async controlSnapshot(id: string) {
      calls.push({ method: "controlSnapshot", params: id });
      return { snapshot: SNAPSHOT };
    },
    async controlClose(id: string, release?: boolean) {
      calls.push({ method: "controlClose", params: { id, release } });
    },
    async controlScreenshot(id: string, fullPage?: boolean) {
      calls.push({ method: "controlScreenshot", params: { id, fullPage } });
      return { screenshot_b64: "iVBORw0KGgo=", format: "png", full_page: !!fullPage };
    },
    async controlNetwork(id: string, op: string) {
      calls.push({ method: "controlNetwork", params: { id, op } });
      if (op === "get") {
        return {
          responses: [
            {
              url: "https://example.com/api?token=[redacted]",
              method: "GET",
              status: 200,
              content_type: "application/json",
              body: '{"ok":true}',
              size_bytes: 11,
            },
          ],
          truncated: false,
        };
      }
      return { active: op === "start" };
    },
    async controlConsole(id: string, op: string) {
      calls.push({ method: "controlConsole", params: { id, op } });
      if (op === "get") {
        return { entries: [{ level: "log", text: "hello console", ts: 7 }] };
      }
      return { active: op === "start" };
    },
    async controlHandoff(id: string, message: string, timeoutMs?: number) {
      calls.push({ method: "controlHandoff", params: { id, message, timeoutMs } });
      if (message === "timeout") throw new Error("Request timed out after 300000ms");
      return { resolved: true, cancelled: message === "cancel" };
    },
  };
  return { client: client as unknown as TomoshiClient, calls };
}

describe("tomoshi_control schema", () => {
  test("emits a flat object schema with action required", async () => {
    const json = (await adapter.toJsonSchema(ControlSchema)) as any;
    expect(json.type).toBe("object");
    expect(json.oneOf).toBeUndefined();
    expect(json.anyOf).toBeUndefined();
    expect(json.required).toEqual(["action"]);
    expect(json.properties.action.enum).toContain("open");
    expect(json.properties.action.enum).toContain("click");
    expect(json.properties.action.enum).toContain("network");
    expect(json.properties.session).toMatchObject({ type: "string" });
    expect(json.properties.px).toMatchObject({ type: "number" });
    expect(json.properties.files).toBeDefined();
  });
});

describe("tomoshi_control handler", () => {
  test("returns a friendly usage error for empty arguments", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({})) as Result;
    expect(res.isError).toBe(true);
    expect(res.content[0].text).toContain("Valid actions");
    expect(calls).toHaveLength(0);
  });

  test("returns a usage error when fill has no text", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "fill",
      session: "ctl_1",
      ref: "@1a1",
    })) as Result;
    expect(res.isError).toBe(true);
    expect(res.content[0].text).toContain("text");
    expect(calls).toHaveLength(0);
  });

  test("refuses a click with no ref or selector before any network call", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "click",
      session: "ctl_1",
    })) as Result;
    expect(res.isError).toBe(true);
    expect(res.content[0].text).toContain("ref");
    expect(calls).toHaveLength(0);
  });

  test("open renders the first snapshot and reports the session", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "open",
      url: "https://example.com/login",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(res.content[0].text).toContain("ctl_1");
    expect(res.content[0].text).toContain("Sign in");
    expect(res.content[0].text).toContain("untrusted");
    expect(calls[0].method).toBe("controlOpen");
  });

  test("maps a fill to the control action payload", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "fill",
      session: "ctl_1",
      ref: "@1a1",
      text: "me@example.com",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(calls[0]).toEqual({
      method: "controlAct",
      params: {
        id: "ctl_1",
        action: { action: "fill", ref: "@1a1", text: "me@example.com" },
      },
    });
  });

  test("returns the page text for a text action", async () => {
    const { client } = stubClient();
    const res = (await createControlHandler(client)({
      action: "text",
      session: "ctl_1",
    })) as Result;
    expect(res.content[0].text).toBe("hello");
  });

  test("eval sends the expression as text and prints the value", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "eval",
      session: "ctl_1",
      text: "document.title",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(res.content[0].text).toContain("Fixture Search");
    expect(calls[0]).toEqual({
      method: "controlAct",
      params: { id: "ctl_1", action: { action: "eval", text: "document.title" } },
    });
  });

  test("surfaces a refused action as an error with advice", async () => {
    const { client } = stubClient();
    const res = (await createControlHandler(client)({
      action: "fill",
      session: "ctl_1",
      ref: "@missing",
      text: "x",
    })) as Result;
    expect(res.isError).toBe(true);
    expect(res.content[0].text).toContain("stale ref");
    expect(res.content[0].text).toContain("snapshot");
  });

  test("screenshot returns a text summary plus the PNG as image content", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "screenshot",
      session: "ctl_1",
      full_page: "true",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(res.content[0].text).toContain("full page");
    expect(res.content[1]).toMatchObject({ type: "image", mimeType: "image/png" });
    expect(calls[0]).toEqual({
      method: "controlScreenshot",
      params: { id: "ctl_1", fullPage: true },
    });
  });

  test("network start/stop and get map to the three client ops", async () => {
    const { client, calls } = stubClient();
    const started = (await createControlHandler(client)({
      action: "network",
      session: "ctl_1",
      op: "start",
    })) as Result;
    expect(started.content[0].text).toContain("started");
    const read = (await createControlHandler(client)({
      action: "network",
      session: "ctl_1",
      op: "get",
    })) as Result;
    expect(read.content[0].text).toContain('{"ok":true}');
    expect(calls.map((c) => c.params)).toEqual([
      { id: "ctl_1", op: "start" },
      { id: "ctl_1", op: "get" },
    ]);
  });

  test("console get renders the captured entries", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "console",
      session: "ctl_1",
      op: "get",
    })) as Result;
    expect(res.content[0].text).toContain("hello console");
    expect(calls[0]).toEqual({ method: "controlConsole", params: { id: "ctl_1", op: "get" } });
  });

  test("network needs an op before any network call", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "network",
      session: "ctl_1",
    })) as Result;
    expect(res.isError).toBe(true);
    expect(res.content[0].text).toContain("op");
    expect(calls).toHaveLength(0);
  });

  test("upload needs files and a target", async () => {
    const { client, calls } = stubClient();
    const noFiles = (await createControlHandler(client)({
      action: "upload",
      session: "ctl_1",
      selector: "#file",
    })) as Result;
    expect(noFiles.isError).toBe(true);
    expect(calls).toHaveLength(0);

    const ok = (await createControlHandler(client)({
      action: "upload",
      session: "ctl_1",
      selector: "#file",
      files: '["/tmp/a.txt"]',
    })) as Result;
    expect(ok.isError).toBeUndefined();
    expect(calls[0].method).toBe("controlAct");
    expect((calls[0].params as any).action.files).toEqual(["/tmp/a.txt"]);
  });

  test("dialog maps accept=false and the prompt text", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "dialog",
      session: "ctl_1",
      accept: "false",
      text: "answer",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(calls[0]).toEqual({
      method: "controlAct",
      params: {
        id: "ctl_1",
        action: { action: "dialog", accept: false, text: "answer" },
      },
    });
  });

  test("close passes release through", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "close",
      session: "ctl_1",
      release: "true",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(calls[0]).toEqual({
      method: "controlClose",
      params: { id: "ctl_1", release: true },
    });
  });

  test("handoff blocks through the client and reports that the human finished", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "handoff",
      session: "ctl_1",
      message: "please sign in",
      timeout_ms: "60000",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(res.content[0].text).toContain("The human finished, continue");
    expect(calls[0]).toEqual({
      method: "controlHandoff",
      params: { id: "ctl_1", message: "please sign in", timeoutMs: 60000 },
    });
  });

  test("handoff reports when the human took the tab back", async () => {
    const { client } = stubClient();
    const res = (await createControlHandler(client)({
      action: "handoff",
      session: "ctl_1",
      message: "cancel",
    })) as Result;
    expect(res.isError).toBeUndefined();
    expect(res.content[0].text).toContain("took the tab back");
  });

  test("handoff surfaces a timeout as an error", async () => {
    const { client } = stubClient();
    const res = (await createControlHandler(client)({
      action: "handoff",
      session: "ctl_1",
      message: "timeout",
    })) as Result;
    expect(res.isError).toBe(true);
    expect(res.content[0].text).toContain("timed out");
  });

  test("handoff needs a message before any network call", async () => {
    const { client, calls } = stubClient();
    const res = (await createControlHandler(client)({
      action: "handoff",
      session: "ctl_1",
    })) as Result;
    expect(res.isError).toBe(true);
    expect(calls).toHaveLength(0);
  });
});
