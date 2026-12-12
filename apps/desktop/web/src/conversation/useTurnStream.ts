/**
 * Copyright 2026 Retail Cortex
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { useCallback, useEffect, useMemo, useRef, useState, type MutableRefObject } from "react";
import { sessions } from "../api";
import { refreshRuns } from "../backgroundRuns";
import { message } from "../errors";
import { filesTouched } from "../events";
import type { RunTurnResponse, SessionInfo, WatchBackgroundResponse } from "../gen/blitz/v1/session_pb";
import type { TurnEvent } from "../gen/blitz/v1/turn_pb";
import { t } from "../i18n";
import { applyEvent, assignPromptIndices, shouldRefreshUsage, tasksOf } from "../turns";
import { addWait } from "../waits";
import { usageLine, type TurnOptions } from "./executeSlashCommand";
import {
  DETACH_REASON,
  buildInitialEntries,
  createSessionRunState,
  mirrorStateToView,
  openReattachStream,
  openTurnStream,
  sameSet,
  summarizeRuns,
  type RunStreamContext,
  type SessionRunState,
  type UseConversationRunOptions,
  type WorkspaceRunSummary,
} from "./runStreamHelpers";

interface UsageRefresher {
  schedule: () => void;
  cancel: () => void;
}

// Live status-bar cost and context meter updates during the turn (Implements: DSK-39a, DSK-78).
function createUsageRefresher(canRefresh: () => boolean, refresh: () => Promise<void>): UsageRefresher {
  let inFlight = false;
  let queued = false;
  let lastAt = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const cancel = () => {
    clearTimeout(timer);
    timer = undefined;
    queued = false;
  };

  const schedule = () => {
    if (!canRefresh()) return;
    if (inFlight) {
      queued = true;
      return;
    }
    const elapsed = Date.now() - lastAt;
    if (elapsed < 500) {
      if (timer) return;
      timer = setTimeout(() => {
        timer = undefined;
        schedule();
      }, 500 - elapsed);
      return;
    }
    inFlight = true;
    lastAt = Date.now();
    void refresh().finally(() => {
      inFlight = false;
      if (!queued || !canRefresh()) return;
      queued = false;
      schedule();
    });
  };

  return { schedule, cancel };
}

function reduceTurnEvent(st: SessionRunState, ev: TurnEvent, ctx: RunStreamContext): void {
  const sid = st.sessionId;
  const taskList = tasksOf(ev);
  if (taskList) {
    st.tasks = taskList;
    if (ctx.isShown(sid)) ctx.setTasks(taskList);
    return;
  }
  if (ev.kind.case === "approvalRequest") {
    const req = ev.kind.value;
    st.waits = addWait(st.waits, { kind: "approval", req });
    if (ctx.isShown(sid)) ctx.setWaits(st.waits);
    else ctx.tell("waiting", t("desktop.notify.approval", { name: ctx.name }), t("desktop.notify.approval_body", { tool: req.tool, detail: req.detail }));
    ctx.publishSummary();
    return;
  }
  if (ev.kind.case === "question") {
    const q = ev.kind.value;
    st.waits = addWait(st.waits, { kind: "question", q });
    if (ctx.isShown(sid)) ctx.setWaits(st.waits);
    else ctx.tell("waiting", t("desktop.notify.asks", { name: ctx.name }), q.question.replace(/[#*`_>]/g, "").trim());
    ctx.publishSummary();
    return;
  }
  if (ev.kind.case === "notice" && ev.kind.value.transient) {
    ctx.snack(ev.kind.value.text);
    return;
  }
  st.entries = applyEvent(st.entries, ev);
  if (ctx.isShown(sid)) ctx.setEntries(st.entries);
}

function handleFinishedEvent(
  st: SessionRunState,
  finished: Extract<TurnEvent["kind"], { case: "finished" }>["value"],
  ctx: RunStreamContext,
  usage: UsageRefresher,
): string[] {
  usage.cancel();
  st.turnUsage = usageLine(finished.before, finished.after);
  st.total = finished.after;
  if (ctx.isShown(st.sessionId)) {
    ctx.setTurnUsage(st.turnUsage);
    ctx.setTotal(st.total);
    void ctx.refreshTotal(st.workspace);
  }
  ctx.tell(
    "finished",
    finished.error ? t("desktop.notify.failed", { name: ctx.name }) : t("desktop.notify.done", { name: ctx.name }),
    finished.error ? finished.error.message : finished.output || t("desktop.notify.finished"),
  );
  return finished.leftover;
}

function processStreamResponse(
  st: SessionRunState,
  res: RunTurnResponse | WatchBackgroundResponse,
  ctx: RunStreamContext,
  usage: UsageRefresher,
): string[] | undefined {
  if ("seq" in res && typeof res.seq === "bigint" && res.seq > st.afterSeq) {
    st.afterSeq = res.seq;
  }
  const ev = res.event;
  if (!ev) return undefined;
  reduceTurnEvent(st, ev, ctx);
  if (ev.kind.case === "toolResult" || ev.kind.case === "finished") {
    filesTouched({ dir: st.workspace });
  }
  if (shouldRefreshUsage(ev)) usage.schedule();
  if (ev.kind.case === "finished") {
    return handleFinishedEvent(st, ev.kind.value, ctx, usage);
  }
  return undefined;
}

function handleStreamError(st: SessionRunState, ctl: AbortController, err: unknown, ctx: RunStreamContext): boolean {
  if (ctl.signal.aborted && ctl.signal.reason === DETACH_REASON) {
    // Detached locally: keep liveTurn running on blitzd for turn_id + after_seq resumption.
    return true;
  }
  if (!ctl.signal.aborted) {
    st.error = message(err);
    if (ctx.isShown(st.sessionId)) ctx.fail(err);
    // The page has stopped following the turn: so it doesn't run on unseen.
    if (st.turnId) void sessions.stopTurn({ workspace: st.workspace, turnId: st.turnId }).catch(() => undefined);
    return false;
  }
  st.entries = [...st.entries, { kind: "notice", text: t("desktop.stopped"), tone: "info" }];
  if (ctx.isShown(st.sessionId)) ctx.setEntries(st.entries);
  return false;
}

function finalizeStream(
  st: SessionRunState,
  ctl: AbortController,
  detached: boolean,
  ctx: RunStreamContext,
  follow?: string,
): void {
  if (st.abort === ctl) st.abort = null;
  if (detached) return;
  st.running = false;
  st.waits = [];
  st.following = "";
  if (ctx.isShown(st.sessionId)) {
    ctx.setRunning(false);
    ctx.setWaits([]);
    ctx.setLatestRunning(false);
  }
  ctx.publishSummary();
  if (follow) refreshRuns();
}

async function completeFinishedRun(
  st: SessionRunState,
  ctl: AbortController,
  leftover: string[],
  ctx: RunStreamContext,
  onFollowUp?: (leftoverText: string) => void,
): Promise<void> {
  try {
    const s = (await sessions.getActiveSession({ workspace: st.workspace })).session;
    if (s?.id === st.sessionId) {
      st.entries = assignPromptIndices(st.entries, s.messages);
      if (ctx.isShown(st.sessionId)) ctx.setEntries(st.entries);
    }
  } catch {
    // ignore
  }
  void ctx.refreshList();
  ctx.onSettingsChanged();
  const combined = [...leftover, ...st.late.splice(0)];
  if (combined.length > 0 && !ctl.signal.aborted && onFollowUp) {
    onFollowUp(combined.join("\n\n"));
  } else if (!ctl.signal.aborted && !st.error) {
    // Implements: DESK-08, DSK-113 — auto-pop next queued follow-up when turn finishes without Stop.
    ctx.onTurnFinished()?.(st.session, (text, opts) => ctx.runNext(st.session, text, opts));
  }
  if (ctx.runs.get(st.sessionId) === st && !st.running) {
    ctx.runs.delete(st.sessionId);
    ctx.publishSummary();
  }
}

/** Consumes a turn stream (fresh or re-attached via turn_id + after_seq) into st (Implements: DESK-07, DSK-111). */
export async function consumeTurnStream(
  st: SessionRunState,
  openStream: (ctl: AbortController) => AsyncIterable<RunTurnResponse | WatchBackgroundResponse>,
  ctx: RunStreamContext,
  follow?: string,
  onFollowUp?: (leftoverText: string) => void,
): Promise<void> {
  const ctl = new AbortController();
  st.abort = ctl;
  let done!: () => void;
  st.finished = new Promise<void>((r) => (done = r));
  let leftover: string[] = [];

  const usage = createUsageRefresher(
    () => !ctl.signal.aborted && st.running && ctx.isShown(st.sessionId),
    () => ctx.refreshTotal(st.workspace),
  );

  let detached = false;
  try {
    for await (const res of openStream(ctl)) {
      const nextLeftover = processStreamResponse(st, res, ctx, usage);
      if (nextLeftover !== undefined) leftover = nextLeftover;
    }
  } catch (e) {
    detached = handleStreamError(st, ctl, e, ctx);
  } finally {
    usage.cancel();
    finalizeStream(st, ctl, detached, ctx, follow);
    done();
  }

  if (detached || !ctx.isMounted()) return;
  await completeFinishedRun(st, ctl, leftover, ctx, onFollowUp);
}

