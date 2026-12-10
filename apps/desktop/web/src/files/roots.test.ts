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

import path from "node:path";
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { FileEntrySchema, FileKind } from "../gen/blitz/v1/file_pb";
import { parseFileRef } from "./paths";
import {
  absolutePath,
  displayRootName,
  filterNonNestedRoots,
  isAbsPath,
  isExternalRootHeader,
  isMountedExternalRoot,
  isReadOnlyRoot,
  isWithinRoot,
  normalizeSlash,
  relInRoot,
  rootOf,
  sameRoot,
  tabBreadcrumbs,
  topLevelExternalRoots,
  topLevelRootPaths,
  type ExternalRootInfo,
} from "./roots";
import { findEntry } from "./shelfTypes";
import { ancestors, emptyTree, moveTarget, parentOf, problemsUp, pruneRemovedRoots, setExpanded, shownFolders, withChildren } from "./tree";

const folder = (p: string) => create(FileEntrySchema, { path: p, name: path.posix.basename(p), kind: FileKind.FOLDER });
const file = (p: string) => create(FileEntrySchema, { path: p, name: path.posix.basename(p), kind: FileKind.FILE });

const extRO = path.posix.join("/ext", "ro");
const extSubRW = path.posix.join(extRO, "sub-rw");
const winRO = path.win32.join("C:\\", "Ext", "WinRO");
const winExt = path.posix.join("C:", "ext", "win");
const wsPosix = path.posix.join("/ws", "app");
const wsWin = path.win32.join("C:\\", "ws", "app");

describe("external root path helpers", () => {
  const roots: ExternalRootInfo[] = [
    { path: extRO, readOnly: true },
    { path: extSubRW, readOnly: false },
    { path: `${winRO}\\`, readOnly: true },
  ];

  it("normalizes slashes and identifies absolute roots across OSes", () => {
    expect(normalizeSlash(`${winRO}\\`)).toBe("C:/Ext/WinRO");
    expect(normalizeSlash("C:\\")).toBe("C:/");
    expect(normalizeSlash("/")).toBe("/");
    expect(isAbsPath(path.posix.join(extRO, "a.go"))).toBe(true);
    expect(isAbsPath(path.win32.join("C:\\", "ext", "a.go"))).toBe(true);
    expect(isAbsPath("src/a.go")).toBe(false);
    expect(displayRootName("C:/Ext/WinRO/")).toBe("WinRO");
  });

  it("enforces prefix boundaries, longest root match, and case folding on Windows", () => {
    expect(isWithinRoot(path.posix.join(extRO, "a.go"), extRO)).toBe(true);
    expect(isWithinRoot(path.posix.join("/ext", "ro-other", "a.go"), extRO)).toBe(false);
    expect(isWithinRoot(path.posix.join("c:", "ext", "winro", "sub", "b.ts"), winRO)).toBe(true);
    expect(rootOf(path.posix.join(extSubRW, "file.txt"), roots)).toBe(extSubRW);
    expect(isReadOnlyRoot(path.posix.join(extRO, "docs", "a.md"), roots)).toBe(true);
    expect(isReadOnlyRoot(path.posix.join(extSubRW, "file.txt"), roots)).toBe(false);
    expect(isReadOnlyRoot(path.posix.join("c:", "ext", "winro", "a.md"), roots)).toBe(true);
    expect(sameRoot("src/a.go", "docs/b.md", roots)).toBe(true);
    expect(sameRoot(path.posix.join(extRO, "a.go"), path.posix.join(extRO, "docs", "b.md"), roots)).toBe(true);
    expect(sameRoot("src/a.go", path.posix.join(extRO, "docs", "b.md"), roots)).toBe(false);
    expect(isExternalRootHeader(extRO, roots)).toBe(true);
    expect(isExternalRootHeader(path.posix.join(extRO, "docs"), roots)).toBe(false);
    expect(relInRoot(path.win32.join(winRO, "sub", "a.ts"), "c:/ext/winro")).toBe("sub/a.ts");
  });

  it("filters nested primary subdirs and builds OS display paths", () => {
    const filtered = filterNonNestedRoots(wsPosix, [
      { path: path.posix.join(wsPosix, "vendor-ro"), readOnly: true },
      { path: extRO, readOnly: true },
    ]);
    expect(filtered).toEqual([{ path: extRO, readOnly: true }]);
    expect(absolutePath(wsPosix, "src/main.go")).toBe(path.posix.join(wsPosix, "src", "main.go"));
    expect(absolutePath(wsPosix, path.posix.join(extRO, "notes.md"))).toBe(path.posix.join(extRO, "notes.md"));
    expect(absolutePath(wsWin, "src/main.go")).toBe(path.win32.join(wsWin, "src", "main.go"));
  });
});

