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

// Implements: DESK-12, DSK-128

import { useMemo, useState } from "react";
import { createPortal } from "react-dom";
import {
  mdiAlertCircleOutline,
  mdiCheck,
  mdiCodeBraces,
  mdiConsoleLine,
  mdiFileCompare,
  mdiMessageTextOutline,
  mdiPackageVariantClosed,
  mdiShieldCheckOutline,
  mdiShieldOffOutline,
} from "@mdi/js";
import { Button, Chip, Dialog, Icon, useSnackbar } from "@blitz/webui";
import { config, workspaces } from "./api";
import { DiffView } from "./DiffView";
import { message } from "./errors";
import type { ApplyPluginChangesResponse, PluginCLI, PluginCLICommand, PluginReview, RunPluginCommandResponse } from "./gen/blitz/v1/workspace_pb";
import { t, tn } from "./i18n";
import { parseDiff, type FileDiff } from "./turns";

function AuditRow({ label, value }: { label: string; value?: string }) {
  if (!value) return null;
  return (
    <div className="row" style={{ gap: 8 }}>
      <span className="t-label muted">{label}</span>
      <code className="t-body-sm ellipsis spacer" title={value}>
        {value}
      </code>
    </div>
  );
}

function AuditListRow({ label, items }: { label: string; items: string[] }) {
  if (items.length === 0) return null;
  return (
    <div className="stack" style={{ gap: 2 }}>
      <span className="t-label muted">{label}</span>
      <span className="t-body-sm mono">{items.join(", ")}</span>
    </div>
  );
}

/** Audit details shared by the plugin trust, review, and install preview dialogs. */
export function PluginAuditDetails({ review }: { review?: PluginReview }) {
  if (!review) return null;
  const hasComponents =
    review.hooks.length > 0 ||
    review.mcpServers.length > 0 ||
    review.skills.length > 0 ||
    review.commands.length > 0 ||
    review.agents.length > 0;
  return (
    <div className="stack plugin-audit" style={{ gap: 10 }}>
      {review.description && <p className="t-body-sm">{review.description}</p>}
      {review.hasSymlink && (
        <div className="card error row" style={{ gap: 8 }}>
          <Icon path={mdiAlertCircleOutline} />
          <span className="t-body-sm">{t("desktop.plugin.symlink_warn")}</span>
        </div>
      )}
      {review.hashChanged && !review.hasSymlink && (
        <div className="card warn row" style={{ gap: 8 }}>
          <Icon path={mdiAlertCircleOutline} />
          <span className="t-body-sm">{t("desktop.plugin.changed_warn")}</span>
        </div>
      )}
      <div className="card stack" style={{ gap: 6 }}>
        <AuditRow label={t("desktop.plugin.audit_source")} value={review.source} />
        <AuditRow label={t("desktop.plugin.audit_dir")} value={review.dir} />
        <AuditRow label={t("desktop.plugin.audit_hash")} value={review.hash} />
      </div>
      {review.cli && <PluginCliPreview cli={review.cli} />}
      {hasComponents && (
        <div className="card stack" style={{ gap: 6 }}>
          <AuditListRow label={t("desktop.plugin.audit_hooks")} items={review.hooks} />
          <AuditListRow label={t("desktop.plugin.audit_mcp")} items={review.mcpServers} />
          <AuditListRow label={t("desktop.plugin.audit_skills")} items={review.skills} />
          <AuditListRow label={t("desktop.plugin.audit_slash")} items={review.commands} />
          <AuditListRow label={t("desktop.plugin.audit_agents")} items={review.agents} />
        </div>
      )}
    </div>
  );
}

function PluginCliCommandRow({ cmd }: { cmd: PluginCLICommand }) {
  return (
    <div className="list-item static">
      <Icon path={mdiCodeBraces} size="sm" />
      <div className="stack spacer" style={{ gap: 2, minWidth: 0 }}>
        <div className="row" style={{ gap: 6, flexWrap: "wrap" }}>
          <code className="t-body-sm">{cmd.usage || cmd.name}</code>
          {cmd.writesWorkspace && (
            <Chip className="static" tone="warn">
              {t("desktop.plugin.cap_writes")}
            </Chip>
          )}
          {cmd.network && (
            <Chip className="static" tone="warn">
              {t("desktop.plugin.cap_network")}
            </Chip>
          )}
          {cmd.reloadWorkspace && <Chip className="static">{t("desktop.plugin.cap_reload")}</Chip>}
        </div>
        {cmd.summary && <span className="t-body-sm muted">{cmd.summary}</span>}
        {cmd.writeScope.length > 0 && (
          <span className="t-body-sm muted mono">{t("desktop.plugin.write_scope", { scope: cmd.writeScope.join(", ") })}</span>
        )}
      </div>
    </div>
  );
}

