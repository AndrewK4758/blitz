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

import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it, vi } from "vitest";
import {
  absolutePaths,
  pagePermission,
  agentAddressAllowed,
  agentRequestAllowed,
  agentRequestResolved,
  hostRestart,
  restartDelay,
  strictestReach,
  devToolsAllowed,
  devToolsCommand,
  matchDomain,
  stringList,
  profileName,
  profilePartition,
  DroppedPaths,
  appMenu,
  bounds,
  consoleLine,
  contentScript,
  englishMenu,
  gpuOff,
  isExternal,
  isLocalHost,
  isWindowMethod,
  resolveDialogDir,
  keepLine,
  linkArgs,
  maxConsoleLines,
  maxContentHTML,
  maxLinkPrompt,
  menuLabels,
  isPageCertificate,
  originOf,
  pageEvents,
  parseDeepLink,
  parseRunLink,
  parseTasksLink,
  isShowLink,
  tasksURL,
  parseLink,
  parsePing,
  pingBody,
  renewEvery,
  shouldRenew,
  pictureExtension,
  previewContent,
  previewId,
  previewStep,
  addressURL,
  previewURL,
  printCheckScript,
  printLoadScript,
  printOptions,
  printWait,
  text,
  theme,
  unsaved,
  waitForPrint,
  windowMethods,
  withTimeout,
  within,
  withinAnyRoot,
} from "./logic";

// The host's daily ping, sent through the system's network (spec_054
// AI-14): a ping line is read only when whole, and its proxy field says
// whether a proxy carries it, never which.
describe("parsePing", () => {
  const body = { install: "ab", day: "2026-11-13", front: "desktop" };
  const line = (ping: unknown) => JSON.stringify({ ping });
  it.each([
    { name: "the host's ping", line: line({ id: "1", url: "https://license.retailcortex.com/v1/blitz/active", body }), want: { id: "1", url: "https://license.retailcortex.com/v1/blitz/active", body } },
    { name: "a test server on the loopback", line: line({ id: "2", url: "http://127.0.0.1:8080/active", body }), want: { id: "2", url: "http://127.0.0.1:8080/active", body } },
    { name: "a link line", line: '{"url":"https://127.0.0.1:5123/open?t=ab12","fingerprint":"AB"}', want: undefined },
    { name: "not JSON", line: "starting", want: undefined },
    { name: "no id", line: line({ url: "https://x.example/a", body }), want: undefined },
    { name: "plain http elsewhere", line: line({ id: "1", url: "http://x.example/a", body }), want: undefined },
    { name: "a nested body", line: line({ id: "1", url: "https://x.example/a", body: { a: { b: "c" } } }), want: undefined },
    { name: "a list for a body", line: line({ id: "1", url: "https://x.example/a", body: ["a"] }), want: undefined },
  ])("$name", ({ line, want }) => expect(parsePing(line)).toEqual(want));
});

describe("pingBody", () => {
  const body = { install: "ab", front: "desktop" };
  it.each([
    { rule: "DIRECT", want: "N" },
    { rule: "", want: "N" },
    { rule: "PROXY proxy.corp:8080", want: "Y" },
    { rule: "PROXY proxy.corp:8080; DIRECT", want: "Y" },
    { rule: "HTTPS secure.corp:443", want: "Y" },
    { rule: "SOCKS5 socks.corp:1080", want: "Y" },
  ])("$rule", ({ rule, want }) => {
    const got = JSON.parse(pingBody(body, rule)) as Record<string, string>;
    expect(got).toEqual({ ...body, proxy: want });
    expect(JSON.stringify(got)).not.toContain("corp");
  });
});

describe("parseLink", () => {
  const fp = Array(32).fill("AB").join(":");
  const line = (url: string, fingerprint: string = fp) => JSON.stringify({ url, fingerprint });
  it.each([
    { name: "the host's link", line: line("https://127.0.0.1:5123/open?t=ab12"), want: { url: "https://127.0.0.1:5123/open?t=ab12", fingerprint: fp } },
    { name: "not JSON", line: "starting", want: undefined },
    { name: "no url", line: '{"link":"x"}', want: undefined },
    { name: "no fingerprint", line: '{"url":"https://127.0.0.1:5123/open?t=ab12"}', want: undefined },
    { name: "a fingerprint too short", line: line("https://127.0.0.1:5123/open?t=ab12", "AB:CD"), want: undefined },
    { name: "a fingerprint in lower case", line: line("https://127.0.0.1:5123/open?t=ab12", fp.toLowerCase()), want: undefined },
    { name: "another host", line: line("https://example.com:5123/open?t=ab12"), want: undefined },
    { name: "plain http", line: line("http://127.0.0.1:5123/open?t=ab12"), want: undefined },
    { name: "no port", line: line("https://127.0.0.1/open?t=ab12"), want: undefined },
    { name: "another path", line: line("https://127.0.0.1:5123/?t=ab12"), want: undefined },
    { name: "no ticket", line: line("https://127.0.0.1:5123/open"), want: undefined },
    { name: "a ticket that isn't hex", line: line("https://127.0.0.1:5123/open?t=../x"), want: undefined },
  ])("$name", ({ line, want }) => expect(parseLink(line)).toEqual(want));
});

