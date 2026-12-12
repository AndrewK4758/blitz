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

// Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-121, DSK-122, DSK-123
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act, useState } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { setTransport } from "./api";
import type { WebBlock } from "./attachments";
import { SessionInfoSchema } from "./gen/blitz/v1/session_pb";
import { WorkspaceService } from "./gen/blitz/v1/workspace_pb";

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let PullRequestControl: typeof import("./PullRequestControl").PullRequestControl;
let Composer: typeof import("./conversation/Composer").Composer;
let SessionBar: typeof import("./conversation/SessionChrome").SessionBar;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let createRoot: typeof import("react-dom/client").createRoot;
let t: typeof import("./i18n").t;

const domGlobalNames = [
  "window", "document", "navigator", "Node", "Element", "HTMLElement",
  "HTMLButtonElement", "HTMLInputElement", "HTMLSelectElement", "HTMLOptionElement",
  "HTMLTextAreaElement", "Text", "DocumentFragment", "MutationObserver",
  "ResizeObserver", "Event", "MouseEvent", "KeyboardEvent", "FocusEvent",
  "CustomEvent", "getComputedStyle",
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
  ({ PullRequestControl } = await import("./PullRequestControl"));
  ({ Composer } = await import("./conversation/Composer"));
  ({ SessionBar } = await import("./conversation/SessionChrome"));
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
});

function setFieldValue(el: HTMLInputElement | HTMLTextAreaElement, val: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, val);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

interface CreatePrCall {
  title: string;
  body: string;
  baseBranch: string;
  draft: boolean;
  draftOnly: boolean;
  sessionId: string;
}

function makeCreatedPrResponse(req: CreatePrCall) {
  return {
    title: req.title,
    body: req.body,
    baseBranch: req.baseBranch,
    pullRequest: {
      number: 88, title: req.title, body: req.body, url: "https://github.com/acme/shop/pull/88",
      state: "OPEN", draft: req.draft, headBranch: "feat/pr-ui", baseBranch: req.baseBranch,
    },
  };
}

function installCreatePrTransport(draftedTitle: string, createdTitle: string) {
  const createCalls: CreatePrCall[] = [];
  let created = false;
  const openPullRequest = {
    number: 88,
    title: createdTitle,
    body: "Adds PR creation and watch.",
    url: "https://github.com/acme/shop/pull/88",
    state: "OPEN",
    draft: true,
    headBranch: "feat/pr-ui",
    baseBranch: "main",
    mergeable: "MERGEABLE",
    checks: [{ name: "ci/test", status: "completed", conclusion: "success" }],
    comments: [],
  };
  const handlers = {
    getPullRequest: () => ({
      branch: "feat/pr-ui",
      baseBranch: "main",
      commitsAhead: 2,
      available: true,
      ...(created ? { pullRequest: openPullRequest } : {}),
    }),
    listBranches: () => ({
      branches: [
        { name: "main", current: false, remote: false },
        { name: "develop", current: false, remote: false },
      ],
    }),
    createPullRequest: (req: CreatePrCall) => {
      createCalls.push({
        title: req.title, body: req.body, baseBranch: req.baseBranch,
        draft: req.draft, draftOnly: req.draftOnly, sessionId: req.sessionId,
      });
      if (req.draftOnly) return { title: draftedTitle, body: "## Summary\n\n- Added feature", baseBranch: "main", problem: "" };
      created = true;
      return makeCreatedPrResponse(req);
    },
  };
  setTransport(createRouterTransport(({ service }) => service(WorkspaceService, handlers)));
  return createCalls;
}

