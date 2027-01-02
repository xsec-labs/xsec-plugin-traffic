import { test } from "node:test";
import assert from "node:assert/strict";
import type { PassiveRule, ReplayAttempt, TrafficSummary } from "../src/types";
import { openTrafficChrome } from "./chrome-harness";

const WAIT_STEP_MS = 40;
const WAIT_TIMEOUT_MS = 6000;
const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms));

async function waitFor<T>(check: () => Promise<T | null | false | undefined>, label: string): Promise<T> {
  const deadline = Date.now() + WAIT_TIMEOUT_MS;
  while (Date.now() <= deadline) {
    const value = await check();
    if (value) return value;
    await sleep(WAIT_STEP_MS);
  }
  throw new Error(`Timed out waiting for ${label}`);
}

const DOMAIN_FILTER = {
  onlyInScope: false,
  hideWithoutResponse: false,
  onlyParameterized: false,
  mimeCategories: ["html", "script", "xml", "otherText", "unknown"],
  statusClasses: ["informational", "success", "redirection", "clientError", "serverError"],
  sources: ["proxy", "replay"],
  search: null,
  extensions: { showOnlyEnabled: false, showOnly: ["asp", "aspx", "jsp", "php"], hideEnabled: false, hide: ["gif", "jpg"] },
};

const FLOWS: Record<string, TrafficSummary> = {
  "f-1": {
    flow_id: "f-1", timestamp: 1700000001, scheme: "https", host: "alpha.example", port: 443,
    method: "GET", url: "https://alpha.example/a", path: "/a", request_body_size: 0, status: 200,
    response_body_size: 16, content_type: "application/json", mime_category: "otherText",
    in_scope: true, capture_source: "proxy", truncated: false,
  },
  "f-2": {
    flow_id: "f-2", timestamp: 1700000002, scheme: "https", host: "beta.example", port: 443,
    method: "POST", url: "https://beta.example/login", path: "/login", request_body_size: 20, status: 201,
    response_body_size: 24, content_type: "application/json", mime_category: "otherText",
    in_scope: true, capture_source: "proxy", truncated: false,
  },
};

const PAYLOADS: Record<string, unknown> = {
  "f-1": {
    request: { line: "GET /a HTTP/1.1", headers: [["Host", "alpha.example"]], body: "" },
    response: { line: "HTTP/1.1 200 OK", headers: [["Content-Type", "application/json"]], body: '{"ok":true}' },
  },
  "f-2": {
    request: { line: "POST /login HTTP/1.1", headers: [["Host", "beta.example"]], body: '{"u":"a"}' },
    response: { line: "HTTP/1.1 201 Created", headers: [["Content-Type", "application/json"]], body: '{"id":2}' },
  },
};

const ATTEMPTS: ReplayAttempt[] = [
  {
    id: "att-1", source_flow_id: "f-2", scheme: "https", target_host: "beta.example", target_port: 443,
    host_header: "beta.example", sni: "beta.example", status: "completed", response_status: 200,
    duration_ms: 12, created_at: 1700000010, request_raw: "POST /login HTTP/1.1\r\nHost: beta.example\r\n\r\n{\"u\":\"1\"}",
  },
  {
    id: "att-2", source_flow_id: "f-2", scheme: "https", target_host: "beta.example", target_port: 443,
    host_header: "beta.example", sni: "beta.example", status: "completed", response_status: 200,
    duration_ms: 15, created_at: 1700000020, request_raw: "POST /login HTTP/1.1\r\nHost: beta.example\r\n\r\n{\"u\":\"2\"}",
  },
];

