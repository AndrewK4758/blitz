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

// Implements: DESK-12, DSK-126, DSK-127, DSK-128, PLG-55

import { Code, ConnectError, type ServiceImpl } from "@connectrpc/connect";
import type { ConfigService } from "../gen/blitz/v1/config_pb";
import type { WorkspaceService } from "../gen/blitz/v1/workspace_pb";
import { fakeInvalid, fakeParam, now } from "./fakeHelpers";

interface FakeCLICommand {
  name: string;
  summary: string;
  usage: string;
  writesWorkspace: boolean;
  writeScope: string[];
  network: boolean;
  reloadWorkspace: boolean;
}

interface FakeCLI {
  protocol: string;
  runtime: string;
  entrypoint: string;
  python: string;
  dependencies: string[];
  binary: string;
  source: string;
  timeout: string;
  commands: FakeCLICommand[];
}

interface FakePluginRecord {
  name: string;
  version: string;
  description: string;
  author: string;
  homepage: string;
  source: string;
  dir: string;
  hash: string;
  enabled: boolean;
  trusted: boolean;
  hashChanged: boolean;
  hasSymlink: boolean;
  reviewWrites: boolean;
  allowAgentTools: boolean;
  runsCode: boolean;
  skills: string[];
  commands: string[];
  agents: string[];
  hooks: string[];
  mcpServers: string[];
  summary: string[];
  cli?: FakeCLI;
  problem: string;
}

interface FakeMarketplaceEntry {
  name: string;
  version: string;
  description: string;
  source: string;
  hash: string;
}

interface FakeMarketplaceRecord {
  name: string;
  url: string;
  plugins: FakeMarketplaceEntry[];
}

const initialPlugins: FakePluginRecord[] = [
  {
    name: "harness-kit",
    version: "1.2.0",
    description: "Bootstrap project skills, scripts, and checks",
    author: "Blitz Team",
    homepage: "https://blitz.dev/plugins/harness-kit",
    source: "harness-kit@official",
    dir: "~/.blitz/plugins/harness-kit",
    hash: "sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90",
    enabled: true,
    trusted: true,
    hashChanged: false,
    hasSymlink: false,
    reviewWrites: true,
    allowAgentTools: false,
    runsCode: true,
    skills: ["scaffold-skill"],
    commands: ["harness-check"],
    agents: [],
    hooks: [],
    mcpServers: [],
    summary: ["Python micro-CLI (cli/main.py): init, doctor", "1 skill: scaffold-skill"],
    cli: {
      protocol: "blitz-plugin-cli/v1",
      runtime: "python",
      entrypoint: "cli/main.py",
      python: ">=3.11",
      dependencies: ["pyyaml>=6.0"],
      binary: "",
      source: "",
      timeout: "60s",
      commands: [
        {
          name: "init",
          summary: "Bootstrap .agents/skills and helper scripts",
          usage: "init [--stack go|py]",
          writesWorkspace: true,
          writeScope: [".agents/**"],
          network: false,
          reloadWorkspace: true,
        },
        {
          name: "doctor",
          summary: "Validate workspace harness conventions",
          usage: "doctor",
          writesWorkspace: false,
          writeScope: [],
          network: false,
          reloadWorkspace: false,
        },
      ],
    },
    problem: "",
  },
  {
    name: "go-scaffold",
    version: "0.4.0",
    description: "Generate Go service templates and Makefiles",
    author: "Community",
    homepage: "https://example.com/go-scaffold",
    source: "https://github.com/example/go-scaffold.git",
    dir: "~/.blitz/plugins/go-scaffold",
    hash: "sha256:9f8e7d6c5b4a392817160504030201ff9f8e7d6c5b4a392817160504030201ff",
    enabled: true,
    trusted: false,
    hashChanged: false,
    hasSymlink: false,
    reviewWrites: true,
    allowAgentTools: false,
    runsCode: true,
    skills: [],
    commands: [],
    agents: ["go-architect"],
    hooks: [],
    mcpServers: [],
    summary: ["Go micro-CLI (bin/{os}-{arch}/go-scaffold): service"],
    cli: {
      protocol: "blitz-plugin-cli/v1",
      runtime: "go",
      entrypoint: "",
      python: "",
      dependencies: [],
      binary: "bin/{os}-{arch}/go-scaffold",
      source: "cmd/go-scaffold",
      timeout: "60s",
      commands: [
        {
          name: "service",
          summary: "Scaffold a new Go microservice package",
          usage: "service <name>",
          writesWorkspace: true,
          writeScope: ["services/**"],
          network: false,
          reloadWorkspace: false,
        },
      ],
    },
    problem: "",
  },
];

