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

// Implements: DESK-07, DSK-110, DSK-111, DSK-112
import { create } from "@bufbuild/protobuf";
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { SessionInfoSchema, type SessionInfo } from "./gen/blitz/v1/session_pb";

const captured = vi.hoisted(() => ({
  filesShelfDir: "",
  editorDir: "",
  changesDir: "",
  terminalDir: "",
  gitStatusWorkspaces: [] as string[],
  emitSession: null as ((s: SessionInfo | undefined) => void) | null,
  openFile: null as ((path: string) => void) | null,
  openChanges: null as (() => void) | null,
}));

vi.mock("./files/FilesShelf", () => ({
  FilesShelf: (props: { dir: string; onOpen: (path: string) => void }) => {
    captured.filesShelfDir = props.dir;
    captured.openFile = props.onOpen;
    return <div data-testid="files-shelf" data-dir={props.dir} />;
  },
}));

vi.mock("./files/EditorPane", () => ({
  EditorPane: (props: { model: { dir: string } }) => {
    captured.editorDir = props.model.dir;
    return <div data-testid="editor-pane" data-dir={props.model.dir} />;
  },
}));

vi.mock("./Changes", () => ({
  ChangesDrawer: (props: { dir: string }) => {
    captured.changesDir = props.dir;
    return <div data-testid="changes-drawer" data-dir={props.dir} />;
  },
}));

vi.mock("./terminal/TerminalDrawer", () => ({
  TerminalDrawer: (props: { dir: string }) => {
    captured.terminalDir = props.dir;
    return <div data-testid="terminal-drawer" data-dir={props.dir} />;
  },
}));

vi.mock("./Conversation", () => ({
  Conversation: (props: { onActiveSessionChange?: (s: SessionInfo | undefined) => void }) => {
    captured.emitSession = props.onActiveSessionChange ?? null;
    return <div data-testid="conversation" />;
  },
}));

vi.mock("./MenuBar", () => ({
  Brand: () => <span />,
  MenuBar: (props: { onChanges?: (s: "session" | "git") => void }) => {
    captured.openChanges = () => props.onChanges?.("git");
    return <nav />;
  },
}));

vi.mock("./files/links", () => ({
  FileLinksProvider: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("./workspaceSettings", () => ({
  useWorkspaceSettings: () => ({
    settings: undefined,
    modelProblem: "",
    settingsError: "",
    settingsReason: "",
    project: undefined,
    reviewing: false,
    setReviewing: () => {},
    refreshSettings: () => {},
  }),
  useOnConfigChanged: () => {},
  keepPermissionMode: async () => {},
  setEffort: async () => {},
}));

vi.mock("./terminal/drawer", () => ({
  isToggleTerminalKey: () => false,
  newTerminal: async () => {},
  restoreTerminals: async () => {},
  toggleTerminals: async () => {},
  closeTerminal: async () => {},
  showTerminals: () => {},
  termChoices: () => [],
  useTermDrawer: () => ({ open: false, active: "", list: [] }),
}));

vi.mock("./desktop", () => ({
  agentBrowser: { supported: () => false },
  previewClose: async () => {},
  onPreviewState: () => () => {},
}));

vi.mock("./serviceRuns", () => ({
  useServiceApprovals: () => ({ runs: [], reload: () => {} }),
  useServiceRuns: () => ({ runs: [] }),
}));

vi.mock("./backgroundRuns", () => ({
  useRuns: () => [],
  inboxCounts: () => ({ active: 0, waiting: 0 }),
}));

vi.mock("./humanTasks", () => ({
  showTasks: () => {},
  useTasks: () => ({ tasks: [] }),
}));

vi.mock("./processes", () => ({
  byWorkspace: () => [],
  countLabel: () => "",
  flaggedOf: () => [],
  isFlagged: () => false,
  processDetail: () => "",
  stopProcess: async () => {},
  useProcesses: () => ({ list: [], receivedAt: 0 }),
}));

vi.mock("./workerFailures", () => ({
  useWorkerFailures: () => ({}),
}));

vi.mock("./voice/voice", () => ({
  endConversation: () => {},
  useConversation: () => null,
}));

vi.mock("./FlowRunAlerts", () => ({
  FlowRunsItem: () => null,
}));

vi.mock("./api", () => ({
  files: {
    listDir: async () => ({ entries: [], externalRoots: [] }),
    readFile: async ({ path }: { path: string }) => ({ path, text: "", version: "v1", size: 0n, binary: false, tooLarge: false, agentRule: "", readOnly: false }),
    statFiles: async () => ({ versions: {} }),
  },
  workspaces: {
    getGitStatus: async ({ workspace }: { workspace: string }) => {
      captured.gitStatusWorkspaces.push(workspace);
      return {
        repo: true,
        git: true,
        branch: workspace.includes("wt-feat") ? "blitz/wt-feat" : "main",
        changed: 0,
        remote: false,
        upstream: "",
        ahead: 0,
        behind: 0,
        operation: 0,
        conflicts: [],
        merging: "",
      };
    },
    listAgents: async () => ({ agents: [] }),
  },
  config: {
    getOrgSync: async () => ({ state: "", error: "", pairs: [], failed: false }),
    listPersonalities: async () => ({ personalities: [] }),
  },
}));

vi.mock("./state", async (orig) => {
  const { defaultPrefs } = await import("./prefs");
  const ws = { dir: "/repo", name: "repo", open: true, color: "blue" };
  const app = {
    prefs: { ...defaultPrefs, active: "/repo", workspaces: [ws], files: true, advanced: true },
    loaded: true,
    update: () => {},
    theme: "light" as const,
    activity: {},
    setActivity: () => {},
    prefsError: "",
    registerStop: () => {},
    stop: async () => {},
  };
  return { ...(await orig<typeof import("./state")>()), useApp: () => app, useAdvanced: () => true };
});

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let Workspace: typeof import("./Workspace").Workspace;
let effectiveWorkspaceDir: typeof import("./Workspace").effectiveWorkspaceDir;
let StatusBar: typeof import("./StatusBar").StatusBar;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let forgetStatus: typeof import("./status").forgetStatus;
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
    "KeyboardEvent",
    "CustomEvent",
    "getComputedStyle",
  ]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ Workspace, effectiveWorkspaceDir } = await import("./Workspace"));
  ({ StatusBar } = await import("./StatusBar"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ forgetStatus } = await import("./status"));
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
  forgetStatus("/repo");
  captured.filesShelfDir = "";
  captured.editorDir = "";
  captured.changesDir = "";
  captured.terminalDir = "";
  captured.gitStatusWorkspaces.length = 0;
  captured.emitSession = null;
  captured.openFile = null;
  captured.openChanges = null;
});

