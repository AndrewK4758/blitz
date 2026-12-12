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

import { describe, expect, it } from "vitest";
import { cancelElementPickerScript, elementPickerScript, maxElementHTML, maxElementText, parsePickedElement } from "./previews";

// Fake minimal DOM environment for running isolated-world picker scripts in Node.
function makeFakeDom() {
  const listeners = new Map<string, Set<(e: Record<string, unknown>) => void>>();
  const win: Record<string, unknown> = {};

  interface FakeNode {
    nodeType: number;
    tagName: string;
    id: string;
    className: string;
    outerHTML: string;
    innerText: string;
    parentElement: FakeNode | null;
    parentNode: FakeNode | null;
    children: FakeNode[];
    style: Record<string, string>;
    textContent: string;
    attrs: Record<string, string>;
    setAttribute(k: string, v: string): void;
    appendChild(c: FakeNode): void;
    removeChild(c: FakeNode): void;
    getBoundingClientRect(): { x: number; y: number; left: number; top: number; right: number; bottom: number; width: number; height: number };
  }

  const makeEl = (tag: string, props: Partial<FakeNode> = {}): FakeNode => {
    const el: FakeNode = {
      nodeType: 1,
      tagName: tag.toUpperCase(),
      id: "",
      className: "",
      outerHTML: `<${tag}></${tag}>`,
      innerText: "",
      parentElement: null,
      parentNode: null,
      children: [],
      style: {},
      textContent: "",
      attrs: {},
      setAttribute(k: string, v: string) {
        this.attrs[k] = v;
      },
      appendChild(c: FakeNode) {
        c.parentElement = this;
        c.parentNode = this;
        this.children.push(c);
      },
      removeChild(c: FakeNode) {
        this.children = this.children.filter((x) => x !== c);
        c.parentElement = null;
        c.parentNode = null;
      },
      getBoundingClientRect: () => ({ x: 12, y: 34, left: 12, top: 34, right: 132, bottom: 74, width: 120, height: 40 }),
      ...props,
    };
    return el;
  };

  const root = makeEl("html");
  const body = makeEl("body");
  root.appendChild(body);
  const btn = makeEl("button", {
    id: "pay-now",
    className: "primary cta",
    outerHTML: '<button id="pay-now" class="primary cta">Pay now</button>',
    innerText: "Pay now",
  });
  body.appendChild(btn);

  let pointTarget: FakeNode = btn;
  const document = {
    title: "Checkout",
    documentElement: root,
    body,
    createElement: (tag: string) => makeEl(tag),
    querySelectorAll: (sel: string) => (sel === "#pay-now" ? [btn] : []),
    elementFromPoint: () => pointTarget,
    addEventListener(type: string, fn: (e: Record<string, unknown>) => void) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type)!.add(fn);
    },
    removeEventListener(type: string, fn: (e: Record<string, unknown>) => void) {
      listeners.get(type)?.delete(fn);
    },
  };

  const dispatch = (type: string, event: Record<string, unknown>) => {
    const e = { preventDefault: () => {}, stopImmediatePropagation: () => {}, ...event };
    for (const fn of [...(listeners.get(type) ?? [])]) fn(e);
  };

  return {
    window: win,
    document,
    location: { href: "http://localhost:3000/checkout" },
    btn,
    root,
    setPointTarget: (t: FakeNode) => {
      pointTarget = t;
    },
    dispatch,
    listenerCount: (type: string) => listeners.get(type)?.size ?? 0,
  };
}

// Implements: DESK-11, DSK-125
describe("parsePickedElement", () => {
  it.each([
    { name: "null returns null", input: null, want: null },
    { name: "empty object returns null", input: {}, want: null },
    {
      name: "valid element payload is normalized",
      input: {
        selector: "button#pay-now",
        outerHTML: "<button id='pay-now'>Pay</button>",
        text: "  Pay  ",
        boundingBox: { x: 10.4, y: 20.6, width: 120.2, height: -5 },
        url: "http://localhost:3000/checkout",
        title: "Checkout",
      },
      want: {
        selector: "button#pay-now",
        outerHTML: "<button id='pay-now'>Pay</button>",
        text: "Pay",
        boundingBox: { x: 10, y: 21, width: 120, height: 0 },
        url: "http://localhost:3000/checkout",
        title: "Checkout",
      },
    },
  ])("$name", ({ input, want }) => {
    expect(parsePickedElement(input)).toEqual(want);
  });

  it("clamps oversized HTML and text", () => {
    const parsed = parsePickedElement({
      selector: "div.huge",
      outerHTML: "x".repeat(maxElementHTML + 100),
      text: "t".repeat(maxElementText + 100),
      boundingBox: { x: Number.NaN, y: Number.POSITIVE_INFINITY, width: 50, height: 20 },
      url: "http://localhost:3000/",
      title: "Page",
    });
    expect(parsed?.outerHTML.length).toBe(maxElementHTML);
    expect(parsed?.text.length).toBe(maxElementText);
    expect(parsed?.boundingBox).toEqual({ x: 0, y: 0, width: 50, height: 20 });
  });
});

// Implements: DESK-11, DSK-125
describe("elementPickerScript", () => {
  it("highlights on mousemove and resolves picked element details on click", async () => {
    const dom = makeFakeDom();
    const run = new Function("window", "document", "location", `return ${elementPickerScript};`);
    const promise = run(dom.window, dom.document, dom.location) as Promise<unknown>;

    expect(dom.root.children.some((c) => c.attrs["data-blitz-picker"] === "1")).toBe(true);
    dom.dispatch("mousemove", { clientX: 20, clientY: 40, target: dom.btn });
    dom.dispatch("click", { clientX: 20, clientY: 40, target: dom.btn });

    const picked = parsePickedElement(await promise);
    expect(picked).toEqual({
      selector: "button#pay-now",
      outerHTML: '<button id="pay-now" class="primary cta">Pay now</button>',
      text: "Pay now",
      boundingBox: { x: 12, y: 34, width: 120, height: 40 },
      url: "http://localhost:3000/checkout",
      title: "Checkout",
    });
    expect(dom.root.children.some((c) => c.attrs["data-blitz-picker"] === "1")).toBe(false);
    expect(dom.listenerCount("click")).toBe(0);
    expect(dom.listenerCount("mousemove")).toBe(0);
    expect(dom.listenerCount("keydown")).toBe(0);
  });

  it("cancels and cleans up on Escape key", async () => {
    const dom = makeFakeDom();
    const run = new Function("window", "document", "location", `return ${elementPickerScript};`);
    const promise = run(dom.window, dom.document, dom.location) as Promise<unknown>;
    dom.dispatch("keydown", { key: "Escape" });
    expect(await promise).toBeNull();
    expect(dom.listenerCount("keydown")).toBe(0);
  });

  it("cancels cleanly via cancelElementPickerScript", async () => {
    const dom = makeFakeDom();
    const start = new Function("window", "document", "location", `return ${elementPickerScript};`);
    const cancel = new Function("window", `return ${cancelElementPickerScript};`);
    const promise = start(dom.window, dom.document, dom.location) as Promise<unknown>;
    expect(cancel(dom.window)).toBe(true);
    expect(await promise).toBeNull();
    expect(cancel(dom.window)).toBe(false);
  });
});