const initialMarketplaces: FakeMarketplaceRecord[] = [
  {
    name: "official",
    url: "https://plugins.blitz.dev/marketplace.toml",
    plugins: [
      {
        name: "harness-kit",
        version: "1.2.0",
        description: "Bootstrap project skills, scripts, and checks",
        source: "https://plugins.blitz.dev/harness-kit-1.2.0.zip",
        hash: "sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90",
      },
      {
        name: "sql-lint",
        version: "0.9.1",
        description: "Lint SQL migrations and generate schema docs",
        source: "https://plugins.blitz.dev/sql-lint-0.9.1.zip",
        hash: "sha256:11223344556677889900aabbccddeeff11223344556677889900aabbccddeeff",
      },
    ],
  },
];

const fakePlugins: FakePluginRecord[] = initialPlugins.map((p) => ({ ...p }));
const fakeMarketplaces: FakeMarketplaceRecord[] = initialMarketplaces.map((m) => ({ ...m, plugins: m.plugins.map((e) => ({ ...e })) }));
const stagedRuns = new Map<string, { plugin: string; command: string; changedFiles: string[]; deletedFiles: string[]; reloadedSummary: string }>();

const orgPluginsOff = () => !!fakeParam("orgpluginsoff");

function toReview(p: FakePluginRecord) {
  return {
    name: p.name,
    version: p.version,
    description: p.description,
    author: p.author,
    homepage: p.homepage,
    dir: p.dir,
    source: p.source,
    hash: p.hash,
    trusted: p.trusted,
    hashChanged: p.hashChanged,
    hasSymlink: p.hasSymlink,
    runsCode: p.runsCode,
    reviewWrites: p.reviewWrites,
    allowAgentTools: p.allowAgentTools,
    summary: p.summary,
    cli: p.cli,
    skills: p.skills,
    commands: p.commands,
    agents: p.agents,
    hooks: p.hooks,
    mcpServers: p.mcpServers,
  };
}

function toInstalled(p: FakePluginRecord) {
  return {
    ...toReview(p),
    enabled: p.enabled,
    installed: now(),
    problem: p.problem,
  };
}

function findPlugin(name: string): FakePluginRecord {
  const p = fakePlugins.find((x) => x.name === name);
  if (!p) throw new ConnectError(`plugin "${name}" not found`, Code.NotFound);
  return p;
}

function previewRecordForSource(source: string): FakePluginRecord {
  const clean = source.trim();
  const base = clean.split("@")[0].split("/").pop()?.replace(/\.(zip|git)$/i, "") || "custom-plugin";
  return {
    name: base,
    version: "1.0.0",
    description: `Installed from ${clean}`,
    author: "Community",
    homepage: "",
    source: clean,
    dir: `~/.blitz/plugins/${base}`,
    hash: `sha256:${base.padEnd(16, "0")}abcdef1234567890abcdef1234567890abcdef12`,
    enabled: true,
    trusted: false,
    hashChanged: false,
    hasSymlink: false,
    reviewWrites: true,
    allowAgentTools: false,
    runsCode: true,
    skills: [`${base}-guide`],
    commands: [],
    agents: [],
    hooks: [],
    mcpServers: [],
    summary: [`Python micro-CLI (cli/main.py): run`, `1 skill: ${base}-guide`],
    cli: {
      protocol: "blitz-plugin-cli/v1",
      runtime: "python",
      entrypoint: "cli/main.py",
      python: ">=3.11",
      dependencies: [],
      binary: "",
      source: "",
      timeout: "60s",
      commands: [
        {
          name: "run",
          summary: `Run ${base}`,
          usage: "run",
          writesWorkspace: false,
          writeScope: [],
          network: false,
          reloadWorkspace: false,
        },
      ],
    },
    problem: "",
  };
}