function createRpcBackend(options: { hasSavedFilter?: boolean } = {}) {
  let savedFilter: unknown = options.hasSavedFilter === false ? undefined : DOMAIN_FILTER;
  let savedRules: PassiveRule[] = [];
  let payloadRev = 0;
  const handleRpc = async (method: string, rawParams: unknown) => {
    const params = (rawParams ?? {}) as Record<string, unknown>;
    if (method === "host.config.get") {
      return savedFilter === undefined
        ? { key: String(params.key), found: false }
        : { key: String(params.key), found: true, value: { filter: savedFilter } };
    }
    if (method === "host.config.set") {
      const value = (params.value ?? {}) as Record<string, unknown>;
      savedFilter = value.filter;
      return { ok: true };
    }
    if (method === "host.net.proxy.ca.status") return { ca_exists: true, trust_imported: true };
    if (method === "host.net.proxy.passive.list") return savedRules;
    if (method === "host.net.proxy.passive.update" && params.action === "upsert") {
      savedRules = [{
        rule_id: String(params.ruleId),
        severity: params.severity as PassiveRule["severity"],
        pattern: String(params.pattern),
        enabled: Boolean(params.enabled),
      }];
      return { ok: true };
    }
    if (method === "host.net.proxy.traffic.list") {
      const filter = (params.filter ?? {}) as Record<string, unknown>;
      if (filter.replayOf) return { items: ATTEMPTS };
      if (filter.cursor === "page-2") return { items: [FLOWS["f-2"]], next_cursor: null };
      return { items: [FLOWS["f-1"]], next_cursor: "page-2" };
    }
    if (method === "host.net.proxy.traffic.get") return FLOWS[String(params.flowId)];
    if (method === "host.net.proxy.traffic.body") {
      const flowId = String(params.flowId);
      payloadRev += 1;
      return {
        result: { status: "streamed", flowId },
        __streamPackets: [{
          stream: "xsec.traffic.payload",
          packet: { version: 1, revision: payloadRev, index: 0, count: 1, flowId, payload: JSON.stringify({ payload: PAYLOADS[flowId] }) },
        }],
      };
    }
    throw new Error(`Unexpected RPC: ${method}`);
  };
  return { handleRpc };
}

const TRAFFIC_CTX = {
  kind: "workspace-tool", visible: true, surface: { bindingRevision: "rev-1" },
  tool: { id: "traffic", kind: "traffic", title: "抓包流量" },
  workspace: { mode: "interactive", dock: "bottom" },
};
const REPLAY_CTX = {
  kind: "workspace-tool", visible: true, surface: { bindingRevision: "rev-1" },
  tool: { id: "replay-1", kind: "traffic-replay", title: "重放", entityId: "f-2" },
  workspace: { mode: "interactive", dock: "side" },
};
const SETTINGS_CTX = { kind: "settings-page", settings: { id: "traffic", page: "traffic" } };

const HOST_CTX = {
  kind: "workspace-tool", visible: true, surface: { bindingRevision: "rev-1" },
  tool: { id: "host-1", kind: "traffic-host", title: "抓包流量", entityId: "alpha.example" },
  workspace: { mode: "interactive", dock: "side" },
};

type ListFilter = { host?: string; mimeCategories: string[]; search: { term: string } | null };

test("real Chrome: the per-host view shows every type and keeps the host on each list request", async () => {
  const { handleRpc } = createRpcBackend();
  const filters: ListFilter[] = [];
  const chrome = await openTrafficChrome((method, params) => {
    if (method === "host.net.proxy.traffic.list") filters.push((params as { filter: ListFilter }).filter);
    return handleRpc(method, params);
  });
  try {
    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(HOST_CTX)})`);
    await waitFor(() => chrome.evalPage<boolean>(`document.querySelector(".traffic-host")?.textContent === "alpha.example" && document.querySelectorAll("tbody tr").length === 1`), "host view");
    assert.equal(filters[0].host, "alpha.example");
    // The saved default filter hides images and styles; this view must not.
    assert.equal(filters[0].mimeCategories.length, 8);
    await chrome.evalPage(`(() => {
      const input = document.querySelector(".traffic-search input");
      input.value = "login";
      input.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    await waitFor(async () => filters.some((filter) => filter.search?.term === "login"), "search request");
    assert.deepEqual([...new Set(filters.map((filter) => filter.host))], ["alpha.example"]);
  } finally {
    await chrome.close();
  }
});

