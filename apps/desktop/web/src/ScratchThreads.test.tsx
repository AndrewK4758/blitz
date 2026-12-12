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

// Implements: DESK-10, DSK-124
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { SessionInfoSchema, SessionService } from "./gen/blitz/v1/session_pb";

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let setTransport: typeof import("./api").setTransport;
let takePendingLoad: typeof import("./events").takePendingLoad;
let promoteScratchSession: typeof import("./ScratchThreads").promoteScratchSession;
let ScratchThreadList: typeof import("./ScratchThreads").ScratchThreadList;
let createRoot: typeof import("react-dom/client").createRoot;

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
    "CustomEvent",
    "getComputedStyle",
  ]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ setTransport } = await import("./api"));
  ({ takePendingLoad } = await import("./events"));
  ({ promoteScratchSession, ScratchThreadList } = await import("./ScratchThreads"));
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

function makeScratchSession(id: string, name: string, workspace: string, lifecycle = "", messageCount = 4, movedFrom = "") {
  return create(SessionInfoSchema, { id, title: name, workspace, lifecycle, messageCount, movedFrom });
}

describe("Scratch threads and Promote to Project (DESK-10, DSK-124)", () => {
  it("lists non-settled scratch threads from ~/.blitz/scratch-workspace and selects one", async () => {
    const scratchDir = "/home/user/.blitz/scratch-workspace";
    const listedFor: string[] = [];
    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          listSessions: ({ workspace }) => {
            listedFor.push(workspace);
            return {
              sessions: [
                makeScratchSession("scr-1", "Brainstorm API", workspace, "", 4),
                makeScratchSession("scr-2", "Old settled", workspace, "settled", 2),
              ],
            };
          },
        });
      }),
    );

    const onSelect = vi.fn();
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => {
      root!.render(<ScratchThreadList scratchDir={scratchDir} onSelect={onSelect} />);
      await new Promise<void>((r) => setTimeout(r, 20));
    });

    expect(listedFor).toEqual([scratchDir]);
    const cards = [...host.querySelectorAll<HTMLButtonElement>(".recent-card")];
    expect(cards).toHaveLength(1);
    expect(cards[0].textContent).toContain("Brainstorm API");
    act(() => cards[0].click());
    expect(onSelect).toHaveBeenCalledWith("scr-1");
  });

  it("promotes a scratch thread to a project workspace via SessionService.MoveSession", async () => {
    const movedCalls: { workspace: string; sessionId: string }[] = [];
    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          moveSession: ({ workspace, sessionId }) => {
            movedCalls.push({ workspace, sessionId });
            return {
              session: makeScratchSession(sessionId, "Brainstorm API", workspace, "", 4, "/home/user/.blitz/scratch-workspace"),
            };
          },
        });
      }),
    );

    const movedId = await promoteScratchSession("scr-1", "/projects/app");
    expect(movedId).toBe("scr-1");
    expect(movedCalls).toEqual([{ workspace: "/projects/app", sessionId: "scr-1" }]);
    expect(takePendingLoad("/projects/app")).toBe("scr-1");
  });
});
