import { useCallback, useEffect, useMemo, useRef } from "preact/hooks";
import type { FilterSettings, PassiveRule, PluginHost } from "../types";
import {
  readSettingsViewState,
  VIEW_STATE_VERSION,
  writeHostState,
  type RegisterSerializer,
  type SettingsViewState,
} from "../view-state";
import { CaSection } from "./ca-section";
import { DefaultFilterSection } from "./filter-section";
import { RulesSection } from "./rules-section";

/** Render the settings page component. */
export function SettingsPage({ host, registerSerializer }: {
  host: PluginHost;
  registerSerializer?: RegisterSerializer;
}) {
  const initial = useMemo(() => readSettingsViewState(host), [host]);
  const filterDraftRef = useRef<FilterSettings | undefined>(initial?.defaultFilterDraft);
  const ruleDraftRef = useRef<PassiveRule | undefined>(initial?.ruleDraft);
  const serialize = useCallback((): SettingsViewState | undefined => {
    if (!filterDraftRef.current && !ruleDraftRef.current) return undefined;
    return {
      version: VIEW_STATE_VERSION,
      kind: "settings",
      ...(filterDraftRef.current ? { defaultFilterDraft: filterDraftRef.current } : {}),
      ...(ruleDraftRef.current ? { ruleDraft: ruleDraftRef.current } : {}),
    };
  }, []);
  const publish = useCallback(() => {
    const snapshot = serialize();
    writeHostState(host, snapshot, Boolean(snapshot));
  }, [host, serialize]);
  const onFilterDraft = useCallback((draft: FilterSettings | undefined) => {
    filterDraftRef.current = draft;
    publish();
  }, [publish]);
  const onRuleDraft = useCallback((draft: PassiveRule | undefined) => {
    ruleDraftRef.current = draft;
    publish();
  }, [publish]);
  useEffect(() => {
    registerSerializer?.(serialize);
    return () => registerSerializer?.(undefined);
  }, [registerSerializer, serialize]);
  return <main className="traffic-settings"><div className="settings-shell"><header className="settings-title"><h1>抓包流量</h1><p>配置工作台默认过滤、MITM CA 和被动检测规则。</p></header><DefaultFilterSection host={host} initialDraft={initial?.defaultFilterDraft} onDraftChange={onFilterDraft} /><CaSection host={host} /><RulesSection host={host} initialDraft={initial?.ruleDraft} onDraftChange={onRuleDraft} /></div></main>;
}
