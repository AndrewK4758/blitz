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

// Implements: SRV-08
import { useEffect, useState } from "react";
import { mdiChartBar } from "@mdi/js";
import { Button, Drawer, Segmented } from "@blitz/webui";
import { sessions } from "./api";
import { message } from "./errors";
import type { AggregateUsageResponse, UsageBucket, UsageGroup } from "./gen/blitz/v1/session_pb";
import { t } from "./i18n";
import { dollars, tokens } from "./status";

/** Historical aggregation windows supported by SessionService.AggregateUsage. */
export type UsageWindow = "24h" | "7d" | "30d" | "90d";

type UsageScope = "workspace" | "all";

const knownPurposes = new Set(["turn", "compaction", "review", "task", "speech", "image", "search", "before"]);

function totalSpendOf(u?: { costUsd: number; searchCostUsd: number }): number {
  return (u?.costUsd ?? 0) + (u?.searchCostUsd ?? 0);
}

function formatBucketLabel(label: string): string {
  // Hourly: "2026-12-11T15:00Z" -> "15:00"; Daily: "2026-12-11" -> "12-11"
  const tIdx = label.indexOf("T");
  if (tIdx >= 0) return label.slice(tIdx + 1, tIdx + 6);
  return label.length >= 10 ? label.slice(5, 10) : label;
}

function modelLabel(name: string): string {
  return name === "search" || name === "before" ? t(`cost.purpose.${name}`) : name;
}

function purposeLabel(name: string): string {
  return knownPurposes.has(name) ? t(`cost.purpose.${name}`) : name;
}

function UsageTrend({ buckets }: { buckets: readonly UsageBucket[] }) {
  if (buckets.length === 0) return null;
  const maxCost = Math.max(...buckets.map((b) => totalSpendOf(b.usage)), 0);
  const maxTokens = Math.max(...buckets.map((b) => Number((b.usage?.input ?? 0n) + (b.usage?.output ?? 0n))), 1);
  return (
    <section className="card stack usage-section">
      <span className="t-label">{t("desktop.usage_history.trend")}</span>
      <div className="usage-bars" role="list" aria-label={t("desktop.usage_history.trend")}>
        {buckets.map((b) => {
          const spend = totalSpendOf(b.usage);
          const tok = Number((b.usage?.input ?? 0n) + (b.usage?.output ?? 0n));
          const ratio = maxCost > 0 ? spend / maxCost : tok / maxTokens;
          const pct = Math.max(4, Math.round(ratio * 100));
          const tip = `${b.label} · ${dollars(spend)} · ${tokens(tok)}`;
          return (
            <div key={b.label} className="usage-bar-col" role="listitem" title={tip}>
              <div className="usage-bar-track">
                <div className="usage-bar-fill" style={{ height: `${pct}%` }} />
              </div>
              <span className="t-label-sm muted usage-bar-label">{formatBucketLabel(b.label)}</span>
            </div>
          );
        })}
      </div>
    </section>
  );
}

function GroupBreakdown({ heading, groups, labelOf }: { heading: string; groups: readonly UsageGroup[]; labelOf: (name: string) => string }) {
  if (groups.length === 0) return null;
  const maxSpend = Math.max(...groups.map((g) => totalSpendOf(g.usage)), 0);
  return (
    <section className="card stack usage-section">
      <span className="t-label">{heading}</span>
      <div className="stack" style={{ gap: 10 }}>
        {groups.map((g) => {
          const spend = totalSpendOf(g.usage);
          const calls = g.usage?.calls ?? 0;
          const tok = (g.usage?.input ?? 0n) + (g.usage?.output ?? 0n);
          const share = maxSpend > 0 ? Math.min(100, Math.round((spend / maxSpend) * 100)) : 0;
          return (
            <div key={g.name} className="stack usage-group-row">
              <div className="row" style={{ justifyContent: "space-between", gap: 8 }}>
                <span className="t-body-sm ellipsis">{labelOf(g.name)}</span>
                <span className="t-body-sm">{dollars(spend)}</span>
              </div>
              <div className="progress-bar" aria-hidden="true">
                <span style={{ width: `${share}%` }} />
              </div>
              <span className="t-label-sm muted">{t("desktop.usage_history.calls_tokens", { calls, tokens: tokens(tok) })}</span>
            </div>
          );
        })}
      </div>
    </section>
  );
}

/**
 * Historical usage and cost analytics across saved session ledgers
 * (<id>.usage.jsonl) over 24h / 7d / 30d / 90d windows (Implements: SRV-08).
 */
