import { useCallback, useRef, useState } from "preact/hooks";
import { defaultFilterSettings } from "../filter";
import { LatestTaskQueue } from "../latest-task-queue";
import type { FilterSettings, MessagePaneMode, TrafficDetail, TrafficSummary } from "../types";
import type { TrafficViewState } from "../view-state";

const DEFAULT_LIST_HEIGHT = 220;

/** Clear the new-traffic marker only when viewing the latest cursor page. */
export function shouldClearNewTraffic(cursor: string | undefined): boolean {
  return cursor === undefined;
}

/** Select the list-owned or action-owned notice shown by the workbench. */
export function workbenchNotice(error: string | null, listError: string | null): string | null {
  return listError ?? error;
}

/** Show the empty state when no errors are present and the traffic list is empty. */
export function showTrafficEmpty(error: string | null, listError: string | null, rowCount: number): boolean {
  return !error && !listError && rowCount === 0;
}

/** Own traffic list, detail, filters, pagination, and refresh state. */
export function useWorkbenchState(initial?: TrafficViewState) {
  const [defaults, setDefaults] = useState<FilterSettings>();
  const [filter, setFilter] = useState<FilterSettings>(() => initial?.filter ?? defaultFilterSettings());
  const [touched, setTouched] = useState<boolean>(initial?.touched ?? false);
  const [rows, setRows] = useState<TrafficSummary[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(initial?.selectedFlowId ?? null);
  const [detail, setDetail] = useState<TrafficDetail | null>(null);
  const [loading, setLoading] = useState(true);
  const [detailLoading, setDetailLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [listError, setListError] = useState<string | null>(null);
  const [detailError, setDetailError] = useState<string | null>(null);
  const [detailRevision, setDetailRevision] = useState(0);
  const [filterOpen, setFilterOpen] = useState(false);
  const [listHeight, setListHeight] = useState(initial?.splitHeight ?? DEFAULT_LIST_HEIGHT);
  const [paneTabs, setPaneTabs] = useState<{ request: MessagePaneMode; response: MessagePaneMode }>(
    () => initial?.paneTabs ?? { request: "raw", response: "raw" },
  );
  const [cursor, setCursor] = useState<string | undefined>(initial?.cursor);
  const [previous, setPrevious] = useState<Array<string | undefined>>(() => initial?.prevCursors ?? []);
  const [nextCursor, setNextCursor] = useState<string | null>(null);
  const [page, setPage] = useState(initial?.page ?? 1);
  const [revision, setRevision] = useState(0);
  const [settingsRevision, setSettingsRevision] = useState(0);
  const [hasNewTraffic, setHasNewTraffic] = useState(false);
  const workbenchRef = useRef<HTMLElement>(null);
  const tableWrapRef = useRef<HTMLDivElement>(null);
  const scrollTopRef = useRef(initial?.scrollTop ?? 0);
  const pendingScrollTopRef = useRef(initial?.scrollTop ?? 0);
  const pendingRestoreRef = useRef<TrafficViewState | undefined>(initial);
  const cursorRef = useRef(cursor);
  const listRequest = useRef(0);
  const listQueue = useRef(new LatestTaskQueue());
  const detailRequest = useRef(0);
  const refreshTimer = useRef<number>();
  const prepareListTransition = useCallback(() => {
    listRequest.current += 1; detailRequest.current += 1;
    setRows([]); setSelectedId(null); setDetail(null); setDetailLoading(false); setDetailError(null);
    setNextCursor(null); setListError(null); setLoading(true);
  }, []);
  const resetPagination = useCallback(() => {
    prepareListTransition(); setCursor(undefined); setPrevious([]); setPage(1);
    scrollTopRef.current = 0; pendingScrollTopRef.current = 0;
  }, [prepareListTransition]);
  return {
    defaults, setDefaults, filter, setFilter, touched, setTouched, rows, setRows, selectedId, setSelectedId,
    detail, setDetail, loading, setLoading, detailLoading, setDetailLoading, error, setError,
    detailError, setDetailError, detailRevision, setDetailRevision, listError, setListError,
    filterOpen, setFilterOpen, listHeight, setListHeight, paneTabs, setPaneTabs, cursor, setCursor,
    previous, setPrevious, nextCursor, setNextCursor, page, setPage, revision, setRevision,
    settingsRevision, setSettingsRevision, hasNewTraffic, setHasNewTraffic, workbenchRef, tableWrapRef,
    scrollTopRef, pendingScrollTopRef, pendingRestoreRef, cursorRef, listRequest, listQueue,
    detailRequest, refreshTimer, prepareListTransition, resetPagination,
  };
}

export type WorkbenchState = ReturnType<typeof useWorkbenchState>;
