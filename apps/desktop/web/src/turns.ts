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

// What a conversation shows, built from saved messages and a turn's
// events. Pure functions, so the rules (streamed text shown once, tool
// results matched to their calls) are tested without a browser.
import type { JsonObject } from "@bufbuild/protobuf";
import type { Message } from "./gen/blitz/v1/session_pb";
import type { Task, TurnEvent } from "./gen/blitz/v1/turn_pb";
import { t } from "./i18n";
import { reasonText } from "./errors";

/** A source an answer cites: its title, address, and the text it supports. */
export type Citation = { title: string; url: string; text: string };

/**
 * A user message: a prompt (index is its place in the transcript, once
 * known: what /rewind takes), or a message of another kind — sent while
 * the agent worked (steer), a stop hook's request (hook), or the go-ahead
 * for an approved plan (plan).
 */
export type UserEntry = { kind: "user"; text: string; sub?: "steer" | "hook" | "plan" | "aside"; index?: number; images?: { url: string; name: string; web?: string }[] };

/**
 * One item of the conversation as shown: a prompt, model text, a thought,
 * a tool call with its result, or a notice.
 */
export type Entry =
  | UserEntry
  | { kind: "model"; text: string; author: string; open: boolean; citations?: Citation[] }
  | { kind: "thought"; text: string; open: boolean }
  | { kind: "tool"; id: string; name: string; args?: JsonObject; result?: JsonObject }
  | { kind: "notice"; text: string; tone: "info" | "error"; markdown?: boolean }
  // Time to /reflect, said at a chat turn's end (spec_048_harness_learning HE-63).
  | { kind: "reflect"; patterns: number }
  // A file the model made: an image it drew, audio (spec_056 CA-71).
  | { kind: "file"; uri: string; name: string; mime: string; size: number }
  // A ! command the user ran from the composer (WorkspaceService.RunShell):
  // its output as it comes, then how it ended. The agent never sees it.
  | { kind: "shell"; id: string; command: string; output: string; running: boolean; code?: number; error?: string; elapsedMs?: number; truncated?: boolean }
  // A line of a voice conversation, the person's or the voice's (spec_063_voice VOX-16, VOX-22).
  | { kind: "spoken"; who: "person" | "voice"; text: string };

const subKinds: Record<string, UserEntry["sub"]> = { steer: "steer", hook: "hook", plan: "plan" };

/**
 * For each answer in a turn with more than one, the turn's whole answer as
 * Markdown: its model text, in order, keyed by the index of each part. A
 * turn starts at a prompt; steering and hook messages are part of it.
 */
export function turnAnswers(entries: Entry[]): Map<number, string> {
  const out = new Map<number, string>();
  let parts: number[] = [];
  const flush = () => {
    if (parts.length > 1) {
      const text = parts.map((i) => (entries[i] as { text: string }).text.trim()).join("\n\n");
      for (const i of parts) out.set(i, text);
    }
    parts = [];
  };
  entries.forEach((e, i) => {
    if (e.kind === "user" && (e.sub === undefined || e.sub === "aside")) flush();
    else if (e.kind === "model" && e.text.trim()) parts.push(i);
  });
  flush();
  return out;
}

/** A tool call, as an entry. */
export type ToolEntry = Extract<Entry, { kind: "tool" }>;

/** An item of the conversation as drawn: an entry, or a run of tool calls. */
export type Item = { kind: "entry"; at: number; entry: Entry } | { kind: "tools"; at: number; tools: ToolEntry[] };

/**
 * Puts each run of tool calls, one or more, in one item keyed by its first
 * call's index: as calls arrive the item only grows, so what's drawn for it
 * is never replaced (a lone call becoming a group used to remount it).
 */
export function groupTools(entries: Entry[]): Item[] {
  const out: Item[] = [];
  entries.forEach((e, i) => {
    const last = out[out.length - 1];
    if (e.kind === "tool" && last?.kind === "tools" && last.at + last.tools.length === i) last.tools.push(e);
    else if (e.kind === "tool") out.push({ kind: "tools", at: i, tools: [e] });
    else out.push({ kind: "entry", at: i, entry: e });
  });
  return out;
}

/** The index of the latest turn's prompt (steering and hooks are part of a turn); 0 without one. */
export function latestTurn(entries: Entry[]): number {
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i];
    if (e.kind === "user" && (e.sub === undefined || e.sub === "aside")) return i;
  }
  return 0;
}

