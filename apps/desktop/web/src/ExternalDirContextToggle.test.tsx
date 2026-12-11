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
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ExternalDirMode } from "./gen/blitz/v1/workspace_pb";

const apiMock = vi.hoisted(() => {
  let dirs = [
    {
      path: "/opt/specs-repo",
      mode: 1, // READ_ONLY
      scope: 1, // WORKSPACE
      active: true,
      includeContext: true,
    },
  ];
  let nextNeedsReopen = false;
  const updates: { workspace: string; path: string; mode: number; includeContext?: boolean }[] = [];
  return {
    updates,
    setNextNeedsReopen(v: boolean) {
      nextNeedsReopen = v;
    },
    reset(posixExt: string) {
      dirs = [
        {
          path: posixExt,
          mode: 1,
          scope: 1,
          active: true,
          includeContext: true,
        },
      ];
      nextNeedsReopen = false;
      updates.length = 0;
    },
    workspaces: {
      listExternalDirs: async () => ({ dirs, needsReopen: false, sandboxWarnings: [] }),
      updateExternalDir: async (req: { workspace: string; path: string; mode: number; includeContext?: boolean }) => {
        updates.push(req);
        if (req.includeContext !== undefined) {
          dirs = dirs.map((d) => (d.path === req.path ? { ...d, includeContext: req.includeContext! } : d));
        }
        return { dirs, reopened: false, needsReopen: nextNeedsReopen };
      },
      addExternalDir: async () => ({ dirs, reopened: false, needsReopen: false }),
      removeExternalDir: async () => ({ dirs: [], reopened: false, needsReopen: false }),
      closeWorkspace: async () => ({}),
      getSandbox: async () => ({ summary: [], warnings: [] }),
    },
  };
});

vi.mock("./api", () => ({ workspaces: apiMock.workspaces }));
vi.mock("./desktop", () => ({ chooseWorkspace: async () => "" }));

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let ExternalDirSettings: typeof import("./ExternalDirSettings").ExternalDirSettings;
let ExternalDirContextToggle: typeof import("./ExternalDirContextToggle").ExternalDirContextToggle;
let ExternalDirContextBadge: typeof import("./ExternalDirContextToggle").ExternalDirContextBadge;
let ExternalOriginBadge: typeof import("./ExternalDirContextToggle").ExternalOriginBadge;
let externalDirContextKey: typeof import("./ExternalDirContextToggle").externalDirContextKey;
let externalRootLabel: typeof import("./ExternalDirContextToggle").externalRootLabel;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let configChangedEvent: string;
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
    "HTMLInputElement",
    "HTMLSelectElement",
    "HTMLLabelElement",
    "HTMLFieldSetElement",
    "HTMLTextAreaElement",
    "Text",
    "DocumentFragment",
    "MutationObserver",
    "ResizeObserver",
    "Event",
    "MouseEvent",
    "KeyboardEvent",
    "CustomEvent",
    "FocusEvent",
    "CSS",
    "getComputedStyle",
  ]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ ExternalDirSettings } = await import("./ExternalDirSettings"));
  ({ ExternalDirContextToggle, ExternalDirContextBadge, ExternalOriginBadge, externalDirContextKey, externalRootLabel } = await import("./ExternalDirContextToggle"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ configChangedEvent } = await import("./events"));
  ({ createRoot } = await import("react-dom/client"));
}, 60_000);

afterAll(() => {
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;
const extPath = path.posix.join("/opt", "specs-repo");
const wsPath = path.posix.join("/work", "app");

beforeEach(() => {
  apiMock.reset(extPath);
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = undefined;
});

const settle = () => act(() => new Promise<void>((r) => setTimeout(r, 25)));

describe("ExternalDirContextToggle and live ExternalDirSettings behavior", () => {
  it("formats POSIX and Windows origin labels and context keys", () => {
    expect(externalDirContextKey(true)).toBe("desktop.extdirs.context.on");
    expect(externalDirContextKey(false)).toBe("desktop.extdirs.context.files_only");
    expect(externalRootLabel(path.posix.join("/home", "u", "specs-repo"))).toBe("specs-repo");
    expect(externalRootLabel(`${path.win32.join("C:\\", "Users", "ak", "specs-repo")}\\`)).toBe("specs-repo");
    expect(externalRootLabel("")).toBe("");
  });

  it("renders badges and emits toggle callbacks", () => {
    const toggled: boolean[] = [];
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => {
      root!.render(
        <div>
          <ExternalDirContextBadge includeContext={false} />
          <ExternalOriginBadge originRoot={path.win32.join("D:\\", "team", "specs")} readOnly />
          <ExternalDirContextToggle includeContext={true} onToggle={(v) => toggled.push(v)} />
        </div>,
      );
    });
    expect(host.textContent).toContain("Files only");
    expect(host.textContent).toContain("External: specs");
    expect(host.textContent).toContain("Read-only");
    const sw = host.querySelector<HTMLElement>('[role="switch"]');
    expect(sw).not.toBeNull();
    act(() => {
      sw!.click();
    });
    expect(toggled).toEqual([false]);
  });

  it("emits configChanged on idle context toggle and suppresses it when needsReopen is true", async () => {
    const events: unknown[] = [];
    const onChanged = (e: Event) => events.push((e as CustomEvent).detail);
    window.addEventListener(configChangedEvent, onChanged);
    try {
      host = document.body.appendChild(document.createElement("div"));
      root = createRoot(host);
      act(() => {
        root!.render(
          <SnackbarProvider>
            <ExternalDirSettings dir={wsPath} />
          </SnackbarProvider>,
        );
      });
      await settle();

      const rowSwitch = host.querySelector<HTMLElement>(".list .extdirs-context-toggle [role='switch']");
      expect(rowSwitch).not.toBeNull();
      act(() => {
        rowSwitch!.click();
      });
      await settle();

      expect(apiMock.updates).toHaveLength(1);
      expect(apiMock.updates[0]).toMatchObject({ path: extPath, mode: ExternalDirMode.UNSPECIFIED, includeContext: false });
      expect(events).toEqual([{ dir: wsPath }]);

      // When backend reports needsReopen=true (e.g. turn running), configChanged is not emitted eagerly.
      apiMock.setNextNeedsReopen(true);
      const nextSwitch = host.querySelector<HTMLElement>(".list .extdirs-context-toggle [role='switch']");
      act(() => {
        nextSwitch!.click();
      });
      await settle();
      expect(events).toHaveLength(1);
    } finally {
      window.removeEventListener(configChangedEvent, onChanged);
    }
  });
});
