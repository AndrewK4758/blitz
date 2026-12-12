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

// Implements: DESK-03, DSK-118, DSK-119, DSK-120

import { Window } from "happy-dom";
import { act, useState } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { addWebEvent, type AddWebDetail } from "./events";
import { RevisionDiff } from "./gen/blitz/v1/file_pb";

const stubs = vi.hoisted(() => ({
  getDiff: vi.fn(async (req: { workspace: string; git?: boolean; scope?: string; baseRef?: string }) => {
    if (req.scope === "branch") {
      return {
        diff: "--- a/branch.go\n+++ b/branch.go\n@@ -10,2 +10,3 @@\n keep\n-oldBranchLine\n+newBranchLine\n+extraBranchLine\n",
        baseRef: req.baseRef || "main",
      };
    }
    return {
      diff: "--- a/cart.go\n+++ b/cart.go\n@@ -1,3 +1,3 @@\n package cart\n-oldTotal()\n+newTotal()\n",
      baseRef: "",
    };
  }),
  getGitStatus: vi.fn(async () => ({
    git: true,
    repo: true,
    branch: "feat/review",
    changed: 1,
    remote: false,
    upstream: "",
    ahead: 0,
    behind: 0,
    operation: 0,
    conflicts: [] as string[],
    merging: "",
  })),
  listBranches: vi.fn(async () => ({
    branches: [
      { name: "feat/review", current: true, remote: false, upstream: "", subject: "wip" },
      { name: "main", current: false, remote: false, upstream: "", subject: "release" },
      { name: "develop", current: false, remote: false, upstream: "", subject: "dev" },
    ],
  })),
  getFileHistory: vi.fn(async (_req: { workspace: string; path: string; limit: number }) => ({
    revisions: [
      { commit: "1111111aaaaaaa", short: "1111111", author: "Ada", email: "ada@x", subject: "Commit one", added: 3, removed: 1, files: 1, parents: [], path: "" },
      { commit: "2222222bbbbbbb", short: "2222222", author: "Sam", email: "sam@x", subject: "Commit two", added: 1, removed: 0, files: 1, parents: [], path: "" },
    ],
    more: false,
  })),
  getFileRevisionDiff: vi.fn(async (req: { commit: string }) => ({
    diff:
      req.commit === "2222222bbbbbbb"
        ? "--- a/second.go\n+++ b/second.go\n@@ -5,1 +5,2 @@\n base\n+secondCommitChange\n"
        : "--- a/first.go\n+++ b/first.go\n@@ -1,1 +1,2 @@\n base\n+firstCommitChange\n",
    truncated: false,
  })),
}));

vi.mock("./api", () => ({
  workspaces: {
    getDiff: (req: { workspace: string; git?: boolean; scope?: string; baseRef?: string }) => stubs.getDiff(req),
    getGitStatus: () => stubs.getGitStatus(),
    listBranches: () => stubs.listBranches(),
    listCheckpoints: async () => ({ checkpoints: [] }),
    getPullRequest: async () => ({ branch: "feat/review", baseBranch: "main", commitsAhead: 0, available: true, problem: "" }),
    undo: async () => ({ label: "", restored: [] }),
    initGitRepo: async () => ({ status: { repo: true, branch: "main" } }),
  },
  sessions: {
    getActiveSession: async () => ({ session: { id: "s1", messages: [] } }),
  },
  files: {
    getFileHistory: (req: { workspace: string; path: string; limit: number }) => stubs.getFileHistory(req),
    getFileRevisionDiff: (req: { workspace: string; path: string; commit: string; against: RevisionDiff }) => stubs.getFileRevisionDiff(req),
  },
}));

vi.mock("./state", async (orig) => {
  const { defaultPrefs } = await import("./prefs");
  const app = { prefs: { ...defaultPrefs, advanced: false }, theme: "light", update: () => {} };
  return { ...(await orig<typeof import("./state")>()), useApp: () => app, useAdvanced: () => false };
});

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let Changes: typeof import("./Changes").Changes;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let createRoot: typeof import("react-dom/client").createRoot;
let t: typeof import("./i18n").t;
type ChangesSource = import("./Changes").ChangesSource;

const domGlobalNames = [
  "window",
  "document",
  "navigator",
  "Node",
  "Element",
  "HTMLElement",
  "HTMLButtonElement",
  "HTMLInputElement",
  "HTMLTextAreaElement",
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
] as const;

function stubDomGlobals(target: Window) {
  const w = target as unknown as Record<string, unknown>;
  domGlobalNames
    .filter((name) => w[name] !== undefined)
    .forEach((name) => {
      const v = w[name];
      vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(target) : v);
    });
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
}

beforeAll(async () => {
  stubDomGlobals(win);
  ({ Changes } = await import("./Changes"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ createRoot } = await import("react-dom/client"));
  ({ t } = await import("./i18n"));
}, 60_000);

