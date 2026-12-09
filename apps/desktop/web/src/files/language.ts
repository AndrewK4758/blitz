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

// Language servers in the editor (spec_037_visual_editor §5): the
// workspace's documents on the service's LanguageService, and the
// CodeMirror extension that gives a file completion, problems, hover and
// go to definition from them. The service shares the agent's servers; a
// window's documents last while it keeps them (every 30 s). A code block
// in a Markdown file is a document of its own (§7): keyed by the file's
// path and the block's ID, its lines are the block's.
import { snippet, type Completion, type CompletionContext, type CompletionResult } from "@codemirror/autocomplete";
import { lintGutter, setDiagnostics, type Diagnostic } from "@codemirror/lint";
import { EditorSelection, EditorState, StateEffect, StateField, type Extension, type Range, type Text } from "@codemirror/state";
import { Decoration, EditorView, hoverTooltip, keymap, ViewPlugin, type DecorationSet, type ViewUpdate } from "@codemirror/view";
import { language as api } from "../api";
import { reason } from "../errors";
import { ServerState, type CompletionItem, type SemanticToken, type SourceLocation, type TextEdit } from "../gen/blitz/v1/language_pb";

/** This window's ID: its documents are its own, and close when it goes. */
export const clientId = typeof crypto !== "undefined" && "randomUUID" in crypto ? crypto.randomUUID() : `w-${Date.now()}-${Math.random()}`;

/** How a file's language server is, for the status bar. */
export interface LanguageStatus {
  language: string;
  state: ServerState;
  /** Why it's missing, failed or untrusted. */
  detail: string;
  /** What to install, when missing. */
  install: string;
  errors: number;
  warnings: number;
}

/** A problem in a file, in 1-based lines and columns. */
export interface Problem {
  from: { line: number; column: number };
  to: { line: number; column: number };
  severity: "error" | "warning" | "info" | "hint";
  message: string;
  source: string;
}

/** A code block in a Markdown file: its language as an extension (".go") and its ID. */
export interface BlockRef {
  extension: string;
  id: string;
}

/** The session's key for path's document, or for a block in it. */
export function docKey(path: string, block?: BlockRef): string {
  return block ? `${path}\u0000${block.id}${block.extension}` : path;
}

interface Doc {
  key: string;
  path: string;
  block?: BlockRef;
  id: string;
  language: string;
  state: ServerState;
  detail: string;
  install: string;
  text: string;
  version: number;
  sent: number;
  timer?: ReturnType<typeof setTimeout>;
  opening?: Promise<void>;
  problems?: { version: number; list: Problem[] };
  /** Its server's state is being asked for (awaitReady). */
  asking?: boolean;
  /** When opening it on the service failed: tried again on a change after keepEvery. */
  failedAt?: number;
}

// How long typing waits before the text goes to the server, and how often
// the window keeps its documents.
const changeDelay = 150;
const keepEvery = 30_000;

const sessions = new Map<string, LanguageSession>();

/** The listeners' key for every document's changes (no path has it). */
const anyKey = "\u0000*";

/** The language session of the workspace in dir. */
export function languageSession(dir: string): LanguageSession {
  let s = sessions.get(dir);
  if (!s) {
    s = new LanguageSession(dir);
    sessions.set(dir, s);
  }
  return s;
}

/**
 * Ends the language session of the workspace in dir (it closed, or
 * remounted on a reconnect): its documents close on the service, and the
 * keeping and watching stop.
 */
export function endLanguageSession(dir: string) {
  sessions.get(dir)?.closeAll();
  sessions.delete(dir);
}

/** A workspace's documents on its language servers. */
export class LanguageSession {
  private docs = new Map<string, Doc>();
  private listeners = new Map<string, Set<() => void>>();
  private keeper?: ReturnType<typeof setInterval>;
  private watching?: AbortController;

  constructor(readonly dir: string) {}

  /** Calls f when key's problems or server state change. */
  subscribe(key: string, f: () => void): () => void {
    let set = this.listeners.get(key);
    if (!set) this.listeners.set(key, (set = new Set()));
    set.add(f);
    return () => set.delete(f);
  }

  private notify(key: string) {
    for (const f of this.listeners.get(key) ?? []) f();
    for (const f of this.listeners.get(anyKey) ?? []) f();
  }

