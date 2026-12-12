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

// Built-in browser DOM element picker helpers and isolated-world inspector
// scripts for Electron preview WebContentsViews (Implements: DESK-11, DSK-125).

/** Bounding box of a picked DOM element in viewport pixels. */
export interface ElementBoundingBox {
  x: number;
  y: number;
  width: number;
  height: number;
}

/** DOM element captured by the preview overlay inspector (DESK-11, DSK-125). */
export interface PickedElement {
  selector: string;
  outerHTML: string;
  text: string;
  boundingBox: ElementBoundingBox;
  url: string;
  title: string;
}

/** Size caps applied to picked DOM elements before sending back to the page. */
export const maxElementHTML = 64 << 10;
export const maxElementText = 16 << 10;
export const maxElementSelector = 512;

/**
 * Isolated-world script injected into a preview WebContentsView to highlight
 * hovered DOM nodes and resolve with { selector, outerHTML, text, boundingBox,
 * url, title } on click, or null on Escape / explicit cancellation
 * (Implements: DESK-11, DSK-125).
 */
export const elementPickerScript = `(() => new Promise((resolve) => {
  const MAX_HTML = ${maxElementHTML};
  const MAX_TEXT = ${maxElementText};
  const MAX_SEL = ${maxElementSelector};
  if (typeof window.__blitzDomPickerCancel === "function") {
    try { window.__blitzDomPickerCancel(); } catch {}
  }

  const esc = (s) => {
    if (typeof CSS !== "undefined" && typeof CSS.escape === "function") return CSS.escape(s);
    return String(s).replace(/[^a-zA-Z0-9_-]/g, (ch) => "\\\\" + ch);
  };

  const isUniqueId = (idSel) => {
    try { return document.querySelectorAll(idSel).length === 1; } catch { return true; }
  };

  const nthOfTypeSuffix = (cur) => {
    const parent = cur.parentElement;
    if (!parent || !parent.children) return "";
    let sameTag = 0;
    let idx = 1;
    for (let i = 0; i < parent.children.length; i++) {
      const sib = parent.children[i];
      if (sib.tagName !== cur.tagName) continue;
      sameTag++;
      if (sib === cur) idx = sameTag;
    }
    return sameTag > 1 ? ":nth-of-type(" + idx + ")" : "";
  };

  const segmentFor = (cur, tag) => {
    let seg = tag;
    const clsList = typeof cur.className === "string"
      ? cur.className.trim().split(/\\s+/).filter(Boolean).slice(0, 2)
      : [];
    if (clsList.length) seg += "." + clsList.map(esc).join(".");
    return seg + nthOfTypeSuffix(cur);
  };

  const selectorFor = (node) => {
    const parts = [];
    let cur = node;
    for (let depth = 0; cur && cur.nodeType === 1 && depth < 6; cur = cur.parentElement, depth++) {
      const tag = String(cur.tagName || "").toLowerCase();
      if (!tag) break;
      if (cur.id) {
        const idSel = "#" + esc(cur.id);
        parts.unshift(tag + idSel);
        if (isUniqueId(idSel)) break;
        continue;
      }
      parts.unshift(segmentFor(cur, tag));
      if (tag === "body" || tag === "html") break;
    }
    return parts.join(" > ").slice(0, MAX_SEL);
  };

  const overlay = document.createElement("div");
  overlay.setAttribute("data-blitz-picker", "1");
  overlay.style.cssText = "position:fixed;inset:0;pointer-events:none;z-index:2147483647;";

  const box = document.createElement("div");
  box.style.cssText = "position:fixed;display:none;box-sizing:border-box;border:2px solid #1a73e8;background:rgba(26,115,232,0.16);border-radius:3px;pointer-events:none;";

  const tip = document.createElement("div");
  tip.style.cssText = "position:fixed;display:none;max-width:360px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;padding:2px 6px;border-radius:4px;background:#1a73e8;color:#ffffff;font:600 11px/1.4 ui-monospace,SFMono-Regular,Menlo,monospace;box-shadow:0 2px 6px rgba(0,0,0,0.25);pointer-events:none;";

  overlay.appendChild(box);
  overlay.appendChild(tip);
  const host = document.documentElement || document.body;
  if (host) host.appendChild(overlay);

  let hovered = null;
  let done = false;

  const isOverlay = (el) => {
    let cur = el;
    while (cur) {
      if (cur === overlay) return true;
      cur = cur.parentElement;
    }
    return false;
  };

  const highlight = (el) => {
    hovered = el;
    if (!el || typeof el.getBoundingClientRect !== "function") {
      box.style.display = "none";
      tip.style.display = "none";
      return;
    }
    const r = el.getBoundingClientRect();
    box.style.display = "block";
    box.style.left = Math.round(r.left) + "px";
    box.style.top = Math.round(r.top) + "px";
    box.style.width = Math.max(0, Math.round(r.width)) + "px";
    box.style.height = Math.max(0, Math.round(r.height)) + "px";
    tip.style.display = "block";
    tip.textContent = selectorFor(el) + " · " + Math.round(r.width) + "×" + Math.round(r.height);
    const tipTop = r.top >= 26 ? r.top - 24 : Math.max(4, r.bottom + 4);
    tip.style.left = Math.max(4, Math.round(r.left)) + "px";
    tip.style.top = Math.round(tipTop) + "px";
  };

  const finish = (result) => {
    if (done) return;
    done = true;
    document.removeEventListener("mousemove", onMove, true);
    document.removeEventListener("click", onClick, true);
    document.removeEventListener("keydown", onKey, true);
    if (overlay.parentNode) overlay.parentNode.removeChild(overlay);
    if (window.__blitzDomPickerCancel === cancel) delete window.__blitzDomPickerCancel;
    resolve(result);
  };

  const cancel = () => finish(null);
  window.__blitzDomPickerCancel = cancel;

  const targetAt = (e) => {
    let el = typeof document.elementFromPoint === "function" ? document.elementFromPoint(e.clientX, e.clientY) : e.target;
    if (!el || isOverlay(el)) el = e.target;
    return el && !isOverlay(el) ? el : null;
  };

  const onMove = (e) => {
    const el = targetAt(e);
    if (el && el !== hovered) highlight(el);
  };

  const onClick = (e) => {
    e.preventDefault();
    if (typeof e.stopImmediatePropagation === "function") e.stopImmediatePropagation();
    else if (typeof e.stopPropagation === "function") e.stopPropagation();
    const el = targetAt(e) || hovered;
    if (!el) return finish(null);
    const r = typeof el.getBoundingClientRect === "function" ? el.getBoundingClientRect() : { x: 0, y: 0, width: 0, height: 0 };
    const rawHtml = typeof el.outerHTML === "string" ? el.outerHTML : "";
    const rawText = typeof el.innerText === "string" ? el.innerText : (typeof el.textContent === "string" ? el.textContent : "");
    finish({
      selector: selectorFor(el),
      outerHTML: rawHtml.slice(0, MAX_HTML),
      text: rawText.trim().slice(0, MAX_TEXT),
      boundingBox: {
        x: Math.round(Number(r.x ?? r.left ?? 0) || 0),
        y: Math.round(Number(r.y ?? r.top ?? 0) || 0),
        width: Math.max(0, Math.round(Number(r.width ?? 0) || 0)),
        height: Math.max(0, Math.round(Number(r.height ?? 0) || 0)),
      },
      url: String(location.href || ""),
      title: String(document.title || ""),
    });
  };

  const onKey = (e) => {
    if (e.key !== "Escape") return;
    e.preventDefault();
    if (typeof e.stopImmediatePropagation === "function") e.stopImmediatePropagation();
    finish(null);
  };

  document.addEventListener("mousemove", onMove, true);
  document.addEventListener("click", onClick, true);
  document.addEventListener("keydown", onKey, true);
}))()`;