afterAll(() => {
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;

afterEach(async () => {
  await act(async () => {
    root?.unmount();
    await new Promise<void>((r) => setTimeout(r, 10));
  });
  host?.remove();
  root = host = undefined;
  stubs.getDiff.mockClear();
  stubs.getFileHistory.mockClear();
  stubs.getFileRevisionDiff.mockClear();
});

function setFieldValue(el: HTMLInputElement | HTMLTextAreaElement, val: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, val);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

function Harness({ initial = "session" as ChangesSource }: { initial?: ChangesSource }) {
  const [source, setSource] = useState<ChangesSource>(initial);
  return (
    <SnackbarProvider>
      <Changes dir="/repo" source={source} onSource={setSource} />
    </SnackbarProvider>
  );
}

describe("Changes review ergonomics (DESK-03, DSK-118, DSK-119, DSK-120)", () => {
  it("shows 4-scope switcher in standard mode, supports branch base selector and commits scope (DSK-118)", async () => {
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness initial="session" />));

    // All four scopes visible even when advanced === false.
    await vi.waitFor(() => expect(host!.textContent).toContain("newTotal()"));
    const scopeGroup = host.querySelector(`[aria-label="${t("desktop.changes.shown")}"]`)!;
    const scopeBtns = [...scopeGroup.querySelectorAll<HTMLButtonElement>("button")];
    expect(scopeBtns.map((b) => b.textContent?.trim())).toEqual([
      t("desktop.changes.session"),
      t("desktop.changes.uncommitted"),
      t("desktop.changes.branch"),
      t("desktop.changes.commits"),
    ]);

    // Switch to branch scope: shows auto-detected base pill and branch diff.
    act(() => scopeBtns[2].click());
    await vi.waitFor(() => expect(host!.textContent).toContain("newBranchLine"));
    expect(stubs.getDiff).toHaveBeenCalledWith({ workspace: "/repo", scope: "branch", baseRef: "" });

    const baseBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.changes.base_ref", { ref: "main" })}"]`);
    expect(baseBtn).not.toBeNull();
    act(() => baseBtn!.click());
    await vi.waitFor(() => {
      const devOpt = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes("develop"));
      expect(devOpt).toBeDefined();
      devOpt!.click();
    });
    await vi.waitFor(() => expect(stubs.getDiff).toHaveBeenCalledWith({ workspace: "/repo", scope: "branch", baseRef: "develop" }));

    // Switch to commits scope: loads last 100 commits and renders selected commit diff.
    act(() => scopeBtns[3].click());
    await vi.waitFor(() => expect(host!.textContent).toContain("firstCommitChange"));
    expect(stubs.getFileHistory).toHaveBeenCalledWith({ workspace: "/repo", path: "", limit: 100 });
    expect(stubs.getFileRevisionDiff).toHaveBeenCalledWith({
      workspace: "/repo",
      path: "",
      commit: "1111111aaaaaaa",
      against: RevisionDiff.PARENT,
    });

    // Click second commit in the sidebar.
    const commitOptions = [...host.querySelectorAll<HTMLButtonElement>(".commit-item")];
    expect(commitOptions).toHaveLength(2);
    act(() => commitOptions[1].click());
    await vi.waitFor(() => expect(host!.textContent).toContain("secondCommitChange"));
  });

  it("opens in-diff FindBar with Mod+F, filters/highlights matching lines, and closes on Escape (DSK-119)", async () => {
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness initial="branch" />));
    await vi.waitFor(() => expect(host!.textContent).toContain("newBranchLine"));

    // Press Mod+F to open FindBar.
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }));
    });
    const input = host.querySelector<HTMLInputElement>('.diff-find-bar input');
    expect(input).not.toBeNull();

    // Filter and highlight lines matching "extraBranch".
    act(() => setFieldValue(input!, "extraBranch"));
    const marks = [...host.querySelectorAll<HTMLElement>("mark.diff-match")];
    expect(marks).toHaveLength(1);
    expect(marks[0].textContent).toBe("extraBranch");
    expect(marks[0].classList.contains("current")).toBe(true);
    // Non-matching code lines are filtered out.
    expect(host.textContent).not.toContain("oldBranchLine");

    // Escape closes the bar and restores full diff.
    act(() => {
      input!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(host.querySelector(".diff-find-bar")).toBeNull();
    expect(host.textContent).toContain("oldBranchLine");
  });

  it("attaches structured review_comment chip from DiffView drag selection and gutter icon (DSK-120)", async () => {
    const dispatched: AddWebDetail[] = [];
    const listener = (e: Event) => dispatched.push((e as CustomEvent<AddWebDetail>).detail);
    window.addEventListener(addWebEvent, listener);
    try {
      host = document.body.appendChild(document.createElement("div"));
      root = createRoot(host);
      act(() => root!.render(<Harness initial="branch" />));
      await vi.waitFor(() => expect(host!.textContent).toContain("extraBranchLine"));

      // Drag-select across lines 11 and 12 in branch.go (indices 3 and 4).
      const rows = [...host.querySelectorAll<HTMLElement>(".diff-lines .dl")];
      // rows[0]=hunk, rows[1]=ctx(10), rows[2]=del(11), rows[3]=add(11), rows[4]=add(12)
      const ln3 = rows[3].querySelector<HTMLElement>(".dl-ln")!;
      act(() => {
        ln3.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
      });
      act(() => {
        rows[4].dispatchEvent(new MouseEvent("mouseover", { bubbles: true }));
      });
      act(() => {
        window.dispatchEvent(new MouseEvent("mouseup", { bubbles: true }));
      });

      const noteInput = host.querySelector<HTMLTextAreaElement>(".diff-comment-input");
      expect(noteInput).not.toBeNull();
      act(() => setFieldValue(noteInput!, "Validate edge case here."));
      const submitBtn = [...host.querySelectorAll<HTMLButtonElement>(".diff-comment-actions button")].find((b) =>
        b.textContent?.includes(t("desktop.review.submit")),
      );
      expect(submitBtn).toBeDefined();
      act(() => submitBtn!.click());

      expect(dispatched).toHaveLength(1);
      expect(dispatched[0].dir).toBe("/repo");
      expect(dispatched[0].block?.kind).toBe("review_comment");
      expect(dispatched[0].block?.url).toBe("branch.go:11-12");
      expect(dispatched[0].block?.title).toBe("branch.go (L11–12)");
      expect(dispatched[0].block?.text).toBe("+newBranchLine\n+extraBranchLine\n\nComment: Validate edge case here.");
    } finally {
      window.removeEventListener(addWebEvent, listener);
    }
  });
});
