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

// Per-session follow-up prompt queue (Implements: DESK-08, DSK-113, DSK-114).
import { useCallback, useRef, useState } from "react";
import type { Attachment, WebBlock } from "../attachments";

/** A follow-up prompt queued while a turn is running in a session (Implements: DESK-08, DSK-113). */
export interface QueuedPrompt {
  id: string;
  text: string;
  images: Attachment[];
  context: WebBlock[];
  plan: boolean;
}

/** Input fields for building a new queued prompt item. */
export interface QueuedPromptInput {
  text: string;
  images?: Attachment[];
  context?: WebBlock[];
  plan?: boolean;
}

let seq = 0;

/** Builds a new QueuedPrompt with a unique stable ID. */
export function createQueuedPrompt(input: QueuedPromptInput): QueuedPrompt {
  seq += 1;
  return {
    id: `q-${Date.now()}-${seq}`,
    text: input.text.trim(),
    images: input.images ? [...input.images] : [],
    context: input.context ? [...input.context] : [],
    plan: !!input.plan,
  };
}

/** Appends a queued item to sessionId's queue. */
export function enqueuePrompt(queues: ReadonlyMap<string, QueuedPrompt[]>, sessionId: string, item: QueuedPrompt): Map<string, QueuedPrompt[]> {
  if (!sessionId || !item.text) return new Map(queues);
  const next = new Map(queues);
  const cur = next.get(sessionId) ?? [];
  next.set(sessionId, [...cur, item]);
  return next;
}

/** Updates a queued item's text in place (removes the item if the edited text is blank). */
export function updateQueuedPrompt(queues: ReadonlyMap<string, QueuedPrompt[]>, sessionId: string, id: string, text: string): Map<string, QueuedPrompt[]> {
  const cur = queues.get(sessionId);
  if (!cur?.length) return new Map(queues);
  const trimmed = text.trim();
  const next = new Map(queues);
  const updated = trimmed ? cur.map((item) => (item.id === id ? { ...item, text: trimmed } : item)) : cur.filter((item) => item.id !== id);
  if (updated.length) next.set(sessionId, updated);
  else next.delete(sessionId);
  return next;
}

/** Moves a queued item up (delta = -1) or down (delta = 1) within sessionId's queue. */
export function moveQueuedPrompt(queues: ReadonlyMap<string, QueuedPrompt[]>, sessionId: string, id: string, delta: -1 | 1): Map<string, QueuedPrompt[]> {
  const cur = queues.get(sessionId);
  if (!cur || cur.length < 2) return new Map(queues);
  const idx = cur.findIndex((item) => item.id === id);
  const target = idx + delta;
  if (idx < 0 || target < 0 || target >= cur.length) return new Map(queues);
  const list = [...cur];
  [list[idx], list[target]] = [list[target], list[idx]];
  const next = new Map(queues);
  next.set(sessionId, list);
  return next;
}

/** Removes a queued item from sessionId's queue and returns both the removed item and next map. */
export function removeQueuedPrompt(
  queues: ReadonlyMap<string, QueuedPrompt[]>,
  sessionId: string,
  id: string,
): { removed?: QueuedPrompt; next: Map<string, QueuedPrompt[]> } {
  const cur = queues.get(sessionId);
  if (!cur?.length) return { next: new Map(queues) };
  const removed = cur.find((item) => item.id === id);
  if (!removed) return { next: new Map(queues) };
  const remaining = cur.filter((item) => item.id !== id);
  const next = new Map(queues);
  if (remaining.length) next.set(sessionId, remaining);
  else next.delete(sessionId);
  return { removed, next };
}

/** Pops the head item from sessionId's queue, returning the popped item and updated map. */
export function popQueuedPrompt(queues: ReadonlyMap<string, QueuedPrompt[]>, sessionId: string): { item?: QueuedPrompt; next: Map<string, QueuedPrompt[]> } {
  const cur = queues.get(sessionId);
  if (!cur?.length) return { next: new Map(queues) };
  const [item, ...rest] = cur;
  const next = new Map(queues);
  if (rest.length) next.set(sessionId, rest);
  else next.delete(sessionId);
  return { item, next };
}

/**
 * Manages per-session queued follow-up prompts for a workspace conversation,
 * allowing enqueue, inline edit, reorder, delete, steer promotion, and
 * synchronous pop when a turn completes (Implements: DESK-08, DSK-113, DSK-114).
 */
export function usePromptQueue(sessionId: string) {
  const [queues, setQueues] = useState<Map<string, QueuedPrompt[]>>(() => new Map());
  const queuesRef = useRef(queues);
  queuesRef.current = queues;

  const commit = useCallback((next: Map<string, QueuedPrompt[]>) => {
    queuesRef.current = next;
    setQueues(next);
  }, []);

  const enqueue = useCallback(
    (input: QueuedPromptInput, targetSessionId = sessionId): QueuedPrompt | null => {
      if (!targetSessionId || !input.text.trim()) return null;
      const item = createQueuedPrompt(input);
      commit(enqueuePrompt(queuesRef.current, targetSessionId, item));
      return item;
    },
    [sessionId, commit],
  );

  const edit = useCallback(
    (id: string, text: string, targetSessionId = sessionId) => {
      if (!targetSessionId) return;
      commit(updateQueuedPrompt(queuesRef.current, targetSessionId, id, text));
    },
    [sessionId, commit],
  );

  const move = useCallback(
    (id: string, delta: -1 | 1, targetSessionId = sessionId) => {
      if (!targetSessionId) return;
      commit(moveQueuedPrompt(queuesRef.current, targetSessionId, id, delta));
    },
    [sessionId, commit],
  );

  const remove = useCallback(
    (id: string, targetSessionId = sessionId): QueuedPrompt | undefined => {
      if (!targetSessionId) return undefined;
      const { removed, next } = removeQueuedPrompt(queuesRef.current, targetSessionId, id);
      if (removed) commit(next);
      return removed;
    },
    [sessionId, commit],
  );

  const pop = useCallback(
    (targetSessionId: string): QueuedPrompt | undefined => {
      if (!targetSessionId) return undefined;
      const { item, next } = popQueuedPrompt(queuesRef.current, targetSessionId);
      if (item) commit(next);
      return item;
    },
    [commit],
  );

  const items = sessionId ? (queues.get(sessionId) ?? []) : [];

  return {
    items,
    enqueue,
    edit,
    move,
    remove,
    pop,
  };
}
