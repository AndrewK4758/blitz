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

// The chat history menu and pinnable sidebar: the workspace's saved chats
// and workers' runs, searched and filtered, grouped into collapsible lifecycle
// sections (Pinned, Working, Active, Snoozed, Settled), opened with a click,
// updated with row lifecycle actions, and deleted one at a time or in batch.
// Rules in history.ts (Implements: DESK-10, SES-62, SES-63, DSK-124).
import { useMemo, useState } from "react";
import { createPortal } from "react-dom";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import {
  mdiAlertCircleOutline,
  mdiBellOutline,
  mdiCheckCircleOutline,
  mdiChevronDown,
  mdiChevronRight,
  mdiClockOutline,
  mdiDeleteOutline,
  mdiDotsVertical,
  mdiEyeOutline,
  mdiHistory,
  mdiLoading,
  mdiMagnify,
  mdiPin,
  mdiPinOutline,
  mdiRestore,
  mdiSleep,
  mdiSourceBranch,
} from "@mdi/js";
import type { SessionInfo } from "./gen/blitz/v1/session_pb";
import {
  deletable,
  filterHistory,
  groupHistory,
  historyCounts,
  isSnoozeActive,
  snoozeTarget,
  toggleAll,
  type HistoryFilter,
  type LifecycleGroup,
} from "./history";
import { language, t, tn } from "./i18n";
import { Button, Icon, IconButton, Menu, Segmented, useAnchoredMenu, useKeptInWindow, type MenuEntry } from "@blitz/webui";

/** Lifecycle mutation payload for a session row (Implements: DESK-10, SES-62, SES-63). */
export interface LifecycleChange {
  pinned?: boolean;
  lifecycle?: "" | "snoozed" | "settled";
  snoozeUntil?: Date;
}

/** A session's name in the history: a snapshot's, else its title. */
export function chatTitle(s: SessionInfo): string {
  return s.snapshot ? `📸 ${s.snapshot}` : s.title || t("desktop.untitled");
}

function formatShortTime(d: Date): string {
  return d.toLocaleString(language(), { dateStyle: "short", timeStyle: "short" });
}

/**
 * Renders the contents of the history panel: search, filter tabs,
 * collapsible lifecycle sections, row actions, selection checkboxes, and batch delete controls.
 */
