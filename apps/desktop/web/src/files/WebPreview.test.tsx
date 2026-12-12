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

import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { normalizeBox } from "./annotations";
import { defaultCookieDomain } from "./ImportCookiesDialog";
import type { EditorModel, Tab } from "./useEditor";
import { openedPreviews } from "./webTabs";

const samplePageName = "Shop";
const sampleSelector = "button#buy.cta";

const stubs = vi.hoisted(() => ({
  previewOpen: vi.fn(async (_id: string, url: string) => url),
  previewBounds: vi.fn(async () => {}),
  previewVisible: vi.fn(async (_id: string, _visible: boolean) => {}),
  previewCapture: vi.fn(async (_id: string) => new Uint8Array([137, 80, 78, 71])),
  previewPickElement: vi.fn(async (_id: string) => ({
    selector: "button#buy.cta",
    outerHTML: '<button id="buy" class="cta">Buy</button>',
    text: "Buy",
    boundingBox: { x: 20, y: 40, width: 100, height: 36 },
    url: "http://localhost:3000/shop",
    title: "",
  })),
  previewCancelPick: vi.fn(async () => true),
}));

vi.mock("../desktop", async (orig) => ({
  ...(await orig<typeof import("../desktop")>()),
  previewOpen: (id: string, url: string) => stubs.previewOpen(id, url),
  previewBounds: () => stubs.previewBounds(),
  previewVisible: (id: string, visible: boolean) => stubs.previewVisible(id, visible),
  previewCapture: (id: string) => stubs.previewCapture(id),
  previewPickElement: (id: string) => stubs.previewPickElement(id),
  previewCancelPick: () => stubs.previewCancelPick(),
}));

import { attempt, WebPreview } from "./WebPreview";

const tab = (url: string, id = "w1"): Tab & { web: NonNullable<Tab["web"]> } => ({
  path: `web:${id}`,
  name: "localhost:3000",
  loading: false,
  version: "",
  size: 0,
  binary: false,
  tooLarge: false,
  agentRule: "",
  readOnly: false,
  dirty: false,
  web: { url, title: samplePageName, loading: false, back: false, forward: false },
});
const model = { dir: "/home/me/shop", setWeb: () => {} } as unknown as EditorModel;

describe("WebPreview", () => {
  it("asks for an address, with nothing to move or add yet", () => {
    const html = renderToStaticMarkup(<WebPreview tab={tab("")} model={model} />);
    expect(html).toContain('class="editor-head web-bar"');
    expect(html).toMatch(/<input class="web-address"[^>]*value=""/);
    expect(html).toContain('class="editor-note muted"');
    expect(html).toMatch(/<div class="web-view" hidden=""><\/div>/);
    // Back, forward, reload and open in the browser wait for a page.
    expect(html.match(/disabled=""/g)?.length).toBeGreaterThanOrEqual(4);
  });
  it("shows the page's address", () => {
    const html = renderToStaticMarkup(<WebPreview tab={tab("http://localhost:3000/")} model={model} />);
    expect(html).toMatch(/<input class="web-address"[^>]*value="http:\/\/localhost:3000\/"/);
  });
});

describe("the agent bar's buttons", () => {
  it.each([
    { name: "done", act: async () => {}, want: ["done"] },
    { name: "refused", act: () => Promise.reject(new Error("the view is gone")), want: ["fail the view is gone"] },
    {
      name: "thrown",
      act: () => {
        throw new Error("no window");
      },
      want: ["fail no window"],
    },
  ])("say what happened: $name", async ({ act: run, want }) => {
    const got: string[] = [];
    await attempt(run, () => got.push("done"), (m) => got.push(`fail ${m}`));
    expect(got).toEqual(want);
  });
});

// Implements: DESK-11, DSK-125
describe("browser picker, region annotations & cookie helpers (DESK-11, DSK-125)", () => {
  it("normalizes annotation rectangles in [0, 1] coordinates", () => {
    expect(normalizeBox(0.8, 0.7, 0.2, 0.1, "#e53935")).toEqual({
      kind: "box",
      x: 0.2,
      y: 0.1,
      width: 0.6000000000000001,
      height: 0.6,
      color: "#e53935",
    });
  });

  it.each([
    ["https://app.example.com:8443/dashboard", "app.example.com"],
    ["http://localhost:3000/", "localhost"],
    ["not-a-url", ""],
  ])("defaultCookieDomain(%s) -> %s", (url, want) => {
    expect(defaultCookieDomain(url)).toBe(want);
  });
});