/** Fake ConnectRPC ConfigService handlers for global plugin management. */
export function fakeConfigPluginHandlers(): Partial<ServiceImpl<typeof ConfigService>> {
  return {
    listInstalledPlugins: () => ({
      plugins: fakePlugins.map(toInstalled),
      orgPluginsOff: orgPluginsOff(),
      marketplaces: fakeMarketplaces,
    }),
    installPlugin: ({ source, confirm, expectedHash }) => {
      if (orgPluginsOff()) throw new ConnectError("personal plugins are disabled by organization policy", Code.PermissionDenied);
      if (!source.trim()) throw fakeInvalid("source is required");
      const preview = previewRecordForSource(source);
      if (!confirm) {
        return { needsConfirm: true, review: toReview(preview), orgPluginsOff: false };
      }
      if (expectedHash && expectedHash !== preview.hash) {
        throw new ConnectError("plugin content changed since preview", Code.FailedPrecondition);
      }
      const idx = fakePlugins.findIndex((p) => p.name === preview.name);
      if (idx >= 0) fakePlugins[idx] = preview;
      else fakePlugins.push(preview);
      return { needsConfirm: false, review: toReview(preview), plugin: toInstalled(preview), orgPluginsOff: false };
    },
    updatePlugins: ({ names }) => {
      const targets = names.length ? fakePlugins.filter((p) => names.includes(p.name)) : fakePlugins;
      return { updated: [], available: [], upToDate: targets.map((p) => p.name), problems: [] };
    },
    setPluginEnabled: ({ name, enabled }) => {
      const p = findPlugin(name);
      p.enabled = enabled;
      return { plugin: toInstalled(p) };
    },
    removePlugin: ({ name }) => {
      const idx = fakePlugins.findIndex((p) => p.name === name);
      if (idx < 0) throw new ConnectError(`plugin "${name}" not found`, Code.NotFound);
      fakePlugins.splice(idx, 1);
      return {};
    },
    setPluginPreferences: ({ name, reviewWrites, allowAgentTools }) => {
      const p = findPlugin(name);
      if (reviewWrites !== undefined) p.reviewWrites = reviewWrites;
      if (allowAgentTools !== undefined) {
        if (allowAgentTools && (!p.trusted || p.hashChanged || p.hasSymlink)) {
          throw new ConnectError("plugin must be trusted before enabling allow_agent_tools", Code.FailedPrecondition);
        }
        p.allowAgentTools = allowAgentTools;
      }
      return { plugin: toInstalled(p) };
    },
    getPluginReview: ({ name }) => ({ review: toReview(findPlugin(name)) }),
    trustPlugin: ({ name, hash }) => {
      const p = findPlugin(name);
      if (p.hasSymlink) throw new ConnectError("plugin contains symlinks", Code.FailedPrecondition);
      if (hash && hash !== p.hash) throw new ConnectError("plugin hash mismatch", Code.FailedPrecondition);
      p.trusted = true;
      p.hashChanged = false;
      return { review: toReview(p) };
    },
    revokePluginTrust: ({ name }) => {
      const p = findPlugin(name);
      p.trusted = false;
      p.allowAgentTools = false;
      return {};
    },
    listPluginMarketplaces: () => ({ marketplaces: fakeMarketplaces }),
    addPluginMarketplace: ({ url }) => {
      const clean = url.trim();
      if (!clean) throw fakeInvalid("marketplace URL is required");
      const name = clean.replace(/^https?:\/\//, "").split(/[/.]/)[0] || "custom";
      const rec: FakeMarketplaceRecord = {
        name,
        url: clean,
        plugins: [
          {
            name: `${name}-helper`,
            version: "0.1.0",
            description: `Sample plugin from ${name}`,
            source: `${clean}#helper`,
            hash: "sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
          },
        ],
      };
      const idx = fakeMarketplaces.findIndex((m) => m.name === name);
      if (idx >= 0) fakeMarketplaces[idx] = rec;
      else fakeMarketplaces.push(rec);
      return { marketplace: rec };
    },
    removePluginMarketplace: ({ name }) => {
      const idx = fakeMarketplaces.findIndex((m) => m.name === name);
      if (idx < 0) throw new ConnectError(`marketplace "${name}" not found`, Code.NotFound);
      fakeMarketplaces.splice(idx, 1);
      return {};
    },
  };
}

/** Fake ConnectRPC WorkspaceService handlers for workspace plugin listing and execution. */
export function fakeWorkspacePluginHandlers(): Partial<ServiceImpl<typeof WorkspaceService>> {
  return {
    listWorkspacePlugins: () => ({
      plugins: orgPluginsOff() ? [] : fakePlugins.filter((p) => p.enabled).map(toReview),
      orgPluginsOff: orgPluginsOff(),
    }),
    runPluginCommand: ({ plugin, command }) => {
      const p = findPlugin(plugin);
      if (!p.cli) throw new ConnectError(`plugin "${plugin}" has no micro-CLI`, Code.FailedPrecondition);
      const cmd = p.cli.commands.find((c) => c.name === command);
      if (!cmd) throw new ConnectError(`unknown command "${command}" for plugin "${plugin}"`, Code.NotFound);
      if (!p.trusted || p.hashChanged || p.hasSymlink) {
        return {
          plugin: p.name,
          command: cmd.name,
          exitCode: 0,
          stdout: "",
          stderr: "",
          timedOut: false,
          sandbox: "",
          status: "",
          message: "",
          artifacts: [],
          nextPrompt: "",
          needsTrust: true,
          review: toReview(p),
          staged: false,
          applyToken: "",
          diff: "",
          changedFiles: [],
          deletedFiles: [],
          reloadedSummary: "",
        };
      }
      if (cmd.writesWorkspace && p.reviewWrites) {
        const token = `tok-${p.name}-${cmd.name}-${Date.now()}`;
        const changedFiles = [".agents/skills/scaffold/SKILL.md"];
        const reloadedSummary = cmd.reloadWorkspace ? "1 skill reloaded" : "";
        stagedRuns.set(token, { plugin: p.name, command: cmd.name, changedFiles, deletedFiles: [], reloadedSummary });
        const diff = [
          "diff --git a/.agents/skills/scaffold/SKILL.md b/.agents/skills/scaffold/SKILL.md",
          "new file mode 100644",
          "--- /dev/null",
          "+++ b/.agents/skills/scaffold/SKILL.md",
          "@@ -0,0 +1,3 @@",
          "+# Scaffold Skill",
          "+",
          "+Bootstrapped by plugin micro-CLI.",
        ].join("\n");
        return {
          plugin: p.name,
          command: cmd.name,
          exitCode: 0,
          stdout: `Prepared workspace bootstrap for ${p.name} ${cmd.name}.\n`,
          stderr: "",
          timedOut: false,
          sandbox: "seatbelt",
          status: "ok",
          message: `Staged 1 file from ${p.name} ${cmd.name}.`,
          artifacts: changedFiles,
          nextPrompt: "Review the newly scaffolded skill in .agents/skills/scaffold/SKILL.md and customize it for this repo.",
          needsTrust: false,
          staged: true,
          applyToken: token,
          diff,
          changedFiles,
          deletedFiles: [],
          reloadedSummary: "",
        };
      }
      return {
        plugin: p.name,
        command: cmd.name,
        exitCode: 0,
        stdout: `${p.name} ${cmd.name}: ok\n`,
        stderr: "",
        timedOut: false,
        sandbox: "seatbelt",
        status: "ok",
        message: `${p.name} ${cmd.name} completed.`,
        artifacts: [],
        nextPrompt: "",
        needsTrust: false,
        staged: false,
        applyToken: "",
        diff: "",
        changedFiles: cmd.writesWorkspace ? [".agents/skills/scaffold/SKILL.md"] : [],
        deletedFiles: [],
        reloadedSummary: cmd.writesWorkspace && cmd.reloadWorkspace ? "1 skill reloaded" : "",
      };
    },
    applyPluginChanges: ({ applyToken, confirm }) => {
      const staged = stagedRuns.get(applyToken);
      if (!staged) throw new ConnectError("staged plugin changes expired", Code.NotFound);
      stagedRuns.delete(applyToken);
      if (!confirm) {
        return { applied: false, changedFiles: [], deletedFiles: [], reloadedSummary: "" };
      }
      return {
        applied: true,
        changedFiles: staged.changedFiles,
        deletedFiles: staged.deletedFiles,
        reloadedSummary: staged.reloadedSummary,
      };
    },
  };
}
