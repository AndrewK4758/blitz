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

// Files dropped or pasted into a Markdown document (spec_037_visual_editor
// VE-11a): a workspace file is linked where it is, relative to the
// document; a file from the computer is saved beside the document first
// (in its images/ folder if it has one). Pictures become images, other
// files links.
import { files } from "../api";
import { droppedPaths } from "../desktop";
import { FileKind } from "../gen/blitz/v1/file_pb";
import { keepBoth, uploadFile, type UploadClient } from "./upload";
import { isAbsPath, isWithinRoot, normalizeSlash, relInRoot, rootOf, type ExternalRootInfo } from "./roots";
import { dragType, joinPath, parentOf } from "./tree";

/** The picture file extensions an image can be made of. */
export const imageExtensions = ["png", "jpg", "jpeg", "gif", "webp", "svg", "avif", "bmp", "ico"];

/** Whether the file at path is a picture, by its extension. */
export function isImagePath(path: string): boolean {
  const dot = path.lastIndexOf(".");
  return dot >= 0 && imageExtensions.includes(path.slice(dot + 1).toLowerCase());
}

/** The link from the document at docPath to target (bounded within owning root, or canonical across roots). */
export function relativeLink(docPath: string, target: string, externalRoots: readonly (string | ExternalRootInfo)[] = [], workspaceDir = ""): string {
  const docRoot = rootOf(docPath, externalRoots);
  const tgtRoot = rootOf(target, externalRoots);
  if (docRoot !== tgtRoot) {
    const cleanTarget = normalizeSlash(target);
    const full = tgtRoot === null && !isAbsPath(target) && workspaceDir ? joinPath(normalizeSlash(workspaceDir), cleanTarget) : cleanTarget;
    return full.split("/").map((s, i) => (i === 0 && /^[A-Za-z]:$/.test(s) ? s : encodeURIComponent(s))).join("/");
  }
  const fromDoc = docRoot ? relInRoot(docPath, docRoot) : docPath;
  const toTarget = tgtRoot ? relInRoot(target, tgtRoot) : target;
  const from = parentOf(fromDoc).split("/").filter(Boolean);
  const to = toTarget.split("/").filter(Boolean);
  let same = 0;
  while (same < from.length && same < to.length - 1 && from[same] === to[same]) same++;
  const up = from.slice(same).map(() => "..");
  return [...up, ...to.slice(same)].map(encodeURIComponent).join("/");
}

/** A picture's description from its file name: "team-photo_2.png" is "team photo 2". */
export function altText(name: string): string {
  const base = name.split("/").pop() ?? name;
  const dot = base.lastIndexOf(".");
  return (dot > 0 ? base.slice(0, dot) : base).replace(/[-_]+/g, " ").trim();
}

/** What a dropped file becomes in the document. */
export interface Insert {
  kind: "image" | "link";
  /** The link, relative to the document. */
  src: string;
  /** An image's description, or a link's text. */
  text: string;
}

/** ins as Markdown, one per line. */
export function insertMarkdown(ins: Insert[]): string {
  const esc = (t: string) => t.replace(/[[\]\\]/g, "\\$&");
  return ins.map((i) => `${i.kind === "image" ? "!" : ""}[${esc(i.text)}](${i.src})`).join("\n");
}

/** text with a space before and after where its neighbours aren't space (or the line's ends) already. */
export function spaced(before: string, text: string, after: string): string {
  const gap = (c: string) => c !== "" && !/\s/.test(c);
  return (gap(before) ? " " : "") + text + (gap(after) ? " " : "");
}

/** A name for a picture pasted without one (a screenshot): "pasted-2026-10-23-0915.png". */
export function pastedName(type: string, now = new Date()): string {
  const ext = { "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp", "image/svg+xml": "svg" }[type] ?? "png";
  const p = (n: number) => String(n).padStart(2, "0");
  return `pasted-${now.getFullYear()}-${p(now.getMonth() + 1)}-${p(now.getDate())}-${p(now.getHours())}${p(now.getMinutes())}.${ext}`;
}

