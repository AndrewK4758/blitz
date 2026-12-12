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

// Project-less scratch threads on the Desktop Welcome screen, backed by
// ~/.blitz/scratch-workspace and promotable into a project workspace via
// SessionService.MoveSession (Implements: DESK-10, DSK-124).
import { useCallback, useEffect, useState } from "react";
import { mdiArrowLeft, mdiFolderMoveOutline, mdiFolderOpenOutline, mdiFolderOutline, mdiNoteOutline } from "@mdi/js";
import { Button, Icon, IconButton, Menu, useSnackbar, type MenuEntry } from "@blitz/webui";
import { sessions } from "./api";
import { Conversation } from "./Conversation";
import { chooseWorkspace } from "./desktop";
import { message } from "./errors";
import { loadSession } from "./events";
import type { SessionInfo } from "./gen/blitz/v1/session_pb";
import { chatTitle } from "./HistoryMenu";
import { t, tn } from "./i18n";
import { displayName, openWorkspace, recentWorkspaces } from "./prefs";
import { useApp } from "./state";
import { useWorkspaceSettings } from "./workspaceSettings";

/**
 * Promotes a scratch session into targetDir using SessionService.MoveSession
 * and queues it to load when targetDir opens (Implements: DESK-10, DSK-124).
 */
export async function promoteScratchSession(sessionId: string, targetDir: string): Promise<string> {
  const res = await sessions.moveSession({ workspace: targetDir, sessionId });
  const movedId = res.session?.id || sessionId;
  loadSession({ dir: targetDir, id: movedId });
  return movedId;
}

/**
 * Full-screen scratch thread conversation shown inside the Welcome screen when
 * no project workspace is open (Implements: DESK-10, DSK-124).
 */
export function ScratchWorkspaceView({
  scratchDir,
  onBack,
  onPromoted,
}: {
  scratchDir: string;
  onBack: () => void;
  onPromoted: (targetDir: string) => void;
}) {
  const { prefs, update } = useApp();
  const snack = useSnackbar();
  const { settings, modelProblem, refreshSettings } = useWorkspaceSettings(scratchDir);
  const [activeSession, setActiveSession] = useState<SessionInfo | undefined>();
  const [promoting, setPromoting] = useState(false);

  const promoteTo = useCallback(
    async (targetDir: string) => {
      if (!activeSession || !targetDir) return;
      setPromoting(true);
      try {
        await promoteScratchSession(activeSession.id, targetDir);
        update((p) => openWorkspace(p, targetDir));
        snack(t("desktop.scratch.promoted", { name: displayName({ dir: targetDir }) }));
        onPromoted(targetDir);
      } catch (e) {
        snack(message(e), { error: true });
      } finally {
        setPromoting(false);
      }
    },
    [activeSession, update, snack, onPromoted],
  );

  const promoteChoose = useCallback(async () => {
    const dir = await chooseWorkspace().catch((e) => (snack(String(e), { error: true }), ""));
    if (dir) await promoteTo(dir);
  }, [promoteTo, snack]);

  const recent = recentWorkspaces(prefs).slice(0, 6);
  const promoteItems: MenuEntry[] = [
    ...recent.map(
      (w): MenuEntry => ({
        label: displayName(w),
        detail: w.dir,
        icon: mdiFolderOutline,
        onSelect: () => void promoteTo(w.dir),
      }),
    ),
    ...(recent.length > 0 ? (["divider"] as MenuEntry[]) : []),
    {
      label: t("desktop.scratch.promote_choose"),
      icon: mdiFolderOpenOutline,
      onSelect: () => void promoteChoose(),
    },
  ];

  return (
    <div className="scratch-view">
      <div className="scratch-bar">
        <IconButton icon={mdiArrowLeft} label={t("desktop.scratch.back")} small onClick={onBack} />
        <Icon path={mdiNoteOutline} size="sm" />
        <span className="t-title-sm">{t("desktop.scratch.title")}</span>
        <span className="t-body-sm muted ellipsis">{t("desktop.scratch.hint")}</span>
        <span className="spacer" />
        <Menu
          placement="down end"
          className="wide-menu"
          trigger={(p) => (
            <Button variant="tonal" small icon={mdiFolderMoveOutline} disabled={!activeSession || promoting} {...p}>
              {t("desktop.scratch.promote")}
            </Button>
          )}
          items={promoteItems}
        />
      </div>
      <div className="scratch-chat">
        <Conversation
          dir={scratchDir}
          name={t("desktop.scratch.title")}
          visible={true}
          settings={settings}
          modelProblem={modelProblem}
          onSettingsChanged={refreshSettings}
          onActiveSessionChange={setActiveSession}
        />
      </div>
    </div>
  );
}

/**
 * Lists saved scratch threads on the Welcome screen so users can resume them
 * directly without opening a project workspace (Implements: DESK-10, DSK-124).
 */
export function ScratchThreadList({
  scratchDir,
  onSelect,
}: {
  scratchDir: string;
  onSelect: (sessionId: string) => void;
}) {
  const [list, setList] = useState<SessionInfo[]>([]);

  useEffect(() => {
    if (!scratchDir) return;
    let live = true;
    sessions
      .listSessions({ workspace: scratchDir })
      .then((r) => {
        if (live) setList(r.sessions.filter((s) => s.lifecycle !== "settled").slice(0, 6));
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [scratchDir]);

  if (list.length === 0) return null;

  return (
    <>
      <h2 className="t-title-sm muted welcome-recent">{t("desktop.scratch.heading")}</h2>
      <div className="recent-grid">
        {list.map((s) => (
          <button key={s.id} type="button" className="recent-card" onClick={() => onSelect(s.id)} title={chatTitle(s)}>
            <span className="t-title ellipsis">{chatTitle(s)}</span>
            <span className="t-body-sm muted ellipsis">{tn("desktop.messages", s.messageCount)}</span>
          </button>
        ))}
      </div>
    </>
  );
}
