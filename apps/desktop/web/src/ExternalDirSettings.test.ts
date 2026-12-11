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
import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";
import {
  canMutateExternalDir,
  collectAddedExternalDirPaths,
  externalDirModeKey,
  externalDirScopeKey,
  hasSubmittableExternalDirs,
  isExternalDirsUnimplemented,
  markPendingExternalDirError,
  needsWorkspaceReload,
  nextExternalDirMode,
  pendingExternalDirStatusKey,
  removePendingExternalDir,
  resolveBrowseStartPath,
  stageExternalDir,
  updatePendingExternalDirContext,
  updatePendingExternalDirMode,
} from "./ExternalDirSettings";
import { ExternalDirMode, ExternalDirScope } from "./gen/blitz/v1/workspace_pb";

describe("ExternalDirSettings helpers", () => {
  it("maps external directory modes and toggles them cleanly", () => {
    expect(externalDirModeKey(ExternalDirMode.READ_ONLY)).toBe("desktop.extdirs.mode.ro");
    expect(externalDirModeKey(ExternalDirMode.READ_WRITE)).toBe("desktop.extdirs.mode.rw");
    expect(nextExternalDirMode(ExternalDirMode.READ_ONLY)).toBe(ExternalDirMode.READ_WRITE);
    expect(nextExternalDirMode(ExternalDirMode.READ_WRITE)).toBe(ExternalDirMode.READ_ONLY);
  });

  it("maps origin scopes and enforces workspace-only mutation rights", () => {
    expect(externalDirScopeKey(ExternalDirScope.WORKSPACE)).toBe("desktop.extdirs.scope.workspace");
    expect(externalDirScopeKey(ExternalDirScope.GLOBAL)).toBe("desktop.extdirs.scope.global");
    expect(externalDirScopeKey(ExternalDirScope.CLI)).toBe("desktop.extdirs.scope.cli");
    expect(canMutateExternalDir(ExternalDirScope.WORKSPACE)).toBe(true);
    expect(canMutateExternalDir(ExternalDirScope.UNSPECIFIED)).toBe(true);
    expect(canMutateExternalDir(ExternalDirScope.GLOBAL)).toBe(false);
    expect(canMutateExternalDir(ExternalDirScope.CLI)).toBe(false);
  });

  it("detects Unimplemented errors from older background services", () => {
    expect(isExternalDirsUnimplemented(new ConnectError("old service", Code.Unimplemented))).toBe(true);
    expect(isExternalDirsUnimplemented(new ConnectError("blocked", Code.PermissionDenied))).toBe(false);
    expect(isExternalDirsUnimplemented(new Error("plain"))).toBe(false);
  });

  it("stages pending additions, removes accepted rows, and retains red failed rows for retry", () => {
    const extData = path.posix.join("/opt", "data");
    const extShared = path.posix.join("/opt", "shared");
    const sshPath = path.posix.join("/home", "user", ".ssh");
    let list = stageExternalDir([], "   ", ExternalDirMode.READ_ONLY);
    expect(list).toEqual([]);

    list = stageExternalDir(list, ` ${extData} `, ExternalDirMode.READ_ONLY);
    list = stageExternalDir(list, sshPath, ExternalDirMode.READ_WRITE, false);
    expect(list).toHaveLength(2);
    expect(list[0].includeContext).toBe(true);
    expect(list[1].includeContext).toBe(false);
    expect(hasSubmittableExternalDirs(list)).toBe(true);

    list = updatePendingExternalDirContext(list, sshPath, true);
    expect(list[1].includeContext).toBe(true);

    list = markPendingExternalDirError(list, sshPath, "blocked");
    list = updatePendingExternalDirContext(list, sshPath, false);
    expect(list[1]).toMatchObject({ includeContext: false, status: "pending", error: "" });

    expect(collectAddedExternalDirPaths([{ path: extShared }], [{ path: extShared }, { path: extData }], extData)).toEqual([extData]);
    expect(collectAddedExternalDirPaths([{ path: extShared }], [{ path: extShared }], ` ${extData} `)).toEqual([extData]);

    list = removePendingExternalDir(list, extData);
    list = markPendingExternalDirError(list, sshPath, "blocked by policy");
    expect(list[0]).toMatchObject({ status: "error", error: "blocked by policy" });
    expect(pendingExternalDirStatusKey(list[0].status)).toBe("desktop.extdirs.status_failed");

    list = updatePendingExternalDirMode(list, sshPath, ExternalDirMode.READ_ONLY);
    expect(list[0]).toMatchObject({ status: "pending", error: "" });
    expect(pendingExternalDirStatusKey(list[0].status)).toBe("desktop.extdirs.status_pending");

    list = removePendingExternalDir(list, sshPath);
    expect(hasSubmittableExternalDirs(list)).toBe(false);
  });

  it("reports whether a workspace needs a reload to activate external directories", () => {
    expect(needsWorkspaceReload([], false)).toBe(false);
    expect(needsWorkspaceReload([{ active: true }], false)).toBe(false);
    expect(needsWorkspaceReload([{ active: false }], false)).toBe(true);
    expect(needsWorkspaceReload([{ active: true }], true)).toBe(true);
  });

  it("resolves browse starting paths from absolute, tilde, Windows/UNC, or relative input", () => {
    const wsPosix = path.posix.join("/ws");
    const wsWin = path.win32.join("C:\\", "ws") + "\\";
    const extPosix = path.posix.join("/opt", "ext");
    expect(resolveBrowseStartPath(wsPosix, "   ")).toBe("");
    expect(resolveBrowseStartPath(wsPosix, ` ${extPosix} `)).toBe(extPosix);
    expect(resolveBrowseStartPath(wsPosix, "~/projects")).toBe("~/projects");
    expect(resolveBrowseStartPath(wsWin, String.raw`\\server\share`)).toBe(String.raw`\\server\share`);
    expect(resolveBrowseStartPath(wsWin, String.raw`\foo`)).toBe(String.raw`\foo`);
    expect(resolveBrowseStartPath(wsWin, "C:foo")).toBe("C:foo");
    expect(resolveBrowseStartPath(wsWin, String.raw`C:\foo\bar`)).toBe(String.raw`C:\foo\bar`);
    expect(resolveBrowseStartPath(`${wsPosix}/`, "libs/shared")).toBe(path.posix.join(wsPosix, "libs", "shared"));
    expect(resolveBrowseStartPath(wsWin, "libs/shared")).toBe(path.win32.join("C:\\", "ws", "libs", "shared"));
  });
});
