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

import { useEffect, useState } from "react";
import {
  mdiAlertCircleOutline,
  mdiArrowCollapse,
  mdiArrowExpand,
  mdiCheckCircleOutline,
  mdiChevronDown,
  mdiDeleteOutline,
  mdiGraphOutline,
  mdiPencilOutline,
  mdiPlus,
  mdiSourceBranch,
  mdiSourceBranchPlus,
  mdiSourceMerge,
} from "@mdi/js";
import { Button, Dialog, Field, Icon, IconButton, Menu, type MenuEntry } from "@blitz/webui";
import { workspaces } from "../api";
import { setupCommand } from "../events";
import type { SessionInfo } from "../gen/blitz/v1/session_pb";
import type { GetSuggestionsResponse } from "../gen/blitz/v1/workspace_pb";
import { chatTitle, HistoryMenu, type LifecycleChange } from "../HistoryMenu";
import { t, tn } from "../i18n";
import { PullRequestControl } from "../PullRequestControl";
import { pollMs, shouldPoll, welcomeTiles, type TileAction } from "../suggestions";

/** Options for settling a worktree session from the session header menu (Implements: DESK-07, DSK-112). */
export interface SettleWorktreeOptions {
  /** Merge the worktree branch into the parent checkout before settling. */
  merge?: boolean;
  /** Delete the blitz/<name> branch after worktree removal if merged. */
  deleteBranch?: boolean;
  /** Branch name of the worktree (defaults to blitz/<name>). */
  branch?: string;
}

