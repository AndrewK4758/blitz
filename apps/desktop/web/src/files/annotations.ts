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

// Pure drawing and export helpers for built-in browser region annotations
// (Implements: DESK-11, DSK-125).

/** Interactive drawing tool for preview screenshot annotation. */
export type AnnotationTool = "box" | "arrow" | "label";

/** A single annotation drawn over a preview snapshot in normalized 0..1 coordinates. */
export type AnnotationShape =
  | { kind: "box"; x: number; y: number; width: number; height: number; color: string }
  | { kind: "arrow"; x1: number; y1: number; x2: number; y2: number; color: string }
  | { kind: "label"; x: number; y: number; text: string; color: string };

/** High-contrast annotation ink swatches. */
export const annotationColors = [
  { id: "red", hex: "#e53935" },
  { id: "blue", hex: "#1a73e8" },
  { id: "amber", hex: "#f57c00" },
  { id: "green", hex: "#2e7d32" },
] as const;

/** Normalizes two drag endpoints into a non-negative box in [0, 1] coordinates. */
export function normalizeBox(x1: number, y1: number, x2: number, y2: number, color: string): Extract<AnnotationShape, { kind: "box" }> {
  const clamp = (v: number) => Math.min(1, Math.max(0, v));
  const lx = clamp(Math.min(x1, x2));
  const ly = clamp(Math.min(y1, y2));
  const rx = clamp(Math.max(x1, x2));
  const ry = clamp(Math.max(y1, y2));
  return { kind: "box", x: lx, y: ly, width: rx - lx, height: ry - ly, color };
}

/** Draws a single annotation shape onto a 2D canvas context of size width × height. */
export function drawAnnotation(ctx: CanvasRenderingContext2D, shape: AnnotationShape, width: number, height: number): void {
  const strokeWidth = Math.max(2, Math.round(Math.min(width, height) * 0.004));
  ctx.save();
  ctx.strokeStyle = shape.color;
  ctx.fillStyle = shape.color;
  ctx.lineWidth = strokeWidth;
  ctx.lineCap = "round";
  ctx.lineJoin = "round";

  if (shape.kind === "box") {
    const x = shape.x * width;
    const y = shape.y * height;
    const w = shape.width * width;
    const h = shape.height * height;
    ctx.strokeRect(x, y, w, h);
    ctx.globalAlpha = 0.12;
    ctx.fillRect(x, y, w, h);
  } else if (shape.kind === "arrow") {
    const x1 = shape.x1 * width;
    const y1 = shape.y1 * height;
    const x2 = shape.x2 * width;
    const y2 = shape.y2 * height;
    ctx.beginPath();
    ctx.moveTo(x1, y1);
    ctx.lineTo(x2, y2);
    ctx.stroke();

    const angle = Math.atan2(y2 - y1, x2 - x1);
    const headLen = Math.max(10, strokeWidth * 4.5);
    ctx.beginPath();
    ctx.moveTo(x2, y2);
    ctx.lineTo(x2 - headLen * Math.cos(angle - Math.PI / 6), y2 - headLen * Math.sin(angle - Math.PI / 6));
    ctx.lineTo(x2 - headLen * Math.cos(angle + Math.PI / 6), y2 - headLen * Math.sin(angle + Math.PI / 6));
    ctx.closePath();
    ctx.fill();
  } else {
    const fontSize = Math.max(13, Math.round(Math.min(width, height) * 0.022));
    ctx.font = `600 ${fontSize}px system-ui, -apple-system, sans-serif`;
    const padX = Math.round(fontSize * 0.5);
    const padY = Math.round(fontSize * 0.35);
    const textW = ctx.measureText(shape.text).width;
    const pillW = textW + padX * 2;
    const pillH = fontSize + padY * 2;
    const x = Math.min(Math.max(4, shape.x * width), Math.max(4, width - pillW - 4));
    const y = Math.min(Math.max(4, shape.y * height - pillH / 2), Math.max(4, height - pillH - 4));
    ctx.beginPath();
    if (typeof ctx.roundRect === "function") ctx.roundRect(x, y, pillW, pillH, 6);
    else ctx.rect(x, y, pillW, pillH);
    ctx.fill();
    ctx.fillStyle = "#ffffff";
    ctx.textBaseline = "middle";
    ctx.fillText(shape.text, x + padX, y + pillH / 2);
  }
  ctx.restore();
}

/** Renders the base image and every annotation shape onto canvas at its pixel dimensions. */
export function renderAnnotations(
  canvas: HTMLCanvasElement,
  image: HTMLImageElement | null,
  shapes: readonly AnnotationShape[],
  draft?: AnnotationShape | null,
): void {
  const ctx = canvas.getContext("2d");
  if (!ctx) return;
  const w = canvas.width;
  const h = canvas.height;
  ctx.clearRect(0, 0, w, h);
  if (image && image.complete && image.naturalWidth > 0) {
    ctx.drawImage(image, 0, 0, w, h);
  }
  for (const s of shapes) drawAnnotation(ctx, s, w, h);
  if (draft) drawAnnotation(ctx, draft, w, h);
}

/** Exports an annotated screenshot as PNG bytes, falling back to fallbackBytes if canvas encoding is unavailable. */
export async function exportAnnotatedPng(
  image: HTMLImageElement | null,
  shapes: readonly AnnotationShape[],
  fallbackBytes: Uint8Array,
): Promise<Uint8Array> {
  if (!image || !image.naturalWidth || !image.naturalHeight) return fallbackBytes;
  const out = document.createElement("canvas");
  out.width = image.naturalWidth;
  out.height = image.naturalHeight;
  renderAnnotations(out, image, shapes);
  if (typeof out.toBlob === "function") {
    const blob = await new Promise<Blob | null>((resolve) => out.toBlob((b) => resolve(b), "image/png"));
    if (blob) return new Uint8Array(await blob.arrayBuffer());
  }
  if (typeof out.toDataURL === "function") {
    const dataUrl = out.toDataURL("image/png");
    const comma = dataUrl.indexOf(",");
    if (comma > 0) {
      return Uint8Array.from(atob(dataUrl.slice(comma + 1)), (c) => c.charCodeAt(0));
    }
  }
  return fallbackBytes;
}
