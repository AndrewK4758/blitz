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

import { normalizeSlash } from "../files/roots";
import { ExternalDirMode, ExternalDirScope, type ExternalDir } from "../gen/blitz/v1/workspace_pb";
import { fakeError, fakeInvalid, notFound } from "./fakeHelpers";

/** External directory state tracked in `?fake` workspace service mode. */
export type FakeExternalDirEntry = Pick<ExternalDir, "path" | "mode" | "scope" | "active" | "includeContext">;

function canonicalFakeDirKey(raw: string): string {
  const s = normalizeSlash(raw.trim());
  if (s === "/" || /^[A-Za-z]:\/?$/.test(s)) return s;
  return s.replace(/\/+$/, "");
}

/** Applies a fake `updateExternalDir` call while matching real server mode-vs-context reload behavior. */
export function applyFakeExternalDirUpdate(
  list: FakeExternalDirEntry[],
  path: string,
  mode: ExternalDirMode,
  includeContext?: boolean,
): { dirs: FakeExternalDirEntry[]; reopened: boolean; needsReopen: boolean } {
  if (!mode && includeContext === undefined) {
    throw fakeInvalid("update requires mode or include_context", "INVALID_EXTERNAL_DIR");
  }
  const wantKey = canonicalFakeDirKey(path);
  const found = list.find((d) => canonicalFakeDirKey(d.path) === wantKey);
  if (!found) notFound(path || "external directory");
  if (found.scope === ExternalDirScope.GLOBAL) throw fakeError("global entry is read-only", "EXTERNAL_DIR_GLOBAL_READONLY");

  const nextMode = mode ? mode : found.mode;
  const modeChanged = nextMode !== found.mode;
  const dirs = list.map((d) =>
    canonicalFakeDirKey(d.path) === wantKey
      ? {
          ...d,
          mode: nextMode,
          ...(includeContext !== undefined ? { includeContext } : {}),
        }
      : d,
  );
  return { dirs, reopened: modeChanged, needsReopen: false };
}