export function UsageDrawer({ dir = "", onClose }: { dir?: string; onClose: () => void }) {
  const [windowKey, setWindowKey] = useState<UsageWindow>("7d");
  const [scope, setScope] = useState<UsageScope>(dir ? "workspace" : "all");
  const [reloadTick, setReloadTick] = useState(0);
  const [data, setData] = useState<AggregateUsageResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    let live = true;
    setLoading(true);
    setError("");
    sessions
      .aggregateUsage({
        workspace: dir,
        window: windowKey,
        all: !dir || scope === "all",
      })
      .then(
        (res) => {
          if (!live) return;
          setData(res);
          setLoading(false);
        },
        (e) => {
          if (!live) return;
          setError(message(e));
          setLoading(false);
        },
      );
    return () => {
      live = false;
    };
  }, [dir, windowKey, scope, reloadTick]);

  const total = data?.total;
  const totalCost = totalSpendOf(total);
  const hasUsage = !!total && (total.calls > 0 || total.searchQueries > 0);
  const cachePct = Math.round((data?.cacheHitRate ?? 0) * 100);
  const tierSavingsPct =
    data && data.frontierBaselineUsd > 0 && data.tierSavingsUsd > 0 ? Math.round((data.tierSavingsUsd / data.frontierBaselineUsd) * 100) : 0;

  return (
    <Drawer title={t("desktop.usage_history.title")} icon={mdiChartBar} onClose={onClose} className="usage-drawer">
      <div className="stack" style={{ gap: 14 }}>
        <div className="row usage-controls">
          <Segmented<UsageWindow>
            label={t("desktop.usage_history.window")}
            value={windowKey}
            onChange={setWindowKey}
            options={[
              { value: "24h", label: t("desktop.usage_history.window.24h") },
              { value: "7d", label: t("desktop.usage_history.window.7d") },
              { value: "30d", label: t("desktop.usage_history.window.30d") },
              { value: "90d", label: t("desktop.usage_history.window.90d") },
            ]}
          />
          {dir && (
            <Segmented<UsageScope>
              label={t("desktop.usage_history.scope")}
              value={scope}
              onChange={setScope}
              options={[
                { value: "workspace", label: t("desktop.usage_history.scope.workspace") },
                { value: "all", label: t("desktop.usage_history.scope.all") },
              ]}
            />
          )}
        </div>

        {loading && <p className="t-body-sm muted">{t("desktop.usage_history.loading")}</p>}

        {!loading && error && (
          <div className="card stack usage-section">
            <p className="t-body-sm error-text">{error}</p>
            <div>
              <Button onClick={() => setReloadTick((n) => n + 1)}>{t("desktop.usage_history.retry")}</Button>
            </div>
          </div>
        )}

        {!loading && !error && !hasUsage && <p className="t-body-sm muted">{t("desktop.usage_history.empty")}</p>}

        {!loading && !error && hasUsage && data && total && (
          <>
            <div className="usage-kpi-grid">
              <section className="card stack usage-kpi">
                <span className="t-label">{t("desktop.usage_history.total_cost")}</span>
                <span className="usage-kpi-value">{dollars(totalCost)}</span>
                <span className="t-label-sm muted">{t("desktop.usage_history.sessions_calls", { sessions: data.sessions, calls: total.calls })}</span>
                {total.unpriced > 0 && <span className="t-label-sm muted">{t("desktop.usage_history.unpriced_note", { count: total.unpriced })}</span>}
              </section>

              <section className="card stack usage-kpi">
                <span className="t-label">{t("desktop.usage_history.tokens")}</span>
                <span className="usage-kpi-value">{tokens(total.input + total.output)}</span>
                <dl className="usage-token-list t-label-sm">
                  <div>
                    <dt className="muted">{t("desktop.usage_history.tokens_input")}</dt>
                    <dd>{tokens(total.input)}</dd>
                  </div>
                  <div>
                    <dt className="muted">{t("desktop.usage_history.tokens_cached")}</dt>
                    <dd>{tokens(total.cached)}</dd>
                  </div>
                  {total.cacheWrite > 0n && (
                    <div>
                      <dt className="muted">{t("desktop.usage_history.tokens_cache_write")}</dt>
                      <dd>{tokens(total.cacheWrite)}</dd>
                    </div>
                  )}
                  <div>
                    <dt className="muted">{t("desktop.usage_history.tokens_output")}</dt>
                    <dd>{tokens(total.output)}</dd>
                  </div>
                  {total.reasoning > 0n && (
                    <div>
                      <dt className="muted">{t("desktop.usage_history.tokens_reasoning")}</dt>
                      <dd>{tokens(total.reasoning)}</dd>
                    </div>
                  )}
                </dl>
              </section>

              <section className="card stack usage-kpi">
                <span className="t-label">{t("desktop.usage_history.cache_hit")}</span>
                <span className="usage-kpi-value">{`${cachePct}%`}</span>
                <span className="t-label-sm muted">{t("desktop.usage_history.cache_saved", { amount: dollars(data.cacheSavingsUsd) })}</span>
              </section>

              <section className="card stack usage-kpi">
                <span className="t-label">{t("desktop.usage_history.tier_savings")}</span>
                <span className="usage-kpi-value">{dollars(data.tierSavingsUsd)}</span>
                <span className="t-label-sm muted">
                  {data.tierSavingsUsd > 0 && data.frontierModel
                    ? t("desktop.usage_history.tier_baseline", {
                        baseline: dollars(data.frontierBaselineUsd),
                        model: data.frontierModel,
                        percent: tierSavingsPct,
                      })
                    : t("desktop.usage_history.tier_none")}
                </span>
              </section>
            </div>

            <UsageTrend buckets={data.buckets} />
            <GroupBreakdown heading={t("desktop.usage_history.by_model")} groups={data.byModel} labelOf={modelLabel} />
            <GroupBreakdown heading={t("desktop.usage_history.by_purpose")} groups={data.byPurpose} labelOf={purposeLabel} />
          </>
        )}
      </div>
    </Drawer>
  );
}
