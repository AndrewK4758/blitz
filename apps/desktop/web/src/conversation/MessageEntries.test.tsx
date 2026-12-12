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

// Implements: DESK-08, DSK-116, DSK-117
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { addWebEvent, type AddWebDetail } from "../events";

let advancedMode = false;
vi.mock("../state", () => ({
  useAdvanced: () => advancedMode,
}));

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let EntryView: typeof import("./MessageEntries").EntryView;
let selectedTextIn: typeof import("./MessageEntries").selectedTextIn;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let createRoot: typeof import("react-dom/client").createRoot;
let t: typeof import("../i18n").t;

beforeAll(async () => {
  const w = win as unknown as Record<string, unknown>;
  for (const name of [
    "window",
    "document",
    "navigator",
    "Node",
    "Element",
    "HTMLElement",
    "HTMLButtonElement",
    "Text",
    "DocumentFragment",
    "MutationObserver",
    "ResizeObserver",
    "Event",
    "MouseEvent",
    "KeyboardEvent",
    "FocusEvent",
    "CustomEvent",
    "getComputedStyle",
  ]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ EntryView, selectedTextIn } = await import("./MessageEntries"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ t } = await import("../i18n"));
  ({ createRoot } = await import("react-dom/client"));
}, 60_000);

afterAll(() => {
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;

afterEach(async () => {
  advancedMode = false;
  await act(async () => {
    root?.unmount();
    await new Promise<void>((r) => setTimeout(r, 10));
  });
  host?.remove();
  root = host = undefined;
});

function menuItems(): HTMLButtonElement[] {
  return [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
}

describe("MessageEntries cite & inline rewind picker (DESK-08, DSK-116, DSK-117)", () => {
  it("shows the Cite button on text selection in ModelAnswer and dispatches addWeb with kind=citation (DSK-116)", () => {
    const received: AddWebDetail[] = [];
    const listener = (e: Event) => received.push((e as CustomEvent<AddWebDetail>).detail);
    window.addEventListener(addWebEvent, listener);

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    const sampleTitle = "Parser design";
    act(() =>
      root!.render(
        <SnackbarProvider>
          <EntryView
            entry={{ kind: "model", author: "blitz", text: "Split the parser into a pure lexer and AST builder.", open: false }}
            dir="/repo"
            turnTitle={sampleTitle}
            running={false}
            onRewind={() => {}}
            onEdit={() => {}}
          />
        </SnackbarProvider>,
      ),
    );

    // No Cite button before selecting text.
    expect(host.querySelector(".cite-btn")).toBeNull();

    // Select text inside ModelAnswer's body.
    const body = host.querySelector<HTMLDivElement>(".turn-model > div")!;
    const textNode = body.querySelector("p")!.firstChild!;
    const mockSelection = {
      isCollapsed: false,
      rangeCount: 1,
      anchorNode: textNode,
      focusNode: textNode,
      toString: () => "pure lexer and AST builder",
      getRangeAt: () => ({ startContainer: textNode, endContainer: textNode }),
      removeAllRanges: vi.fn(),
    } as unknown as Selection;
    const selSpy = vi.spyOn(window, "getSelection").mockReturnValue(mockSelection);

    expect(selectedTextIn(body, mockSelection)).toBe("pure lexer and AST builder");
    act(() => {
      document.dispatchEvent(new Event("selectionchange"));
    });

    const citeBtn = host.querySelector<HTMLButtonElement>(".cite-btn");
    expect(citeBtn).not.toBeNull();
    expect(citeBtn!.textContent).toContain(t("desktop.cite.action"));

    act(() => citeBtn!.click());
    expect(received).toHaveLength(1);
    expect(received[0]).toEqual({
      dir: "/repo",
      block: {
        kind: "citation",
        url: "",
        title: sampleTitle,
        html: "",
        text: "pure lexer and AST builder",
      },
    });
    expect(mockSelection.removeAllRanges).toHaveBeenCalledTimes(1);

    selSpy.mockRestore();
    window.removeEventListener(addWebEvent, listener);
  });

  it("ignores selections outside the ModelAnswer body", () => {
    const inside = document.createElement("div");
    const outside = document.createElement("div");
    const outText = outside.appendChild(document.createTextNode("external"));
    const sel = {
      isCollapsed: false,
      rangeCount: 1,
      anchorNode: outText,
      focusNode: outText,
      toString: () => "external",
      getRangeAt: () => ({ startContainer: outText, endContainer: outText }),
    } as unknown as Selection;
    expect(selectedTextIn(inside, sel)).toBe("");
  });

  it("shows the inline rewind mode picker (both, conversation, code) in standard mode and gates summarize modes on advanced (DSK-117)", () => {
    const onRewind = vi.fn();
    advancedMode = false;

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() =>
      root!.render(
        <SnackbarProvider>
          <EntryView
            entry={{ kind: "user", text: "Implement auth", index: 2 }}
            running={false}
            onRewind={onRewind}
            onEdit={() => {}}
          />
        </SnackbarProvider>,
      ),
    );

    // Rewind menu trigger is visible even with advancedMode === false!
    const rewindTrigger = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.prompt.rewind")}"]`);
    expect(rewindTrigger).not.toBeNull();
    act(() => rewindTrigger!.click());

    const labels = menuItems().map((b) => b.textContent ?? "");
    expect(labels.some((s) => s.includes(t("desktop.rewind.both")))).toBe(true);
    expect(labels.some((s) => s.includes(t("desktop.rewind.conversation")))).toBe(true);
    expect(labels.some((s) => s.includes(t("desktop.rewind.code")))).toBe(true);
    expect(labels.some((s) => s.includes(t("desktop.rewind.from")))).toBe(false);
    expect(labels.some((s) => s.includes(t("desktop.rewind.upto")))).toBe(false);

    // Clicking "Edit & keep files" triggers onRewind(2, "conversation").
    const convBtn = menuItems().find((b) => b.textContent?.includes(t("desktop.rewind.conversation")))!;
    act(() => convBtn.click());
    expect(onRewind).toHaveBeenCalledWith(2, "conversation");

    // Re-render with advancedMode === true: summarize_from and summarize_up_to appear.
    advancedMode = true;
    act(() =>
      root!.render(
        <SnackbarProvider>
          <EntryView
            entry={{ kind: "user", text: "Implement auth", index: 2 }}
            running={false}
            onRewind={onRewind}
            onEdit={() => {}}
          />
        </SnackbarProvider>,
      ),
    );
    act(() => host!.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.prompt.rewind")}"]`)!.click());
    const advLabels = menuItems().map((b) => b.textContent ?? "");
    expect(advLabels.some((s) => s.includes(t("desktop.rewind.from")))).toBe(true);
    expect(advLabels.some((s) => s.includes(t("desktop.rewind.upto")))).toBe(true);
  });
});
