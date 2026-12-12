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

// Implements: DESK-03, DSK-119, DSK-120

import { describe, expect, it } from "vitest";
import { countMatches, extractDiffRange, filterDiffFiles, splitMatchSegments } from "./diffSearch";
import { parseDiff } from "./turns";

const sampleDiff = [
  "diff --git a/internal/cart/discount.go b/internal/cart/discount.go",
  "--- a/internal/cart/discount.go",
  "+++ b/internal/cart/discount.go",
  "@@ -40,4 +40,5 @@ func ApplyCoupon(items []Item) int {",
  " total := 0",
  "-total += oldDiscount(items)",
  "+total += newDiscount(items)",
  "+total = clampZero(total)",
  " return total",
  "diff --git a/web/app.ts b/web/app.ts",
  "--- a/web/app.ts",
  "+++ b/web/app.ts",
  "@@ -1,2 +1,2 @@",
  "-export const version = 1;",
  "+export const version = 2;",
].join("\n");

describe("parseDiff line numbers and extractDiffRange (DESK-03, DSK-120)", () => {
  it("tracks oldLine and newLine across hunks and extracts line ranges", () => {
    const files = parseDiff(sampleDiff);
    expect(files).toHaveLength(2);
    const lines = files[0].lines;
    expect(lines.map((l) => [l.kind, l.oldLine, l.newLine])).toEqual([
      ["hunk", undefined, undefined],
      ["ctx", 40, 40],
      ["del", 41, undefined],
      ["add", undefined, 41],
      ["add", undefined, 42],
      ["ctx", 42, 43],
    ]);

    // Multi-line drag range across indices 3..4 (new lines 41..42).
    expect(extractDiffRange(files[0], 4, 3)).toEqual({
      startLine: 41,
      endLine: 42,
      snippet: "+total += newDiscount(items)\n+total = clampZero(total)",
    });

    // Hunk-only selection yields null.
    expect(extractDiffRange(files[0], 0, 0)).toBeNull();
  });
});

describe("filterDiffFiles and splitMatchSegments (DESK-03, DSK-119)", () => {
  const files = parseDiff(sampleDiff);

  it("filters to matching files and lines while retaining hunk headers", () => {
    const res = filterDiffFiles(files, "discount", true);
    expect(res.files).toHaveLength(1);
    expect(res.files[0].file.path).toBe("internal/cart/discount.go");
    // 1 path match ("discount") + 2 line matches ("oldDiscount", "newDiscount").
    expect(res.totalMatches).toBe(3);
    expect(res.files[0].lines.map((l) => l.line.kind)).toEqual(["hunk", "del", "add"]);
  });

  it("keeps all lines of matching files when filterLines is false", () => {
    const res = filterDiffFiles(files, "clampZero", false);
    expect(res.files).toHaveLength(1);
    expect(res.totalMatches).toBe(1);
    expect(res.files[0].lines).toHaveLength(files[0].lines.length);
  });

  it("keeps file lines when only the file path matches", () => {
    const res = filterDiffFiles(files, "app.ts", true);
    expect(res.files).toHaveLength(1);
    expect(res.files[0].pathMatches).toBe(1);
    expect(res.files[0].lines).toHaveLength(files[1].lines.length);
  });

  it("splits text into matching segments case-insensitively", () => {
    expect(countMatches("Foo foo FOO", "foo")).toBe(3);
    expect(splitMatchSegments("Alpha beta ALPHA", "alpha")).toEqual([
      { text: "Alpha", match: true },
      { text: " beta ", match: false },
      { text: "ALPHA", match: true },
    ]);
  });
});
