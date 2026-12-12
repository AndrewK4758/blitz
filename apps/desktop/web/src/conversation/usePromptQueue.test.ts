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

// Implements: DESK-08, DSK-113, DSK-114
import { describe, expect, it, vi } from "vitest";
import { allCommands } from "../commands";
import { defaultPrefs } from "../prefs";
import { executeSlashCommand, type SlashCommandEnv } from "./executeSlashCommand";
import {
  createQueuedPrompt,
  enqueuePrompt,
  moveQueuedPrompt,
  popQueuedPrompt,
  removeQueuedPrompt,
  updateQueuedPrompt,
  type QueuedPrompt,
} from "./usePromptQueue";

describe("prompt queue state helpers (DESK-08, DSK-113)", () => {
  it("isolates queues per session, supports edit, reorder, delete, and FIFO pop", () => {
    const a = createQueuedPrompt({ text: "first follow-up", plan: false });
    const b = createQueuedPrompt({ text: "second follow-up", plan: true });
    const other = createQueuedPrompt({ text: "other session item" });

    let q = new Map<string, QueuedPrompt[]>();
    q = enqueuePrompt(q, "s1", a);
    q = enqueuePrompt(q, "s1", b);
    q = enqueuePrompt(q, "s2", other);

    expect(q.get("s1")?.map((x) => x.text)).toEqual(["first follow-up", "second follow-up"]);
    expect(q.get("s2")?.map((x) => x.text)).toEqual(["other session item"]);

    // Edit in place.
    q = updateQueuedPrompt(q, "s1", a.id, "  edited first  ");
    expect(q.get("s1")?.map((x) => x.text)).toEqual(["edited first", "second follow-up"]);

    // Reorder down / up.
    q = moveQueuedPrompt(q, "s1", b.id, -1);
    expect(q.get("s1")?.map((x) => x.text)).toEqual(["second follow-up", "edited first"]);
    q = moveQueuedPrompt(q, "s1", b.id, 1);
    expect(q.get("s1")?.map((x) => x.text)).toEqual(["edited first", "second follow-up"]);
    // Out-of-bounds move is a no-op.
    q = moveQueuedPrompt(q, "s1", a.id, -1);
    expect(q.get("s1")?.map((x) => x.text)).toEqual(["edited first", "second follow-up"]);

    // Pop FIFO.
    const popped = popQueuedPrompt(q, "s1");
    expect(popped.item?.id).toBe(a.id);
    expect(popped.next.get("s1")?.map((x) => x.id)).toEqual([b.id]);

    // Remove remaining item cleans up the session key.
    const removed = removeQueuedPrompt(popped.next, "s1", b.id);
    expect(removed.removed?.id).toBe(b.id);
    expect(removed.next.has("s1")).toBe(false);
    expect(removed.next.get("s2")?.map((x) => x.id)).toEqual([other.id]);
  });

  it("removes a queued item if edited to blank text", () => {
    const a = createQueuedPrompt({ text: "keep or drop" });
    const q = enqueuePrompt(new Map(), "s1", a);
    const updated = updateQueuedPrompt(q, "s1", a.id, "   ");
    expect(updated.has("s1")).toBe(false);
  });
});

describe("executeSlashCommand queueing while running (DESK-08, DSK-113)", () => {
  function makeEnv(overrides: Partial<SlashCommandEnv> = {}): SlashCommandEnv {
    return {
      dir: "/repo",
      commands: allCommands([{ name: "deploy", args: "", description: "Deploy app", source: "project" }]),
      running: true,
      latestRunning: { current: true },
      projectWaiting: 0,
      entries: [],
      prefs: defaultPrefs,
      updatePrefs: vi.fn(),
      say: vi.fn(),
      run: vi.fn(async () => {}),
      sendRef: { current: vi.fn() },
      snack: vi.fn(),
      onSettingsChanged: vi.fn(),
      reload: vi.fn(async () => {}),
      refreshTotal: vi.fn(async () => {}),
      refreshList: vi.fn(async () => {}),
      newSession: vi.fn(async () => {}),
      rename: vi.fn(async () => {}),
      rewind: vi.fn(async () => {}),
      addImagePath: vi.fn(),
      clearAttachments: vi.fn(() => 0),
      ...overrides,
    };
  }

  it.each([
    ["builtin /plan", "/plan refactor queue", { plan: true }],
    ["builtin /btw", "/btw quick check", { plan: false }],
    ["custom workspace command", "/deploy staging", { plan: false }],
  ])("queues %s while a turn is running instead of rejecting", async (_label, line, wantOpts) => {
    const enqueue = vi.fn();
    const say = vi.fn();
    const env = makeEnv({ running: true, enqueue, say });
    const handled = await executeSlashCommand(line, env);
    expect(handled).toBe(true);
    expect(enqueue).toHaveBeenCalledWith(line, wantOpts);
    expect(say).not.toHaveBeenCalled();
  });

  it("still runs non-turn slash commands immediately while a turn is running", async () => {
    const enqueue = vi.fn();
    const say = vi.fn();
    const env = makeEnv({ running: true, enqueue, say });
    const handled = await executeSlashCommand("/help", env);
    expect(handled).toBe(true);
    expect(enqueue).not.toHaveBeenCalled();
    expect(say).toHaveBeenCalledTimes(1);
  });

  it("forwards attachments and context blocks when executing a queued turn command", async () => {
    const run = vi.fn(async () => {});
    const images = [{ key: "1", name: "shot.png", url: "", id: "img-1" }];
    const context = [{ kind: "citation" as const, url: "", title: "Turn 1", html: "", text: "quoted" }];
    const env = makeEnv({ running: false, run, images, context });
    await executeSlashCommand("/plan follow up", env);
    expect(run).toHaveBeenCalledWith("follow up", { plan: true, images, context });
  });
});