test("real Chrome: traffic workbench restores page cursor, selection and pane tabs across recycle", async () => {
  const { handleRpc } = createRpcBackend();
  const chrome = await openTrafficChrome(handleRpc);
  try {
    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(TRAFFIC_CTX)})`);
    await waitFor(() => chrome.evalPage<boolean>(`document.body.textContent.includes("alpha.example")`), "page 1");
    await chrome.evalPage(`document.querySelector('button[aria-label="下一页流量"]').click()`);
    await waitFor(() => chrome.evalPage<boolean>(`document.body.textContent.includes("beta.example") && document.querySelectorAll(".traffic-message-pane").length === 2`), "page 2 detail");
    await chrome.evalPage(`(() => {
      const panes = [...document.querySelectorAll(".traffic-message-pane")];
      [...panes[0].querySelectorAll(".message-modes button")].find((b) => b.textContent === "Headers").click();
      [...panes[1].querySelectorAll(".message-modes button")].find((b) => b.textContent === "Pretty").click();
    })()`);
    await waitFor(() => chrome.evalPage<boolean>(`globalThis.__trafficTest.serialize()?.paneTabs?.response === "pretty"`), "pane modes updated");
    const snapshot = await chrome.evalPage<Record<string, unknown>>(`globalThis.__trafficTest.serialize()`);
    assert.equal(snapshot.page, 2);
    assert.equal(snapshot.cursor, "page-2");
    assert.equal(snapshot.selectedFlowId, "f-2");
    assert.deepEqual(snapshot.paneTabs, { request: "headers", response: "pretty" });

    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(TRAFFIC_CTX)}, ${JSON.stringify(snapshot)})`);
    await waitFor(() => chrome.evalPage<boolean>(`document.body.textContent.includes("第 2 页") && document.querySelectorAll(".traffic-message-pane").length === 2`), "restored page 2");
    const activeModes = await chrome.evalPage<string[]>(`[...document.querySelectorAll(".traffic-message-pane .message-modes button.is-active")].map((b) => b.textContent)`);
    assert.deepEqual(activeModes, ["Headers", "Pretty"]);
  } finally {
    await chrome.close();
  }
});

test("real Chrome: traffic-replay restores incremental dirty drafts, target edits, and shows overflow notice", async () => {
  const { handleRpc } = createRpcBackend();
  const chrome = await openTrafficChrome(handleRpc);
  try {
    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(REPLAY_CTX)})`);
    await waitFor(() => chrome.evalPage<boolean>(`Boolean(document.querySelector("textarea"))`), "replay editor");
    await chrome.evalPage(`(() => {
      const area = document.querySelector("textarea");
      area.value = "POST /edited HTTP/1.1\\r\\nHost: custom.example\\r\\n\\r\\nhello";
      area.dispatchEvent(new Event("input", { bubbles: true }));
      [...document.querySelectorAll("button")].find((b) => b.textContent.includes("连接设置")).click();
    })()`);
    await waitFor(() => chrome.evalPage<boolean>(`Boolean(document.querySelector(".replay-targets input"))`), "connection targets");
    await chrome.evalPage(`(() => {
      const hostInput = document.querySelector(".replay-targets input");
      hostInput.value = "custom.example";
      hostInput.dispatchEvent(new Event("input", { bubbles: true }));
      window.dispatchEvent(new CustomEvent("xsec-plugin-state-error", { detail: { error: "quota exceeded" } }));
    })()`);
    const overflowVisible = await waitFor(() => chrome.evalPage<boolean>(`document.body.textContent.includes("超出临时保存上限")`), "overflow notice");
    assert.equal(overflowVisible, true);

    const snapshot = await chrome.evalPage<Record<string, unknown>>(`globalThis.__trafficTest.serialize()`);
    const update = await chrome.evalPage<{ dirty: boolean }>(`globalThis.__trafficTest.lastStateUpdate()`);
    assert.equal(update.dirty, true);
    assert.deepEqual(Object.keys(snapshot.draftsByAttemptId as Record<string, string>), ["att-2"]);
    assert.equal(snapshot.targetHost, "custom.example");
    assert.equal(snapshot.connOpen, true);

    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(REPLAY_CTX)}, ${JSON.stringify(snapshot)})`);
    await waitFor(() => chrome.evalPage<boolean>(`document.querySelector("textarea")?.value.includes("/edited")`), "restored raw draft");
    const restoredHost = await chrome.evalPage<string>(`document.querySelector(".replay-targets input")?.value`);
    assert.equal(restoredHost, "custom.example");
  } finally {
    await chrome.close();
  }
});

