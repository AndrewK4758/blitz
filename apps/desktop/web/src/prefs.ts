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

// The window's own settings and the workspaces it knows, as the Go side
// keeps them in ~/.blitz/desktop.json. The helpers here are pure, so the
// rules for opening, closing and editing workspaces are tested alone.
import type { ThemePref } from "./theme";
import { darkThemes, lightThemes, type DarkThemeId, type LightThemeId } from "@blitz/webui";

/**
 * A workspace as the window knows it: its folder, the name, description
 * and colour the user gave it, and whether it's open.
 */
export interface WorkspacePrefs {
  dir: string;
  name?: string; // "" or unset shows the directory's name
  description?: string;
  color?: string;
  open: boolean;
  /** When (ms since 1970) its Workers view was last shown: failed runs since are badged. */
  workers_seen?: number;
}

/** The window's own settings (everything else belongs to the service). */
export interface Prefs {
  theme: ThemePref;
  workspaces: WorkspacePrefs[];
  active?: string;
  show_thoughts: boolean;
  /** Whether the chat session history sidebar is pinned open beside the conversation. */
  chat_sidebar_pinned: boolean;
  density: "comfortable" | "compact";
  /** Where the chat input sits: under the conversation, or pinned across the window's foot. */
  composer: "panel" | "pinned";
  notifications: "on" | "off";
  /** The window's language: "system" (the default) or a catalog's tag. */
  language: string;
  /** The Files shelf beside the conversation. */
  files: boolean;
  /** List hidden files: dotfiles, files git ignores, the agent's blocked paths. */
  show_hidden: boolean;
  /** The chat panel's width in pixels (0: a third of the window). */
  chat_width: number;
  /** The Files shelf's width in pixels (0: its default). */
  files_width: number;
  /** How the tree orders a folder (FIL-48). */
  files_sort: "folders" | "mixed" | "type";
  /** Related files (tests, lock files) nested under their file (FIL-48). */
  files_nest: boolean;
  /** Single-child folder chains on one row (FIL-47). */
  files_compact: "on" | "off";
  /** The tree shows the open tab's file (FIL-75). */
  files_follow: "on" | "off";
  /** How wide the conversation runs: the whole panel, or a readable column. */
  width: "full" | "readable";
  /** How wide a document (Markdown in Preview and Visual) runs: the whole editor, or a readable column. */
  doc_width: "full" | "readable";
  /** The editor's and documents' zoom, in percent (50–200). */
  editor_zoom: number;
  /** A background task that ends while nothing runs starts a turn about it. */
  task_continue: boolean;
  /** Advanced settings shown (simpleMode.ts); off, novices see what they need. */
  advanced: boolean;
  /** Glass: translucent, blurred surfaces ("off": solid ones); Blitz's own themes only. */
  transparency: "on" | "off";
  /** The colour theme for light, and for dark (theme.ts's lightThemes, darkThemes). */
  light_theme: LightThemeId;
  dark_theme: DarkThemeId;
  /** Linux: the window draws with the graphics card where it can ("off": in software; read when the app starts). */
  gpu: "on" | "off";
  /** The app's updates: looked for when it opens (every five days at most) and downloaded, ready to restart ("off": not). */
  updates: "auto" | "off";
  /** The user's CSS for Markdown previews in each theme, over the defaults (FIL-57). */
  markdown_css_light: string;
  markdown_css_dark: string;
  /** The terminal's font family ("": the bundled MesloLGS Nerd Font Mono) and size in pixels (8–32), spec_062 TRM-25. */
  terminal_font: string;
  terminal_font_size: number;
  /** The microphone voice uses, by device ID ("": the system's), spec_063 VOX-04. */
  voice_mic: string;
}

/** The most Markdown CSS kept for a theme, in UTF-16 units (the Go side caps bytes). */
export const maxMarkdownCSS = 64 * 1024;

/** The settings before any are saved. */
export const defaultPrefs: Prefs = {
  theme: "system",
  workspaces: [],
  show_thoughts: false,
  chat_sidebar_pinned: false,
  density: "comfortable",
  composer: "pinned",
  notifications: "on",
  language: "system",
  files: false,
  show_hidden: false,
  chat_width: 0,
  files_width: 0,
  files_sort: "folders",
  files_nest: false,
  files_compact: "on",
  files_follow: "on",
  task_continue: false,
  advanced: false,
  width: "full",
  doc_width: "full",
  editor_zoom: 100,
  transparency: "on",
  light_theme: "blitz",
  dark_theme: "blitz",
  gpu: "on",
  updates: "auto",
  markdown_css_light: "",
  markdown_css_dark: "",
  terminal_font: "",
  terminal_font_size: 13,
  voice_mic: "",
};

