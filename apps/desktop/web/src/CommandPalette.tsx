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

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  mdiBookOpenPageVariantOutline,
  mdiAutoFix,
  mdiCalendarClock,
  mdiChartBar,
  mdiFullscreen,
  mdiMicrophoneOff,
  mdiMicrophoneOutline,
  mdiCodeBraces,
  mdiCogOutline,
  mdiConsoleLine,
  mdiFileCompare,
  mdiFileTreeOutline,
  mdiFolderOpenOutline,
  mdiFolderOutline,
  mdiHistory,
  mdiInformationOutline,
  mdiMagnify,
  mdiMonitor,
  mdiTuneVariant,
  mdiWeatherNight,
  mdiWhiteBalanceSunny,
  mdiWeb,
  mdiConsole,
} from "@mdi/js";
import { files, sessions, workspaces } from "./api";
import { allCommands, listedCommands, paletteResults, shortcutLabel, searchesFiles, terminalShortcut, type CommandSpec, type PaletteItem } from "./commands";
import { hideTerminals, showTerminals, termDrawer } from "./terminal/drawer";
import { compose, findInFile, loadSession, openDocs, openFile, openTerminal, openWeb, searchWorkspace, showUsage, showView, startSetup, talk } from "./events";
import { forgetSkills } from "./skillMention";
import { useOnConfigChanged } from "./workspaceSettings";
import { endConversation, useConversation } from "./voice/voice";
import { useVoiceSetup } from "./voice/useVoice";
import { voiceShortcut } from "./voice/VoiceControls";
import { loadAppDocs } from "./docs/load";
import { findTerms, hitTarget, queryTerms } from "./search";
import { fileIcon } from "./files/icons";
import { splitLine } from "./files/paths";
import { nameOf, parentOf } from "./files/tree";
import { displayName, openWorkspace, openWorkspaces, recentWorkspaces } from "./prefs";
import { useApp } from "./state";
import type { Section } from "./SettingsDrawer";
import type { SearchHit } from "./gen/blitz/v1/workspace_pb";
import { chatTitle } from "./HistoryMenu";
import { t, tn } from "./i18n";
import { Icon, useModal } from "@blitz/webui";
import { canPreview, toggleFullscreen } from "./desktop";

/**
 * Cmd/Ctrl+K, Cmd/Ctrl+P or the top bar's search: the workspace's files
 * (FindFiles as you type; "name:12" opens at line 12), commands,
 * workspaces, chats, views and settings, found by typing. A command
 * without arguments runs at once; one with arguments goes into the
 * composer to finish.
 */
