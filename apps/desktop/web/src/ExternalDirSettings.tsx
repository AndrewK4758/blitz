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

import { useCallback, useEffect, useState } from "react";
import { Code, ConnectError } from "@connectrpc/connect";
import { mdiAlertCircleOutline, mdiAlertOutline, mdiCheck, mdiCheckCircleOutline, mdiClose, mdiDeleteOutline, mdiFolderOpenOutline, mdiLockOutline, mdiPlus, mdiRefresh, mdiSwapHorizontal } from "@mdi/js";
import { Button, Icon, IconButton, useSnackbar } from "@blitz/webui";
import { workspaces } from "./api";
import { chooseWorkspace } from "./desktop";
import { message } from "./errors";
import { ExternalDirContextBadge, ExternalDirContextToggle } from "./ExternalDirContextToggle";
import { configChanged, filesTouched } from "./events";
import { ExternalDirMode, ExternalDirScope, type ExternalDir } from "./gen/blitz/v1/workspace_pb";
import { t } from "./i18n";
import { useOnConfigChanged } from "./workspaceSettings";

/** Returns the i18n catalog key describing an external directory's access mode. */
export function externalDirModeKey(mode: ExternalDirMode): string {
  return mode === ExternalDirMode.READ_WRITE ? "desktop.extdirs.mode.rw" : "desktop.extdirs.mode.ro";
}

/** Returns the i18n catalog key describing where an external directory originates. */
export function externalDirScopeKey(scope: ExternalDirScope): string {
  if (scope === ExternalDirScope.GLOBAL) return "desktop.extdirs.scope.global";
  if (scope === ExternalDirScope.CLI) return "desktop.extdirs.scope.cli";
  return "desktop.extdirs.scope.workspace";
}

/** Reports whether a UI user can toggle mode or remove an entry in workspace scope. */
export function canMutateExternalDir(scope: ExternalDirScope): boolean {
  return scope === ExternalDirScope.WORKSPACE || scope === ExternalDirScope.UNSPECIFIED;
}

/** Returns the opposite external directory mode when toggling between RO and RW. */
export function nextExternalDirMode(mode: ExternalDirMode): ExternalDirMode {
  return mode === ExternalDirMode.READ_WRITE ? ExternalDirMode.READ_ONLY : ExternalDirMode.READ_WRITE;
}

/** Submission status of a staged external directory addition. */
export type PendingExternalDirStatus = "pending" | "error";

/** A staged external directory entry awaiting acceptance or showing a submission failure. */
export interface PendingExternalDir {
  id: string;
  path: string;
  mode: ExternalDirMode;
  includeContext: boolean;
  status: PendingExternalDirStatus;
  error: string;
}

/** Stages rawPath under mode into the pending list, updating existing entries on duplicate path. */
export function stageExternalDir(list: PendingExternalDir[], rawPath: string, mode: ExternalDirMode, includeContext = true): PendingExternalDir[] {
  const clean = rawPath.trim();
  if (!clean) return list;
  const idx = list.findIndex((item) => item.path === clean);
  if (idx >= 0) {
    return list.map((item, i) => (i === idx ? { ...item, mode, includeContext, status: "pending", error: "" } : item));
  }
  return [...list, { id: clean, path: clean, mode, includeContext, status: "pending", error: "" }];
}

/** Updates the access mode on a staged entry and resets any prior submission error to pending. */
export function updatePendingExternalDirMode(list: PendingExternalDir[], id: string, mode: ExternalDirMode): PendingExternalDir[] {
  return list.map((item) => (item.id === id ? { ...item, mode, status: "pending", error: "" } : item));
}

/** Updates whether a staged entry participates in automatic context discovery. */
export function updatePendingExternalDirContext(list: PendingExternalDir[], id: string, includeContext: boolean): PendingExternalDir[] {
  return list.map((item) => (item.id === id ? { ...item, includeContext, status: "pending", error: "" } : item));
}

/** Removes a staged entry from the pending list by id. */
export function removePendingExternalDir(list: PendingExternalDir[], id: string): PendingExternalDir[] {
  return list.filter((item) => item.id !== id);
}

/** Records a red submission error on a staged entry so it remains in Pending additions for retry. */
export function markPendingExternalDirError(list: PendingExternalDir[], id: string, error: string): PendingExternalDir[] {
  return list.map((item) => (item.id === id ? { ...item, status: "error", error } : item));
}

/** Identifies paths added to nextDirs compared to prevDirs, falling back to the submitted path. */
export function collectAddedExternalDirPaths(prev: readonly Pick<ExternalDir, "path">[], next: readonly Pick<ExternalDir, "path">[], fallbackPath: string): string[] {
  const prevSet = new Set(prev.map((d) => d.path));
  const added = next.filter((d) => !prevSet.has(d.path)).map((d) => d.path);
  if (added.length > 0) return added;
  const clean = fallbackPath.trim();
  return clean ? [clean] : [];
}

