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

import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { sessions, workspaces } from "../api";
import { message, reason } from "../errors";
import { filesTouched, showView } from "../events";
import type { SessionInfo } from "../gen/blitz/v1/session_pb";
import { PullOutcome } from "../gen/blitz/v1/workspace_pb";
import { chatTitle } from "../HistoryMenu";
import { t, tn } from "../i18n";
import type { SettleWorktreeOptions } from "./SessionChrome";

/** Manages session actions: new, new worktree, settle worktree, load, delete, rename, rewind. */
// Implements: DESK-07, DSK-110, DSK-111, DSK-112
export function useSessionOps({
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
}: {
  dir: string;
  sessionDir: string;
  list: SessionInfo[];
  show: (s: SessionInfo) => void;
  reload: () => Promise<void>;
  refreshList: () => Promise<void>;
  refreshTotal: () => Promise<void>;
  fail: (e: unknown) => void;
  snack: (msg: string, opts?: { error?: boolean }) => void;
  setDeleting: (l: SessionInfo[] | null) => void;
  setForceRewind: (fr: { index: number; mode: string; error: string } | null) => void;
  setSession: React.Dispatch<React.SetStateAction<SessionInfo | undefined>>;
  setDraft: (d: string) => void;
}) {
  const newSession = async () => {
    try {
      show((await sessions.newSession({ workspace: dir })).session!);
      await refreshList();
    } catch (e) {
      fail(e);
    }
  };

  const newWorktreeSession = async (name?: string, baseRef?: string) => {
    try {
      const s = (
        await sessions.newSession({
          workspace: dir,
          worktree: true,
          worktreeName: name ?? "",
          worktreeRef: baseRef ?? "",
        })
      ).session!;
      show(s);
      await refreshList();
    } catch (e) {
      fail(e);
    }
  };

  const settleWorktree = async (name: string, opts?: SettleWorktreeOptions) => {
    const branch = opts?.branch || `blitz/${name}`;
    try {
      if (opts?.merge) {
        const res = await workspaces.mergeBranch({ workspace: dir, branch });
        filesTouched({ dir });
        if (res.outcome === PullOutcome.CONFLICTS) {
          snack(t("desktop.chat.worktree_merge_conflicts", { branch }), { error: true });
          showView({ dir, view: "changes", source: "git" });
          return;
        }
      }
      await workspaces.settleWorktree({ workspace: dir, name, deleteBranch: !!opts?.deleteBranch });
      filesTouched({ dir });
      snack(opts?.merge ? t("desktop.chat.worktree_merged_settled", { branch, name }) : t("desktop.chat.worktree_settled", { name }));
      // Return focus to the main checkout session now that the worktree is removed.
      const main = (await sessions.getActiveSession({ workspace: dir })).session;
      show(main ?? (await sessions.newSession({ workspace: dir })).session!);
      await refreshList();
    } catch (e) {
      snack(message(e), { error: true });
    }
  };

  const load = async (id: string) => {
    const target = list.find((s) => s.id === id);
    const targetDir = target?.worktreePath || dir;
    try {
      let loaded: SessionInfo;
      try {
        loaded = (await sessions.loadSession({ workspace: targetDir, ref: id })).session!;
      } catch (e) {
        if (targetDir === dir) throw e;
        // Fallback if the worktree folder was already settled/removed on disk.
        loaded = (await sessions.loadSession({ workspace: dir, ref: id })).session!;
      }
      show(loaded);
      await refreshList();
    } catch (e) {
      fail(e);
    }
  };

  const remove = async (targets: SessionInfo[]) => {
    setDeleting(null);
    let done = 0;
    const failed: string[] = [];
    for (const s of targets) {
      try {
        await sessions.deleteSession({ workspace: dir, sessionId: s.id });
        done++;
      } catch (e) {
        failed.push(`${chatTitle(s)}: ${message(e)}`);
      }
    }
    const deleted = done === 0 ? "" : done === 1 && targets.length === 1 ? t("desktop.chat.deleted", { title: chatTitle(targets[0]) }) : tn("desktop.chat.deleted_n", done);
    if (failed.length) snack([deleted, tn("desktop.chat.delete_failed", failed.length, { reason: failed.join("; ") })].filter(Boolean).join(". "), { error: true });
    else snack(deleted);
    await refreshList();
  };

  const rename = async (title: string) => {
    try {
      setSession((await sessions.renameSession({ workspace: sessionDir, title })).session);
      await refreshList();
    } catch (e) {
      fail(e);
    }
  };

  // Implements: DESK-10, SES-62, SES-63, DSK-124
  const updateLifecycle = async (
    target: SessionInfo,
    upd: { pinned?: boolean; lifecycle?: "" | "snoozed" | "settled"; snoozeUntil?: Date },
  ) => {
    try {
      const res = await sessions.updateSessionLifecycle({
        workspace: dir,
        sessionId: target.id,
        pinned: upd.pinned,
        lifecycle: upd.lifecycle,
        snoozeUntil: upd.snoozeUntil ? timestampFromDate(upd.snoozeUntil) : undefined,
      });
      if (res.session) {
        const updated = res.session;
        setSession((cur) =>
          cur && cur.id === updated.id
            ? { ...cur, pinned: updated.pinned, lifecycle: updated.lifecycle, snoozeUntil: updated.snoozeUntil }
            : cur,
        );
      }
      await refreshList();
    } catch (e) {
      snack(message(e), { error: true });
    }
  };

  const rewind = async (index: number, mode: string, force = false) => {
    try {
      const res = await sessions.rewind({ workspace: sessionDir, index, mode, force });
      if (mode === "both" || mode === "conversation") {
        await reload();
        setDraft(res.prompt);
      }
      const files = res.restored.length ? tn("desktop.rewind.restored", res.restored.length) : "";
      if (mode.startsWith("summarize")) {
        const c = res.compacted;
        snack(t("desktop.compacted", { events: c?.eventsCompacted ?? 0, chars: c?.summaryChars ?? 0 }));
        void refreshTotal();
      } else snack(mode === "code" ? t("desktop.rewind.code_done", { files }) : t("desktop.rewind.done", { files }));
    } catch (e) {
      if (reason(e) === "UNDO_CONFLICT") setForceRewind({ index, mode, error: message(e) });
      else snack(message(e), { error: true });
    }
  };

  return { newSession, newWorktreeSession, settleWorktree, load, remove, rename, updateLifecycle, rewind };
}
