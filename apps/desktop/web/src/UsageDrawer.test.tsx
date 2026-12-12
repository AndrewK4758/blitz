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

// Implements: SRV-08
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { AggregateUsageResponseSchema, SessionService, UsageBucketSchema, UsageGroupSchema } from "./gen/blitz/v1/session_pb";
import { UsageSchema } from "./gen/blitz/v1/turn_pb";

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let setTransport: typeof import("./api").setTransport;
let UsageDrawer: typeof import("./UsageDrawer").UsageDrawer;
let DrawerProvider: typeof import("@blitz/webui").DrawerProvider;
let DrawerSlot: typeof import("@blitz/webui").DrawerSlot;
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
    "KeyboardEvent",
    "getComputedStyle",
  ]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ setTransport } = await import("./api"));
  ({ UsageDrawer } = await import("./UsageDrawer"));
  ({ DrawerProvider, DrawerSlot } = await import("@blitz/webui"));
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

function sampleResponse(window: string) {
  return create(AggregateUsageResponseSchema, {
    window,
    sessions: 3,
    total: create(UsageSchema, {
      calls: 12,
      input: 1_200_000n,
      cached: 600_000n,
      cacheWrite: 100_000n,
      output: 150_000n,
      reasoning: 40_000n,
      costUsd: 3.05,
      priced: true,
    }),
    byModel: [
      create(UsageGroupSchema, {
        name: "claude-opus-5-5",
        usage: create(UsageSchema, { calls: 4, input: 400_000n, output: 50_000n, costUsd: 2.0, priced: true }),
      }),
      create(UsageGroupSchema, {
        name: "claude-haiku-4-5",
        usage: create(UsageSchema, { calls: 8, input: 800_000n, output: 100_000n, costUsd: 1.05, priced: true }),
      }),
    ],
    byPurpose: [
      create(UsageGroupSchema, {
        name: "turn",
        usage: create(UsageSchema, { calls: 10, input: 1_000_000n, output: 120_000n, costUsd: 2.55, priced: true }),
      }),
      create(UsageGroupSchema, {
        name: "review",
        usage: create(UsageSchema, { calls: 2, input: 200_000n, output: 30_000n, costUsd: 0.5, priced: true }),
      }),
    ],
    buckets: [
      create(UsageBucketSchema, {
        label: "2026-12-10",
        usage: create(UsageSchema, { calls: 5, input: 500_000n, output: 60_000n, costUsd: 1.25, priced: true }),
      }),
      create(UsageBucketSchema, {
        label: "2026-12-11",
        usage: create(UsageSchema, { calls: 7, input: 700_000n, output: 90_000n, costUsd: 1.8, priced: true }),
      }),
    ],
    cacheHitRate: 0.5,
    cacheSavingsUsd: 0.45,
    tierSavingsUsd: 4.2,
    frontierBaselineUsd: 7.25,
    frontierModel: "claude-opus-5-5",
  });
}

describe("UsageDrawer historical usage analytics (SRV-08)", () => {
  it("renders cost, token breakdown, cache hit rate, tiering savings, and switches windows & scope", async () => {
    const requests: { workspace: string; window: string; all: boolean }[] = [];
    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          aggregateUsage: ({ workspace, window, all }) => {
            requests.push({ workspace, window, all });
            return sampleResponse(window);
          },
        });
      }),
    );

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <DrawerProvider>
          <DrawerSlot />
          <UsageDrawer dir="/projects/app" onClose={vi.fn()} />
        </DrawerProvider>,
      );
      await new Promise<void>((r) => setTimeout(r, 30));
    });

    expect(requests).toEqual([{ workspace: "/projects/app", window: "7d", all: false }]);
    const text = host.textContent ?? "";
    expect(text).toContain("$3.05");
    expect(text).toContain("50%");
    expect(text).toContain("$0.4500");
    expect(text).toContain("$4.20");
    expect(text).toContain("claude-opus-5-5");
    expect(text).toContain("claude-haiku-4-5");
    expect(text).toContain("1.2M");
    expect(text).toContain("600.0k");

    // Switch window to 30d and scope to All workspaces.
    const buttons = [...host.querySelectorAll<HTMLButtonElement>("button")];
    const btn30d = buttons.find((b) => b.textContent?.trim() === "30d");
    expect(btn30d).toBeDefined();
    await act(async () => {
      btn30d!.click();
      await new Promise<void>((r) => setTimeout(r, 20));
    });
    expect(requests.at(-1)).toEqual({ workspace: "/projects/app", window: "30d", all: false });

    const btnAll = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("All workspaces"));
    expect(btnAll).toBeDefined();
    await act(async () => {
      btnAll!.click();
      await new Promise<void>((r) => setTimeout(r, 20));
    });
    expect(requests.at(-1)).toEqual({ workspace: "/projects/app", window: "30d", all: true });
  });

  it("shows empty state and recovers on error retry", async () => {
    let fail = true;
    setTransport(
      createRouterTransport(({ service }) => {
        service(SessionService, {
          aggregateUsage: ({ window }) => {
            if (fail) throw new ConnectError("temporary ledger error", Code.Unavailable);
            return create(AggregateUsageResponseSchema, {
              window,
              sessions: 0,
              total: create(UsageSchema, { calls: 0, priced: true }),
            });
          },
        });
      }),
    );

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <DrawerProvider>
          <DrawerSlot />
          <UsageDrawer dir="" onClose={vi.fn()} />
        </DrawerProvider>,
      );
      await new Promise<void>((r) => setTimeout(r, 30));
    });

    expect(host.textContent).toContain("temporary ledger error");
    const retry = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Retry");
    expect(retry).toBeDefined();

    fail = false;
    await act(async () => {
      retry!.click();
      await new Promise<void>((r) => setTimeout(r, 30));
    });

    expect(host.textContent).toContain("No recorded usage in the selected window.");
  });
});
