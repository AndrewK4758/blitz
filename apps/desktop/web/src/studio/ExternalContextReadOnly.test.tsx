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
import { AgentScope } from "../gen/blitz/v1/workspace_pb";

const apiStubs = vi.hoisted(() => {
  const saves: string[] = [];
  const deletes: string[] = [];
  let extRoot = "";
  let extAgentsDir = "";
  let extAgentFile = "";
  let wsAgentsDir = "";
  let specFilePath = "";
  const agentDesc = "Reviews specs";
  const specHeading = "External Spec";
  return {
    saves,
    deletes,
    reset(paths: { extRoot: string; extAgentsDir: string; extAgentFile: string; wsAgentsDir: string; specFilePath: string }) {
      saves.length = 0;
      deletes.length = 0;
      extRoot = paths.extRoot;
      extAgentsDir = paths.extAgentsDir;
      extAgentFile = paths.extAgentFile;
      wsAgentsDir = paths.wsAgentsDir;
      specFilePath = paths.specFilePath;
    },
    config: {
      listModels: async () => ({ providers: [], defaultProvider: "", models: [] }),
    },
    workspaces: {
      listAgentFiles: async ({ scope }: { scope: number }) => {
        if (scope === 3) {
          return {
            dir: extAgentsDir,
            files: [
              {
                path: extAgentFile,
                problem: "",
                offHere: false,
                sourceRoot: extRoot,
                readOnly: true,
                agent: {
                  name: "ext-reviewer",
                  displayName: "External Reviewer",
                  description: agentDesc,
                  tools: ["read_file"],
                  defaultModel: "",
                  agencyLevel: "medium",
                  permissionMode: "plan",
                  maxTurns: 10,
                  background: false,
                  isolation: "",
                  effort: "",
                  prompt: "Review specs carefully.",
                },
              },
            ],
          };
        }
        return { dir: wsAgentsDir, files: [] };
      },
      saveAgentFile: async () => {
        saves.push("agent");
        return { problems: [] };
      },
      deleteAgentFile: async () => {
        deletes.push("agent");
        return {};
      },
      listEvals: async () => ({ evals: [] }),
      listTools: async () => ({ agent: "", tools: [] }),
      listAgents: async () => ({ agents: [] }),
      getModelSettings: async () => ({ all: {} }),
      getModel: async () => ({ provider: "google", name: "gemini-3.8-flash" }),
      listSpecs: async () => ({
        specs: [
          {
            file: "001-ext.md",
            path: specFilePath,
            number: 1,
            title: specHeading,
            status: "draft",
            dependsOn: [],
            items: 1,
            errors: 0,
            warnings: 0,
            openQuestions: 0,
            approved: false,
            traced: 1,
            implemented: 0,
            changed: 0,
            done: false,
            next: true,
            blockedBy: [],
            sourceRoot: extRoot,
            readOnly: true,
            external: true,
          },
        ],
      }),
      reviewSpec: async () => ({ findings: [], costUsd: 0, problem: "" }),
      traceSpecs: async () => ({ requirements: [] }),
    },
    files: {
      readFile: async () => ({ text: "# 001 External Spec\n\nStatus: draft\n\n- EXT-1 Requirement.\n", version: "v1" }),
      writeFile: async () => {
        saves.push("spec");
        return { version: "v2" };
      },
      deleteFile: async () => {
        deletes.push("spec");
        return {};
      },
    },
  };
});

vi.mock("../api", () => ({ config: apiStubs.config, workspaces: apiStubs.workspaces, files: apiStubs.files }));
vi.mock("./Draft", () => ({ DraftButton: () => null }));

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let AgentEditor: typeof import("../AgentEditor").AgentEditor;
let SpecsPane: typeof import("./SpecsPane").SpecsPane;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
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
  ({ AgentEditor } = await import("../AgentEditor"));
  ({ SpecsPane } = await import("./SpecsPane"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ createRoot } = await import("react-dom/client"));
}, 60_000);

afterAll(() => {
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;
const wsPath = path.posix.join("/work", "app");
const extRootPath = path.posix.join("/opt", "specs-repo");

beforeEach(() => {
  apiStubs.reset({
    extRoot: extRootPath,
    extAgentsDir: path.posix.join(extRootPath, ".agents", "agents"),
    extAgentFile: path.posix.join(extRootPath, ".agents", "agents", "ext-reviewer.md"),
    wsAgentsDir: path.posix.join(wsPath, ".agents", "agents"),
    specFilePath: path.posix.join(extRootPath, ".agents", "specs", "001-ext.md"),
  });
});

afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = undefined;
});

const settle = () => act(() => new Promise<void>((r) => setTimeout(r, 30)));

describe("Studio read-only presentation for external agents and specs", () => {
  it("lists external agents read-only in AgentEditor without save or delete controls", async () => {
    const ws = wsPath;
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => {
      root!.render(
        <SnackbarProvider>
          <AgentEditor workspace={ws} scope={AgentScope.WORKSPACE} slide />
        </SnackbarProvider>,
      );
    });
    await settle();

    expect(host.textContent).toContain("External Reviewer");
    expect(host.textContent).toContain("External: specs-repo");
    expect(host.textContent).toContain("Read-only");

    const openBtn = host.querySelector<HTMLButtonElement>(".external-agents .row-open");
    expect(openBtn).not.toBeNull();
    act(() => {
      openBtn!.click();
    });
    await settle();

    expect(host.textContent).toContain("Read-only from external directory");
    const buttons = [...host.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(buttons).toContain("Close");
    expect(buttons).not.toContain("Save");
    expect(buttons).not.toContain("Delete agent");
    expect(apiStubs.saves).toEqual([]);
    expect(apiStubs.deletes).toEqual([]);
  });

  it("opens external specs in SpecsPane as read-only without save, delete, or approve controls", async () => {
    const ws = wsPath;
    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    act(() => {
      root!.render(
        <SnackbarProvider>
          <SpecsPane workspace={ws} />
        </SnackbarProvider>,
      );
    });
    await settle();

    expect(host.textContent).toContain("External: specs-repo");
    const specBtn = host.querySelector<HTMLButtonElement>(".slide-list .list .list-item");
    expect(specBtn).not.toBeNull();
    act(() => {
      specBtn!.click();
    });
    await settle();

    expect(host.textContent).toContain("Read-only from external directory");
    const buttons = [...host.querySelectorAll("button")].map((b) => b.textContent?.trim());
    expect(buttons).toContain("Review with AI");
    expect(buttons).toContain("Close");
    expect(buttons).not.toContain("Save");
    expect(buttons).not.toContain("Delete");
    expect(buttons).not.toContain("Approve");
    expect(buttons).not.toContain("Verify");
  });
});