/**
 * What was dropped, read while the event lasts: workspace paths dragged
 * from the tree (in a browser), and files (from the computer, or from
 * the tree in the app, whose drags are the computer's).
 */
export function readDocDrop(dt: DataTransfer): { paths: string[]; files: File[] } | null {
  // Several rows dragged together come one a line (FIL-74).
  const paths = dt.getData(dragType).split("\n").filter(Boolean);
  if (paths.length > 0) return { paths, files: [] };
  const files = Array.from(dt.files);
  return files.length > 0 ? { paths: [], files } : null;
}

/**
 * The workspace path of the file at abs on the computer, if it's in the
 * workspace dir; null otherwise.
 */
export function inWorkspace(dir: string, abs: string, externalRoots: readonly (string | ExternalRootInfo)[] = []): string | null {
  if (isWithinRoot(abs, dir)) {
    const rel = relInRoot(abs, dir);
    return rel || null;
  }
  const extRoot = rootOf(abs, externalRoots);
  if (extRoot) {
    const rel = relInRoot(abs, extRoot);
    return rel ? normalizeSlash(abs) : null;
  }
  return null;
}

/** The folder a file from the computer is saved in for the document at docPath: its images/ folder if it has one, else its own. */
export async function saveFolder(
  list: (folder: string) => Promise<{ name: string; folder: boolean }[]>,
  docPath: string,
  externalRoots: readonly (string | ExternalRootInfo)[] = [],
): Promise<{ folder: string; taken: Set<string> }> {
  const here = parentOf(docPath, externalRoots) || rootOf(docPath, externalRoots) || "";
  const entries = await list(here);
  if (entries.some((e) => e.name === "images" && e.folder)) {
    const inside = joinPath(here, "images");
    return { folder: inside, taken: new Set((await list(inside)).map((e) => e.name)) };
  }
  return { folder: here, taken: new Set(entries.map((e) => e.name)) };
}

/**
 * What a drop (or a paste: files only) into the document at docPath
 * inserts: workspace files linked where they are, the computer's saved
 * beside the document first. names gives a pasted file without a name
 * its name.
 */
export async function insertsFor(
  c: UploadClient,
  list: (folder: string) => Promise<{ name: string; folder: boolean }[]>,
  dir: string,
  docPath: string,
  drop: { paths: string[]; files: File[] },
  where = droppedPaths,
  externalRoots: readonly (string | ExternalRootInfo)[] = [],
): Promise<Insert[]> {
  const linked = [...drop.paths];
  const outside: File[] = [];
  const abs = drop.files.length > 0 ? await where(drop.files) : [];
  drop.files.forEach((f, i) => {
    const rel = abs[i] ? inWorkspace(dir, abs[i], externalRoots) : null;
    if (rel !== null) linked.push(rel);
    else outside.push(f);
  });
  const saved: string[] = [];
  if (outside.length > 0) {
    const { folder, taken } = await saveFolder(list, docPath, externalRoots);
    for (const f of outside) {
      const name = keepBoth(f.name && f.name !== "image.png" ? f.name : pastedName(f.type), taken);
      taken.add(name);
      const path = joinPath(folder, name);
      await uploadFile(c, dir, path, f, false);
      saved.push(path);
    }
  }
  return [...linked, ...saved].map((p) => {
    const name = p.split("/").pop() ?? p;
    return isImagePath(p)
      ? { kind: "image", src: relativeLink(docPath, p, externalRoots, dir), text: altText(name) }
      : { kind: "link", src: relativeLink(docPath, p, externalRoots, dir), text: name };
  });
}

/** Lists a workspace folder's names for saveFolder, hidden ones included. */
export function folderLister(dir: string) {
  return async (folder: string) => (await files.listDir({ workspace: dir, path: folder, showHidden: true })).entries.map((e) => ({ name: e.name, folder: e.kind === FileKind.FOLDER }));
}

/** insertsFor in the workspace dir, through the service. */
export const insertsIn = (
  dir: string,
  docPath: string,
  drop: { paths: string[]; files: File[] },
  externalRoots: readonly (string | ExternalRootInfo)[] = [],
) => insertsFor(files, folderLister(dir), dir, docPath, drop, droppedPaths, externalRoots);
