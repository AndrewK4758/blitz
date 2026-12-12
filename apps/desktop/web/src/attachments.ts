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

// Files attached to the next prompt: pasted, dropped or chosen, uploaded
// to the service at once (AddImage), sent with the turn by ID. Which files
// can be is the active agent's model's to say (GetSettings
// accepted_media): the picker offers only those, and paste and drop
// refuse the others, saying why (rejectReason).
import type { DataTable } from "./gen/blitz/v1/workspace_pb";
import { formatBytes } from "./bytes";
import { t, tn } from "./i18n";

/** The largest file the window uploads: what fits a service request (larger ones attach from the workspace). */
export const maxUploadBytes = 30 << 20;

const pdf = "application/pdf";

/** A kind of attachment the model takes (the service's AcceptedMedia). */
export interface Accepted {
  kind: string;
  mimeTypes: string[];
  extensions: string[];
  maxBytes: bigint | number;
}

/**
 * A file attached to the next prompt: shown at once from a local URL (an
 * image's thumbnail), uploaded to the service in the background.
 */
export interface Attachment {
  key: string; // local, for the list
  name: string;
  url: string; // a local object URL, for an image's thumbnail ("" for none)
  kind?: string; // image, document, text, audio or video
  document?: boolean; // a PDF
  id?: string; // the service's ID once uploaded
  detail?: string; // size and dimensions, once uploaded
  error?: string;
  web?: WebBlock; // content added from a web page, sent as is (not uploaded)
}

/**
 * Content added from a web page in the editor (spec_038_electron EL-104),
 * a picked DOM element (DESK-11, DSK-125), a database/query (spec_059_data),
 * a cited assistant reply (DESK-08, DSK-116), an inline code review comment
 * (DESK-03, DSK-120), or a GitHub PR/issue mention (DESK-09, DSK-122), sent
 * with the prompt as the turn's context.
 */
export interface WebBlock {
  kind: "web_page" | "web_selection" | "web_element" | "console" | "database" | "data_query" | "citation" | "review_comment" | "pull_request" | "issue";
  url: string;
  title: string;
  html: string;
  text: string;
  /** A database's or a query's connection, and the query's SQL (spec_059_data DAT-41, DAT-42). */
  connection?: string;
  statement?: string;
  /** A query's result as read, for its chip's viewer (not sent: text holds it). */
  table?: DataTable;
}

const extOf = (name: string) => {
  const i = name.lastIndexOf(".");
  return i < 0 ? "" : name.slice(i).toLowerCase();
};

/** The kind the model takes a file as, by its name, else its type; undefined when it doesn't take it. */
export function acceptedAs(list: Accepted[], f: Pick<File, "type" | "name">): Accepted | undefined {
  const ext = extOf(f.name);
  return (ext && list.find((a) => a.extensions.includes(ext))) || list.find((a) => f.type && a.mimeTypes.includes(f.type));
}

/** Whether a file is a PDF, by its type or its name. */
export const isDocument = (f: Pick<File, "type" | "name">) => f.type === pdf || /\.pdf$/i.test(f.name);

/** The file picker's accept list: every extension and type the model takes. */
export function acceptAttribute(list: Accepted[]): string {
  return [...new Set(list.flatMap((a) => [...a.extensions, ...a.mimeTypes]))].join(",");
}

/** Why a file can't be attached ("" if it can): a type the model doesn't take, or too large. */
export function rejectReason(f: Pick<File, "type" | "size" | "name">, list: Accepted[], model: string): string {
  const a = acceptedAs(list, f);
  if (!a) return t("desktop.attach.unsupported", { name: f.name, model: model || t("desktop.attach.this_model") });
  const limit = Math.min(Number(a.maxBytes), maxUploadBytes);
  if (f.size > limit) return f.size > maxUploadBytes && Number(a.maxBytes) > maxUploadBytes ? t("desktop.attach.from_workspace", { name: f.name }) : t("desktop.attach.too_large", { name: f.name, size: Math.round(limit / (1 << 20)) });
  return "";
}

