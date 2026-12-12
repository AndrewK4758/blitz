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

// Implements: DESK-12, DSK-127
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { PluginCLICommandSchema, PluginCLISchema, WorkspacePluginSchema } from "./gen/blitz/v1/workspace_pb";
import { formatPluginHelp, formatPluginList, pluginCompletionAt, pluginOptions, splitPluginArgs } from "./pluginComplete";

const samplePlugins = [
  create(WorkspacePluginSchema, {
    name: "harness-kit",
    version: "1.2.0",
    description: "Bootstrap project skills",
    hash: "sha256:aaaa",
    trusted: true,
    cli: create(PluginCLISchema, {
      runtime: "python",
      entrypoint: "cli/main.py",
      commands: [
        create(PluginCLICommandSchema, { name: "init", summary: "Bootstrap workspace", usage: "init [--stack go]", writesWorkspace: true, reloadWorkspace: true }),
        create(PluginCLICommandSchema, { name: "doctor", summary: "Check conventions", usage: "doctor" }),
      ],
    }),
  }),
  create(WorkspacePluginSchema, {
    name: "notes-only",
    version: "0.1.0",
    description: "Docs plugin without CLI",
    trusted: false,
  }),
];

describe("pluginComplete (DESK-12, DSK-127)", () => {
  it.each([
    { raw: "", want: [] },
    { raw: "list", want: ["list"] },
    { raw: 'harness-kit init --msg "hello world" --flag', want: ["harness-kit", "init", "--msg", "hello world", "--flag"] },
    { raw: "harness-kit init 'single quoted'", want: ["harness-kit", "init", "single quoted"] },
  ])("splits args %j", ({ raw, want }) => {
    expect(splitPluginArgs(raw)).toEqual(want);
  });

  it.each([
    { draft: "/plugin", want: null },
    { draft: "/plugin ", want: { stage: "plugin", query: "" } },
    { draft: "/plugin har", want: { stage: "plugin", query: "har" } },
    { draft: "/plugin harness-kit ", want: { stage: "subcommand", plugin: "harness-kit", query: "" } },
    { draft: "/plugin harness-kit in", want: { stage: "subcommand", plugin: "harness-kit", query: "in" } },
    { draft: "/plugin harness-kit init --flag", want: null },
    { draft: "/plugin manage ", want: null },
  ])("detects completion target for %j", ({ draft, want }) => {
    expect(pluginCompletionAt(draft)).toEqual(want);
  });

  it("offers built-in actions and plugin names at stage 1 and declared CLI subcommands at stage 2", () => {
    const stage1 = pluginOptions("/plugin ", samplePlugins);
    expect(stage1.map((o) => o.display)).toEqual(["list", "manage", "harness-kit", "notes-only"]);
    expect(stage1.find((o) => o.display === "harness-kit")?.insert).toBe("/plugin harness-kit ");
    expect(stage1.find((o) => o.display === "notes-only")?.insert).toBe("/plugin notes-only");

    const stage2 = pluginOptions("/plugin harness-kit ", samplePlugins);
    expect(stage2.map((o) => o.display)).toEqual(["init [--stack go]", "doctor", "--help"]);
    expect(stage2[0].insert).toBe("/plugin harness-kit init ");

    const exact = pluginOptions("/plugin harness-kit init", samplePlugins);
    expect(exact).toHaveLength(1);
    expect(exact[0].exact).toBe(true);
  });

  it("formats plugin list and plugin help as Markdown", () => {
    expect(formatPluginList([])).toContain("/plugin manage");
    const listMd = formatPluginList(samplePlugins);
    expect(listMd).toContain("harness-kit");
    expect(listMd).toContain("`init`");
    expect(listMd).toContain("`doctor`");

    const helpMd = formatPluginHelp(samplePlugins[0]);
    expect(helpMd).toContain("sha256:aaaa");
    expect(helpMd).toContain("Writes workspace");
    expect(helpMd).toContain("Reloads workspace");
    expect(formatPluginHelp(samplePlugins[1])).toContain("does not declare a micro-CLI");
  });
});
