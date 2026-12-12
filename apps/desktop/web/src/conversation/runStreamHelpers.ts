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

import type { Dispatch, MutableRefObject, SetStateAction } from "react";
import { sessions } from "../api";
import { readyIds } from "../attachments";
import type { RunTurnResponse, SessionInfo, WatchBackgroundResponse } from "../gen/blitz/v1/session_pb";
import type { Task, Usage } from "../gen/blitz/v1/turn_pb";
import type { NotifyKind } from "../notify";
import type { Entry } from "../turns";
import { newTurnId, resumableTurn } from "../turnStream";
import { dropWait, type Pending } from "../waits";
import type { TurnOptions } from "./executeSlashCommand";

/** Abort reason used when detaching locally while keeping liveTurn alive on blitzd. */
export const DETACH_REASON = "detach";

/** Per-session live turn state keyed by sessionId across parallel switches (Implements: DESK-07, DSK-111). */
export interface SessionRunState {
  sessionId: string;
  /** Session snapshot for follow-up turns after re-attachment. */
  session: SessionInfo;
  /** Execution workspace directory (worktreePath for worktree threads, else parent workspace dir). */
  workspace: string;
  /** Live turn ID used for blitzd's RunTurn resumption and StopTurn. */
  turnId: string;
  /** Last event sequence number received from blitzd's liveTurn stream. */
  afterSeq: bigint;
  /** Background run ID when following a detached run via WatchBackground. */
  following: string;
  running: boolean;
  started: number;
  entries: Entry[];
  tasks: Task[];
  waits: Pending[];
  turnUsage: string;
  total?: Usage;
  error: string;
  late: string[];
  abort: AbortController | null;
  finished: Promise<void>;
}

/** Workspace-wide summary across all concurrently running sessions (Implements: DESK-07, DSK-111). */
export interface WorkspaceRunSummary {
  runningSessions: ReadonlySet<string>;
  waitingSessions: ReadonlySet<string>;
  running: boolean;
  waiting: boolean;
}

/** Input options for useConversationRun (Implements: DESK-07, DESK-08, DSK-111, DSK-113). */
export interface UseConversationRunOptions {
  dir: string;
  name: string;
  session?: SessionInfo;
  entriesRef: MutableRefObject<Entry[]>;
  running: boolean;
  setRunning: Dispatch<SetStateAction<boolean>>;
  setEntries: Dispatch<SetStateAction<Entry[]>>;
  setTasks: Dispatch<SetStateAction<Task[]>>;
  setWaits: Dispatch<SetStateAction<Pending[]>>;
  setTurnUsage: (u: string) => void;
  setTotal: (u: Usage | undefined) => void;
  setError: (e: string) => void;
  refreshList: () => Promise<void>;
  refreshTotal: (workspace?: string) => Promise<void>;
  fail: (e: unknown) => void;
  onSettingsChanged: () => void;
  tell: (kind: NotifyKind, title: string, body: string) => void;
  snack: (msg: string) => void;
  stick: MutableRefObject<boolean>;
  registerStop: (dir: string, stop: (() => Promise<void>) | null) => void;
  /** Invoked when a turn completes without cancellation so the next queued item can pop and run (Implements: DESK-08, DSK-113). */
  onTurnFinished?: (target: SessionInfo, runNext: (text: string, opts?: TurnOptions) => Promise<void>) => boolean | void;
}