// Implements: DESK-10, SES-62, SES-63, DSK-124
export function HistoryContent({
  list,
  current,
  runningSessions,
  waitingSessions,
  backgroundSessions,
  onLoad,
  onDelete,
  onUpdateLifecycle,
  pinned,
  onTogglePin,
  onClose,
}: {
  list: SessionInfo[];
  current?: string;
  /** Sessions currently running a turn in the workspace (Implements: DESK-07, DSK-111). */
  runningSessions?: ReadonlySet<string>;
  /** Sessions currently waiting for user approval or question input. */
  waitingSessions?: ReadonlySet<string>;
  /** Sessions with an active background run (Implements: DESK-10, DSK-124). */
  backgroundSessions?: ReadonlySet<string>;
  onLoad: (id: string) => void;
  onDelete: (s: SessionInfo[]) => void;
  /** Updates a session's pin/snooze/settle lifecycle state (Implements: DESK-10, SES-62, SES-63). */
  onUpdateLifecycle?: (s: SessionInfo, change: LifecycleChange) => void | Promise<void>;
  pinned?: boolean;
  onTogglePin?: () => void;
  onClose?: () => void;
}) {
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<HistoryFilter>("all");
  const [ticked, setTicked] = useState<ReadonlySet<string>>(new Set());
  const [collapsed, setCollapsed] = useState<Partial<Record<LifecycleGroup, boolean>>>({});
  const shown = useMemo(() => filterHistory(list, filter, query), [list, filter, query]);
  const groups = useMemo(
    () => groupHistory(shown, { runningSessions, waitingSessions, backgroundSessions }),
    [shown, runningSessions, waitingSessions, backgroundSessions],
  );
  const counts = useMemo(() => historyCounts(list), [list]);
  const chosen = deletable(list, ticked, current).filter((s) => !runningSessions?.has(s.id));
  const shownTickable = shown.filter((s) => s.id !== current && !runningSessions?.has(s.id));
  const allTicked = shownTickable.length > 0 && shownTickable.every((s) => ticked.has(s.id));
  const someTicked = shownTickable.some((s) => ticked.has(s.id));
  const searching = query.trim().length > 0;
  const hasNonSettled = groups.some((g) => g.kind !== "settled");

  const isGroupCollapsed = (kind: LifecycleGroup): boolean => {
    if (searching) return false;
    const explicit = collapsed[kind];
    if (explicit !== undefined) return explicit;
    return kind === "settled" && hasNonSettled;
  };

  const toggleGroup = (kind: LifecycleGroup) => {
    setCollapsed((cur) => {
      const currentlyCollapsed = cur[kind] !== undefined ? cur[kind] : kind === "settled" && hasNonSettled;
      return { ...cur, [kind]: !currentlyCollapsed };
    });
  };

  const tick = (id: string, on: boolean) =>
    setTicked((cur) => {
      const next = new Set(cur);
      if (on) next.add(id);
      else next.delete(id);
      return next;
    });

  const remove = (s: SessionInfo[]) => {
    onClose?.();
    onDelete(s);
  };

  const when = (s: SessionInfo) => (s.updated ? ` · ${timestampDate(s.updated).toLocaleString(language(), { dateStyle: "medium", timeStyle: "short" })}` : "");

  const rowMenuItems = (s: SessionInfo, locked: boolean, snoozed: boolean): MenuEntry[] => {
    if (!onUpdateLifecycle) return [];
    const settled = s.lifecycle === "settled";
    const items: MenuEntry[] = [
      {
        label: t(s.pinned ? "desktop.chat.lifecycle.unpin" : "desktop.chat.lifecycle.pin"),
        icon: s.pinned ? mdiPinOutline : mdiPin,
        onSelect: () => void onUpdateLifecycle(s, { pinned: !s.pinned }),
      },
      "divider",
    ];
    if (!settled) {
      items.push(
        {
          label: t("desktop.chat.lifecycle.snooze_1h"),
          icon: mdiClockOutline,
          onSelect: () => void onUpdateLifecycle(s, { lifecycle: "snoozed", snoozeUntil: snoozeTarget("1h") }),
        },
        {
          label: t("desktop.chat.lifecycle.snooze_tomorrow"),
          icon: mdiSleep,
          onSelect: () => void onUpdateLifecycle(s, { lifecycle: "snoozed", snoozeUntil: snoozeTarget("tomorrow") }),
        },
      );
      if (snoozed) {
        items.push({
          label: t("desktop.chat.lifecycle.snooze_clear"),
          icon: mdiBellOutline,
          onSelect: () => void onUpdateLifecycle(s, { lifecycle: "" }),
        });
      }
      items.push({
        label: t("desktop.chat.lifecycle.settle"),
        icon: mdiCheckCircleOutline,
        onSelect: () => void onUpdateLifecycle(s, { lifecycle: "settled" }),
      });
    } else {
      items.push({
        label: t("desktop.chat.lifecycle.reactivate"),
        icon: mdiRestore,
        onSelect: () => void onUpdateLifecycle(s, { lifecycle: "" }),
      });
    }
    if (!locked) {
      items.push("divider", {
        label: t("desktop.chat.delete"),
        icon: mdiDeleteOutline,
        danger: true,
        onSelect: () => remove([s]),
      });
    }
    return items;
  };

  const renderRow = (s: SessionInfo) => {
    const here = s.id === current;
    const isRunning = !!runningSessions?.has(s.id);
    const isWaiting = !!waitingSessions?.has(s.id);
    const isBg = !!backgroundSessions?.has(s.id);
    const snoozed = isSnoozeActive(s);
    const settled = s.lifecycle === "settled";
    const locked = here || isRunning;
    const title = chatTitle(s);
    const wtLabel = s.worktreeBranch || s.worktree;
    const snoozeLabel = s.snoozeUntil ? t("desktop.chat.lifecycle.snoozed_until", { time: formatShortTime(timestampDate(s.snoozeUntil)) }) : t("desktop.chat.lifecycle.snoozed");

    return (
      <div
        key={s.id}
        className={`history-row ${here ? "on" : ""} ${ticked.has(s.id) && !locked ? "ticked" : ""} ${settled ? "settled" : ""} ${onUpdateLifecycle ? "has-lifecycle-actions" : ""}`}
      >
        <input
          type="checkbox"
          aria-label={t("desktop.chat.select", { title })}
          title={here ? t("desktop.chat.in_view") : isRunning ? t("desktop.chat.running") : undefined}
          checked={ticked.has(s.id) && !locked}
          disabled={locked}
          onChange={(e) => tick(s.id, e.target.checked)}
        />
        <button
          type="button"
          className={`menu-item ${here ? "on" : ""}`}
          title={s.worktreePath ? `${title} · ${s.worktreePath}` : title}
          onClick={() => {
            onClose?.();
            onLoad(s.id);
          }}
          onKeyDown={(e) => {
            if (!locked && (e.key === "Delete" || e.key === "Backspace")) {
              e.preventDefault();
              remove([s]);
            }
          }}
        >
          <span className="history-item-body">
            <span className="history-item-title-row">
              <span className="history-item-title ellipsis">{title}</span>
              {isWaiting ? (
                <span className="history-item-status waiting" title={t("desktop.chat.waiting")} aria-label={t("desktop.chat.waiting")}>
                  <Icon path={mdiAlertCircleOutline} size="sm" />
                </span>
              ) : isRunning || isBg ? (
                <span
                  className="history-item-status running"
                  title={t(isBg && !isRunning ? "desktop.chat.lifecycle.background" : "desktop.chat.running")}
                  aria-label={t(isBg && !isRunning ? "desktop.chat.lifecycle.background" : "desktop.chat.running")}
                >
                  <Icon path={mdiLoading} size="sm" spin />
                </span>
              ) : s.watchPr && s.prNumber > 0 ? (
                <span
                  className="history-lifecycle-tag watching"
                  title={t("desktop.chat.lifecycle.watching_pr", { number: s.prNumber })}
                  aria-label={t("desktop.chat.lifecycle.watching_pr", { number: s.prNumber })}
                >
                  <Icon path={mdiEyeOutline} size="sm" />
                  <span>{t("desktop.chat.lifecycle.watching_pr_short", { number: s.prNumber })}</span>
                </span>
              ) : snoozed ? (
                <span className="history-item-status snoozed" title={snoozeLabel} aria-label={snoozeLabel}>
                  <Icon path={mdiSleep} size="sm" />
                </span>
              ) : settled ? (
                <span className="history-item-status settled" title={t("desktop.chat.lifecycle.settled")} aria-label={t("desktop.chat.lifecycle.settled")}>
                  <Icon path={mdiCheckCircleOutline} size="sm" />
                </span>
              ) : null}
            </span>
            <small className="history-item-meta ellipsis">
              {wtLabel && (
                <span className="history-worktree-tag">
                  <Icon path={mdiSourceBranch} size="sm" />
                  <span>{wtLabel}</span>
                </span>
              )}
              {tn("desktop.messages", s.messageCount)}
              {when(s)}
            </small>
          </span>
        </button>
        {onUpdateLifecycle ? (
          <div className={`history-row-actions ${s.pinned ? "has-pinned" : ""}`}>
            <IconButton
              className={`history-pin ${s.pinned ? "pinned" : ""}`}
              icon={s.pinned ? mdiPin : mdiPinOutline}
              label={t(s.pinned ? "desktop.chat.lifecycle.unpin" : "desktop.chat.lifecycle.pin")}
              small
              onClick={() => void onUpdateLifecycle(s, { pinned: !s.pinned })}
            />
            <Menu
              placement="down end"
              trigger={(p) => <IconButton className="history-more" icon={mdiDotsVertical} label={t("desktop.chat.lifecycle.actions")} small {...p} />}
              items={rowMenuItems(s, locked, snoozed)}
            />
          </div>
        ) : (
          !locked && <IconButton className="history-delete" icon={mdiDeleteOutline} label={t("desktop.chat.delete")} small onClick={() => remove([s])} />
        )}
      </div>
    );
  };

  return (
    <div className="history-content">
      <div className="history-head">
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
          <label className="history-search" style={{ flex: 1 }}>
            <Icon path={mdiMagnify} size="sm" />
            <input
              className="input"
              type="search"
              autoFocus
              placeholder={t("desktop.chat.search")}
              aria-label={t("desktop.chat.search")}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
          </label>
          {onTogglePin && (
            <IconButton
              icon={pinned ? mdiPin : mdiPinOutline}
              label={t(pinned ? "desktop.chat.unpin_sidebar" : "desktop.chat.pin_sidebar")}
              selected={pinned}
              small
              onClick={onTogglePin}
            />
          )}
        </div>
        <Segmented<HistoryFilter>
          label={t("desktop.chat.filter")}
          small
          value={filter}
          onChange={setFilter}
          options={(["all", "chats", "workers"] as const).map((f) => ({ value: f, label: `${t(`desktop.chat.filter_${f}`)} ${counts[f]}` }))}
        />
      </div>
      {list.length === 0 ? (
        <div className="menu-label">{t("desktop.chat.none")}</div>
      ) : (
        <>
          <label className="history-all menu-label">
            <input
              type="checkbox"
              checked={allTicked}
              ref={(el) => {
                if (el) el.indeterminate = someTicked && !allTicked;
              }}
              disabled={shownTickable.length === 0}
              onChange={() => setTicked((cur) => toggleAll(shown, cur, current))}
            />
            {t("desktop.chat.select_all")}
          </label>
          <div className="history-list">
            {shown.length === 0 && <p className="menu-label">{t("desktop.chat.no_match")}</p>}
            {groups.map((group) => {
              const isCollapsed = isGroupCollapsed(group.kind);
              const label = t(`desktop.chat.group.${group.kind}`);
              return (
                <section key={group.kind} className={`history-group history-group-${group.kind}`} aria-label={label}>
                  <button type="button" className="history-group-head" aria-expanded={!isCollapsed} onClick={() => toggleGroup(group.kind)}>
                    <Icon path={isCollapsed ? mdiChevronRight : mdiChevronDown} size="sm" />
                    <span className="history-group-label t-label-sm">{label}</span>
                    <span className="history-group-count t-label-sm">{group.items.length}</span>
                  </button>
                  {!isCollapsed && group.items.map(renderRow)}
                </section>
              );
            })}
          </div>
        </>
      )}
      {chosen.length > 0 && (
        <div className="history-foot">
          <span className="t-body-sm">{tn("desktop.chat.selected", chosen.length)}</span>
          <span className="spacer" />
          <Button small onClick={() => setTicked(new Set())}>
            {t("desktop.chat.clear")}
          </Button>
          <Button small variant="filled" danger icon={mdiDeleteOutline} onClick={() => remove(chosen)}>
            {tn("desktop.chat.delete_n", chosen.length)}
          </Button>
        </div>
      )}
    </div>
  );
}

