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
  isReadOnlyRoot,
  isWithinRoot,
  normalizeSlash,
  relInRoot,
  rootOf,
  sameRoot,
  tabBreadcrumbs,
  topLevelExternalRoots,
  type ExternalRootInfo,
} from "./roots";
import { ancestors, emptyTree, moveTarget, parentOf, problemsUp, pruneRemovedRoots, setExpanded, shownFolders, withChildren } from "./tree";

const folder = (path: string) => create(FileEntrySchema, { path, name: path.split("/").pop(), kind: FileKind.FOLDER });
const file = (path: string) => create(FileEntrySchema, { path, name: path.split("/").pop(), kind: FileKind.FILE });

describe("external root path helpers", () => {
  const roots: ExternalRootInfo[] = [
    { path: "/ext/ro", readOnly: true },
    { path: "/ext/ro/sub-rw", readOnly: false },
    { path: "C:\\Ext\\WinRO\\", readOnly: true },
  ];

  it("normalizes slashes and identifies absolute roots across OSes", () => {
    expect(normalizeSlash("C:\\Ext\\WinRO\\")).toBe("C:/Ext/WinRO");
    expect(normalizeSlash("C:\\")).toBe("C:/");
    expect(normalizeSlash("/")).toBe("/");
    expect(isAbsPath("/ext/ro/a.go")).toBe(true);
    expect(isAbsPath("C:\\ext\\a.go")).toBe(true);
    expect(isAbsPath("src/a.go")).toBe(false);
    expect(displayRootName("C:/Ext/WinRO/")).toBe("WinRO");
  });

  it("enforces prefix boundaries, longest root match, and case folding on Windows", () => {
    expect(isWithinRoot("/ext/ro/a.go", "/ext/ro")).toBe(true);
    expect(isWithinRoot("/ext/ro-other/a.go", "/ext/ro")).toBe(false);
    expect(isWithinRoot("c:/ext/winro/sub/b.ts", "C:\\Ext\\WinRO")).toBe(true);
    expect(rootOf("/ext/ro/sub-rw/file.txt", roots)).toBe("/ext/ro/sub-rw");
    expect(isReadOnlyRoot("/ext/ro/docs/a.md", roots)).toBe(true);
    expect(isReadOnlyRoot("/ext/ro/sub-rw/file.txt", roots)).toBe(false);
    expect(isReadOnlyRoot("c:/ext/winro/a.md", roots)).toBe(true);
    expect(sameRoot("src/a.go", "docs/b.md", roots)).toBe(true);
    expect(sameRoot("/ext/ro/a.go", "/ext/ro/docs/b.md", roots)).toBe(true);
    expect(sameRoot("src/a.go", "/ext/ro/docs/b.md", roots)).toBe(false);
    expect(isExternalRootHeader("/ext/ro", roots)).toBe(true);
    expect(isExternalRootHeader("/ext/ro/docs", roots)).toBe(false);
    expect(relInRoot("C:\\Ext\\WinRO\\sub\\a.ts", "c:/ext/winro")).toBe("sub/a.ts");
  });

  it("filters nested primary subdirs and builds OS display paths", () => {
    const filtered = filterNonNestedRoots("/ws/app", [
      { path: "/ws/app/vendor-ro", readOnly: true },
      { path: "/ext/ro", readOnly: true },
    ]);
    expect(filtered).toEqual([{ path: "/ext/ro", readOnly: true }]);
    expect(absolutePath("/ws/app", "src/main.go")).toBe("/ws/app/src/main.go");
    expect(absolutePath("/ws/app", "/ext/ro/notes.md")).toBe("/ext/ro/notes.md");
    expect(absolutePath("C:\\ws\\app", "src/main.go")).toBe("C:\\ws\\app\\src\\main.go");
  });
});