function PluginCliPreview({ cli }: { cli: PluginCLI }) {
  return (
    <div className="card stack" style={{ gap: 8 }}>
      <div className="row" style={{ gap: 8, flexWrap: "wrap" }}>
        <Icon path={mdiConsoleLine} size="sm" />
        <span className="t-label muted">{t("desktop.plugin.audit_runtime")}</span>
        <code className="t-body-sm">{cli.runtime}</code>
        {cli.python && (
          <>
            <span className="t-label muted">{t("desktop.plugin.audit_python")}</span>
            <code className="t-body-sm">{cli.python}</code>
          </>
        )}
        {cli.timeout && (
          <>
            <span className="t-label muted">{t("desktop.plugin.audit_timeout")}</span>
            <code className="t-body-sm">{cli.timeout}</code>
          </>
        )}
      </div>
      <AuditRow label={t("desktop.plugin.audit_entrypoint")} value={cli.entrypoint} />
      <AuditRow label={t("desktop.plugin.audit_binary")} value={cli.binary} />
      <AuditRow label={t("desktop.plugin.audit_go_source")} value={cli.source} />
      {cli.dependencies.length > 0 && (
        <div className="row" style={{ gap: 8 }}>
          <span className="t-label muted">{t("desktop.plugin.audit_deps")}</span>
          <code className="t-body-sm spacer">{cli.dependencies.join(", ")}</code>
        </div>
      )}
      {cli.commands.length > 0 && (
        <div className="stack" style={{ gap: 4 }}>
          <span className="t-label muted">{t("desktop.plugin.audit_commands")}</span>
          <div className="list">
            {cli.commands.map((cmd) => (
              <PluginCliCommandRow key={cmd.name} cmd={cmd} />
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

/**
 * Trust acknowledgement and audit modal for a plugin (Implements: DESK-12, DSK-128).
 * Used both when `/plugin` runs an untrusted/modified plugin (`runMode = true`) and
 * from Settings › Resources › Plugins (`Review & Trust` / `Revoke Trust`).
 */
export function PluginTrustDialog({
  review,
  workspace = "",
  runMode = false,
  onDone,
}: {
  review?: PluginReview;
  workspace?: string;
  runMode?: boolean;
  onDone: (outcome: "trusted" | "revoked" | "cancelled") => void;
}) {
  const snack = useSnackbar();
  const [busy, setBusy] = useState(false);
  if (!review) return null;
  const canRevoke = review.trusted && !review.hashChanged && !review.hasSymlink && !runMode;

  const runAction = async (outcome: "trusted" | "revoked") => {
    setBusy(true);
    try {
      if (outcome === "trusted") await config.trustPlugin({ name: review.name, hash: review.hash, workspace });
      else await config.revokePluginTrust({ name: review.name, workspace });
      snack(t(outcome === "trusted" ? "desktop.plugin.trusted" : "desktop.plugin.revoked", { name: review.name }));
      onDone(outcome);
    } catch (e) {
      snack(message(e), { error: true });
    } finally {
      setBusy(false);
    }
  };

  return createPortal(
    <Dialog
      title={t("desktop.plugin.trust_title", { name: review.version ? `${review.name} ${review.version}` : review.name })}
      icon={mdiShieldCheckOutline}
      wide
      onClose={() => onDone("cancelled")}
      footer={
        <>
          <Button disabled={busy} onClick={() => onDone("cancelled")}>
            {t("desktop.cancel")}
          </Button>
          {canRevoke ? (
            <Button variant="outlined" danger icon={mdiShieldOffOutline} disabled={busy} onClick={() => void runAction("revoked")}>
              {t("desktop.settings.plugins.revoke_trust")}
            </Button>
          ) : (
            <Button variant="filled" icon={mdiShieldCheckOutline} disabled={busy || review.hasSymlink || !review.hash} onClick={() => void runAction("trusted")}>
              {runMode ? t("desktop.plugin.trust_and_run") : t("desktop.plugin.trust_action")}
            </Button>
          )}
        </>
      }
    >
      <div className="stack" style={{ gap: 12 }}>
        <p className="t-body-sm muted">{t("desktop.plugin.trust_body")}</p>
        <PluginAuditDetails review={review} />
      </div>
    </Dialog>,
    document.body,
  );
}

function DiffDialogFooter({
  appliedRes,
  busy,
  hasNextPrompt,
  onUsePrompt,
  onDone,
  onSettle,
}: {
  appliedRes: ApplyPluginChangesResponse | null;
  busy: boolean;
  hasNextPrompt: boolean;
  onUsePrompt?: () => void;
  onDone: () => void;
  onSettle: (confirm: boolean) => void;
}) {
  if (appliedRes) {
    return (
      <>
        {hasNextPrompt && onUsePrompt && (
          <Button variant="tonal" icon={mdiMessageTextOutline} onClick={onUsePrompt}>
            {t("desktop.plugin.use_prompt")}
          </Button>
        )}
        <Button variant="filled" icon={mdiCheck} onClick={onDone}>
          {t("desktop.plugin.done")}
        </Button>
      </>
    );
  }
  return (
    <>
      <Button disabled={busy} onClick={() => onSettle(false)}>
        {t("desktop.plugin.diff_discard")}
      </Button>
      <Button variant="filled" icon={mdiCheck} disabled={busy} onClick={() => onSettle(true)}>
        {t("desktop.plugin.diff_apply")}
      </Button>
    </>
  );
}

function DiffDialogBody({
  error,
  appliedRes,
  result,
  files,
}: {
  error: string;
  appliedRes: ApplyPluginChangesResponse | null;
  result: RunPluginCommandResponse;
  files: FileDiff[];
}) {
  return (
    <div className="stack" style={{ gap: 12 }}>
      {error && <p className="error-text">{error}</p>}
      {appliedRes ? (
        <div className="stack" style={{ gap: 10 }}>
          {appliedRes.reloadedSummary && (
            <div className="card row" style={{ gap: 8 }}>
              <Icon path={mdiPackageVariantClosed} />
              <span className="t-body-sm">{t("desktop.plugin.reloaded", { summary: appliedRes.reloadedSummary })}</span>
            </div>
          )}
          {result.nextPrompt && (
            <div className="card stack" style={{ gap: 6 }}>
              <span className="t-label muted">{t("desktop.plugin.next_prompt_heading")}</span>
              <p className="t-body-sm">{result.nextPrompt}</p>
            </div>
          )}
        </div>
      ) : (
        <>
          <div className="row" style={{ gap: 8, flexWrap: "wrap" }}>
            {result.changedFiles.length > 0 && <Chip className="static">{tn("desktop.plugin.diff_changed", result.changedFiles.length)}</Chip>}
            {result.deletedFiles.length > 0 && (
              <Chip className="static" tone="danger">
                {tn("desktop.plugin.diff_deleted", result.deletedFiles.length)}
              </Chip>
            )}
          </div>
          {result.message && <p className="t-body-sm">{result.message}</p>}
          {files.length > 0 ? (
            <div className="plugin-diff-scroll" style={{ maxHeight: "55vh", overflow: "auto" }}>
              <DiffView files={files} compact />
            </div>
          ) : (
            <p className="t-body-sm muted">{t("desktop.plugin.diff_empty")}</p>
          )}
        </>
      )}
    </div>
  );
}

/**
 * Staged diff review modal for a `writes_workspace = true` plugin command when
 * `review_writes` is enabled (Implements: DESK-12, DSK-128).
 * Displays the unified diff via `DiffView`, applies or discards changes via
 * `ApplyPluginChanges`, surfaces the workspace reload summary, and offers a
 * one-click **Use suggested prompt** button when `nextPrompt` is present.
 */
export function PluginDiffDialog({
  workspace,
  result,
  onUsePrompt,
  onClose,
}: {
  workspace: string;
  result: RunPluginCommandResponse;
  onUsePrompt?: (prompt: string) => void;
  onClose: (outcome: { applied: boolean; response?: ApplyPluginChangesResponse }) => void;
}) {
  const snack = useSnackbar();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [appliedRes, setAppliedRes] = useState<ApplyPluginChangesResponse | null>(null);
  const files = useMemo(() => parseDiff(result.diff), [result.diff]);

  const settle = async (confirm: boolean) => {
    setBusy(true);
    setError("");
    try {
      const res = await workspaces.applyPluginChanges({ workspace, applyToken: result.applyToken, confirm });
      if (!confirm || !res.applied) {
        snack(t("desktop.plugin.diff_discarded", { plugin: result.plugin, command: result.command }));
        onClose({ applied: false, response: res });
        return;
      }
      snack(t("desktop.plugin.diff_applied", { plugin: result.plugin, command: result.command }));
      // If there is a reload summary or a suggested next prompt, keep the modal
      // open briefly to display the outcome and let the user accept nextPrompt.
      if (res.reloadedSummary || result.nextPrompt) setAppliedRes(res);
      else onClose({ applied: true, response: res });
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  const handleUsePrompt = () => {
    if (result.nextPrompt) {
      onUsePrompt?.(result.nextPrompt);
      snack(t("desktop.plugin.prompt_ready"));
    }
    onClose({ applied: true, response: appliedRes ?? undefined });
  };

  const handleClose = () => {
    if (appliedRes) onClose({ applied: true, response: appliedRes });
    else if (!busy) void settle(false);
  };

  return createPortal(
    <Dialog
      title={t("desktop.plugin.diff_title", { plugin: result.plugin, command: result.command })}
      icon={mdiFileCompare}
      wide
      onClose={handleClose}
      footer={
        <DiffDialogFooter
          appliedRes={appliedRes}
          busy={busy}
          hasNextPrompt={Boolean(result.nextPrompt)}
          onUsePrompt={onUsePrompt ? handleUsePrompt : undefined}
          onDone={() => onClose({ applied: true, response: appliedRes ?? undefined })}
          onSettle={(confirm) => void settle(confirm)}
        />
      }
    >
      <DiffDialogBody error={error} appliedRes={appliedRes} result={result} files={files} />
    </Dialog>,
    document.body,
  );
}
