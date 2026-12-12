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

import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { DataTableSchema } from "./gen/blitz/v1/workspace_pb";
import { acceptAttribute, acceptedAs, citationBlock, clock, compactQuote, describeImage, failedUpload, formatLineRange, isDocument, maxUploadBytes, readyIds, rejectReason, reviewCommentBlock, reviewCommentNote, uploading, webBlocks, webElementBlock, databaseBlock, queryBlock, type Accepted, type Attachment } from "./attachments";

// What the service reports for a Claude model, and for Gemini.
const claude: Accepted[] = [
  { kind: "image", mimeTypes: ["image/png", "image/jpeg"], extensions: [".png", ".jpg", ".jpeg"], maxBytes: 20 << 20 },
  { kind: "document", mimeTypes: ["application/pdf"], extensions: [".pdf"], maxBytes: 32 << 20 },
  { kind: "text", mimeTypes: ["text/plain"], extensions: [".txt", ".md", ".csv"], maxBytes: 1 << 20 },
];
const gemini: Accepted[] = [...claude, { kind: "video", mimeTypes: ["video/mp4", "video/quicktime"], extensions: [".mp4", ".mov"], maxBytes: 2 ** 31 }];

describe("attachments", () => {
  it("accepts what the model takes, by name or type", () => {
    expect(acceptedAs(claude, { type: "image/png", name: "a.png" })?.kind).toBe("image");
    expect(acceptedAs(claude, { type: "", name: "notes.MD" })?.kind).toBe("text");
    expect(acceptedAs(claude, { type: "image/jpeg", name: "pasted" })?.kind).toBe("image");
    expect(acceptedAs(claude, { type: "video/mp4", name: "clip.mp4" })).toBeUndefined();
    expect(acceptedAs(gemini, { type: "video/mp4", name: "clip.mp4" })?.kind).toBe("video");
  });
  it("says why a file can't be attached", () => {
    expect(rejectReason({ type: "image/png", size: 10, name: "a.png" }, claude, "claude-sonnet-5")).toBe("");
    expect(rejectReason({ type: "video/mp4", size: 10, name: "clip.mp4" }, claude, "claude-sonnet-5")).toBe("claude-sonnet-5 can't take clip.mp4");
    expect(rejectReason({ type: "video/mp4", size: 10, name: "clip.mp4" }, claude, ""), "no model named").toBe("this model can't take clip.mp4");
    expect(rejectReason({ type: "image/png", size: (20 << 20) + 1, name: "big.png" }, claude, "m")).toMatch("larger than 20 MB");
    expect(rejectReason({ type: "video/mp4", size: maxUploadBytes + 1, name: "talk.mp4" }, gemini, "m")).toMatch("put it in the workspace");
    expect(rejectReason({ type: "text/plain", size: (1 << 20) + 1, name: "log.txt" }, claude, "m")).toMatch("larger than 1 MB");
  });
  it("builds the picker's accept list", () => {
    expect(acceptAttribute(claude)).toBe(".png,.jpg,.jpeg,image/png,image/jpeg,.pdf,application/pdf,.txt,.md,.csv,text/plain");
    expect(isDocument({ type: "", name: "dropped.PDF" })).toBe(true);
  });
  it("sends only uploaded files and waits for the rest", () => {
    const list: Attachment[] = [
      { key: "1", name: "a", url: "u1", id: "x" },
      { key: "2", name: "b", url: "u2" },
      { key: "3", name: "c", url: "u3", error: "too big" },
    ];
    expect(readyIds(list)).toEqual(["x"]);
    expect(uploading(list)).toBe(true);
    expect(uploading([list[0], list[2]])).toBe(false);
  });
  // N26 desktop-1#5: a failed upload was dropped from the prompt unsaid.
  it("holds the prompt while an upload failed", () => {
    expect(failedUpload([{ key: "1", name: "a", url: "u1", id: "x" }])).toBe(false);
    expect(failedUpload([{ key: "1", name: "a", url: "u1", id: "x" }, { key: "3", name: "c", url: "u3", error: "too big" }])).toBe(true);
  });
  it("sends web content as it is, uploading nothing", () => {
    const page = { kind: "web_page" as const, url: "http://localhost:3000/", title: "Home", html: "<p>hi</p>", text: "" };
    const list: Attachment[] = [
      { key: "1", name: "a", url: "u1", id: "x" },
      { key: "2", name: "Home", url: "", web: page },
    ];
    expect(uploading(list)).toBe(false);
    expect(readyIds(list)).toEqual(["x"]);
    expect(webBlocks(list)).toEqual([{ ...page, connection: "", statement: "" }]);
  });
  it("describes an uploaded file", () => {
    expect(describeImage({ width: 1280, height: 720, size: 2n * 1024n * 1024n, resized: true })).toBe("1280×720 · 2.0 MB · scaled down");
    expect(describeImage({ width: 10, height: 10, size: 100, resized: false })).toBe("10×10 · 1 KB");
    expect(describeImage({ width: 0, height: 0, size: 3n << 20n, resized: false, mimeType: "application/pdf", pages: 12 })).toBe("12 pages · 3.0 MB");
    expect(describeImage({ width: 0, height: 0, size: 2048, resized: false, mimeType: "application/pdf", pages: 1 })).toBe("1 page · 2 KB");
    expect(describeImage({ width: 0, height: 0, size: 5 << 20, resized: false, kind: "audio", seconds: 192 })).toBe("3:12 · 5.0 MB");
    expect(describeImage({ width: 0, height: 0, size: 2048, resized: false, kind: "video" })).toBe("2 KB");
    expect(describeImage({ width: 0, height: 0, size: 2048, resized: false, kind: "text" })).toBe("2 KB");
  });
  it("formats a length", () => {
    expect([clock(5), clock(192), clock(3725)]).toEqual(["0:05", "3:12", "1:02:05"]);
  });
});

