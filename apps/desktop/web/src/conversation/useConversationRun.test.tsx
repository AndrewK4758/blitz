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

// Implements: DESK-07, DSK-110, DSK-111, DSK-112
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act, useRef, useState } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { setTransport } from "../api";
import { RunTurnResponseSchema, SessionInfoSchema, SessionService, type RunTurnResponse, type SessionInfo } from "../gen/blitz/v1/session_pb";
import { ApprovalRequestSchema, TextSchema, TurnEventSchema, TurnFinishedSchema, type Task, type Usage } from "../gen/blitz/v1/turn_pb";
import { PullOutcome, WorkspaceService } from "../gen/blitz/v1/workspace_pb";
import type { Entry } from "../turns";
import type { Pending } from "../waits";
import { summarizeRuns, type SessionRunState } from "./useConversationRun";

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let useConversationRun: typeof import("./useConversationRun").useConversationRun;
let useSessionOps: typeof import("./useSessionOps").useSessionOps;
let createRoot: typeof import("react-dom/client").createRoot;

beforeAll(async () => {
  const w = win as unknown as Record<string, unknown>;
  for (const name of ["window", "document", "navigator", "Node", "Element", "HTMLElement", "Event", "CustomEvent"]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ useConversationRun } = await import("./useConversationRun"));
  ({ useSessionOps } = await import("./useSessionOps"));
  ({ createRoot } = await import("react-dom/client"));
}, 60_000);

