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

// Implements: DESK-03, DESK-09, SRV-07, DSK-118, DSK-119, DSK-121, DSK-122, DSK-123

import { useEffect, useRef, useState } from "react";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import {
  mdiCheck,
  mdiChevronDown,
  mdiChevronUp,
  mdiClose,
  mdiFileCompare,
  mdiFilterOutline,
  mdiHistory,
  mdiMagnify,
  mdiPlusBoxMultipleOutline,
  mdiRefresh,
  mdiSourceBranch,
  mdiSourceBranchPlus,
  mdiSourceCommit,
  mdiSourceMerge,
  mdiUndoVariant,
} from "@mdi/js";
import { Button, Icon, IconButton, Menu, Segmented, useSnackbar, type MenuEntry } from "@blitz/webui";
import { workspaces } from "./api";
import { BranchMenu } from "./Branches";
import { message } from "./errors";
import type { FileRevision } from "./gen/blitz/v1/file_pb";
import type { Branch, Checkpoint, GetGitStatusResponse } from "./gen/blitz/v1/workspace_pb";
import { inProgress } from "./gitRemote";
import { language, t, tn } from "./i18n";
import { includeAll } from "./includeAll";
import { PullRequestControl } from "./PullRequestControl";
import { RemoteButtons } from "./RemoteSync";
import type { FileDiff } from "./turns";

/** What the Changes view shows: session, uncommitted git, branch vs. base, or recent commits (DESK-03, DSK-118). */
export type ChangesSource = "session" | "git" | "branch" | "commits";

/** Base branch selector pill for "branch" diff scope (Implements: DESK-03, DSK-118). */
function BaseBranchMenu({
  dir,
  baseRef,
  resolvedBase,
  onSelect,
}: {
  dir: string;
  baseRef: string;
  resolvedBase: string;
  onSelect: (ref: string) => void;
}) {
  const snack = useSnackbar();
  const [branches, setBranches] = useState<Branch[] | null>(null);

  const load = () => {
    workspaces
      .listBranches({ workspace: dir })
      .then((r) => setBranches(r.branches))
      .catch((e) => {
        setBranches([]);
        snack(message(e), { error: true });
      });
  };

  const local = (branches ?? []).filter((b) => !b.remote);
  const remote = (branches ?? []).filter((b) => b.remote);
  const row = (b: Branch): MenuEntry => ({
    label: b.name,
    detail: b.subject,
    icon: baseRef === b.name ? mdiCheck : mdiSourceBranch,
    on: baseRef === b.name,
    onSelect: () => onSelect(b.name),
  });
  const autoLabel = resolvedBase ? t("desktop.changes.base_auto", { ref: resolvedBase }) : t("desktop.changes.base_auto_plain");
  const items: MenuEntry[] = [
    { label: autoLabel, icon: baseRef === "" ? mdiCheck : mdiSourceBranch, on: baseRef === "", onSelect: () => onSelect("") },
    "divider",
    { heading: t("desktop.git.branches_local") },
    ...(branches === null ? [{ label: t("desktop.loading"), disabled: true, onSelect: () => {} }] : local.map(row)),
    ...(remote.length > 0 ? [{ heading: t("desktop.git.branches_remote") }, ...remote.map(row)] : []),
  ];

  const shown = baseRef || resolvedBase || "…";
  return (
    <Menu
      className="branch-menu"
      items={items}
      trigger={({ onClick, ...aria }) => (
        <Button
          variant="outlined"
          small
          icon={mdiSourceMerge}
          title={t("desktop.changes.base_select")}
          aria-label={t("desktop.changes.base_ref", { ref: shown })}
          {...aria}
          onClick={() => {
            if (!aria["aria-expanded"]) load();
            onClick();
          }}
        >
          <span className="ellipsis branch-name">{t("desktop.changes.base_ref", { ref: shown })}</span>
          <Icon path={mdiChevronDown} size="sm" />
        </Button>
      )}
    />
  );
}

/** In-diff find bar activated by Mod+F or toolbar button (Implements: DESK-03, DSK-119). */
export function DiffFindBar({
  query,
  onQuery,
  matchIndex,
  totalMatches,
  onStep,
  filterMatches,
  onToggleFilter,
  focusTick,
  onClose,
}: {
  query: string;
  onQuery: (q: string) => void;
  matchIndex: number;
  totalMatches: number;
  onStep: (delta: number) => void;
  filterMatches: boolean;
  onToggleFilter: () => void;
  focusTick: number;
  onClose: () => void;
}) {
  const inputRef = useRef<HTMLInputElement>(null);
  useEffect(() => {
    inputRef.current?.focus();
    inputRef.current?.select();
  }, [focusTick]);

  return (
    <div className="find-bar diff-find-bar" role="search">
      <Icon path={mdiMagnify} size="sm" />
      <input
        ref={inputRef}
        value={query}
        aria-label={t("desktop.changes.find_diff")}
        placeholder={t("desktop.changes.find_diff")}
        spellCheck={false}
        onChange={(e) => onQuery(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            onStep(e.shiftKey ? -1 : 1);
          } else if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            onClose();
          }
        }}
      />
      <span className="find-count muted" aria-live="polite">
        {query.trim() ? (totalMatches ? t("desktop.files.find_count", { n: matchIndex + 1, total: totalMatches }) : t("desktop.files.find_none")) : ""}
      </span>
      <IconButton icon={mdiFilterOutline} label={t("desktop.changes.filter_matches")} small selected={filterMatches} onClick={onToggleFilter} />
      <IconButton icon={mdiChevronUp} label={t("desktop.files.find_previous")} small disabled={!totalMatches} onClick={() => onStep(-1)} />
      <IconButton icon={mdiChevronDown} label={t("desktop.files.find_next")} small disabled={!totalMatches} onClick={() => onStep(1)} />
      <IconButton icon={mdiClose} label={t("desktop.close")} small onClick={onClose} />
    </div>
  );
}

