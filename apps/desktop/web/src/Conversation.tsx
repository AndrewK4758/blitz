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

import { useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { mdiAlertCircleOutline, mdiClose, mdiImagePlusOutline, mdiProgressClock } from "@mdi/js";
import { Button, Icon, IconButton, useSnackbar } from "@blitz/webui";
import { serviceLost, sessions, workspaces } from "./api";
import { isActive as isBackgroundRunActive, useRuns } from "./backgroundRuns";
import { RepoCodeNotice } from "./RepoCodeNotice";
import { acceptAttribute, webBlocks, type Attachment, type WebBlock } from "./attachments";
import { allCommands, listedCommands, parseCommand, type CommandSpec } from "./commands";
import { ComposerDock } from "./composerDock";
import { ApprovalCard, QuestionCard } from "./conversation/ApprovalCards";
import { Composer } from "./conversation/Composer";
import { executeSlashCommand, type TurnOptions } from "./conversation/executeSlashCommand";
import { DeleteSessionsDialog, EmptyState, ForceRewindDialog, SessionBar } from "./conversation/SessionChrome";
import { HistoryContent } from "./HistoryMenu";
import { TaskList } from "./conversation/StatusCards"; // .agents/specs/007 DESK-05
import { useAttachments } from "./conversation/useAttachments";
import { useBackgroundTasks } from "./conversation/useBackgroundTasks";
import { useConversationEvents } from "./conversation/useConversationEvents";
import { liveThought, showPrompt } from "./reasoning/chatLink";
import { ReasoningDrawer } from "./reasoning/ReasoningDrawer";
import { ConversationStream } from "./conversation/ConversationStream";
import { useConversationRun } from "./conversation/useConversationRun";
import { useConversationShell } from "./conversation/useConversationShell";
import { useConversationVoice } from "./conversation/useConversationVoice";
import { usePromptQueue, type QueuedPrompt } from "./conversation/usePromptQueue";
import { usePromptStash } from "./conversation/usePromptStash";
import { useSessionOps } from "./conversation/useSessionOps";
import { isUnavailable, message, reason } from "./errors";
import { configChangedEvent, filesTouched, openSettings, takePendingLoad, type ConfigChangedDetail } from "./events";
import { forgetSkills } from "./skillMention";
import { useOnConfigChanged } from "./workspaceSettings";
import { dragType, treeDrag } from "./files/tree";
import type { SessionInfo } from "./gen/blitz/v1/session_pb";
import { Decision, type Task, type Usage } from "./gen/blitz/v1/turn_pb";
import type { GetSettingsResponse, PluginReview, RunPluginCommandResponse } from "./gen/blitz/v1/workspace_pb";
import { t, tn } from "./i18n";
import { useLoopsEndWith } from "./loops";
import { notify, shouldNotify, type NotifyKind } from "./notify";
import { PluginDiffDialog, PluginTrustDialog } from "./PluginDialog";
import { plainReason } from "./providerStatus";
import { ShellRunContext, shellLine } from "./shellRun";
import type { CommandContext } from "./slashCommands";
import { useApp } from "./state";
import { publishStatus, tiersOf } from "./status";
import { fromMessages, latestTurn, turnAnswers, withTools, type Entry } from "./turns";
import { VoiceBar, VoiceButton } from "./voice/VoiceControls";
import type { Pending } from "./waits";

export { ApprovalCard };

/** One workspace's conversation: its sessions, the chat and the composer. */
// Implements: DESK-07, DSK-110, DSK-111, DSK-112
export function Conversation({
  dir,
  name,
  visible,
  settings,
  modelProblem,
  projectWaiting = 0,
  onReviewProject,
  onSettingsChanged,
  onOpenView,
  onActiveSessionChange,
  expand,
}: {
  dir: string;
  name: string;
  /** The user can see this conversation (its workspace and view are shown). */
  visible: boolean;
  settings?: GetSettingsResponse;
  modelProblem: string;
  /** Project settings off for want of trust. */
  projectWaiting?: number;
  onReviewProject?: () => void;
  onSettingsChanged: () => void;
  /** Opens a view (/diff, /processes, …); unset where there are none (the VS Code panel), which says so. */
  onOpenView?: CommandContext["openView"];
  /** Notifies the parent workspace whenever the active session changes (for worktree directory scoping). */
  onActiveSessionChange?: (session: SessionInfo | undefined) => void;
  /** The chat expanded over the editor, or not, while files are open (its header's button). */
  expand?: { expanded: boolean; toggle: () => void };
}) {
  // The pinned bar the composer renders into (composerDock.ts), and ⌘L.
  const dockEl = useContext(ComposerDock);
  const dockRef = useRef<HTMLDivElement>(null);
  const { prefs, update, setActivity, registerStop } = useApp();
  const snack = useSnackbar();
  const [list, setList] = useState<SessionInfo[]>([]);
  const [session, setSession] = useState<SessionInfo>();
  const sessionDir = session?.worktreePath || dir;
  const [entries, setEntries] = useState<Entry[]>([]);
  const entriesRef = useRef<Entry[]>(entries);
  entriesRef.current = entries;
  const [tasks, setTasks] = useState<Task[]>([]);
  const [running, setRunning] = useState(false);
  // The turn's requests waiting for an answer, oldest first, shown one at
  // a time (waits.ts).
  const [waits, setWaits] = useState<Pending[]>([]);
  const pending = waits[0] ?? null;
  const [turnUsage, setTurnUsage] = useState("");
  const [total, setTotal] = useState<Usage>();
  useEffect(() => onActiveSessionChange?.(session), [session, onActiveSessionChange]);
  // The status bar shows the session's usage, and the last turn's.
  useEffect(() => publishStatus(dir, { total, turn: turnUsage }), [dir, total, turnUsage]);
  useEffect(() => publishStatus(dir, { conversationModel: session?.model || undefined, sessionId: session?.id }), [dir, session?.model, session?.id]);
  // Fetch the active session's model tiering state for the status bar (.agents/specs/009 TIER-10).
  useEffect(() => {
    const id = session?.id;
    if (!id) {
      publishStatus(dir, { tiers: undefined });
      return;
    }
    let live = true;
    const load = () =>
      sessions
        .getSessionTiers({ workspace: sessionDir, sessionId: id })
        .then((r) => {
          if (live) publishStatus(dir, { tiers: tiersOf(r.settings) });
        })
        .catch(() => {}); // ignore gracefully for older daemons
    void load();
    const on = (e: Event) => {
      const d = (e as CustomEvent<ConfigChangedDetail>).detail;
      if (!d.dir || d.dir === dir || d.dir === sessionDir) void load();
    };
    window.addEventListener(configChangedEvent, on);
    return () => {
      live = false;
      window.removeEventListener(configChangedEvent, on);
    };
  }, [dir, sessionDir, session?.id]);
  const [error, setError] = useState("");
  const [draft, setDraft] = useState("");
  const [customCommands, setCustomCommands] = useState<CommandSpec[]>([]);
  const loadCommands = useCallback(() => {
    workspaces
      .listCommands({ workspace: dir })
      .then((r) => setCustomCommands(listedCommands(r.commands)))
      .catch(() => {});
  }, [dir]);
  useEffect(() => {
    loadCommands();
  }, [loadCommands]);
  useOnConfigChanged(dir, () => {
    forgetSkills(dir);
    loadCommands();
  });
  const commands = useMemo(() => allCommands(customCommands), [customCommands]);
  const [dragging, setDragging] = useState(false);
  const [deleting, setDeleting] = useState<SessionInfo[] | null>(null);
  // The Reasoning view (spec_066_reasoning), asked to look again as the conversation changes.
  const [reasoningOpen, setReasoningOpen] = useState(false);
  const [changes, setChanges] = useState(0);
  useEffect(() => setChanges((n) => n + 1), [entries]);
  const [forceRewind, setForceRewind] = useState<{ index: number; mode: string; error: string } | null>(null);
  // Implements: DESK-12, DSK-128 — plugin trust acknowledgement and staged diff review modals.
  const [pluginTrust, setPluginTrust] = useState<{ review: PluginReview; retry: () => Promise<void> } | null>(null);
  const [pluginDiff, setPluginDiff] = useState<RunPluginCommandResponse | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(true);

  const fail = useCallback((e: unknown) => {
    if (isUnavailable(e)) serviceLost();
    setError(message(e));
  }, []);

  const refreshList = useCallback(async () => {
    try {
      setList((await sessions.listSessions({ workspace: dir })).sessions);
    } catch (e) {
      fail(e);
    }
  }, [dir, fail]);

  const refreshTotal = useCallback(
    async (workspace?: string) => {
      try {
        const r = await sessions.getUsage({ workspace: workspace || sessionDir });
        setTotal(r.usage);
        publishStatus(dir, { threshold: r.threshold, autoCompact: r.autoCompact, byModel: r.byModel });
      } catch {
        // the total is a nicety
      }
    },
    [dir, sessionDir],
  );

  // Sync hook ref so show() can restore an in-flight turn keyed by sessionId (DSK-111).
  const syncSessionRef = useRef<(sessionId: string) => unknown>(() => undefined);
  // The session shown, for answers that arrive after another is shown.
  const shownId = useRef("");
  const show = useCallback(
    (s: SessionInfo) => {
      setSession(s);
      shownId.current = s.id;
      const targetDir = s.worktreePath || dir;
      const live = syncSessionRef.current(s.id);
      if (!live) {
        setEntries(fromMessages(s.messages));
        // Its tool calls, back where they ran (an older service has none to give).
        if (s.messages.length)
          sessions.listSessionTools({ workspace: targetDir, sessionId: s.id }).then(
            (r) => shownId.current === s.id && r.tools.length && setEntries((cur) => withTools(cur, r.tools)),
            () => {},
          );
        setTasks([]);
        setTurnUsage("");
        setError("");
      }
      stick.current = true;
      void refreshTotal(targetDir);
    },
    [dir, refreshTotal],
  );

  // Reloads the active session's messages (after a rewind, say).
  const reload = useCallback(async () => {
    const s = (await sessions.getActiveSession({ workspace: sessionDir })).session;
    if (s) show(s);
    await refreshList();
  }, [sessionDir, show, refreshList]);

  useEffect(() => {
    (async () => {
      try {
        // A session asked for before the workspace opened (the inbox).
        const waiting = takePendingLoad(dir);
        const active = waiting ? (await sessions.loadSession({ workspace: dir, ref: waiting })).session : (await sessions.getActiveSession({ workspace: dir })).session;
        show(active ?? (await sessions.newSession({ workspace: dir })).session!);
        await refreshList();
      } catch (e) {
        fail(e);
      }
    })();
  }, [dir, show, refreshList, fail]);

  // A closed (or remounted) workspace's activity goes with it.
  useEffect(() => () => setActivity(dir, null), [dir, setActivity]);
  useLoopsEndWith(dir);

  // Tell the user, when they're looking elsewhere, that the agent waits or is done.
  const visibleRef = useRef(visible);
  visibleRef.current = visible;
  const tell = useCallback(
    (kind: NotifyKind, title: string, body: string) => {
      const s = { enabled: prefs.notifications === "on", focused: document.hasFocus(), shown: visibleRef.current, elapsedMs: Date.now() - started.current };
      if (shouldNotify(kind, s)) notify(title, body, dir);
    },
    [prefs.notifications, dir],
  );
  useEffect(() => {
    if (pending?.kind === "approval") tell("waiting", t("desktop.notify.approval", { name }), t("desktop.notify.approval_body", { tool: pending.req.tool, detail: pending.req.detail }));
    if (pending?.kind === "question") tell("waiting", t("desktop.notify.asks", { name }), pending.q.question.replace(/[#*`_>]/g, "").trim());
  }, [pending, name, tell]);

  // Implements: DESK-08, DSK-113, DSK-114, DSK-115 — per-session follow-up queue and per-workspace draft stash.
  const queue = usePromptQueue(session?.id ?? "");
  const stash = usePromptStash(dir);
  const onTurnFinishedRef = useRef<(target: SessionInfo, runNext: (text: string, opts?: TurnOptions) => Promise<void>) => boolean>(() => false);

  const {
    run,
    stop,
    syncSession,
    dropSessionWait,
    recordSteer,
    firstWaitingSession,
    runningSessions,
    waitingSessions,
    workspaceRunning,
    workspaceWaiting,
    latestRunning,
    started,
  } = useConversationRun({
    dir,
    name,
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
    refreshList,
    refreshTotal,
    fail,
    onSettingsChanged,
    tell,
    snack,
    stick,
    registerStop,
    onTurnFinished: (target, runNext) => onTurnFinishedRef.current(target, runNext),
  });
  syncSessionRef.current = syncSession;

  // Implements: DESK-07, DSK-111 — track all concurrently running/waiting threads in workspace activity.
  useEffect(
    () => setActivity(dir, { running: workspaceRunning || running, waiting: workspaceWaiting || !!pending }),
    [dir, workspaceRunning, workspaceWaiting, running, pending, setActivity],
  );

  // What waits for the user is brought into view as it comes, and when the
  // status bar's "Waiting for you" is clicked (switching to a waiting background thread if needed).
  const pendingRef = useRef<HTMLDivElement>(null);
  const loadRef = useRef<(id: string) => Promise<void>>(async () => {});
  const showWaiting = useCallback(() => {
    const el = pendingRef.current?.firstElementChild as HTMLElement | null;
    if (el) {
      el.scrollIntoView({ block: "nearest", behavior: "smooth" });
      el.querySelector<HTMLElement>("button, textarea, input")?.focus({ preventScroll: true });
      return;
    }
    const waitingId = firstWaitingSession();
    if (waitingId && waitingId !== shownId.current) void loadRef.current(waitingId);
  }, [firstWaitingSession]);

  // Follow new output, unless the user scrolled up to read.
  useEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [entries, pending, tasks]);
  const onScroll = () => {
    const el = scroller.current;
    if (el) stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  };

  const { attachments, setAttachments, imagesOn, accepted, addFiles, addImagePath, removeAttachment, addData, addWebDetail, clearAttachments } = useAttachments({ dir: sessionDir, settings, snack });

  // A line of notice text in the conversation (command results).
  const say = useCallback((text: string, tone: "info" | "error" = "info", markdown = false) => {
    stick.current = true;
    setEntries((e) => [...e, { kind: "notice", text, tone, markdown }]);
  }, []);

  // ! commands run as the user's own (WorkspaceService.RunShell), each a
  // card in the chat with Stop while it runs; the agent never sees them.
  const { runShell, stopShell, putShell } = useConversationShell({ dir: sessionDir, say, setEntries, setDraft });

  // Implements: DESK-08, DSK-114 — immediately steer the active running turn.
  const steerText = useCallback(
    async (text: string) => {
      if (!session) return;
      try {
        await sessions.steer({ workspace: sessionDir, sessionId: session.id, text });
        recordSteer(session.id, text);
      } catch (e) {
        // The turn ended as it was sent: it's recorded, and goes as the next
        // turn, with the unread ones (BL-SVC-10).
        if (reason(e) !== "STEER_TOO_LATE") return fail(e);
        if (!recordSteer(session.id, text, true)) void run(text, { accepted: true });
      }
    },
    [session, sessionDir, recordSteer, fail, run],
  );

  // Implements: DESK-08, DSK-113 — queue a follow-up prompt (with its attachments/context) while running.
  const enqueueCurrent = useCallback(
    (text: string, opts?: { plan?: boolean }) => {
      if (!session) return;
      const images = attachments.filter((a) => a.id && !a.error);
      const context = webBlocks(attachments);
      setAttachments([]);
      queue.enqueue({ text, images, context, plan: opts?.plan }, session.id);
    },
    [session, attachments, setAttachments, queue],
  );

  // Implements: DESK-08, DSK-114 — promote a queued item into an immediate sessions.steer call.
  const promoteQueued = useCallback(
    (item: QueuedPrompt) => {
      if (!session) return;
      queue.remove(item.id, session.id);
      void steerText(item.text);
    },
    [session, queue, steerText],
  );

  // Implements: DESK-08, DSK-115 — stash the current draft & attachments (Cmd/Ctrl+S) with Undo snackbar.
  const stashCurrent = useCallback(() => {
    const saved = stash.stash(draft, attachments);
    if (!saved) return;
    setDraft("");
    setAttachments([]);
    snack(t("desktop.stash.saved"), {
      action: {
        label: t("desktop.undo"),
        run: () => {
          const restored = stash.pop(saved.id);
          if (!restored) return;
          setDraft(restored.text);
          setAttachments(restored.attachments);
        },
      },
    });
  }, [stash, draft, attachments, setAttachments, snack]);

  const restoreStashed = useCallback(
    (id: string) => {
      const restored = stash.pop(id);
      if (!restored) return;
      setDraft(restored.text);
      setAttachments(restored.attachments);
    },
    [stash, setAttachments],
  );

  const submit = async (text: string) => {
    const sh = shellLine(text);
    if (sh.shell) return void runShell(sh.command);
    if (parseCommand(text) && (await execute(text))) return;
    if (!running) {
      const images = attachments.filter((a) => a.id && !a.error);
      const context = webBlocks(attachments);
      setAttachments([]);
      return run(text, { images, context });
    }
    // Implements: DESK-08, DSK-113 — while a turn runs, Enter / Queue appends to the per-session queue.
    enqueueCurrent(text);
  };

  const { taskRequests, answerTask } = useBackgroundTasks({
    dir: sessionDir,
    sessionId: session?.id,
    visible,
    running,
    continueOn: prefs.task_continue,
    latestRunning,
    run,
    setEntries,
    scroller,
    fail,
  });

  useEffect(() => {
    if (pending || taskRequests.length) requestAnimationFrame(() => pendingRef.current?.firstElementChild?.scrollIntoView({ block: "nearest" }));
  }, [pending, taskRequests.length]);

  const decide = async (decision: Decision) => {
    if (pending?.kind !== "approval" || !session) return;
    const requestId = pending.req.requestId;
    dropSessionWait(session.id, requestId);
    await sessions.approve({ workspace: sessionDir, requestId, decision }).catch(fail);
  };

  const answer = async (text: string) => {
    if (pending?.kind !== "question" || !session) return;
    const requestId = pending.q.requestId;
    dropSessionWait(session.id, requestId);
    await sessions.answer({ workspace: sessionDir, requestId, answer: text }).catch(fail);
  };

  const { newSession, newWorktreeSession, settleWorktree, load, remove, rename, updateLifecycle, rewind } = useSessionOps({
    dir,
    sessionDir,
    list,
    show,
    reload,
    refreshList,
    refreshTotal,
    fail,
    snack,
    setDeleting,
    setForceRewind,
    setSession,
    setDraft,
  });
  loadRef.current = load;

  // A /loop's firing: a command runs as typed, anything else is sent (the
  // loop skips a firing while a turn runs).
  const sendRef = useRef<(text: string) => void>(() => {});
  const execute = (
    line: string,
    overrides?: {
      running?: boolean;
      run?: (text: string, opts?: TurnOptions) => Promise<void>;
      dir?: string;
      sessionId?: string;
      sessionTitle?: string;
      images?: Attachment[];
      context?: WebBlock[];
    },
  ) =>
    executeSlashCommand(line, {
      dir: overrides?.dir ?? sessionDir,
      commands,
      running: overrides?.running ?? running,
      latestRunning,
      settings,
      sessionId: overrides?.sessionId ?? session?.id,
      sessionTitle: overrides?.sessionTitle ?? session?.title,
      projectWaiting,
      entries,
      prefs,
      updatePrefs: update,
      say,
      run: overrides?.run ?? run,
      enqueue: enqueueCurrent,
      images: overrides?.images,
      context: overrides?.context,
      sendRef,
      snack,
      onSettingsChanged,
      onOpenView,
      onReviewProject,
      onPluginNeedsTrust: (review, retry) => setPluginTrust({ review, retry }),
      onPluginStagedDiff: (res) => setPluginDiff(res),
      setDraft,
      reload,
      refreshTotal,
      refreshList,
      newSession,
      rename,
      rewind,
      addImagePath,
      clearAttachments,
    });
  sendRef.current = (text: string) => {
    if (text.startsWith("/")) void execute(text);
    else void run(text);
  };

  const executeRef = useRef(execute);
  executeRef.current = execute;
  const submitRef = useRef(submit);
  submitRef.current = submit;

  // Implements: DESK-08, DSK-113 — auto-pop next queued item when a turn completes without Stop.
  onTurnFinishedRef.current = (target, runNext) => {
    const next = queue.pop(target.id);
    if (!next) return false;
    if (parseCommand(next.text)) {
      void executeRef.current(next.text, {
        running: false,
        run: runNext,
        dir: target.worktreePath || dir,
        sessionId: target.id,
        sessionTitle: target.title,
        images: next.images,
        context: next.context,
      });
      return true;
    }
    void runNext(next.text, { images: next.images, context: next.context, plan: next.plan });
    return true;
  };

  const { myVoice, voice, voiceState, toggleVoice } = useConversationVoice({
    dir: sessionDir,
    sessionId: session?.id ?? "",
    visible,
    running,
    micId: prefs.voice_mic,
    pending,
    taskRequests,
    submitRef,
    stop,
    decide,
    answer,
    answerTask,
    setEntries,
    snack,
  });

  const { addToContextRef } = useConversationEvents({
    dir,
    sessionDir,
    visible,
    session,
    running,
    dockRef,
    showWaiting,
    load,
    newSession,
    show,
    refreshList,
    addImagePath,
    addWebDetail,
    setDraft,
    say,
    fail,
    executeRef,
    submitRef,
  });

  const shown = prefs.show_thoughts ? entries : entries.filter((e) => e.kind !== "thought");
  const answers = useMemo(() => turnAnswers(shown), [shown]);
  const empty = shown.length === 0 && !running;
  // The task list and composer: under the conversation, or in the window's
  // pinned bar (composerDock.ts) while this workspace is shown.
  const dock = (
    <div className="chat-column dock" ref={dockRef}>
      {tasks.length > 0 && <TaskList tasks={tasks} onDismiss={running ? undefined : () => setTasks([])} />}
      {myVoice && <VoiceBar conv={myVoice} onMute={voice.mute} onEnd={voice.end} />}
      <Composer
        commands={commands}
        attachments={attachments}
        onAddFiles={addFiles}
        onAddImagePath={addImagePath}
        onRemoveAttachment={removeAttachment}
        onAddData={addData}
        imagesOn={imagesOn}
        accept={acceptAttribute(accepted)}
        draft={draft}
        setDraft={setDraft}
        running={running}
        dir={sessionDir}
        onSubmit={submit}
        onSteer={(text) => void steerText(text)}
        onStop={stop}
        queued={queue.items}
        onEditQueued={(id, text) => queue.edit(id, text)}
        onMoveQueued={(id, delta) => queue.move(id, delta)}
        onRemoveQueued={(id) => queue.remove(id)}
        onPromoteQueued={promoteQueued}
        stashed={stash.items}
        onStash={stashCurrent}
        onRestoreStashed={restoreStashed}
        onRemoveStashed={(id) => stash.remove(id)}
        onClearStashed={() => stash.clear()}
        voice={<VoiceButton state={voiceState} hold={myVoice?.listen === "hold"} onToggle={toggleVoice} onHold={voice.hold} />}
      />
    </div>
  );

  const bgRuns = useRuns();
  // Implements: DESK-10, DSK-124 — include active background runs in Working sidebar grouping.
  const backgroundSessions = useMemo(() => {
    const ids = new Set<string>();
    for (const r of bgRuns) {
      if (isBackgroundRunActive(r) && r.sessionId) ids.add(r.sessionId);
    }
    return ids;
  }, [bgRuns]);
  const effectiveWaitingSessions = useMemo(() => {
    const ids = new Set<string>(waitingSessions);
    for (const r of bgRuns) {
      if (r.state === "waiting" && r.sessionId) ids.add(r.sessionId);
    }
    return ids;
  }, [waitingSessions, bgRuns]);

  // Implements: DESK-10, SES-62 — refresh session list when a snoozed session wakes on approval/question or timer expiry.
  useEffect(() => {
    if (pending && session?.lifecycle === "snoozed") {
      void refreshList();
    }
  }, [pending, session?.lifecycle, refreshList]);

  useEffect(() => {
    let earliest = Number.POSITIVE_INFINITY;
    const nowMs = Date.now();
    for (const s of list) {
      if (s.lifecycle === "snoozed" && s.snoozeUntil) {
        const wakeMs = timestampDate(s.snoozeUntil).getTime();
        if (wakeMs < earliest) earliest = wakeMs;
      }
    }
    if (!Number.isFinite(earliest)) return;
    // Cap timeout delay at 24h (well below JS 32-bit setTimeout limit).
    const delay = Math.min(Math.max(earliest - nowMs + 250, 250), 24 * 60 * 60 * 1000);
    const timer = window.setTimeout(() => void refreshList(), delay);
    return () => window.clearTimeout(timer);
  }, [list, refreshList]);

  // Where the latest turn starts: its tool groups stay open while it runs.
  const turnStart = latestTurn(shown);

  return (
    <div
      className={`chat ${dragging ? "dragging" : ""}`}
      onDragOver={(e) => {
        const types = Array.from(e.dataTransfer.types);
        const fromTree = types.includes(dragType) || treeDrag.current?.dir === dir || treeDrag.current?.dir === sessionDir;
        if (!types.includes("Files") && !fromTree) return;
        e.preventDefault();
        // Rows from the Files tree become context, not attachments (FIL-76).
        if (fromTree) e.dataTransfer.dropEffect = "link";
        else setDragging(true);
      }}
      onDragLeave={(e) => {
        if (e.currentTarget === e.target || !e.currentTarget.contains(e.relatedTarget as Node)) setDragging(false);
      }}
      onDrop={(e) => {
        e.preventDefault();
        setDragging(false);
        const rows = treeDrag.current?.dir === dir || treeDrag.current?.dir === sessionDir ? treeDrag.current.paths : null;
        const typed = e.dataTransfer.getData(dragType);
        treeDrag.current = null;
        if (rows || typed) {
          for (const path of rows ?? typed.split("\n").filter(Boolean)) addToContextRef.current({ dir: sessionDir, path });
          return;
        }
        addFiles(Array.from(e.dataTransfer.files));
      }}
    >
      {dragging && (
        <div className="drop-overlay">
          <Icon path={mdiImagePlusOutline} size="lg" />
          <span className="t-title">{t("desktop.drop")}</span>
        </div>
      )}
      <div className="chat-layout">
        <div className="chat-main">
          <SessionBar
            dir={sessionDir}
            session={session}
            list={list}
            running={running}
            runningSessions={runningSessions}
            waitingSessions={effectiveWaitingSessions}
            backgroundSessions={backgroundSessions}
            onNew={newSession}
            onNewWorktree={newWorktreeSession}
            onSettleWorktree={settleWorktree}
            onLoad={load}
            onRename={rename}
            onDelete={setDeleting}
            onUpdateLifecycle={updateLifecycle}
            expand={expand}
            reasoning={{ open: reasoningOpen, toggle: () => setReasoningOpen((o) => !o) }}
            sidebar={{
              pinned: prefs.chat_sidebar_pinned,
              toggle: () => update((p) => ({ ...p, chat_sidebar_pinned: !p.chat_sidebar_pinned })),
            }}
          />
          <div className="chat-scroll" ref={scroller} onScroll={onScroll}>
            <ShellRunContext.Provider value={putShell}>
              <div className="chat-column">
                {modelProblem && (
                  <div className="card warn row">
                    <Icon path={mdiAlertCircleOutline} />
                    <span style={{ flex: 1 }}>{t("desktop.model_unavailable", { reason: plainReason(modelProblem) })}</span>
                    <Button small onClick={onSettingsChanged}>
                      {t("desktop.model_check_again")}
                    </Button>
                    <Button small variant="tonal" onClick={() => openSettings({ section: "providers" })}>
                      {t("desktop.model_set_up")}
                    </Button>
                  </div>
                )}
                <RepoCodeNotice dir={sessionDir} />
                {projectWaiting > 0 && (
                  <div className="card warn row">
                    <Icon path={mdiAlertCircleOutline} />
                    <span style={{ flex: 1 }}>{tn("desktop.project.bar", projectWaiting)}</span>
                    <Button small onClick={onReviewProject}>
                      {t("desktop.project.review")}
                    </Button>
                  </div>
                )}
                {empty && <EmptyState dir={sessionDir} name={name} onDraft={setDraft} onSend={(text) => void submit(text)} onOpen={(id) => void load(id)} />}
                <ConversationStream
                  shown={shown}
                  running={running}
                  turnStart={turnStart}
                  dir={sessionDir}
                  sessionId={session?.id ?? ""}
                  sessionTitle={session?.title}
                  answers={answers}
                  stopShell={stopShell}
                  rewind={rewind}
                  setDraft={setDraft}
                />
                {running && !pending && (
                  <div className="working">
                    <Icon path={mdiProgressClock} className="pulse" />
                    <span className="muted">{t("desktop.working")}</span>
                  </div>
                )}
                <div className="pending" ref={pendingRef}>
                  {pending?.kind === "approval" && <ApprovalCard req={pending.req} onDecide={decide} />}
                  {pending?.kind === "question" && <QuestionCard q={pending.q} onAnswer={answer} />}
                  {taskRequests.map((r) =>
                    r.approval ? (
                      <ApprovalCard key={r.id} who={r.who} req={r.approval} autoFocus={false} onDecide={(decision) => answerTask(r, { decision })} />
                    ) : (
                      <QuestionCard key={r.id} who={r.who} q={r.question!} autoFocus={false} onAnswer={(text) => answerTask(r, { text })} />
                    ),
                  )}
                </div>
                {error && (
                  <div className="card error row">
                    <Icon path={mdiAlertCircleOutline} />
                    <span className="spacer">{error}</span>
                    <IconButton icon={mdiClose} label={t("desktop.dismiss")} small onClick={() => setError("")} />
                  </div>
                )}
              </div>
            </ShellRunContext.Provider>
          </div>
          {dockEl && visible ? createPortal(dock, dockEl) : dock}
        </div>
        {prefs.chat_sidebar_pinned && (
          <aside className="chat-sidebar" aria-label={t("desktop.chat.history")}>
            <HistoryContent
              list={list}
              current={session?.id}
              runningSessions={runningSessions}
              waitingSessions={effectiveWaitingSessions}
              backgroundSessions={backgroundSessions}
              onLoad={load}
              onDelete={setDeleting}
              onUpdateLifecycle={updateLifecycle}
              pinned={true}
              onTogglePin={() => update((p) => ({ ...p, chat_sidebar_pinned: false }))}
            />
          </aside>
        )}
      </div>
      {reasoningOpen && visible && (
        <ReasoningDrawer
          dir={sessionDir}
          sessionId={session?.id ?? ""}
          running={running}
          activity={changes}
          live={liveThought(entries, running)}
          onShowInChat={(turn) => {
            setReasoningOpen(false);
            requestAnimationFrame(() => showPrompt(scroller.current, turn));
          }}
          onClose={() => setReasoningOpen(false)}
        />
      )}
      {deleting && <DeleteSessionsDialog deleting={deleting} onCancel={() => setDeleting(null)} onConfirm={(l) => void remove(l)} />}
      {forceRewind && (
        <ForceRewindDialog
          conflict={forceRewind}
          onCancel={() => setForceRewind(null)}
          onForce={(index, mode) => {
            setForceRewind(null);
            void rewind(index, mode, true);
          }}
        />
      )}
      {pluginTrust && (
        <PluginTrustDialog
          review={pluginTrust.review}
          workspace={sessionDir}
          runMode
          onDone={(outcome) => {
            const retry = pluginTrust.retry;
            setPluginTrust(null);
            if (outcome === "trusted") {
              void retry().catch((e) => say(message(e), "error"));
            }
          }}
        />
      )}
      {pluginDiff && (
        <PluginDiffDialog
          workspace={sessionDir}
          result={pluginDiff}
          onUsePrompt={(prompt) => setDraft(prompt)}
          onClose={({ applied, response }) => {
            const cur = pluginDiff;
            setPluginDiff(null);
            if (!applied) return;
            filesTouched({ dir: sessionDir });
            if (cur.stdout.trim()) say(cur.stdout.trim());
            else if (cur.message.trim()) say(cur.message.trim());
            if (response?.reloadedSummary) {
              say(t("desktop.plugin.reloaded", { summary: response.reloadedSummary }));
              onSettingsChanged();
            }
          }}
        />
      )}
    </div>
  );
}
