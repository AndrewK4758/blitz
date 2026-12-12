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

import { Fragment, type MouseEvent } from "react";
import { mdiCommentPlusOutline, mdiPlus } from "@mdi/js";
import { Button, Icon } from "@blitz/webui";
import { formatLineRange } from "./attachments";
import { diffLineNumber, extractDiffRange, isCodeDiffLine, splitMatchSegments, type FilteredFileDiff } from "./diffSearch";
import { highlight, languageFor } from "./highlight";
import { t } from "./i18n";
import type { DiffLine, FileDiff } from "./turns";

/** Active click/drag line selection state within a single diff file. */
export interface LineSelection {
  path: string;
  anchorIdx: number;
  endIdx: number;
  dragging: boolean;
  open: boolean;
}

/** Renders text with `<mark class="diff-match">` highlights and marks the active match. */
export function HighlightedText({
  text,
  query,
  startOffset,
  activeMatch,
}: {
  text: string;
  query: string;
  startOffset: number;
  activeMatch: number;
}) {
  let cursor = startOffset;
  return (
    <>
      {splitMatchSegments(text, query).map((seg, idx) => {
        if (!seg.match) return <Fragment key={idx}>{seg.text}</Fragment>;
        const isCurrent = cursor === activeMatch;
        cursor++;
        return (
          <mark key={idx} className={`diff-match ${isCurrent ? "current" : ""}`}>
            {seg.text}
          </mark>
        );
      })}
    </>
  );
}

/** Inline review comment editor box anchored under a selected diff line range. */
export function DiffCommentBox({
  path,
  startLine,
  endLine,
  note,
  onNote,
  onCancel,
  onSubmit,
}: {
  path: string;
  startLine: number;
  endLine: number;
  note: string;
  onNote: (v: string) => void;
  onCancel: () => void;
  onSubmit: () => void;
}) {
  return (
    <div className="diff-comment-box">
      <div className="diff-comment-head">
        <Icon path={mdiCommentPlusOutline} size="sm" />
        <code className="mono ellipsis">
          {path} ({formatLineRange(startLine, endLine)})
        </code>
      </div>
      <textarea
        className="input diff-comment-input"
        rows={2}
        autoFocus
        value={note}
        aria-label={t("desktop.review.add_comment")}
        placeholder={t("desktop.review.placeholder")}
        onChange={(e) => onNote(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault();
            e.stopPropagation();
            onCancel();
          } else if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
            e.preventDefault();
            onSubmit();
          }
        }}
      />
      <div className="diff-comment-actions">
        <Button small onClick={onCancel}>
          {t("desktop.cancel")}
        </Button>
        <Button small variant="filled" disabled={!note.trim()} onClick={onSubmit}>
          {t("desktop.review.submit")}
        </Button>
      </div>
    </div>
  );
}

/** One line row in DiffView, supporting search highlighting and inline comment selection. */
export function DiffLineRow({
  path,
  line,
  origIdx,
  selected,
  query,
  matchOffset,
  activeMatch,
  canComment,
  onOpenRange,
  onStartDrag,
  onExtendDrag,
}: {
  path: string;
  line: DiffLine;
  origIdx: number;
  selected: boolean;
  query: string;
  matchOffset: number;
  activeMatch: number;
  canComment: boolean;
  onOpenRange: (shiftKey: boolean) => void;
  onStartDrag: (shiftKey: boolean) => void;
  onExtendDrag: () => void;
}) {
  const isCode = isCodeDiffLine(line);
  const lineNum = diffLineNumber(line, origIdx + 1);
  const codeText = isCode ? line.text.slice(1) : line.text;
  const handleLineDown = canComment
    ? (e: MouseEvent) => {
        e.preventDefault();
        onStartDrag(e.shiftKey);
      }
    : undefined;
  const handleCommentClick = (e: MouseEvent) => {
    e.stopPropagation();
    onOpenRange(e.shiftKey);
  };

  return (
    <div className={`dl ${line.kind} ${selected ? "selected" : ""}`} onMouseEnter={isCode && canComment ? onExtendDrag : undefined}>
      {isCode ? (
        <>
          {canComment && (
            <button
              type="button"
              className="dl-comment-btn"
              aria-label={t("desktop.review.add_comment_line", { line: lineNum })}
              title={t("desktop.review.add_comment")}
              onClick={handleCommentClick}
            >
              <Icon path={mdiPlus} size="sm" />
            </button>
          )}
          <span className={`dl-ln ${canComment ? "selectable" : ""}`} onMouseDown={handleLineDown}>
            {line.oldLine ?? ""}
          </span>
          <span className={`dl-ln ${canComment ? "selectable" : ""}`} onMouseDown={handleLineDown}>
            {line.newLine ?? ""}
          </span>
          <span className="dl-sign">{line.text.slice(0, 1) || " "}</span>
          <span className="dl-code">
            {query ? <HighlightedText text={codeText} query={query} startOffset={matchOffset} activeMatch={activeMatch} /> : highlight(codeText, languageFor(path))}
          </span>
        </>
      ) : (
        <span className="dl-code">
          {query ? <HighlightedText text={line.text || " "} query={query} startOffset={matchOffset} activeMatch={activeMatch} /> : line.text || " "}
        </span>
      )}
    </div>
  );
}

