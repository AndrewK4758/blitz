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
import { beforeAll, describe, expect, it, vi } from "vitest";
import { config, files, workers, workspaces } from "../api";
import { GitAction } from "../gen/blitz/v1/file_pb";

// ?fake as strict as the service: what the service refuses, the fake
// refuses; what it keeps, the fake gives back. The fake reads its
// switches from the page's address, which the tests give it.
beforeAll(async () => {
  vi.stubGlobal("location", new URL("http://localhost/?fake"));
  (await import("./fake")).installFake();
}, 60_000);

describe("the fake service", () => {
  it("refuses a setting the service doesn't set, and a value not of its type", async () => {
    await expect(config.setConfigValue({ workspace: "", key: "health.enabled", value: "true" })).rejects.toThrow("isn't one of the settings set this way");
    await expect(config.setConfigValue({ workspace: "", key: "workers.policy.max_turns", value: "abc" })).rejects.toThrow("whole number");
  });

  it("puts back the shipped limits when a field is cleared, with no caps", async () => {
    await config.setConfigValue({ workspace: "", key: "workers.policy.max_timeout", value: "3h" });
    await config.setConfigValue({ workspace: "", key: "workers.policy.max_timeout", value: "" });
    await config.setConfigValue({ workspace: "", key: "workers.policy.default_max_turns", value: "" });
    const { policy } = await workers.listAllWorkers({});
    expect(policy?.maxTimeout).toBe("");
    expect(policy?.defaultMaxTurns).toBe(50);
    expect(policy?.maxTurns).toBe(0);
  });

  it("keeps a model's settings and gives them back", async () => {
    const before = await workspaces.getModelSettings({ workspace: "/w", ref: "gemini/gemini-4-argon" });
    expect(before.model?.settings?.temperature).toBeUndefined();
    const r = await workspaces.updateModelSettings({ workspace: "/w", ref: "gemini/gemini-4-argon", changes: [{ key: "temperature", value: "0" }] });
    expect(r.model?.settings?.temperature).toBe(0);
    await expect(workspaces.updateModelSettings({ workspace: "/w", ref: "gemini/gemini-4-argon", changes: [{ key: "temp", value: "1" }] })).rejects.toThrow("unknown setting");
  });

  it("removes a permission rule from its effect's list only", async () => {
    await config.addPermission({ workspace: "", effect: "allow", rule: "shell(make test)" });
    await config.addPermission({ workspace: "", effect: "deny", rule: "shell(make test)" });
    const r = await config.removePermission({ workspace: "", rule: "shell(make test)", effect: "allow" });
    expect(r.removed).toBe(1);
    const left = (await config.describePermissions({ workspace: "" })).rules.filter((x) => x.rule === "shell(make test)");
    expect(left.map((x) => x.effect)).toEqual(["deny"]);
  });

  it("refuses a rule and a guardrail the service refuses", async () => {
    expect((await workspaces.saveRule({ workspace: "/w", previousName: "", rule: { name: "late", when: "after-agent", action: "block", text: "x" } })).problems).toHaveLength(1);
    expect((await workspaces.saveGuardrail({ workspace: "/w", previousName: "", guardrail: { name: "limits", stage: "action", action: "block", text: "x" } })).problems).toEqual(['name "limits" is a built-in guardrail\'s']);
  });

  it("finds a global job to edit, and refuses a negative limit", async () => {
    const { home } = await workers.listAllWorkers({});
    const global = (await workers.listWorkers({ workspace: home })).workers[0];
    const { worker, hash } = await workers.getWorkerSpec({ workspace: home, name: global.name });
    expect(worker?.name).toBe(global.name);
    expect((await workers.updateWorker({ workspace: home, hash, worker: { ...worker!, maxTurns: -1 } })).problems).toEqual(["limits can't be negative"]);
  });

  it("checks a human task's answer against its form", async () => {
    const task = (await workspaces.listHumanTasks({ workspace: "" })).tasks[0];
    const bad = JSON.stringify({ version: "v0.9", action: { name: "approve", surfaceId: task.id, sourceComponentId: "nope", context: {} } });
    await expect(workspaces.answerHumanTask({ workspace: task.workspace, taskId: task.id, actionJson: bad })).rejects.toThrow("isn't one of the form's buttons");
  });

  it("sends the page server's keepalives on a quiet stream", async () => {
    const ctl = new AbortController();
    const got: unknown[] = [];
    for await (const m of workspaces.watchHumanTasks({ workspace: "" }, { signal: ctl.signal })) {
      got.push(m);
      if (got.length === 3) break;
    }
    ctl.abort();
    expect(got.slice(1).some((m) => (m as { tasks: unknown[] }).tasks.length === 0)).toBe(true);
  });

  it("manages workspace external directories, refuses blocked roots, and returns sandbox warnings", async () => {
    const ws = path.posix.join("/w");
    const extra = path.posix.join("/opt", "extra");
    const sb = await workspaces.getSandbox({ workspace: ws });
    expect(sb.warnings).toEqual([]);
    const before = await workspaces.listExternalDirs({ workspace: ws });
    expect(before.dirs.length).toBeGreaterThanOrEqual(1);
    for (const blocked of [path.posix.sep, "C:\\", path.win32.join("C:\\Users\\me", ".ssh")]) {
      await expect(workspaces.addExternalDir({ workspace: ws, path: blocked, mode: 1 })).rejects.toThrow("blocked by sandbox policy");
    }
    await expect(workspaces.updateExternalDir({ workspace: ws, path: before.dirs[0].path, mode: 2 })).rejects.toThrow("global entry is read-only");
    const added = await workspaces.addExternalDir({ workspace: ws, path: extra, mode: 1 });
    expect(added.reopened).toBe(true);
    expect(added.dirs.some((d) => d.path === extra)).toBe(true);
    const updated = await workspaces.updateExternalDir({ workspace: ws, path: extra, mode: 2 });
    expect(updated.dirs.find((d) => d.path === extra)?.mode).toBe(2);
    const removed = await workspaces.removeExternalDir({ workspace: ws, path: extra });
    expect(removed.dirs.some((d) => d.path === extra)).toBe(false);
  });

  it("enforces external root read-only, cross-root move, findFiles bounds, and git path guards in fake FileService", async () => {
    const ws = path.posix.join("/w");
    const roRoot = path.posix.join("/opt", "shared-docs");
    const rwRoot = path.posix.join("/opt", "ext-rw");
    const rootList = await files.listDir({ workspace: ws, path: "" });
    expect(rootList.externalRoots.map((r) => ({ path: r.path, readOnly: r.readOnly }))).toEqual([{ path: roRoot, readOnly: true }]);

    // Default global external root is READ_ONLY across write, folder, and delete operations.
    const roFile = path.posix.join(roRoot, "notes.md");
    await expect(files.writeFile({ workspace: ws, path: roFile, text: "x", version: "" })).rejects.toThrow("read-only");
    await expect(files.createFolder({ workspace: ws, path: path.posix.join(roRoot, "sub") })).rejects.toThrow("read-only");
    await expect(files.deleteFile({ workspace: ws, path: roFile, undoable: false })).rejects.toThrow("read-only");

    // Adding an RW external root propagates live to FileService and stays isolated from primary git and cross-root rename.
    await workspaces.addExternalDir({ workspace: ws, path: rwRoot, mode: 2 });
    const rwFile = path.posix.join(rwRoot, "sub", "note.md");
    const rwBackslash = String.raw`\opt\ext-rw\sub\note.md`.replace(/^\\/, "/opt/ext-rw/sub/note.md");
    const written = await files.writeFile({ workspace: ws, path: rwFile, text: "hello", version: "" });
    expect(written.version).toBeTruthy();
    expect((await files.statFiles({ workspace: ws, paths: [rwFile, rwBackslash] })).versions[rwFile]).toBe(written.version);
    expect((await files.readFile({ workspace: ws, path: rwFile })).readOnly).toBe(false);
    await expect(files.renameFile({ workspace: ws, from: rwFile, to: "moved.md" })).rejects.toThrow("cannot move across workspace roots");
    await expect(files.gitFileAction({ workspace: ws, path: rwFile, action: GitAction.STAGE })).rejects.toThrow("primary workspace");
    await expect(files.getFileHistory({ workspace: ws, path: rwFile })).rejects.toThrow("primary workspace");
    expect((await files.findFiles({ workspace: ws, query: "note", folders: true })).paths).toContain(rwFile);

    await files.deleteFile({ workspace: ws, path: rwFile, undoable: false });
    await workspaces.removeExternalDir({ workspace: ws, path: rwRoot });
    expect((await files.findFiles({ workspace: ws, query: "note" })).paths).not.toContain(rwFile);
  });

  // Implements: DESK-12, DSK-126, DSK-127, DSK-128, PLG-55
  it("handles ConfigService and WorkspaceService plugin RPCs in the fake service", async () => {
    const listed = await config.listInstalledPlugins({});
    expect(listed.plugins.some((p) => p.name === "harness-kit")).toBe(true);
    expect(listed.marketplaces.some((m) => m.name === "official")).toBe(true);

    // Two-phase install preview and confirm.
    const preview = await config.installPlugin({ source: "demo-kit@official", confirm: false, expectedHash: "" });
    expect(preview.needsConfirm).toBe(true);
    expect(preview.review?.name).toBe("demo-kit");
    const installed = await config.installPlugin({ source: "demo-kit@official", confirm: true, expectedHash: preview.review!.hash });
    expect(installed.plugin?.name).toBe("demo-kit");

    // Trust flow and preferences gating.
    await expect(config.setPluginPreferences({ name: "demo-kit", allowAgentTools: true })).rejects.toThrow("trusted");
    const rev = await config.getPluginReview({ name: "demo-kit", workspace: "" });
    await config.trustPlugin({ name: "demo-kit", hash: rev.review!.hash, workspace: "" });
    const prefs = await config.setPluginPreferences({ name: "demo-kit", allowAgentTools: true, reviewWrites: false });
    expect(prefs.plugin?.allowAgentTools).toBe(true);
    expect(prefs.plugin?.reviewWrites).toBe(false);
    await config.revokePluginTrust({ name: "demo-kit", workspace: "" });
    await config.setPluginEnabled({ name: "demo-kit", enabled: false });
    await config.removePlugin({ name: "demo-kit" });

    // Workspace execution: untrusted plugin requests trust; trusted plugin stages diff then applies.
    const wsPlugins = await workspaces.listWorkspacePlugins({ workspace: "/w" });
    expect(wsPlugins.plugins.some((p) => p.name === "harness-kit")).toBe(true);
    const needTrust = await workspaces.runPluginCommand({ workspace: "/w", plugin: "go-scaffold", command: "service", args: ["billing"] });
    expect(needTrust.needsTrust).toBe(true);
    const staged = await workspaces.runPluginCommand({ workspace: "/w", plugin: "harness-kit", command: "init", args: [] });
    expect(staged.staged).toBe(true);
    expect(staged.applyToken).toBeTruthy();
    const applied = await workspaces.applyPluginChanges({ workspace: "/w", applyToken: staged.applyToken, confirm: true });
    expect(applied.applied).toBe(true);
    expect(applied.reloadedSummary).toBeTruthy();

    // Marketplace add & remove.
    const addedMarket = await config.addPluginMarketplace({ url: "https://team.example.com/marketplace.toml" });
    expect(addedMarket.marketplace?.name).toBe("team");
    await config.removePluginMarketplace({ name: "team" });
  });
});
