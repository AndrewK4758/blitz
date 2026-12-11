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

import { Icon, Switch } from "@blitz/webui";
import { mdiFolderOutline, mdiLockOutline } from "@mdi/js";
import { t } from "./i18n";

/** Returns the i18n catalog key for an external directory's context discovery state. */
export function externalDirContextKey(includeContext: boolean): string {
  return includeContext ? "desktop.extdirs.context.on" : "desktop.extdirs.context.files_only";
}

/** Returns the last path segment across POSIX and Windows paths for compact browser UI badges. */
export function externalRootLabel(root: string): string {
  const clean = root.trim().replace(/[\\/]+$/, "");
  if (!clean) return "";
  const idx = Math.max(clean.lastIndexOf("/"), clean.lastIndexOf("\\"));
  return idx >= 0 ? clean.slice(idx + 1) || clean : clean;
}

/** Read-only status chip displaying whether automatic context discovery is active. */
export function ExternalDirContextBadge({ includeContext }: { includeContext: boolean }) {
  return (
    <span className={`chip small static ${includeContext ? "" : "muted"}`} title={t("desktop.extdirs.context_label")}>
      {t(externalDirContextKey(includeContext))}
    </span>
  );
}

/** Accessible switch controlling automatic Tier A context discovery on a configured directory. */
export function ExternalDirContextToggle({
  includeContext,
  disabled,
  onToggle,
}: {
  includeContext: boolean;
  disabled?: boolean;
  onToggle: (next: boolean) => void;
}) {
  return (
    <label className="row extdirs-context-toggle" style={{ gap: 6 }} title={t("desktop.extdirs.context_label")}>
      <Switch checked={includeContext} disabled={disabled} label={t("desktop.extdirs.context_toggle")} onChange={onToggle} />
      <span className="t-body-sm muted">{t(externalDirContextKey(includeContext))}</span>
    </label>
  );
}

/** Compact chip showing external origin root and optional read-only lock indicator. */
export function ExternalOriginBadge({ originRoot, readOnly }: { originRoot?: string; readOnly?: boolean }) {
  const short = originRoot ? externalRootLabel(originRoot) : "";
  if (!short && !readOnly) return null;
  return (
    <span className="row" style={{ gap: 4 }}>
      {short && (
        <span className="chip small static muted" title={originRoot}>
          <Icon path={mdiFolderOutline} size="sm" />
          <span>{t("desktop.extdirs.origin", { root: short })}</span>
        </span>
      )}
      {readOnly && (
        <span className="chip small static muted" title={t("desktop.extdirs.read_only_badge")}>
          <Icon path={mdiLockOutline} size="sm" />
          <span>{t("desktop.extdirs.read_only_badge")}</span>
        </span>
      )}
    </span>
  );
}
