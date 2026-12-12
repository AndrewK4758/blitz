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

// Implements: DESK-09, SRV-07, SES-64, SES-65, DSK-121, DSK-122, DSK-123
import {
  mdiAlertCircleOutline,
  mdiCheckCircleOutline,
  mdiChevronDown,
  mdiClockOutline,
  mdiEyeOffOutline,
  mdiEyeOutline,
  mdiOpenInNew,
  mdiRefresh,
  mdiSourcePull,
} from "@mdi/js";
import { useCallback, useEffect, useState } from "react";
import { Button, Icon, Menu, useSnackbar, type MenuEntry } from "@blitz/webui";
import { workspaces } from "./api";
import { message as errorMessage } from "./errors";
import { openWeb } from "./events";
import type { GetPullRequestResponse, PullRequestCheck, PullRequestInfo } from "./gen/blitz/v1/workspace_pb";
import { t, tn } from "./i18n";
import { PullRequestDialog } from "./PullRequestDialog";

/** Aggregated CI check rollup for a pull request badge (Implements: DESK-09, DSK-122). */
export interface CheckSummary {
  state: "none" | "pass" | "fail" | "pending";
  total: number;
  passed: number;
  failed: number;
  pending: number;
}

/** Summarizes CI check runs into pass, fail, pending, or none (Implements: DESK-09, DSK-122). */
export function summarizeChecks(checks: readonly PullRequestCheck[]): CheckSummary {
  if (checks.length === 0) return { state: "none", total: 0, passed: 0, failed: 0, pending: 0 };
  let passed = 0;
  let failed = 0;
  let pending = 0;
  for (const c of checks) {
    const conc = c.conclusion.toLowerCase();
    if (conc === "failure" || conc === "timed_out" || conc === "action_required" || conc === "startup_failure") {
      failed++;
    } else if (conc === "success" || conc === "neutral" || conc === "skipped") {
      passed++;
    } else {
      pending++;
    }
  }
  const state = failed > 0 ? "fail" : pending > 0 ? "pending" : "pass";
  return { state, total: checks.length, passed, failed, pending };
}

function checkSummaryLabel(s: CheckSummary): string {
  if (s.state === "none") return t("desktop.pr.checks_none");
  if (s.state === "fail") return t("desktop.pr.checks_failed", { failed: s.failed, passed: s.passed, total: s.total });
  if (s.state === "pending") return t("desktop.pr.checks_pending", { pending: s.pending, passed: s.passed, total: s.total });
  return t("desktop.pr.checks_passed", { passed: s.passed, total: s.total });
}

function checkIcon(s: CheckSummary): string | null {
  if (s.state === "fail") return mdiAlertCircleOutline;
  if (s.state === "pending") return mdiClockOutline;
  if (s.state === "pass") return mdiCheckCircleOutline;
  return null;
}

function prMetaLine(pr: PullRequestInfo): string {
  const parts: string[] = [];
  if (pr.draft) parts.push(t("desktop.pr.state_draft"));
  else if (pr.state === "MERGED") parts.push(t("desktop.pr.state_merged"));
  else if (pr.state === "CLOSED") parts.push(t("desktop.pr.state_closed"));
  else parts.push(t("desktop.pr.state_open"));

  if (pr.reviewDecision === "APPROVED") parts.push(t("desktop.pr.review_approved"));
  else if (pr.reviewDecision === "CHANGES_REQUESTED") parts.push(t("desktop.pr.review_changes"));
  else if (pr.reviewDecision === "REVIEW_REQUIRED") parts.push(t("desktop.pr.review_required"));

  if (pr.mergeable === "CONFLICTING") parts.push(t("desktop.pr.merge_conflict"));
  else if (pr.mergeable === "MERGEABLE") parts.push(t("desktop.pr.merge_clean"));

  if (pr.comments.length > 0) parts.push(tn("desktop.pr.comments", pr.comments.length));
  return parts.join(" · ");
}

/** Props for PullRequestControl. */
export interface PullRequestControlProps {
  dir: string;
  sessionId?: string;
  baseRef?: string;
  initialWatch?: boolean;
  refreshTick?: number;
  compact?: boolean;
  onPullRequestChange?: (pr: PullRequestInfo | undefined) => void;
}

/**
 * Toolbar / header control showing either a Create PR button (when the branch
 * has commits ahead of base) or a PR #N status badge with CI check indicator
 * and opt-in Watch PR toggle (Implements: DESK-09, SRV-07, DSK-121, DSK-122, DSK-123).
 */