// Saved CSS: a string, no longer than the cap.
const css = (v: unknown) => (typeof v === "string" ? v.slice(0, maxMarkdownCSS) : "");

// A saved width: whole pixels, 0 when unset or unlikely.
const pixels = (v: unknown) => (typeof v === "number" && v >= 0 && v <= 10000 ? Math.round(v) : 0);

const pick = <T extends string>(v: unknown, allowed: readonly T[], fallback: T): T => (allowed.includes(v as T) ? (v as T) : fallback);

/**
 * Makes preferences from whatever was loaded (the Go side, localStorage,
 * or an older file): every field of the right type, else its default.
 */
export function normalizePrefs(raw: unknown): Prefs {
  const r = (raw && typeof raw === "object" ? raw : {}) as Record<string, unknown>;
  const list = Array.isArray(r.workspaces) ? r.workspaces : [];
  const workspaces: WorkspacePrefs[] = list
    .filter((w): w is Record<string, unknown> => !!w && typeof w === "object" && typeof (w as { dir?: unknown }).dir === "string" && (w as { dir: string }).dir !== "")
    .map((w) => ({
      dir: w.dir as string,
      name: typeof w.name === "string" ? w.name : undefined,
      description: typeof w.description === "string" ? w.description : undefined,
      color: typeof w.color === "string" ? w.color : undefined,
      open: w.open === true,
      workers_seen: typeof w.workers_seen === "number" && w.workers_seen > 0 ? w.workers_seen : undefined,
    }));
  const active = typeof r.active === "string" && workspaces.some((w) => w.open && w.dir === r.active) ? r.active : workspaces.find((w) => w.open)?.dir;
  return {
    theme: pick(r.theme, ["system", "light", "dark"] as const, "system"),
    workspaces,
    active,
    show_thoughts: r.show_thoughts === true,
    chat_sidebar_pinned: r.chat_sidebar_pinned === true,
    density: pick(r.density, ["comfortable", "compact"] as const, "comfortable"),
    composer: pick(r.composer, ["panel", "pinned"] as const, "pinned"),
    notifications: pick(r.notifications, ["on", "off"] as const, "on"),
    language: typeof r.language === "string" && /^[A-Za-z]{2,3}(-[A-Za-z0-9]+)*$|^system$/.test(r.language) ? r.language : "system",
    files: r.files === true,
    show_hidden: r.show_hidden === true,
    width: pick(r.width, ["full", "readable"] as const, "full"),
    doc_width: pick(r.doc_width, ["full", "readable"] as const, "full"),
    editor_zoom: typeof r.editor_zoom === "number" && r.editor_zoom >= 50 && r.editor_zoom <= 200 ? Math.round(r.editor_zoom) : 100,
    task_continue: r.task_continue === true,
    advanced: r.advanced === true,
    transparency: pick(r.transparency, ["on", "off"] as const, "on"),
    light_theme: pick(r.light_theme, lightThemes.map((x) => x.id), "blitz"),
    dark_theme: pick(r.dark_theme, darkThemes.map((x) => x.id), "blitz"),
    gpu: pick(r.gpu, ["on", "off"] as const, "on"),
    updates: pick(r.updates, ["auto", "off"] as const, "auto"),
    chat_width: pixels(r.chat_width),
    files_width: pixels(r.files_width),
    files_sort: pick(r.files_sort, ["folders", "mixed", "type"] as const, "folders"),
    files_nest: r.files_nest === true,
    files_compact: pick(r.files_compact, ["on", "off"] as const, "on"),
    files_follow: pick(r.files_follow, ["on", "off"] as const, "on"),
    markdown_css_light: css(r.markdown_css_light),
    markdown_css_dark: css(r.markdown_css_dark),
    terminal_font: typeof r.terminal_font === "string" && r.terminal_font.trim().length <= 200 ? r.terminal_font.trim() : "",
    terminal_font_size: typeof r.terminal_font_size === "number" && r.terminal_font_size >= 8 && r.terminal_font_size <= 32 ? Math.round(r.terminal_font_size) : 13,
    voice_mic: typeof r.voice_mic === "string" && r.voice_mic.length <= 200 ? r.voice_mic : "",
  };
}

/** The last element of a directory path. */
export function baseName(dir: string): string {
  const parts = dir.replace(/[/\\]+$/, "").split(/[/\\]/);
  return parts[parts.length - 1] || dir;
}

/** The name a workspace is shown by. */
export function displayName(w: Pick<WorkspacePrefs, "dir" | "name">): string {
  return w.name?.trim() || baseName(w.dir);
}