/**
 * A saved prompt's text and the images sent with it: the transcript notes
 * them by name on a last line ("[images: a.png, b.jpg]", AttachmentNote),
 * shown as named chips rather than as text.
 */
export function splitAttachments(text: string): { text: string; images?: { url: string; name: string }[] } {
  const m = /\n?\[images: ([^\]\n]+)\]\s*$/.exec(text);
  if (!m) return { text };
  return { text: text.slice(0, m.index).trimEnd(), images: m[1].split(", ").filter(Boolean).map((name) => ({ url: "", name })) };
}

/** A saved session's tool call (ListSessionTools), as withTools takes it. */
interface SavedTool {
  turn: number;
  prompt: string;
  call?: { id: string; name: string; args?: JsonObject };
  result?: { result?: JsonObject };
}

const startOf = (s: string) => s.replace(/\s+/g, " ").trim().slice(0, 60);

/**
 * A reopened chat's entries with its tool calls back where they ran: each
 * after its prompt (the one whose text it names, else the turn-th prompt),
 * in order, before the answer. Tools whose prompt can't be found are left
 * out rather than shown in the wrong place.
 */
export function withTools(entries: Entry[], tools: SavedTool[]): Entry[] {
  if (!tools.length) return entries;
  const prompts = entries.flatMap((e, i) => (e.kind === "user" && !e.sub ? [i] : []));
  const byPrompt = new Map<number, Entry[]>();
  for (const t of tools) {
    if (!t.call) continue;
    const want = startOf(t.prompt);
    const nth = prompts[t.turn];
    const at = nth !== undefined && (!want || startOf((entries[nth] as UserEntry).text).startsWith(want.slice(0, 40)))
      ? nth
      : prompts.find((i) => want && startOf((entries[i] as UserEntry).text).startsWith(want.slice(0, 40)));
    if (at === undefined) continue;
    const list = byPrompt.get(at) ?? [];
    list.push({ kind: "tool", id: t.call.id, name: t.call.name, args: t.call.args, result: t.result?.result ?? (t.result ? {} : undefined) });
    byPrompt.set(at, list);
  }
  return entries.flatMap((e, i) => [e, ...(byPrompt.get(i) ?? [])]);
}

/** The entries for a saved session's messages. */
export function fromMessages(messages: Message[]): Entry[] {
  return messages.map((m, i): Entry => {
    if (m.kind === "task") return { kind: "notice", text: m.text, tone: "info" }; // a background task that ended
    if (m.kind === "spoken") return { kind: "spoken", who: m.role === "user" ? "person" : "voice", text: m.text };
    if (m.role !== "user") return { kind: "model", text: m.text, author: "", open: false };
    const sub = subKinds[m.kind];
    if (sub) return { kind: "user", text: m.text, sub };
    const { text, images } = splitAttachments(m.text);
    return images ? { kind: "user", text, index: i, images } : { kind: "user", text, index: i };
  });
}

/**
 * Gives each prompt on screen its index in the transcript: the n-th
 * prompt shown is the n-th prompt saved. Prompts shown before a reload
 * (sent in this window) learn theirs this way.
 */
export function assignPromptIndices(entries: Entry[], messages: Message[]): Entry[] {
  const indices: number[] = [];
  messages.forEach((m, i) => m.role === "user" && !m.kind && indices.push(i));
  let n = 0;
  let changed = false;
  const out = entries.map((e) => {
    if (e.kind !== "user" || e.sub) return e;
    const index = indices[n++];
    if (index === e.index) return e;
    changed = true;
    return { ...e, index };
  });
  return changed ? out : entries;
}

/**
 * Adds a turn event to the entries (returning new ones). Streamed text
 * grows the open model entry; the final event that repeats it closes it;
 * final text that wasn't streamed is an entry of its own. Thoughts become
 * thought entries the same way. Streamed copies of tool calls are left
 * out. A tool result fills in the call it answers.
 */
