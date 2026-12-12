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

// Implements: DESK-03, DSK-118, DSK-119, DSK-120

import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { mdiAlertCircleOutline, mdiFileCompare, mdiTextBoxOutline } from "@mdi/js";
import { Button, Dialog, Drawer, Icon, useSnackbar } from "@blitz/webui";
import { files as filesApi, sessions, workspaces } from "./api";
import { ChangesNotRepo, ChangesSidebar, ChangesToolbar, DiffFindBar, type ChangesSource } from "./ChangesToolbar";
import { CommitDialog } from "./CommitDialog";
import { filterDiffFiles } from "./diffSearch";
import { DiffView, type ReviewCommentInput } from "./DiffView";
import { message, reason } from "./errors";
import { addReviewComment, filesTouched } from "./events";
import { RevisionDiff, type FileRevision } from "./gen/blitz/v1/file_pb";
import type { Checkpoint, GetGitStatusResponse } from "./gen/blitz/v1/workspace_pb";
import { inProgress } from "./gitRemote";
import { t } from "./i18n";
import { Markdown } from "./Markdown";
import { ConflictBar, MergeBanner } from "./RemoteSync";
import { useAdvanced } from "./state";
import { parseDiff, type FileDiff } from "./turns";

export { DiffView, type ChangesSource, type ReviewCommentInput };

type Source = ChangesSource;

function buildDiffRequest(dir: string, source: Source, baseRef: string) {
  if (source === "branch") return { workspace: dir, scope: "branch", baseRef };
  if (source === "git") return { workspace: dir, git: true, scope: "git" };
  return { workspace: dir, git: false, scope: "session" };
}

function useCommitRevisionDiff(
  dir: string,
  source: Source,
  selectedCommit: string,
  setFiles: (f: FileDiff[] | null) => void,
  setSelected: (p: string) => void,
  setError: (e: string) => void,
) {
  useEffect(() => {
    if (source !== "commits" || !selectedCommit) return;
    let live = true;
    setFiles(null);
    setError("");
    filesApi.getFileRevisionDiff({ workspace: dir, path: "", commit: selectedCommit, against: RevisionDiff.PARENT }).then(
      (r) => {
        if (!live) return;
        const parsed = parseDiff(r.diff);
        setFiles(parsed);
        setSelected(parsed[0]?.path ?? "");
      },
      (e) => live && setError(message(e)),
    );
    return () => {
      live = false;
    };
  }, [dir, source, selectedCommit, setFiles, setSelected, setError]);
}

function useChangesData(dir: string, source: Source, baseRef: string) {
  const [files, setFiles] = useState<FileDiff[] | null>(null);
  const [selected, setSelected] = useState("");
  const [summary, setSummary] = useState("");
  const [checkpoints, setCheckpoints] = useState<Checkpoint[]>([]);
  const [sessionId, setSessionId] = useState("");
  const [watchPr, setWatchPr] = useState(false);
  const [prTick, setPrTick] = useState(0);
  const [error, setError] = useState("");
  const [git, setGit] = useState<GetGitStatusResponse>();
  const [resolvedBase, setResolvedBase] = useState("");
  const [commits, setCommits] = useState<FileRevision[] | null>(null);
  const [selectedCommit, setSelectedCommit] = useState("");
  const needsRepo = source === "git" || source === "branch" || source === "commits";

  const applySession = (s: Awaited<ReturnType<typeof sessions.getActiveSession>>, c: Awaited<ReturnType<typeof workspaces.listCheckpoints>>) => {
    const last = [...(s.session?.messages ?? [])].reverse().find((m) => m.role === "model");
    setSummary(last?.text ?? "");
    setSessionId(s.session?.id ?? "");
    setWatchPr(Boolean(s.session?.watchPr));
    setCheckpoints(c.checkpoints);
  };

  const refresh = useCallback(async () => {
    setError("");
    try {
      const g = needsRepo ? await workspaces.getGitStatus({ workspace: dir }) : undefined;
      setGit(g);
      if (g && !g.repo) {
        setFiles([]);
        setCommits([]);
        return;
      }
      if (source === "commits") {
        const [hist, s, c] = await Promise.all([
          filesApi.getFileHistory({ workspace: dir, path: "", limit: 100 }),
          sessions.getActiveSession({ workspace: dir }),
          workspaces.listCheckpoints({ workspace: dir }),
        ]);
        setCommits(hist.revisions);
        setSelectedCommit((cur) => (hist.revisions.some((r) => r.commit === cur) ? cur : (hist.revisions[0]?.commit ?? "")));
        if (hist.revisions.length === 0) setFiles([]);
        applySession(s, c);
        return;
      }
      const [d, s, c] = await Promise.all([
        workspaces.getDiff(buildDiffRequest(dir, source, baseRef)),
        sessions.getActiveSession({ workspace: dir }),
        workspaces.listCheckpoints({ workspace: dir }),
      ]);
      if (source === "branch" && d.baseRef) setResolvedBase(d.baseRef);
      const parsed = parseDiff(d.diff);
      setFiles(parsed);
      setSelected((cur) => (parsed.some((f) => f.path === cur) ? cur : (parsed[0]?.path ?? "")));
      applySession(s, c);
      setPrTick((n) => n + 1);
    } catch (e) {
      setError(message(e));
    }
  }, [dir, source, baseRef, needsRepo]);

  useEffect(() => {
    void refresh();
  }, [refresh]);
  useCommitRevisionDiff(dir, source, selectedCommit, setFiles, setSelected, setError);

  return {
    files, selected, setSelected, summary, checkpoints, sessionId, watchPr, prTick,
    error, git, setGit, resolvedBase, commits, selectedCommit, setSelectedCommit, needsRepo, refresh,
  };
}

