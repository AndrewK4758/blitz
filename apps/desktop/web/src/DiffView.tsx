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

// Implements: DESK-03, DSK-119, DSK-120

import { useEffect, useMemo, useRef, useState } from "react";
import { extractDiffRange, filterDiffFiles } from "./diffSearch";
import { DiffFileBlock, type LineSelection } from "./diffViewParts";
import { t } from "./i18n";
import type { FileDiff } from "./turns";

/** Payload submitted when a user adds an inline review comment from DiffView (Implements: DESK-03, DSK-120). */
export interface ReviewCommentInput {
  path: string;
  startLine: number;
  endLine: number;
  snippet: string;
  comment: string;
}

function useLineSelection(files: FileDiff[], onComment?: (c: ReviewCommentInput) => void) {
  const [selection, setSelection] = useState<LineSelection | null>(null);
  const [note, setNote] = useState("");

  useEffect(() => {
    if (!selection?.dragging) return;
    const up = () => setSelection((cur) => (cur ? { ...cur, dragging: false, open: true } : null));
    window.addEventListener("mouseup", up);
    return () => window.removeEventListener("mouseup", up);
  }, [selection?.dragging]);

  useEffect(() => {
    setSelection((cur) => (cur && files.some((f) => f.path === cur.path) ? cur : null));
  }, [files]);

  const cancel = () => {
    setSelection(null);
    setNote("");
  };

  const openForRange = (path: string, idx: number, shiftKey: boolean) => {
    if (!onComment) return;
    setNote("");
    setSelection((cur) => {
      if (shiftKey && cur && cur.path === path) {
        return { path, anchorIdx: cur.anchorIdx, endIdx: idx, dragging: false, open: true };
      }
      if (cur && cur.path === path && !cur.dragging) {
        const lo = Math.min(cur.anchorIdx, cur.endIdx);
        const hi = Math.max(cur.anchorIdx, cur.endIdx);
        if (idx >= lo && idx <= hi) return { ...cur, open: true };
      }
      return { path, anchorIdx: idx, endIdx: idx, dragging: false, open: true };
    });
  };

  const startDrag = (path: string, idx: number, shiftKey: boolean) => {
    if (!onComment) return;
    setNote("");
    if (shiftKey && selection && selection.path === path) {
      setSelection({ path, anchorIdx: selection.anchorIdx, endIdx: idx, dragging: false, open: true });
      return;
    }
    setSelection({ path, anchorIdx: idx, endIdx: idx, dragging: true, open: false });
  };

  const extendDrag = (path: string, idx: number) => {
    setSelection((cur) => (cur && cur.dragging && cur.path === path ? { ...cur, endIdx: idx } : cur));
  };

  const submitComment = (file: FileDiff, sel: LineSelection) => {
    if (!onComment || !note.trim()) return;
    const range = extractDiffRange(file, sel.anchorIdx, sel.endIdx);
    if (!range) return;
    onComment({
      path: file.path,
      startLine: range.startLine,
      endLine: range.endLine,
      snippet: range.snippet,
      comment: note.trim(),
    });
    cancel();
  };

  return { selection, note, setNote, cancel, openForRange, startDrag, extendDrag, submitComment };
}

/**
 * Coloured, highlighted diff of one or more files with line numbers, in-diff
 * search filtering/highlighting, and click/drag inline review comments
 * (Implements: DESK-03, DSK-119, DSK-120).
 */
export function DiffView({
  files,
  compact,
  searchQuery = "",
  activeMatch = 0,
  filterMatches = true,
  onComment,
}: {
  files: FileDiff[];
  compact?: boolean;
  /** Optional in-diff search query (Mod+F; DSK-119). */
  searchQuery?: string;
  /** 0-based active match index across all rendered files. */
  activeMatch?: number;
  /** When true, hide non-matching lines while a search query is active. */
  filterMatches?: boolean;
  /** Enables line-range selection and `+` gutter comment action (DSK-120). */
  onComment?: (c: ReviewCommentInput) => void;
}) {
  const rootRef = useRef<HTMLDivElement>(null);
  const query = searchQuery.trim();
  const filtered = useMemo(() => filterDiffFiles(files, query, filterMatches), [files, query, filterMatches]);
  const sel = useLineSelection(files, onComment);

  useEffect(() => {
    if (!query || filtered.totalMatches === 0) return;
    const el = rootRef.current?.querySelector<HTMLElement>(".diff-match.current");
    el?.scrollIntoView?.({ block: "center" });
  }, [query, activeMatch, filtered.totalMatches]);

  if (query && filtered.files.length === 0) {
    return (
      <div ref={rootRef} className={`diff ${compact ? "compact" : ""}`}>
        <p className="muted t-body-sm">{t("desktop.changes.no_matches")}</p>
      </div>
    );
  }

  let fileOffset = 0;
  return (
    <div ref={rootRef} className={`diff ${compact ? "compact" : ""}`}>
      {filtered.files.map((entry) => {
        const startOffset = fileOffset;
        fileOffset += entry.totalMatches;
        return (
          <DiffFileBlock
            key={entry.file.path}
            entry={entry}
            startOffset={startOffset}
            query={query}
            activeMatch={activeMatch}
            selection={sel.selection}
            note={sel.note}
            canComment={Boolean(onComment)}
            onNote={sel.setNote}
            onCancelComment={sel.cancel}
            onSubmitComment={sel.submitComment}
            onOpenRange={sel.openForRange}
            onStartDrag={sel.startDrag}
            onExtendDrag={sel.extendDrag}
          />
        );
      })}
    </div>
  );
}
