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

// Workspace-scoped composer draft and attachment stash (Implements: DESK-08, DSK-115).
import { useCallback, useEffect, useRef, useState } from "react";
import type { Attachment } from "../attachments";

const maxStashed = 30;
let seq = 0;

/** A stashed composer draft and its attachments (Implements: DESK-08, DSK-115). */
export interface StashedPrompt {
  id: string;
  text: string;
  attachments: Attachment[];
  timestamp: number;
}

/** Local storage key for a workspace's stashed prompts. */
export function stashStorageKey(dir: string): string {
  return `blitz:prompt-stash:${dir}`;
}

/**
 * Strips ephemeral blob URLs and non-JSON protobuf table payloads before writing
 * to localStorage, while keeping service attachment IDs and web/citation blocks.
 */
export function sanitizeAttachmentForStorage(a: Attachment): Attachment {
  const web = a.web
    ? {
        kind: a.web.kind,
        url: a.web.url,
        title: a.web.title,
        html: a.web.html,
        text: a.web.text,
        ...(a.web.connection !== undefined ? { connection: a.web.connection } : {}),
        ...(a.web.statement !== undefined ? { statement: a.web.statement } : {}),
      }
    : undefined;
  return {
    key: a.key,
    name: a.name,
    url: a.url.startsWith("blob:") ? "" : a.url,
    ...(a.kind !== undefined ? { kind: a.kind } : {}),
    ...(a.document !== undefined ? { document: a.document } : {}),
    ...(a.id !== undefined ? { id: a.id } : {}),
    ...(a.detail !== undefined ? { detail: a.detail } : {}),
    ...(a.error !== undefined ? { error: a.error } : {}),
    ...(web ? { web } : {}),
  };
}

/** Creates a new stashed prompt entry with a unique ID and current timestamp. */
export function createStashedPrompt(text: string, attachments: Attachment[], now = Date.now()): StashedPrompt {
  seq += 1;
  return {
    id: `stash-${now}-${seq}`,
    text,
    attachments: [...attachments],
    timestamp: now,
  };
}

function defaultStorage(): Storage | undefined {
  try {
    return typeof localStorage === "undefined" ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

/** Loads persisted stashed prompts for a workspace from localStorage. */
export function loadStashedPrompts(dir: string, storage: Storage | undefined = defaultStorage()): StashedPrompt[] {
  if (!dir || !storage) return [];
  try {
    const raw = storage.getItem(stashStorageKey(dir));
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter(
      (x): x is StashedPrompt =>
        !!x &&
        typeof x === "object" &&
        typeof (x as StashedPrompt).id === "string" &&
        typeof (x as StashedPrompt).text === "string" &&
        Array.isArray((x as StashedPrompt).attachments) &&
        typeof (x as StashedPrompt).timestamp === "number",
    );
  } catch {
    return [];
  }
}

/** Saves stashed prompts for a workspace to localStorage, sanitizing attachments. */
export function saveStashedPrompts(dir: string, items: StashedPrompt[], storage: Storage | undefined = defaultStorage()): void {
  if (!dir || !storage) return;
  try {
    if (items.length === 0) {
      storage.removeItem(stashStorageKey(dir));
      return;
    }
    const serialized = items.slice(0, maxStashed).map((item) => ({
      ...item,
      attachments: item.attachments.map(sanitizeAttachmentForStorage),
    }));
    storage.setItem(stashStorageKey(dir), JSON.stringify(serialized));
  } catch {
    // storage full or unavailable
  }
}

/**
 * Manages stashed composer drafts per workspace in localStorage, supporting
 * Cmd/Ctrl+S stash, Undo pop, restore, delete, and clear (Implements: DESK-08, DSK-115).
 */
export function usePromptStash(dir: string) {
  const [items, setItems] = useState<StashedPrompt[]>(() => loadStashedPrompts(dir));
  const itemsRef = useRef(items);
  itemsRef.current = items;

  useEffect(() => {
    const loaded = loadStashedPrompts(dir);
    itemsRef.current = loaded;
    setItems(loaded);
  }, [dir]);

  const commit = useCallback(
    (next: StashedPrompt[]) => {
      itemsRef.current = next;
      setItems(next);
      saveStashedPrompts(dir, next);
    },
    [dir],
  );

  const stash = useCallback(
    (text: string, attachments: Attachment[]): StashedPrompt | null => {
      if (!text.trim() && attachments.length === 0) return null;
      const entry = createStashedPrompt(text, attachments);
      const next = [entry, ...itemsRef.current].slice(0, maxStashed);
      commit(next);
      return entry;
    },
    [commit],
  );

  const pop = useCallback(
    (id: string): StashedPrompt | undefined => {
      const found = itemsRef.current.find((x) => x.id === id);
      if (!found) return undefined;
      commit(itemsRef.current.filter((x) => x.id !== id));
      return found;
    },
    [commit],
  );

  const remove = useCallback(
    (id: string) => {
      const gone = itemsRef.current.find((x) => x.id === id);
      if (!gone) return;
      gone.attachments.forEach((a) => {
        if (a.url.startsWith("blob:")) URL.revokeObjectURL(a.url);
      });
      commit(itemsRef.current.filter((x) => x.id !== id));
    },
    [commit],
  );

  const clear = useCallback(() => {
    itemsRef.current.forEach((item) =>
      item.attachments.forEach((a) => {
        if (a.url.startsWith("blob:")) URL.revokeObjectURL(a.url);
      }),
    );
    commit([]);
  }, [commit]);

  return {
    items,
    stash,
    pop,
    remove,
    clear,
  };
}