/** The open workspaces, in tab order. */
export const openWorkspaces = (p: Prefs) => p.workspaces.filter((w) => w.open);
/** The closed workspaces, most recent first. */
export const recentWorkspaces = (p: Prefs) => p.workspaces.filter((w) => !w.open);

/** Opens dir (keeping what the window remembers about it) and shows it. */
export function openWorkspace(p: Prefs, dir: string): Prefs {
  const known = p.workspaces.find((w) => w.dir === dir);
  if (known?.open) return { ...p, active: dir };
  const rest = p.workspaces.filter((w) => w.dir !== dir);
  const opened = { ...(known ?? { dir }), open: true };
  const open = rest.filter((w) => w.open);
  return { ...p, workspaces: [...open, opened, ...rest.filter((w) => !w.open)], active: dir };
}

/**
 * Closes dir: it moves to the front of the recent ones, and the tab next
 * to it (after, else before) is shown if it was.
 */
export function closeWorkspace(p: Prefs, dir: string): Prefs {
  const open = openWorkspaces(p);
  const i = open.findIndex((w) => w.dir === dir);
  if (i < 0) return p;
  const closed = { ...open[i], open: false };
  const stillOpen = open.filter((w) => w.dir !== dir);
  let active = p.active;
  if (active === dir) active = (open[i + 1] ?? open[i - 1])?.dir;
  return { ...p, workspaces: [...stillOpen, closed, ...recentWorkspaces(p).filter((w) => w.dir !== dir)], active };
}

/** Forgets a closed workspace. */
export function forgetWorkspace(p: Prefs, dir: string): Prefs {
  return { ...p, workspaces: p.workspaces.filter((w) => w.open || w.dir !== dir) };
}

/** Changes a workspace's name, description or colour. */
export function editWorkspace(p: Prefs, dir: string, change: Partial<Pick<WorkspacePrefs, "name" | "description" | "color">>): Prefs {
  return {
    ...p,
    workspaces: p.workspaces.map((w) =>
      w.dir === dir
        ? {
            ...w,
            ...change,
            name: (change.name ?? w.name)?.trim(),
            description: (change.description ?? w.description)?.trim(),
          }
        : w,
    ),
  };
}

/** Moves an open workspace to position to among the open ones. */
export function moveWorkspace(p: Prefs, dir: string, to: number): Prefs {
  const open = openWorkspaces(p);
  const from = open.findIndex((w) => w.dir === dir);
  if (from < 0) return p;
  const [w] = open.splice(from, 1);
  open.splice(Math.max(0, Math.min(to, open.length)), 0, w);
  return { ...p, workspaces: [...open, ...recentWorkspaces(p)] };
}

/** What a PrefsKeeper does with the preferences: shows them, saves them, and tells of an error. */
export interface PrefsIO {
  show: (p: Prefs) => void;
  save: (p: Prefs) => Promise<unknown>;
  error: (e: unknown) => void;
}

/**
 * Keeps the window's preferences as they change, one save after another so
 * the file ends with the latest. Nothing is saved before they've loaded: a
 * change made sooner (a blitz:// link opening a workspace at launch) waits
 * and is made to what loads. When they couldn't be read, nothing is saved
 * at all, so the defaults never replace the user's file.
 */
export class PrefsKeeper {
  private current: Prefs = defaultPrefs;
  private phase: "loading" | "loaded" | "unread" = "loading";
  private waiting: ((p: Prefs) => Prefs)[] = [];
  private saving: Promise<unknown> = Promise.resolve();

  constructor(private io: PrefsIO) {}

  /** The preferences now. */
  get prefs(): Prefs {
    return this.current;
  }

  /** Takes the preferences loaded, with the changes made while they loaded (then saved). */
  loaded(p: Prefs) {
    if (this.phase !== "loading") return;
    this.phase = "loaded";
    const waiting = this.waiting;
    this.waiting = [];
    this.current = waiting.reduce((acc, f) => f(acc), p);
    this.io.show(this.current);
    if (waiting.length) this.save();
  }

  /** The preferences couldn't be read: changes are kept for this window only. */
  unread(e: unknown) {
    if (this.phase !== "loading") return;
    this.phase = "unread";
    this.waiting = [];
    this.io.error(e);
  }

  /** Changes the preferences: shown at once, saved once they've loaded. */
  update(f: (p: Prefs) => Prefs) {
    if (this.phase === "loading") this.waiting.push(f);
    this.current = f(this.current);
    this.io.show(this.current);
    if (this.phase === "loaded") this.save();
  }

  /** Resolves once the saves asked for so far are done. */
  saved(): Promise<unknown> {
    return this.saving;
  }

  private save() {
    const next = this.current;
    this.saving = this.saving.then(() => this.io.save(next).catch((e) => this.io.error(e)));
  }
}