  /** Calls f when any document's problems or server state change. */
  subscribeAll(f: () => void): () => void {
    return this.subscribe(anyKey, f);
  }

  /**
   * The worst problem of each open file with errors or warnings, by its
   * workspace path (the Files tree's colours, FIL-46); a block's problems
   * count for the file it's in.
   */
  worstProblems(): Map<string, "error" | "warning"> {
    const out = new Map<string, "error" | "warning">();
    for (const d of this.docs.values()) {
      const list = d.problems?.list ?? [];
      if (list.some((p) => p.severity === "error")) out.set(d.path, "error");
      else if (list.some((p) => p.severity === "warning") && out.get(d.path) !== "error") out.set(d.path, "warning");
    }
    return out;
  }

  /** How key's server is, and its problems' counts (undefined: not open). */
  status(key: string): LanguageStatus | undefined {
    const d = this.docs.get(key);
    if (!d || d.state === ServerState.NONE) return undefined;
    const list = d.problems?.list ?? [];
    return {
      language: d.language,
      state: d.state,
      detail: d.detail,
      install: d.install,
      errors: list.filter((p) => p.severity === "error").length,
      warnings: list.filter((p) => p.severity === "warning").length,
    };
  }

  /** key's problems for the text the editor has now (none while older). */
  problems(key: string): Problem[] | undefined {
    const d = this.docs.get(key);
    if (!d?.problems || d.problems.version !== d.version) return undefined;
    return d.problems.list;
  }

  /** Opens path (or a block in it) with text, once; later calls only change its text. */
  open(path: string, text: string, block?: BlockRef): Promise<void> {
    const key = docKey(path, block);
    const d = this.docs.get(key);
    if (d) {
      if (d.text !== text) this.change(key, text);
      return d.opening ?? Promise.resolve();
    }
    const doc: Doc = { key, path, block, id: "", language: "", state: ServerState.STARTING, detail: "", install: "", text, version: 1, sent: 1 };
    this.docs.set(key, doc);
    doc.opening = this.openOnServer(doc);
    return doc.opening;
  }

  private async openOnServer(doc: Doc) {
    try {
      const r = await api.openDocument({ workspace: this.dir, client: clientId, path: doc.path, text: doc.text, version: BigInt(doc.version), block: doc.block });
      Object.assign(doc, { id: r.document, language: r.language, state: r.state, detail: r.detail, install: r.install, sent: doc.version });
    } catch {
      doc.state = ServerState.NONE; // no language service here (an older service, the fake): the editor goes on without
      doc.failedAt = Date.now();
    }
    doc.opening = undefined;
    if (doc.id) {
      this.start();
      if (doc.version !== doc.sent) void this.flush(doc.key);
      if (doc.state === ServerState.STARTING) this.awaitReady(doc);
    }
    this.notify(doc.key);
  }

  // A server being started: its state is asked for again until it settles.
  // After its tries, the next keep asks again (a slow server isn't left
  // "starting" for good).
  private awaitReady(doc: Doc, tries = 30) {
    doc.asking = true;
    setTimeout(async () => {
      if (this.docs.get(doc.key) !== doc || tries === 0) {
        doc.asking = false;
        return;
      }
      try {
        const st = await api.getLanguageStatus({ workspace: this.dir });
        const server = st.servers.find((s) => s.language === doc.language);
        if (server && server.state !== ServerState.STARTING && server.state !== ServerState.IDLE) {
          Object.assign(doc, { state: server.state, detail: server.error, install: server.install, asking: false });
          this.notify(doc.key);
          return;
        }
      } catch {
        // asked again below
      }
      this.awaitReady(doc, tries - 1);
    }, 1000);
  }

  /** The editor's text changed: it goes to the server shortly. */
  change(key: string, text: string) {
    const d = this.docs.get(key);
    if (!d || d.text === text) return;
    // A document the service couldn't open (it was away) is tried again,
    // at most every keepEvery.
    if (d.failedAt !== undefined && Date.now() - d.failedAt >= keepEvery) {
      this.docs.delete(key);
      void this.open(d.path, text, d.block);
      return;
    }
    d.text = text;
    d.version++;
    clearTimeout(d.timer);
    d.timer = setTimeout(() => void this.flush(key), changeDelay);
  }