export function CommandPalette({ onClose, onOpenWorkspace, onSettings }: { onClose: () => void; onOpenWorkspace: () => void; onSettings: (section?: Section, scope?: string) => void }) {
  const { prefs, update } = useApp();
  const dir = prefs.active;
  const [query, setQuery] = useState("");
  const [pick, setPick] = useState(0);
  const [custom, setCustom] = useState<CommandSpec[]>([]);
  const [chats, setChats] = useState<{ id: string; title: string; detail: string }[]>([]);
  const [found, setFound] = useState<string[]>([]);
  // The workspace has more files than Blitz lists: say a file may be
  // missed (FIL-17a).
  const [truncated, setTruncated] = useState(false);
  const [passages, setPassages] = useState<SearchHit[]>([]);
  // The user docs' pages (DSK-103), by title.
  const [docPages, setDocPages] = useState<{ path: string; title: string }[]>([]);
  useEffect(() => {
    let live = true;
    void loadAppDocs().then((d) => live && setDocPages([...d.pages.values()].filter((p) => p.path !== "").map((p) => ({ path: p.path, title: p.title }))));
    return () => {
      live = false;
    };
  }, []);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  // Escape, the focus kept inside and given back: as in a dialog.
  const box = useRef<HTMLDivElement>(null);
  useModal(box, onClose);

  const loadCustomCommands = useCallback(() => {
    if (!dir) return;
    workspaces
      .listCommands({ workspace: dir })
      .then((r) => setCustom(listedCommands(r.commands)))
      .catch(() => {});
  }, [dir]);

  useEffect(() => {
    input.current?.focus();
    if (!dir) return;
    loadCustomCommands();
    sessions
      .listSessions({ workspace: dir })
      .then((r) => setChats(r.sessions.slice(0, 30).map((s) => ({ id: s.id, title: chatTitle(s), detail: tn("desktop.messages", s.messageCount) }))))
      .catch(() => {});
  }, [dir, loadCustomCommands]);

  useOnConfigChanged(dir ?? "", () => {
    if (!dir) return;
    forgetSkills(dir);
    loadCustomCommands();
  });

  // The workspace's files for what's typed, once typing pauses.
  const { query: fileQuery, line, column } = splitLine(query);
  const findQuery = /^[A-Za-z]:\\/.test(fileQuery) ? fileQuery.replace(/\\/g, "/") : fileQuery;
  const wantFiles = !!dir && searchesFiles(query);
  useEffect(() => {
    if (!wantFiles) {
      setFound([]);
      return;
    }
    let live = true;
    const timer = setTimeout(() => {
      files.findFiles({ workspace: dir, query: findQuery, limit: 8 }).then(
        (r) => {
          if (!live) return;
          setFound(r.paths);
          setTruncated(r.truncated);
        },
        () => live && setFound([]),
      );
    }, 60);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [dir, findQuery, wantFiles]);
  // What workspace search finds for what's typed (its file contents,
  // PDFs, chats and notes), once typing pauses; nothing while it's off.
  useEffect(() => {
    if (!wantFiles || queryTerms(query).every((w) => w.length < 2)) {
      setPassages([]);
      return;
    }
    let live = true;
    const timer = setTimeout(() => {
      workspaces.searchWorkspace({ workspace: dir, query, limit: 6, hidden: prefs.show_hidden }).then(
        (r) => live && setPassages(r.hits),
        () => live && setPassages([]),
      );
    }, 150);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [dir, query, wantFiles, prefs.show_hidden]);
  const textItems = useMemo<PaletteItem[]>(() => {
    if (!dir || !queryTerms(query).length) return [];
    const group = t("desktop.palette.group.text");
    const out: PaletteItem[] = passages.map((h) => {
      const to = hitTarget(h);
      const line = h.snippet.split("\n").find((l) => queryTerms(query).some((w) => l.toLowerCase().includes(w))) ?? h.snippet.split("\n")[0] ?? "";
      return {
        group,
        label: h.source === "chats" ? h.title : to.kind === "file" && to.line ? `${h.ref}:${to.line}` : h.ref,
        detail: line.trim(),
        icon: h.source === "chats" ? mdiHistory : fileIcon(nameOf(h.ref)),
        run: () => {
          onClose();
          if (to.kind === "chat") {
            showView({ dir, view: "chat" });
            loadSession({ dir, id: to.id });
          } else if (to.kind === "file") {
            openFile({ dir, path: to.path, line: to.line, find: findTerms(query) });
          }
        },
      };
    });
    out.push({ group, label: t("desktop.palette.search_for", { query: query.trim() }), detail: shortcutLabel("F", true), icon: mdiMagnify, run: () => (onClose(), searchWorkspace(query.trim())) });
    return out;
  }, [passages, dir, query, onClose]);
  const fileItems = useMemo<PaletteItem[]>(
    () => [
      ...found.map((path) => ({
        group: t("desktop.palette.group.files"),
        label: nameOf(path),
        detail: parentOf(path),
        icon: fileIcon(nameOf(path)),
        run: () => {
          onClose();
          if (dir) openFile({ dir, path, line, column });
        },
      })),
      ...(truncated && found.length > 0
        ? [{ group: t("desktop.palette.group.files"), label: t("desktop.palette.files_truncated"), detail: "", icon: mdiInformationOutline, run: () => {} }]
        : []),
    ],
    [found, truncated, dir, line, column, onClose],
  );

  const conversation = useConversation();
  const voiceOn = useVoiceSetup(dir ?? "").enabled;
  const items = useMemo<PaletteItem[]>(() => {
    const done = (f: () => void) => () => {
      onClose();
      f();
    };
    const out: PaletteItem[] = [];
    if (dir) {
      for (const c of allCommands(custom)) {
        const needsArgs = !!c.args && !c.args.startsWith("[");
        out.push({
          group: t("desktop.palette.group.commands"),
          label: `/${c.name}`,
          detail: c.description,
          icon: mdiConsoleLine,
          run: done(() => {
            showView({ dir, view: "chat" });
            compose({ dir, text: needsArgs ? `/${c.name} ` : `/${c.name}`, run: !needsArgs && c.source === "builtin" });
          }),
        });
      }
      out.push(
        { group: t("desktop.palette.group.view"), label: t("desktop.search.open"), detail: shortcutLabel("F", true), icon: mdiMagnify, run: done(searchWorkspace) },
        { group: t("desktop.palette.group.view"), label: t("desktop.files.find"), detail: shortcutLabel("F"), icon: mdiMagnify, run: done(() => (showView({ dir, view: "editor" }), findInFile({ dir }))) },
        { group: t("desktop.palette.group.view"), label: t("desktop.setup.title"), icon: mdiAutoFix, run: done(() => startSetup(dir)) },
        { group: t("desktop.palette.group.view"), label: prefs.files ? t("desktop.files.hide") : t("desktop.files.show"), icon: mdiFileTreeOutline, run: done(() => update((p) => ({ ...p, files: !p.files }))) },
        { group: t("desktop.palette.group.view"), label: t("desktop.palette.show_editor"), icon: mdiCodeBraces, run: done(() => showView({ dir, view: "editor" })) },
        { group: t("desktop.palette.group.view"), label: t("desktop.palette.show_changes"), icon: mdiFileCompare, run: done(() => showView({ dir, view: "changes" })) },
        // Web pages open in the editor where the window can show them (EL-100).
        { group: t("desktop.palette.group.view"), label: t("desktop.terminal.new"), icon: mdiConsole, run: done(() => openTerminal({ dir, folder: "" })) },
        // The drawer down or up, as ⌃` (TRM-30b); with no terminal, a new one.
        {
          group: t("desktop.palette.group.view"),
          label: t("desktop.terminal.toggle"),
          detail: terminalShortcut(),
          icon: mdiConsole,
          run: done(() => (termDrawer(dir).list.length === 0 ? openTerminal({ dir, folder: "" }) : termDrawer(dir).open ? hideTerminals(dir) : showTerminals(dir))),
        },
        ...(canPreview() ? [{ group: t("desktop.palette.group.view"), label: t("desktop.web.open"), icon: mdiWeb, run: done(() => openWeb({ dir, url: "" })) }] : []),
        ...(prefs.advanced ? [{ group: t("desktop.palette.group.view"), label: t("desktop.palette.show_workers"), icon: mdiCalendarClock, run: done(() => showView({ dir, view: "workers" })) }] : []),
        { group: t("desktop.palette.group.view"), label: t("desktop.palette.fullscreen"), detail: "F11", icon: mdiFullscreen, run: done(() => void toggleFullscreen().catch(() => {})) },
        // Talking to Blitz (spec_063_voice VOX-21), with voice on.
        ...(conversation
          ? [{ group: t("desktop.palette.group.view"), label: t("desktop.voice.end"), detail: voiceShortcut, icon: mdiMicrophoneOff, run: done(endConversation) }]
          : voiceOn
            ? [{ group: t("desktop.palette.group.view"), label: t("desktop.voice.talk"), detail: voiceShortcut, icon: mdiMicrophoneOutline, run: done(() => talk({ dir })) }]
            : []),
      );
      for (const c of chats) out.push({ group: t("desktop.palette.group.chats"), label: c.title, detail: c.detail, icon: mdiHistory, run: done(() => (showView({ dir, view: "chat" }), loadSession({ dir, id: c.id }))) });
    }
    for (const w of openWorkspaces(prefs))
      out.push({ group: t("desktop.palette.group.workspaces"), label: displayName(w), detail: w.dir, icon: mdiFolderOutline, run: done(() => update((p) => openWorkspace(p, w.dir))) });
    for (const w of recentWorkspaces(prefs))
      out.push({ group: t("desktop.palette.group.workspaces"), label: t("desktop.palette.reopen", { name: displayName(w) }), detail: w.dir, icon: mdiFolderOutline, run: done(() => update((p) => openWorkspace(p, w.dir))) });
    for (const d of docPages) out.push({ group: t("desktop.palette.group.docs"), label: d.title, detail: d.path, icon: mdiBookOpenPageVariantOutline, run: done(() => openDocs({ page: d.path })) });
    out.push(
      { group: t("desktop.palette.group.view"), label: t("desktop.usage_history.title"), detail: t("desktop.usage_history.open"), icon: mdiChartBar, run: done(() => showUsage({ dir: dir ?? "" })) },
      { group: t("desktop.palette.group.workspaces"), label: t("desktop.palette.open_workspace"), icon: mdiFolderOpenOutline, run: done(onOpenWorkspace) },
      { group: t("desktop.palette.group.settings"), label: t("desktop.settings"), icon: mdiCogOutline, run: done(() => onSettings()) },
      { group: t("desktop.palette.group.settings"), label: t("desktop.palette.theme_system"), icon: mdiMonitor, run: done(() => update((p) => ({ ...p, theme: "system" }))) },
      { group: t("desktop.palette.group.settings"), label: t("desktop.palette.theme_light"), icon: mdiWhiteBalanceSunny, run: done(() => update((p) => ({ ...p, theme: "light" }))) },
      { group: t("desktop.palette.group.settings"), label: t("desktop.palette.theme_dark"), icon: mdiWeatherNight, run: done(() => update((p) => ({ ...p, theme: "dark" }))) },
      ...(dir ? [{ group: t("desktop.palette.group.settings"), label: t("desktop.run_settings"), detail: displayName(openWorkspaces(prefs).find((w) => w.dir === dir) ?? { dir }), icon: mdiTuneVariant, run: done(() => onSettings("workspaces", dir)) }] : []),
    );
    return out;
  }, [dir, custom, chats, docPages, prefs, update, onClose, onOpenWorkspace, onSettings, conversation, voiceOn]);

  const shown = paletteResults(fileItems, items, query, textItems);
  useEffect(() => setPick(0), [query]);
  // In braces: Chromium's scrollIntoView returns a promise, which React would take for a cleanup.
  useEffect(() => {
    list.current?.querySelector(".palette-item.on")?.scrollIntoView({ block: "nearest" });
  }, [pick]);

  let lastGroup = "";
  return (
    <div className="scrim palette-scrim" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      {/* The title bar still moves the window, without closing this. */}
      <div className="scrim-drag drag-region" aria-hidden />
      <div className="palette" role="dialog" aria-modal="true" aria-label={t("desktop.palette.label")} ref={box}>
        <div className="palette-search">
          <Icon path={mdiMagnify} />
          <input
            ref={input}
            value={query}
            placeholder={t("desktop.palette.placeholder")}
            aria-label={t("desktop.search")}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault();
                if (shown.length) setPick((p) => (p + (e.key === "ArrowDown" ? 1 : shown.length - 1)) % shown.length);
              } else if (e.key === "Enter") {
                e.preventDefault();
                shown[pick]?.run();
              }
            }}
          />
        </div>
        <div className="palette-list" ref={list} role="listbox">
          {shown.length === 0 && <p className="palette-empty muted">{t("desktop.palette.none")}</p>}
          {shown.map((it, i) => {
            const head = it.group !== lastGroup && !query ? <div className="palette-group">{it.group}</div> : null;
            lastGroup = it.group;
            return (
              <div key={`${it.group}:${it.label}:${i}`}>
                {head}
                <button role="option" aria-selected={i === pick} className={`palette-item ${i === pick ? "on" : ""}`} onMouseEnter={() => setPick(i)} onClick={it.run}>
                  {it.icon && <Icon path={it.icon} />}
                  <span className="ellipsis">{it.label}</span>
                  {it.detail && <span className="detail ellipsis muted t-body-sm">{it.detail}</span>}
                </button>
              </div>
            );
          })}
        </div>
        <div className="palette-foot t-body-sm muted">
          <kbd>↑</kbd>
          <kbd>↓</kbd> {t("desktop.keys.choose")} · <kbd>{t("desktop.keys.enter")}</kbd> {t("desktop.keys.run")} · <kbd>{t("desktop.keys.esc")}</kbd> {t("desktop.keys.close")}
        </div>
      </div>
    </div>
  );
}
