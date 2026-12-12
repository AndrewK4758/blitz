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

// A workspace's open files (spec_029_files §6): their tabs, and the
// editor state of each, kept while the workspace is open so unsaved
// changes survive switching views and workspaces.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { EditorState } from "@codemirror/state";
import { files } from "../api";
import { onPreviewState, previewClose } from "../desktop";
import { errorMeta, message, reason } from "../errors";
import type { PageReach } from "../events";
import { secretCompletion } from "./secretCompletion";
import { fileState, languageOf, languageSupport, withReadOnly } from "./codemirror";
import { endLanguageSession, languageExtension, languageSession, type LanguageHooks } from "./language";
import { afterClosing } from "./tabMenu";
import { nameOf } from "./tree";
import { isWebPath, newWebId, openedPreviews, webId, webPath, webTabName } from "./webTabs";

/** An open file: its tab, the version its text is based on, and what the editor knows about it. */
export interface Tab {
  path: string;
  name: string;
  loading: boolean;
  error?: string;
  /** The version the editor's text is based on. */
  version: string;
  size: number;
  binary: boolean;
  tooLarge: boolean;
  agentRule: string;
  /** Whether the file lives in a read-only root and cannot be modified or saved. */
  readOnly: boolean;
  dirty: boolean;
  /** Changed or deleted on disk while the tab has unsaved changes. */
  disk?: "changed" | "deleted";
  /** A save was refused: the file changed since (its version now). */
  conflict?: string;
  /** A web page's tab (path web:<id>, spec_038_electron EL-100), not a file's. */
  web?: WebPage;
}

/** A web tab's page, as its preview last said. */
export interface WebPage {
  url: string;
  title: string;
  loading: boolean;
  back: boolean;
  forward: boolean;
  /** The agent's view, which it drives (spec_050_agent_browser); false once the user takes it over. */
  agent?: boolean;
  /** The browser profile it's signed in with (BP-08): an agent's open_page that named one. */
  profile?: string;
  /** What it may reach, when the agent opened it (BP-08a). */
  reach?: PageReach;
}

/** Where to put the cursor when a tab is shown next. */
export interface Target {
  path: string;
  line?: number;
  column?: number;
  /** Words a search found at the line, to mark in the preview. */
  find?: string[];
}

/**
 * The open files and what can be done with them, for the editor pane, the
 * shelf and the workspace.
 */
export interface EditorModel {
  dir: string;
  tabs: Tab[];
  active: string | null;
  target: Target | null;
  wrap: boolean;
  setWrap: (wrap: boolean) => void;
  /** The editor state of a tab (and to keep the view's latest). */
  state: (path: string) => EditorState | undefined;
  keepState: (path: string, s: EditorState) => void;
  clearTarget: () => void;
  open: (path: string, line?: number, column?: number, find?: string[]) => void;
  activate: (path: string) => void;
  close: (path: string) => void;
  /** Closes several tabs at once, unsaved changes and all (FIL-40a). */
  closeMany: (paths: readonly string[]) => void;
  save: (path: string, overwrite?: boolean) => Promise<boolean>;
  reload: (path: string) => Promise<void>;
  /** Asks the service whether open files changed elsewhere. */
  check: () => Promise<void>;
  /** Refreshes read-only and agent-rule metadata across open tabs after config changes. */
  refreshMeta: () => Promise<void>;
  /** A file was renamed or deleted in the shelf. */
  moved: (from: string, to: string | null) => void;
  /** Opens a web page in a tab of its own (spec_038_electron EL-100); returns the tab's path. */
  openWeb: (url: string, profile?: string, reach?: PageReach) => string;
  /** Shows the agent's watched view id as a tab (spec_050_agent_browser AB-03). */
  openAgentWeb: (id: string) => void;
  /** What a web tab's preview said of its page. */
  setWeb: (path: string, page: Partial<WebPage>) => void;
  /** Replaces a tab's text (the visual editor's Markdown), as an edit. */
  setText: (path: string, text: string) => void;
  /** The language servers' hooks, for the visual editor's code blocks (none: no servers). */
  language?: LanguageHooks;
  dirtyCount: number;
}

// Closes a web tab's page in the window, and forgets it was opened.
function closePreview(id: string) {
  openedPreviews.delete(id);
  void previewClose(id);
}

/**
 * A workspace's open files: loading, saving (refused over someone else's
 * change), reloading, and noticing changes made elsewhere.
 */