// Implements: DESK-11, DSK-125
describe("WebPreview DOM picker and region annotation interactions (DESK-11, DSK-125)", () => {
  const win = new Window({ url: "http://localhost/" });
  win.document.write("<!doctype html><html><head></head><body></body></html>");
  let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
  let createRoot: typeof import("react-dom/client").createRoot;
  let t: typeof import("../i18n").t;
  let addWebEvent: typeof import("../events").addWebEvent;
  let composeEvent: typeof import("../events").composeEvent;
  let root: Root | undefined;
  let host: HTMLDivElement | undefined;

  beforeAll(async () => {
    const w = win as unknown as Record<string, unknown>;
    for (const name of ["window", "document", "navigator", "Node", "Element", "HTMLElement", "HTMLButtonElement", "HTMLInputElement", "HTMLCanvasElement", "Image", "Text", "DocumentFragment", "MutationObserver", "ResizeObserver", "Event", "KeyboardEvent", "MouseEvent", "PointerEvent", "CustomEvent", "FocusEvent", "getComputedStyle", "Blob", "File"]) {
      const v = w[name];
      if (v !== undefined) vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
    }
    vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:preview-shot");
    vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
    vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
    vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    ({ SnackbarProvider } = await import("@blitz/webui"));
    ({ createRoot } = await import("react-dom/client"));
    ({ t } = await import("../i18n"));
    ({ addWebEvent, composeEvent } = await import("../events"));
  }, 60_000);

  afterEach(() => {
    act(() => root?.unmount());
    host?.remove();
    root = host = undefined;
    openedPreviews.clear();
    vi.clearAllMocks();
  });

  afterAll(async () => {
    await new Promise((r) => setTimeout(r, 30));
    vi.unstubAllGlobals();
    void win.happyDOM.close();
  });

  it("picks a DOM element and dispatches a web_element context chip", async () => {
    openedPreviews.add("w-pick");
    const added: import("../events").AddWebDetail[] = [];
    const onAdd = (e: Event) => added.push((e as CustomEvent<import("../events").AddWebDetail>).detail);
    window.addEventListener(addWebEvent, onAdd);
    try {
      host = document.body.appendChild(document.createElement("div"));
      root = createRoot(host);
      act(() =>
        root!.render(
          <SnackbarProvider>
            <WebPreview tab={tab("http://localhost:3000/shop", "w-pick")} model={model} />
          </SnackbarProvider>,
        ),
      );

      const pickBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.web.pick_element")}"]`);
      expect(pickBtn).not.toBeNull();
      expect(pickBtn!.disabled).toBe(false);

      await act(async () => {
        pickBtn!.click();
      });

      expect(stubs.previewPickElement).toHaveBeenCalledWith("w-pick");
      expect(added).toHaveLength(1);
      expect(added[0].block?.kind).toBe("web_element");
      expect(added[0].block?.title).toBe(sampleSelector);
      expect(added[0].block?.url).toBe("http://localhost:3000/shop");
      expect(added[0].block?.html).toBe('<button id="buy" class="cta">Buy</button>');
      expect(added[0].block?.text).toContain("Bounding box: x=20, y=40, width=100, height=36");
    } finally {
      window.removeEventListener(addWebEvent, onAdd);
    }
  });

  it("captures preview, hides native view, renders canvas annotator, attaches PNG + note, and restores view visibility", async () => {
    openedPreviews.add("w-ann");
    const added: import("../events").AddWebDetail[] = [];
    const composed: import("../events").ComposeDetail[] = [];
    const onAdd = (e: Event) => added.push((e as CustomEvent<import("../events").AddWebDetail>).detail);
    const onCompose = (e: Event) => composed.push((e as CustomEvent<import("../events").ComposeDetail>).detail);
    window.addEventListener(addWebEvent, onAdd);
    window.addEventListener(composeEvent, onCompose);
    try {
      host = document.body.appendChild(document.createElement("div"));
      root = createRoot(host);
      act(() =>
        root!.render(
          <SnackbarProvider>
            <WebPreview tab={tab("http://localhost:3000/shop", "w-ann")} model={model} />
          </SnackbarProvider>,
        ),
      );
      const webView = host.querySelector<HTMLDivElement>(".web-view");
      if (webView) {
        Object.defineProperty(webView, "offsetParent", { configurable: true, get: () => document.body });
        webView.getBoundingClientRect = () => ({ left: 0, top: 40, right: 800, bottom: 640, width: 800, height: 600, x: 0, y: 40, toJSON: () => ({}) });
      }

      const annotateBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.web.annotate_region")}"]`);
      expect(annotateBtn).not.toBeNull();

      await act(async () => {
        annotateBtn!.click();
      });

      expect(stubs.previewCapture).toHaveBeenCalledWith("w-ann");
      expect(stubs.previewVisible).toHaveBeenCalledWith("w-ann", false);
      expect(host.querySelector("canvas.web-annotator-canvas")).not.toBeNull();

      const noteInput = host.querySelector<HTMLInputElement>(`input[placeholder="${t("desktop.web.annotate.note_placeholder")}"]`);
      expect(noteInput).not.toBeNull();
      act(() => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(noteInput!, "Align this CTA button.");
        noteInput!.dispatchEvent(new Event("input", { bubbles: true }));
      });

      const attachBtn = [...host.querySelectorAll<HTMLButtonElement>(".web-annotator-foot button")].find((b) =>
        b.textContent?.includes(t("desktop.web.annotate.attach")),
      );
      expect(attachBtn).toBeDefined();
      await act(async () => {
        attachBtn!.click();
      });

      expect(added).toHaveLength(1);
      expect(added[0].image?.name).toBe("Shop-annotated.png");
      expect(added[0].image?.data).toEqual(new Uint8Array([137, 80, 78, 71]));
      expect(composed).toHaveLength(1);
      expect(composed[0]).toMatchObject({ dir: "/home/me/shop", text: "Align this CTA button.", append: true });
      expect(stubs.previewVisible).toHaveBeenLastCalledWith("w-ann", true);
      expect(host.querySelector("canvas.web-annotator-canvas")).toBeNull();
    } finally {
      window.removeEventListener(addWebEvent, onAdd);
      window.removeEventListener(composeEvent, onCompose);
    }
  });
});