test("real Chrome: traffic settings restores unsaved rule drafts and clears on save", async () => {
  const { handleRpc } = createRpcBackend();
  const chrome = await openTrafficChrome(handleRpc);
  try {
    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(SETTINGS_CTX)})`);
    await waitFor(() => chrome.evalPage<boolean>(`Boolean(document.querySelector(".rule-table"))`), "settings loaded");
    await chrome.evalPage(`(() => {
      const input = document.querySelectorAll(".rule-form input")[0];
      input.value = "jwt-leak";
      input.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    await waitFor(() => chrome.evalPage<boolean>(`globalThis.__trafficTest.serialize()?.ruleDraft?.rule_id === "jwt-leak"`), "rule_id serialized");
    await chrome.evalPage(`(() => {
      const input = document.querySelectorAll(".rule-form input")[1];
      input.value = "eyJ[A-Za-z0-9_-]+";
      input.dispatchEvent(new Event("input", { bubbles: true }));
    })()`);
    await waitFor(() => chrome.evalPage<boolean>(`globalThis.__trafficTest.serialize()?.ruleDraft?.pattern === "eyJ[A-Za-z0-9_-]+"`), "pattern serialized");
    const snapshot = await chrome.evalPage<Record<string, unknown>>(`globalThis.__trafficTest.serialize()`);

    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(SETTINGS_CTX)}, ${JSON.stringify(snapshot)})`);
    await waitFor(() => chrome.evalPage<boolean>(`document.querySelectorAll(".rule-form input")[0]?.value === "jwt-leak" && Boolean(document.querySelector(".rule-table"))`), "restored rule draft");
    await chrome.evalPage(`document.querySelector(".rule-form button").click()`);
    await waitFor(() => chrome.evalPage<boolean>(`globalThis.__trafficTest.serialize() === undefined`), "cleared draft after save");
    const afterSave = await chrome.evalPage<{ dirty: boolean }>(`globalThis.__trafficTest.lastStateUpdate()`);
    assert.equal(afterSave.dirty, false);
  } finally {
    await chrome.close();
  }
});

test("real Chrome: workbench and settings load built-in defaults when host.config.get returns found: false", async () => {
  const { handleRpc } = createRpcBackend({ hasSavedFilter: false });
  const chrome = await openTrafficChrome(handleRpc);
  try {
    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(TRAFFIC_CTX)})`);
    await waitFor(() => chrome.evalPage<boolean>(`document.body.textContent.includes("alpha.example")`), "workbench loads traffic with default filter");
    const workbenchText = await chrome.evalPage<string>(`document.body.textContent`);
    assert.equal(workbenchText.includes("读取默认筛选失败"), false);

    await chrome.evalPage(`globalThis.__trafficTest.mount(${JSON.stringify(SETTINGS_CTX)})`);
    await waitFor(() => chrome.evalPage<boolean>(`Boolean(document.querySelector(".settings-filter-grid"))`), "settings page renders default filter controls");
    const settingsText = await chrome.evalPage<string>(`document.body.textContent`);
    assert.equal(settingsText.includes("读取默认筛选失败"), false);
  } finally {
    await chrome.close();
  }
});
