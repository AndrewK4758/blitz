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

import { useCallback, useEffect, useState } from "react";
import { mdiAlertCircleOutline, mdiRefresh } from "@mdi/js";
import { Button, Icon, useSnackbar } from "@blitz/webui";
import { config } from "./api";
import { message } from "./errors";
import { configChanged } from "./events";
import type { InstalledPlugin, PluginMarketplace } from "./gen/blitz/v1/config_pb";
import type { PluginReview } from "./gen/blitz/v1/workspace_pb";
import { t, tn } from "./i18n";
import { InstalledPluginCard } from "./InstalledPluginCard";
import { PluginTrustDialog } from "./PluginDialog";
import { InstallPreviewDialog, InstallSourceSection, PluginMarketplacesSection } from "./PluginMarketplacesSection";

function usePluginInstall({
  load,
  snack,
  setBusy,
}: {
  load: () => Promise<void>;
  snack: ReturnType<typeof useSnackbar>;
  setBusy: (b: boolean) => void;
}) {
  const [installSource, setInstallSource] = useState("");
  const [installPreview, setInstallPreview] = useState<{ source: string; review: PluginReview } | null>(null);

  const previewInstall = async (source: string) => {
    const src = source.trim();
    if (!src) return;
    setBusy(true);
    try {
      const res = await config.installPlugin({ source: src, confirm: false, expectedHash: "" });
      if (res.needsConfirm && res.review) {
        setInstallPreview({ source: src, review: res.review });
        return;
      }
      if (res.plugin) {
        setInstallSource("");
        snack(t("desktop.settings.plugins.installed_ok", { name: res.plugin.name, version: res.plugin.version }));
        configChanged({ dir: "" });
        await load();
      }
    } catch (e) {
      snack(message(e), { error: true });
    } finally {
      setBusy(false);
    }
  };

  const confirmInstall = async () => {
    if (!installPreview) return;
    const { source, review } = installPreview;
    setBusy(true);
    try {
      const res = await config.installPlugin({ source, confirm: true, expectedHash: review.hash });
      setInstallPreview(null);
      setInstallSource("");
      snack(t("desktop.settings.plugins.installed_ok", { name: res.plugin?.name ?? review.name, version: res.plugin?.version ?? review.version }));
      configChanged({ dir: "" });
      await load();
    } catch (e) {
      snack(message(e), { error: true });
    } finally {
      setBusy(false);
    }
  };

  return { installSource, setInstallSource, installPreview, setInstallPreview, previewInstall, confirmInstall };
}