export function applyEvent(entries: Entry[], ev: TurnEvent): Entry[] {
  const k = ev.kind;
  switch (k.case) {
    case "text": {
      const t = k.value;
      const kind = t.thought ? "thought" : "model";
      const last = entries[entries.length - 1];
      const open = last?.kind === kind && last.open ? last : undefined;
      const entry = (text: string, isOpen: boolean): Entry =>
        kind === "thought" ? { kind, text, open: isOpen } : { kind, text, author: ev.author, open: isOpen };
      if (t.partial) {
        if (open) return [...entries.slice(0, -1), { ...open, text: open.text + t.text }];
        return [...close(entries), entry(t.text, true)];
      }
      if (t.repeat) {
        return open ? [...entries.slice(0, -1), { ...open, open: false }] : entries;
      }
      if (open) {
        // A final thought that repeats what streamed, without the repeat mark.
        if (kind === "thought" && t.text === open.text) return [...entries.slice(0, -1), { ...open, open: false }];
        return [...entries.slice(0, -1), { ...open, open: false }, entry(t.text, false)];
      }
      if (!t.text.trim() && kind === "model") {
        // A separator between runs of one turn: add it to the last answer.
        const lastModel = last?.kind === "model" ? last : undefined;
        return lastModel ? [...entries.slice(0, -1), { ...lastModel, text: lastModel.text + t.text }] : entries;
      }
      return [...close(entries), entry(t.text, false)];
    }
    case "toolCall": {
      if (k.value.partial) return entries;
      return [...close(entries), { kind: "tool", id: k.value.id, name: k.value.name, args: k.value.args }];
    }
    case "toolResult": {
      const r = k.value;
      for (let i = entries.length - 1; i >= 0; i--) {
        const e = entries[i];
        if (e.kind === "tool" && !e.result && (e.id === r.id || (!r.id && e.name === r.name))) {
          const next = entries.slice();
          next[i] = { ...e, result: r.result ?? {} };
          return next;
        }
      }
      return [...entries, { kind: "tool", id: r.id, name: r.name, result: r.result ?? {} }];
    }
    case "notice":
      return [...close(entries), { kind: "notice", text: k.value.text, tone: k.value.error ? "error" : "info" }];
    case "reflectDue":
      return [...close(entries), { kind: "reflect", patterns: k.value.patterns }];
    case "modelFile": {
      const f = k.value;
      return [...close(entries), { kind: "file", uri: f.uri, name: f.name, mime: f.mimeType, size: Number(f.size) }];
    }
    case "citations": {
      // The sources the answer cites (spec_056 CA-84): under that answer.
      const cites = k.value.items.map((c) => ({ title: c.title, url: c.url, text: c.text }));
      for (let i = entries.length - 1; i >= 0; i--) {
        const e = entries[i];
        if (e.kind === "model") {
          const next = entries.slice();
          next[i] = { ...e, citations: [...(e.citations ?? []), ...cites] };
          return next;
        }
        if (e.kind === "user") break;
      }
      return entries;
    }
    case "flowStep": {
      // A workflow's step: a line as it starts, and if it fails.
      const s = k.value;
      if (s.status === "running") return [...close(entries), { kind: "notice", text: t("desktop.flows.step_line", { workflow: s.workflow, step: s.title || s.id, index: s.index, count: s.count }), tone: "info" }];
      if (s.status === "failed") return [...close(entries), { kind: "notice", text: t("desktop.flows.step_failed", { workflow: s.workflow, step: s.title || s.id, error: s.error }), tone: "error" }];
      return entries;
    }
    case "finished": {
      const err = k.value.error;
      const done = close(entries);
      return err ? [...done, { kind: "notice", text: err.message || reasonText(err.reason), tone: "error" }] : done;
    }
    default:
      return entries;
  }
}

function close(entries: Entry[]): Entry[] {
  const last = entries[entries.length - 1];
  return (last?.kind === "model" || last?.kind === "thought") && last.open ? [...entries.slice(0, -1), { ...last, open: false }] : entries;
}

/** The task list a turn event carries, if it carries one. */
export function tasksOf(ev: TurnEvent): Task[] | undefined {
  return ev.kind.case === "tasks" ? ev.kind.value.items : undefined;
}

/**
 * Whether a turn event marks a completed model step during a running turn, so
 * the status bar's session cost and context meter can refresh live (DSK-39a, DSK-78).
 */
