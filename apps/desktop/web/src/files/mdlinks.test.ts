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
import { describe, expect, it } from "vitest";
import { resolveLink, slug, slugger, type LinkTarget } from "./mdlinks";

describe("resolveLink", () => {
  it.each<[string, string, string | null, LinkTarget]>([
    ["web", "https://example.com/a", "docs/a.md", { kind: "url", href: "https://example.com/a" }],
    ["mail", "mailto:me@example.com", "docs/a.md", { kind: "url", href: "mailto:me@example.com" }],
    ["protocol-relative", "//example.com", "docs/a.md", { kind: "url", href: "//example.com" }],
    ["anchor", "#getting-started", "docs/a.md", { kind: "anchor", id: "getting-started" }],
    ["sibling", "b.md", "docs/a.md", { kind: "path", path: "docs/b.md", folder: false }],
    ["dot sibling", "./b.md", "docs/a.md", { kind: "path", path: "docs/b.md", folder: false }],
    ["parent with anchor", "../README.md#install", "docs/a.md", { kind: "path", path: "README.md", folder: false, anchor: "install" }],
    ["line", "../src/main.go#L10", "docs/a.md", { kind: "path", path: "src/main.go", folder: false, line: 10 }],
    ["line range", "main.go#L10-L20", "a.md", { kind: "path", path: "main.go", folder: false, line: 10 }],
    ["root-relative", "/pkg/x.go", "docs/deep/a.md", { kind: "path", path: "pkg/x.go", folder: false }],
    ["folder", "../pkg/", "docs/a.md", { kind: "path", path: "pkg", folder: true }],
    ["workspace root", "..", "docs/a.md", { kind: "path", path: "", folder: true }],
    ["escapes", "../../etc/passwd", "docs/a.md", { kind: "outside" }],
    ["escapes from root", "../x.md", "a.md", { kind: "outside" }],
    ["encoded", "my%20notes.md", "a.md", { kind: "path", path: "my notes.md", folder: false }],
    ["query dropped", "b.md?raw=1", "a.md", { kind: "path", path: "b.md", folder: false }],
    ["chat starts at the root", "docs/b.md", null, { kind: "path", path: "docs/b.md", folder: false }],
  ])("%s", (_name, href, doc, want) => {
    expect(resolveLink(href, doc)).toEqual(want);
  });

  const extPosix = path.posix.join("/ext", "ro");
  const extWin = path.posix.join("C:", "ext", "ro");
  const extRoots = [extPosix, extWin];
  const posixDoc = path.posix.join(extPosix, "docs", "a.md");
  const winDoc = path.posix.join(extWin, "docs", "a.md");
  it.each<[string, string, string | null, LinkTarget]>([
    ["posix ext relative", "../img/a.png", posixDoc, { kind: "path", path: path.posix.join(extPosix, "img", "a.png"), folder: false }],
    ["posix ext root-relative", "/img/a.png", posixDoc, { kind: "path", path: path.posix.join(extPosix, "img", "a.png"), folder: false }],
    ["posix ext escapes root", "../../escape.md", posixDoc, { kind: "outside" }],
    ["win ext relative", "../img/a.png", winDoc, { kind: "path", path: path.posix.join(extWin, "img", "a.png"), folder: false }],
    ["win ext root-relative", "/img/a.png", winDoc, { kind: "path", path: path.posix.join(extWin, "img", "a.png"), folder: false }],
    ["win drive target is not treated as URL scheme", path.posix.join(extWin, "docs", "b.md"), posixDoc, { kind: "path", path: path.posix.join(extWin, "docs", "b.md"), folder: false }],
    ["win drive unmounted is outside", path.posix.join("D:", "secret", "a.md"), winDoc, { kind: "outside" }],
    ["win ext escapes root", "../../escape.md", winDoc, { kind: "outside" }],
  ])("%s", (_name, href, doc, want) => {
    expect(resolveLink(href, doc, extRoots)).toEqual(want);
  });

  it("resolves primary workspace paths from external docs when workspaceDir is given while preserving root-relative links", () => {
    const wsPosix = path.posix.join("/ws", "app");
    const wsWin = path.posix.join("C:", "ws", "app");
    expect(resolveLink(path.posix.join(wsPosix, "images", "logo.png"), posixDoc, extRoots, wsPosix)).toEqual({
      kind: "path",
      path: "images/logo.png",
      folder: false,
    });
    expect(resolveLink(path.posix.join(wsWin, "docs", "note.md#intro"), posixDoc, extRoots, wsWin)).toEqual({
      kind: "path",
      path: "docs/note.md",
      folder: false,
      anchor: "intro",
    });
    expect(resolveLink(`${wsPosix}/../../secret.txt`, posixDoc, extRoots, wsPosix)).toEqual({
      kind: "outside",
    });
    expect(resolveLink("/img/a.png", posixDoc, extRoots, wsPosix)).toEqual({
      kind: "path",
      path: path.posix.join(extPosix, "img", "a.png"),
      folder: false,
    });
  });
});

describe("slug", () => {
  it.each([
    ["Getting Started", "getting-started"],
    ["What's new in v2.0?", "whats-new-in-v20"],
    ["  `code` & more ", "code--more"],
    ["Café déjà", "café-déjà"],
  ])("%s", (text, want) => {
    expect(slug(text)).toBe(want);
  });

  it("numbers repeats", () => {
    const s = slugger();
    expect([s("Usage"), s("Usage"), s("Other"), s("Usage")]).toEqual(["usage", "usage-1", "other", "usage-2"]);
  });
});