  /** Sends key's latest text now (before a request about it). */
  async flush(key: string): Promise<Doc | undefined> {
    const d = this.docs.get(key);
    if (!d) return undefined;
    await d.opening;
    clearTimeout(d.timer);
    if (!d.id || d.sent === d.version) return d;
    const version = d.version;
    try {
      await api.changeDocument({ workspace: this.dir, document: d.id, version: BigInt(version), text: d.text });
      d.sent = Math.max(d.sent, version);
    } catch (e) {
      if (reason(e) === "UNKNOWN_DOCUMENT") await this.reopen(d);
    }
    return d;
  }

  // A document the service closed (the window was away too long): opened
  // again with the text it has now.
  private async reopen(d: Doc) {
    this.docs.delete(d.key);
    await this.open(d.path, d.text, d.block);
  }

  /** The editor closed key's document. */
  close(key: string) {
    const d = this.docs.get(key);
    if (!d) return;
    clearTimeout(d.timer);
    this.docs.delete(key);
    if (d.id) void api.closeDocument({ workspace: this.dir, document: d.id }).catch(() => {});
    if (this.docs.size === 0) this.stop();
  }

  /** Closes every document. */
  closeAll() {
    for (const key of [...this.docs.keys()]) this.close(key);
    this.stop();
  }

  /** Renames an open document's path, and its blocks' (moved in the Files shelf). */
  moved(from: string, to: string) {
    for (const d of [...this.docs.values()]) {
      if (d.path !== from) continue;
      this.close(d.key);
      void this.open(to, d.text, d.block);
    }
  }

  /** The version of key's text the editor has now (undefined: not open). */
  version(key: string): number | undefined {
    return this.docs.get(key)?.version;
  }

  /** The document and its version, ready for a request (undefined: no server). */
  async ready(key: string): Promise<{ id: string; version: bigint } | undefined> {
    const d = await this.flush(key);
    if (!d?.id || (d.state !== ServerState.READY && d.state !== ServerState.STARTING)) return undefined;
    return { id: d.id, version: BigInt(d.version) };
  }

  // Keeping the documents, and watching their problems, while any is open.
  private start() {
    this.keeper ??= setInterval(() => void this.keep(), keepEvery);
    if (!this.watching) void this.watch();
  }

  private stop() {
    clearInterval(this.keeper);
    this.keeper = undefined;
    this.watching?.abort();
    this.watching = undefined;
  }

  private async keep() {
    try {
      const r = await api.keepDocuments({ workspace: this.dir, client: clientId });
      const open = new Set(r.documents);
      for (const d of [...this.docs.values()]) if (d.id && !open.has(d.id)) await this.reopen(d);
      for (const d of this.docs.values()) if (d.id && d.state === ServerState.STARTING && !d.asking) this.awaitReady(d, 1);
    } catch {
      // the service is away: the next keep will tell
    }
  }

  private async watch() {
    const ctl = new AbortController();
    this.watching = ctl;
    while (!ctl.signal.aborted) {
      try {
        for await (const m of api.watchDiagnostics({ workspace: this.dir, client: clientId }, { signal: ctl.signal })) {
          // The page server's keepalives are empty messages: no document
          // (a document still opening has no ID either).
          if (!m.document) continue;
          const d = [...this.docs.values()].find((x) => x.id === m.document);
          if (!d) continue;
          d.problems = {
            version: Number(m.version),
            list: m.diagnostics.map((x) => ({
              from: { line: x.range?.start?.line ?? 1, column: x.range?.start?.column ?? 1 },
              to: { line: x.range?.end?.line ?? 1, column: x.range?.end?.column ?? 1 },
              severity: severityOf(x.severity),
              message: x.message,
              source: x.source,
            })),
          };
          this.notify(d.key);
        }
      } catch {
        // the stream broke (the service restarted): watch again shortly
      }
      if (!ctl.signal.aborted) await new Promise((r) => setTimeout(r, 2000));
    }
  }
}

function severityOf(s: string): Problem["severity"] {
  return s === "error" || s === "warning" || s === "hint" ? s : "info";
}

/** A position (1-based line and column) in doc, clamped to it. */
export function offsetOf(doc: Text, line: number, column: number): number {
  const l = doc.line(Math.min(Math.max(1, line), doc.lines));
  return Math.min(l.from + Math.max(0, column - 1), l.to);
}

/** pos in doc as a 1-based line and column. */
export function positionOf(doc: Text, pos: number): { line: number; column: number } {
  const l = doc.lineAt(pos);
  return { line: l.number, column: pos - l.from + 1 };
}

