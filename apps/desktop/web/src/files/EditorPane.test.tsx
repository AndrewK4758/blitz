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
import { EditorState } from "@codemirror/state";
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";

const stubs = vi.hoisted(() => ({
  openDocument: vi.fn(async (_path: string) => {}),
  uploads: 0,
  saves: [] as string[],
}));

vi.mock("../api", () => ({
  files: {
    readPreview: async () => ({ mime: "application/pdf", data: new Uint8Array([37, 80, 68, 70]) }),
    uploadFile: async () => {
      stubs.uploads++;
      return { path: "img.png" };
    },
    writeFile: async () => ({ version: "v2" }),
    statFiles: async () => ({ versions: {} }),
  },
}));
vi.mock("../desktop", async (orig) => ({
  ...(await orig<typeof import("../desktop")>()),
  canCall: (name: string) => name === "OpenDocument" || name === "PrintPDF",
  canPreview: () => false,
  openDocument: (p: string) => stubs.openDocument(p),
}));
vi.mock("./language", async (orig) => ({
  ...(await orig<typeof import("./language")>()),
  languageSession: () => ({ status: () => undefined, subscribe: () => () => {} }),
}));
vi.mock("../state", async (orig) => {
  const { defaultPrefs } = await import("../prefs");
  const app = { prefs: { ...defaultPrefs, advanced: false }, theme: "light", update: () => {} };
  return { ...(await orig<typeof import("../state")>()), useApp: () => app, useAdvanced: () => false };
});

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");
let EditorPane: typeof import("./EditorPane").EditorPane;
let Preview: typeof import("./Preview").Preview;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let createRoot: typeof import("react-dom/client").createRoot;
let t: typeof import("../i18n").t;
type EditorModel = import("./useEditor").EditorModel;
type Tab = import("./useEditor").Tab;

beforeAll(async () => {
  const w = win as unknown as Record<string, unknown>;
  for (const name of ["window", "document", "navigator", "Node", "Element", "HTMLElement", "HTMLButtonElement", "HTMLTextAreaElement", "Text", "DocumentFragment", "MutationObserver", "ResizeObserver", "Range", "Selection", "Event", "KeyboardEvent", "MouseEvent", "DragEvent", "ClipboardEvent", "CustomEvent", "FocusEvent", "getComputedStyle", "URL", "Blob", "File"]) {
    const v = w[name];
    if (v !== undefined) vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("getSelection", () => win.getSelection());
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ EditorPane } = await import("./EditorPane"));
  ({ Preview } = await import("./Preview"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ createRoot } = await import("react-dom/client"));
  ({ t } = await import("../i18n"));
}, 60_000);

afterAll(async () => {
  await new Promise((r) => setTimeout(r, 50));
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = undefined;
  stubs.openDocument.mockClear();
  stubs.uploads = 0;
  stubs.saves.length = 0;
});

function fakeModel(tabs: Tab[], active: string, states: Map<string, EditorState>): EditorModel {
  return {
    dir: path.posix.join("/ws", "app"),
    tabs,
    active,
    target: null,
    wrap: false,
    setWrap: () => {},
    state: (p) => states.get(p),
    keepState: (p, s) => void states.set(p, s),
    clearTarget: () => {},
    open: () => {},
    activate: () => {},
    close: () => {},
    closeMany: () => {},
    save: async (p) => {
      stubs.saves.push(p);
      return false;
    },
    reload: async () => {},
    check: async () => {},
    refreshMeta: async () => {},
    moved: () => {},
    openWeb: () => "web:1",
    openAgentWeb: () => {},
    setWeb: () => {},
    setText: () => {},
    dirtyCount: tabs.filter((x) => x.dirty).length,
  };
}