export function shouldRefreshUsage(ev: TurnEvent): boolean {
  switch (ev.kind.case) {
    case "toolCall":
    case "text":
      return !ev.kind.value.partial;
    case "toolResult":
    case "approvalRequest":
    case "question":
      return true;
    default:
      return false;
  }
}

/** Whether a tool result reports failure (the tools return an "error" field). */
export function failed(result: JsonObject | undefined): boolean {
  return !!result && typeof result.error === "string" && result.error !== "";
}

/** A one-line summary of a tool call's arguments. */
export function summarizeArgs(args: JsonObject | undefined): string {
  if (!args) return "";
  for (const key of ["path", "command", "url", "query", "question", "pattern", "agent", "reason"]) {
    const v = args[key];
    if (typeof v === "string" && v) return v.length > 80 ? v.slice(0, 79) + "…" : v;
  }
  return "";
}

/** One line of a unified diff with optional old/new 1-based line numbers (Implements: DESK-03, DSK-120). */
export interface DiffLine {
  kind: "add" | "del" | "hunk" | "ctx" | "meta";
  text: string;
  oldLine?: number;
  newLine?: number;
}

/** One file's part of a unified diff. */
export interface FileDiff {
  path: string;
  added: number;
  removed: number;
  lines: DiffLine[];
}

/** What git's per-file header says, which the diff's lines don't. */
const gitHeader = /^(new file mode|deleted file mode|old mode|new mode|similarity index|dissimilarity index|rename from|rename to|copy from|copy to|index) /;
const hunkHeader = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/;

/**
 * Splits a unified diff into files, counting what each adds and removes and
 * tracking old/new line numbers from hunk headers (Implements: DESK-03, DSK-120).
 * Git's "diff --git" header starts a file, so one with no lines (binary,
 * or only its mode changed) still shows; a summary before the first file
 * is skipped.
 */
export function parseDiff(diff: string): FileDiff[] {
  const files: FileDiff[] = [];
  let cur: FileDiff | undefined;
  let header = false; // in a "diff --git" header, before its first hunk
  let oldNum = 0;
  let newNum = 0;
  const lines = diff.replace(/\n$/, "").split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (line.startsWith("diff --git ")) {
      cur = { path: line.match(/ b\/(.*)$/)?.[1] ?? line.slice(11), added: 0, removed: 0, lines: [] };
      files.push(cur);
      header = true;
      oldNum = 0;
      newNum = 0;
      continue;
    }
    if (line.startsWith("--- ") && lines[i + 1]?.startsWith("+++ ")) {
      const to = lines[i + 1].slice(4).replace(/^b\//, "").split("\t")[0];
      const from = line.slice(4).replace(/^a\//, "").split("\t")[0];
      const path = to === "/dev/null" ? from : to;
      if (header && cur) cur.path = path;
      else files.push((cur = { path, added: 0, removed: 0, lines: [] }));
      header = false;
      oldNum = 0;
      newNum = 0;
      i++;
      continue;
    }
    if (header && gitHeader.test(line)) continue;
    if (header && line.startsWith("Binary files ")) {
      cur?.lines.push({ kind: "meta", text: line });
      continue;
    }
    if (line.startsWith("# ")) {
      files.push({ path: line.slice(2).split(":")[0], added: 0, removed: 0, lines: [{ kind: "meta", text: line.slice(2) }] });
      cur = undefined;
      continue;
    }
    if (!cur) continue;
    header = false;
    if (line.startsWith("@@")) {
      const m = hunkHeader.exec(line);
      if (m) {
        oldNum = Number(m[1]);
        newNum = Number(m[2]);
      }
      cur.lines.push({ kind: "hunk", text: line });
    } else if (line.startsWith("+")) {
      cur.added++;
      cur.lines.push({ kind: "add", text: line, ...(newNum > 0 ? { newLine: newNum++ } : {}) });
    } else if (line.startsWith("-")) {
      cur.removed++;
      cur.lines.push({ kind: "del", text: line, ...(oldNum > 0 ? { oldLine: oldNum++ } : {}) });
    } else if (line.startsWith("\\ ")) {
      cur.lines.push({ kind: "meta", text: line });
    } else {
      cur.lines.push({
        kind: "ctx",
        text: line,
        ...(oldNum > 0 ? { oldLine: oldNum++ } : {}),
        ...(newNum > 0 ? { newLine: newNum++ } : {}),
      });
    }
  }
  return files;
}