/**
 * The History button and its menu. current is the chat in view, which
 * can't be ticked or deleted; onDelete asks to delete sessions (it
 * confirms).
 */
export function HistoryMenu({
  list,
  current,
  runningSessions,
  waitingSessions,
  backgroundSessions,
  disabled,
  onLoad,
  onDelete,
  onUpdateLifecycle,
  pinned,
  onTogglePin,
}: {
  list: SessionInfo[];
  current?: string;
  /** Sessions currently running a turn in the workspace (Implements: DESK-07, DSK-111). */
  runningSessions?: ReadonlySet<string>;
  /** Sessions currently waiting for user approval or question input. */
  waitingSessions?: ReadonlySet<string>;
  /** Sessions with an active background run (Implements: DESK-10, DSK-124). */
  backgroundSessions?: ReadonlySet<string>;
  disabled?: boolean;
  onLoad: (id: string) => void;
  onDelete: (s: SessionInfo[]) => void;
  /** Updates a session's pin/snooze/settle lifecycle state (Implements: DESK-10, SES-62, SES-63). */
  onUpdateLifecycle?: (s: SessionInfo, change: LifecycleChange) => void | Promise<void>;
  pinned?: boolean;
  onTogglePin?: () => void;
}) {
  const { at, toggle, close, ref, layer } = useAnchoredMenu<HTMLSpanElement>("down end");
  useKeptInWindow(layer, at);

  if (pinned) {
    return (
      <IconButton
        icon={mdiPin}
        label={t("desktop.chat.unpin_sidebar")}
        selected
        disabled={disabled}
        onClick={onTogglePin}
      />
    );
  }

  return (
    <span className="menu-anchor" ref={ref}>
      <IconButton icon={mdiHistory} label={t("desktop.chat.history")} disabled={disabled} onClick={toggle} aria-expanded={!!at} aria-haspopup="dialog" />
      {at &&
        createPortal(
          <div className="menu floating history-menu" role="dialog" aria-label={t("desktop.chat.history")} style={at} ref={layer}>
            <HistoryContent
              list={list}
              current={current}
              runningSessions={runningSessions}
              waitingSessions={waitingSessions}
              backgroundSessions={backgroundSessions}
              onLoad={onLoad}
              onDelete={onDelete}
              onUpdateLifecycle={onUpdateLifecycle}
              pinned={pinned}
              onTogglePin={() => {
                close();
                onTogglePin?.();
              }}
              onClose={close}
            />
          </div>,
          document.body,
        )}
    </span>
  );
}