/** m:ss (or h:mm:ss) for a length in seconds. */
export function clock(seconds: number): string {
  const s = Math.round(seconds);
  const mm = String(Math.floor(s / 60) % 60).padStart(s >= 3600 ? 2 : 1, "0");
  const ss = String(s % 60).padStart(2, "0");
  return s >= 3600 ? `${Math.floor(s / 3600)}:${mm}:${ss}` : `${mm}:${ss}`;
}

/** A short description of an uploaded file: dimensions, pages or length, and size. */
export function describeImage(i: { width: number; height: number; size: bigint | number; resized: boolean; mimeType?: string; pages?: number; kind?: string; seconds?: number }): string {
  const size = formatBytes(i.size);
  if (i.mimeType === pdf) return `${tn("desktop.attach.pages", i.pages ?? 0)} · ${size}`;
  if (i.kind === "audio" || i.kind === "video") return i.seconds ? `${clock(i.seconds)} · ${size}` : size;
  if (i.kind === "text" || !i.width) return size;
  return `${i.width}×${i.height} · ${size}${i.resized ? ` · ${t("desktop.attach.scaled")}` : ""}`;
}

/** The IDs to send: uploaded images only. */
export const readyIds = (list: Attachment[]) => list.filter((a) => a.id && !a.error).map((a) => a.id!);

/** Whether any image is still uploading. */
export const uploading = (list: Attachment[]) => list.some((a) => !a.id && !a.error && !a.web);

/** Whether any attachment failed to upload: the prompt waits until it's removed, so none is left out unsaid. */
export const failedUpload = (list: Attachment[]) => list.some((a) => !!a.error);

/** The web content among the attachments, for the turn's context. */
export const webBlocks = (list: Attachment[]) =>
  list
    .filter((a) => a.web)
    .map(({ web: b }) => ({ kind: b!.kind, url: b!.url, title: b!.title, html: b!.html, text: b!.text, connection: b!.connection ?? "", statement: b!.statement ?? "" }));

/** A database connection as a turn's block: the service reads its schema (DAT-41). */
export function databaseBlock(connection: string): WebBlock {
  return { kind: "database", url: "", title: connection, html: "", text: "", connection };
}

/**
 * A query's result as a turn's block (DAT-42): its text the table as JSON
 * ({columns, rows, total, truncated}), its title the connection, the query
 * (or SQL) and how many rows.
 */
export function queryBlock(connection: string, query: string, statement: string, table: DataTable): WebBlock {
  let rows: unknown = [];
  try {
    rows = JSON.parse(table.rowsJson || "[]");
  } catch {
    // shown as none
  }
  const columns = table.columns.map((c) => ({ name: c.name, description: c.description, type: c.type, length: c.length === undefined ? null : Number(c.length), db_type: c.dbType || undefined, nullable: c.nullable }));
  const text = JSON.stringify({ columns, rows, total: table.total, truncated: table.truncated });
  return { kind: "data_query", url: "", title: `${connection} · ${query || "SQL"} · ${t("desktop.flows.data.total", { total: table.total.toLocaleString() })}`, html: "", text, connection, statement, table };
}

/** Formats a quoted snippet into a single-line chip preview (Implements: DESK-08, DSK-116). */
export function compactQuote(text: string, maxLen = 72): string {
  const flat = text.replace(/\s+/g, " ").trim();
  if (flat.length <= maxLen) return flat;
  return `${flat.slice(0, Math.max(1, maxLen - 1)).trimEnd()}…`;
}

/**
 * A quoted excerpt from an assistant reply as a turn context block
 * (Implements: DESK-08, DSK-116), formatted as <quoted-reply> by the engine.
 */
export function citationBlock(text: string, title = ""): WebBlock {
  const trimmed = text.trim();
  return {
    kind: "citation",
    url: "",
    title: title.trim() || t("desktop.cite.reply"),
    html: "",
    text: trimmed,
  };
}