export function PullRequestControl({
  dir,
  sessionId = "",
  baseRef = "",
  initialWatch = false,
  refreshTick = 0,
  compact = false,
  onPullRequestChange,
}: PullRequestControlProps) {
  const snack = useSnackbar();
  const [status, setStatus] = useState<GetPullRequestResponse | null>(null);
  const [watching, setWatching] = useState(initialWatch);
  const [toggling, setToggling] = useState(false);
  const [dialogOpen, setDialogOpen] = useState(false);

  useEffect(() => {
    setWatching(initialWatch);
  }, [initialWatch, sessionId]);

  const load = useCallback(async () => {
    try {
      const r = await workspaces.getPullRequest({ workspace: dir, baseRef });
      setStatus(r);
      onPullRequestChange?.(r.pullRequest);
    } catch {
      setStatus(null);
    }
  }, [dir, baseRef, onPullRequestChange]);

  useEffect(() => {
    let live = true;
    workspaces
      .getPullRequest({ workspace: dir, baseRef })
      .then((r) => {
        if (!live) return;
        setStatus(r);
        onPullRequestChange?.(r.pullRequest);
      })
      .catch(() => {
        if (live) setStatus(null);
      });
    return () => {
      live = false;
    };
  }, [dir, baseRef, refreshTick, onPullRequestChange]);

  const pr = status?.pullRequest;

  const toggleWatch = async () => {
    if (!pr || toggling) return;
    const next = !watching;
    setToggling(true);
    try {
      const res = await workspaces.setWatchPullRequest({
        workspace: dir,
        sessionId,
        prNumber: pr.number,
        watch: next,
      });
      setWatching(res.watch);
      snack(t(res.watch ? "desktop.pr.watching_enabled" : "desktop.pr.watching_disabled", { number: pr.number }));
    } catch (e) {
      snack(errorMessage(e), { error: true });
    } finally {
      setToggling(false);
    }
  };

  if (pr) {
    const checks = summarizeChecks(pr.checks);
    const ciIcon = checkIcon(checks);
    const items: MenuEntry[] = [
      { heading: t("desktop.pr.badge_title", { number: pr.number, title: pr.title }) },
      { heading: prMetaLine(pr) },
      { heading: checkSummaryLabel(checks) },
      "divider",
      {
        label: watching ? t("desktop.pr.watch_off") : t("desktop.pr.watch_on"),
        detail: watching ? t("desktop.pr.watch_off_detail", { number: pr.number }) : t("desktop.pr.watch_on_detail"),
        icon: watching ? mdiEyeOffOutline : mdiEyeOutline,
        on: watching,
        disabled: toggling,
        onSelect: () => void toggleWatch(),
      },
      ...(pr.url
        ? [
            {
              label: t("desktop.pr.open_github"),
              icon: mdiOpenInNew,
              onSelect: () => openWeb({ dir, url: pr.url }),
            },
          ]
        : []),
      {
        label: t("desktop.pr.refresh"),
        icon: mdiRefresh,
        onSelect: () => void load(),
      },
    ];
    return (
      <Menu
        placement="down end"
        className="wide-menu"
        items={items}
        trigger={(p) => (
          <button
            type="button"
            className={`pr-badge pr-ci-${checks.state} ${watching ? "watching" : ""} ${compact ? "t-label-sm" : "btn small outlined"}`}
            title={t("desktop.pr.badge_title", { number: pr.number, title: pr.title })}
            aria-label={t("desktop.pr.status_menu")}
            {...p}
          >
            <Icon path={mdiSourcePull} size="sm" />
            <span>{t("desktop.pr.badge", { number: pr.number })}</span>
            {ciIcon && <Icon path={ciIcon} size="sm" className={`pr-ci-icon pr-ci-${checks.state}`} />}
            {watching && <Icon path={mdiEyeOutline} size="sm" className="pr-watch-icon" />}
            <Icon path={mdiChevronDown} size="sm" />
          </button>
        )}
      />
    );
  }

  const canOfferCreate = (status?.commitsAhead ?? 0) > 0;
  if (!canOfferCreate) return null;

  return (
    <>
      <Button variant="tonal" small icon={mdiSourcePull} onClick={() => setDialogOpen(true)}>
        {t("desktop.pr.create")}
      </Button>
      {dialogOpen && (
        <PullRequestDialog
          dir={dir}
          defaultBase={baseRef || status?.baseBranch || ""}
          sessionId={sessionId}
          onClose={() => setDialogOpen(false)}
          onCreated={() => void load()}
        />
      )}
    </>
  );
}
