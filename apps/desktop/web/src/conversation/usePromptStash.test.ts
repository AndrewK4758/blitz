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

// Implements: DESK-08, DSK-115
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import type { Attachment } from "../attachments";
import { DataTableSchema } from "../gen/blitz/v1/workspace_pb";
import {
  createStashedPrompt,
  loadStashedPrompts,
  sanitizeAttachmentForStorage,
  saveStashedPrompts,
  stashStorageKey,
} from "./usePromptStash";

function makeMemoryStorage(): Storage {
  const data = new Map<string, string>();
  return {
    get length() {
      return data.size;
    },
    clear: () => data.clear(),
    getItem: (k: string) => data.get(k) ?? null,
    key: (i: number) => [...data.keys()][i] ?? null,
    removeItem: (k: string) => {
      data.delete(k);
    },
    setItem: (k: string, v: string) => {
      data.set(k, v);
    },
  };
}

describe("prompt stash persistence (DESK-08, DSK-115)", () => {
  it("persists and isolates stashed drafts per workspace in localStorage", () => {
    const storage = makeMemoryStorage();
    const itemA = createStashedPrompt("Draft for repo A", [{ key: "k1", name: "pic.png", url: "blob:http://localhost/1", id: "img-1" }], 1000);
    const itemB = createStashedPrompt("Draft for repo B", [], 2000);

    saveStashedPrompts("/repo-a", [itemA], storage);
    saveStashedPrompts("/repo-b", [itemB], storage);

    expect(storage.getItem(stashStorageKey("/repo-a"))).not.toBeNull();
    const loadedA = loadStashedPrompts("/repo-a", storage);
    expect(loadedA).toHaveLength(1);
    expect(loadedA[0].text).toBe("Draft for repo A");
    expect(loadedA[0].attachments).toEqual([{ key: "k1", name: "pic.png", url: "", id: "img-1" }]);

    const loadedB = loadStashedPrompts("/repo-b", storage);
    expect(loadedB.map((x) => x.text)).toEqual(["Draft for repo B"]);

    // Clearing removes the storage key.
    saveStashedPrompts("/repo-a", [], storage);
    expect(storage.getItem(stashStorageKey("/repo-a"))).toBeNull();
    expect(loadStashedPrompts("/repo-a", storage)).toEqual([]);
  });

  it("sanitizes blob URLs and non-JSON protobuf table payloads while preserving citations and IDs", () => {
    const table = create(DataTableSchema, { columns: [{ name: "id", length: 64n }], rowsJson: "[[1]]", total: 1 });
    const queryAtt: Attachment = {
      key: "q1",
      name: "shop · top",
      url: "",
      web: { kind: "data_query", url: "", title: "shop · top", html: "", text: "{}", connection: "shop", statement: "SELECT 1", table },
    };
    const citeAtt: Attachment = {
      key: "c1",
      name: "Turn 1",
      url: "",
      detail: "Quoted reply · hello",
      web: { kind: "citation", url: "", title: "Turn 1", html: "", text: "hello" },
    };
    const imgAtt: Attachment = {
      key: "i1",
      name: "shot.png",
      url: "blob:http://localhost/abc",
      id: "img-42",
      kind: "image",
    };

    expect(sanitizeAttachmentForStorage(queryAtt)).toEqual({
      key: "q1",
      name: "shop · top",
      url: "",
      web: { kind: "data_query", url: "", title: "shop · top", html: "", text: "{}", connection: "shop", statement: "SELECT 1" },
    });
    expect(sanitizeAttachmentForStorage(citeAtt)).toEqual(citeAtt);
    expect(sanitizeAttachmentForStorage(imgAtt)).toEqual({
      key: "i1",
      name: "shot.png",
      url: "",
      id: "img-42",
      kind: "image",
    });
  });

  it("ignores corrupted localStorage JSON gracefully", () => {
    const storage = makeMemoryStorage();
    storage.setItem(stashStorageKey("/repo"), "{bad-json");
    expect(loadStashedPrompts("/repo", storage)).toEqual([]);
  });
});