describe("shouldRenew", () => {
  const origin = "https://127.0.0.1:5123";
  it.each([
    { name: "a certificate error on the page", error: "net::ERR_CERT_DATE_INVALID", url: origin + "/blitz.v1.X/Y", last: 0, now: renewEvery, want: true },
    { name: "the page itself", error: "net::ERR_CERT_AUTHORITY_INVALID", url: origin + "/", last: 0, now: renewEvery, want: true },
    { name: "renewed a moment ago", error: "net::ERR_CERT_DATE_INVALID", url: origin + "/", last: 1000, now: 1000 + renewEvery - 1, want: false },
    { name: "another error", error: "net::ERR_CONNECTION_REFUSED", url: origin + "/", last: 0, now: renewEvery, want: false },
    { name: "another site's certificate", error: "net::ERR_CERT_DATE_INVALID", url: "https://example.com/", last: 0, now: renewEvery, want: false },
    { name: "another port", error: "net::ERR_CERT_DATE_INVALID", url: "https://127.0.0.1:5124/", last: 0, now: renewEvery, want: false },
  ])("$name", ({ error, url, last, now, want }) => expect(shouldRenew(error, url, origin, last, now)).toBe(want));
  it("not before the page is served", () => expect(shouldRenew("net::ERR_CERT_DATE_INVALID", "https://127.0.0.1:5123/", "", 0, renewEvery)).toBe(false));
});

describe("isPageCertificate", () => {
  const fp = Array(32).fill("AB").join(":");
  it.each([
    { name: "the page server's", host: "127.0.0.1", fingerprint: fp, pinned: fp, want: true },
    { name: "another certificate on the loopback address", host: "127.0.0.1", fingerprint: fp.replace("AB", "CD"), pinned: fp, want: false },
    { name: "the same certificate for another host", host: "example.com", fingerprint: fp, pinned: fp, want: false },
    { name: "nothing pinned yet", host: "127.0.0.1", fingerprint: "", pinned: "", want: false },
  ])("$name", ({ host, fingerprint, pinned, want }) => expect(isPageCertificate(host, fingerprint, pinned)).toBe(want));
});

describe("originOf", () => {
  it("is the URL's origin, or empty", () => {
    expect(originOf("https://127.0.0.1:5123/open?t=ab")).toBe("https://127.0.0.1:5123");
    expect(originOf("not a url")).toBe("");
  });
});

describe("isExternal", () => {
  it.each([
    { url: "https://example.com/a", want: true },
    { url: " http://example.com ", want: true },
    { url: "mailto:someone@example.com", want: true },
    { url: "mailto:", want: false },
    { url: "file:///etc/passwd", want: false },
    { url: "javascript:alert(1)", want: false },
    { url: "blitz://open?dir=/tmp", want: false },
    { url: "nonsense", want: false },
  ])("$url: $want", ({ url, want }) => expect(isExternal(url)).toBe(want));
});

describe("the app menu", () => {
  it("takes the page's words, English where one is missing", () => {
    expect(menuLabels(undefined)).toEqual(englishMenu);
    expect(menuLabels({ about: "À propos de Blitz", settings: "  ", quit: 3 })).toEqual({ ...englishMenu, about: "À propos de Blitz" });
  });

  it("has About and Settings for the page, then Hide and Quit", () => {
    const items = appMenu(englishMenu);
    expect(items[0]).toEqual({ label: "About Blitz", event: "menu:about" });
    expect(items).toContainEqual({ label: "Settings…", accelerator: "CmdOrCtrl+,", event: "menu:settings" });
    expect(items.at(-1)).toEqual({ label: "Quit Blitz", accelerator: "CmdOrCtrl+Q", role: "quit" });
    expect(items.filter((i) => i === "separator")).toHaveLength(3);
  });
});

describe("unsaved", () => {
  it.each([
    { name: "none", v: undefined, want: { message: "", quit: "", cancel: "" } },
    { name: "an empty message", v: { message: "", quit: "Quit" }, want: { message: "", quit: "", cancel: "" } },
    { name: "changes", v: { message: "2 files aren't saved.", quit: "Quitter", cancel: "Annuler" }, want: { message: "2 files aren't saved.", quit: "Quitter", cancel: "Annuler" } },
    { name: "changes without the buttons' words", v: { message: "Unsaved." }, want: { message: "Unsaved.", quit: "Quit", cancel: "Cancel" } },
  ])("$name", ({ v, want }) => expect(unsaved(v)).toEqual(want));
});

describe("what the page sends", () => {
  it("takes a theme, else follows the system", () => {
    expect(theme("dark")).toBe("dark");
    expect(theme("light")).toBe("light");
    expect(theme("purple")).toBe("system");
  });

  it("prints on A4 or Letter with 15 mm margins", () => {
    expect(printOptions("Letter").pageSize).toBe("Letter");
    expect(printOptions("Tabloid").pageSize).toBe("A4");
    expect(printOptions("A4").margins.top).toBeCloseTo(0.5906, 3);
  });

  it("calls only the window's methods", () => {
    expect(isWindowMethod("PrintPDF")).toBe(true);
    expect(isWindowMethod("GetPrefs")).toBe(false);
    expect(isWindowMethod(7)).toBe(false);
  });

  it("reads text arguments", () => {
    expect(text(["a", 2], 0)).toBe("a");
    expect(text(["a", 2], 1)).toBe("");
    expect(text([], 3)).toBe("");
  });
});