describe("data in a chat (spec_059_data)", () => {
  const table = create(DataTableSchema, {
    columns: [
      { name: "id", type: "integer", dbType: "int4", description: "The order" },
      { name: "customer", type: "string", length: 80n, nullable: true },
    ],
    rowsJson: '[[1042, "Ada"], [1043, null]]',
    total: 2,
    truncated: true,
  });

  it("adds a connection, read as the message goes", () => {
    expect(databaseBlock("shop")).toEqual({ kind: "database", url: "", title: "shop", html: "", text: "", connection: "shop" });
  });

  it("adds a query's result as its table", () => {
    const b = queryBlock("shop", "recent", "SELECT id, customer FROM orders", table);
    expect(b.kind).toBe("data_query");
    expect(b.title).toBe("shop · recent · Rows: 2");
    expect(JSON.parse(b.text)).toEqual({
      columns: [
        { name: "id", description: "The order", type: "integer", length: null, db_type: "int4" },
        { name: "customer", description: "", type: "string", length: 80, nullable: true },
      ],
      rows: [
        [1042, "Ada"],
        [1043, null],
      ],
      total: 2,
      truncated: true,
    });
    expect(queryBlock("shop", "", "SELECT 1", create(DataTableSchema, { rowsJson: "{" })).title).toBe("shop · SQL · Rows: 0");
    // What's sent: the block's fields, not the table kept for its chip.
    const sent = webBlocks([{ key: "k", name: b.title, url: "", web: b }]);
    expect(sent).toEqual([{ kind: "data_query", url: "", title: b.title, html: "", text: b.text, connection: "shop", statement: "SELECT id, customer FROM orders" }]);
  });
});