function useDiffFind(containerRef: RefObject<HTMLDivElement | null>, files: FileDiff[] | null, file: FileDiff | undefined, source: Source, selectedCommit: string) {
  const [findOpen, setFindOpen] = useState(false);
  const [findFocus, setFindFocus] = useState(0);
  const [findQuery, setFindQuery] = useState("");
  const [findIndex, setFindIndex] = useState(0);
  const [filterMatches, setFilterMatches] = useState(true);

  const openFind = useCallback(() => {
    setFindOpen(true);
    setFindFocus((n) => n + 1);
  }, []);

  // Implements: DESK-03, DSK-119 — Mod+F opens and focuses the in-diff find bar.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = containerRef.current;
      if (!el || !(e.metaKey || e.ctrlKey) || e.shiftKey || e.altKey || e.key.toLowerCase() !== "f") return;
      const active = document.activeElement;
      const focused = !active || active === document.body || el.contains(active) || Boolean(el.closest(".drawer")?.contains(active));
      if (!focused) return;
      e.preventDefault();
      e.stopPropagation();
      openFind();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [containerRef, openFind]);

  const activeQuery = findOpen ? findQuery.trim() : "";
  const renderedFiles = useMemo(() => {
    if (!files) return [];
    if (source === "commits" || activeQuery) return files;
    return file ? [file] : [];
  }, [files, source, activeQuery, file]);

  const totalMatches = useMemo(() => filterDiffFiles(renderedFiles, activeQuery, filterMatches).totalMatches, [renderedFiles, activeQuery, filterMatches]);

  useEffect(() => {
    setFindIndex(0);
  }, [activeQuery, source, selectedCommit, filterMatches]);

  const stepMatch = (delta: number) => totalMatches && setFindIndex((i) => (i + delta + totalMatches) % totalMatches);
  const closeFind = () => {
    setFindOpen(false);
    setFindQuery("");
    setFindIndex(0);
  };

  return {
    findOpen, findFocus, findQuery, setFindQuery, findIndex, filterMatches, setFilterMatches,
    openFind, closeFind, stepMatch, activeQuery, renderedFiles, totalMatches,
  };
}

function UndoConflictDialog({ conflict, onKeep, onForce }: { conflict: string; onKeep: () => void; onForce: () => void }) {
  return (
    <Dialog
      title={t("desktop.conflict.title")}
      icon={mdiAlertCircleOutline}
      onClose={onKeep}
      footer={
        <>
          <Button onClick={onKeep}>{t("desktop.conflict.keep")}</Button>
          <Button variant="filled" danger onClick={onForce}>
            {t("desktop.changes.undo_anyway")}
          </Button>
        </>
      }
    >
      <p className="muted">{conflict}</p>
    </Dialog>
  );
}

function useChangesActions(dir: string, sessionId: string, refresh: () => Promise<void>) {
  const snack = useSnackbar();
  const [conflict, setConflict] = useState("");
  const [initing, setIniting] = useState(false);

  const undo = async (force = false) => {
    try {
      const res = await workspaces.undo({ workspace: dir, sessionId, force });
      snack(t("desktop.changes.undid", { label: res.label, files: res.restored.join(", ") || t("desktop.changes.nothing_restored") }));
      if (res.error) snack(res.error.message, { error: true });
      void refresh();
    } catch (e) {
      if (reason(e) === "UNDO_CONFLICT") setConflict(message(e));
      else snack(message(e), { error: true });
    }
  };

  const initRepo = async () => {
    setIniting(true);
    try {
      const res = await workspaces.initGitRepo({ workspace: dir });
      snack(t("desktop.changes.repo_made", { branch: res.status?.branch ?? "" }));
      filesTouched({ dir });
      await refresh();
    } catch (e) {
      snack(message(e), { error: true });
    } finally {
      setIniting(false);
    }
  };

  // Implements: DESK-03, DSK-120 — attach inline review comment chip to composer.
  const handleComment = useCallback((c: ReviewCommentInput) => {
    addReviewComment({ dir, ...c });
    snack(t("desktop.review.added"));
  }, [dir, snack]);

  return { conflict, setConflict, initing, undo, initRepo, handleComment };
}

/**
 * Workspace changes view supporting four scopes (session, uncommitted git,
 * branch vs. base, and recent commits), Mod+F diff search, and inline review
 * comment chips (Implements: DESK-03, DSK-118, DSK-119, DSK-120).
 */
