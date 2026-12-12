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

import { createPortal } from "react-dom";
import { mdiAlertCircleOutline, mdiDeleteOutline, mdiDownload, mdiPackageVariantClosed, mdiPlus } from "@mdi/js";
import { Button, Chip, Dialog, Icon, IconButton } from "@blitz/webui";
import type { PluginMarketplace } from "./gen/blitz/v1/config_pb";
import type { PluginReview } from "./gen/blitz/v1/workspace_pb";
import { t, tn } from "./i18n";
import { PluginAuditDetails } from "./PluginDialog";

/** Props for the marketplaces management section in Settings › Resources › Plugins. */
export interface PluginMarketplacesSectionProps {
  marketplaces: PluginMarketplace[];
  marketUrl: string;
  busy: boolean;
  orgDisabled: boolean;
  onMarketUrlChange: (url: string) => void;
  onAdd: () => void;
  onRemove: (name: string) => void;
  onInstall: (source: string) => void;
}

function MarketplaceCard({
  marketplace: m,
  disabled,
  onRemove,
  onInstall,
}: {
  marketplace: PluginMarketplace;
  disabled: boolean;
  onRemove: () => void;
  onInstall: (source: string) => void;
}) {
  return (
    <div className="card stack" style={{ gap: 8 }}>
      <div className="row" style={{ gap: 8 }}>
        <strong>{m.name}</strong>
        <code className="t-body-sm ellipsis spacer muted" title={m.url}>
          {m.url}
        </code>
        <Chip className="static">{tn("desktop.settings.plugins.marketplace_count", m.plugins.length)}</Chip>
        <IconButton icon={mdiDeleteOutline} label={t("desktop.settings.plugins.marketplace_remove", { name: m.name })} small disabled={disabled} onClick={onRemove} />
      </div>
      {m.plugins.length > 0 && (
        <div className="list">
          {m.plugins.map((entry) => (
            <div key={entry.name} className="rule">
              <div className="stack spacer" style={{ gap: 2, minWidth: 0 }}>
                <span>
                  <strong>{entry.name}</strong> {entry.version && <span className="t-body-sm muted">{entry.version}</span>}
                </span>
                {entry.description && <span className="t-body-sm muted ellipsis">{entry.description}</span>}
              </div>
              <Button small icon={mdiDownload} disabled={disabled} onClick={() => onInstall(`${entry.name}@${m.name}`)}>
                {t("desktop.settings.plugins.marketplace_install")}
              </Button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

/** Marketplaces list and add-marketplace form for Settings › Resources › Plugins. */
export function PluginMarketplacesSection({
  marketplaces,
  marketUrl,
  busy,
  orgDisabled,
  onMarketUrlChange,
  onAdd,
  onRemove,
  onInstall,
}: PluginMarketplacesSectionProps) {
  const disabled = busy || orgDisabled;
  return (
    <section className="stack" style={{ gap: 8 }}>
      <span className="t-title-sm">{t("desktop.settings.plugins.marketplaces")}</span>
      {marketplaces.length === 0 ? (
        <p className="t-body-sm muted">{t("desktop.settings.plugins.marketplaces_none")}</p>
      ) : (
        <div className="stack" style={{ gap: 8 }}>
          {marketplaces.map((m) => (
            <MarketplaceCard key={m.name} marketplace={m} disabled={disabled} onRemove={() => onRemove(m.name)} onInstall={onInstall} />
          ))}
        </div>
      )}
      <div className="card stack" style={{ gap: 8 }}>
        <label className="field">
          <span className="t-label">{t("desktop.settings.plugins.marketplace_url")}</span>
          <input
            className="input mono"
            value={marketUrl}
            disabled={disabled}
            onChange={(e) => onMarketUrlChange(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && marketUrl.trim() && onAdd()}
            placeholder={t("desktop.settings.plugins.marketplace_placeholder")}
            spellCheck={false}
          />
        </label>
        <div className="row" style={{ justifyContent: "flex-end" }}>
          <Button small variant="filled" icon={mdiPlus} disabled={disabled || !marketUrl.trim()} onClick={onAdd}>
            {t("desktop.settings.plugins.marketplace_add")}
          </Button>
        </div>
      </div>
    </section>
  );
}

/** Form card for installing a plugin by source URL, path, or marketplace reference. */
export function InstallSourceSection({
  value,
  disabled,
  onChange,
  onPreview,
}: {
  value: string;
  disabled: boolean;
  onChange: (v: string) => void;
  onPreview: () => void;
}) {
  return (
    <section className="stack" style={{ gap: 8 }}>
      <span className="t-title-sm">{t("desktop.settings.plugins.install_title")}</span>
      <div className="card stack" style={{ gap: 8 }}>
        <label className="field">
          <span className="t-label">{t("desktop.settings.plugins.install_source")}</span>
          <input
            className="input mono"
            value={value}
            disabled={disabled}
            onChange={(e) => onChange(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && value.trim() && onPreview()}
            placeholder={t("desktop.settings.plugins.install_placeholder")}
            spellCheck={false}
          />
        </label>
        <div className="row" style={{ justifyContent: "flex-end" }}>
          <Button small variant="filled" icon={mdiDownload} disabled={disabled || !value.trim()} onClick={onPreview}>
            {t("desktop.settings.plugins.install_preview")}
          </Button>
        </div>
      </div>
    </section>
  );
}

/** Two-phase install preview and confirmation modal displaying plugin audit details. */
export function InstallPreviewDialog({
  review,
  busy,
  onCancel,
  onConfirm,
}: {
  review: PluginReview;
  busy: boolean;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  return createPortal(
    <Dialog
      title={t("desktop.settings.plugins.install_confirm_title", { name: review.version ? `${review.name} ${review.version}` : review.name })}
      icon={mdiPackageVariantClosed}
      wide
      onClose={onCancel}
      footer={
        <>
          <Button disabled={busy} onClick={onCancel}>
            {t("desktop.cancel")}
          </Button>
          <Button variant="filled" icon={mdiDownload} disabled={busy || review.hasSymlink} onClick={onConfirm}>
            {t("desktop.settings.plugins.install_confirm")}
          </Button>
        </>
      }
    >
      <div className="stack" style={{ gap: 12 }}>
        {review.runsCode && (
          <div className="card warn row" style={{ gap: 8 }}>
            <Icon path={mdiAlertCircleOutline} />
            <span className="t-body-sm">{t("desktop.settings.plugins.install_runs_code")}</span>
          </div>
        )}
        <PluginAuditDetails review={review} />
      </div>
    </Dialog>,
    document.body,
  );
}
