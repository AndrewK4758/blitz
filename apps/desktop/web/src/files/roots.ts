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

// Cross-OS external root helpers for Desktop UI paths (POSIX and Windows).

/** A mounted external workspace root path and its read-only flag. */
export interface ExternalRootInfo {
  path: string;
  readOnly: boolean;
}

/** Converts backslashes to "/" and trims trailing "/" while preserving "/" and drive roots ("C:/"). */
export function normalizeSlash(p: string): string {
  const s = p.replace(/\\/g, "/");
  if (s === "/") return "/";
  if (/^[A-Za-z]:\/+$/.test(s)) return s.slice(0, 2) + "/";
  return s.replace(/\/+$/, "");
}

/** Whether p is a bare Windows drive root ("C:" or "C:/"). */
export function isDriveRoot(p: string): boolean {
  return /^[A-Za-z]:\/?$/.test(p.replace(/\\/g, "/"));
}

/** Whether p is an absolute POSIX, Windows drive, or UNC path. */
export function isAbsPath(p: string): boolean {
  return p.startsWith("/") || /^[A-Za-z]:[\\/]/.test(p) || p.startsWith("//") || p.startsWith("\\\\");
}

function hasDrive(p: string): boolean {
  return /^[A-Za-z]:[\\/]/.test(p);
}

/** Extracts the normalized slash path from a root string or ExternalRootInfo. */
export function rootPathOf(r: string | ExternalRootInfo): string {
  return normalizeSlash(typeof r === "string" ? r : r.path);
}

/** Whether p equals root or lies beneath root at a "/" path boundary. */
export function isWithinRoot(p: string, root: string): boolean {
  const np = normalizeSlash(p);
  const nr = normalizeSlash(root);
  if (!nr || !np) return false;
  const fold = hasDrive(np) || hasDrive(nr);
  const cp = fold ? np.toLowerCase() : np;
  const cr = fold ? nr.toLowerCase() : nr;
  if (cr === "/") return cp.startsWith("/");
  if (isDriveRoot(cr)) return cp === cr || cp.startsWith(cr);
  return cp === cr || cp.startsWith(cr + "/");
}

/** Longest mounted external root containing p, or null when none matches (primary/outside). */
export function rootOf(p: string, roots: readonly (string | ExternalRootInfo)[]): string | null {
  let best: string | null = null;
  for (const r of roots) {
    const nr = rootPathOf(r);
    if (nr && isWithinRoot(p, nr) && (best === null || nr.length > best.length)) best = nr;
  }
  return best;
}

/** Whether two paths belong to the same root (both primary relative, or same external root). */
export function sameRoot(a: string, b: string, roots: readonly (string | ExternalRootInfo)[]): boolean {
  const ra = rootOf(a, roots);
  const rb = rootOf(b, roots);
  if (ra === null && rb === null) return !isAbsPath(a) && !isAbsPath(b);
  if (ra === null || rb === null) return false;
  return hasDrive(ra) || hasDrive(rb) ? ra.toLowerCase() === rb.toLowerCase() : ra === rb;
}

/** Path of p relative to root ("" when p equals root). */
export function relInRoot(p: string, root: string): string {
  const np = normalizeSlash(p);
  const nr = normalizeSlash(root);
  if (!isWithinRoot(np, nr)) return np;
  if (nr === "/") return np.slice(1);
  if (isDriveRoot(nr)) return np.length <= nr.length ? "" : np.slice(nr.length);
  return np.length <= nr.length ? "" : np.slice(nr.length + 1);
}

/** Normalized paths of top-level external roots (not nested beneath another mounted external root). */
export function topLevelRootPaths(roots: readonly (string | ExternalRootInfo)[]): string[] {
  return topLevelExternalRoots(roots.map((r) => ({ path: rootPathOf(r) }))).map((r) => r.path);
}

/** Whether p is the root directory path of any configured external root (including nested roots). */
export function isMountedExternalRoot(p: string, roots: readonly (string | ExternalRootInfo)[]): boolean {
  const np = normalizeSlash(p);
  return roots.some((r) => {
    const nr = rootPathOf(r);
    return nr !== "" && (hasDrive(np) || hasDrive(nr) ? np.toLowerCase() === nr.toLowerCase() : np === nr);
  });
}