function buildStreamContext(
  optsRef: MutableRefObject<UseConversationRunOptions>,
  runs: MutableRefObject<Map<string, SessionRunState>>,
  mounted: MutableRefObject<boolean>,
  latestRunning: MutableRefObject<boolean>,
  started: MutableRefObject<number>,
  isShown: (sid: string) => boolean,
  publishSummary: () => void,
  runForSessionRef: MutableRefObject<(target: SessionInfo, text: string, opts?: TurnOptions) => Promise<void>>,
): RunStreamContext {
  return {
    get name() {
      return optsRef.current.name;
    },
    isShown,
    isMounted: () => mounted.current,
    setEntries: (v) => optsRef.current.setEntries(v),
    setTasks: (v) => optsRef.current.setTasks(v),
    setWaits: (v) => optsRef.current.setWaits(v),
    setRunning: (v) => optsRef.current.setRunning(v),
    setTurnUsage: (u) => optsRef.current.setTurnUsage(u),
    setTotal: (u) => optsRef.current.setTotal(u),
    setError: (e) => optsRef.current.setError(e),
    setLatestRunning: (v) => {
      latestRunning.current = v;
    },
    setStarted: (v) => {
      started.current = v;
    },
    publishSummary,
    refreshList: () => optsRef.current.refreshList(),
    refreshTotal: (ws) => optsRef.current.refreshTotal(ws),
    fail: (e) => optsRef.current.fail(e),
    onSettingsChanged: () => optsRef.current.onSettingsChanged(),
    tell: (kind, title, body) => optsRef.current.tell(kind, title, body),
    snack: (msg) => optsRef.current.snack(msg),
    runs: runs.current,
    onTurnFinished: () => optsRef.current.onTurnFinished,
    runNext: (target, text, turnOpts) => runForSessionRef.current(target, text, turnOpts),
  };
}