/** UI callbacks and live run registry passed into turn stream consumers. */
export interface RunStreamContext {
  readonly name: string;
  isShown: (sid: string) => boolean;
  isMounted: () => boolean;
  setEntries: Dispatch<SetStateAction<Entry[]>>;
  setTasks: Dispatch<SetStateAction<Task[]>>;
  setWaits: Dispatch<SetStateAction<Pending[]>>;
  setRunning: Dispatch<SetStateAction<boolean>>;
  setTurnUsage: (u: string) => void;
  setTotal: (u: Usage | undefined) => void;
  setError: (e: string) => void;
  setLatestRunning: (running: boolean) => void;
  setStarted: (started: number) => void;
  publishSummary: () => void;
  refreshList: () => Promise<void>;
  refreshTotal: (workspace?: string) => Promise<void>;
  fail: (e: unknown) => void;
  onSettingsChanged: () => void;
  tell: (kind: NotifyKind, title: string, body: string) => void;
  snack: (msg: string) => void;
  runs: Map<string, SessionRunState>;
  onTurnFinished: () => UseConversationRunOptions["onTurnFinished"];
  runNext: (target: SessionInfo, text: string, opts?: TurnOptions) => Promise<void>;
}

/** Computes workspace-wide running and waiting sets from all tracked session runs (Implements: DESK-07, DSK-111). */
export function summarizeRuns(runs: ReadonlyMap<string, SessionRunState>): WorkspaceRunSummary {
  const runningSessions = new Set<string>();
  const waitingSessions = new Set<string>();
  for (const [id, st] of runs) {
    if (st.running) runningSessions.add(id);
    if (st.waits.length > 0) waitingSessions.add(id);
  }
  return {
    runningSessions,
    waitingSessions,
    running: runningSessions.size > 0,
    waiting: waitingSessions.size > 0,
  };
}

/** Returns whether two string sets contain the exact same members. */
export function sameSet(a: ReadonlySet<string>, b: ReadonlySet<string>): boolean {
  if (a.size !== b.size) return false;
  for (const x of a) if (!b.has(x)) return false;
  return true;
}

/** Mirrors a session's live turn state into the active conversation view when shown. */
export function mirrorStateToView(st: SessionRunState, ctx: RunStreamContext): void {
  if (!ctx.isShown(st.sessionId)) return;
  ctx.setEntries(st.entries);
  ctx.setTasks(st.tasks);
  ctx.setWaits(st.waits);
  ctx.setRunning(st.running);
  ctx.setTurnUsage(st.turnUsage);
  if (st.total) ctx.setTotal(st.total);
  ctx.setError(st.error);
  ctx.setLatestRunning(st.running);
  ctx.setStarted(st.started);
}

/** Builds initial entries for a turn, appending the user prompt unless accepted or following. */
export function buildInitialEntries(baseEntries: Entry[], text: string, opts: TurnOptions): Entry[] {
  if (opts.accepted || opts.follow) return [...baseEntries];
  const images = opts.images ?? [];
  const context = opts.context ?? [];
  const attachments =
    images.length || context.length
      ? [
          ...images.map((a) => ({ url: a.url, name: a.name })),
          ...context.map((b) => ({ url: "", name: b.title || b.url, web: b.kind })),
        ]
      : undefined;
  return [
    ...baseEntries,
    {
      kind: "user",
      text: opts.shown ?? (opts.plan ? `/plan ${text}` : text),
      sub: opts.aside ? "aside" : undefined,
      images: attachments,
    },
  ];
}

/** Creates live turn state for a session turn or background watch (Implements: DSK-21b, DSK-111). */
export function createSessionRunState(
  target: SessionInfo,
  runDir: string,
  entries: Entry[],
  existing: SessionRunState | undefined,
  opts: TurnOptions,
): SessionRunState {
  // The turn has a name, so the service keeps it when the stream drops or
  // the user switches threads, and the page re-attaches via turn_id + after_seq (DSK-21b, DSK-111).
  const id = opts.follow ? "" : newTurnId();
  return {
    sessionId: target.id,
    session: target,
    workspace: runDir,
    turnId: id,
    afterSeq: 0n,
    following: opts.follow ?? "",
    running: true,
    started: Date.now(),
    entries,
    tasks: existing?.tasks ?? [],
    waits: [],
    turnUsage: "",
    total: existing?.total,
    error: "",
    late: [],
    abort: null,
    finished: Promise.resolve(),
  };
}