describe("multi-root tree and parseFileRef", () => {
  const roots: ExternalRootInfo[] = [
    { path: extRO, readOnly: true },
    { path: winExt, readOnly: false },
  ];

  it("computes parentOf and ancestors cleanly for POSIX and Windows external roots", () => {
    expect(parentOf(extRO, roots)).toBe("");
    expect(parentOf(path.posix.join(extRO, "docs", "a.md"), roots)).toBe(path.posix.join(extRO, "docs"));
    expect(parentOf(winExt, roots)).toBe("");
    expect(parentOf(path.posix.join(winExt, "a", "b.ts"), roots)).toBe(path.posix.join(winExt, "a"));

    expect(ancestors(path.posix.join(extRO, "docs", "sub", "a.md"), roots)).toEqual([extRO, path.posix.join(extRO, "docs"), path.posix.join(extRO, "docs", "sub")]);
    const winAncestors = ancestors(path.posix.join(winExt, "a", "b.ts"), roots);
    expect(winAncestors).toEqual([winExt, path.posix.join(winExt, "a")]);
    expect(winAncestors).not.toContain("C:");
    expect(ancestors(path.posix.join("C:", "unlisted", "a", "b.ts"))).toEqual([path.posix.join("C:", "unlisted"), path.posix.join("C:", "unlisted", "a")]);

    const probs = problemsUp(new Map([[path.posix.join(winExt, "a", "b.ts"), "error"]]), roots);
    expect(probs.get(winExt)).toBe("error");
    expect(probs.has("C:")).toBe(false);
  });

  it("preserves loaded external subtrees when refreshing '' and prunes removed roots", () => {
    const extDocs = path.posix.join(extRO, "docs");
    let tree = withChildren(emptyTree, "", [folder("src"), file("go.mod")]);
    tree = withChildren(tree, extRO, [folder(extDocs), file(path.posix.join(extRO, "README.md"))]);
    tree = withChildren(tree, extDocs, [file(path.posix.join(extDocs, "spec.md"))]);
    tree = setExpanded(setExpanded(tree, extRO, true), extDocs, true);

    tree = withChildren(tree, "", [folder("src"), file("go.mod")]);
    expect(tree.children.has(extRO)).toBe(true);
    expect(tree.children.has(extDocs)).toBe(true);
    expect(shownFolders(tree, roots)).toEqual(["", extRO, extDocs]);

    const pruned = pruneRemovedRoots(tree, [{ path: winExt, readOnly: false }]);
    expect(pruned.children.has(extRO)).toBe(false);
    expect(pruned.children.has(extDocs)).toBe(false);
    expect(pruned.expanded.has(extRO)).toBe(false);
    expect(pruned.children.has("")).toBe(true);
  });

  it("rejects root headers and cross-root moves in moveTarget", () => {
    expect(moveTarget(extRO, "src", roots)).toBeNull();
    expect(moveTarget("go.mod", extRO, roots)).toBeNull();
    expect(moveTarget(path.posix.join(extRO, "a.md"), winExt, roots)).toBeNull();
    expect(moveTarget(path.posix.join(extRO, "a.md"), path.posix.join(extRO, "docs"), roots)).toBe(path.posix.join(extRO, "docs", "a.md"));
  });

  it("resolves POSIX and Windows external paths in parseFileRef", () => {
    const specPath = path.posix.join(extRO, "docs", "spec.md");
    expect(parseFileRef(`${specPath}:14:2`, wsPosix, roots)).toEqual({
      path: specPath,
      line: 14,
      column: 2,
    });
    expect(parseFileRef(`${path.win32.join("C:\\", "ext", "win", "src", "app.ts")}:9`, wsPosix, roots)).toEqual({
      path: path.posix.join(winExt, "src", "app.ts"),
      line: 9,
    });
    expect(parseFileRef(path.posix.join("/unmounted", "secret.txt"), wsPosix, roots)).toBeNull();
  });

  it("builds multi-root breadcrumbs anchored at the external root header", () => {
    expect(tabBreadcrumbs("src/app.ts", roots)).toEqual([
      { label: "src", path: "src" },
      { label: "app.ts", path: "src/app.ts" },
    ]);
    expect(tabBreadcrumbs(path.posix.join(extRO, "docs", "spec.md"), roots)).toEqual([
      { label: "ro", path: extRO, title: extRO },
      { label: "docs", path: path.posix.join(extRO, "docs") },
      { label: "spec.md", path: path.posix.join(extRO, "docs", "spec.md") },
    ]);
    expect(tabBreadcrumbs(path.win32.join("C:\\", "ext", "win", "src", "app.ts"), roots)).toEqual([
      { label: "win", path: winExt, title: winExt },
      { label: "src", path: path.posix.join(winExt, "src") },
      { label: "app.ts", path: path.posix.join(winExt, "src", "app.ts") },
    ]);
    expect(tabBreadcrumbs(extRO, roots)).toEqual([{ label: "ro", path: extRO, title: extRO }]);
    const unlisted = path.posix.join("C:", "unlisted", "file.txt");
    expect(tabBreadcrumbs(unlisted, roots)).toEqual([{ label: unlisted, path: unlisted, title: unlisted }]);
    expect(isAbsPath("\\\\server\\share\\doc.md")).toBe(true);
    expect(
      topLevelExternalRoots([
        { path: extRO, readOnly: true },
        { path: extSubRW, readOnly: false },
        { path: winExt, readOnly: false },
      ]),
    ).toEqual([
      { path: extRO, readOnly: true },
      { path: winExt, readOnly: false },
    ]);
  });

  it("keeps nested external roots navigable, non-duplicated, and boundary-guarded", () => {
    const extBase = path.posix.join("/ext", "base");
    const extNestedRO = path.posix.join(extBase, "ro");
    const extNestedRW = path.posix.join(extBase, "sub");
    const nestedRoots: ExternalRootInfo[] = [
      { path: extBase, readOnly: false },
      { path: extNestedRO, readOnly: true },
      { path: extNestedRW, readOnly: false },
    ];

    expect(topLevelRootPaths(nestedRoots)).toEqual([extBase]);
    expect(isExternalRootHeader(extBase, nestedRoots)).toBe(true);
    expect(isExternalRootHeader(extNestedRO, nestedRoots)).toBe(false);
    expect(isMountedExternalRoot(extBase, nestedRoots)).toBe(true);
    expect(isMountedExternalRoot(extNestedRO, nestedRoots)).toBe(true);
    expect(isMountedExternalRoot(path.posix.join(extNestedRO, "secret.txt"), nestedRoots)).toBe(false);

    expect(parentOf(extBase, nestedRoots)).toBe("");
    expect(parentOf(extNestedRO, nestedRoots)).toBe(extBase);
    expect(parentOf(extNestedRW, nestedRoots)).toBe(extBase);
    expect(ancestors(path.posix.join(extNestedRO, "secret.txt"), nestedRoots)).toEqual([extBase, extNestedRO]);
    expect(ancestors(extNestedRO, nestedRoots)).toEqual([extBase]);

    expect(tabBreadcrumbs(path.posix.join(extNestedRO, "secret.txt"), nestedRoots)).toEqual([
      { label: "base", path: extBase, title: extBase },
      { label: "ro", path: extNestedRO },
      { label: "secret.txt", path: path.posix.join(extNestedRO, "secret.txt") },
    ]);

    let tree = withChildren(emptyTree, extBase, [folder(extNestedRO), folder(extNestedRW), file(path.posix.join(extBase, "a.txt"))]);
    tree = withChildren(tree, extNestedRO, [file(path.posix.join(extNestedRO, "secret.txt"))]);
    tree = setExpanded(setExpanded(tree, extBase, true), extNestedRO, true);
    expect(findEntry(tree, extBase, nestedRoots)?.path).toBe(extBase);
    expect(findEntry(tree, extNestedRO, nestedRoots)?.path).toBe(extNestedRO);
    expect(findEntry(tree, extNestedRW, nestedRoots)?.path).toBe(extNestedRW);
    expect(shownFolders(tree, nestedRoots)).toEqual(["", extBase, extNestedRO]);

    // Collapsing the top-level parent hides the nested root from active watch folders.
    const collapsed = setExpanded(tree, extBase, false);
    expect(shownFolders(collapsed, nestedRoots)).toEqual([""]);

    // Moves within a nested RW root work; moving a mounted root or crossing root boundaries is blocked.
    const nestedDir = path.posix.join(extNestedRW, "dir");
    expect(moveTarget(path.posix.join(extNestedRW, "note.txt"), nestedDir, nestedRoots)).toBe(path.posix.join(nestedDir, "note.txt"));
    expect(moveTarget(extNestedRW, extBase, nestedRoots)).toBeNull();
    expect(moveTarget(path.posix.join(extBase, "a.txt"), extNestedRW, nestedRoots)).toBeNull();
  });
});