describe("effectiveWorkspaceDir (DESK-07, DSK-112)", () => {
  it.each([
    ["no active session", "/repo", undefined, "/repo"],
    ["main checkout session", "/repo", { worktreePath: "" }, "/repo"],
    ["worktree session", "/repo", { worktreePath: "/repo/.blitz/worktrees/wt-1" }, "/repo/.blitz/worktrees/wt-1"],
  ])("%s", (_name, wsDir, session, want) => {
    expect(effectiveWorkspaceDir(wsDir, session)).toBe(want);
  });
});

describe("Workspace & StatusBar effectiveDir scoping (DESK-07, DSK-112)", () => {
  it("scopes FilesShelf, EditorPane, ChangesDrawer, TerminalDrawer, and StatusBar to active worktreePath and back", async () => {
    const ws = { dir: "/repo", name: "repo", open: true, color: "blue" };
    const mainSess = create(SessionInfoSchema, { id: "s-main", workspace: "/repo" });
    const wtPath = "/repo/.blitz/worktrees/wt-feat";
    const wtSess = create(SessionInfoSchema, {
      id: "s-wt",
      workspace: wtPath,
      worktree: "wt-feat",
      worktreePath: wtPath,
      worktreeBranch: "blitz/wt-feat",
    });

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    await act(async () => {
      root!.render(
        <SnackbarProvider>
          <Workspace
            ws={ws}
            visible={true}
            onOpenWorkspace={() => {}}
            onCloseWorkspace={() => {}}
            onSettings={() => {}}
            onSearch={() => {}}
          />
          <StatusBar serviceUp={true} version="1.0.0" onWorkspaceSettings={() => {}} />
        </SnackbarProvider>,
      );
      await new Promise<void>((r) => setTimeout(r, 20));
    });

    // Initially scoped to ws.dir.
    expect(captured.filesShelfDir).toBe("/repo");
    expect(captured.terminalDir).toBe("/repo");
    await act(async () => {
      captured.openChanges?.();
      captured.openFile?.("README.md");
      await new Promise<void>((r) => setTimeout(r, 20));
    });
    expect(captured.changesDir).toBe("/repo");
    await vi.waitFor(() => expect(captured.editorDir).toBe("/repo"));
    await vi.waitFor(() => expect(host!.querySelector(".sb-branch")?.textContent).toBe("main"));

    // Selecting a worktree session switches FilesShelf, EditorPane, ChangesDrawer, TerminalDrawer, and StatusBar to worktreePath.
    await act(async () => {
      captured.emitSession?.(wtSess);
      await new Promise<void>((r) => setTimeout(r, 20));
    });
    expect(captured.filesShelfDir).toBe(wtPath);
    expect(captured.terminalDir).toBe(wtPath);
    expect(captured.changesDir).toBe(wtPath);
    await act(async () => {
      captured.openFile?.("worktree.go");
      await new Promise<void>((r) => setTimeout(r, 20));
    });
    await vi.waitFor(() => expect(captured.editorDir).toBe(wtPath));
    await vi.waitFor(() => expect(host!.querySelector(".sb-branch")?.textContent).toBe("blitz/wt-feat"));
    expect(captured.gitStatusWorkspaces).toContain(wtPath);

    // Switching back to main checkout session reverts every pane and StatusBar to ws.dir.
    await act(async () => {
      captured.emitSession?.(mainSess);
      await new Promise<void>((r) => setTimeout(r, 20));
    });
    expect(captured.filesShelfDir).toBe("/repo");
    expect(captured.terminalDir).toBe("/repo");
    expect(captured.changesDir).toBe("/repo");
    await vi.waitFor(() => expect(captured.editorDir).toBe("/repo"));
    await vi.waitFor(() => expect(host!.querySelector(".sb-branch")?.textContent).toBe("main"));
  });
});
