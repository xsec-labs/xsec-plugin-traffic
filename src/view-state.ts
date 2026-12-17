import { defaultFilterSettings, parseFilterSettings, sameFilterSettings } from "./filter";
import type { FilterSettings, MessagePaneMode, PassiveRule, PluginHost, ReplayAttempt } from "./types";
import { MAX_REPLAY_PORT, MIN_REPLAY_PORT, replayScheme } from "./replay/target";

export const VIEW_STATE_VERSION = 1;
const MIN_LIST_HEIGHT = 160;
const MIN_PANE_PERCENT = 25;
const MAX_PANE_PERCENT = 75;
const DEFAULT_PANE_PERCENT = 50;
const PANE_MODES = new Set<MessagePaneMode>(["raw", "headers", "body", "pretty"]);
const RULE_SEVERITIES = new Set<PassiveRule["severity"]>(["info", "low", "medium", "high", "critical"]);

export type TrafficViewState = {
  version: 1;
  kind: "traffic";
  filter: FilterSettings;
  touched: boolean;
  cursor?: string;
  prevCursors: Array<string | undefined>;
  page: number;
  selectedFlowId: string | null;
  splitHeight: number;
  paneTabs: { request: MessagePaneMode; response: MessagePaneMode };
  scrollTop: number;
};

export type ReplayViewState = {
  version: 1;
  kind: "replay";
  flowId: string;
  selectedAttemptId: string | null;
  rawDraft?: string;
  draftsByAttemptId: Record<string, string>;
  scheme: "http" | "https";
  targetHost: string;
  portText: string;
  connOpen: boolean;
  requestSize: number;
};

export type SettingsViewState = {
  version: 1;
  kind: "settings";
  defaultFilterDraft?: FilterSettings;
  ruleDraft?: PassiveRule;
};

export type StateSerializer = () => unknown;
export type RegisterSerializer = (serializer: StateSerializer | undefined) => void;

/** Read persisted ephemeral state from the Desktop host when supported. */
export function readHostState(host: PluginHost): unknown {
  return typeof host.getState === "function" ? host.getState() : undefined;
}

/** Publish ephemeral state to the Desktop host when supported. */
export function writeHostState(host: PluginHost, value: unknown, dirty: boolean): void {
  if (typeof host.setState === "function") host.setState(value, { dirty });
}

function asRecord(value: unknown): Record<string, unknown> | null {
  return value && typeof value === "object" && !Array.isArray(value)
    ? value as Record<string, unknown>
    : null;
}

function parsePaneMode(value: unknown): MessagePaneMode {
  return typeof value === "string" && PANE_MODES.has(value as MessagePaneMode)
    ? value as MessagePaneMode
    : "raw";
}

function safeFilter(value: unknown): FilterSettings | undefined {
  if (!value) return undefined;
  try { return parseFilterSettings(value); }
  catch { return undefined; }
}

function parsePrevCursors(value: unknown): Array<string | undefined> {
  if (!Array.isArray(value)) return [];
  return value.map((item) => (typeof item === "string" && item ? item : undefined));
}

/** Validate and return a restored traffic-workbench snapshot, or undefined. */
export function readTrafficViewState(host: PluginHost): TrafficViewState | undefined {
  const raw = asRecord(readHostState(host));
  if (!raw || raw.kind !== "traffic") return undefined;
  const filter = safeFilter(raw.filter) ?? defaultFilterSettings();
  const prevCursors = parsePrevCursors(raw.prevCursors);
  const page = typeof raw.page === "number" && Number.isInteger(raw.page) && raw.page >= 1
    ? raw.page
    : prevCursors.length + 1;
  const splitHeight = typeof raw.splitHeight === "number" && Number.isFinite(raw.splitHeight)
    ? Math.max(MIN_LIST_HEIGHT, Math.round(raw.splitHeight))
    : 220;
  const tabs = asRecord(raw.paneTabs);
  const scrollTop = typeof raw.scrollTop === "number" && Number.isFinite(raw.scrollTop) && raw.scrollTop > 0
    ? Math.round(raw.scrollTop)
    : 0;
  return {
    version: VIEW_STATE_VERSION,
    kind: "traffic",
    filter,
    touched: Boolean(raw.touched),
    cursor: typeof raw.cursor === "string" && raw.cursor ? raw.cursor : undefined,
    prevCursors,
    page,
    selectedFlowId: typeof raw.selectedFlowId === "string" && raw.selectedFlowId ? raw.selectedFlowId : null,
    splitHeight,
    paneTabs: { request: parsePaneMode(tabs?.request), response: parsePaneMode(tabs?.response) },
    scrollTop,
  };
}

function parseDraftMap(value: unknown): Record<string, string> {
  const record = asRecord(value);
  if (!record) return {};
  const entries: Record<string, string> = {};
  for (const [key, item] of Object.entries(record)) {
    if (key && typeof item === "string") entries[key] = item;
  }
  return entries;
}