describe("isShowLink", () => {
  it.each(["blitz://show", "blitz://show/", " blitz:show "])("reads %s", (raw) => expect(isShowLink(raw)).toBe(true));
  it.each(["blitz://open?dir=/x", "https://show", "nonsense"])("ignores %s", (raw) => expect(isShowLink(raw)).toBe(false));
});

describe("parseTasksLink", () => {
  it.each([
    ["blitz://tasks", { notify: false, title: "Blitz", body: "" }],
    ["blitz://tasks?notify=1&title=Refund%20triage&body=Approve%20it", { notify: true, title: "Refund triage", body: "Approve it" }],
    ["blitz:tasks/", { notify: false, title: "Blitz", body: "" }],
  ])("reads %s", (raw, want) => expect(parseTasksLink(raw)).toEqual(want));
  it.each(["blitz://open?dir=/x", "https://tasks", "nonsense"])("ignores %s", (raw) => expect(parseTasksLink(raw)).toBeUndefined());
  it("cuts long text", () => expect(parseTasksLink("blitz://tasks?title=" + "x".repeat(500))!.title).toHaveLength(200));
  it("opens the page on the tasks window", () => {
    expect(tasksURL("http://127.0.0.1:5/open?t=ab")).toBe("http://127.0.0.1:5/open?t=ab&tasks");
    expect(tasksURL("http://127.0.0.1:5/")).toBe("http://127.0.0.1:5/?tasks");
  });
});

describe("parseDeepLink", () => {
  it.each([
    { name: "a folder and a prompt", raw: "blitz://open?dir=/tmp/shop&prompt=Fix%20the%20tests", want: { dir: "/tmp/shop", prompt: "Fix the tests" } },
    { name: "the home folder", raw: "blitz://open?dir=~/shop", want: { dir: "/home/me/shop", prompt: "" } },
    { name: "a Windows folder", raw: "blitz://open?dir=C:%5CUsers%5Cme", want: { dir: "C:\\Users\\me", prompt: "" } },
    { name: "a relative folder", raw: "blitz://open?dir=shop", want: undefined },
    { name: "no folder", raw: "blitz://open?prompt=hi", want: undefined },
    { name: "another action", raw: "blitz://run?dir=/tmp", want: undefined },
    { name: "another scheme", raw: "https://open?dir=/tmp", want: undefined },
    { name: "a folder's workers", raw: "blitz://workers?dir=/tmp/shop&prompt=ignored", want: { dir: "/tmp/shop", prompt: "", view: "workers" } },
    { name: "a job's details, from the tray", raw: "blitz://workers?dir=/tmp/shop&worker=nightly", want: { dir: "/tmp/shop", prompt: "", view: "workers", worker: "nightly" } },
    { name: "workers without a folder", raw: "blitz://workers", want: undefined },
    { name: "a folder's processes", raw: "blitz://processes?dir=/tmp/shop", want: { dir: "/tmp/shop", prompt: "", view: "processes" } },
    { name: "a process's output, from the tray", raw: "blitz://processes?dir=/tmp/shop&id=3", want: { dir: "/tmp/shop", prompt: "", view: "processes", process: 3 } },
    { name: "a process that isn't a number", raw: "blitz://processes?dir=/tmp/shop&id=x", want: { dir: "/tmp/shop", prompt: "", view: "processes" } },
    { name: "processes without a folder", raw: "blitz://processes", want: undefined },
    { name: "workers of a relative folder", raw: "blitz://workers?dir=shop", want: undefined },
    { name: "another action", raw: "blitz://settings?dir=/tmp", want: undefined },
    { name: "a prompt too long", raw: `blitz://open?dir=/tmp&prompt=${"x".repeat(maxLinkPrompt + 1)}`, want: undefined },
    { name: "a workflow's canvas, from the tray", raw: "blitz://workflow?dir=/tmp/shop&workflow=brief", want: { dir: "/tmp/shop", prompt: "", view: "workflows", workflow: "brief", run: "" } },
    { name: "a workflow's run", raw: "blitz://workflow?dir=/tmp/shop&workflow=brief&run=r1", want: { dir: "/tmp/shop", prompt: "", view: "workflows", workflow: "brief", run: "r1" } },
    { name: "a workflow not named", raw: "blitz://workflow?dir=/tmp/shop", want: undefined },
    { name: "a workflow in a relative folder", raw: "blitz://workflow?dir=shop&workflow=brief", want: undefined },
  ])("$name", ({ raw, want }) => expect(parseDeepLink(raw, "/home/me")).toEqual(want));

  it("finds the links among a command line's arguments", () => {
    expect(linkArgs(["/app/blitz", "--flag", "blitz://open?dir=/tmp"])).toEqual(["blitz://open?dir=/tmp"]);
  });
});

describe("previewURL", () => {
  it.each([
    { raw: "http://localhost:3000/a?b#c", want: "http://localhost:3000/a?b#c" },
    { raw: "https://example.com", want: "https://example.com/" },
    { raw: "  localhost:5173 ", want: "http://localhost:5173/" },
    { raw: "localhost", want: "http://localhost/" },
    { raw: "127.0.0.1:8000/docs", want: "http://127.0.0.1:8000/docs" },
    { raw: "[::1]:8080", want: "http://[::1]:8080/" },
    { raw: "app.localhost:3000", want: "http://app.localhost:3000/" },
    { raw: "example.com", want: "https://example.com/" },
    { raw: "example.com:8443/x", want: "https://example.com:8443/x" },
    { raw: "file:///etc/passwd", want: undefined },
    { raw: "javascript:alert(1)", want: undefined },
    { raw: "data:text/html,hi", want: undefined },
    { raw: "blitz://open?dir=/", want: undefined },
    { raw: "mailto:a@b.c", want: undefined },
    { raw: "http://", want: undefined },
    { raw: "", want: undefined },
    { raw: 42, want: undefined },
  ])("$raw", ({ raw, want }) => expect(previewURL(raw)).toBe(want));
});