// Implements: DESK-08, DSK-116
describe("reply citations (DESK-08, DSK-116)", () => {
  it("builds a citation WebBlock with turn title and sends it in webBlocks", () => {
    const block = citationBlock("  Keep the lexer pure.  ", "Parser refactor");
    expect(block).toEqual({
      kind: "citation",
      url: "",
      title: "Parser refactor",
      html: "",
      text: "Keep the lexer pure.",
    });
    expect(citationBlock("Hello").title).toBe("Assistant reply");
    expect(webBlocks([{ key: "c1", name: block.title, url: "", web: block }])).toEqual([
      { kind: "citation", url: "", title: "Parser refactor", html: "", text: "Keep the lexer pure.", connection: "", statement: "" },
    ]);
  });

  it.each([
    ["short text", "line one\n  line two", 72, "line one line two"],
    ["long text truncated", "abcdefghij", 6, "abcde…"],
  ])("compactQuote formats %s", (_label, input, maxLen, want) => {
    expect(compactQuote(input, maxLen)).toBe(want);
  });
});

// Implements: DESK-03, DSK-120
describe("inline review comments (DESK-03, DSK-120)", () => {
  it("builds a review_comment WebBlock and batches multiple comments in webBlocks", () => {
    const first = reviewCommentBlock({
      path: "internal/cart/discount.go",
      startLine: 44,
      endLine: 40,
      snippet: "total += it.Cents\n",
      comment: "Guard against negative cents.",
    });
    expect(first).toEqual({
      kind: "review_comment",
      url: "internal/cart/discount.go:40-44",
      title: "internal/cart/discount.go (L40–44)",
      html: "",
      text: "total += it.Cents\n\nComment: Guard against negative cents.",
    });
    expect(reviewCommentNote(first.text)).toBe("Guard against negative cents.");

    const second = reviewCommentBlock({
      path: "web/app.ts",
      startLine: 2,
      endLine: 2,
      snippet: "return items.reduce((a, b) => a + b.cents, 0);",
      comment: "Handle empty array explicitly.",
    });
    expect(second.url).toBe("web/app.ts:2-2");
    expect(second.title).toBe("web/app.ts (L2)");

    const sent = webBlocks([
      { key: "r1", name: first.title, url: "", web: first },
      { key: "r2", name: second.title, url: "", web: second },
    ]);
    expect(sent).toEqual([
      { kind: "review_comment", url: "internal/cart/discount.go:40-44", title: "internal/cart/discount.go (L40–44)", html: "", text: first.text, connection: "", statement: "" },
      { kind: "review_comment", url: "web/app.ts:2-2", title: "web/app.ts (L2)", html: "", text: second.text, connection: "", statement: "" },
    ]);
  });

  it.each([
    [12, 12, "L12"],
    [12, 18, "L12–18"],
    [18, 12, "L12–18"],
  ])("formatLineRange(%i, %i) -> %s", (a, b, want) => {
    expect(formatLineRange(a, b)).toBe(want);
  });
});

// Implements: DESK-11, DSK-125
describe("picked browser DOM elements (DESK-11, DSK-125)", () => {
  it("builds a web_element WebBlock with selector, bounding box, text, and outerHTML", () => {
    const block = webElementBlock({
      selector: "button#pay-now.primary",
      outerHTML: '<button id="pay-now" class="primary">Pay $42</button>',
      text: "  Pay $42  ",
      boundingBox: { x: 10.2, y: 24.8, width: 140, height: 44 },
      url: "http://localhost:3000/checkout",
      title: "Checkout",
    });
    expect(block).toEqual({
      kind: "web_element",
      url: "http://localhost:3000/checkout",
      title: "button#pay-now.primary",
      html: '<button id="pay-now" class="primary">Pay $42</button>',
      text: "Selector: button#pay-now.primary\nBounding box: x=10, y=25, width=140, height=44\nText: Pay $42",
    });
    expect(webBlocks([{ key: "el1", name: block.title, url: "", web: block }])).toEqual([
      {
        kind: "web_element",
        url: "http://localhost:3000/checkout",
        title: "button#pay-now.primary",
        html: '<button id="pay-now" class="primary">Pay $42</button>',
        text: block.text,
        connection: "",
        statement: "",
      },
    ]);
  });
});