/** Reports whether the workspace needs a reload for configured external directories to take effect. */
export function needsWorkspaceReload(dirs: readonly Pick<ExternalDir, "active">[], needsReopen: boolean): boolean {
  return needsReopen || dirs.some((d) => !d.active);
}

/** Reports whether any staged entry is waiting for submission. */
export function hasSubmittableExternalDirs(list: PendingExternalDir[]): boolean {
  return list.length > 0;
}

/** Returns the i18n catalog key for a staged entry's status label. */
export function pendingExternalDirStatusKey(status: PendingExternalDirStatus): string {
  return status === "error" ? "desktop.extdirs.status_failed" : "desktop.extdirs.status_pending";
}

/** Resolves the starting path for Browse when the user typed an absolute, ~, Windows/UNC, or workspace-relative path. */
export function resolveBrowseStartPath(workspaceDir: string, typedPath: string): string {
  const trimmed = typedPath.trim();
  if (!trimmed) return "";
  if (trimmed.startsWith("/") || trimmed.startsWith("\\") || trimmed.startsWith("~") || /^[A-Za-z]:/.test(trimmed)) return trimmed;
  const sep = workspaceDir.includes("\\") ? "\\" : "/";
  const base = workspaceDir.replace(/[\\/]+$/, "");
  const rel = sep === "\\" ? trimmed.replace(/\//g, "\\") : trimmed;
  return base ? `${base}${sep}${rel}` : rel;
}

/** Reports whether the running service predates the WorkspaceService external-dir RPCs. */
export function isExternalDirsUnimplemented(e: unknown): boolean {
  return e instanceof ConnectError && e.code === Code.Unimplemented;
}

function ModeSelect({ value, disabled, className, onChange }: { value: ExternalDirMode; disabled: boolean; className?: string; onChange: (m: ExternalDirMode) => void }) {
  return (
    <select className={className ? `select ${className}` : "select"} value={value} disabled={disabled} aria-label={t("desktop.extdirs.mode_label")} onChange={(e) => onChange(Number(e.target.value) as ExternalDirMode)}>
      <option value={ExternalDirMode.READ_ONLY}>{t("desktop.extdirs.mode.ro")}</option>
      <option value={ExternalDirMode.READ_WRITE}>{t("desktop.extdirs.mode.rw")}</option>
    </select>
  );
}

/**
 * Workspace settings panel section for inspecting and managing folders outside
 * the primary workspace root, surfacing blocked-path scan warnings and idle
 * reopen notices when turns or terminals prevent immediate unmount/remount.
 */
export function ExternalDirSettings({ dir }: { dir: string }) {
  const snack = useSnackbar();
  const [dirs, setDirs] = useState<ExternalDir[]>([]);
  const [needsReopen, setNeedsReopen] = useState(false);
  const [warnings, setWarnings] = useState<string[]>([]);
  const [unimplemented, setUnimplemented] = useState(false);
  const [newPath, setNewPath] = useState("");
  const [newMode, setNewMode] = useState<ExternalDirMode>(ExternalDirMode.READ_ONLY);
  const [newIncludeContext, setNewIncludeContext] = useState(true);
  const [staged, setStaged] = useState<PendingExternalDir[]>([]);
  const [recentlyAdded, setRecentlyAdded] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    setStaged([]);
    setRecentlyAdded([]);
  }, [dir]);

  const load = useCallback(async () => {
    try {
      const res = await workspaces.listExternalDirs({ workspace: dir });
      setDirs(res.dirs);
      setNeedsReopen(res.needsReopen);
      setWarnings(res.sandboxWarnings);
      setUnimplemented(false);
      setError("");
    } catch (e) {
      if (isExternalDirsUnimplemented(e)) {
        setUnimplemented(true);
        setError("");
        return;
      }
      setError(message(e));
    }
  }, [dir]);

  useEffect(() => {
    void load();
  }, [load]);

  useOnConfigChanged(dir, load);

  const runMutation = async (fn: () => Promise<{ dirs: ExternalDir[]; reopened: boolean; needsReopen: boolean }>, okKey: string) => {
    setBusy(true);
    setError("");
    try {
      const res = await fn();
      setDirs(res.dirs);
      setNeedsReopen(res.needsReopen);
      if (!res.needsReopen) {
        configChanged({ dir });
      }
      snack(t(res.reopened ? "desktop.extdirs.reopened" : res.needsReopen ? "desktop.extdirs.needs_reopen" : okKey));
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const stageTyped = () => {
    const trimmed = newPath.trim();
    if (!trimmed) return;
    setError("");
    setStaged((prev) => stageExternalDir(prev, trimmed, newMode, newIncludeContext));
    setNewPath("");
  };

  const browse = async () => {
    const chosen = await chooseWorkspace(resolveBrowseStartPath(dir, newPath));
    if (!chosen) return;
    setError("");
    setStaged((prev) => stageExternalDir(prev, chosen, newMode, newIncludeContext));
    setNewPath("");
  };

  const submitPending = async () => {
    if (staged.length === 0) return;
    setBusy(true);
    setError("");
    let anySucceeded = false;
    let anyReopened = false;
    let lastNeedsReopen = false;
    let currentDirs = dirs;
    try {
      for (const item of [...staged]) {
        try {
          const res = await workspaces.addExternalDir({ workspace: dir, path: item.path, mode: item.mode, includeContext: item.includeContext });
          const added = collectAddedExternalDirPaths(currentDirs, res.dirs, item.path);
          currentDirs = res.dirs;
          setStaged((prev) => removePendingExternalDir(prev, item.id));
          setRecentlyAdded((prev) => Array.from(new Set([...prev, ...added])));
          setDirs(res.dirs);
          setNeedsReopen(res.needsReopen);
          lastNeedsReopen = res.needsReopen;
          anySucceeded = true;
          if (res.reopened) anyReopened = true;
        } catch (e) {
          setStaged((prev) => markPendingExternalDirError(prev, item.id, message(e)));
        }
      }
      if (anySucceeded) {
        if (!lastNeedsReopen) {
          configChanged({ dir });
        }
        snack(t(anyReopened ? "desktop.extdirs.reopened" : lastNeedsReopen ? "desktop.extdirs.needs_reopen" : "desktop.extdirs.added"));
      }
    } finally {
      setBusy(false);
    }
  };

  const reloadWorkspace = async () => {
    setBusy(true);
    setError("");
    try {
      await workspaces.closeWorkspace({ workspace: dir });
      await workspaces.getSandbox({ workspace: dir });
      setRecentlyAdded([]);
      await load();
      configChanged({ dir });
      filesTouched({ dir });
      snack(t("desktop.extdirs.reloaded"));
    } catch (e) {
      setError(e instanceof ConnectError && e.code === Code.FailedPrecondition ? t("desktop.extdirs.reopen_busy") : message(e));
    } finally {
      setBusy(false);
    }
  };

  if (unimplemented) return <p className="notice card">{t("desktop.extdirs.unimplemented")}</p>;

  const reloadNeeded = needsWorkspaceReload(dirs, needsReopen);

  return (
    <div className="stack" style={{ gap: 12 }}>
      <p className="t-body-sm muted">{t("desktop.extdirs.intro")}</p>

      {warnings.map((w) => (
        <div key={w} className="notice card error row" style={{ gap: 8 }}>
          <Icon path={mdiAlertOutline} size="sm" />
          <span>{w}</span>
        </div>
      ))}

      {needsReopen && (
        <div className="banner" style={{ borderRadius: "var(--md-shape-md)" }}>
          <Icon path={mdiRefresh} size="sm" />
          <span className="spacer t-body-sm">{t("desktop.extdirs.needs_reopen")}</span>
          <Button small variant="tonal" disabled={busy} onClick={() => void reloadWorkspace()}>{t("desktop.extdirs.reload_workspace")}</Button>
        </div>
      )}

      {dirs.length === 0 ? (
        <p className="t-body-sm muted">{t("desktop.extdirs.empty")}</p>
      ) : (
        <div className="stack" style={{ gap: 8 }}>
          <div className="extdirs-configured-head">
            <span className="t-title-sm spacer">{t("desktop.extdirs.configured_title")}</span>
            <Button small variant={reloadNeeded ? "filled" : "tonal"} icon={mdiRefresh} disabled={busy} onClick={() => void reloadWorkspace()}>{t("desktop.extdirs.reload_workspace")}</Button>
          </div>
          <div className="list">
            {dirs.map((d) => {
              const mutable = canMutateExternalDir(d.scope);
              const nextMode = nextExternalDirMode(d.mode);
              const isRecent = recentlyAdded.includes(d.path);
              const lockTitle = t(d.scope === ExternalDirScope.CLI ? "desktop.extdirs.cli_locked" : "desktop.extdirs.global_locked");
              return (
                <div key={`${d.path}:${d.scope}`} className={isRecent ? "rule extdirs-dir-added" : "rule"}>
                  <code className="ellipsis" title={d.path}>{d.path}</code>
                  <span className="chip small static">{t(externalDirScopeKey(d.scope))}</span>
                  <span className="chip small static">{t(externalDirModeKey(d.mode))}</span>
                  {(d.active || isRecent) && (
                    <span className="chip small static extdirs-status-ok">
                      <Icon path={mdiCheckCircleOutline} size="sm" />
                      <span>{t(d.active ? "desktop.extdirs.active" : "desktop.extdirs.status_added")}</span>
                    </span>
                  )}
                  {!d.active && <span className="chip small static muted">{t("desktop.extdirs.pending")}</span>}
                  {mutable ? (
                    <>
                      <ExternalDirContextToggle
                        includeContext={d.includeContext ?? true}
                        disabled={busy}
                        onToggle={(next) =>
                          void runMutation(
                            () => workspaces.updateExternalDir({ workspace: dir, path: d.path, mode: ExternalDirMode.UNSPECIFIED, includeContext: next }),
                            next ? "desktop.extdirs.context_on_saved" : "desktop.extdirs.context_off_saved",
                          )
                        }
                      />
                      <IconButton icon={mdiSwapHorizontal} label={t("desktop.extdirs.toggle_mode")} small disabled={busy} onClick={() => void runMutation(() => workspaces.updateExternalDir({ workspace: dir, path: d.path, mode: nextMode }), "desktop.extdirs.updated")} />
                      <IconButton icon={mdiDeleteOutline} label={t("desktop.extdirs.remove")} small disabled={busy} onClick={() => void runMutation(() => workspaces.removeExternalDir({ workspace: dir, path: d.path }), "desktop.extdirs.removed")} />
                    </>
                  ) : (
                    <>
                      <ExternalDirContextBadge includeContext={d.includeContext ?? true} />
                      <span title={lockTitle} className="muted row" style={{ paddingInline: 6 }}>
                        <Icon path={mdiLockOutline} size="sm" />
                      </span>
                    </>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}

      <section className="rule-add card">
        <div className="rule-add-row extdirs-add-row">
          <input
            className="input mono"
            value={newPath}
            disabled={busy}
            aria-label={t("desktop.extdirs.path_label")}
            placeholder={t("desktop.extdirs.path_placeholder")}
            spellCheck={false}
            onChange={(e) => setNewPath(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && newPath.trim() && !busy) {
                e.preventDefault();
                stageTyped();
              }
            }}
          />
          <Button small variant="outlined" icon={mdiFolderOpenOutline} disabled={busy} onClick={() => void browse()}>{t("desktop.extdirs.browse")}</Button>
          <ModeSelect value={newMode} disabled={busy} onChange={setNewMode} />
          <ExternalDirContextToggle includeContext={newIncludeContext} disabled={busy} onToggle={setNewIncludeContext} />
          <Button small variant="tonal" icon={mdiPlus} disabled={busy || !newPath.trim()} onClick={stageTyped}>{t("desktop.extdirs.stage")}</Button>
        </div>

        {staged.length > 0 && (
          <div className="extdirs-pending">
            <div className="extdirs-pending-head">
              <span className="t-title-sm spacer">{t("desktop.extdirs.pending_title")}</span>
              <Button small disabled={busy} onClick={() => setStaged([])}>{t("desktop.extdirs.clear_pending")}</Button>
              <Button small variant="filled" icon={mdiCheck} disabled={busy || !hasSubmittableExternalDirs(staged)} onClick={() => void submitPending()}>{t("desktop.extdirs.submit_pending")}</Button>
            </div>
            <div className="list">
              {staged.map((item) => {
                const isError = item.status === "error";
                return (
                  <div key={item.id} className={`extdirs-pending-item ${isError ? "is-error" : ""}`}>
                    <div className="extdirs-pending-row">
                      <span className={`chip small static ${isError ? "extdirs-status-error" : ""}`}>
                        {isError && <Icon path={mdiAlertCircleOutline} size="sm" />}
                        <span>{t(pendingExternalDirStatusKey(item.status))}</span>
                      </span>
                      <code className="ellipsis" title={item.path}>{item.path}</code>
                      <ModeSelect className="extdirs-row-mode" value={item.mode} disabled={busy} onChange={(m) => setStaged((prev) => updatePendingExternalDirMode(prev, item.id, m))} />
                      <ExternalDirContextToggle includeContext={item.includeContext} disabled={busy} onToggle={(next) => setStaged((prev) => updatePendingExternalDirContext(prev, item.id, next))} />
                      <IconButton icon={mdiClose} label={t("desktop.extdirs.remove_pending")} small disabled={busy} onClick={() => setStaged((prev) => removePendingExternalDir(prev, item.id))} />
                    </div>
                    {isError && item.error && <p className="t-body-sm error-text extdirs-row-error">{item.error}</p>}
                  </div>
                );
              })}
            </div>
          </div>
        )}
      </section>

      {error && <p className="error-text">{error}</p>}
    </div>
  );
}
