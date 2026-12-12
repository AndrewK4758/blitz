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

// Implements: DESK-09, DSK-122 — `#` pull request / issue mention token detection and insertion.
import type { PullRequestItem } from "./gen/blitz/v1/workspace_pb";

/** A `#` PR/issue mention being typed in the composer. */
export interface PrMentionToken {
  /** Index of the `#` character in the draft. */
  start: number;
  /** Caret position at the end of the token. */
  end: number;
  /** Text typed after `#` so far. */
  query: string;
}

/**
 * Returns the `#` PR/issue token at the caret, or null when the caret is not in
 * a `#` token (ignores Markdown headings such as `##`).
 */
export function prMentionAt(text: string, caret: number): PrMentionToken | null {
  const before = text.slice(0, caret);
  const m = /(^|\s)#([^\s#]*)$/.exec(before);
  if (!m) return null;
  const start = m.index + m[1].length;
  return { start, end: caret, query: m[2] };
}

/** Replaces the `#` token being typed with `#<number> ` and returns the updated text and caret. */
export function insertPrMention(text: string, token: PrMentionToken, number: number): { text: string; caret: number } {
  const after = text.slice(token.end).replace(/^[^\s]*/, "");
  const inserted = `#${number}` + (after.startsWith(" ") ? "" : " ");
  return { text: text.slice(0, token.start) + inserted + after, caret: token.start + inserted.length };
}

/** Filters pull request and issue items by number prefix, title, or head branch. */
export function filterPrItems(query: string, items: readonly PullRequestItem[]): PullRequestItem[] {
  const q = query.trim().replace(/^#/, "").toLowerCase();
  if (!q) return [...items];
  return items.filter(
    (it) =>
      String(it.number).startsWith(q) ||
      it.title.toLowerCase().includes(q) ||
      (it.headBranch ?? "").toLowerCase().includes(q),
  );
}
