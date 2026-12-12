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

// Implements: DESK-09, DSK-121, DSK-122, DSK-123
import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { pullRequestBlock } from "./attachments";
import { PullRequestCheckSchema, PullRequestItemSchema } from "./gen/blitz/v1/workspace_pb";
import { filterPrItems, insertPrMention, prMentionAt } from "./prMentions";
import { summarizeChecks } from "./PullRequestControl";

describe("prMentions (DESK-09, DSK-122)", () => {
  it.each([
    { name: "start of line", text: "#42", caret: 3, want: { start: 0, end: 3, query: "42" } },
    { name: "bare #", text: "check #", caret: 7, want: { start: 6, end: 7, query: "" } },
    { name: "after whitespace with text query", text: "review #round", caret: 13, want: { start: 7, end: 13, query: "round" } },
    { name: "ignores markdown h2 heading", text: "## Heading", caret: 2, want: null },
    { name: "ignores inline hash mid-word", text: "color#fff", caret: 9, want: null },
    { name: "after space exits token", text: "#42 done", caret: 8, want: null },
  ])("prMentionAt: $name", ({ text, caret, want }) => {
    expect(prMentionAt(text, caret)).toEqual(want);
  });

  it("insertPrMention replaces token and appends space cleanly", () => {
    const tok = prMentionAt("Please review #4", 16)!;
    expect(insertPrMention("Please review #4", tok, 42)).toEqual({
      text: "Please review #42 ",
      caret: 18,
    });
    const tokMid = prMentionAt("Fix #1 soon", 6)!;
    expect(insertPrMention("Fix #1 soon", tokMid, 17)).toEqual({
      text: "Fix #17 soon",
      caret: 7,
    });
  });

  it("filterPrItems matches by number, title, or head branch", () => {
    const items = [
      create(PullRequestItemSchema, { number: 42, title: "Fix coupon rounding", kind: "pull_request", headBranch: "fix/coupon" }),
      create(PullRequestItemSchema, { number: 17, title: "Cart total bug", kind: "issue" }),
    ];
    expect(filterPrItems("", items)).toHaveLength(2);
    expect(filterPrItems("42", items).map((i) => i.number)).toEqual([42]);
    expect(filterPrItems("#17", items).map((i) => i.number)).toEqual([17]);
    expect(filterPrItems("coupon", items).map((i) => i.number)).toEqual([42]);
    expect(filterPrItems("cart", items).map((i) => i.number)).toEqual([17]);
  });

  it("pullRequestBlock builds structured context block for pull_request and issue", () => {
    const pr = pullRequestBlock({
      number: 42,
      title: "Fix rounding",
      kind: "pull_request",
      url: "https://github.com/acme/shop/pull/42",
      author: "ada",
      state: "OPEN",
      headBranch: "fix/rounding",
      baseBranch: "main",
      diffSummary: "+12 -3 across 2 files",
      body: "Rounds after summing.",
    });
    expect(pr.kind).toBe("pull_request");
    expect(pr.title).toBe("#42 Fix rounding");
    expect(pr.url).toBe("https://github.com/acme/shop/pull/42");
    expect(pr.text).toContain("branch=fix/rounding -> main");
    expect(pr.text).toContain("Diff: +12 -3 across 2 files");
    expect(pr.text).toContain("Rounds after summing.");

    const issue = pullRequestBlock({
      number: 17,
      title: "Off by one",
      kind: "issue",
      url: "https://github.com/acme/shop/issues/17",
      body: "Repro steps",
    });
    expect(issue.kind).toBe("issue");
    expect(issue.title).toBe("#17 Off by one");
    expect(issue.text).toContain("Repro steps");
  });

  it("summarizeChecks rolls up pass, fail, pending, and none states", () => {
    expect(summarizeChecks([])).toEqual({ state: "none", total: 0, passed: 0, failed: 0, pending: 0 });
    expect(
      summarizeChecks([
        create(PullRequestCheckSchema, { name: "build", status: "completed", conclusion: "success" }),
        create(PullRequestCheckSchema, { name: "lint", status: "completed", conclusion: "skipped" }),
      ]),
    ).toEqual({ state: "pass", total: 2, passed: 2, failed: 0, pending: 0 });
    expect(
      summarizeChecks([
        create(PullRequestCheckSchema, { name: "build", status: "completed", conclusion: "success" }),
        create(PullRequestCheckSchema, { name: "test", status: "in_progress", conclusion: "" }),
      ]),
    ).toEqual({ state: "pending", total: 2, passed: 1, failed: 0, pending: 1 });
    expect(
      summarizeChecks([
        create(PullRequestCheckSchema, { name: "build", status: "completed", conclusion: "success" }),
        create(PullRequestCheckSchema, { name: "test", status: "completed", conclusion: "failure" }),
      ]),
    ).toEqual({ state: "fail", total: 2, passed: 1, failed: 1, pending: 0 });
  });
});