export function useEditor(dir: string, language?: Omit<LanguageHooks, "open">): EditorModel {
  const [tabs, setTabs] = useState<Tab[]>([]);
  const [active, setActive] = useState<string | null>(null);
  const [target, setTarget] = useState<Target | null>(null);
  const [wrap, setWrap] = useState(false);
  const states = useRef(new Map<string, EditorState>());
  const saved = useRef(new Map<string, string>());
  const tabsRef = useRef(tabs);
  tabsRef.current = tabs;
  const activeRef = useRef(active);
  activeRef.current = active;
  // Keeps per-directory tabs when switching between main checkout and worktrees (Implements: DESK-07, DSK-112).
  const dirRef = useRef(dir);
  const mountedRef = useRef(true);
  const byDir = useRef(new Map<string, { tabs: Tab[]; active: string | null; states: Map<string, EditorState>; saved: Map<string, string> }>());

  useEffect(() => {
    const prev = dirRef.current;
    if (prev === dir) return;
    byDir.current.set(prev, {
      tabs: tabsRef.current,
      active: activeRef.current,
      states: states.current,
      saved: saved.current,
    });
    dirRef.current = dir;
    const restored = byDir.current.get(dir);
    if (restored) {
      states.current = restored.states;
      saved.current = restored.saved;
      tabsRef.current = restored.tabs;
      activeRef.current = restored.active;
      setTabs(restored.tabs);
      setActive(restored.active);
    } else {
      states.current = new Map();
      saved.current = new Map();
      tabsRef.current = [];
      activeRef.current = null;
      setTabs([]);
      setActive(null);
    }
    setTarget(null);
  }, [dir]);

  const patch = useCallback((path: string, p: Partial<Tab>) => setTabs((ts) => ts.map((t) => (t.path === path ? { ...t, ...p } : t))), []);
  // The language servers' hooks; open is the model's own (defined below).
  const hooks = useRef(language);
  hooks.current = language;
  const openRef = useRef<EditorModel["open"]>(() => {});

  // A new editor state for text; its changes mark the tab dirty.
  const makeState = useCallback(
    async (path: string, text: string, readOnly = false) => {
      const lang = await languageSupport(path);
      saved.current.set(path, text);
      const h = hooks.current;
      // A file the editor has no grammar for is coloured by its server (VE-38).
      const servers = h ? languageExtension(dir, path, { ...h, open: (p, line, column) => openRef.current(p, line, column) }, undefined, !languageOf(path)) : [];
      const s = fileState(text, lang, {
        save: () => void save(path),
        changed: (st) => {
          const dirty = st.doc.toString() !== saved.current.get(path);
          if (tabsRef.current.find((t) => t.path === path)?.dirty !== dirty) patch(path, { dirty });
        },
      }, false, [servers, secretCompletion(dir)], true, readOnly);
      states.current.set(path, s);
      return s;
    },
    // save is defined below; it's stable while dir is.
    [dir, patch],
  );

  // Loads path's text; with keepEdits (a reload because the file changed
  // on disk), edits made while it was read are kept, the change on disk
  // then shown as a conflict, never dropped.
  const load = useCallback(
    async (path: string, keepEdits = false) => {
      try {
        const f = await files.readFile({ workspace: dir, path });
        if (!mountedRef.current || dirRef.current !== dir) return;
        const info = { version: f.version, size: Number(f.size), binary: f.binary, tooLarge: f.tooLarge, agentRule: f.agentRule, readOnly: f.readOnly };
        const now = states.current.get(path)?.doc.toString();
        if (keepEdits && now !== undefined && now !== saved.current.get(path)) {
          const cur = states.current.get(path);
          if (cur) states.current.set(path, withReadOnly(cur, f.readOnly));
          patch(path, { dirty: true, disk: "changed", readOnly: f.readOnly, agentRule: f.agentRule });
          return;
        }
        if (!f.binary && !f.tooLarge) await makeState(path, f.text, f.readOnly);
        if (!mountedRef.current || dirRef.current !== dir) return;
        patch(path, { ...info, loading: false, error: undefined, dirty: false, disk: undefined, conflict: undefined });
      } catch (e) {
        if (!mountedRef.current || dirRef.current !== dir) return;
        patch(path, { loading: false, error: message(e) });
      }
    },
    [dir, makeState, patch],
  );

  const open = useCallback(
    (path: string, line?: number, column?: number, find?: string[]) => {
      setActive(path);
      setTarget(line ? { path, line, column, find } : null);
      if (tabsRef.current.some((t) => t.path === path)) return;
      setTabs((ts) => [...ts, { path, name: nameOf(path), loading: true, version: "", size: 0, binary: false, tooLarge: false, agentRule: "", readOnly: false, dirty: false }]);
      void load(path);
    },
    [load],
  );

  openRef.current = open;

  const hasServers = !!language;
  const languageHooks = useMemo<LanguageHooks | undefined>(
    () =>
      hasServers
        ? {
            open: (p, line, column) => openRef.current(p, line, column),
            outside: (loc) => hooks.current?.outside(loc),
            markdown: (md) => hooks.current?.markdown(md) ?? { dom: document.createElement("div"), destroy: () => {} },
          }
        : undefined,
    [hasServers],
  );

  const closeMany = useCallback(
    (paths: readonly string[]) => {
      const closed = new Set(paths);
      for (const path of closed) {
        if (isWebPath(path)) closePreview(webId(path));
        languageSession(dir).close(path);
        states.current.delete(path);
        saved.current.delete(path);
      }
      setTabs((ts) => {
        setActive((a) => afterClosing(ts, a, closed).active);
        return ts.filter((t) => !closed.has(t.path));
      });
    },
    [dir],
  );
  const close = useCallback((path: string) => closeMany([path]), [closeMany]);

  const save = useCallback(
    async (path: string, overwrite = false): Promise<boolean> => {
      const tab = tabsRef.current.find((t) => t.path === path);
      const s = states.current.get(path);
      if (!tab || !s || tab.readOnly) return false;
      const text = s.doc.toString();
      const version = overwrite && tab.conflict !== undefined ? tab.conflict : tab.version;
      try {
        const res = await files.writeFile({ workspace: dir, path, text, version });
        saved.current.set(path, text);
        const now = states.current.get(path)?.doc.toString();
        patch(path, { version: res.version, dirty: now !== text, disk: undefined, conflict: undefined, size: new TextEncoder().encode(text).length });
        return true;
      } catch (e) {
        if (reason(e) === "FILE_CHANGED") {
          patch(path, { conflict: errorMeta(e, "current_version") });
          return false;
        }
        if (reason(e) === "READ_ONLY") {
          const cur = states.current.get(path);
          if (cur) states.current.set(path, withReadOnly(cur, true));
          patch(path, { readOnly: true });
          return false;
        }
        patch(path, { error: message(e) });
        return false;
      }
    },
    [dir, patch],
  );

  const reload = useCallback(async (path: string) => {
    patch(path, { loading: true });
    await load(path);
  }, [load, patch]);

  const check = useCallback(async () => {
    const open = tabsRef.current.filter((t) => !t.loading && !t.error && !t.web);
    if (open.length === 0) return;
    let versions: Record<string, string>;
    try {
      versions = (await files.statFiles({ workspace: dir, paths: open.map((t) => t.path) })).versions;
    } catch {
      return; // the service is away; the next check will tell
    }
    for (const t of open) {
      const v = versions[t.path] ?? "";
      if (v === t.version || (t.conflict !== undefined && v === t.conflict)) {
        if (t.disk === "deleted" && v !== "") patch(t.path, { disk: undefined }); // back as it was (the tree's Undo)
        continue;
      }
      if (v === "") patch(t.path, { disk: "deleted" });
      else if (!t.dirty) void load(t.path, true);
      else patch(t.path, { disk: "changed" });
    }
  }, [dir, load, patch]);

  const moved = useCallback(
    (from: string, to: string | null) => {
      const affected = tabsRef.current.filter((t) => t.path === from || t.path.startsWith(from + "/"));
      for (const t of affected) {
        if (to === null) {
          patch(t.path, { disk: "deleted" });
          continue;
        }
        const next = to + t.path.slice(from.length);
        languageSession(dir).moved(t.path, next);
        const s = states.current.get(t.path);
        if (s) states.current.set(next, s);
        const sv = saved.current.get(t.path);
        if (sv !== undefined) saved.current.set(next, sv);
        states.current.delete(t.path);
        saved.current.delete(t.path);
        patch(t.path, { path: next, name: nameOf(next) });
        setActive((a) => (a === t.path ? next : a));
      }
    },
    [dir, patch],
  );

  const openWeb = useCallback((url: string, profile?: string, reach?: PageReach) => {
    const path = webPath(newWebId());
    setTabs((ts) => [...ts, { path, name: webTabName(url, ""), loading: false, version: "", size: 0, binary: false, tooLarge: false, agentRule: "", readOnly: false, dirty: false, web: { url, title: "", loading: true, back: false, forward: false, ...(profile ? { profile } : {}), ...(reach ? { reach } : {}) } }]);
    setActive(path);
    setTarget(null);
    return path;
  }, []);
  // The agent's watched view (AB-03), shown as a tab it drives.
  const openAgentWeb = useCallback((id: string) => {
    const path = webPath(id);
    setTabs((ts) => (ts.some((t) => t.path === path) ? ts : [...ts, { path, name: "Blitz", loading: false, version: "", size: 0, binary: false, tooLarge: false, agentRule: "", readOnly: false, dirty: false, web: { url: "about:blank", title: "", loading: true, back: false, forward: false, agent: true } }]));
    setActive(path);
    setTarget(null);
  }, []);
  const setWeb = useCallback(
    (path: string, page: Partial<WebPage>) =>
      setTabs((ts) =>
        ts.map((t) => {
          if (t.path !== path || !t.web) return t;
          const web = { ...t.web, ...page };
          return { ...t, web, name: webTabName(web.url, web.title) };
        }),
      ),
    [],
  );

  // A closed (or remounted) workspace's web pages and language documents
  // go with it, rather than running on unseen (across main checkout and worktrees).
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      for (const t of tabsRef.current) if (t.web) closePreview(webId(t.path));
      endLanguageSession(dirRef.current);
      for (const [d, snap] of byDir.current) {
        for (const t of snap.tabs) if (t.web) closePreview(webId(t.path));
        if (d !== dirRef.current) endLanguageSession(d);
      }
      byDir.current.clear();
    };
  }, []);

  // The window says when a web tab's page changes (its address, title, loading).
  useEffect(() => onPreviewState(({ id, ...page }) => setWeb(webPath(id), page)), [setWeb]);

  const refreshMeta = useCallback(async () => {
    const openTabs = tabsRef.current.filter((t) => !t.loading && !t.error && !t.web);
    for (const tab of openTabs) {
      try {
        const f = await files.readFile({ workspace: dir, path: tab.path });
        if (f.readOnly !== tab.readOnly || f.agentRule !== tab.agentRule) {
          const cur = states.current.get(tab.path);
          if (cur) states.current.set(tab.path, withReadOnly(cur, f.readOnly));
          patch(tab.path, { readOnly: f.readOnly, agentRule: f.agentRule });
        }
      } catch {
        // Removed/unreadable roots are reported via check() below.
      }
    }
    await check();
  }, [check, dir, patch]);

  // The visual editor's Markdown, as the smallest change to the tab's text,
  // so the source's history and the dirty dot follow it.
  const setText = useCallback(
    (path: string, text: string) => {
      if (tabsRef.current.find((t) => t.path === path)?.readOnly) return;
      const s = states.current.get(path);
      if (!s) return;
      const cur = s.doc.toString();
      if (cur === text) return;
      let start = 0;
      let curEnd = cur.length;
      let nextEnd = text.length;
      while (start < curEnd && start < nextEnd && cur.charCodeAt(start) === text.charCodeAt(start)) start++;
      while (curEnd > start && nextEnd > start && cur.charCodeAt(curEnd - 1) === text.charCodeAt(nextEnd - 1)) {
        curEnd--;
        nextEnd--;
      }
      const next = s.update({ changes: { from: start, to: curEnd, insert: text.slice(start, nextEnd) }, userEvent: "input.visual" }).state;
      states.current.set(path, next);
      languageSession(dir).change(path, text);
      const dirty = text !== saved.current.get(path);
      if (tabsRef.current.find((t) => t.path === path)?.dirty !== dirty) patch(path, { dirty });
    },
    [dir, patch],
  );

  return useMemo(
    () => ({
      dir,
      tabs,
      active,
      target,
      wrap,
      setWrap,
      state: (p: string) => states.current.get(p),
      keepState: (p: string, s: EditorState) => void states.current.set(p, s),
      clearTarget: () => setTarget(null),
      open,
      activate: setActive,
      close,
      closeMany,
      save,
      reload,
      check,
      refreshMeta,
      moved,
      openWeb,
      openAgentWeb,
      setWeb,
      setText,
      language: languageHooks,
      dirtyCount: tabs.filter((t) => t.dirty).length,
    }),
    [dir, tabs, active, target, wrap, open, close, closeMany, save, reload, check, refreshMeta, moved, openWeb, openAgentWeb, setWeb, setText, languageHooks],
  );
}