/** The chat's bar: its title (renamed in place), worktree badge/settle menu, Reasoning, History, split New chat / New worktree chat, and expand. */
// Implements: DESK-07, DSK-110, DSK-111, DSK-112
export function SessionBar({
  dir,
  session,
  list,
  running,
  runningSessions,
  waitingSessions,
  backgroundSessions,
  onNew,
  onNewWorktree,
  onSettleWorktree,
  onLoad,
  onRename,
  onDelete,
  onUpdateLifecycle,
  expand,
  reasoning,
  sidebar,
}: {
  /** Effective workspace or worktree directory (for worktree PR status/creation; Implements: DESK-09, DSK-121, DSK-122). */
  dir?: string;
  session?: SessionInfo;
  list: SessionInfo[];
  running: boolean;
  /** Sessions currently running a turn in the workspace (Implements: DESK-07, DSK-111). */
  runningSessions?: ReadonlySet<string>;
  /** Sessions currently waiting for user approval or question input. */
  waitingSessions?: ReadonlySet<string>;
  /** Sessions with an active background run (Implements: DESK-10, DSK-124). */
  backgroundSessions?: ReadonlySet<string>;
  onNew: () => void;
  /** Starts a new session in an isolated git worktree (Implements: DESK-07, DSK-110). */
  onNewWorktree?: (name?: string, baseRef?: string) => void | Promise<void>;
  /** Settles (and optionally merges) the active worktree (Implements: DESK-07, DSK-112). */
  onSettleWorktree?: (name: string, opts?: SettleWorktreeOptions) => void | Promise<void>;
  onLoad: (id: string) => void;
  onRename: (t: string) => void;
  onDelete: (s: SessionInfo[]) => void;
  /** Updates a session's lifecycle state (pin/snooze/settle; Implements: DESK-10, SES-62, SES-63, DSK-124). */
  onUpdateLifecycle?: (s: SessionInfo, change: LifecycleChange) => void | Promise<void>;
  expand?: { expanded: boolean; toggle: () => void };
  /** The Reasoning view's button (spec_066_reasoning): shown, and its toggle. */
  reasoning?: { open: boolean; toggle: () => void };
  /** The pinnable history sidebar state and toggle (Issue #121). */
  sidebar?: { pinned: boolean; toggle: () => void };
}) {
  const [editing, setEditing] = useState(false);
  const [title, setTitle] = useState("");
  const [wtDialog, setWtDialog] = useState(false);
  const [settling, setSettling] = useState(false);
  const untitled = session?.title ? "" : t("desktop.chat.new");
  const commit = () => {
    setEditing(false);
    const next = title.trim();
    if (next && next !== session?.title) onRename(next);
  };

  const wtName = session?.worktree ?? "";
  const wtBranch = session?.worktreeBranch || (wtName ? `blitz/${wtName}` : "");
  const wtPath = session?.worktreePath ?? "";
  const runSettle = async (opts: SettleWorktreeOptions) => {
    if (!wtName || !onSettleWorktree) return;
    setSettling(true);
    try {
      await onSettleWorktree(wtName, { ...opts, branch: wtBranch });
    } finally {
      setSettling(false);
    }
  };

  const newChatItems: MenuEntry[] = [
    { label: t("desktop.chat.new"), icon: mdiPlus, onSelect: onNew },
    ...(onNewWorktree
      ? [
          {
            label: t("desktop.chat.new_worktree"),
            detail: t("desktop.chat.new_worktree_detail"),
            icon: mdiSourceBranchPlus,
            onSelect: () => void onNewWorktree(),
          },
          {
            label: t("desktop.chat.new_worktree_custom"),
            icon: mdiSourceBranch,
            onSelect: () => setWtDialog(true),
          },
        ]
      : []),
  ];

  const worktreeMenuItems: MenuEntry[] = wtName
    ? [
        { heading: wtPath || wtBranch },
        ...(running ? [{ heading: t("desktop.chat.worktree_running") }] : []),
        {
          label: t("desktop.chat.worktree_merge_settle"),
          detail: t("desktop.chat.worktree_merge_settle_detail", { branch: wtBranch }),
          icon: mdiSourceMerge,
          disabled: running || settling || !onSettleWorktree,
          onSelect: () => void runSettle({ merge: true, deleteBranch: true }),
        },
        {
          label: t("desktop.chat.worktree_settle"),
          detail: t("desktop.chat.worktree_settle_detail", { branch: wtBranch }),
          icon: mdiCheckCircleOutline,
          disabled: running || settling || !onSettleWorktree,
          onSelect: () => void runSettle({ merge: false, deleteBranch: false }),
        },
        {
          label: t("desktop.chat.worktree_settle_delete"),
          detail: t("desktop.chat.worktree_settle_delete_detail", { branch: wtBranch }),
          icon: mdiDeleteOutline,
          danger: true,
          disabled: running || settling || !onSettleWorktree,
          onSelect: () => void runSettle({ merge: false, deleteBranch: true }),
        },
      ]
    : [];

  return (
    <div className="session-bar chat-column">
      {editing ? (
        <input
          className="input session-title-input"
          autoFocus
          value={title}
          maxLength={80}
          onChange={(e) => setTitle(e.target.value)}
          onBlur={commit}
          onKeyDown={(e) => {
            if (e.key === "Enter") commit();
            if (e.key === "Escape") setEditing(false);
          }}
        />
      ) : (
        <button
          className="session-title"
          title={t("desktop.chat.rename")}
          onClick={() => {
            setTitle(session?.title ?? "");
            setEditing(true);
          }}
        >
          <span className="t-title ellipsis">{session?.title || untitled}</span>
          <Icon path={mdiPencilOutline} size="sm" className="title-edit" />
        </button>
      )}
      {wtBranch && (
        <Menu
          placement="down start"
          className="wide-menu"
          trigger={(p) => (
            <button
              type="button"
              className="worktree-badge t-label-sm"
              title={wtPath ? `${t("desktop.chat.worktree_badge", { branch: wtBranch })} · ${wtPath}` : t("desktop.chat.worktree_badge", { branch: wtBranch })}
              aria-label={t("desktop.chat.worktree_actions")}
              {...p}
            >
              <Icon path={mdiSourceBranch} size="sm" />
              <span className="ellipsis">{wtBranch}</span>
              <Icon path={mdiChevronDown} size="sm" />
            </button>
          )}
          items={worktreeMenuItems}
        />
      )}
      {/* Implements: DESK-09, DSK-121, DSK-122, DSK-123 — PR creation or PR #N status badge on worktree branches. */}
      {wtBranch && dir && (
        <PullRequestControl dir={dir} sessionId={session?.id} initialWatch={Boolean(session?.watchPr)} compact />
      )}
      <span className="spacer" />
      {expand && (
        <IconButton
          icon={expand.expanded ? mdiArrowCollapse : mdiArrowExpand}
          label={t(expand.expanded ? "desktop.chat.shrink" : "desktop.chat.expand")}
          selected={expand.expanded}
          onClick={expand.toggle}
        />
      )}
      {reasoning && <IconButton icon={mdiGraphOutline} label={t("desktop.reasoning.open")} selected={reasoning.open} disabled={!session} onClick={reasoning.toggle} />}
      <HistoryMenu
        list={list}
        current={session?.id}
        runningSessions={runningSessions}
        waitingSessions={waitingSessions}
        backgroundSessions={backgroundSessions}
        onLoad={onLoad}
        onDelete={onDelete}
        onUpdateLifecycle={onUpdateLifecycle}
        pinned={sidebar?.pinned}
        onTogglePin={sidebar?.toggle}
      />
      {onNewWorktree ? (
        <span className="session-new-split">
          <IconButton icon={mdiPlus} label={t("desktop.chat.new")} variant="filled" className="split-primary" onClick={onNew} />
          <Menu
            placement="down end"
            className="wide-menu"
            trigger={(p) => (
              <button type="button" className="icon-btn filled split-trigger" aria-label={t("desktop.chat.new_menu")} title={t("desktop.chat.new_menu")} {...p}>
                <Icon path={mdiChevronDown} size="sm" />
              </button>
            )}
            items={newChatItems}
          />
        </span>
      ) : (
        <IconButton icon={mdiPlus} label={t("desktop.chat.new")} variant="filled" onClick={onNew} />
      )}
      {wtDialog && onNewWorktree && (
        <NewWorktreeDialog
          onCancel={() => setWtDialog(false)}
          onCreate={(name, baseRef) => {
            setWtDialog(false);
            void onNewWorktree(name, baseRef);
          }}
        />
      )}
    </div>
  );
}

