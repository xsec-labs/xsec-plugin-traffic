import { test } from "node:test";
import assert from "node:assert/strict";
import { defaultFilterSettings } from "../src/filter";
import type { PluginHost, ReplayAttempt } from "../src/types";
import {
  collectDirtyReplayDrafts,
  dirtyFilterDraft,
  isReplayDirty,
  parseRestoredPort,
  readReplayViewState,
  readSettingsViewState,
  readTrafficViewState,
  VIEW_STATE_VERSION,
} from "../src/view-state";

function hostWithState(state: unknown): PluginHost {
  return {
    apiVersion: 2,
    getState: () => state,
    request: async () => ({}),
    onContext: () => ({ dispose() {} }),
    onTheme: () => ({ dispose() {} }),
    onData: () => ({ dispose() {} }),
  };
}

function attempt(id: string, raw: string): ReplayAttempt {
  return {
    id,
    source_flow_id: "flow-1",
    scheme: "https",
    target_host: "api.example.com",
    target_port: 443,
    host_header: "api.example.com",
    sni: "api.example.com",
    status: "completed",
    created_at: 1700000000,
    request_raw: raw,
  };
}

test("collectDirtyReplayDrafts serializes only edited drafts and excludes unmodified history", () => {
  const history = [
    attempt("a-1", "GET /one HTTP/1.1\r\nHost: api.example.com\r\n\r\n"),
    attempt("a-2", "GET /two HTTP/1.1\r\nHost: api.example.com\r\n\r\n"),
  ];
  const drafts = new Map<string, string>([
    ["draft", "GET /src HTTP/1.1\r\nHost: api.example.com\r\n\r\n"],
    ["a-1", "GET /one HTTP/1.1\r\nHost: api.example.com\r\n\r\n"],
    ["a-2", "GET /two-edited HTTP/1.1\r\nHost: api.example.com\r\n\r\n"],
  ]);
  const dirty = collectDirtyReplayDrafts({
    drafts,
    attempts: history,
    sourceRaw: "GET /src HTTP/1.1\r\nHost: api.example.com\r\n\r\n",
  });
  assert.deepEqual(dirty, { "a-2": "GET /two-edited HTTP/1.1\r\nHost: api.example.com\r\n\r\n" });
});

test("isReplayDirty tracks draft edits and connection target changes relative to baseline", () => {
  const baseAttempt = attempt("a-1", "GET /one HTTP/1.1\r\nHost: api.example.com\r\n\r\n");
  const sourceBaseline = { raw: "GET /src HTTP/1.1\r\n\r\n", scheme: "https" as const, host: "api.example.com", port: 443 };
  assert.equal(isReplayDirty({
    dirtyDrafts: {},
    selectedAttempt: baseAttempt,
    sourceBaseline,
    current: { rawRequest: baseAttempt.request_raw, scheme: "https", targetHost: "api.example.com", targetPort: 443 },
  }), false);
  assert.equal(isReplayDirty({
    dirtyDrafts: {},
    selectedAttempt: baseAttempt,
    sourceBaseline,
    current: { rawRequest: baseAttempt.request_raw, scheme: "https", targetHost: "staging.example.com", targetPort: 443 },
  }), true);
});

test("readTrafficViewState validates fields and rejects mismatched or malformed snapshots", () => {
  assert.equal(readTrafficViewState(hostWithState(undefined)), undefined);
  assert.equal(readTrafficViewState(hostWithState({ kind: "replay" })), undefined);
  const restored = readTrafficViewState(hostWithState({
    version: VIEW_STATE_VERSION,
    kind: "traffic",
    filter: { ...defaultFilterSettings(), searchTerm: "login", onlyInScope: false },
    touched: true,
    cursor: "cur-2",
    prevCursors: [undefined],
    page: 2,
    selectedFlowId: "flow-42",
    splitHeight: 280,
    paneTabs: { request: "headers", response: "pretty" },
    scrollTop: 140,
  }));
  assert.ok(restored);
  assert.equal(restored.filter.searchTerm, "login");
  assert.equal(restored.touched, true);
  assert.equal(restored.cursor, "cur-2");
  assert.equal(restored.page, 2);
  assert.equal(restored.selectedFlowId, "flow-42");
  assert.deepEqual(restored.paneTabs, { request: "headers", response: "pretty" });
  assert.equal(restored.scrollTop, 140);
});

test("readReplayViewState requires matching flowId and clamps pane size and ports safely", () => {
  const state = {
    version: VIEW_STATE_VERSION,
    kind: "replay",
    flowId: "flow-1",
    selectedAttemptId: "a-2",
    rawDraft: "POST /x HTTP/1.1",
    draftsByAttemptId: { "a-2": "POST /x HTTP/1.1" },
    scheme: "http",
    targetHost: "127.0.0.1",
    portText: "8080",
    connOpen: true,
    requestSize: 99,
  };
  assert.equal(readReplayViewState(hostWithState(state), "flow-other"), undefined);
  const restored = readReplayViewState(hostWithState(state), "flow-1");
  assert.ok(restored);
  assert.equal(restored.requestSize, 75);
  assert.equal(parseRestoredPort(restored.portText, 443), 8080);
  assert.equal(parseRestoredPort("99999", 443), 443);
});

test("readSettingsViewState and dirtyFilterDraft ignore unmodified defaults", () => {
  const defaults = defaultFilterSettings();
  assert.equal(dirtyFilterDraft(defaults, defaults), undefined);
  const edited = { ...defaults, onlyInScope: !defaults.onlyInScope };
  assert.deepEqual(dirtyFilterDraft(edited, defaults), edited);
  assert.equal(readSettingsViewState(hostWithState({ kind: "settings" })), undefined);
  const restored = readSettingsViewState(hostWithState({
    version: VIEW_STATE_VERSION,
    kind: "settings",
    defaultFilterDraft: edited,
    ruleDraft: { rule_id: "r1", severity: "high", pattern: "token=", enabled: true },
  }));
  assert.ok(restored);
  assert.equal(restored.defaultFilterDraft?.onlyInScope, !defaults.onlyInScope);
  assert.equal(restored.ruleDraft?.rule_id, "r1");
});
