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

// Implements: DESK-12, DSK-126, PLG-55
import { create } from "@bufbuild/protobuf";
import { createRouterTransport } from "@connectrpc/connect";
import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { ConfigService, InstalledPluginSchema, PluginMarketplaceEntrySchema, PluginMarketplaceSchema } from "./gen/blitz/v1/config_pb";
import { PluginCLICommandSchema, PluginCLISchema, PluginReviewSchema } from "./gen/blitz/v1/workspace_pb";

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");

let setTransport: typeof import("./api").setTransport;
let PluginSettings: typeof import("./PluginSettings").PluginSettings;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let createRoot: typeof import("react-dom/client").createRoot;

const domGlobalNames = [
  "window", "document", "navigator", "Node", "Element", "HTMLElement",
  "HTMLButtonElement", "HTMLInputElement", "Text", "DocumentFragment",
  "MutationObserver", "ResizeObserver", "Event", "MouseEvent",
  "KeyboardEvent", "FocusEvent", "CustomEvent", "getComputedStyle",
] as const;

function stubDomGlobals(target: Window) {
  const w = target as unknown as Record<string, unknown>;
  for (const name of domGlobalNames) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(target) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("cancelAnimationFrame", (id: number) => clearTimeout(id));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
}

beforeAll(async () => {
  stubDomGlobals(win);
  ({ setTransport } = await import("./api"));
  ({ PluginSettings } = await import("./PluginSettings"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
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

function setInputValue(el: HTMLInputElement, val: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, val);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function clickAndFlush(el: HTMLElement, delayMs = 20) {
  await act(async () => {
    el.click();
    await new Promise<void>((r) => setTimeout(r, delayMs));
  });
}

function findButton(scope: ParentNode, text: string): HTMLButtonElement {
  const btn = [...scope.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(text));
  expect(btn).toBeDefined();
  return btn!;
}

async function renderSettings(): Promise<HTMLDivElement> {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <SnackbarProvider>
        <PluginSettings />
      </SnackbarProvider>,
    );
    await new Promise<void>((r) => setTimeout(r, 30));
  });
  return host;
}

const fixtureText = (s: string) => s;

function makeCLI() {
  return create(PluginCLISchema, {
    protocol: "blitz-plugin-cli/v1",
    runtime: "python",
    entrypoint: "cli/main.py",
    python: ">=3.11",
    dependencies: ["pyyaml>=6.0"],
    timeout: "60s",
    commands: [
      create(PluginCLICommandSchema, {
        name: "init",
        summary: "Bootstrap workspace skills",
        usage: "init [--stack go|py]",
        writesWorkspace: true,
        writeScope: [".agents/**"],
        network: false,
        reloadWorkspace: true,
      }),
    ],
  });
}

function makeInitialPlugins() {
  return [
    create(InstalledPluginSchema, {
      name: "harness-kit",
      version: "1.2.0",
      description: fixtureText("Bootstrap project skills"),
      source: "harness-kit@official",
      dir: "/home/me/.blitz/plugins/harness-kit",
      hash: "sha256:aaaa1111",
      enabled: true,
      trusted: true,
      hashChanged: false,
      hasSymlink: false,
      reviewWrites: true,
      allowAgentTools: false,
      runsCode: true,
      skills: ["scaffold"],
      commands: ["check"],
      agents: ["auditor"],
      hooks: ["PreToolUse"],
      mcpServers: ["docs"],
      cli: makeCLI(),
    }),
    create(InstalledPluginSchema, {
      name: "go-helper",
      version: "0.3.0",
      description: fixtureText("Go generator"),
      source: "/tmp/go-helper",
      dir: "/home/me/.blitz/plugins/go-helper",
      hash: "sha256:bbbb2222",
      enabled: true,
      trusted: false,
      hashChanged: true,
      hasSymlink: false,
      reviewWrites: true,
      allowAgentTools: false,
      runsCode: true,
      cli: makeCLI(),
    }),
  ];
}

function makeInitialMarketplaces() {
  return [
    create(PluginMarketplaceSchema, {
      name: "official",
      url: "https://plugins.blitz.dev/marketplace.toml",
      plugins: [
        create(PluginMarketplaceEntrySchema, {
          name: "sql-lint",
          version: "0.9.0",
          description: fixtureText("Lint SQL"),
          source: "https://plugins.blitz.dev/sql-lint.zip",
          hash: "sha256:cccc3333",
        }),
      ],
    }),
  ];
}

function buildPluginReview(p: ReturnType<typeof makeInitialPlugins>[number]) {
  return create(PluginReviewSchema, {
    name: p.name, version: p.version, description: p.description, source: p.source, dir: p.dir,
    hash: p.hash, trusted: p.trusted, hashChanged: p.hashChanged, hasSymlink: p.hasSymlink,
    runsCode: p.runsCode, reviewWrites: p.reviewWrites, allowAgentTools: p.allowAgentTools, cli: p.cli,
  });
}

function installFullSettingsTransport() {
  const calls: string[] = [];
  let plugins = makeInitialPlugins();
  let marketplaces = makeInitialMarketplaces();

  const handlers = {
    listInstalledPlugins: () => ({ plugins, orgPluginsOff: false, marketplaces }),
    listPluginMarketplaces: () => ({ marketplaces }),
    setPluginEnabled: ({ name, enabled }: { name: string; enabled: boolean }) => {
      calls.push(`enable:${name}:${enabled}`);
      plugins = plugins.map((p) => (p.name === name ? { ...p, enabled } : p));
      return { plugin: plugins.find((p) => p.name === name) };
    },
    setPluginPreferences: ({ name, reviewWrites, allowAgentTools }: { name: string; reviewWrites?: boolean; allowAgentTools?: boolean }) => {
      calls.push(`prefs:${name}:${reviewWrites ?? ""}:${allowAgentTools ?? ""}`);
      plugins = plugins.map((p) =>
        p.name === name ? { ...p, reviewWrites: reviewWrites ?? p.reviewWrites, allowAgentTools: allowAgentTools ?? p.allowAgentTools } : p,
      );
      return { plugin: plugins.find((p) => p.name === name) };
    },
    getPluginReview: ({ name }: { name: string }) => {
      calls.push(`review:${name}`);
      return { review: buildPluginReview(plugins.find((x) => x.name === name)!) };
    },
    trustPlugin: ({ name, hash }: { name: string; hash: string }) => {
      calls.push(`trust:${name}:${hash}`);
      plugins = plugins.map((p) => (p.name === name ? { ...p, trusted: true, hashChanged: false } : p));
      return {};
    },
    revokePluginTrust: ({ name }: { name: string }) => {
      calls.push(`revoke:${name}`);
      plugins = plugins.map((p) => (p.name === name ? { ...p, trusted: false, allowAgentTools: false } : p));
      return {};
    },
    updatePlugins: ({ names }: { names: string[] }) => {
      calls.push(`update:${names.join(",")}`);
      return { updated: [], available: [], upToDate: names, problems: [] };
    },
    removePlugin: ({ name }: { name: string }) => {
      calls.push(`remove:${name}`);
      plugins = plugins.filter((p) => p.name !== name);
      return {};
    },
    installPlugin: ({ source, confirm, expectedHash }: { source: string; confirm: boolean; expectedHash: string }) => {
      calls.push(`install:${source}:${confirm}:${expectedHash}`);
      const rev = create(PluginReviewSchema, {
        name: "sql-lint", version: "0.9.0", description: fixtureText("Lint SQL"), source, hash: "sha256:cccc3333", runsCode: true, cli: makeCLI(),
      });
      if (!confirm) return { needsConfirm: true, review: rev, orgPluginsOff: false };
      const added = create(InstalledPluginSchema, {
        name: "sql-lint", version: "0.9.0", source, hash: "sha256:cccc3333", enabled: true, reviewWrites: true,
      });
      plugins = [...plugins, added];
      return { needsConfirm: false, review: rev, plugin: added, orgPluginsOff: false };
    },
    addPluginMarketplace: ({ url }: { url: string }) => {
      calls.push(`addMarket:${url}`);
      const added = create(PluginMarketplaceSchema, { name: "team", url, plugins: [] });
      marketplaces = [...marketplaces, added];
      return { marketplace: added };
    },
    removePluginMarketplace: ({ name }: { name: string }) => {
      calls.push(`rmMarket:${name}`);
      marketplaces = marketplaces.filter((m) => m.name !== name);
      return {};
    },
  };

  setTransport(createRouterTransport(({ service }) => service(ConfigService, handlers)));
  return calls;
}

function installEdgeCaseTransport() {
  const plugins = [
    create(InstalledPluginSchema, { name: "skills-only", version: "1.0.0", hash: "sha256:no-cli", enabled: true, cli: undefined }),
    create(InstalledPluginSchema, { name: "empty-cmds", version: "1.0.0", hash: "sha256:empty-cmds", enabled: true, cli: create(PluginCLISchema, { runtime: "go", commands: [] }) }),
  ];
  const handlers = {
    listInstalledPlugins: () => ({ plugins, orgPluginsOff: false, marketplaces: [] }),
    listPluginMarketplaces: () => ({ marketplaces: [] }),
    getPluginReview: () => ({ review: undefined }),
    installPlugin: () => ({ needsConfirm: true, review: undefined, orgPluginsOff: false }),
  };
  setTransport(createRouterTransport(({ service }) => service(ConfigService, handlers)));
}

describe("PluginSettings (DESK-12, DSK-126, PLG-55)", () => {
  it("lists installed plugins, toggles enabled/prefs, expands details, reviews & trusts, installs two-phase, and manages marketplaces", async () => {
    const calls = installFullSettingsTransport();
    const rootEl = await renderSettings();

    for (const expected of ["harness-kit", "Trusted", "Changed since trusted", "CLI", "Skills (1)", "Commands (1)", "Agents (1)", "Hooks (1)", "MCP (1)"]) {
      expect(rootEl.textContent).toContain(expected);
    }

    await clickAndFlush(findButton(rootEl, "Details"), 0);
    expect(rootEl.textContent).toContain("sha256:aaaa1111");
    expect(rootEl.textContent).toContain("init [--stack go|py]");

    const agentSwitches = [...rootEl.querySelectorAll<HTMLInputElement>('input[aria-label="Allow agents to invoke CLI commands"]')];
    expect(agentSwitches).toHaveLength(2);
    expect(agentSwitches[0].disabled).toBe(false);
    expect(agentSwitches[1].disabled).toBe(true);

    await clickAndFlush(agentSwitches[0]);
    expect(calls).toContain("prefs:harness-kit::true");

    const reviewSwitches = [...rootEl.querySelectorAll<HTMLInputElement>('input[aria-label="Review diff before applying workspace writes"]')];
    await clickAndFlush(reviewSwitches[0]);
    expect(calls).toContain("prefs:harness-kit:false:");

    await clickAndFlush(rootEl.querySelector<HTMLInputElement>('input[aria-label="Enable harness-kit"]')!);
    expect(calls).toContain("enable:harness-kit:false");

    await clickAndFlush(findButton(rootEl, "Review & Trust"));
    expect(calls).toContain("review:go-helper");
    await clickAndFlush(findButton(document.body.querySelector('[role="dialog"]')!, "Trust plugin"));
    expect(calls).toContain("trust:go-helper:sha256:bbbb2222");

    await clickAndFlush(findButton(rootEl, "Revoke trust"));
    expect(calls).toContain("revoke:harness-kit");

    const sourceInput = rootEl.querySelector<HTMLInputElement>('input[placeholder*="name@marketplace"]')!;
    await act(async () => setInputValue(sourceInput, "sql-lint@official"));
    await clickAndFlush(findButton(rootEl, "Preview & install"));
    expect(calls).toContain("install:sql-lint@official:false:");
    await clickAndFlush(findButton(document.body.querySelector('[role="dialog"]')!, "Install plugin"));
    expect(calls).toContain("install:sql-lint@official:true:sha256:cccc3333");

    const marketInput = rootEl.querySelector<HTMLInputElement>('input[placeholder*="marketplace.toml"]')!;
    await act(async () => setInputValue(marketInput, "https://team.example.com/marketplace.toml"));
    await clickAndFlush(findButton(rootEl, "Add marketplace"));
    expect(calls).toContain("addMarket:https://team.example.com/marketplace.toml");

    await clickAndFlush(rootEl.querySelector<HTMLButtonElement>('button[aria-label="Remove marketplace official"]')!);
    expect(calls).toContain("rmMarket:official");

    await clickAndFlush(findButton(rootEl, "Update all"));
    expect(calls).toContain("update:");

    await clickAndFlush(rootEl.querySelector<HTMLButtonElement>('button[aria-label="Remove go-helper"]')!);
    expect(calls).toContain("remove:go-helper");
  });

  it("renders organization policy warning banner and disables installs when orgPluginsOff is true (PLG-48)", async () => {
    const handlers = {
      listInstalledPlugins: () => ({ plugins: [], orgPluginsOff: true, marketplaces: [] }),
      listPluginMarketplaces: () => ({ marketplaces: [] }),
    };
    setTransport(createRouterTransport(({ service }) => service(ConfigService, handlers)));
    const rootEl = await renderSettings();

    expect(rootEl.textContent).toContain("Your organization's policy disables personal plugins.");
    const sourceInput = rootEl.querySelector<HTMLInputElement>('input[placeholder*="name@marketplace"]')!;
    expect(sourceInput.disabled).toBe(true);
  });

  it("handles plugins with undefined cli, empty commands, and undefined review responses cleanly", async () => {
    installEdgeCaseTransport();
    const rootEl = await renderSettings();

    expect(rootEl.textContent).toContain("skills-only");
    expect(rootEl.textContent).toContain("empty-cmds");

    const detailBtns = [...rootEl.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.includes("Details"));
    expect(detailBtns).toHaveLength(2);
    for (const btn of detailBtns) await clickAndFlush(btn, 0);
    expect(rootEl.textContent).toContain("sha256:no-cli");
    expect(rootEl.textContent).toContain("sha256:empty-cmds");

    await clickAndFlush(findButton(rootEl, "Review & Trust"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    const sourceInput = rootEl.querySelector<HTMLInputElement>('input[placeholder*="name@marketplace"]')!;
    await act(async () => setInputValue(sourceInput, "some-plugin"));
    await clickAndFlush(findButton(rootEl, "Preview & install"));
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });
});