describe("addressURL", () => {
  const google = (q: string) => `https://www.google.com/search?q=${q}`;
  it.each([
    { raw: "localhost:3000", want: "http://localhost:3000/" },
    { raw: "localhost", want: "http://localhost/" },
    { raw: "example.com", want: "https://example.com/" },
    { raw: "https://example.com/a?b", want: "https://example.com/a?b" },
    { raw: "intranet:8080/x", want: "https://intranet:8080/x" },
    { raw: "[::1]:8080", want: "http://[::1]:8080/" },
    { raw: "golang", want: google("golang") },
    { raw: "react hooks", want: google("react%20hooks") },
    { raw: "  what is 2+2? ", want: google("what%20is%202%2B2%3F") },
    { raw: "c++/templates", want: google("c%2B%2B%2Ftemplates") },
    { raw: "react: hooks", want: google("react%3A%20hooks") },
    { raw: "file:///etc/passwd", want: undefined },
    { raw: "javascript:alert(1)", want: undefined },
    { raw: "", want: undefined },
    { raw: 42, want: undefined },
  ])("$raw", ({ raw, want }) => expect(addressURL(raw)).toBe(want));
});

describe("isLocalHost", () => {
  it("is this machine's names only", () => {
    for (const h of ["localhost", "LOCALHOST", "web.localhost", "127.0.0.1", "[::1]", "::1"]) expect(isLocalHost(h)).toBe(true);
    for (const h of ["example.com", "localhost.example.com", "127.0.0.2", ""]) expect(isLocalHost(h)).toBe(false);
  });
});

describe("previewId", () => {
  it("takes plain IDs only", () => {
    expect(previewId("web-1_a")).toBe("web-1_a");
    expect(previewId("")).toBeUndefined();
    expect(previewId("a/b")).toBeUndefined();
    expect(previewId("x".repeat(65))).toBeUndefined();
    expect(previewId(7)).toBeUndefined();
  });
});

describe("bounds", () => {
  it("rounds, and keeps them on the window", () => {
    expect(bounds({ x: 10.4, y: -3, width: 200.6, height: 1e9 })).toEqual({ x: 10, y: 0, width: 201, height: 100_000 });
  });
  it.each([null, "x", {}, { x: 1, y: 1, width: 1 }, { x: 1, y: 1, width: 1, height: NaN }, { x: "1", y: 1, width: 1, height: 1 }])("refuses %j", (v) => expect(bounds(v)).toBeUndefined());
});

describe("previewStep", () => {
  it("is a step, never an address", () => {
    for (const s of ["back", "forward", "reload", "stop"]) expect(previewStep(s)).toBe(s);
    expect(previewStep("localhost:3000")).toBeUndefined();
    expect(previewStep({})).toBeUndefined();
  });
});

describe("console", () => {
  it("keeps errors, with where they came from", () => {
    expect(consoleLine("error", "boom", "http://x/app.js", 12)).toBe("boom (http://x/app.js:12)");
    expect(consoleLine("error", "boom", "http://x/app.js", 0)).toBe("boom (http://x/app.js)");
    expect(consoleLine("error", "boom", "", 0)).toBe("boom");
    expect(consoleLine("error", "x".repeat(5000), "", 0)).toHaveLength(4000);
    expect(consoleLine("warning", "meh", "", 0)).toBeUndefined();
    expect(consoleLine("info", "hi", "", 0)).toBeUndefined();
  });
  it("keeps the latest lines", () => {
    const lines: string[] = [];
    for (let i = 0; i < maxConsoleLines + 5; i++) keepLine(lines, String(i));
    expect(lines).toHaveLength(maxConsoleLines);
    expect(lines[0]).toBe("5");
    expect(lines.at(-1)).toBe(String(maxConsoleLines + 4));
  });
});

describe("previewContent", () => {
  it("is strings, cut to the limit", () => {
    expect(previewContent({ url: "http://x/", title: "T", html: "<p>a</p>", selection: 3 })).toEqual({ url: "http://x/", title: "T", html: "<p>a</p>", selection: "" });
    expect(previewContent(undefined)).toEqual({ url: "", title: "", html: "", selection: "" });
    expect(previewContent({ html: "x".repeat(maxContentHTML + 1) }).html).toHaveLength(maxContentHTML);
  });
  it("reads the page and the selection", () => {
    // The script as a function of a page like the preview's.
    const range = { cloneContents: () => "<b>sel</b>" };
    const page = {
      window: { getSelection: () => ({ rangeCount: 1, isCollapsed: false, getRangeAt: () => range }) },
      document: {
        title: "Home",
        documentElement: { outerHTML: "<html>hi</html>" },
        createElement: () => {
          const box = { innerHTML: "", appendChild: (s: string) => void (box.innerHTML += s) };
          return box;
        },
      },
      location: { href: "http://localhost:3000/" },
    };
    const run = new Function("window", "document", "location", `return ${contentScript};`);
    expect(run(page.window, page.document, page.location)).toEqual({ url: "http://localhost:3000/", title: "Home", html: "<html>hi</html>", selection: "<b>sel</b>" });
    page.window.getSelection = () => ({ rangeCount: 0, isCollapsed: true, getRangeAt: () => range });
    expect(run(page.window, page.document, page.location).selection).toBe("");
  });
});