/** Validate and return a restored traffic-replay snapshot matching flowId. */
export function readReplayViewState(host: PluginHost, flowId: string): ReplayViewState | undefined {
  const raw = asRecord(readHostState(host));
  if (!raw || raw.kind !== "replay" || raw.flowId !== flowId) return undefined;
  const size = typeof raw.requestSize === "number" && Number.isFinite(raw.requestSize)
    ? Math.min(MAX_PANE_PERCENT, Math.max(MIN_PANE_PERCENT, raw.requestSize))
    : DEFAULT_PANE_PERCENT;
  return {
    version: VIEW_STATE_VERSION,
    kind: "replay",
    flowId,
    selectedAttemptId: typeof raw.selectedAttemptId === "string" && raw.selectedAttemptId ? raw.selectedAttemptId : null,
    rawDraft: typeof raw.rawDraft === "string" ? raw.rawDraft : undefined,
    draftsByAttemptId: parseDraftMap(raw.draftsByAttemptId),
    scheme: replayScheme(typeof raw.scheme === "string" ? raw.scheme : "https"),
    targetHost: typeof raw.targetHost === "string" ? raw.targetHost : "",
    portText: typeof raw.portText === "string" ? raw.portText : "",
    connOpen: Boolean(raw.connOpen),
    requestSize: size,
  };
}

/** Parse a persisted replay port string with fallback to a valid baseline port. */
export function parseRestoredPort(portText: string, fallback: number): number {
  const parsed = Number(portText.trim());
  if (Number.isInteger(parsed) && parsed >= MIN_REPLAY_PORT && parsed <= MAX_REPLAY_PORT) return parsed;
  return fallback;
}

/** Collect only edited replay drafts relative to recorded attempts and source baseline. */
export function collectDirtyReplayDrafts(options: {
  drafts: Map<string, string>;
  attempts: ReplayAttempt[];
  sourceRaw: string;
}): Record<string, string> {
  const baselineById = new Map<string, string>([
    ["draft", options.sourceRaw],
    ...options.attempts.map((item) => [item.id, item.request_raw] as const),
  ]);
  const dirty: Record<string, string> = {};
  for (const [id, text] of options.drafts.entries()) {
    const baseline = baselineById.get(id);
    if (baseline !== undefined && text !== baseline) dirty[id] = text;
  }
  return dirty;
}

/** Compute whether a replay page has unsent edits relative to its baseline attempt or source. */
export function isReplayDirty(options: {
  dirtyDrafts: Record<string, string>;
  selectedAttempt: ReplayAttempt | undefined;
  sourceBaseline: { raw: string; scheme: "http" | "https"; host: string; port: number };
  current: { rawRequest: string; scheme: "http" | "https"; targetHost: string; targetPort: number };
}): boolean {
  if (Object.keys(options.dirtyDrafts).length > 0) return true;
  const baseRaw = options.selectedAttempt?.request_raw ?? options.sourceBaseline.raw;
  const baseScheme = options.selectedAttempt ? replayScheme(options.selectedAttempt.scheme) : options.sourceBaseline.scheme;
  const baseHost = options.selectedAttempt?.target_host ?? options.sourceBaseline.host;
  const basePort = options.selectedAttempt?.target_port ?? options.sourceBaseline.port;
  return options.current.rawRequest !== baseRaw
    || options.current.scheme !== baseScheme
    || options.current.targetHost !== baseHost
    || options.current.targetPort !== basePort;
}

function parseRuleDraft(value: unknown): PassiveRule | undefined {
  const raw = asRecord(value);
  if (!raw) return undefined;
  const ruleId = typeof raw.rule_id === "string" ? raw.rule_id : "";
  const pattern = typeof raw.pattern === "string" ? raw.pattern : "";
  const severity = typeof raw.severity === "string" && RULE_SEVERITIES.has(raw.severity as PassiveRule["severity"])
    ? raw.severity as PassiveRule["severity"]
    : "medium";
  const enabled = typeof raw.enabled === "boolean" ? raw.enabled : true;
  if (!ruleId && !pattern && severity === "medium" && enabled) return undefined;
  return { rule_id: ruleId, severity, pattern, enabled };
}

/** Validate and return a restored traffic-settings draft snapshot, or undefined. */
export function readSettingsViewState(host: PluginHost): SettingsViewState | undefined {
  const raw = asRecord(readHostState(host));
  if (!raw || raw.kind !== "settings") return undefined;
  const defaultFilterDraft = safeFilter(raw.defaultFilterDraft);
  const ruleDraft = parseRuleDraft(raw.ruleDraft);
  if (!defaultFilterDraft && !ruleDraft) return undefined;
  return { version: VIEW_STATE_VERSION, kind: "settings", defaultFilterDraft, ruleDraft };
}

/** Return filter draft only when modified relative to persisted server defaults. */
export function dirtyFilterDraft(current: FilterSettings | undefined, saved: FilterSettings | undefined): FilterSettings | undefined {
  if (!current || !saved) return undefined;
  return sameFilterSettings(current, saved) ? undefined : current;
}