describe("EditorPane and Preview multi-root support", () => {
  it("renders read-only gating, dual chips for blocked-in-RO, anchored breadcrumbs, and hides external git revisions", () => {
    const extRO = path.posix.join("/ext", "ro");
    const specPath = path.posix.join(extRO, "docs", "spec.md");
    const envPath = path.posix.join(extRO, ".env");
    const extRoots = [{ path: extRO, readOnly: true }];
    const states = new Map<string, EditorState>([
      [specPath, EditorState.create({ doc: "# Spec\n", extensions: [EditorState.readOnly.of(true)] })],
      [envPath, EditorState.create({ doc: "KEY=val\n", extensions: [EditorState.readOnly.of(true)] })],
    ]);
    const roTab: Tab = {
      path: specPath,
      name: "spec.md",
      loading: false,
      version: "v1",
      size: 7,
      binary: false,
      tooLarge: false,
      agentRule: "read_only",
      readOnly: true,
      dirty: true,
      conflict: "v2",
    };
    const blockedTab: Tab = {
      path: envPath,
      name: ".env",
      loading: false,
      version: "v1",
      size: 8,
      binary: false,
      tooLarge: false,
      agentRule: "blocked",
      readOnly: true,
      dirty: false,
    };

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    const revealed: string[] = [];

    act(() =>
      root!.render(
        <SnackbarProvider>
          <EditorPane model={fakeModel([roTab, blockedTab], roTab.path, states)} externalRoots={extRoots} onReveal={(p) => revealed.push(p)} />
        </SnackbarProvider>,
      ),
    );

    const crumbs = [...host.querySelectorAll<HTMLButtonElement>(".crumbs button")];
    expect(crumbs.map((b) => b.textContent)).toEqual(["ro", "docs", "spec.md"]);
    act(() => crumbs[0].click());
    expect(revealed).toEqual([extRO]);

    const chips = [...host.querySelectorAll(".editor-head .chip")].map((c) => c.textContent?.trim());
    expect(chips).toContain(t("desktop.files.external_read_only"));
    expect(chips).not.toContain(t("desktop.files.rule.read_only"));

    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>(".editor-head button")].find((b) => b.textContent?.includes(t("desktop.files.save")));
    expect(saveBtn?.disabled).toBe(true);
    const exportBtn = host.querySelector<HTMLButtonElement>(`.editor-head button[aria-label="${t("desktop.files.export")}"]`);
    expect(exportBtn?.disabled).toBe(true);
    const barButtons = [...host.querySelectorAll<HTMLButtonElement>(".editor-bar button")].map((b) => b.textContent);
    expect(barButtons).not.toContain(t("desktop.files.overwrite"));
    expect(barButtons).toContain(t("desktop.files.reload"));

    // Context menu on external tab omits Git revisions.
    const tabEl = host.querySelector<HTMLElement>('.editor-tab[role="tab"]')!;
    act(() => tabEl.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 10, clientY: 10 })));
    expect(document.body.textContent).not.toContain(t("desktop.files.revisions.open"));

    // Read-only source Markdown editor refuses docDrop image drops without uploading.
    const editorHost = host.querySelector<HTMLElement>(".editor-host")!;
    const dropEvt = new Event("drop", { bubbles: true, cancelable: true }) as DragEvent;
    Object.defineProperty(dropEvt, "dataTransfer", {
      value: { types: ["Files"], files: [new File(["png"], "pic.png", { type: "image/png" })], getData: () => "" },
    });
    act(() => void editorHost.dispatchEvent(dropEvt));
    expect(stubs.uploads).toBe(0);

    // Blocked file in a read-only external root shows both badges.
    act(() =>
      root!.render(
        <SnackbarProvider>
          <EditorPane model={fakeModel([roTab, blockedTab], blockedTab.path, states)} externalRoots={extRoots} onReveal={(p) => revealed.push(p)} />
        </SnackbarProvider>,
      ),
    );
    const blockedChips = [...host.querySelectorAll(".editor-head .chip")].map((c) => c.textContent?.trim());
    expect(blockedChips).toContain(t("desktop.files.external_read_only"));
    expect(blockedChips).toContain(t("desktop.files.rule.blocked"));
  });

  it("opens external files in the system viewer using their canonical path directly", async () => {
    const extOgg = path.posix.join("/ext", "ro", "doc.ogg");
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() =>
      root!.render(
        <SnackbarProvider>
          <Preview dir={path.posix.join("/ws", "app")} path={extOgg} kind="audio" />
        </SnackbarProvider>,
      ),
    );
    await vi.waitFor(() => expect(host!.querySelector(".preview-audio button")).not.toBeNull());
    act(() => host!.querySelector<HTMLButtonElement>(".preview-audio button")!.click());
    expect(stubs.openDocument).toHaveBeenCalledWith(extOgg);
  });

  // Implements: DESK-03, DSK-120
  it("shows Comment in chat action for selected lines in EditorPane and dispatches review_comment chip", async () => {
    const { addWebEvent } = await import("../events");
    const dispatched: import("../events").AddWebDetail[] = [];
    const listener = (e: Event) => dispatched.push((e as CustomEvent<import("../events").AddWebDetail>).detail);
    window.addEventListener(addWebEvent, listener);
    try {
      const code = "line one\nline two\nline three\n";
      const states = new Map<string, EditorState>([
        ["src/app.ts", EditorState.create({ doc: code, selection: { anchor: 9, head: 28 } })],
      ]);
      const codeTab: Tab = {
        path: "src/app.ts",
        name: "app.ts",
        loading: false,
        version: "v1",
        size: code.length,
        binary: false,
        tooLarge: false,
        agentRule: "",
        readOnly: false,
        dirty: false,
      };
      host = document.body.appendChild(document.createElement("div"));
      root = createRoot(host);
      act(() =>
        root!.render(
          <SnackbarProvider>
            <EditorPane model={fakeModel([codeTab], codeTab.path, states)} onReveal={() => {}} />
          </SnackbarProvider>,
        ),
      );

      const commentBtn = [...host.querySelectorAll<HTMLButtonElement>(".editor-head button")].find((b) =>
        b.textContent?.includes(t("desktop.review.comment_in_chat")),
      );
      expect(commentBtn).toBeDefined();
      act(() => commentBtn!.click());

      const input = host.querySelector<HTMLTextAreaElement>(".editor-comment-box textarea");
      expect(input).not.toBeNull();
      act(() => {
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(input!, "Simplify this logic.");
        input!.dispatchEvent(new Event("input", { bubbles: true }));
      });
      const submitBtn = [...host.querySelectorAll<HTMLButtonElement>(".editor-comment-box button")].find((b) =>
        b.textContent?.includes(t("desktop.review.submit")),
      );
      expect(submitBtn).toBeDefined();
      act(() => submitBtn!.click());

      expect(dispatched).toHaveLength(1);
      expect(dispatched[0].dir).toBe(path.posix.join("/ws", "app"));
      expect(dispatched[0].block?.kind).toBe("review_comment");
      expect(dispatched[0].block?.url).toBe("src/app.ts:2-3");
      expect(dispatched[0].block?.title).toBe("src/app.ts (L2–3)");
      expect(dispatched[0].block?.text).toBe("line two\nline three\n\nComment: Simplify this logic.");
    } finally {
      window.removeEventListener(addWebEvent, listener);
    }
  });
});
