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
    let list = stageExternalDir([], "   ", ExternalDirMode.READ_ONLY);
    expect(list).toEqual([]);

    list = stageExternalDir(list, " /opt/data ", ExternalDirMode.READ_ONLY);
    list = stageExternalDir(list, "/home/user/.ssh", ExternalDirMode.READ_WRITE);
    expect(list).toHaveLength(2);
    expect(hasSubmittableExternalDirs(list)).toBe(true);

    const addedPaths = collectAddedExternalDirPaths([{ path: "/opt/shared" }], [{ path: "/opt/shared" }, { path: "/opt/data" }], "/opt/data");
    expect(addedPaths).toEqual(["/opt/data"]);
    expect(collectAddedExternalDirPaths([{ path: "/opt/shared" }], [{ path: "/opt/shared" }], " /opt/data ")).toEqual(["/opt/data"]);

    list = removePendingExternalDir(list, "/opt/data");
    list = markPendingExternalDirError(list, "/home/user/.ssh", "blocked by policy");
    expect(list).toHaveLength(1);
    expect(list[0].status).toBe("error");
    expect(list[0].error).toBe("blocked by policy");
    expect(pendingExternalDirStatusKey(list[0].status)).toBe("desktop.extdirs.status_failed");

    list = updatePendingExternalDirMode(list, "/home/user/.ssh", ExternalDirMode.READ_ONLY);
    expect(list[0].status).toBe("pending");
    expect(list[0].error).toBe("");
    expect(pendingExternalDirStatusKey(list[0].status)).toBe("desktop.extdirs.status_pending");

    list = removePendingExternalDir(list, "/home/user/.ssh");
    expect(hasSubmittableExternalDirs(list)).toBe(false);
  });

  it("reports whether a workspace needs a reload to activate external directories", () => {
    expect(needsWorkspaceReload([], false)).toBe(false);
    expect(needsWorkspaceReload([{ active: true }], false)).toBe(false);
    expect(needsWorkspaceReload([{ active: false }], false)).toBe(true);
    expect(needsWorkspaceReload([{ active: true }], true)).toBe(true);
  });

  it("resolves browse starting paths from absolute, tilde, or relative input", () => {
    expect(resolveBrowseStartPath("/ws", "   ")).toBe("");
    expect(resolveBrowseStartPath("/ws", " /opt/ext ")).toBe("/opt/ext");
    expect(resolveBrowseStartPath("/ws", "~/projects")).toBe("~/projects");
    expect(resolveBrowseStartPath("/ws/", "libs/shared")).toBe("/ws/libs/shared");
  });
});