/** Props for the Changes view header toolbar. */
export interface ChangesToolbarProps {
  dir: string;
  source: ChangesSource;
  onSource: (s: ChangesSource) => void;
  fileCount: number;
  totals: { added: number; removed: number };
  findOpen: boolean;
  onOpenFind: () => void;
  advanced: boolean;
  onRefresh: () => void;
  git?: GetGitStatusResponse;
  onGitStatus: (g: GetGitStatusResponse) => void;
  baseRef: string;
  resolvedBase: string;
  onBaseRef: (ref: string) => void;
  sessionId: string;
  watchPr: boolean;
  prTick: number;
  hasCheckpoints: boolean;
  onCommitOpen: () => void;
  onUndo: () => void;
}

/** Top toolbar of the Changes view with 4-scope switcher, diff find, git/PR controls, and undo. */
export function ChangesToolbar(props: ChangesToolbarProps) {
  const snack = useSnackbar();
  const { dir, source, onSource, fileCount, totals, git } = props;
  const stageAll = () =>
    void includeAll(dir).then(
      () => (snack(t("desktop.commit.included_all")), props.onRefresh()),
      (e: unknown) => snack(message(e), { error: true }),
    );

  return (
    <div className="changes-toolbar">
      {/* Implements: DESK-03, DSK-118 — 4-scope switcher visible in standard mode. */}
      <Segmented<ChangesSource>
        label={t("desktop.changes.shown")}
        small
        value={source}
        onChange={onSource}
        options={[
          { value: "session", label: t("desktop.changes.session"), icon: mdiFileCompare },
          { value: "git", label: t("desktop.changes.uncommitted"), icon: mdiSourceBranch },
          { value: "branch", label: t("desktop.changes.branch"), icon: mdiSourceMerge },
          { value: "commits", label: t("desktop.changes.commits"), icon: mdiHistory },
        ]}
      />
      {fileCount > 0 && (
        <span className="t-body-sm muted">
          {tn("desktop.changes.count", fileCount)} · <span className="add-count">+{totals.added}</span> <span className="del-count">−{totals.removed}</span>
        </span>
      )}
      <span className="spacer" />
      <IconButton icon={mdiMagnify} label={t("desktop.changes.find_diff")} small selected={props.findOpen} onClick={props.onOpenFind} />
      {props.advanced && <IconButton icon={mdiRefresh} label={t("desktop.refresh")} onClick={props.onRefresh} />}
      {(source === "git" || source === "branch") && git?.repo && <BranchMenu dir={dir} git={git} onChanged={props.onRefresh} />}
      {source === "branch" && git?.repo && (
        <BaseBranchMenu dir={dir} baseRef={props.baseRef} resolvedBase={props.resolvedBase} onSelect={props.onBaseRef} />
      )}
      {/* Implements: DESK-09, SRV-07, DSK-121, DSK-122, DSK-123 — Create PR button or PR #N badge with CI & Watch PR toggle. */}
      {(source === "git" || source === "branch") && git?.repo && (
        <PullRequestControl dir={dir} sessionId={props.sessionId} baseRef={props.baseRef || props.resolvedBase} initialWatch={props.watchPr} refreshTick={props.prTick} />
      )}
      {source === "git" && git?.repo && git.remote && <RemoteButtons dir={dir} git={git} onStatus={props.onGitStatus} onChanged={props.onRefresh} />}
      {source === "git" && git?.repo && (
        <Button small icon={mdiPlusBoxMultipleOutline} disabled={git.changed === 0} onClick={stageAll}>
          {t("desktop.commit.stage_all")}
        </Button>
      )}
      {source === "git" && git?.repo && (
        <Button variant="tonal" small icon={mdiSourceCommit} disabled={inProgress(git) && git.conflicts.length > 0} onClick={props.onCommitOpen}>
          {t("desktop.commit.open")}
        </Button>
      )}
      <Button variant="tonal" small icon={mdiUndoVariant} disabled={!props.hasCheckpoints} onClick={props.onUndo}>
        {t("desktop.changes.undo_last")}
      </Button>
    </div>
  );
}

