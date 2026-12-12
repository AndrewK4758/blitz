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

// Implements: DESK-08, DSK-113, DSK-114, DSK-115
import { createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act, useState } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { setTransport } from "../api";
import type { Attachment } from "../attachments";
import { WorkspaceService } from "../gen/blitz/v1/workspace_pb";
import { createQueuedPrompt } from "./usePromptQueue";
import { createStashedPrompt, type StashedPrompt } from "./usePromptStash";

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let Composer: typeof import("./Composer").Composer;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let createRoot: typeof import("react-dom/client").createRoot;
let t: typeof import("../i18n").t;
let tn: typeof import("../i18n").tn;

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
  ]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  setTransport(
    createRouterTransport(({ service }) => {
      service(WorkspaceService, {
        listConnectors: () => ({ connections: [] }),
        listWorkspacePlugins: () => {
          const desc = "Bootstrap project skills";
          return {
            plugins: [
              {
                name: "harness-kit",
                version: "1.2.0",
                description: desc,
                trusted: true,
                cli: {
                  runtime: "python",
                  entrypoint: "cli/main.py",
                  commands: [
                    { name: "init", summary: "Bootstrap workspace", usage: "init [--stack go]" },
                    { name: "doctor", summary: "Check workspace", usage: "doctor" },
                  ],
                },
              },
            ],
            orgPluginsOff: false,
          };
        },
      });
    }),
  );
  ({ Composer } = await import("./Composer"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ t, tn } = await import("../i18n"));
  ({ createRoot } = await import("react-dom/client"));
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

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, val: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, val);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("Composer mid-turn queue, immediate steer, attachments, and stash (DESK-08, DSK-113, DSK-114, DSK-115)", () => {
  it("queues on Enter, steers immediately on Mod+Enter or Steer now, and keeps attach/data buttons enabled while running", () => {
    const onSubmit = vi.fn();
    const onSteer = vi.fn();

    function Harness() {
      const [draft, setDraft] = useState("follow up task");
      return (
        <SnackbarProvider>
          <Composer
            commands={[]}
            attachments={[]}
            onAddFiles={() => {}}
            onAddImagePath={() => {}}
            onRemoveAttachment={() => {}}
            onAddData={() => {}}
            imagesOn={true}
            accept=".png"
            draft={draft}
            setDraft={setDraft}
            running={true}
            dir="/repo"
            onSubmit={onSubmit}
            onSteer={onSteer}
            onStop={() => {}}
          />
        </SnackbarProvider>
      );
    }

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => root!.render(<Harness />));

    // Attachment and data-context buttons stay enabled while running (DSK-113).
    const attachBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.attach")}"]`);
    const dataBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.composer.connect_data")}"]`);
    const queueBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.composer.queue")}"]`);
    const steerBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("desktop.composer.steer_now")}"]`);
    expect(attachBtn).not.toBeNull();
    expect(attachBtn!.disabled).toBe(false);
    expect(dataBtn).not.toBeNull();
    expect(dataBtn!.disabled).toBe(false);
    expect(queueBtn).not.toBeNull();
    expect(steerBtn).not.toBeNull();

    // Enter while running calls onSubmit (queue), NOT onSteer.
    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(onSubmit).toHaveBeenCalledWith("follow up task");
    expect(onSteer).not.toHaveBeenCalled();

    // Mod+Enter while running calls onSteer immediately (DSK-114).
    act(() => setInputValue(textarea, "urgent course correction"));
    act(() => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
    });
    expect(onSteer).toHaveBeenCalledWith("urgent course correction");

    // Clicking Steer now button triggers onSteer immediately.
    act(() => setInputValue(textarea, "another steer"));
    act(() => steerBtn!.click());
    expect(onSteer).toHaveBeenCalledWith("another steer");
  });

  it("renders QueuedPromptsBar with in-place edit, reorder, delete, and promote-to-steer actions (DSK-113, DSK-114)", () => {
    const first = createQueuedPrompt({ text: "first queued" });
    const second = createQueuedPrompt({ text: "second queued", plan: true });
    const onEditQueued = vi.fn();
    const onMoveQueued = vi.fn();
    const onRemoveQueued = vi.fn();
    const onPromoteQueued = vi.fn();

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() =>
      root!.render(
        <SnackbarProvider>
          <Composer
            commands={[]}
            attachments={[]}
            onAddFiles={() => {}}
            onAddImagePath={() => {}}
            onRemoveAttachment={() => {}}
            onAddData={() => {}}
            imagesOn={true}
            accept=".png"
            draft=""
            setDraft={() => {}}
            running={true}
            dir="/repo"
            onSubmit={() => {}}
            onSteer={() => {}}
            onStop={() => {}}
            queued={[first, second]}
            onEditQueued={onEditQueued}
            onMoveQueued={onMoveQueued}
            onRemoveQueued={onRemoveQueued}
            onPromoteQueued={onPromoteQueued}
          />
        </SnackbarProvider>,
      ),
    );

    const region = host.querySelector<HTMLElement>(".queued-prompts");
    expect(region).not.toBeNull();
    expect(region!.getAttribute("aria-label")).toBe(tn("desktop.queue.heading", 2));

    const items = [...host.querySelectorAll<HTMLElement>(".queued-item")];
    expect(items).toHaveLength(2);

    // Move first item down and second item up.
    const moveDownBtns = [...host.querySelectorAll<HTMLButtonElement>(`button[aria-label="${t("desktop.queue.move_down")}"]`)];
    const moveUpBtns = [...host.querySelectorAll<HTMLButtonElement>(`button[aria-label="${t("desktop.queue.move_up")}"]`)];
    expect(moveUpBtns[0].disabled).toBe(true);
    expect(moveDownBtns[1].disabled).toBe(true);
    act(() => moveDownBtns[0].click());
    expect(onMoveQueued).toHaveBeenCalledWith(first.id, 1);
    act(() => moveUpBtns[1].click());
    expect(onMoveQueued).toHaveBeenCalledWith(second.id, -1);

    // Promote second item to immediate steer.
    const steerBtns = [...host.querySelectorAll<HTMLButtonElement>(`.queued-prompts button[aria-label="${t("desktop.queue.steer_now")}"]`)];
    act(() => steerBtns[1].click());
    expect(onPromoteQueued).toHaveBeenCalledWith(second);

    // Inline edit first item and save with Enter.
    const editBtns = [...host.querySelectorAll<HTMLButtonElement>(`button[aria-label="${t("desktop.queue.edit")}"]`)];
    act(() => editBtns[0].click());
    const editInput = host.querySelector<HTMLInputElement>(".queued-edit-input")!;
    expect(editInput.value).toBe("first queued");
    act(() => setInputValue(editInput, "updated first queued"));
    act(() => {
      editInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(onEditQueued).toHaveBeenCalledWith(first.id, "updated first queued");

    // Delete first item.
    const delBtns = [...host.querySelectorAll<HTMLButtonElement>(`button[aria-label="${t("desktop.queue.remove")}"]`)];
    act(() => delBtns[0].click());
    expect(onRemoveQueued).toHaveBeenCalledWith(first.id);
  });

  it("handles Cmd/Ctrl+S to stash current draft and restores from the Stash popover menu (DSK-115)", () => {
    const onStash = vi.fn();
    const onRestoreStashed = vi.fn();
    const saved: StashedPrompt = createStashedPrompt("saved draft prompt", [{ key: "a1", name: "spec.pdf", url: "", id: "doc-1" } as Attachment], 1_700_000_000_000);

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() =>
      root!.render(
        <SnackbarProvider>
          <Composer
            commands={[]}
            attachments={[]}
            onAddFiles={() => {}}
            onAddImagePath={() => {}}
            onRemoveAttachment={() => {}}
            onAddData={() => {}}
            imagesOn={true}
            accept=".png"
            draft="in progress thought"
            setDraft={() => {}}
            running={false}
            dir="/repo"
            onSubmit={() => {}}
            onStop={() => {}}
            stashed={[saved]}
            onStash={onStash}
            onRestoreStashed={onRestoreStashed}
            onRemoveStashed={() => {}}
            onClearStashed={() => {}}
          />
        </SnackbarProvider>,
      ),
    );

    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    const ev = new KeyboardEvent("keydown", { key: "s", ctrlKey: true, bubbles: true, cancelable: true });
    act(() => {
      textarea.dispatchEvent(ev);
    });
    expect(ev.defaultPrevented).toBe(true);
    expect(onStash).toHaveBeenCalledTimes(1);

    // Open Stash popover in .composer-bar and restore the stashed draft.
    const stashBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${tn("desktop.stash.button_count", 1)}"]`)!;
    expect(stashBtn).not.toBeNull();
    act(() => stashBtn.click());
    const restoreItem = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes("saved draft prompt"),
    );
    expect(restoreItem).toBeDefined();
    act(() => restoreItem!.click());
    expect(onRestoreStashed).toHaveBeenCalledWith(saved.id);
  });

  // Implements: DESK-12, DSK-127
  it("autocompletes /plugin <name> and declared subcommands from ListWorkspacePlugins", async () => {
    const onSubmit = vi.fn();

    function Harness() {
      const [draft, setDraft] = useState("/plugin ");
      return (
        <SnackbarProvider>
          <Composer
            commands={[]}
            attachments={[]}
            onAddFiles={() => {}}
            onAddImagePath={() => {}}
            onRemoveAttachment={() => {}}
            onAddData={() => {}}
            imagesOn={true}
            accept=".png"
            draft={draft}
            setDraft={setDraft}
            running={false}
            dir="/repo"
            onSubmit={onSubmit}
            onStop={() => {}}
          />
        </SnackbarProvider>
      );
    }

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => {
      root!.render(<Harness />);
      await new Promise<void>((r) => setTimeout(r, 30));
    });

    const listbox = host.querySelector<HTMLElement>('[role="listbox"]');
    expect(listbox).not.toBeNull();
    expect(listbox!.textContent).toContain("manage");
    expect(listbox!.textContent).toContain("harness-kit");

    // Pick harness-kit via mouseDown -> moves to subcommand autocomplete.
    const pluginOpt = [...listbox!.querySelectorAll<HTMLButtonElement>('[role="option"]')].find((b) => b.textContent?.includes("harness-kit"))!;
    await act(async () => {
      pluginOpt.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
      await new Promise<void>((r) => setTimeout(r, 20));
    });

    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    expect(textarea.value).toBe("/plugin harness-kit ");
    const subListbox = host.querySelector<HTMLElement>('[role="listbox"]')!;
    expect(subListbox.textContent).toContain("init [--stack go]");
    expect(subListbox.textContent).toContain("doctor");
    expect(subListbox.textContent).toContain("--help");

    // Tab completes the first subcommand (`init`).
    await act(async () => {
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
    });
    expect(textarea.value).toBe("/plugin harness-kit init ");
  });
});