/** The editor's problems for doc: CodeMirror's diagnostics. */
export function diagnosticsOf(doc: Text, problems: Problem[]): Diagnostic[] {
  return problems.map((p) => {
    const from = offsetOf(doc, p.from.line, p.from.column);
    const to = Math.max(from, offsetOf(doc, p.to.line, p.to.column));
    return { from, to, severity: p.severity, message: p.message, source: p.source || undefined };
  });
}

/** LSP's snippet syntax ($1, ${2:name}, $0) as CodeMirror's (${1}, ${2:name}, ${0}). */
export function snippetTemplate(text: string): string {
  return text.replace(/\$(\d+)/g, "${$1}");
}

// LSP's completion kinds as CodeMirror's icon types.
const completionTypes: Record<string, string> = {
  function: "function",
  method: "method",
  constructor: "function",
  field: "property",
  property: "property",
  variable: "variable",
  class: "class",
  struct: "class",
  interface: "interface",
  module: "namespace",
  keyword: "keyword",
  constant: "constant",
  enum: "enum",
  "enum member": "constant",
  "type parameter": "type",
  snippet: "text",
};

/** A server's completion item as CodeMirror's: ranked first, in the server's order. */
export function completionOf(item: CompletionItem, index: number, count: number, info?: (text: string) => Node): Completion {
  return {
    label: item.label,
    detail: item.detail || undefined,
    type: completionTypes[item.kind],
    info: item.documentation && info ? () => info(item.documentation) : undefined,
    // The server's order, above the file's words (CodeMirror sorts by
    // boost, -99 to 99, before the match score).
    boost: Math.round(99 - (98 * index) / Math.max(1, count)),
    apply: (view, _c, from, to) => applyCompletion(view, item, from, to),
  };
}

// Applies a completion: its extra edits (an import) first, then its text,
// a snippet's fields to Tab through.
function applyCompletion(view: EditorView, item: CompletionItem, from: number, to: number) {
  const doc = view.state.doc;
  const extra = item.additionalEdits.map((e) => editChange(doc, e));
  let [start, end] = [from, to];
  let text = item.insertText;
  if (item.edit) {
    const c = editChange(doc, item.edit);
    [start, end, text] = [c.from, Math.max(c.to, to), item.edit.text];
  }
  if (extra.length > 0) {
    const tr = view.state.update({ changes: extra });
    view.dispatch(tr);
    [start, end] = [tr.changes.mapPos(start, 1), tr.changes.mapPos(end, 1)];
  }
  if (item.snippet) {
    snippet(snippetTemplate(text))(view, { label: item.label }, start, end);
    return;
  }
  view.dispatch({ changes: { from: start, to: end, insert: text }, selection: EditorSelection.cursor(start + text.length), scrollIntoView: true, userEvent: "input.complete" });
}

function editChange(doc: Text, e: TextEdit) {
  const s = e.range?.start, n = e.range?.end;
  const from = offsetOf(doc, s?.line ?? 1, s?.column ?? 1);
  return { from, to: Math.max(from, offsetOf(doc, n?.line ?? 1, n?.column ?? 1)), insert: e.text };
}

// Semantic tokens (spec_037 VE-38): a file the editor has no grammar for
// is colored from its language server's tokens, in the theme's colours.

const semanticMarks = new Map<string, Decoration>();

/** A token's mark: a class for its type and one for each modifier (cm-sem-keyword cm-sem-m-readonly). */
function semanticMark(t: SemanticToken): Decoration | undefined {
  const classes = [t.type && `cm-sem-${t.type}`, ...t.modifiers.map((m) => `cm-sem-m-${m}`)].filter(Boolean).join(" ");
  if (!classes) return undefined;
  let mark = semanticMarks.get(classes);
  if (!mark) semanticMarks.set(classes, (mark = Decoration.mark({ class: classes })));
  return mark;
}

/** tokens as decorations over doc (clamped to it; empty ones dropped). */
export function semanticDecorations(doc: Text, tokens: SemanticToken[]): DecorationSet {
  const ranges: Range<Decoration>[] = [];
  for (const t of tokens) {
    const mark = semanticMark(t);
    const s = t.range?.start, e = t.range?.end;
    if (!mark || !s || !e) continue;
    const from = offsetOf(doc, s.line, s.column);
    const to = offsetOf(doc, e.line, e.column);
    if (to > from) ranges.push(mark.range(from, to));
  }
  return Decoration.set(ranges, true);
}

