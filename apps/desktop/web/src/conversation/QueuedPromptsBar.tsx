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

// Compact queue bar above the composer textarea (Implements: DESK-08, DSK-113, DSK-114).
import { useState } from "react";
import {
  mdiArrowDown,
  mdiArrowUp,
  mdiCheck,
  mdiClose,
  mdiDeleteOutline,
  mdiLightningBolt,
  mdiPaperclip,
  mdiPencilOutline,
  mdiPlaylistPlay,
} from "@mdi/js";
import { Icon, IconButton } from "@blitz/webui";
import { t, tn } from "../i18n";
import type { QueuedPrompt } from "./usePromptQueue";

/**
 * Compact bar rendered above the composer textarea displaying queued follow-up
 * prompts with in-place edit, up/down reorder, delete, and promote-to-steer actions
 * (Implements: DESK-08, DSK-113, DSK-114).
 */
export function QueuedPromptsBar({
  items,
  running,
  onEdit,
  onMove,
  onRemove,
  onSteerNow,
}: {
  items: QueuedPrompt[];
  running: boolean;
  onEdit: (id: string, text: string) => void;
  onMove: (id: string, delta: -1 | 1) => void;
  onRemove: (id: string) => void;
  onSteerNow?: (item: QueuedPrompt) => void;
}) {
  const [editingId, setEditingId] = useState<string | null>(null);
  const [editDraft, setEditDraft] = useState("");

  if (items.length === 0) return null;

  const startEdit = (item: QueuedPrompt) => {
    setEditingId(item.id);
    setEditDraft(item.text);
  };
  const saveEdit = (id: string) => {
    onEdit(id, editDraft);
    setEditingId(null);
    setEditDraft("");
  };
  const cancelEdit = () => {
    setEditingId(null);
    setEditDraft("");
  };

  return (
    <div className="queued-prompts" role="region" aria-label={tn("desktop.queue.heading", items.length)}>
      <div className="queued-prompts-head t-label muted">
        <Icon path={mdiPlaylistPlay} size="sm" />
        <span>{tn("desktop.queue.heading", items.length)}</span>
      </div>
      <div className="queued-prompts-list">
        {items.map((item, i) => {
          const editing = editingId === item.id;
          const attachCount = item.images.length + item.context.length;
          return (
            <div key={item.id} className="queued-item">
              <span className="queued-index t-label muted">{i + 1}</span>
              {editing ? (
                <div className="queued-edit">
                  <input
                    className="input queued-edit-input"
                    value={editDraft}
                    autoFocus
                    aria-label={t("desktop.queue.edit")}
                    onChange={(e) => setEditDraft(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter" && !e.shiftKey) {
                        e.preventDefault();
                        saveEdit(item.id);
                      } else if (e.key === "Escape") {
                        e.preventDefault();
                        cancelEdit();
                      }
                    }}
                  />
                  <IconButton icon={mdiCheck} label={t("desktop.save")} small onClick={() => saveEdit(item.id)} />
                  <IconButton icon={mdiClose} label={t("desktop.cancel")} small onClick={cancelEdit} />
                </div>
              ) : (
                <>
                  <span className="queued-text ellipsis" title={item.text}>
                    {item.plan && <span className="chip static queued-badge">{t("desktop.queue.plan")}</span>}
                    {item.text}
                  </span>
                  {attachCount > 0 && (
                    <span className="queued-attach t-body-sm muted" title={tn("desktop.queue.attachments", attachCount)}>
                      <Icon path={mdiPaperclip} size="sm" />
                      {attachCount}
                    </span>
                  )}
                  <div className="queued-actions">
                    {running && onSteerNow && (
                      <IconButton icon={mdiLightningBolt} label={t("desktop.queue.steer_now")} small onClick={() => onSteerNow(item)} />
                    )}
                    <IconButton icon={mdiPencilOutline} label={t("desktop.queue.edit")} small onClick={() => startEdit(item)} />
                    <IconButton icon={mdiArrowUp} label={t("desktop.queue.move_up")} small disabled={i === 0} onClick={() => onMove(item.id, -1)} />
                    <IconButton icon={mdiArrowDown} label={t("desktop.queue.move_down")} small disabled={i === items.length - 1} onClick={() => onMove(item.id, 1)} />
                    <IconButton icon={mdiDeleteOutline} label={t("desktop.queue.remove")} small onClick={() => onRemove(item.id)} />
                  </div>
                </>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