/** Props for rendering one file's diff block with optional inline comment box. */
export interface DiffFileBlockProps {
  entry: FilteredFileDiff;
  startOffset: number;
  query: string;
  activeMatch: number;
  selection: LineSelection | null;
  note: string;
  canComment: boolean;
  onNote: (v: string) => void;
  onCancelComment: () => void;
  onSubmitComment: (file: FileDiff, sel: LineSelection) => void;
  onOpenRange: (path: string, idx: number, shiftKey: boolean) => void;
  onStartDrag: (path: string, idx: number, shiftKey: boolean) => void;
  onExtendDrag: (path: string, idx: number) => void;
}

/** One file's diff header and rendered lines with optional inline review comment box. */
export function DiffFileBlock(props: DiffFileBlockProps) {
  const { entry, startOffset, query, activeMatch, selection, note, canComment } = props;
  const { file: f, lines } = entry;
  const sel = selection?.path === f.path ? selection : null;
  const selLo = sel ? Math.min(sel.anchorIdx, sel.endIdx) : -1;
  const selHi = sel ? Math.max(sel.anchorIdx, sel.endIdx) : -1;
  const activeRange = sel?.open ? extractDiffRange(f, selLo, selHi) : null;
  let lineOffset = startOffset + entry.pathMatches;

  return (
    <div className="diff-file">
      <div className="diff-file-head">
        <code className="ellipsis">
          {query ? <HighlightedText text={f.path} query={query} startOffset={startOffset} activeMatch={activeMatch} /> : f.path}
        </code>
        <span className="spacer" />
        <span className="add-count">+{f.added}</span>
        <span className="del-count">−{f.removed}</span>
      </div>
      <pre className="diff-lines hljs">
        {lines.map((item) => {
          const offset = lineOffset;
          lineOffset += item.matches;
          const origIdx = item.index;
          const showBox = Boolean(sel?.open && activeRange && origIdx === selHi);
          return (
            <Fragment key={origIdx}>
              <DiffLineRow
                path={f.path}
                line={item.line}
                origIdx={origIdx}
                selected={sel !== null && origIdx >= selLo && origIdx <= selHi}
                query={query}
                matchOffset={offset}
                activeMatch={activeMatch}
                canComment={canComment}
                onOpenRange={(shiftKey) => props.onOpenRange(f.path, origIdx, shiftKey)}
                onStartDrag={(shiftKey) => props.onStartDrag(f.path, origIdx, shiftKey)}
                onExtendDrag={() => props.onExtendDrag(f.path, origIdx)}
              />
              {showBox && sel && activeRange && (
                <DiffCommentBox
                  path={f.path}
                  startLine={activeRange.startLine}
                  endLine={activeRange.endLine}
                  note={note}
                  onNote={props.onNote}
                  onCancel={props.onCancelComment}
                  onSubmit={() => props.onSubmitComment(f, sel)}
                />
              )}
            </Fragment>
          );
        })}
      </pre>
    </div>
  );
}