describe("multi-root tree and parseFileRef", () => {
  const roots: ExternalRootInfo[] = [
    { path: "/ext/ro", readOnly: true },
    { path: "C:/ext/win", readOnly: false },
  ];

  it("computes parentOf and ancestors cleanly for POSIX and Windows external roots", () => {
    expect(parentOf("/ext/ro", roots)).toBe("");
    expect(parentOf("/ext/ro/docs/a.md", roots)).toBe("/ext/ro/docs");
    expect(parentOf("C:/ext/win", roots)).toBe("");
    expect(parentOf("C:/ext/win/a/b.ts", roots)).toBe("C:/ext/win/a");

    expect(ancestors("/ext/ro/docs/sub/a.md", roots)).toEqual(["/ext/ro", "/ext/ro/docs", "/ext/ro/docs/sub"]);
    const winAncestors = ancestors("C:/ext/win/a/b.ts", roots);
    expect(winAncestors).toEqual(["C:/ext/win", "C:/ext/win/a"]);
    expect(winAncestors).not.toContain("C:");
    expect(ancestors("C:/unlisted/a/b.ts")).toEqual(["C:/unlisted", "C:/unlisted/a"]);

    const probs = problemsUp(new Map([["C:/ext/win/a/b.ts", "error"]]), roots);
    expect(probs.get("C:/ext/win")).toBe("error");
    expect(probs.has("C:")).toBe(false);
  });

  it("preserves loaded external subtrees when refreshing '' and prunes removed roots", () => {
    let tree = withChildren(emptyTree, "", [folder("src"), file("go.mod")]);
    tree = withChildren(tree, "/ext/ro", [folder("/ext/ro/docs"), file("/ext/ro/README.md")]);
    tree = withChildren(tree, "/ext/ro/docs", [file("/ext/ro/docs/spec.md")]);
    tree = setExpanded(setExpanded(tree, "/ext/ro", true), "/ext/ro/docs", true);

    tree = withChildren(tree, "", [folder("src"), file("go.mod")]);
    expect(tree.children.has("/ext/ro")).toBe(true);
    expect(tree.children.has("/ext/ro/docs")).toBe(true);
    expect(shownFolders(tree, roots)).toEqual(["", "/ext/ro", "/ext/ro/docs"]);

    const pruned = pruneRemovedRoots(tree, [{ path: "C:/ext/win", readOnly: false }]);
    expect(pruned.children.has("/ext/ro")).toBe(false);
    expect(pruned.children.has("/ext/ro/docs")).toBe(false);
    expect(pruned.expanded.has("/ext/ro")).toBe(false);
    expect(pruned.children.has("")).toBe(true);
  });

  it("rejects root headers and cross-root moves in moveTarget", () => {
    expect(moveTarget("/ext/ro", "src", roots)).toBeNull();
    expect(moveTarget("go.mod", "/ext/ro", roots)).toBeNull();
    expect(moveTarget("/ext/ro/a.md", "C:/ext/win", roots)).toBeNull();
    expect(moveTarget("/ext/ro/a.md", "/ext/ro/docs", roots)).toBe("/ext/ro/docs/a.md");
  });

  it("resolves POSIX and Windows external paths in parseFileRef", () => {
    expect(parseFileRef("/ext/ro/docs/spec.md:14:2", "/ws/app", roots)).toEqual({
      path: "/ext/ro/docs/spec.md",
      line: 14,
      column: 2,
    });
    expect(parseFileRef("C:\\ext\\win\\src\\app.ts:9", "/ws/app", roots)).toEqual({
      path: "C:/ext/win/src/app.ts",
      line: 9,
    });
    expect(parseFileRef("/unmounted/secret.txt", "/ws/app", roots)).toBeNull();
  });

  it("builds multi-root breadcrumbs anchored at the external root header", () => {
    expect(tabBreadcrumbs("src/app.ts", roots)).toEqual([
      { label: "src", path: "src" },
      { label: "app.ts", path: "src/app.ts" },
    ]);
    expect(tabBreadcrumbs("/ext/ro/docs/spec.md", roots)).toEqual([
      { label: "ro", path: "/ext/ro", title: "/ext/ro" },
      { label: "docs", path: "/ext/ro/docs" },
      { label: "spec.md", path: "/ext/ro/docs/spec.md" },
    ]);
    expect(tabBreadcrumbs("C:\\ext\\win\\src\\app.ts", roots)).toEqual([
      { label: "win", path: "C:/ext/win", title: "C:/ext/win" },
      { label: "src", path: "C:/ext/win/src" },
      { label: "app.ts", path: "C:/ext/win/src/app.ts" },
    ]);
    expect(tabBreadcrumbs("/ext/ro", roots)).toEqual([{ label: "ro", path: "/ext/ro", title: "/ext/ro" }]);
    expect(tabBreadcrumbs("C:/unlisted/file.txt", roots)).toEqual([{ label: "C:/unlisted/file.txt", path: "C:/unlisted/file.txt", title: "C:/unlisted/file.txt" }]);
    expect(isAbsPath("\\\\server\\share\\doc.md")).toBe(true);
    expect(
      topLevelExternalRoots([
        { path: "/ext/ro", readOnly: true },
        { path: "/ext/ro/sub-rw", readOnly: false },
        { path: "C:/ext/win", readOnly: false },
      ]),
    ).toEqual([
      { path: "/ext/ro", readOnly: true },
      { path: "C:/ext/win", readOnly: false },
    ]);
  });
});
