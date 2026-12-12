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

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { SandboxNotice } from "./SandboxNotice";
import { useOnConfigChanged, useWorkspaceSettings } from "./workspaceSettings";
import { mdiCodeBraces, mdiMagnify, mdiFileTreeOutline, mdiMessageTextOutline } from "@mdi/js";
import { ChangesDrawer, type ChangesSource } from "./Changes";
import { CommitDialog } from "./CommitDialog";
import { Conversation } from "./Conversation";
import { changesAfter, filesTouchedEvent, goToFile, historyEvent, openFileEvent, openTerminalEvent, openWebEvent, revealInTreeEvent, takePendingView, viewEvent, type HistoryDetail, type OpenFileDetail, type OpenTerminalDetail, type OpenWebDetail, type ViewDetail } from "./events";
import { HistoryDrawer } from "./files/HistoryDrawer";
import { EditorPane } from "./files/EditorPane"; // .agents/specs/007 DESK-02
import { FilesShelf } from "./files/FilesShelf";
import { FileLinksProvider } from "./files/links";
import { filterNonNestedRoots, normalizeSlash, type ExternalRootInfo } from "./files/roots";
import { reportUnsaved } from "./files/unsaved";
import { useEditor } from "./files/useEditor";
import { renderMarkdown } from "./files/languageUi";
import { workspaceColor } from "./palette";
import { displayName, type WorkspacePrefs } from "./prefs";
import { waiting } from "./project";
import { ProjectDialog } from "./ProjectDialog";
import { ProcessesDrawer } from "./ProcessesDrawer";
import { isToggleTerminalKey, newTerminal, restoreTerminals, toggleTerminals } from "./terminal/drawer";
import { TerminalDrawer } from "./terminal/TerminalDrawer";
import { PicturesDrawer, type PicturesStart } from "./pictures/PicturesDrawer";
import { useApp } from "./state";
import { publishStatus } from "./status";
import { message } from "./errors";
import { t } from "./i18n";
import { Icon, IconButton, useSnackbar } from "@blitz/webui";
import { forgetSkills } from "./skillMention";
import { includeAll } from "./includeAll";
import { relayEnds, runRelay } from "./agentBrowserRelay";
import { agentBrowser } from "./desktop";
import { adoptPreview } from "./files/WebPreview";
import { files, workspaces } from "./api";
import { panelWidth, useWindowWidth } from "@blitz/webui";
import { ResizeHandle } from "@blitz/webui";
import { Brand, MenuBar } from "./MenuBar";
import { isStudioKind, StudioDrawer, type StudioKind, type StudioOpen } from "./studio/StudioDrawer";
import type { SessionInfo } from "./gen/blitz/v1/session_pb";
import { intent as newIntent } from "./intent";
import type { Section } from "./SettingsDrawer";

/** Returns the active worktree directory when a worktree session is active, otherwise the workspace root (Implements: DESK-07, DSK-112). */
export function effectiveWorkspaceDir(workspaceDir: string, session?: Pick<SessionInfo, "worktreePath">): string {
  return session?.worktreePath || workspaceDir;
}

/**
 * One open workspace, laid out like an IDE: the top bar (the brand over
 * the Files shelf, then the menus from the center panel's left edge), the
 * Files shelf on the left, the
 * editor in the middle (Changes, an agent or Studio open over it, in
 * the drawer, from the menus), the chat on the
 * right, and the run settings panel beside it. Kept mounted while another
 * is shown, so a turn keeps streaming.
 */