/** Manages per-session live run state, turn stream execution, and liveTurn re-attachment (Implements: DESK-07, DSK-111). */
export function useTurnStream(opts: UseConversationRunOptions) {
  const runs = useRef(new Map<string, SessionRunState>());
  const activeSessionId = useRef(opts.session?.id ?? "");
  activeSessionId.current = opts.session?.id ?? "";
  const latestRunning = useRef(false);
  const started = useRef(0);
  const mounted = useRef(true);
  const optsRef = useRef(opts);
  optsRef.current = opts;
  const [summary, setSummary] = useState<WorkspaceRunSummary>(() => summarizeRuns(runs.current));
  const runForSessionRef = useRef<(target: SessionInfo, text: string, turnOpts?: TurnOptions) => Promise<void>>(async () => {});

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      for (const st of runs.current.values()) st.abort?.abort(DETACH_REASON);
    };
  }, []);

  const publishSummary = useCallback(() => {
    if (!mounted.current) return;
    const next = summarizeRuns(runs.current);
    setSummary((cur) => (sameSet(cur.runningSessions, next.runningSessions) && sameSet(cur.waitingSessions, next.waitingSessions) ? cur : next));
  }, []);

  const isShown = useCallback((sid: string) => mounted.current && activeSessionId.current === sid, []);
  const ctx = useMemo(
    () => buildStreamContext(optsRef, runs, mounted, latestRunning, started, isShown, publishSummary, runForSessionRef),
    [isShown, publishSummary],
  );
  const mirrorToView = useCallback((st: SessionRunState) => mirrorStateToView(st, ctx), [ctx]);

  const runForSession = useCallback(
    async (target: SessionInfo, text: string, turnOpts: TurnOptions = {}) => {
      const o = optsRef.current;
      const runDir = target.worktreePath || o.dir;
      const existing = runs.current.get(target.id);
      const baseEntries = existing ? existing.entries : isShown(target.id) ? o.entriesRef.current : [];
      const st = createSessionRunState(target, runDir, buildInitialEntries(baseEntries, text, turnOpts), existing, turnOpts);
      runs.current.set(target.id, st);
      if (isShown(target.id)) {
        o.stick.current = true;
        mirrorToView(st);
      }
      publishSummary();
      await consumeTurnStream(
        st,
        (ctl) => openTurnStream(st, text, turnOpts, ctl),
        ctx,
        turnOpts.follow,
        (leftoverText) => void runForSessionRef.current(target, leftoverText, { accepted: true }),
      );
    },
    [ctx, isShown, mirrorToView, publishSummary],
  );
  runForSessionRef.current = runForSession;

  const reattach = useCallback(
    async (sessionId: string) => {
      const st = runs.current.get(sessionId);
      if (!st || !st.running || st.abort || !st.turnId) return;
      await consumeTurnStream(
        st,
        (ctl) => openReattachStream(st, ctl),
        ctx,
        undefined,
        (leftoverText) => void runForSessionRef.current(st.session, leftoverText, { accepted: true }),
      );
    },
    [ctx],
  );

  return { runs, activeSessionId, latestRunning, started, summary, publishSummary, isShown, mirrorToView, runForSession, reattach };
}