/** Dialog for creating a worktree chat with optional custom name and base ref (Implements: DESK-07, DSK-110). */
export function NewWorktreeDialog({
  onCancel,
  onCreate,
}: {
  onCancel: () => void;
  onCreate: (name?: string, baseRef?: string) => void;
}) {
  const [name, setName] = useState("");
  const [baseRef, setBaseRef] = useState("");
  const submit = () => onCreate(name.trim() || undefined, baseRef.trim() || undefined);
  return (
    <Dialog
      title={t("desktop.chat.new_worktree_title")}
      icon={mdiSourceBranchPlus}
      onClose={onCancel}
      footer={
        <>
          <Button onClick={onCancel}>{t("desktop.cancel")}</Button>
          <Button variant="filled" icon={mdiSourceBranchPlus} onClick={submit}>
            {t("desktop.chat.worktree_create")}
          </Button>
        </>
      }
    >
      <div className="column">
        <Field label={t("desktop.chat.worktree_name")} supporting={t("desktop.chat.worktree_name_hint")}>
          {(id) => (
            <input
              id={id}
              className="input"
              autoFocus
              value={name}
              onChange={(e) => setName(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && submit()}
            />
          )}
        </Field>
        <Field label={t("desktop.chat.worktree_ref")} supporting={t("desktop.chat.worktree_ref_hint")}>
          {(id) => (
            <input
              id={id}
              className="input"
              value={baseRef}
              onChange={(e) => setBaseRef(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && submit()}
            />
          )}
        </Field>
      </div>
    </Dialog>
  );
}

/**
 * The welcome screen: the workspace's suggestions (GetSuggestions), asked
 * for again while a model writes ideas from the recent conversations, or
 * the canned tiles when there are none.
 */
export function EmptyState({ dir, name, onDraft, onSend, onOpen }: { dir: string; name: string; onDraft: (t: string) => void; onSend: (t: string) => void; onOpen: (id: string) => void }) {
  const [res, setRes] = useState<{ r?: GetSuggestionsResponse; learning: boolean } | null>(null);
  useEffect(() => {
    let attempts = 0;
    let timer = 0;
    let gone = false;
    const ask = async () => {
      let r: GetSuggestionsResponse | undefined;
      try {
        r = await workspaces.getSuggestions({ workspace: dir });
      } catch {
        // the canned tiles, or what came before, will do
        if (!gone) setRes((was) => ({ r: was?.r, learning: false }));
        return;
      }
      if (gone) return;
      const again = shouldPoll(r, attempts);
      setRes({ r, learning: again });
      if (again) {
        attempts++;
        timer = window.setTimeout(ask, pollMs);
      }
    };
    setRes(null);
    void ask();
    return () => {
      gone = true;
      window.clearTimeout(timer);
    };
  }, [dir]);
  const choose = (a: TileAction) => {
    if (a.type === "setup") onSend(setupCommand);
    else if (a.type === "session") onOpen(a.id);
    else if (a.type === "send") onSend(a.prompt);
    else onDraft(a.text);
  };
  return (
    <div className="empty">
      <h2 className="t-display gradient-text">{t("desktop.empty.title", { name })}</h2>
      {res && (
        <div className="suggestions">
          {welcomeTiles(res.r).map((s) => (
            <button key={s.key} className={`suggestion ${s.highlight ? "highlight" : ""}`} title={s.detail} onClick={() => choose(s.action)}>
              <Icon path={s.icon} />
              <span>{s.text}</span>
              {s.highlight && s.detail && <span className="t-body-sm suggestion-detail">{s.detail}</span>}
            </button>
          ))}
        </div>
      )}
      {res?.learning && <p className="t-body-sm muted suggestions-learning">{t("desktop.suggest.learning")}</p>}
    </div>
  );
}

/** Confirmation dialog for deleting one or more saved chat sessions. */
export function DeleteSessionsDialog({
  deleting,
  onCancel,
  onConfirm,
}: {
  deleting: SessionInfo[];
  onCancel: () => void;
  onConfirm: (list: SessionInfo[]) => void;
}) {
  return (
    <Dialog
      title={deleting.length === 1 ? t("desktop.chat.delete_title", { title: chatTitle(deleting[0]) }) : tn("desktop.chat.delete_n_title", deleting.length)}
      icon={mdiDeleteOutline}
      onClose={onCancel}
      footer={
        <>
          <Button onClick={onCancel}>{t("desktop.cancel")}</Button>
          <Button variant="filled" danger onClick={() => onConfirm(deleting)}>
            {deleting.length === 1 ? t("desktop.chat.delete") : tn("desktop.chat.delete_n", deleting.length)}
          </Button>
        </>
      }
    >
      <p>{deleting.length === 1 ? t("desktop.chat.delete_body") : tn("desktop.chat.delete_n_body", deleting.length)}</p>
      {deleting.length > 1 && (
        <ul className="delete-list t-body-sm">
          {deleting.map((s) => (
            <li key={s.id}>{chatTitle(s)}</li>
          ))}
        </ul>
      )}
    </Dialog>
  );
}

/** Confirmation dialog when rewinding files hits an undo conflict on disk. */
export function ForceRewindDialog({
  conflict,
  onCancel,
  onForce,
}: {
  conflict: { index: number; mode: string; error: string };
  onCancel: () => void;
  onForce: (index: number, mode: string) => void;
}) {
  return (
    <Dialog
      title={t("desktop.conflict.title")}
      icon={mdiAlertCircleOutline}
      onClose={onCancel}
      footer={
        <>
          <Button onClick={onCancel}>{t("desktop.conflict.keep")}</Button>
          <Button variant="filled" danger onClick={() => onForce(conflict.index, conflict.mode)}>
            {t("desktop.overwrite")}
          </Button>
        </>
      }
    >
      <p className="muted">{conflict.error}</p>
      <p className="muted">{t("desktop.rewind.overwrite_body")}</p>
    </Dialog>
  );
}