function installWorktreePrTransport(prTitle: string) {
  const watchCalls: Array<{ sessionId: string; prNumber: number; watch: boolean }> = [];
  const handlers = {
    getPullRequest: () => ({
      branch: "blitz/wt-pr",
      baseBranch: "main",
      commitsAhead: 1,
      available: true,
      pullRequest: {
        number: 42,
        title: prTitle,
        url: "https://github.com/acme/shop/pull/42",
        state: "OPEN",
        headBranch: "blitz/wt-pr",
        baseBranch: "main",
        reviewDecision: "CHANGES_REQUESTED",
        mergeable: "CONFLICTING",
        checks: [{ name: "ci/test", status: "completed", conclusion: "failure", summary: "FAIL" }],
        comments: [{ id: "c1", author: "sam", body: "Please fix" }],
      },
    }),
    setWatchPullRequest: (req: { sessionId: string; prNumber: number; watch: boolean }) => {
      watchCalls.push({ sessionId: req.sessionId, prNumber: req.prNumber, watch: req.watch });
      return { sessionId: req.sessionId, prNumber: req.prNumber, watch: req.watch };
    },
  };
  setTransport(createRouterTransport(({ service }) => service(WorkspaceService, handlers)));
  return watchCalls;
}

function installMentionTransport(prTitle: string, issueTitle: string) {
  const handlers = {
    listConnectors: () => ({ connections: [] }),
    listPullRequests: () => ({
      items: [
        {
          number: 42, title: prTitle, kind: "pull_request", state: "OPEN",
          url: "https://github.com/acme/shop/pull/42", author: "ada", body: "Rounds after summing.",
          headBranch: "fix/coupon", baseBranch: "main", diffSummary: "+14 -3 across 2 files",
        },
        {
          number: 17, title: issueTitle, kind: "issue", state: "OPEN",
          url: "https://github.com/acme/shop/issues/17", author: "sam", body: "Reproduces with 333/333/334.",
        },
      ],
    }),
  };
  setTransport(createRouterTransport(({ service }) => service(WorkspaceService, handlers)));
}

const mentionListboxSelector = () => `[role="listbox"][aria-label="${t("desktop.pr.mention")}"]`;

