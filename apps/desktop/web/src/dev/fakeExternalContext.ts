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
import { ExternalDirMode, ExternalDirScope, type ExternalDir } from "../gen/blitz/v1/workspace_pb";

/** External directory state tracked in `?fake` workspace service mode. */
export type FakeExternalDirEntry = Pick<ExternalDir, "path" | "mode" | "scope" | "active" | "includeContext">;

/** Applies a fake `updateExternalDir` call while matching real server mode-vs-context reload behavior. */
export function applyFakeExternalDirUpdate(
  list: FakeExternalDirEntry[],
  path: string,
  mode: ExternalDirMode,
  includeContext?: boolean,
): { dirs: FakeExternalDirEntry[]; reopened: boolean; needsReopen: boolean } {
  const found = list.find((d) => d.path === path);
  if (!found) throw new ConnectError("external directory not found", Code.NotFound);
  if (found.scope === ExternalDirScope.GLOBAL) throw new ConnectError("global entry is read-only", Code.FailedPrecondition);

  const nextMode = mode ? mode : found.mode;
  const modeChanged = nextMode !== found.mode;
  const dirs = list.map((d) =>
    d.path === path
      ? {
          ...d,
          mode: nextMode,
          ...(includeContext !== undefined ? { includeContext } : {}),
        }
      : d,
  );
  return { dirs, reopened: modeChanged, needsReopen: false };
}