afterAll(() => {
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;

afterEach(async () => {
  await act(async () => {
    root?.unmount();
    await new Promise<void>((r) => setTimeout(r, 10));
  });
  host?.remove();
  root = host = undefined;
});

function makeSession(id: string, worktree = "", worktreePath = "", worktreeBranch = ""): SessionInfo {
  return create(SessionInfoSchema, {
    id,
    workspace: worktreePath || "/repo",
    worktree,
    worktreePath,
    worktreeBranch,
  });
}

/** Controllable turn event channel simulating blitzd's liveTurn (turn_id + after_seq). */
class LiveTurnChannel {
  readonly events: RunTurnResponse[] = [];
  private waiters: (() => void)[] = [];
  private closed = false;

  push(ev: RunTurnResponse["event"]) {
    const seq = BigInt(this.events.length + 1);
    this.events.push(create(RunTurnResponseSchema, { event: ev, seq }));
    const ws = this.waiters.splice(0);
    for (const w of ws) w();
  }

  finish(output = "done") {
    this.push(create(TurnEventSchema, { kind: { case: "finished", value: create(TurnFinishedSchema, { output }) } }));
    this.closed = true;
  }

  async *watch(afterSeq: bigint, signal?: AbortSignal): AsyncGenerator<RunTurnResponse> {
    let idx = Number(afterSeq);
    while (true) {
      while (idx < this.events.length) {
        const res = this.events[idx++];
        yield res;
        if (res.event?.kind.case === "finished") return;
      }
      if (this.closed || signal?.aborted) return;
      await new Promise<void>((resolve) => {
        const done = () => {
          signal?.removeEventListener("abort", onAbort);
          resolve();
        };
        const onAbort = () => {
          this.waiters = this.waiters.filter((w) => w !== done);
          resolve();
        };
        this.waiters.push(done);
        signal?.addEventListener("abort", onAbort, { once: true });
      });
      if (signal?.aborted) return;
    }
  }
}

describe("summarizeRuns (DESK-07, DSK-111)", () => {
  const mkState = (sessionId: string, running: boolean, waiting: boolean): SessionRunState => ({
    sessionId,
    session: makeSession(sessionId),
    workspace: "/repo",
    turnId: "t-1",
    afterSeq: 0n,
    following: "",
    running,
    started: 0,
    entries: [],
    tasks: [],
    waits: waiting ? [{ kind: "approval", req: create(ApprovalRequestSchema, { requestId: "r1", tool: "shell" }) }] : [],
    turnUsage: "",
    error: "",
    late: [],
    abort: null,
    finished: Promise.resolve(),
  });

  it.each([
    ["empty map", [], false, false, [], []],
    ["one running session", [mkState("s1", true, false)], true, false, ["s1"], []],
    ["parallel running + background waiting", [mkState("s1", true, false), mkState("s2", true, true)], true, true, ["s1", "s2"], ["s2"]],
    ["idle completed session", [mkState("s1", false, false)], false, false, [], []],
  ])("%s", (_name, states, wantRunning, wantWaiting, wantRunningIds, wantWaitingIds) => {
    const map = new Map(states.map((s) => [s.sessionId, s]));
    const got = summarizeRuns(map);
    expect(got.running).toBe(wantRunning);
    expect(got.waiting).toBe(wantWaiting);
    expect([...got.runningSessions]).toEqual(wantRunningIds);
    expect([...got.waitingSessions]).toEqual(wantWaitingIds);
  });
});

describe("useConversationRun per-session streaming & liveTurn resumption (DESK-07, DSK-111)", () => {
  it("runs two parallel sessions across main and worktree, tracks workspace activity, and re-attaches via turn_id + after_seq", async () => {
    const channels = new Map<string, LiveTurnChannel>();
    const runTurnCalls: { workspace: string; sessionId: string; turnId: string; afterSeq: bigint }[] = [];
    const stoppedTurns: { workspace: string; turnId: string }[] = [];

    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          runTurn: (req, ctx) => {
            runTurnCalls.push({ workspace: req.workspace, sessionId: req.sessionId, turnId: req.turnId, afterSeq: req.afterSeq });
            let ch = channels.get(req.turnId);
            if (!ch) {
              ch = new LiveTurnChannel();
              channels.set(req.turnId, ch);
            }
            return ch.watch(req.afterSeq, ctx.signal);
          },
          stopTurn: (req) => {
            stoppedTurns.push({ workspace: req.workspace, turnId: req.turnId });
            channels.get(req.turnId)?.finish("stopped");
            return {};
          },
          getActiveSession: ({ workspace }) => ({
            session: makeSession(workspace.includes("wt-1") ? "wt-sess" : "main-sess", workspace.includes("wt-1") ? "wt-1" : "", workspace.includes("wt-1") ? workspace : ""),
          }),
        });
      }),
    );

    const mainSess = makeSession("main-sess");
    const wtSess = makeSession("wt-sess", "wt-1", "/repo/.blitz/worktrees/wt-1", "blitz/wt-1");
    let registeredStop: (() => Promise<void>) | null = null;

    type HarnessApi = {
      session: SessionInfo;
      entries: Entry[];
      running: boolean;
      waits: Pending[];
      hook: ReturnType<typeof useConversationRun>;
      switchTo: (next: SessionInfo) => void;
    };
    const api: { cur?: HarnessApi } = {};

    function Harness() {
      const [session, setSession] = useState<SessionInfo>(mainSess);
      const [entries, setEntries] = useState<Entry[]>([]);
      const entriesRef = useRef(entries);
      entriesRef.current = entries;
      const [, setTasks] = useState<Task[]>([]);
      const [running, setRunning] = useState(false);
      const [waits, setWaits] = useState<Pending[]>([]);
      const [, setTurnUsage] = useState("");
      const [, setTotal] = useState<Usage | undefined>();
      const [, setError] = useState("");
      const stick = useRef(true);

      const hook = useConversationRun({
        dir: "/repo",
        name: "repo",
        session,
        entriesRef,
        running,
        setRunning,
        setEntries,
        setTasks,
        setWaits,
        setTurnUsage,
        setTotal,
        setError,
        refreshList: async () => {},
        refreshTotal: async () => {},
        fail: () => {},
        onSettingsChanged: () => {},
        tell: () => {},
        snack: () => {},
        stick,
        registerStop: (_d, fn) => {
          registeredStop = fn;
        },
      });

      api.cur = {
        session,
        entries,
        running,
        waits,
        hook,
        switchTo: (next: SessionInfo) => {
          setSession(next);
          if (!hook.syncSession(next.id)) {
            setEntries([]);
          }
        },
      };
      return null;
    }

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness />));

    // 1. Start turn in main session.
    let mainRunPromise!: Promise<void>;
    act(() => {
      mainRunPromise = api.cur!.hook.run("work on main");
    });
    await vi.waitFor(() => expect(runTurnCalls).toHaveLength(1));
    const mainTurnId = runTurnCalls[0].turnId;
    expect(runTurnCalls[0]).toMatchObject({ workspace: "/repo", sessionId: "main-sess", afterSeq: 0n });

    // Stream first chunk on main session.
    await act(async () => {
      channels.get(mainTurnId)!.push(create(TurnEventSchema, { kind: { case: "text", value: create(TextSchema, { text: "Main part 1. ", partial: true }) } }));
    });
    await vi.waitFor(() => expect(api.cur!.entries.some((e) => e.kind === "model" && e.text.includes("Main part 1."))).toBe(true));

    // 2. Switch to worktree session while main is still running!
    act(() => api.cur!.switchTo(wtSess));
    expect(api.cur!.running).toBe(false);
    expect(api.cur!.hook.workspaceRunning).toBe(true);
    expect([...api.cur!.hook.runningSessions]).toEqual(["main-sess"]);

    // 3. Start a parallel turn in the worktree session!
    let wtRunPromise!: Promise<void>;
    act(() => {
      wtRunPromise = api.cur!.hook.run("work on wt");
    });
    await vi.waitFor(() => expect(runTurnCalls).toHaveLength(2));
    const wtTurnId = runTurnCalls[1].turnId;
    expect(runTurnCalls[1]).toMatchObject({ workspace: "/repo/.blitz/worktrees/wt-1", sessionId: "wt-sess", afterSeq: 0n });
    expect(api.cur!.hook.runningSessions).toEqual(new Set(["main-sess", "wt-sess"]));

    // Emit an approval request on background main session while viewing worktree session.
    const cmdDetail = "go test";
    await act(async () => {
      channels.get(mainTurnId)!.push(
        create(TurnEventSchema, {
          kind: { case: "approvalRequest", value: create(ApprovalRequestSchema, { requestId: "req-main", tool: "shell", detail: cmdDetail }) },
        }),
      );
    });
    await vi.waitFor(() => expect(api.cur!.hook.workspaceWaiting).toBe(true));
    expect(api.cur!.hook.firstWaitingSession()).toBe("main-sess");

    // 4. Simulate detaching main's local stream and switching back -> re-attaches with turn_id + after_seq!
    act(() => api.cur!.hook.detach("main-sess"));
    await vi.waitFor(() => expect(api.cur!.hook.runsRef.current.get("main-sess")?.abort).toBeNull());
    // Emit another chunk on main while detached.
    channels.get(mainTurnId)!.push(create(TurnEventSchema, { kind: { case: "text", value: create(TextSchema, { text: "Main part 2.", partial: true }) } }));

    // Switching back to main-sess re-attaches via turn_id + after_seq === 2n!
    act(() => api.cur!.switchTo(mainSess));
    await vi.waitFor(() => expect(runTurnCalls).toHaveLength(3));
    expect(runTurnCalls[2]).toEqual({
      workspace: "/repo",
      sessionId: "main-sess",
      turnId: mainTurnId,
      afterSeq: 2n,
    });
    await vi.waitFor(() => expect(api.cur!.entries.some((e) => e.kind === "model" && e.text.includes("Main part 1. Main part 2."))).toBe(true));
    expect(api.cur!.running).toBe(true);
    expect(api.cur!.waits).toHaveLength(1);

    // 5. Stopping only the active session (main-sess) keeps wt-sess running!
    await act(async () => {
      await api.cur!.hook.stop();
    });
    await mainRunPromise;
    expect(stoppedTurns).toEqual([{ workspace: "/repo", turnId: mainTurnId }]);
    expect(api.cur!.running).toBe(false);
    expect(api.cur!.hook.workspaceRunning).toBe(true);
    expect([...api.cur!.hook.runningSessions]).toEqual(["wt-sess"]);

    // 6. Workspace-wide stopAll (from registerStop) stops remaining parallel worktree turns.
    expect(registeredStop).not.toBeNull();
    await act(async () => {
      await registeredStop!();
    });
    await wtRunPromise;
    expect(stoppedTurns).toContainEqual({ workspace: "/repo/.blitz/worktrees/wt-1", turnId: wtTurnId });
    expect(api.cur!.hook.workspaceRunning).toBe(false);
  });

  // Implements: DESK-08, DSK-113
  it("auto-pops and runs the next queued prompt when a turn finishes normally, but not when aborted by Stop (DESK-08, DSK-113)", async () => {
    const channels = new Map<string, LiveTurnChannel>();
    const sentTexts: string[] = [];

    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          runTurn: (req, ctx) => {
            if (req.turn?.text) sentTexts.push(req.turn.text);
            let ch = channels.get(req.turnId);
            if (!ch) {
              ch = new LiveTurnChannel();
              channels.set(req.turnId, ch);
            }
            return ch.watch(req.afterSeq, ctx.signal);
          },
          stopTurn: (req) => {
            channels.get(req.turnId)?.finish("stopped");
            return {};
          },
          getActiveSession: () => ({ session: makeSession("s-queue") }),
        });
      }),
    );

    const queued = ["queued step 2", "queued step 3"];
    const sess = makeSession("s-queue");
    let hookRef!: ReturnType<typeof useConversationRun>;

    function Harness() {
      const [entries, setEntries] = useState<Entry[]>([]);
      const entriesRef = useRef(entries);
      entriesRef.current = entries;
      const [, setTasks] = useState<Task[]>([]);
      const [running, setRunning] = useState(false);
      const [, setWaits] = useState<Pending[]>([]);
      const [, setTurnUsage] = useState("");
      const [, setTotal] = useState<Usage | undefined>();
      const [, setError] = useState("");
      const stick = useRef(true);

      hookRef = useConversationRun({
        dir: "/repo",
        name: "repo",
        session: sess,
        entriesRef,
        running,
        setRunning,
        setEntries,
        setTasks,
        setWaits,
        setTurnUsage,
        setTotal,
        setError,
        refreshList: async () => {},
        refreshTotal: async () => {},
        fail: () => {},
        onSettingsChanged: () => {},
        tell: () => {},
        snack: () => {},
        stick,
        registerStop: () => {},
        onTurnFinished: (_target, runNext) => {
          const next = queued.shift();
          if (!next) return false;
          void runNext(next);
          return true;
        },
      });
      return null;
    }

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness />));

    // Turn 1 starts.
    act(() => {
      void hookRef.run("step 1");
    });
    await vi.waitFor(() => expect(sentTexts).toEqual(["step 1"]));

    // Finish turn 1 normally -> automatically pops and runs "queued step 2".
    const firstTurnId = [...channels.keys()][0];
    await act(async () => {
      channels.get(firstTurnId)!.finish("step 1 done");
    });
    await vi.waitFor(() => expect(sentTexts).toEqual(["step 1", "queued step 2"]));
    expect(queued).toEqual(["queued step 3"]);

    // Abort turn 2 with Stop -> must NOT pop "queued step 3"!
    await act(async () => {
      await hookRef.stop();
    });
    await new Promise<void>((r) => setTimeout(r, 30));
    expect(sentTexts).toEqual(["step 1", "queued step 2"]);
    expect(queued).toEqual(["queued step 3"]);
  });
});

