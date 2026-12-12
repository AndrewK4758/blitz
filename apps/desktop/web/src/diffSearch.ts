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

// Pure helpers for in-diff search filtering/highlighting and diff line-range
// selection for inline review comments (Implements: DESK-03, DSK-119, DSK-120).

import type { DiffLine, FileDiff } from "./turns";

/** One segment of a searched string, marked when it matches the query. */
export interface MatchSegment {
  text: string;
  match: boolean;
}

/** A filtered diff line preserving its original index in FileDiff.lines. */
export interface IndexedDiffLine {
  index: number;
  line: DiffLine;
  matches: number;
}

/** A filtered file diff with match counts for in-diff search (DESK-03, DSK-119). */
export interface FilteredFileDiff {
  file: FileDiff;
  pathMatches: number;
  lines: IndexedDiffLine[];
  totalMatches: number;
}

/** Counts non-overlapping case-insensitive occurrences of needle in text. */
export function countMatches(text: string, query: string): number {
  const q = query.trim().toLowerCase();
  if (!q) return 0;
  const hay = text.toLowerCase();
  let count = 0;
  let pos = 0;
  while (true) {
    const idx = hay.indexOf(q, pos);
    if (idx < 0) break;
    count++;
    pos = idx + q.length;
  }
  return count;
}

/** Splits text into alternating plain and matching segments for highlighting. */
export function splitMatchSegments(text: string, query: string): MatchSegment[] {
  const q = query.trim().toLowerCase();
  if (!q || !text) return [{ text, match: false }];
  const hay = text.toLowerCase();
  const out: MatchSegment[] = [];
  let pos = 0;
  while (pos < text.length) {
    const idx = hay.indexOf(q, pos);
    if (idx < 0) {
      out.push({ text: text.slice(pos), match: false });
      break;
    }
    if (idx > pos) out.push({ text: text.slice(pos, idx), match: false });
    out.push({ text: text.slice(idx, idx + q.length), match: true });
    pos = idx + q.length;
  }
  return out;
}

/**
 * Filters and scores diff files against a search query (Implements: DESK-03, DSK-119).
 * When filterLines is true and lines match within a file, non-matching code lines
 * are omitted while keeping each matching group's preceding hunk header.
 */
export function filterDiffFiles(files: FileDiff[], query: string, filterLines: boolean): { files: FilteredFileDiff[]; totalMatches: number } {
  const q = query.trim();
  if (!q) {
    return {
      files: files.map((file) => ({
        file,
        pathMatches: 0,
        lines: file.lines.map((line, index) => ({ index, line, matches: 0 })),
        totalMatches: 0,
      })),
      totalMatches: 0,
    };
  }
  const out: FilteredFileDiff[] = [];
  let totalMatches = 0;
  for (const file of files) {
    const pathMatches = countMatches(file.path, q);
    const scored = file.lines.map((line, index) => ({
      index,
      line,
      matches: countMatches(line.kind === "add" || line.kind === "del" || line.kind === "ctx" ? line.text.slice(1) : line.text, q),
    }));
    const lineMatches = scored.reduce((sum, item) => sum + item.matches, 0);
    const fileTotal = pathMatches + lineMatches;
    if (fileTotal === 0) continue;

    let lines = scored;
    if (filterLines && lineMatches > 0) {
      const kept: IndexedDiffLine[] = [];
      let pendingHunk: IndexedDiffLine | null = null;
      for (const item of scored) {
        if (item.line.kind === "hunk") {
          pendingHunk = item;
          if (item.matches > 0) {
            kept.push(item);
            pendingHunk = null;
          }
          continue;
        }
        if (item.matches > 0) {
          if (pendingHunk) {
            kept.push(pendingHunk);
            pendingHunk = null;
          }
          kept.push(item);
        }
      }
      lines = kept;
    }

    totalMatches += fileTotal;
    out.push({ file, pathMatches, lines, totalMatches: fileTotal });
  }
  return { files: out, totalMatches };
}

/** Whether a diff line is a commentable code line (add, del, or ctx). */
export function isCodeDiffLine(line: DiffLine): boolean {
  return line.kind === "add" || line.kind === "del" || line.kind === "ctx";
}

/** Display line number for a diff line (prefers newLine, falls back to oldLine). */
export function diffLineNumber(line: DiffLine, fallback = 1): number {
  return line.newLine ?? line.oldLine ?? fallback;
}

/**
 * Extracts the 1-based line range and code snippet for a click/drag selection
 * across indices [startIdx..endIdx] of file.lines (Implements: DESK-03, DSK-120).
 */
export function extractDiffRange(file: FileDiff, startIdx: number, endIdx: number): { startLine: number; endLine: number; snippet: string } | null {
  const lo = Math.max(0, Math.min(startIdx, endIdx));
  const hi = Math.min(file.lines.length - 1, Math.max(startIdx, endIdx));
  const codeLines: { line: DiffLine; index: number }[] = [];
  for (let i = lo; i <= hi; i++) {
    const l = file.lines[i];
    if (l && isCodeDiffLine(l)) codeLines.push({ line: l, index: i });
  }
  if (codeLines.length === 0) return null;
  const nums = codeLines.map(({ line, index }) => diffLineNumber(line, index + 1));
  const startLine = Math.min(...nums);
  const endLine = Math.max(...nums);
  const snippet = codeLines.map(({ line }) => line.text).join("\n");
  return { startLine, endLine, snippet };
}