describe("GitHub PR loop UI (DESK-09, SRV-07, DSK-121, DSK-122, DSK-123)", () => {
  it("shows Create PR when commits are ahead, drafts and creates a PR via PullRequestDialog (DSK-121)", async () => {
    const draftedTitle = "AI drafted PR title";
    const createdTitle = "Add GitHub PR loop";
    const createCalls = installCreatePrTransport(draftedTitle, createdTitle);

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() =>
      root!.render(
        <SnackbarProvider>
          <PullRequestControl dir="/repo" sessionId="s-1" />
        </SnackbarProvider>,
      ),
    );

    await vi.waitFor(() => {
      const btn = [...host!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("desktop.pr.create")));
      expect(btn).toBeDefined();
    });
    const openBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(t("desktop.pr.create")))!;
    act(() => openBtn.click());

    await vi.waitFor(() => {
      const titleInput = document.body.querySelector<HTMLInputElement>(".pr-dialog input.input");
      expect(titleInput?.value).toBe(draftedTitle);
    });

    const checkbox = document.body.querySelector<HTMLInputElement>('.pr-dialog input[type="checkbox"]')!;
    act(() => checkbox.click());
    const submitBtn = [...document.body.querySelectorAll<HTMLButtonElement>(".pr-dialog button")].find((b) =>
      b.textContent?.includes(t("desktop.pr.create")),
    );
    expect(submitBtn).toBeDefined();
    await act(async () => {
      submitBtn!.click();
    });

    expect(createCalls.some((c) => c.draftOnly)).toBe(true);
    expect(createCalls.find((c) => !c.draftOnly)).toEqual({
      title: draftedTitle,
      body: "## Summary\n\n- Added feature",
      baseBranch: "main",
      draft: true,
      draftOnly: false,
      sessionId: "s-1",
    });

    await vi.waitFor(() => {
      expect(host!.querySelector(".pr-badge")?.textContent).toContain(t("desktop.pr.badge", { number: 88 }));
    });
  });

  it("renders PR #N badge with CI indicator and Watch PR toggle in SessionBar for worktree branches (DSK-122, DSK-123)", async () => {
    const watchCalls = installWorktreePrTransport("Fix rounding in worktree");
    const sessionTitle = "Worktree PR thread";
    const wtSession = create(SessionInfoSchema, {
      id: "wt-session-1",
      title: sessionTitle,
      workspace: "/repo/.blitz/worktrees/wt-pr",
      worktree: "wt-pr",
      worktreePath: "/repo/.blitz/worktrees/wt-pr",
      worktreeBranch: "blitz/wt-pr",
      prNumber: 42,
      watchPr: false,
    });

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() =>
      root!.render(
        <SnackbarProvider>
          <SessionBar
            dir="/repo/.blitz/worktrees/wt-pr"
            session={wtSession}
            list={[wtSession]}
            running={false}
            onNew={() => {}}
            onLoad={() => {}}
            onRename={() => {}}
            onDelete={() => {}}
          />
        </SnackbarProvider>,
      ),
    );

    await vi.waitFor(() => {
      const badge = host!.querySelector<HTMLButtonElement>(".pr-badge");
      expect(badge).not.toBeNull();
      expect(badge!.textContent).toContain(t("desktop.pr.badge", { number: 42 }));
      expect(badge!.classList.contains("pr-ci-fail")).toBe(true);
    });

    const badge = host.querySelector<HTMLButtonElement>(".pr-badge")!;
    act(() => badge.click());
    const watchBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes(t("desktop.pr.watch_on")),
    );
    expect(watchBtn).toBeDefined();
    await act(async () => {
      watchBtn!.click();
    });

    expect(watchCalls).toEqual([{ sessionId: "wt-session-1", prNumber: 42, watch: true }]);
    await vi.waitFor(() => expect(host!.querySelector(".pr-badge")?.classList.contains("watching")).toBe(true));
  });

  it("autocompletes #PR and #issue in Composer and attaches pull_request/issue ContextBlocks (DSK-122)", async () => {
    installMentionTransport("Fix coupon rounding", "Cart total off by one");
    const added: WebBlock[] = [];
    function Harness() {
      const [draft, setDraft] = useState("");
      return (
        <SnackbarProvider>
          <Composer
            commands={[]}
            attachments={[]}
            onAddFiles={() => {}}
            onAddImagePath={() => {}}
            onRemoveAttachment={() => {}}
            onAddData={(b) => added.push(b)}
            imagesOn={true}
            accept=".png"
            draft={draft}
            setDraft={setDraft}
            running={false}
            dir="/repo"
            onSubmit={() => {}}
            onStop={() => {}}
          />
        </SnackbarProvider>
      );
    }

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness />));

    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    const selector = mentionListboxSelector();

    act(() => {
      setFieldValue(textarea, "Review #4");
      textarea.setSelectionRange(9, 9);
      textarea.dispatchEvent(new Event("select", { bubbles: true }));
    });
    await vi.waitFor(() => {
      const menu = host!.querySelector(selector);
      expect(menu).not.toBeNull();
      expect(menu!.textContent).toContain("#42");
      expect(menu!.textContent).toContain("Fix coupon rounding");
    });

    act(() => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(textarea.value).toBe("Review #42 ");
    expect(added).toHaveLength(1);
    expect(added[0].kind).toBe("pull_request");
    expect(added[0].title).toBe("#42 Fix coupon rounding");
    expect(added[0].text).toContain("+14 -3 across 2 files");

    act(() => {
      setFieldValue(textarea, "Review #42 and #1");
      textarea.setSelectionRange(17, 17);
      textarea.dispatchEvent(new Event("select", { bubbles: true }));
    });
    await vi.waitFor(() => {
      const menu = host!.querySelector(selector);
      expect(menu?.textContent).toContain("#17");
    });
    act(() => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
    });
    expect(textarea.value).toBe("Review #42 and #17 ");
    expect(added).toHaveLength(2);
    expect(added[1].kind).toBe("issue");
    expect(added[1].title).toBe("#17 Cart total off by one");
  });
});