describe("useSessionOps worktree creation, routing & settlement (DESK-07, DSK-110, DSK-112)", () => {
  it("creates worktree sessions, routes loadSession with fallback, and merges/settles worktrees", async () => {
    const newCalls: { workspace: string; worktree: boolean; worktreeName: string; worktreeRef: string }[] = [];
    const loadCalls: { workspace: string; ref: string }[] = [];
    const mergeCalls: { workspace: string; branch: string }[] = [];
    const settleCalls: { workspace: string; name: string; deleteBranch: boolean }[] = [];
    let mergeOutcome = PullOutcome.FAST_FORWARD;

    const mainSess = makeSession("main-1");
    const wtSess = makeSession("wt-1", "feat-x", "/repo/.blitz/worktrees/feat-x", "blitz/feat-x");
    const goneWtSess = makeSession("wt-gone", "gone", "/repo/.blitz/worktrees/gone", "blitz/gone");

    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          newSession: (req) => {
            newCalls.push({ workspace: req.workspace, worktree: req.worktree, worktreeName: req.worktreeName, worktreeRef: req.worktreeRef });
            return { session: req.worktree ? wtSess : mainSess };
          },
          loadSession: (req) => {
            loadCalls.push({ workspace: req.workspace, ref: req.ref });
            if (req.workspace === "/repo/.blitz/worktrees/gone") {
              throw new ConnectError("worktree missing", Code.NotFound);
            }
            return { session: req.ref === "wt-1" ? wtSess : req.ref === "wt-gone" ? goneWtSess : mainSess };
          },
          getActiveSession: () => ({ session: mainSess }),
        });
        service(WorkspaceService, {
          mergeBranch: (req) => {
            mergeCalls.push({ workspace: req.workspace, branch: req.branch });
            return { outcome: mergeOutcome, commits: 1 };
          },
          settleWorktree: (req) => {
            settleCalls.push({ workspace: req.workspace, name: req.name, deleteBranch: req.deleteBranch });
            return { hookOutput: "" };
          },
        });
      }),
    );

    const shown: SessionInfo[] = [];
    const snacks: { msg: string; error?: boolean }[] = [];
    let ops!: ReturnType<typeof useSessionOps>;

    function Harness() {
      ops = useSessionOps({
        dir: "/repo",
        sessionDir: "/repo/.blitz/worktrees/feat-x",
        list: [mainSess, wtSess, goneWtSess],
        show: (s) => shown.push(s),
        reload: async () => {},
        refreshList: async () => {},
        refreshTotal: async () => {},
        fail: () => {},
        snack: (msg, opts) => snacks.push({ msg, error: opts?.error }),
        setDeleting: () => {},
        setForceRewind: () => {},
        setSession: () => {},
        setDraft: () => {},
      });
      return null;
    }

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness />));

    // Create worktree session.
    await act(async () => ops.newWorktreeSession("feat-x", "main"));
    expect(newCalls).toEqual([{ workspace: "/repo", worktree: true, worktreeName: "feat-x", worktreeRef: "main" }]);
    expect(shown.at(-1)?.id).toBe("wt-1");

    // Load active worktree session routes to its worktreePath; missing worktree falls back to parent dir.
    await act(async () => ops.load("wt-1"));
    await act(async () => ops.load("wt-gone"));
    expect(loadCalls).toEqual([
      { workspace: "/repo/.blitz/worktrees/feat-x", ref: "wt-1" },
      { workspace: "/repo/.blitz/worktrees/gone", ref: "wt-gone" },
      { workspace: "/repo", ref: "wt-gone" },
    ]);

    // Merge conflict aborts settlement and notifies error.
    mergeOutcome = PullOutcome.CONFLICTS;
    await act(async () => ops.settleWorktree("feat-x", { merge: true, deleteBranch: true, branch: "blitz/feat-x" }));
    expect(mergeCalls).toEqual([{ workspace: "/repo", branch: "blitz/feat-x" }]);
    expect(settleCalls).toEqual([]);
    expect(snacks.at(-1)?.error).toBe(true);

    // Clean merge settles worktree and returns to main checkout session.
    mergeOutcome = PullOutcome.FAST_FORWARD;
    await act(async () => ops.settleWorktree("feat-x", { merge: true, deleteBranch: true, branch: "blitz/feat-x" }));
    expect(settleCalls).toEqual([{ workspace: "/repo", name: "feat-x", deleteBranch: true }]);
    expect(shown.at(-1)?.id).toBe("main-1");
  });
});
