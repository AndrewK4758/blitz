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

import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act, createElement } from "react";
import { setTransport } from "../api";
import { FileService } from "../gen/blitz/v1/file_pb";
import { FileLinksProvider, listEvery, listingDelay, useFileRef } from "./links";

describe("listing a workspace's files for links", () => {
  it.each([
    { name: "the first time: at once", last: { dir: "", at: 0 }, dir: "/w", now: 5_000, want: 0 },
    { name: "another workspace: at once", last: { dir: "/v", at: 4_000 }, dir: "/w", now: 5_000, want: 0 },
    { name: "soon after the last: waits, not dropped", last: { dir: "/w", at: 4_000 }, dir: "/w", now: 5_000, want: listEvery - 1_000 },
    { name: "long after the last: at once", last: { dir: "/w", at: 4_000 }, dir: "/w", now: 4_000 + listEvery, want: 0 },
  ])("$name", ({ last, dir, now, want }) => expect(listingDelay(last, dir, now)).toBe(want));
});

describe("FileLinksProvider external roots", () => {
  let win: Window;
  let createRoot: typeof import("react-dom/client").createRoot;

  beforeAll(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    win = new Window();
    const g = globalThis as { window?: unknown; document?: unknown };
    g.window ??= win;
    g.document ??= win.document;
    ({ createRoot } = await import("react-dom/client"));
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("linkifies POSIX and Windows external paths returned by FindFiles", async () => {
    const knownPaths = ["src/main.ts", "/ext/ro/docs/spec.md", "C:/ext/win/app.go"];
    setTransport(
      createRouterTransport(({ service }) => {
        service(FileService, {
          findFiles: () => ({ paths: knownPaths, truncated: false }),
        });
      }),
    );
    const seen: Record<string, string | null> = {};
    const Probe = ({ text }: { text: string }) => {
      const ref = useFileRef(text);
      seen[text] = ref ? `${ref.path}:${ref.line ?? ""}` : null;
      return null;
    };
    const host = (globalThis as unknown as { document: Document }).document.createElement("div");
    const root = createRoot(host);
    const externalRoots = [
      { path: "/ext/ro", readOnly: true },
      { path: "C:\\ext\\win", readOnly: false },
    ];
    act(() =>
      root.render(
        createElement(
          FileLinksProvider,
          { dir: "/ws/app", refresh: 0, externalRoots, children: null },
          createElement(Probe, { text: "/ext/ro/docs/spec.md:12" }),
          createElement(Probe, { text: "C:\\ext\\win\\app.go:4" }),
          createElement(Probe, { text: "/other/unmounted/secret.txt" }),
        ),
      ),
    );
    try {
      await vi.waitFor(() => expect(seen["/ext/ro/docs/spec.md:12"]).toBe("/ext/ro/docs/spec.md:12"));
      expect(seen["C:\\ext\\win\\app.go:4"]).toBe("C:/ext/win/app.go:4");
      expect(seen["/other/unmounted/secret.txt"]).toBeNull();
    } finally {
      act(() => root.unmount());
    }
  });
});