/** Whether p is the top-level directory path of a top-level mounted external root header. */
export function isExternalRootHeader(p: string, roots: readonly (string | ExternalRootInfo)[]): boolean {
  return isMountedExternalRoot(p, topLevelRootPaths(roots));
}

/** Whether p lives inside a read-only external root (longest match wins). */
export function isReadOnlyRoot(p: string, roots: readonly ExternalRootInfo[]): boolean {
  let best: ExternalRootInfo | null = null;
  let bestLen = -1;
  for (const r of roots) {
    const nr = normalizeSlash(r.path);
    if (nr && isWithinRoot(p, nr) && nr.length > bestLen) {
      best = r;
      bestLen = nr.length;
    }
  }
  return best?.readOnly ?? false;
}

/** Filters out external roots nested inside workspaceDir (already visible in the primary tree). */
export function filterNonNestedRoots<T extends { path: string }>(workspaceDir: string, roots: readonly T[]): T[] {
  if (!workspaceDir) return [...roots];
  return roots.filter((r) => !isWithinRoot(r.path, workspaceDir));
}

/** Filters out external roots already nested beneath another external root so top-level shelf sections never duplicate. */
export function topLevelExternalRoots<T extends { path: string }>(roots: readonly T[]): T[] {
  return roots.filter((r) => {
    const nr = normalizeSlash(r.path);
    return !roots.some((o) => {
      const no = normalizeSlash(o.path);
      const same = hasDrive(nr) || hasDrive(no) ? nr.toLowerCase() === no.toLowerCase() : nr === no;
      return !same && isWithinRoot(nr, no);
    });
  });
}

/** Resolves a primary-relative or canonical external path to an absolute OS path for desktop host IPC. */
export function absolutePath(workspaceDir: string, p: string): string {
  if (isAbsPath(p)) return p;
  if (!p) return workspaceDir;
  const sep = workspaceDir.includes("\\") ? "\\" : "/";
  const base = workspaceDir.replace(/[\\/]+$/, "");
  const rel = sep === "\\" ? p.replace(/\//g, "\\") : p;
  return `${base}${sep}${rel}`;
}

/** Short display label for an external root header. */
export function displayRootName(rootPath: string): string {
  const n = normalizeSlash(rootPath).replace(/\/+$/, "");
  return n.split("/").filter(Boolean).pop() || rootPath;
}

/** One clickable segment in the editor breadcrumb bar. */
export interface BreadcrumbPart {
  label: string;
  path: string;
  title?: string;
}

function joinRootAndRel(root: string, rel: string): string {
  if (!rel) return root;
  if (root === "/" || isDriveRoot(root)) return `${root}${rel}`;
  return `${root}/${rel}`;
}

/**
 * Builds breadcrumb segments for a tab path, anchoring external paths at their
 * mounted root header instead of splitting on a leading "/" or drive letter.
 */
export function tabBreadcrumbs(path: string, externalRoots: readonly (string | ExternalRootInfo)[] = []): BreadcrumbPart[] {
  if (!path) return [];
  const norm = isAbsPath(path) ? normalizeSlash(path) : path;
  const extRoot = rootOf(norm, topLevelRootPaths(externalRoots));
  if (extRoot) {
    const out: BreadcrumbPart[] = [{ label: displayRootName(extRoot), path: extRoot, title: extRoot }];
    const rel = relInRoot(norm, extRoot);
    if (!rel) return out;
    const segs = rel.split("/").filter(Boolean);
    for (let i = 0; i < segs.length; i++) {
      out.push({ label: segs[i], path: joinRootAndRel(extRoot, segs.slice(0, i + 1).join("/")) });
    }
    return out;
  }
  if (isAbsPath(norm)) {
    return [{ label: norm, path: norm, title: norm }];
  }
  const parts = norm.split("/");
  return parts.map((part, i) => ({ label: part, path: parts.slice(0, i + 1).join("/") }));
}