function CommitsSidebarList({
  commits,
  selectedCommit,
  onSelectCommit,
}: {
  commits: FileRevision[] | null;
  selectedCommit: string;
  onSelectCommit: (c: string) => void;
}) {
  return (
    <>
      <div className="t-label muted side-label">{t("desktop.changes.commits_list")}</div>
      {commits?.length === 0 && <p className="muted t-body-sm">{t("desktop.changes.none_commits")}</p>}
      <div className="list" role="listbox" aria-label={t("desktop.changes.commits_list")}>
        {commits?.map((c) => (
          <button
            key={c.commit}
            type="button"
            role="option"
            aria-selected={c.commit === selectedCommit}
            className={`list-item file-item commit-item ${c.commit === selectedCommit ? "active" : ""}`}
            onClick={() => onSelectCommit(c.commit)}
            title={c.subject}
          >
            <span className="lines">
              <span className="ellipsis">{c.subject}</span>
              <small className="ellipsis muted">
                <code className="mono">{c.short}</code> · {c.author}
              </small>
            </span>
            <span className="trailing t-body-sm">
              <span className="add-count">+{c.added}</span>
              <span className="del-count">−{c.removed}</span>
            </span>
          </button>
        ))}
      </div>
    </>
  );
}

function FilesSidebarList({
  source,
  files,
  selected,
  onSelect,
  conflicted,
  emptyMessage,
  checkpoints,
}: {
  source: ChangesSource;
  files: FileDiff[] | null;
  selected: string;
  onSelect: (path: string) => void;
  conflicted: Set<string>;
  emptyMessage: string;
  checkpoints: Checkpoint[];
}) {
  return (
    <>
      <div className="t-label muted side-label">{t("desktop.changes.files")}</div>
      {files?.length === 0 && <p className="muted t-body-sm">{emptyMessage}</p>}
      <div className="list">
        {files?.map((f) => (
          <button
            key={f.path}
            type="button"
            className={`list-item file-item ${f.path === selected ? "active" : ""} ${conflicted.has(f.path) ? "conflicted" : ""}`}
            onClick={() => onSelect(f.path)}
            title={conflicted.has(f.path) ? `${f.path} · ${t("desktop.git.conflict")}` : f.path}
          >
            <span className="lines">
              <span className="ellipsis mono">{f.path.split("/").pop()}</span>
              <small className="ellipsis">{f.path}</small>
            </span>
            <span className="trailing t-body-sm">
              {conflicted.has(f.path) && <span className="conflict-chip">{t("desktop.git.conflict")}</span>}
              <span className="add-count">+{f.added}</span>
              <span className="del-count">−{f.removed}</span>
            </span>
          </button>
        ))}
      </div>
      {source === "session" && checkpoints.length > 0 && (
        <>
          <div className="t-label muted side-label">{t("desktop.changes.turns")}</div>
          <ul className="timeline">
            {checkpoints.map((c) => (
              <li key={c.id}>
                <span className="ellipsis">{c.label}</span>
                <small className="muted">
                  {c.time && timestampDate(c.time).toLocaleTimeString(language())} · {tn("desktop.changes.count", c.files.length)}
                </small>
              </li>
            ))}
          </ul>
        </>
      )}
    </>
  );
}

/** Props for the Changes sidebar showing either commits or changed files and checkpoints. */
export interface ChangesSidebarProps {
  source: ChangesSource;
  commits: FileRevision[] | null;
  selectedCommit: string;
  onSelectCommit: (c: string) => void;
  files: FileDiff[] | null;
  selected: string;
  onSelect: (path: string) => void;
  conflicted: Set<string>;
  emptyMessage: string;
  checkpoints: Checkpoint[];
}

/** Sidebar listing commits (in commits scope) or changed files and session checkpoints. */
export function ChangesSidebar(props: ChangesSidebarProps) {
  return (
    <aside className="changes-side">
      {props.source === "commits" ? (
        <CommitsSidebarList commits={props.commits} selectedCommit={props.selectedCommit} onSelectCommit={props.onSelectCommit} />
      ) : (
        <FilesSidebarList
          source={props.source}
          files={props.files}
          selected={props.selected}
          onSelect={props.onSelect}
          conflicted={props.conflicted}
          emptyMessage={props.emptyMessage}
          checkpoints={props.checkpoints}
        />
      )}
    </aside>
  );
}

/** Empty-state panel shown when a git scope is selected in a non-repository workspace. */
export function ChangesNotRepo({ hasGit, initing, onInitRepo }: { hasGit: boolean; initing: boolean; onInitRepo: () => void }) {
  return (
    <div className="changes-empty">
      <Icon path={mdiSourceBranch} size="lg" />
      <p className="t-title">{t("desktop.changes.not_repo")}</p>
      {hasGit ? (
        <>
          <p className="muted">{t("desktop.changes.not_repo.detail")}</p>
          <Button variant="filled" icon={mdiSourceBranchPlus} disabled={initing} onClick={onInitRepo}>
            {t("desktop.changes.init_repo")}
          </Button>
        </>
      ) : (
        <p className="muted">{t("desktop.changes.no_git")}</p>
      )}
    </div>
  );
}