/** Opens a fresh turn stream or background watch stream with automatic liveTurn resumption. */
export function openTurnStream(
  st: SessionRunState,
  text: string,
  opts: TurnOptions,
  ctl: AbortController,
): AsyncIterable<RunTurnResponse | WatchBackgroundResponse> {
  if (opts.follow) {
    return sessions.watchBackground({ id: opts.follow, follow: true }, { signal: ctl.signal });
  }
  const images = opts.images ?? [];
  const context = opts.context ?? [];
  return resumableTurn(
    (afterSeq, signal) =>
      sessions.runTurn(
        {
          workspace: st.workspace,
          sessionId: st.sessionId,
          turnId: st.turnId,
          afterSeq,
          turn: {
            text,
            accepted: !!opts.accepted,
            plan: !!opts.plan,
            imageIds: readyIds(images),
            aside: !!opts.aside,
            readOnly: opts.readOnly ?? "",
            prompt: opts.prompt ?? "",
            fetchGrants: opts.fetchGrants ?? [],
            command: !!opts.command,
            context,
          },
        },
        { signal },
      ),
    ctl.signal,
  );
}

/** Re-opens a liveTurn stream from st.afterSeq for session re-attachment (Implements: DESK-07, DSK-111). */
export function openReattachStream(st: SessionRunState, ctl: AbortController): AsyncIterable<RunTurnResponse> {
  return resumableTurn(
    (afterSeq, signal) =>
      sessions.runTurn(
        {
          workspace: st.workspace,
          sessionId: st.sessionId,
          turnId: st.turnId,
          afterSeq,
        },
        { signal },
      ),
    ctl.signal,
    undefined,
    st.afterSeq,
  );
}

/** Stops an active turn or background watch and waits for its stream to finish (Implements: DSK-21b). */
export async function stopSessionRun(st: SessionRunState): Promise<void> {
  if (st.following) {
    await sessions.stopBackground({ id: st.following }).catch(() => st.abort?.abort());
    await st.finished;
    return;
  }
  // The page stops following first (the chat says stopped, not
  // failed), then has the service stop the turn and waits for it:
  // the stream ending no longer stops it (DSK-21b).
  const id = st.turnId;
  st.abort?.abort();
  if (id) await sessions.stopTurn({ workspace: st.workspace, turnId: id }).catch(() => undefined);
  await st.finished;
}

/** Drops an answered approval or question wait from sessionId's tracked state. */
export function dropRunWait(
  runs: ReadonlyMap<string, SessionRunState>,
  sessionId: string,
  requestId: string,
  isShown: (sid: string) => boolean,
  setWaits: Dispatch<SetStateAction<Pending[]>>,
  publishSummary: () => void,
): void {
  const st = runs.get(sessionId);
  if (!st) {
    if (isShown(sessionId)) setWaits((w) => dropWait(w, requestId));
    return;
  }
  st.waits = dropWait(st.waits, requestId);
  if (isShown(sessionId)) setWaits(st.waits);
  publishSummary();
}

/** Records a steered user message on sessionId's live state (and queues it if tooLate). */
export function recordRunSteer(
  runs: ReadonlyMap<string, SessionRunState>,
  sessionId: string,
  text: string,
  tooLate: boolean,
  isShown: (sid: string) => boolean,
  setEntries: Dispatch<SetStateAction<Entry[]>>,
): boolean {
  const st = runs.get(sessionId);
  const entry: Entry = { kind: "user", text, sub: "steer" };
  if (!st) {
    if (isShown(sessionId)) setEntries((e) => [...e, entry]);
    return false;
  }
  st.entries = [...st.entries, entry];
  if (isShown(sessionId)) setEntries(st.entries);
  if (!tooLate || !st.running) return false;
  st.late.push(text);
  return true;
}

/** Returns the first session currently waiting on an approval or question, if any. */
export function findFirstWaitingSession(runs: ReadonlyMap<string, SessionRunState>): string | undefined {
  for (const [id, st] of runs) {
    if (st.waits.length > 0) return id;
  }
  return undefined;
}