/** Formats a 1-based line range as "L12" or "L12–18" (Implements: DESK-03, DSK-120). */
export function formatLineRange(startLine: number, endLine: number): string {
  const lo = Math.max(1, Math.min(startLine, endLine));
  const hi = Math.max(1, Math.max(startLine, endLine));
  return lo === hi ? `L${lo}` : `L${lo}–${hi}`;
}

/** Extracts the user's note from a review_comment block's formatted text (Implements: DESK-03, DSK-120). */
export function reviewCommentNote(text: string): string {
  const marker = "\n\nComment: ";
  const i = text.lastIndexOf(marker);
  if (i >= 0) return text.slice(i + marker.length).trim();
  return text.replace(/^Comment:\s*/, "").trim();
}

/**
 * An inline review comment from DiffView or EditorPane as a turn context block
 * (Implements: DESK-03, DSK-120), attached as a removable chip in Composer.tsx.
 */
export function reviewCommentBlock(opts: {
  path: string;
  startLine: number;
  endLine: number;
  snippet: string;
  comment: string;
}): WebBlock {
  const lo = Math.max(1, Math.min(opts.startLine, opts.endLine));
  const hi = Math.max(1, Math.max(opts.startLine, opts.endLine));
  const snippet = opts.snippet.trimEnd();
  const note = opts.comment.trim();
  return {
    kind: "review_comment",
    url: `${opts.path}:${lo}-${hi}`,
    title: `${opts.path} (${formatLineRange(lo, hi)})`,
    html: "",
    text: snippet ? `${snippet}\n\nComment: ${note}` : `Comment: ${note}`,
  };
}

/**
 * A GitHub pull request or issue attached from `#` composer autocomplete as a
 * turn context block (Implements: DESK-09, DSK-122).
 */
export function pullRequestBlock(item: {
  number: number;
  title: string;
  kind: "pull_request" | "issue";
  url: string;
  author?: string;
  state?: string;
  headBranch?: string;
  baseBranch?: string;
  body?: string;
  diffSummary?: string;
}): WebBlock {
  const lines: string[] = [`#${item.number}: ${item.title}`];
  const meta: string[] = [];
  if (item.state) meta.push(`state=${item.state}`);
  if (item.author) meta.push(`author=@${item.author}`);
  if (item.headBranch && item.baseBranch) meta.push(`branch=${item.headBranch} -> ${item.baseBranch}`);
  else if (item.headBranch) meta.push(`branch=${item.headBranch}`);
  if (meta.length > 0) lines.push(meta.join(" · "));
  if (item.diffSummary) lines.push(`Diff: ${item.diffSummary}`);
  const body = (item.body ?? "").trim();
  if (body) lines.push("", body);
  return {
    kind: item.kind,
    url: item.url,
    title: `#${item.number} ${item.title}`.trim(),
    html: "",
    text: lines.join("\n"),
  };
}

/** Maximum outerHTML size kept in a web_element block (DESK-11, DSK-125). */
export const maxWebElementHTML = 64 << 10;
/** Maximum innerText size kept in a web_element block (DESK-11, DSK-125). */
export const maxWebElementText = 16 << 10;

/**
 * A picked DOM element from the built-in browser preview as a turn context block
 * (Implements: DESK-11, DSK-125).
 */
export function webElementBlock(el: {
  selector: string;
  outerHTML: string;
  text: string;
  boundingBox: { x: number; y: number; width: number; height: number };
  url: string;
  title?: string;
}): WebBlock {
  const selector = el.selector.trim();
  const box = el.boundingBox;
  const text = el.text.trim().slice(0, maxWebElementText);
  const lines = [
    selector ? `Selector: ${selector}` : "",
    `Bounding box: x=${Math.round(box.x)}, y=${Math.round(box.y)}, width=${Math.max(0, Math.round(box.width))}, height=${Math.max(0, Math.round(box.height))}`,
    text ? `Text: ${text}` : "",
  ].filter(Boolean);
  return {
    kind: "web_element",
    url: el.url,
    title: selector || el.title?.trim() || el.url,
    html: el.outerHTML.slice(0, maxWebElementHTML),
    text: lines.join("\n"),
  };
}