// A sandboxed preload can't import logic.ts: its own lists must say the same.
describe("preload", () => {
  const src = readFileSync(path.join(__dirname, "preload.ts"), "utf8");
  const list = (re: RegExp) => [...(src.match(re)?.[1] ?? "").matchAll(/"([^"]+)"/g)].map((m) => m[1]);
  it("offers the window's calls", () => expect(list(/const methods = \[([^\]]*)\]/)).toEqual([...windowMethods]));
  it("passes on the window's events", () => expect(list(/const events = new Set\(\[([^\]]*)\]\)/)).toEqual([...pageEvents]));
});

describe("gpuOff", () => {
  it.each([
    { env: {}, prefs: undefined, want: false },
    { env: {}, prefs: '{"gpu":"on"}', want: false },
    { env: {}, prefs: '{"gpu":"off"}', want: true },
    { env: { BLITZ_GPU: "off" }, prefs: '{"gpu":"on"}', want: true },
    { env: {}, prefs: "not json", want: false },
  ])("$env $prefs", ({ env, prefs, want }) => expect(gpuOff(env, prefs)).toBe(want));
});

describe("printing waits for fonts and pictures", () => {
  it("starts them loading, and says when they're ready", () => {
    const loaded: string[] = [];
    const font = { load: async () => void loaded.push("font") };
    const img = { complete: false, decode: async () => void loaded.push("img") };
    const doc = { fonts: Object.assign([font], { status: "loading" }), images: [img], body: { getBoundingClientRect: () => ({}) } };
    const run = (code: string) => new Function("document", `return ${code};`)(doc);
    expect(run(printLoadScript)).toBe(true);
    expect(loaded).toEqual(["font", "img"]);
    expect(run(printCheckScript)).toBe(false);
    doc.fonts.status = "loaded";
    img.complete = true;
    expect(run(printCheckScript)).toBe(true);
  });
  it("waits until ready, or the deadline, then lets the page paint", async () => {
    let t = 0;
    const slept: number[] = [];
    const sleep = async (ms: number) => void (slept.push(ms), (t += ms));
    let asks = 0;
    await waitForPrint(async () => ++asks === 3, sleep, () => t);
    expect(asks).toBe(3);
    expect(slept).toEqual([printWait.everyMs, printWait.everyMs, printWait.settleMs]);
    t = 0;
    slept.length = 0;
    await waitForPrint(async () => false, sleep, () => t);
    expect(t).toBe(printWait.deadlineMs + printWait.settleMs);
    t = 0;
    slept.length = 0;
    await waitForPrint(() => Promise.reject(new Error("gone")), sleep, () => t);
    expect(slept).toEqual([printWait.settleMs]);
  });
});

describe("pictureExtension", () => {
  it.each([
    ["image/png", "png"],
    ["image/jpeg; charset=binary", "jpg"],
    ["IMAGE/SVG+XML", "svg"],
    ["image/webp", "webp"],
    ["text/html", ""],
    ["", ""],
  ])("%s", (type, want) => expect(pictureExtension(type)).toBe(want));
});

describe("parseRunLink", () => {
  it("reads a failed run's notification and the run it opens", () =>
    expect(parseRunLink("blitz://run?notify=1&title=brief+failed&body=stopped+at+Save&dir=%2FUsers%2Fme%2Fshop&workflow=brief&run=flow-1")).toEqual({
      title: "brief failed",
      body: "stopped at Save",
      open: { dir: "/Users/me/shop", prompt: "", view: "workflows", workflow: "brief", run: "flow-1" },
    }));
  it("takes a Windows folder, and Blitz for a missing title", () => expect(parseRunLink("blitz://run?dir=C%3A%5Cshop")).toMatchObject({ title: "Blitz", open: { dir: "C:\\shop" } }));
  it.each(["blitz://run?dir=shop", "blitz://run", "blitz://tasks?dir=/x", "https://run?dir=/x", "nonsense"])("ignores %s", (raw) => expect(parseRunLink(raw)).toBeUndefined());
});

describe("absolutePaths", () => {
  const abs = (p: string) => p.startsWith("/");
  it.each([
    ["absolute paths", ["/a/b", "/c"], ["/a/b", "/c"]],
    ["relative ones left out", ["a/b", "/c", ""], ["/c"]],
    ["anything but strings left out", ["/a", 7, null, { p: "/b" }], ["/a"]],
    ["a NUL left out", ["/a\0b"], []],
    ["not a list", "/a", []],
  ])("%s", (_name, a, want) => expect(absolutePaths(a, abs)).toEqual(want));
});