/** Replaces a view's semantic tokens. */
export const setSemanticTokens = StateEffect.define<DecorationSet>();

/** A view's semantic tokens: moved with its edits until fresh ones come, so colour never flickers off. */
export const semanticTokensField = StateField.define<DecorationSet>({
  create: () => Decoration.none,
  update(deco, tr) {
    deco = deco.map(tr.changes);
    for (const e of tr.effects) if (e.is(setSemanticTokens)) deco = e.value;
    return deco;
  },
  provide: (f) => EditorView.decorations.from(f),
});

/**
 * key's semantic tokens as decorations over doc, for the text the editor
 * has now: undefined when there's no server, the request fails, or the
 * text changed meanwhile (an answer about older text is dropped).
 */
export async function semanticTokensFor(session: LanguageSession, key: string, doc: () => Text): Promise<DecorationSet | undefined> {
  const d = await session.ready(key);
  if (!d) return undefined;
  try {
    const r = await api.semanticTokens({ workspace: session.dir, document: d.id, version: d.version });
    if (session.version(key) !== Number(d.version)) return undefined;
    return semanticDecorations(doc(), r.tokens);
  } catch {
    return undefined; // stale, or the server's away: the colours there are stay
  }
}

// LSP's standard token types in the conversation's code colours (app.css
// --hl-*), as the editor's own highlighting uses them.
const semanticTheme = EditorView.baseTheme({
  ".cm-sem-keyword, .cm-sem-modifier": { color: "var(--hl-keyword)" },
  ".cm-sem-string, .cm-sem-regexp": { color: "var(--hl-string)" },
  ".cm-sem-number": { color: "var(--hl-number)" },
  ".cm-sem-comment": { color: "var(--hl-comment)", fontStyle: "italic" },
  ".cm-sem-function, .cm-sem-method, .cm-sem-macro, .cm-sem-event": { color: "var(--hl-title)" },
  ".cm-sem-type, .cm-sem-class, .cm-sem-enum, .cm-sem-interface, .cm-sem-struct, .cm-sem-typeParameter, .cm-sem-namespace": { color: "var(--hl-type)" },
  ".cm-sem-property, .cm-sem-enumMember": { color: "var(--hl-attr)" },
  ".cm-sem-decorator": { color: "var(--hl-meta)" },
  ".cm-sem-m-deprecated": { textDecoration: "line-through" },
});

/** Colours a view from its document's semantic tokens: asked for after each change and when its server's state changes. */
function semanticColouring(session: LanguageSession, key: string): Extension {
  const plugin = ViewPlugin.define((view) => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    let asked: number | undefined;
    let alive = true;
    const ask = async () => {
      const version = session.version(key);
      if (version === undefined || version === asked) return;
      asked = version;
      const deco = await semanticTokensFor(session, key, () => view.state.doc);
      if (!alive) return;
      if (deco) view.dispatch({ effects: setSemanticTokens.of(deco) });
      else asked = undefined; // asked again on the next change or state change
    };
    const schedule = () => {
      clearTimeout(timer);
      timer = setTimeout(() => void ask(), changeDelay);
    };
    const off = session.subscribe(key, schedule);
    schedule();
    return {
      update(u: ViewUpdate) {
        if (u.docChanged) schedule();
      },
      destroy() {
        alive = false;
        clearTimeout(timer);
        off();
      },
    };
  });
  return [semanticTokensField, semanticTheme, plugin];
}

/** What the editor asks the page to do for the language extension. */
export interface LanguageHooks {
  /** Opens a workspace file at a line and column. */
  open: (path: string, line: number, column: number) => void;
  /** Says where a definition outside the workspace is. */
  outside: (loc: SourceLocation) => void;
  /** Renders Markdown (hover, documentation) into a new element. */
  markdown: (text: string) => { dom: HTMLElement; destroy: () => void };
}

/**
 * The extension that puts a file on its language server: its text kept in
 * step, completion beside the editor's own, problems underlined and in the
 * gutter, hover after 400 ms, and ⌘-click or F12 to a definition. With
 * semantic (the editor has no grammar for the file), it's coloured from
 * the server's semantic tokens too.
 */