function usePluginSettings() {
  const snack = useSnackbar();
  const [plugins, setPlugins] = useState<InstalledPlugin[]>([]);
  const [marketplaces, setMarketplaces] = useState<PluginMarketplace[]>([]);
  const [orgPluginsOff, setOrgPluginsOff] = useState(false);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [marketUrl, setMarketUrl] = useState("");
  const [reviewing, setReviewing] = useState<PluginReview | null>(null);

  const load = useCallback(async () => {
    try {
      const [installedRes, marketRes] = await Promise.all([
        config.listInstalledPlugins({}),
        config.listPluginMarketplaces({}).catch(() => undefined),
      ]);
      setPlugins(installedRes.plugins);
      setOrgPluginsOff(installedRes.orgPluginsOff);
      setMarketplaces(marketRes?.marketplaces ?? installedRes.marketplaces);
      setError("");
    } catch (e) {
      setError(message(e));
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const act = async (run: () => Promise<string | void>) => {
    setBusy(true);
    try {
      const note = await run();
      if (note) snack(note);
      configChanged({ dir: "" });
      await load();
    } catch (e) {
      snack(message(e), { error: true });
    } finally {
      setBusy(false);
    }
  };

  const openReview = async (name: string) => {
    setBusy(true);
    try {
      const res = await config.getPluginReview({ name, workspace: "" });
      if (res.review) setReviewing(res.review);
    } catch (e) {
      snack(message(e), { error: true });
    } finally {
      setBusy(false);
    }
  };

  const install = usePluginInstall({ load, snack, setBusy });
  const toggleExpand = (name: string) => setExpanded((cur) => ({ ...cur, [name]: !cur[name] }));
  const onReviewDone = (outcome: "trusted" | "revoked" | "cancelled") => {
    setReviewing(null);
    if (outcome === "cancelled") return;
    configChanged({ dir: "" });
    void load();
  };

  return {
    plugins, marketplaces, orgPluginsOff, error, busy, expanded, marketUrl, setMarketUrl,
    reviewing, act, openReview, toggleExpand, onReviewDone, ...install,
  };
}

function updatePluginsAction(act: ReturnType<typeof usePluginSettings>["act"], names: string[]) {
  return act(async () => {
    const res = await config.updatePlugins({ names, preview: false });
    if (res.problems.length) throw new Error(res.problems.join("\n"));
    return res.updated.length ? tn("desktop.settings.plugins.updated", res.updated.length) : t("desktop.settings.plugins.up_to_date");
  });
}

function InstalledPluginsSection({ state }: { state: ReturnType<typeof usePluginSettings> }) {
  const { plugins, busy, orgPluginsOff, expanded, toggleExpand, act, openReview } = state;
  const setEnabled = (name: string, enabled: boolean) =>
    void act(async () => {
      await config.setPluginEnabled({ name, enabled });
      return t(enabled ? "desktop.settings.plugins.enabled" : "desktop.settings.plugins.disabled", { name });
    });
  const setPrefs = (name: string, prefs: { reviewWrites?: boolean; allowAgentTools?: boolean }) =>
    void act(async () => {
      await config.setPluginPreferences({ name, ...prefs });
      return t("desktop.settings.plugins.prefs_saved", { name });
    });
  const revoke = (name: string) =>
    void act(async () => {
      await config.revokePluginTrust({ name, workspace: "" });
      return t("desktop.plugin.revoked", { name });
    });
  const remove = (name: string) =>
    void act(async () => {
      await config.removePlugin({ name });
      return t("desktop.settings.plugins.removed", { name });
    });

  return (
    <section className="stack" style={{ gap: 8 }}>
      <div className="row" style={{ gap: 8 }}>
        <span className="t-title-sm spacer">{t("desktop.settings.plugins.installed")}</span>
        {plugins.length > 0 && (
          <Button small icon={mdiRefresh} disabled={busy || orgPluginsOff} onClick={() => void updatePluginsAction(act, [])}>
            {t("desktop.settings.plugins.update_all")}
          </Button>
        )}
      </div>
      {plugins.length === 0 ? (
        <p className="t-body-sm muted">{t("desktop.settings.plugins.none")}</p>
      ) : (
        <div className="stack" style={{ gap: 10 }}>
          {plugins.map((p) => (
            <InstalledPluginCard
              key={p.name}
              plugin={p}
              busy={busy}
              orgDisabled={orgPluginsOff}
              expanded={!!expanded[p.name]}
              onToggleExpand={() => toggleExpand(p.name)}
              onToggleEnabled={(on) => setEnabled(p.name, on)}
              onReview={() => void openReview(p.name)}
              onRevoke={() => revoke(p.name)}
              onSetReviewWrites={(on) => setPrefs(p.name, { reviewWrites: on })}
              onSetAllowAgentTools={(on) => setPrefs(p.name, { allowAgentTools: on })}
              onUpdate={() => void updatePluginsAction(act, [p.name])}
              onRemove={() => remove(p.name)}
            />
          ))}
        </div>
      )}
    </section>
  );
}

/**
 * Settings › Resources › Plugins (spec_033_plugins PLG-55; spec_024_desktop DSK-126):
 * install, enable/disable, update, remove, review/trust/revoke plugins, configure
 * `review_writes` and `allow_agent_tools` switches, and manage marketplaces.
 */
export function PluginSettings() {
  const state = usePluginSettings();
  const addMarketplace = () =>
    void state.act(async () => {
      const res = await config.addPluginMarketplace({ url: state.marketUrl.trim() });
      state.setMarketUrl("");
      return t("desktop.settings.plugins.marketplace_added", { name: res.marketplace?.name ?? "" });
    });
  const removeMarketplace = (name: string) =>
    void state.act(async () => {
      await config.removePluginMarketplace({ name });
      return t("desktop.settings.plugins.marketplace_removed", { name });
    });

  return (
    <div className="stack plugin-settings" style={{ gap: 16 }}>
      <p className="t-body-sm muted">{t("desktop.settings.plugins.intro")}</p>
      {state.orgPluginsOff && (
        <div className="card warn row" role="status" style={{ gap: 8 }}>
          <Icon path={mdiAlertCircleOutline} />
          <span className="t-body-sm">{t("desktop.settings.plugins.org_disabled")}</span>
        </div>
      )}
      {state.error && <p className="error-text">{state.error}</p>}
      {state.reviewing && <PluginTrustDialog review={state.reviewing} onDone={state.onReviewDone} />}
      {state.installPreview && (
        <InstallPreviewDialog
          review={state.installPreview.review}
          busy={state.busy}
          onCancel={() => state.setInstallPreview(null)}
          onConfirm={() => void state.confirmInstall()}
        />
      )}
      <InstalledPluginsSection state={state} />
      <InstallSourceSection
        value={state.installSource}
        disabled={state.busy || state.orgPluginsOff}
        onChange={state.setInstallSource}
        onPreview={() => void state.previewInstall(state.installSource)}
      />
      <PluginMarketplacesSection
        marketplaces={state.marketplaces}
        marketUrl={state.marketUrl}
        busy={state.busy}
        orgDisabled={state.orgPluginsOff}
        onMarketUrlChange={state.setMarketUrl}
        onAdd={addMarketplace}
        onRemove={removeMarketplace}
        onInstall={(source) => void state.previewInstall(source)}
      />
    </div>
  );
}