describe("DroppedPaths", () => {
  it("takes only what was dropped, once", () => {
    const d = new DroppedPaths();
    d.add(["/a", "/b"]);
    expect(d.take(["/a", "/x", "/a"])).toEqual(["/a"]);
    expect(d.take(["/a", "/b"])).toEqual(["/b"]);
    expect(d.take(["/b"])).toEqual([]);
  });
  it("keeps the newest", () => {
    const d = new DroppedPaths(2);
    d.add(["/a", "/b"]);
    d.add(["/c", "/a"]);
    expect(d.take(["/a", "/b", "/c"])).toEqual(["/a", "/c"]);
  });
});

describe("browser profiles", () => {
  it.each([
    ["work", "work"],
    ["client-a_2", "client-a_2"],
    ["Work", undefined],
    ["../x", undefined],
    ["", undefined],
    [7, undefined],
  ])("profileName(%j)", (v, want) => expect(profileName(v)).toBe(want));
  it("keeps each profile in its own partition", () => expect(profilePartition("work")).toBe("persist:profile-work"));
});

describe("the agent's view", () => {
  const open = { allowLocal: false, deny: ["*.blocked.example", "evil.example"] };
  const local = { ...open, allowLocal: true };
  it.each([
    ["a web page", "https://shop.example/", open, true],
    ["a WebSocket", "wss://shop.example/live", open, true],
    ["data and about:blank", "data:text/plain,hi", open, true],
    ["a denied domain", "https://evil.example/", open, false],
    ["a denied domain's subdomain", "https://a.blocked.example/x", open, false],
    ["cloud metadata, even allowed local", "http://169.254.169.254/latest", local, false],
    ["link-local IPv6", "http://[fe80::1]/", local, false],
    ["localhost", "http://localhost:3000/", open, false],
    ["localhost, allowed", "http://localhost:3000/", local, true],
    ["a private address", "http://192.168.1.10/", open, false],
    ["a private address, allowed", "http://10.0.0.2/", local, true],
    ["loopback IPv6", "http://[::1]:8080/", open, false],
    ["a file", "file:///etc/passwd", local, false],
    ["javascript", "javascript:alert(1)", local, false],
    ["nonsense", "not a url", local, false],
    ["IPv4-mapped loopback", "http://[::ffff:127.0.0.1]:8080/", open, false],
    ["IPv4-mapped loopback, allowed", "http://[::ffff:127.0.0.1]:8080/", local, true],
    ["IPv4-mapped metadata, even allowed local", "http://[::ffff:169.254.169.254]/", local, false],
    ["IPv4-mapped private, in hex", "http://[::ffff:c0a8:101]/", open, false],
    ["IPv4-compatible loopback", "http://[::127.0.0.1]/", open, false],
    ["NAT64 loopback", "http://[64:ff9b::7f00:1]/", open, false],
    ["NAT64 metadata, even allowed local", "http://[64:ff9b::a9fe:a9fe]/", local, false],
    ["6to4 private", "http://[2002:c0a8:0101::1]/", open, false],
    ["a decimal loopback address", "http://2130706433/", open, false],
    ["an octal loopback address", "http://0177.0.0.1/", open, false],
    ["the unspecified address", "http://0.0.0.0:8080/", local, false],
    ["the unspecified IPv6 address", "http://[::]:8080/", local, false],
    ["multicast", "http://224.0.0.1/", local, false],
    ["unique local IPv6", "http://[fd00::1]/", open, false],
    ["a public IPv6 address", "http://[2606:4700::1111]/", open, true],
    ["NAT64 public", "http://[64:ff9b::808:808]/", open, true],
  ])("%s", (_name, url, reach, want) => expect(agentRequestAllowed(url, reach)).toBe(want));

  // Names are judged by what they resolve to, as WEB-32's proxy does
  // after DNS: a name for a local address (nip.io, a rebinding domain) is
  // refused unless local addresses are allowed, metadata never.
  const dns: Record<string, string[]> = {
    "shop.example": ["93.184.216.34", "2606:2800:220:1::1"],
    "127.0.0.1.nip.io": ["127.0.0.1"],
    "localtest.me": ["::1", "127.0.0.1"],
    "rebind.example": ["93.184.216.34", "10.0.0.5"],
    "metadata.example": ["169.254.169.254"],
    "mapped.example": ["::ffff:192.168.1.1"],
    "jira.corp.example": ["10.20.0.7"],
    "vpn.corp.example": ["100.101.0.4", "fd7a:115c:a1e0::4"],
    "loop.corp.example": ["127.0.0.1"],
    "meta.corp.example": ["169.254.169.254"],
    "wiki.corp.internal": ["192.168.4.4"],
  };
  // The browser profile's own sites (EL-17b): an intranet over VPN or split-horizon DNS.
  const work = { allowLocal: false, deny: ["evil.example"], sites: ["*.corp.example", "wiki.corp.internal"] };
  const resolve = (host: string) => (dns[host] ? Promise.resolve(dns[host]) : Promise.reject(new Error(`no such host ${host}`)));
  it.each([
    ["a public name", "https://shop.example/", open, true],
    ["a name for loopback", "http://127.0.0.1.nip.io:11434/", open, false],
    ["a name for loopback, allowed", "http://127.0.0.1.nip.io:11434/", local, true],
    ["a name for loopback IPv6", "http://localtest.me/", open, false],
    ["a name with one private address among public ones", "http://rebind.example/", open, false],
    ["a name for metadata, even allowed local", "http://metadata.example/", local, false],
    ["a name for an IPv4-mapped private address", "http://mapped.example/", open, false],
    ["a name that doesn't resolve", "http://nowhere.example/", local, false],
    ["a literal address, not resolved", "http://8.8.8.8/", open, true],
    ["a denied domain, not resolved", "https://evil.example/", open, false],
    ["data", "data:text/plain,hi", open, true],
    ["a profile site on a private address", "https://jira.corp.example/browse/PROJ-1", work, true],
    ["a profile site over a CGNAT VPN and unique local IPv6", "https://vpn.corp.example/", work, true],
    ["a private address, not a profile site", "https://jira.corp.example/", open, false],
    ["a profile site on loopback", "http://loop.corp.example/", work, false],
    ["a profile site on metadata", "http://meta.corp.example/", work, false],
    ["a profile site named .internal", "https://wiki.corp.internal/", work, true],
    ["a private literal address, not a site", "http://10.20.0.7/", work, false],
    ["localhost, even a site", "http://localhost/", { ...work, sites: ["localhost"] }, false],
  ])("after DNS: %s", async (_name, url, reach, want) => expect(await agentRequestResolved(url, reach, resolve)).toBe(want));

  it.each([
    ["8.8.8.8", true],
    ["::ffff:8.8.8.8", true],
    ["::ffff:7f00:1", false],
    ["0:0:0:0:0:ffff:7f00:1", false],
    ["::1", false],
    ["fe80::1%en0", false],
    ["fc00::1", false],
    ["ff02::1", false],
    ["100.64.0.1", false],
    ["256.1.1.1", false],
    ["1::2::3", false],
    ["shop.example", false],
  ])("the address %s", (address, want) => expect(agentAddressAllowed(address, open)).toBe(want));

  it("holds a session's requests without a view to the strictest reach", () => {
    expect(strictestReach(undefined, local)).toEqual({ allowLocal: false, deny: open.deny });
    expect(strictestReach({ allowLocal: true, deny: ["a.example"] }, { allowLocal: true, deny: ["b.example", "a.example"] })).toEqual({ allowLocal: false, deny: ["a.example", "b.example"] });
    const sites = { allowLocal: false, deny: [], sites: ["*.corp.example", "wiki.example"] };
    expect(strictestReach(undefined, sites)).toEqual(sites);
    expect(strictestReach(sites, { allowLocal: false, deny: [], sites: ["wiki.example"] })).toEqual({ allowLocal: false, deny: [], sites: ["wiki.example"] });
    expect(strictestReach(sites, open)).toEqual({ allowLocal: false, deny: open.deny });
  });

  it("matches domains as web.deny_domains does", () => {
    expect(matchDomain("blocked.example", "*.blocked.example")).toBe(true);
    expect(matchDomain("a.b.blocked.example", "*.blocked.example")).toBe(true);
    expect(matchDomain("notblocked.example", "*.blocked.example")).toBe(false);
    expect(matchDomain("Evil.Example.", "evil.example")).toBe(true);
  });

  it("takes DevTools commands, and refuses the app's own browser and other targets", () => {
    expect(devToolsCommand('{"id":3,"method":"Page.navigate","params":{"url":"https://a.example"}}')).toEqual({ id: 3, method: "Page.navigate", params: { url: "https://a.example" }, sessionId: undefined });
    expect(devToolsCommand('{"id":"3","method":"Page.navigate"}')).toBeUndefined();
    expect(devToolsCommand('{"id":3,"method":"page navigate"}')).toBeUndefined();
    expect(devToolsCommand('{"id":3,"method":"Page.navigate","params":[1]}')).toBeUndefined();
    expect(devToolsCommand("nope")).toBeUndefined();
    expect(devToolsAllowed("Page.navigate")).toBe(true);
    expect(devToolsAllowed("Runtime.evaluate")).toBe(true);
    expect(devToolsAllowed("Network.enable")).toBe(true);
    for (const m of [
      "Browser.close",
      "Target.createTarget",
      "Storage.clearDataForOrigin",
      "SystemInfo.getInfo",
      "Network.getAllCookies",
      "Network.getCookies",
      "Network.setCookies",
      "Network.deleteCookies",
      "Network.clearBrowserCookies",
      "DOMStorage.getDOMStorageItems",
      "IndexedDB.requestData",
      "CacheStorage.requestEntries",
    ])
      expect(devToolsAllowed(m), m).toBe(false);
  });

  it("reads a list of strings", () => {
    expect(stringList(["a", 1, "", null, "b"])).toEqual(["a", "b"]);
    expect(stringList("a")).toEqual([]);
  });
});

