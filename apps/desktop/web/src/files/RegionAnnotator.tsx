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

import { useEffect, useRef, useState } from "react";
import { mdiArrowTopRight, mdiCheck, mdiDeleteOutline, mdiFormatText, mdiRectangleOutline, mdiUndoVariant } from "@mdi/js";
import { Button, IconButton } from "@blitz/webui";
import { t } from "../i18n";
import { annotationColors, exportAnnotatedPng, normalizeBox, renderAnnotations, type AnnotationShape, type AnnotationTool } from "./annotations";

/**
 * Interactive HTML5 canvas overlay rendered over a captured preview screenshot
 * while the Electron native view is hidden, letting the user draw boxes,
 * arrows, and text labels plus an optional note before attaching to chat
 * (Implements: DESK-11, DSK-125).
 */
export function RegionAnnotator({
  imageUrl,
  rawPng,
  onAttach,
  onCancel,
}: {
  imageUrl: string;
  rawPng: Uint8Array;
  onAttach: (png: Uint8Array, note: string) => void;
  onCancel: () => void;
}) {
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const imgRef = useRef<HTMLImageElement | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [tool, setTool] = useState<AnnotationTool>("box");
  const [color, setColor] = useState<string>(annotationColors[0].hex);
  const [shapes, setShapes] = useState<AnnotationShape[]>([]);
  const [draft, setDraft] = useState<AnnotationShape | null>(null);
  const [pendingLabel, setPendingLabel] = useState<{ x: number; y: number } | null>(null);
  const [labelText, setLabelText] = useState("");
  const [note, setNote] = useState("");
  const [exporting, setExporting] = useState(false);
  const dragStart = useRef<{ x: number; y: number } | null>(null);

  useEffect(() => {
    const img = new Image();
    img.onload = () => {
      imgRef.current = img;
      const canvas = canvasRef.current;
      if (canvas) {
        canvas.width = img.naturalWidth || 960;
        canvas.height = img.naturalHeight || 600;
      }
      setLoaded(true);
    };
    img.src = imageUrl;
    return () => {
      img.onload = null;
    };
  }, [imageUrl]);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    renderAnnotations(canvas, imgRef.current, shapes, draft);
  }, [loaded, shapes, draft]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      if (pendingLabel) {
        setPendingLabel(null);
        setLabelText("");
      } else {
        onCancel();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [pendingLabel, onCancel]);

  const toNormalized = (e: React.PointerEvent<HTMLCanvasElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const w = rect.width || 1;
    const h = rect.height || 1;
    return {
      x: Math.min(1, Math.max(0, (e.clientX - rect.left) / w)),
      y: Math.min(1, Math.max(0, (e.clientY - rect.top) / h)),
    };
  };

  const onPointerDown = (e: React.PointerEvent<HTMLCanvasElement>) => {
    const pt = toNormalized(e);
    if (tool === "label") {
      setPendingLabel(pt);
      setLabelText("");
      return;
    }
    dragStart.current = pt;
    e.currentTarget.setPointerCapture?.(e.pointerId);
    if (tool === "box") setDraft(normalizeBox(pt.x, pt.y, pt.x, pt.y, color));
    else setDraft({ kind: "arrow", x1: pt.x, y1: pt.y, x2: pt.x, y2: pt.y, color });
  };

  const onPointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
    const start = dragStart.current;
    if (!start) return;
    const pt = toNormalized(e);
    if (tool === "box") setDraft(normalizeBox(start.x, start.y, pt.x, pt.y, color));
    else if (tool === "arrow") setDraft({ kind: "arrow", x1: start.x, y1: start.y, x2: pt.x, y2: pt.y, color });
  };

  const onPointerUp = (e: React.PointerEvent<HTMLCanvasElement>) => {
    const start = dragStart.current;
    if (!start) return;
    dragStart.current = null;
    e.currentTarget.releasePointerCapture?.(e.pointerId);
    const pt = toNormalized(e);
    const dx = Math.abs(pt.x - start.x);
    const dy = Math.abs(pt.y - start.y);
    if (dx > 0.004 || dy > 0.004) {
      const next: AnnotationShape = tool === "box" ? normalizeBox(start.x, start.y, pt.x, pt.y, color) : { kind: "arrow", x1: start.x, y1: start.y, x2: pt.x, y2: pt.y, color };
      setShapes((prev) => [...prev, next]);
    }
    setDraft(null);
  };

  const commitLabel = () => {
    if (!pendingLabel) return;
    const text = labelText.trim();
    if (text) setShapes((prev) => [...prev, { kind: "label", x: pendingLabel.x, y: pendingLabel.y, text, color }]);
    setPendingLabel(null);
    setLabelText("");
  };

  const attach = async () => {
    setExporting(true);
    try {
      const png = await exportAnnotatedPng(imgRef.current, shapes, rawPng);
      onAttach(png, note.trim());
    } finally {
      setExporting(false);
    }
  };

  return (
    <div className="web-annotator" role="region" aria-label={t("desktop.web.annotate.title")}>
      <div className="web-annotator-bar row">
        <div className="row" role="group" aria-label={t("desktop.web.annotate.tools")} style={{ gap: 4 }}>
          <IconButton icon={mdiRectangleOutline} label={t("desktop.web.annotate.box")} small selected={tool === "box"} onClick={() => setTool("box")} />
          <IconButton icon={mdiArrowTopRight} label={t("desktop.web.annotate.arrow")} small selected={tool === "arrow"} onClick={() => setTool("arrow")} />
          <IconButton icon={mdiFormatText} label={t("desktop.web.annotate.label")} small selected={tool === "label"} onClick={() => setTool("label")} />
        </div>
        <div className="row" role="group" aria-label={t("desktop.web.annotate.color")} style={{ gap: 6 }}>
          {annotationColors.map((c) => (
            <button
              key={c.id}
              type="button"
              className={`web-annotator-swatch ${color === c.hex ? "selected" : ""}`}
              style={{ background: c.hex }}
              aria-label={t(`desktop.web.annotate.color.${c.id}`)}
              aria-pressed={color === c.hex}
              onClick={() => setColor(c.hex)}
            />
          ))}
        </div>
        <span className="spacer" />
        <IconButton icon={mdiUndoVariant} label={t("desktop.web.annotate.undo")} small disabled={shapes.length === 0} onClick={() => setShapes((prev) => prev.slice(0, -1))} />
        <IconButton icon={mdiDeleteOutline} label={t("desktop.web.annotate.clear")} small disabled={shapes.length === 0} onClick={() => setShapes([])} />
      </div>

      <div className="web-annotator-stage">
        <canvas
          ref={canvasRef}
          className={`web-annotator-canvas tool-${tool}`}
          width={960}
          height={600}
          aria-label={t("desktop.web.annotate.canvas")}
          onPointerDown={onPointerDown}
          onPointerMove={onPointerMove}
          onPointerUp={onPointerUp}
        />
        {pendingLabel && (
          <form
            className="web-annotator-label-pop row"
            style={{ left: `${Math.min(80, Math.max(4, pendingLabel.x * 100))}%`, top: `${Math.min(85, Math.max(4, pendingLabel.y * 100))}%` }}
            onSubmit={(e) => {
              e.preventDefault();
              commitLabel();
            }}
          >
            <input
              className="input"
              value={labelText}
              placeholder={t("desktop.web.annotate.label_placeholder")}
              aria-label={t("desktop.web.annotate.label_placeholder")}
              autoFocus
              onChange={(e) => setLabelText(e.target.value)}
            />
            <Button small variant="filled" type="submit" disabled={!labelText.trim()}>
              {t("desktop.add")}
            </Button>
          </form>
        )}
      </div>

      <div className="web-annotator-foot row">
        <input
          className="input spacer"
          value={note}
          placeholder={t("desktop.web.annotate.note_placeholder")}
          aria-label={t("desktop.web.annotate.note_placeholder")}
          onChange={(e) => setNote(e.target.value)}
        />
        <Button small onClick={onCancel} disabled={exporting}>
          {t("desktop.cancel")}
        </Button>
        <Button small variant="filled" icon={mdiCheck} disabled={exporting} onClick={() => void attach()}>
          {t("desktop.web.annotate.attach")}
        </Button>
      </div>
    </div>
  );
}