export function languageExtension(dir: string, path: string, hooks: LanguageHooks, block?: BlockRef, semantic = false): Extension {
  const session = languageSession(dir);
  const key = docKey(path, block);

  const complete = async (ctx: CompletionContext): Promise<CompletionResult | null> => {
    const word = ctx.matchBefore(/[\w$]*/);
    const before = ctx.state.sliceDoc(Math.max(0, ctx.pos - 1), ctx.pos);
    const trigger = ".:>".includes(before) && before !== "" ? before : "";
    if (!ctx.explicit && !trigger && (!word || word.from === word.to)) return null;
    const doc = await session.ready(key);
    if (!doc || ctx.aborted) return null;
    const pos = positionOf(ctx.state.doc, ctx.pos);
    try {
      const r = await api.complete({ workspace: dir, document: doc.id, version: doc.version, position: pos, trigger });
      if (r.items.length === 0) return null;
      const info = (text: string) => {
        const m = hooks.markdown(text);
        return m.dom;
      };
      return {
        from: word ? word.from : ctx.pos,
        options: r.items.map((item, i) => completionOf(item, i, r.items.length, info)),
        validFor: r.incomplete ? undefined : /^[\w$]*$/,
      };
    } catch {
      return null; // a stale version, or the server's away: the editor's own completion still shows
    }
  };

  const hover = hoverTooltip(
    async (view, pos) => {
      const doc = await session.ready(key);
      if (!doc) return null;
      const word = view.state.wordAt(pos);
      try {
        const r = await api.hover({ workspace: dir, document: doc.id, version: doc.version, position: positionOf(view.state.doc, pos) });
        if (!r.text.trim()) return null;
        return {
          pos: word?.from ?? pos,
          end: word?.to ?? pos,
          above: true,
          create: () => {
            const m = hooks.markdown(r.text);
            m.dom.classList.add("cm-lsp-hover");
            return { dom: m.dom, destroy: m.destroy };
          },
        };
      } catch {
        return null;
      }
    },
    { hoverTime: 400 },
  );

  const goToDefinition = (view: EditorView, pos: number) => {
    void (async () => {
      const doc = await session.ready(key);
      if (!doc) return;
      try {
        const r = await api.definition({ workspace: dir, document: doc.id, version: doc.version, position: positionOf(view.state.doc, pos) });
        const loc = r.locations[0];
        if (!loc) return;
        if (loc.outside) hooks.outside(loc);
        else if (block ? loc.path === "" : loc.path === path) {
          const at = offsetOf(view.state.doc, loc.line, loc.column);
          view.dispatch({ selection: EditorSelection.cursor(at), effects: EditorView.scrollIntoView(at, { y: "center" }) });
        } else hooks.open(loc.path, loc.line, loc.column);
      } catch {
        // nothing to go to
      }
    })();
    return true;
  };

  // The view's text goes to the session, and the session's problems come
  // back to the view, for the file it shows.
  const sync = ViewPlugin.define((view) => {
    const show = () => {
      const problems = session.problems(key);
      if (problems) view.dispatch(setDiagnostics(view.state, diagnosticsOf(view.state.doc, problems)));
    };
    void session.open(path, view.state.doc.toString(), block);
    const off = session.subscribe(key, () => queueMicrotask(show));
    queueMicrotask(show); // what came while another file was shown
    return {
      update(u: ViewUpdate) {
        if (u.docChanged) session.change(key, u.state.doc.toString());
      },
      destroy: () => {
        off();
        if (block) session.close(key); // a block's document is its view's; a file's is its tab's
      },
    };
  });

  return [
    EditorState.languageData.of(() => [{ autocomplete: complete }]),
    sync,
    semantic ? semanticColouring(session, key) : [],
    lintGutter(),
    hover,
    keymap.of([{ key: "F12", run: (v) => goToDefinition(v, v.state.selection.main.head) }]),
    EditorView.domEventHandlers({
      mousedown: (e, view) => {
        // Only with a server: otherwise ⌘-click adds a cursor, as before.
        if (!(e.metaKey || e.ctrlKey) || e.button !== 0 || session.status(key)?.state !== ServerState.READY) return false;
        const pos = view.posAtCoords({ x: e.clientX, y: e.clientY });
        if (pos === null) return false;
        e.preventDefault();
        return goToDefinition(view, pos);
      },
    }),
  ];
}