describe("starting the host again", () => {
  it.each([
    [0, 0],
    [1, hostRestart.baseMs],
    [2, 2 * hostRestart.baseMs],
    [3, 4 * hostRestart.baseMs],
    [hostRestart.maxQuick, Math.min(hostRestart.baseMs * 2 ** (hostRestart.maxQuick - 1), hostRestart.maxMs)],
    [hostRestart.maxQuick + 1, undefined],
  ])("after %i quick exits waits %s ms", (n, want) => expect(restartDelay(n)).toBe(want));
});

// The page's permissions (spec_063_voice VOX-50): the microphone only, for
// the page itself, never the camera.
describe("pagePermission", () => {
  const origin = "https://127.0.0.1:4321";
  it.each([
    { permission: "notifications", from: origin, media: [], want: true },
    { permission: "clipboard-sanitized-write", from: "https://elsewhere.example", media: [], want: true },
    { permission: "geolocation", from: origin, media: [], want: false },
    { permission: "media", from: `${origin}/?w=1`, media: ["audio"], want: true },
    { permission: "media", from: origin, media: ["audio", "video"], want: false },
    { permission: "media", from: origin, media: ["video"], want: false },
    { permission: "media", from: origin, media: [], want: false },
    { permission: "media", from: "https://127.0.0.1:9999", media: ["audio"], want: false },
  ])("$permission from $from with $media: $want", ({ permission, from, media, want }) => {
    expect(pagePermission(permission, from, origin, media)).toBe(want);
  });
  it("refuses the microphone before the page is known", () => {
    expect(pagePermission("media", "https://127.0.0.1:4321", "", ["audio"])).toBe(false);
  });
});

