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

// Implements: DESK-12, DSK-126, PLG-55

import {
  mdiAlertCircleOutline,
  mdiChevronDown,
  mdiChevronRight,
  mdiDeleteOutline,
  mdiRefresh,
  mdiShieldAlertOutline,
  mdiShieldCheckOutline,
  mdiShieldOffOutline,
} from "@mdi/js";
import { Button, Chip, Icon, IconButton, Switch } from "@blitz/webui";
import type { InstalledPlugin } from "./gen/blitz/v1/config_pb";
import { t } from "./i18n";

/** Props for an installed plugin card in Settings › Resources › Plugins. */
export interface InstalledPluginCardProps {
  plugin: InstalledPlugin;
  busy: boolean;
  orgDisabled: boolean;
  expanded: boolean;
  onToggleExpand: () => void;
  onToggleEnabled: (on: boolean) => void;
  onReview: () => void;
  onRevoke: () => void;
  onSetReviewWrites: (on: boolean) => void;
  onSetAllowAgentTools: (on: boolean) => void;
  onUpdate: () => void;
  onRemove: () => void;
}

function TrustChip({ plugin }: { plugin: InstalledPlugin }) {
  if (plugin.hasSymlink) {
    return (
      <Chip className="static" icon={mdiShieldAlertOutline} tone="danger">
        {t("desktop.settings.plugins.trust_symlink")}
      </Chip>
    );
  }
  if (plugin.hashChanged) {
    return (
      <Chip className="static" icon={mdiShieldAlertOutline} tone="warn">
        {t("desktop.settings.plugins.trust_changed")}
      </Chip>
    );
  }
  if (plugin.trusted) {
    return (
      <Chip className="static" icon={mdiShieldCheckOutline} selected>
        {t("desktop.settings.plugins.trust_trusted")}
      </Chip>
    );
  }
  return (
    <Chip className="static" icon={mdiShieldAlertOutline}>
      {t("desktop.settings.plugins.trust_needs")}
    </Chip>
  );
}

function PluginComponentChips({ plugin: p }: { plugin: InstalledPlugin }) {
  return (
    <div className="row" style={{ gap: 6, flexWrap: "wrap" }}>
      {p.cli && <Chip className="static">{t("desktop.settings.plugins.comp_cli")}</Chip>}
      {p.skills.length > 0 && <Chip className="static">{t("desktop.settings.plugins.comp_skills", { count: p.skills.length })}</Chip>}
      {p.commands.length > 0 && <Chip className="static">{t("desktop.settings.plugins.comp_commands", { count: p.commands.length })}</Chip>}
      {p.agents.length > 0 && <Chip className="static">{t("desktop.settings.plugins.comp_agents", { count: p.agents.length })}</Chip>}
      {p.hooks.length > 0 && <Chip className="static">{t("desktop.settings.plugins.comp_hooks", { count: p.hooks.length })}</Chip>}
      {p.mcpServers.length > 0 && <Chip className="static">{t("desktop.settings.plugins.comp_mcp", { count: p.mcpServers.length })}</Chip>}
    </div>
  );
}

function PluginPreferences({
  plugin: p,
  busy,
  orgDisabled,
  isTrustedClean,
  onSetReviewWrites,
  onSetAllowAgentTools,
}: {
  plugin: InstalledPlugin;
  busy: boolean;
  orgDisabled: boolean;
  isTrustedClean: boolean;
  onSetReviewWrites: (on: boolean) => void;
  onSetAllowAgentTools: (on: boolean) => void;
}) {
  const reviewLabel = t("desktop.settings.plugins.review_writes");
  const allowLabel = t("desktop.settings.plugins.allow_agent_tools");
  return (
    <div className="stack" style={{ gap: 6 }}>
      <div className="row" style={{ gap: 12 }}>
        <div className="stack spacer" style={{ gap: 2 }}>
          <span className="t-body-sm">{reviewLabel}</span>
          <span className="t-body-sm muted">{t("desktop.settings.plugins.review_writes_detail")}</span>
        </div>
        <Switch label={reviewLabel} checked={p.reviewWrites} disabled={busy || orgDisabled} onChange={onSetReviewWrites} />
      </div>
      <div className="row" style={{ gap: 12 }}>
        <div className="stack spacer" style={{ gap: 2 }}>
          <span className="t-body-sm">{allowLabel}</span>
          <span className="t-body-sm muted">
            {isTrustedClean ? t("desktop.settings.plugins.allow_agent_tools_detail") : t("desktop.settings.plugins.allow_agent_tools_untrusted")}
          </span>
        </div>
        <Switch label={allowLabel} checked={p.allowAgentTools} disabled={busy || orgDisabled || !isTrustedClean} onChange={onSetAllowAgentTools} />
      </div>
    </div>
  );
}