export function Workspace({
  ws,
  visible,
  onOpenWorkspace,
  onCloseWorkspace,
  onSettings,
  onSearch,
}: {
  ws: WorkspacePrefs;
  visible: boolean;
  onOpenWorkspace: () => void;
  onCloseWorkspace: (dir: string) => void;
  /** Opens Settings on a section (for the settings file, this workspace's). */
  onSettings: (section: Section, scope?: string) => void;
  /** Opens the command palette (the top bar's search). */
  onSearch: () => void;
}) {
  const { prefs, update, theme, activity } = useApp();
  // What the menus opened: a view in the drawer beside the workspace (the
  // changes, this session's or git's; history; Studio), and a dialog
  // over it (committing). Studio has its own state: a form with unsaved
  // changes asks before another view takes the drawer (the drawer closes
  // the one it replaces). Agents open in Studio.
  const [drawer, setDrawer] = useState<{ kind: "changes"; source: ChangesSource } | { kind: "history"; path: string; folder: boolean } | { kind: "processes"; process?: number; processIn?: string } | { kind: "pictures"; start?: PicturesStart; n: number } | null>(null);
  const [studio, setStudio] = useState<StudioOpen | null>(null);
  // The menu's Close Studio closes it as its ✕ does; its kinds, picked
  // while it's open, show in it (the kind shown is ticked).
  const [studioClose, setStudioClose] = useState(0);
  const [studioAsk, setStudioAsk] = useState<{ kind: StudioKind; n: number }>({ kind: "overview", n: 0 });
  const [studioKind, setStudioKind] = useState<StudioKind | null>(null);
  // What Studio shows now, while it's open (the status bar's toggle).
  const shownKind = useRef<StudioKind | null>(null);
  shownKind.current = studio ? studioKind : null;
  const [modal, setModal] = useState<{ kind: "commit" } | null>(null);
  const dir = ws.dir;
  const [activeSession, setActiveSession] = useState<SessionInfo | undefined>();
  // Implements: DESK-07, DSK-112 — scope IDE panes to the active worktree when a worktree session is selected.
  const effectiveDir = effectiveWorkspaceDir(ws.dir, activeSession);
  const { settings, modelProblem, settingsError, settingsReason, project, reviewing, setReviewing, refreshSettings } = useWorkspaceSettings(dir);
  const [externalRoots, setExternalRoots] = useState<ExternalRootInfo[]>([]);
  const shownDir = useRef(effectiveDir);
  shownDir.current = effectiveDir;
  const refreshExternalRoots = useCallback(async () => {
    try {
      const r = await files.listDir({ workspace: effectiveDir, path: "" });
      if (shownDir.current !== effectiveDir) return;
      setExternalRoots(
        filterNonNestedRoots(
          effectiveDir,
          (r.externalRoots ?? []).map((er) => ({ path: normalizeSlash(er.path), readOnly: er.readOnly })),
        ),
      );
    } catch {
      // Transient list error; FilesShelf and next tick retry.
    }
  }, [effectiveDir]);
  useEffect(() => {
    void refreshExternalRoots();
  }, [refreshExternalRoots]);

  // Showing the workers (Studio › Jobs) sees their failed runs (BL-WK-11).
  const seeWorkers = useCallback(() => update((p) => ({ ...p, workspaces: p.workspaces.map((w) => (w.dir === dir ? { ...w, workers_seen: Date.now() } : w)) })), [dir, update]);
  useEffect(() => publishStatus(dir, { settings }), [dir, settings]);
  useEffect(
    () => publishStatus(dir, { effectiveDir, worktreeBranch: activeSession?.worktreeBranch || undefined }),
    [dir, effectiveDir, activeSession?.worktreeBranch],
  );

  // The command palette, the status bar and the chat ask for a view: the
  // editor (what's open beside or over it closes), or the changes,
  // workers or processes in the drawer.
  const showView = useCallback((v: ViewDetail["view"], source: ViewDetail["source"] = "session", d?: ViewDetail) => {
    // A toggle (the status bar's) closes the view when it's the one shown.
    if (v === "changes") setDrawer((cur) => changesAfter(cur, d?.toggle, source));
    else if (v === "processes") setDrawer((cur) => (d?.toggle && cur?.kind === "processes" ? null : { kind: "processes", process: d?.process, processIn: d?.processIn }));
    else if (v === "pictures") setDrawer((cur) => (d?.toggle && cur?.kind === "pictures" ? null : { kind: "pictures", start: d?.picture, n: (cur?.kind === "pictures" ? cur.n : 0) + (d?.picture ? 1 : 0) }));
    else if (v === "workers") {
      // Studio closes through its own request, which asks about unsaved edits.
      if (d?.toggle && shownKind.current === "workers") setStudioClose((n) => n + 1);
      else setStudio({ kind: "workers", intent: newIntent("show", d?.worker ?? "") });
    }
    else if (v === "workflows") setStudio({ kind: "workflows", intent: newIntent("show", d?.workflow ?? ""), run: d?.run });
    else if (v === "studio" && d?.studio && isStudioKind(d.studio)) setStudio({ kind: d.studio });
    else {
      setDrawer(null);
      setStudio(null);
      setModal(null);
    }
  }, []);
  useEffect(() => {
    const f = (e: Event) => {
      const d = (e as CustomEvent<ViewDetail>).detail;
      if (d.dir !== dir && d.dir !== effectiveDir) return;
      e.preventDefault(); // taken
      showView(d.view, d.source, d);
    };
    window.addEventListener(viewEvent, f);
    // One asked for before this workspace was there (a blitz://workers link).
    const waiting = takePendingView(dir);
    if (waiting) showView(waiting.view, waiting.source, waiting);
    return () => window.removeEventListener(viewEvent, f);
  }, [dir, effectiveDir, showView]);

  // The agent's browser in the app (spec_050_agent_browser): this
  // workspace's views, relayed while it's open; a watched one is a tab.
  useEffect(() => {
    if (!agentBrowser.supported()) return;
    const ctl = new AbortController();
    void runRelay(
      relayEnds(dir, (id) => {
        adoptPreview(id);
        editorRef.current?.openAgentWeb(id);
      }),
      ctl.signal,
    );
    return () => ctl.abort();
  }, [dir]);

  // Files (spec_029_files): the shelf, the editor, Go to file.
  const snack = useSnackbar();
  // Protect against committing keys (spec_051_secret_hooks SH-03): the
  // hook goes in the repository, or the snack says why not.
  const protectRepository = () =>
    workspaces.installSecretHook({ workspace: effectiveDir }).then(
      (r) => (snack(t(`desktop.secrethook.${r.status}`, { path: r.path, detail: r.detail }), { error: r.status === "other_hooks" }), setTouched((n) => n + 1)),
      (e: unknown) => snack(message(e), { error: true }),
    );
  // Include all changes, from the Changes menu: the tree and the Changes
  // view see it.
  const includeAllChanges = () =>
    includeAll(effectiveDir).then(
      () => (snack(t("desktop.commit.included_all")), setTouched((n) => n + 1)),
      (e: unknown) => snack(message(e), { error: true }),
    );
  const editor = useEditor(effectiveDir, {
    // A definition outside the workspace (the standard library, a module) can't open here.
    outside: (loc) => snack(t("desktop.files.definition_outside", { path: loc.path, line: loc.line })),
    markdown: renderMarkdown,
  });
  const [reveal, setReveal] = useState<{ path: string } | null>(null);
  const [touched, setTouched] = useState(0);
  // Every 5 seconds while files are shown: open tabs are checked, and the
  // tree lists again only while the service can't watch it (FIL-33b).
  const [tick, setTick] = useState(0);
  const editorRef = useRef(editor);
  editorRef.current = editor;
  const showsFiles = prefs.files || editor.tabs.length > 0;

  const open = useCallback((path: string, line?: number, column?: number, find?: string[]) => {
    editorRef.current.open(path, line, column, find);
    setWide((w) => (w === "chat" ? "" : w));
    setModal(null);
  }, []);

  // The workspace's terminals the service still runs (a window that
  // reloaded) go back in the drawer, which stays up (TRM-26).
  useEffect(() => void restoreTerminals(effectiveDir), [effectiveDir]);
  // ⌃` puts the shown workspace's terminal drawer down or up (TRM-30b).
  useEffect(() => {
    if (!visible) return;
    const key = (e: KeyboardEvent) => {
      if (!isToggleTerminalKey(e)) return;
      e.preventDefault();
      void toggleTerminals(effectiveDir).catch((err: unknown) => snack(message(err), { error: true }));
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [effectiveDir, visible, snack]);

  useEffect(() => {
    const matchesDir = (d: string) => d === dir || d === effectiveDir;
    const onOpen = (e: Event) => {
      const d = (e as CustomEvent<OpenFileDetail>).detail;
      if (matchesDir(d.dir)) open(d.path, d.line, d.column, d.find);
    };
    // A web page opens in a tab of its own (EL-100).
    const onWeb = (e: Event) => {
      const d = (e as CustomEvent<OpenWebDetail>).detail;
      if (!matchesDir(d.dir)) return;
      editorRef.current.openWeb(d.url, d.profile, d.reach);
      setWide((w) => (w === "chat" ? "" : w));
      setModal(null);
    };
    const onReveal = (e: Event) => {
      const d = (e as CustomEvent<{ dir: string; path: string }>).detail;
      if (matchesDir(d.dir)) revealRef.current(d.path);
    };
    // A terminal opens in the drop-down drawer (TRM-30).
    const onTerminal = (e: Event) => {
      const d = (e as CustomEvent<OpenTerminalDetail>).detail;
      if (!matchesDir(d.dir)) return;
      void newTerminal(effectiveDir, d.folder).catch((err: unknown) => snack(message(err), { error: true }));
      setModal(null);
    };
    const onHistory = (e: Event) => {
      const d = (e as CustomEvent<HistoryDetail>).detail;
      if (matchesDir(d.dir)) setDrawer({ kind: "history", path: d.path, folder: d.folder });
    };
    // A tool ran or a turn ended: look again soon (tools come in bursts).
    let timer: ReturnType<typeof setTimeout> | undefined;
    const onTouched = (e: Event) => {
      if (!matchesDir((e as CustomEvent<{ dir: string }>).detail.dir)) return;
      clearTimeout(timer);
      timer = setTimeout(() => setTouched((n) => n + 1), 300);
    };
    window.addEventListener(openFileEvent, onOpen);
    window.addEventListener(openWebEvent, onWeb);
    window.addEventListener(openTerminalEvent, onTerminal);
    window.addEventListener(revealInTreeEvent, onReveal);
    window.addEventListener(historyEvent, onHistory);
    window.addEventListener(filesTouchedEvent, onTouched);
    return () => {
      clearTimeout(timer);
      window.removeEventListener(openFileEvent, onOpen);
      window.removeEventListener(openWebEvent, onWeb);
      window.removeEventListener(openTerminalEvent, onTerminal);
      window.removeEventListener(revealInTreeEvent, onReveal);
      window.removeEventListener(historyEvent, onHistory);
      window.removeEventListener(filesTouchedEvent, onTouched);
    };
  }, [dir, effectiveDir, open, snack]);

  // While files are shown, look for changes made elsewhere every 5 seconds.
  useEffect(() => {
    if (!visible || !showsFiles) return;
    const timer = setInterval(() => setTick((n) => n + 1), 5000);
    return () => clearInterval(timer);
  }, [visible, showsFiles]);
  useEffect(() => {
    if (touched || tick) void editorRef.current.check();
  }, [touched, tick]);
  useOnConfigChanged(dir, () => {
    forgetSkills(dir);
    void refreshExternalRoots();
    void editorRef.current.refreshMeta();
    setTouched((n) => n + 1);
  });


  useEffect(() => reportUnsaved(dir, editor.dirtyCount), [dir, editor.dirtyCount]);
  useEffect(() => () => reportUnsaved(dir, 0), [dir]);

  // Panel widths follow the window (resized, or moved to another display):
  // a width saved on a larger display is kept to what fits this one.
  const win = useWindowWidth();
  const filesWidth = panelWidth(prefs.files_width, 272, 200, Math.min(560, win - 600));
  // The chat leaves the editor 400 px beside the shelf (or the rail). The
  // shelf never floats over the others: in a narrow window they all shrink
  // to their minimums, and it can be minimized to the rail.
  const chatMax = (w: number) => w - (prefs.files ? filesWidth : 56) - 400;
  const pinnedWidth = prefs.chat_sidebar_pinned ? 280 : 0;
  const chatWidth = panelWidth(prefs.chat_width, Math.max(380, Math.min(520, Math.round(win * 0.32))), 320, Math.max(320, chatMax(win) - pinnedWidth));
  const effectiveChatWidth = chatWidth + pinnedWidth;
  // The chat or the editor expanded over the other (each one's button), to
  // read a long answer or a file at full width; the other stays as it
  // was, hidden behind a rail that says it's there, until it's shrunk
  // again (a file opening shows the editor).
  const [wide, setWide] = useState<"" | "chat" | "editor">("");
  const chatWide = wide === "chat" && editor.tabs.length > 0;
  const editorWide = wide === "editor" && editor.tabs.length > 0;
  const toggleWide = (pane: "chat" | "editor") => setWide((w) => (w === pane ? "" : pane));
  const chatCenter = editor.tabs.length === 0 || chatWide;
  const revealInTree = (path: string) => {
    if (!prefs.files) update((p) => ({ ...p, files: true }));
    setReveal({ path });
  };
  const revealRef = useRef(revealInTree);
  revealRef.current = revealInTree;

  // The menus start at the center panel's left edge (the editor's, or the
  // chat's at center stage), following the Files shelf as it opens,
  // closes or is resized; the brand takes the room before it.
  const bodyRef = useRef<HTMLDivElement>(null);
  const [lead, setLead] = useState(0);
  useLayoutEffect(() => {
    const body = bodyRef.current;
    if (!body || !visible) return;
    const measure = () => {
      const center = body.querySelector<HTMLElement>(":scope > .workspace-center:not([hidden]), :scope > .chat-panel.center");
      if (center) setLead(Math.round(center.getBoundingClientRect().left));
    };
    measure();
    const seen = new ResizeObserver(measure);
    seen.observe(body);
    for (const el of Array.from(body.children)) seen.observe(el);
    return () => seen.disconnect();
  }, [visible, chatCenter, prefs.files]);

  const name = displayName(ws);
  return (
    <section className="workspace" hidden={!visible} aria-label={name} style={{ ["--ws-color" as string]: workspaceColor(ws.color, theme) }}>
      <header className="topbar drag-region">
        <div className={`topbar-lead ${lead > 0 && lead < 180 ? "narrow" : ""}`} style={lead > 0 ? { width: lead } : undefined}>
          <Brand />
        </div>
        <MenuBar
          dir={dir}
          onChanges={(source) => setDrawer({ kind: "changes", source })}
          onCommit={() => setModal({ kind: "commit" })}
          onIncludeAll={() => void includeAllChanges()}
          onProtect={() => void protectRepository()}
          onHistory={() => setDrawer({ kind: "history", path: "", folder: true })}
          onStudio={(kind) => (studio ? setStudioAsk((a) => ({ kind, n: a.n + 1 })) : setStudio({ kind }))}
          studioKind={studio ? studioKind : null}
          onCloseStudio={() => setStudioClose((n) => n + 1)}
          onSearch={onSearch}
          onSettings={onSettings}
          onOpenWorkspace={onOpenWorkspace}
          onCloseWorkspace={onCloseWorkspace}
        />
      </header>
      {settingsReason === "SANDBOX_UNAVAILABLE" && <SandboxNotice error={settingsError} onFixed={refreshSettings} />}
      <div className="workspace-body" ref={bodyRef}>
        {prefs.files ? (
          <FilesShelf
            key={effectiveDir}
            dir={effectiveDir}
            readOnly={settings?.readOnly ?? ""}
            width={filesWidth}
            onResize={(w) => update((p) => ({ ...p, files_width: w }))}
            showHidden={prefs.show_hidden}
            onToggleHidden={() => update((p) => ({ ...p, show_hidden: !p.show_hidden }))}
            onCommit={() => setModal({ kind: "commit" })}
            onTerminal={(folder) => void newTerminal(effectiveDir, folder).catch((e: unknown) => snack(message(e), { error: true }))}
            active={editor.active}
            refresh={touched}
            poll={tick}
            reveal={reveal}
            onOpen={open}
            onMoved={editor.moved}
            onChanged={() => setTouched((n) => n + 1)}
            onDiskChange={() => void editorRef.current.check()}
            onExternalRoots={setExternalRoots}
            onClose={() => update((p) => ({ ...p, files: false }))}
          />
        ) : (
          <nav className="files-rail" aria-label={t("desktop.files.title")}>
            <IconButton icon={mdiFileTreeOutline} label={t("desktop.files.show")} onClick={() => update((p) => ({ ...p, files: true }))} />
            <IconButton icon={mdiMagnify} label={t("desktop.files.go_to")} onClick={() => goToFile({ dir: effectiveDir })} />
          </nav>
        )}
        {/* With no file open, the chat takes the middle (center stage). */}
        {editor.tabs.length > 0 && (
          <div className="workspace-center" hidden={chatWide}>
            <EditorPane model={editor} externalRoots={externalRoots} onReveal={revealInTree} onCursor={(cursor) => publishStatus(dir, { cursor })} expand={{ expanded: editorWide, toggle: () => toggleWide("editor") }} />
          </div>
        )}
        {chatWide && <PaneRail side="left" icon={mdiCodeBraces} name={t("desktop.pane.editor")} label={t("desktop.pane.show_editor", { n: editor.tabs.length })} badge={editor.tabs.length} onShow={() => setWide("")} />}
        {editorWide && <PaneRail side="right" icon={mdiMessageTextOutline} name={t("desktop.pane.chat")} label={t("desktop.pane.show_chat")} waiting={!!activity[dir]?.waiting} onShow={() => setWide("")} />}
        <aside hidden={editorWide} className={`chat-panel ${chatCenter ? "center" : ""}`} style={chatCenter ? undefined : { width: effectiveChatWidth }} aria-label={t("desktop.view.chat")}>
          {!chatCenter && (
            <ResizeHandle
              width={effectiveChatWidth}
              edge="left"
              min={320 + pinnedWidth}
              max={() => chatMax(window.innerWidth)}
              label={t("desktop.chat.resize")}
              onResize={(w) => update((p) => ({ ...p, chat_width: Math.max(320, w - pinnedWidth) }))}
            />
          )}
          <FileLinksProvider dir={effectiveDir} refresh={touched + tick} externalRoots={externalRoots}>
            <Conversation
              dir={dir}
              name={name}
              visible={visible}
              settings={settings}
              modelProblem={modelProblem}
              projectWaiting={reviewing ? 0 : waiting(project)} // the dialog says it while it's open
              onReviewProject={() => setReviewing(true)}
              onSettingsChanged={refreshSettings}
              onOpenView={showView}
              onActiveSessionChange={setActiveSession}
              expand={editor.tabs.length > 0 ? { expanded: chatWide, toggle: () => toggleWide("chat") } : undefined}
            />
          </FileLinksProvider>
        </aside>
      </div>
      {visible && drawer?.kind === "history" && (
        <HistoryDrawer key={`${effectiveDir}#${drawer.path}#${drawer.folder}`} dir={effectiveDir} path={drawer.path} folder={drawer.folder} onClose={() => setDrawer(null)} onRestored={() => setTouched((n) => n + 1)} />
      )}
      {visible && modal?.kind === "commit" && <CommitDialog dir={effectiveDir} onClose={() => setModal(null)} onCommitted={() => setTouched((n) => n + 1)} />}
      {visible && drawer?.kind === "pictures" && <PicturesDrawer key={drawer.n} dir={dir} start={drawer.start} onClose={() => setDrawer(null)} />}
      <TerminalDrawer dir={effectiveDir} visible={visible} onOpenFile={open} />
      {visible && drawer?.kind === "processes" && <ProcessesDrawer key={`${drawer.processIn ?? ""}#${drawer.process ?? ""}`} dir={dir} expand={drawer.process} expandIn={drawer.processIn} onClose={() => setDrawer(null)} />}
      {visible && drawer?.kind === "changes" && <ChangesDrawer key={`${effectiveDir}#${drawer.source}`} dir={effectiveDir} initial={drawer.source} onClose={() => setDrawer(null)} />}
      {visible && studio && <StudioDrawer key={studio.kind === "workflows" ? studio.kind : `${studio.kind}-${studio.intent?.n ?? 0}`} dir={dir} initial={studio} onClose={() => setStudio(null)} onWorkers={seeWorkers} closeRequest={studioClose} ask={studioAsk} onKind={setStudioKind} />}
      {reviewing && visible && <ProjectDialog dir={dir} onClose={() => setReviewing(false)} onDecided={refreshSettings} />}
    </section>
  );
}

/**
 * Where a pane shrunk behind the other is (the editor while the chat is
 * expanded, or the chat while the editor is): a rail like the Files
 * shelf's, its icon and name, how many files it holds or whether the agent
 * waits there, and a click to bring it back.
 */
function PaneRail({ side, icon, name, label, badge, waiting, onShow }: { side: "left" | "right"; icon: string; name: string; label: string; badge?: number; waiting?: boolean; onShow: () => void }) {
  return (
    <nav className={`files-rail pane-rail ${side}`} aria-label={name}>
      <button type="button" className="pane-rail-button" title={label} aria-label={label} onClick={onShow}>
        <span className="pane-rail-icon">
          <Icon path={icon} />
          {!!badge && <span className="badge rail-badge">{badge}</span>}
          {waiting && <span className="dot menubar-dot rail-dot" />}
        </span>
        <span className="pane-rail-name t-label">{name}</span>
      </button>
    </nav>
  );
}