export function Changes({ dir, source, onSource: setSource }: { dir: string; source: Source; onSource: (s: Source) => void }) {
  const advanced = useAdvanced();
  const containerRef = useRef<HTMLDivElement>(null);
  const [baseRef, setBaseRef] = useState("");
  const [committing, setCommitting] = useState(false);

  const data = useChangesData(dir, source, baseRef);
  const file = data.files?.find((f) => f.path === data.selected);
  const find = useDiffFind(containerRef, data.files, file, source, data.selectedCommit);
  const actions = useChangesActions(dir, data.sessionId, data.refresh);
  const conflicted = new Set(source === "git" ? (data.git?.conflicts ?? []) : []);
  const totals = (data.files ?? []).reduce((acc, f) => ({ added: acc.added + f.added, removed: acc.removed + f.removed }), { added: 0, removed: 0 });
  const notRepo = data.needsRepo && data.git && !data.git.repo;
  const activeMatch = Math.min(find.findIndex, Math.max(0, find.totalMatches - 1));
  const emptyMessage =
    source === "session" ? t("desktop.changes.none_session")
      : source === "branch" ? t("desktop.changes.none_branch", { base: baseRef || data.resolvedBase || "main" })
        : t("desktop.changes.none_git");

  return (
    <div ref={containerRef} className="changes">
      <ChangesToolbar
        dir={dir} source={source} onSource={setSource} fileCount={data.files?.length ?? 0} totals={totals}
        findOpen={find.findOpen} onOpenFind={find.openFind} advanced={advanced} onRefresh={() => void data.refresh()}
        git={data.git} onGitStatus={data.setGit} baseRef={baseRef} resolvedBase={data.resolvedBase} onBaseRef={setBaseRef}
        sessionId={data.sessionId} watchPr={data.watchPr} prTick={data.prTick} hasCheckpoints={data.checkpoints.length > 0}
        onCommitOpen={() => setCommitting(true)} onUndo={() => void actions.undo()}
      />
      {find.findOpen && (
        <DiffFindBar
          query={find.findQuery} onQuery={find.setFindQuery} matchIndex={activeMatch} totalMatches={find.totalMatches}
          onStep={find.stepMatch} filterMatches={find.filterMatches} onToggleFilter={() => find.setFilterMatches((v) => !v)}
          focusTick={find.findFocus} onClose={find.closeFind}
        />
      )}
      {source === "git" && data.git && inProgress(data.git) && <MergeBanner dir={dir} git={data.git} onChanged={() => void data.refresh()} />}
      {data.error && <div className="card error row"><Icon path={mdiAlertCircleOutline} /> {data.error}</div>}
      {notRepo ? (
        <ChangesNotRepo hasGit={Boolean(data.git?.git)} initing={actions.initing} onInitRepo={() => void actions.initRepo()} />
      ) : (
        <div className="changes-body">
          <ChangesSidebar
            source={source} commits={data.commits} selectedCommit={data.selectedCommit} onSelectCommit={data.setSelectedCommit}
            files={data.files} selected={data.selected} onSelect={data.setSelected} conflicted={conflicted}
            emptyMessage={emptyMessage} checkpoints={data.checkpoints}
          />
          <div className="changes-main">
            {data.summary && source === "session" && data.files && data.files.length > 0 && (
              <details className="card walkthrough" open>
                <summary className="row t-title-sm"><Icon path={mdiTextBoxOutline} size="sm" /> {t("desktop.changes.summary")}</summary>
                <Markdown text={data.summary} />
              </details>
            )}
            {file && source === "git" && conflicted.has(file.path) && <ConflictBar dir={dir} path={file.path} onChanged={() => void data.refresh()} />}
            {find.renderedFiles.length > 0 ? (
              <DiffView files={find.renderedFiles} searchQuery={find.activeQuery} activeMatch={activeMatch} filterMatches={find.filterMatches} onComment={actions.handleComment} />
            ) : data.files === null ? (
              <p className="muted">{t("desktop.loading")}</p>
            ) : null}
          </div>
        </div>
      )}
      {actions.conflict && <UndoConflictDialog conflict={actions.conflict} onKeep={() => actions.setConflict("")} onForce={() => (actions.setConflict(""), void actions.undo(true))} />}
      {committing && <CommitDialog dir={dir} onClose={() => setCommitting(false)} onCommitted={() => void data.refresh()} />}
    </div>
  );
}

/**
 * The workspace's changes in the drawer (the top bar's Changes menu, the
 * status bar's changed files, a turn's summary), starting on initial.
 */
export function ChangesDrawer({ dir, initial, onClose }: { dir: string; initial: Source; onClose: () => void }) {
  const [source, setSource] = useState<Source>(initial);
  return (
    <Drawer title={t("desktop.view.changes")} icon={mdiFileCompare} className="changes-drawer" onClose={onClose}>
      <Changes dir={dir} source={source} onSource={setSource} />
    </Drawer>
  );
}