/**
 * Isolated-world script that cancels an active element picker overlay in a
 * preview WebContentsView (Implements: DESK-11, DSK-125).
 */
export const cancelElementPickerScript = `(() => {
  if (typeof window.__blitzDomPickerCancel === "function") {
    window.__blitzDomPickerCancel();
    return true;
  }
  return false;
})()`;

/** Validates and clamps a raw element payload returned from elementPickerScript. */
export function parsePickedElement(v: unknown): PickedElement | null {
  if (!v || typeof v !== "object") return null;
  const o = v as Record<string, unknown>;
  const selector = typeof o.selector === "string" ? o.selector.trim().slice(0, maxElementSelector) : "";
  const outerHTML = typeof o.outerHTML === "string" ? o.outerHTML.slice(0, maxElementHTML) : "";
  const text = typeof o.text === "string" ? o.text.trim().slice(0, maxElementText) : "";
  if (!selector && !outerHTML && !text) return null;
  const rawBox = (o.boundingBox && typeof o.boundingBox === "object" ? o.boundingBox : {}) as Record<string, unknown>;
  const num = (k: string, min = -100_000) => {
    const n = rawBox[k];
    return typeof n === "number" && Number.isFinite(n) ? Math.min(Math.max(min, Math.round(n)), 100_000) : 0;
  };
  return {
    selector,
    outerHTML,
    text,
    boundingBox: {
      x: num("x"),
      y: num("y"),
      width: num("width", 0),
      height: num("height", 0),
    },
    url: typeof o.url === "string" ? o.url.slice(0, 4096) : "",
    title: typeof o.title === "string" ? o.title.slice(0, 512) : "",
  };
}
