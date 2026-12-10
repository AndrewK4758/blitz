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

// Where a Markdown link goes (spec_029_files FIL-56): web and mail links
// to the browser, #anchors within the document, and relative paths to the
// workspace file or folder they name, resolved against the document's own
// folder. Nothing outside the workspace opens.

/** What a link in a Markdown document points at. */
import { joinPath } from "./tree";
import { isAbsPath, isWithinRoot, normalizeSlash, relInRoot, rootOf, type ExternalRootInfo } from "./roots";

/** What a link in a Markdown document points at. */
export type LinkTarget =
  | { kind: "url"; href: string }
  | { kind: "anchor"; id: string }
  | { kind: "path"; path: string; folder: boolean; line?: number; anchor?: string }
  | { kind: "outside" };

function buildPathTarget(path: string, folder: boolean, frag: string): LinkTarget {
  const target: LinkTarget = { kind: "path", path, folder };
  const line = /^L(\d+)(?:-L?\d+)?$/.exec(frag);
  if (line) target.line = Number(line[1]);
  else if (frag) target.anchor = frag;
  return target;
}

function walkWithinRoot(partsStart: string[], rel: string): string[] | null {
  const parts = [...partsStart];
  for (const p of rel.split("/")) {
    if (p === "" || p === ".") continue;
    if (p === "..") {
      if (parts.length === 0) return null;
      parts.pop();
    } else parts.push(p);
  }
  return parts;
}

function resolveAbsTarget(
  rel: string,
  folder: boolean,
  frag: string,
  externalRoots: readonly (string | ExternalRootInfo)[],
  workspaceDir: string,
): LinkTarget | null {
  const norm = normalizeSlash(rel);
  const extTargetRoot = rootOf(norm, externalRoots);
  const wsNorm = workspaceDir ? normalizeSlash(workspaceDir) : "";
  const wsMatch = wsNorm && isWithinRoot(norm, wsNorm) ? wsNorm : null;
  if (extTargetRoot && (!wsMatch || extTargetRoot.length >= wsMatch.length)) {
    const walked = walkWithinRoot([], relInRoot(norm, extTargetRoot));
    if (!walked) return { kind: "outside" };
    const outPath = walked.length === 0 ? extTargetRoot : joinPath(extTargetRoot, walked.join("/"));
    return buildPathTarget(outPath, folder || walked.length === 0, frag);
  }
  if (wsMatch) {
    const walked = walkWithinRoot([], relInRoot(norm, wsMatch));
    if (!walked) return { kind: "outside" };
    return buildPathTarget(walked.join("/"), folder || walked.length === 0, frag);
  }
  return null;
}

/**
 * Where href goes from the document at docPath (workspace-relative or inside a
 * mounted external root; null when in chat, where paths start at primary root).
 */
export function resolveLink(
  href: string,
  docPath: string | null,
  externalRoots: readonly (string | ExternalRootInfo)[] = [],
  workspaceDir = "",
): LinkTarget {
  const h = href.trim();
  const isWinDrive = /^[a-z]:[\\/]/i.test(h);
  if (!isWinDrive && (/^[a-z][a-z0-9+.-]*:/i.test(h) || h.startsWith("//"))) return { kind: "url", href: h };
  if (h.startsWith("#")) return { kind: "anchor", id: decode(h.slice(1)) };
  const hash = h.indexOf("#");
  let rel = decode((hash < 0 ? h : h.slice(0, hash)).replace(/\?.*$/, ""));
  const frag = hash < 0 ? "" : decode(h.slice(hash + 1));
  const folder = rel.endsWith("/") || rel.endsWith("\\");

  if (/^[a-z]:[\\/]/i.test(rel)) {
    return resolveAbsTarget(rel, folder, frag, externalRoots, workspaceDir) ?? { kind: "outside" };
  }

  if (rel.startsWith("/")) {
    const absTarget = resolveAbsTarget(rel, folder, frag, externalRoots, workspaceDir);
    if (absTarget) return absTarget;
  }

  const docRoot = docPath && isAbsPath(docPath) ? rootOf(docPath, externalRoots) : null;
  if (docRoot !== null && docPath !== null) {
    const docRel = relInRoot(docPath, docRoot);
    const base = rel.startsWith("/") ? [] : docRel.split("/").slice(0, -1);
    const walked = walkWithinRoot(base, rel.replace(/^\/+/, ""));
    if (!walked) return { kind: "outside" };
    const outPath = walked.length === 0 ? docRoot : joinPath(docRoot, walked.join("/"));
    return buildPathTarget(outPath, folder || walked.length === 0, frag);
  }
  if (docPath !== null && isAbsPath(docPath)) {
    return { kind: "outside" };
  }

  const base = rel.startsWith("/") || docPath === null ? [] : docPath.split("/").slice(0, -1);
  const walked = walkWithinRoot(base, rel.replace(/^\/+/, ""));
  if (!walked) return { kind: "outside" };
  return buildPathTarget(walked.join("/"), folder || walked.length === 0, frag);
}

function decode(s: string): string {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

/** A heading's id, as GitHub makes it: lower case, punctuation dropped, spaces to dashes. */
export function slug(text: string): string {
  return text
    .trim()
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, "")
    .replace(/\s/g, "-");
}

/** Ids for a document's headings in order: a repeated one gets -1, -2, … */
export function slugger(): (text: string) => string {
  const seen = new Map<string, number>();
  return (text) => {
    const s = slug(text);
    const n = seen.get(s);
    seen.set(s, (n ?? -1) + 1);
    return n === undefined ? s : `${s}-${n + 1}`;
  };
}