function PluginExpandedDetails({ plugin: p }: { plugin: InstalledPlugin }) {
  return (
    <div className="stack" style={{ gap: 6 }}>
      {p.hash && (
        <div className="row" style={{ gap: 8 }}>
          <span className="t-label muted">{t("desktop.plugin.audit_hash")}</span>
          <code className="t-body-sm ellipsis spacer" title={p.hash}>
            {p.hash}
          </code>
        </div>
      )}
      {p.dir && (
        <div className="row" style={{ gap: 8 }}>
          <span className="t-label muted">{t("desktop.plugin.audit_dir")}</span>
          <code className="t-body-sm ellipsis spacer" title={p.dir}>
            {p.dir}
          </code>
        </div>
      )}
      {p.cli && p.cli.commands.length > 0 && (
        <div className="stack" style={{ gap: 4 }}>
          <span className="t-label muted">{t("desktop.plugin.audit_commands")}</span>
          <div className="list">
            {p.cli.commands.map((c) => (
              <div key={c.name} className="rule">
                <code className="t-body-sm">{c.usage || c.name}</code>
                {c.summary && <span className="t-body-sm muted ellipsis spacer">{c.summary}</span>}
                {c.writesWorkspace && (
                  <Chip className="static" tone="warn">
                    {t("desktop.plugin.cap_writes")}
                  </Chip>
                )}
                {c.network && (
                  <Chip className="static" tone="warn">
                    {t("desktop.plugin.cap_network")}
                  </Chip>
                )}
              </div>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

function PluginCardActions({
  pluginName,
  busy,
  orgDisabled,
  expanded,
  isTrustedClean,
  onToggleExpand,
  onReview,
  onRevoke,
  onUpdate,
  onRemove,
}: {
  pluginName: string;
  busy: boolean;
  orgDisabled: boolean;
  expanded: boolean;
  isTrustedClean: boolean;
  onToggleExpand: () => void;
  onReview: () => void;
  onRevoke: () => void;
  onUpdate: () => void;
  onRemove: () => void;
}) {
  return (
    <div className="row" style={{ gap: 6, flexWrap: "wrap" }}>
      <Button small icon={expanded ? mdiChevronDown : mdiChevronRight} onClick={onToggleExpand}>
        {t(expanded ? "desktop.settings.plugins.details_hide" : "desktop.settings.plugins.details_show")}
      </Button>
      <span className="spacer" />
      {isTrustedClean ? (
        <>
          <Button small icon={mdiShieldCheckOutline} disabled={busy} onClick={onReview}>
            {t("desktop.settings.plugins.review")}
          </Button>
          <Button small icon={mdiShieldOffOutline} danger disabled={busy} onClick={onRevoke}>
            {t("desktop.settings.plugins.revoke_trust")}
          </Button>
        </>
      ) : (
        <Button small variant="tonal" icon={mdiShieldCheckOutline} disabled={busy} onClick={onReview}>
          {t("desktop.settings.plugins.review_trust")}
        </Button>
      )}
      <Button small icon={mdiRefresh} disabled={busy || orgDisabled} onClick={onUpdate}>
        {t("desktop.settings.plugins.update")}
      </Button>
      <IconButton icon={mdiDeleteOutline} label={t("desktop.settings.plugins.remove", { name: pluginName })} small disabled={busy || orgDisabled} onClick={onRemove} />
    </div>
  );
}

/** Card for one installed plugin with trust status, preference switches, and audit details. */
export function InstalledPluginCard(props: InstalledPluginCardProps) {
  const { plugin: p, busy, orgDisabled, expanded, onToggleEnabled, onSetReviewWrites, onSetAllowAgentTools } = props;
  const isTrustedClean = p.trusted && !p.hashChanged && !p.hasSymlink;
  return (
    <div className="card stack" style={{ gap: 10 }}>
      <div className="row" style={{ gap: 8, flexWrap: "wrap" }}>
        <div className="stack spacer" style={{ gap: 2, minWidth: 160 }}>
          <div className="row" style={{ gap: 6, flexWrap: "wrap" }}>
            <strong>{p.name}</strong>
            {p.version && <span className="t-body-sm muted">{p.version}</span>}
            <TrustChip plugin={p} />
          </div>
          {p.source && (
            <code className="t-body-sm muted ellipsis" title={p.source}>
              {p.source}
            </code>
          )}
          {p.description && <span className="t-body-sm muted">{p.description}</span>}
        </div>
        <Switch label={t("desktop.settings.plugins.enable", { name: p.name })} checked={p.enabled} disabled={busy || orgDisabled} onChange={onToggleEnabled} />
      </div>

      {p.problem && (
        <div className="card error row" style={{ gap: 6 }}>
          <Icon path={mdiAlertCircleOutline} size="sm" />
          <span className="t-body-sm">{p.problem}</span>
        </div>
      )}

      <PluginComponentChips plugin={p} />

      <PluginPreferences
        plugin={p}
        busy={busy}
        orgDisabled={orgDisabled}
        isTrustedClean={isTrustedClean}
        onSetReviewWrites={onSetReviewWrites}
        onSetAllowAgentTools={onSetAllowAgentTools}
      />

      <PluginCardActions
        pluginName={p.name}
        busy={busy}
        orgDisabled={orgDisabled}
        expanded={expanded}
        isTrustedClean={isTrustedClean}
        onToggleExpand={props.onToggleExpand}
        onReview={props.onReview}
        onRevoke={props.onRevoke}
        onUpdate={props.onUpdate}
        onRemove={props.onRemove}
      />

      {expanded && <PluginExpandedDetails plugin={p} />}
    </div>
  );
}