describe("withTimeout", () => {
  it("clears the timeout timer when work resolves early", async () => {
    vi.useFakeTimers();
    try {
      let settle!: (v: string) => void;
      const work = new Promise<string>((r) => {
        settle = r;
      });
      const pending = withTimeout(work, 60_000, "timed out");
      expect(vi.getTimerCount()).toBe(1);
      settle("ok");
      await expect(pending).resolves.toBe("ok");
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("clears the timeout timer when work rejects early", async () => {
    vi.useFakeTimers();
    try {
      let fail!: (e: Error) => void;
      const work = new Promise<string>((_, reject) => {
        fail = reject;
      });
      const pending = withTimeout(work, 60_000, "timed out");
      expect(vi.getTimerCount()).toBe(1);
      fail(new Error("boom"));
      await expect(pending).rejects.toThrow("boom");
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("rejects with message when timeout elapses", async () => {
    vi.useFakeTimers();
    try {
      const never = new Promise<string>(() => {});
      const pending = withTimeout(never, 60_000, "printing took longer than a minute");
      const assertion = expect(pending).rejects.toThrow("printing took longer than a minute");
      await vi.advanceTimersByTimeAsync(60_000);
      await assertion;
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });
});

// A dropped file that's really inside the workspace (the copy just made,
// by another spelling) is never trashed (security review files#2).
describe("within", () => {
  it.each([
    ["/Users/r/Projects/app/notes.md", "/Users/r/Projects/app", true, true],
    ["/Users/r/Projects/app", "/Users/r/Projects/app", true, true],
    ["/users/r/projects/APP/notes.md", "/Users/r/Projects/app", true, true],
    ["/users/r/projects/APP/notes.md", "/Users/r/Projects/app", false, false],
    ["/Users/r/Projects/app-old/notes.md", "/Users/r/Projects/app", true, false],
    ["/Users/r/Downloads/notes.md", "/Users/r/Projects/app", true, false],
  ])("%s in %s (fold case %s): %s", (p, root, fold, want) => {
    expect(within(p, root, path.posix, fold)).toBe(want);
  });
});

describe("withinAnyRoot", () => {
  it("matches primary and external POSIX roots without sibling prefix false positives", () => {
    const roots = ["/Users/r/Projects/app", "/ext/ro"];
    expect(withinAnyRoot("/Users/r/Projects/app/a.md", roots, path.posix, false)).toBe(true);
    expect(withinAnyRoot("/ext/ro/sub/b.md", roots, path.posix, false)).toBe(true);
    expect(withinAnyRoot("/ext/ro", roots, path.posix, false)).toBe(true);
    expect(withinAnyRoot("/ext/ro-other/b.md", roots, path.posix, false)).toBe(false);
    expect(withinAnyRoot("/outside/b.md", roots, path.posix, false)).toBe(false);
  });

  it("matches Windows roots case-insensitively", () => {
    const roots = ["C:\\ws\\app", "D:\\Ext\\RO"];
    expect(withinAnyRoot("d:\\ext\\ro\\docs\\note.md", roots, path.win32, true)).toBe(true);
    expect(withinAnyRoot("D:\\Ext\\RO-other\\note.md", roots, path.win32, true)).toBe(false);
    expect(withinAnyRoot("C:\\other\\note.md", roots, path.win32, true)).toBe(false);
  });
});

describe("resolveDialogDir", () => {
  const statMock = async (p: string): Promise<"dir" | "file" | "none"> => {
    if (p === "/home/me" || p === "/home/me/sub" || p === "/opt/repo") return "dir";
    if (p === "/home/me/file.txt") return "file";
    return "none";
  };

  it("returns undefined for empty or missing paths", async () => {
    expect(await resolveDialogDir("   ", "/home/me", statMock, path.posix.dirname, path.posix.join)).toBeUndefined();
    expect(await resolveDialogDir("/no/such/path", "/home/me", statMock, path.posix.dirname, path.posix.join)).toBeUndefined();
  });

  it("expands tilde and resolves existing directories or parent of files", async () => {
    expect(await resolveDialogDir("~", "/home/me", statMock, path.posix.dirname, path.posix.join)).toBe("/home/me");
    expect(await resolveDialogDir("~/sub", "/home/me", statMock, path.posix.dirname, path.posix.join)).toBe("/home/me/sub");
    expect(await resolveDialogDir("/opt/repo", "/home/me", statMock, path.posix.dirname, path.posix.join)).toBe("/opt/repo");
    expect(await resolveDialogDir("~/file.txt", "/home/me", statMock, path.posix.dirname, path.posix.join)).toBe("/home/me");
  });
});
