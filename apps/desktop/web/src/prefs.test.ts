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

import { describe, expect, it } from "vitest";
import { PrefsKeeper, normalizePrefs, maxMarkdownCSS, baseName, closeWorkspace, defaultPrefs, displayName, editWorkspace, forgetWorkspace, moveWorkspace, openWorkspace, type Prefs } from "./prefs";
import { paletteOf, resolveTheme } from "./theme";
import { workspaceColor } from "./palette";

const dirs = (p: Prefs) => p.workspaces.map((w) => `${w.dir}${w.open ? "" : "(closed)"}`).join(" ");

describe("workspaces", () => {
  it("opens, closes and reopens, keeping what the user set", () => {
    let p = openWorkspace(defaultPrefs, "/a");
    p = openWorkspace(p, "/b");
    p = openWorkspace(p, "/c");
    expect(dirs(p)).toBe("/a /b /c");
    expect(p.active).toBe("/c");
    p = editWorkspace(p, "/b", { name: "  Shop  ", color: "teal" });
    p = { ...p, active: "/b" };
    p = closeWorkspace(p, "/b");
    expect(dirs(p)).toBe("/a /c /b(closed)");
    expect(p.active).toBe("/c"); // the tab after it
    p = closeWorkspace(p, "/c");
    expect(p.active).toBe("/a"); // none after: the one before
    expect(dirs(p)).toBe("/a /c(closed) /b(closed)");
    p = openWorkspace(p, "/b");
    expect(dirs(p)).toBe("/a /b /c(closed)");
    expect(p.workspaces[1]).toMatchObject({ name: "Shop", color: "teal", open: true });
    p = closeWorkspace(closeWorkspace(p, "/a"), "/b");
    expect(p.active).toBeUndefined();
  });

  it("opening an open workspace just shows it", () => {
    const p = openWorkspace(openWorkspace(openWorkspace(defaultPrefs, "/a"), "/b"), "/a");
    expect(dirs(p)).toBe("/a /b");
    expect(p.active).toBe("/a");
  });

  it("forgets only closed workspaces, and reorders open ones", () => {
    let p = openWorkspace(openWorkspace(openWorkspace(defaultPrefs, "/a"), "/b"), "/c");
    p = closeWorkspace(p, "/c");
    expect(dirs(forgetWorkspace(p, "/c"))).toBe("/a /b");
    expect(dirs(forgetWorkspace(p, "/a"))).toBe(dirs(p));
    expect(dirs(moveWorkspace(p, "/b", 0))).toBe("/b /a /c(closed)");
    expect(dirs(moveWorkspace(p, "/a", 9))).toBe("/b /a /c(closed)");
  });

  it("names a workspace after its directory unless named", () => {
    expect(baseName("/Users/me/code/shop/")).toBe("shop");
    expect(baseName("C:\\code\\shop")).toBe("shop");
    expect(displayName({ dir: "/x/shop", name: " " })).toBe("shop");
    expect(displayName({ dir: "/x/shop", name: "Storefront" })).toBe("Storefront");
  });
});

describe("theme", () => {
  it("follows the system unless chosen", () => {
    expect(resolveTheme("system", true)).toBe("dark");
    expect(resolveTheme("system", false)).toBe("light");
    expect(resolveTheme("light", true)).toBe("light");
    expect(resolveTheme("dark", false)).toBe("dark");
  });
  it("uses the colour theme chosen for light, or for dark (Blitz's own by default)", () => {
    expect(paletteOf("light", "one-light", "blitz")).toBe("one-light");
    expect(paletteOf("dark", "one-light", "blitz")).toBe("blitz");
    expect(paletteOf("dark", "blitz", "one-dark-pro")).toBe("one-dark-pro");
    expect([defaultPrefs.light_theme, defaultPrefs.dark_theme]).toEqual(["blitz", "blitz"]);
    expect(normalizePrefs({ light_theme: "one-light", dark_theme: "one-dark-pro" })).toMatchObject({ light_theme: "one-light", dark_theme: "one-dark-pro" });
    // A dark theme for light, or one this build doesn't have: Blitz's.
    expect(normalizePrefs({ light_theme: "one-dark-pro", dark_theme: "solarized" })).toMatchObject({ light_theme: "blitz", dark_theme: "blitz" });
  });
  it("gives each workspace colour a shade per theme", () => {
    expect(workspaceColor("teal", "light")).not.toBe(workspaceColor("teal", "dark"));
    expect(workspaceColor("nonsense", "light")).toBe(workspaceColor("blue", "light"));
  });
});

describe("normalizePrefs", () => {
  it("makes whatever was loaded usable", () => {
    // What Go sends with no workspaces yet, and a damaged or older shape.
    expect(normalizePrefs({ theme: "dark", workspaces: null }).workspaces).toEqual([]);
    expect(normalizePrefs(null)).toEqual({ ...defaultPrefs, active: undefined });
    expect(normalizePrefs({ notifications: "sometimes" }).notifications).toBe("on");
    expect(normalizePrefs({}).composer).toBe("pinned"); // pinned by default
    expect(normalizePrefs({ composer: "floating" }).composer).toBe("pinned");
    expect(normalizePrefs({ composer: "panel" }).composer).toBe("panel");
    const p = normalizePrefs({
      theme: "sepia",
      density: 3,
      workspaces: [{ dir: "/a", open: true, name: 7 }, { dir: "" }, "nonsense", { dir: "/b", color: "teal" }],
      active: "/b",
    });
    expect(p.theme).toBe("system");
    expect(p.density).toBe("comfortable");
    expect(p.workspaces).toEqual([
      { dir: "/a", open: true, name: undefined, description: undefined, color: undefined },
      { dir: "/b", open: false, name: undefined, description: undefined, color: "teal" },
    ]);
    expect(p.active).toBe("/a"); // /b is closed
  });
  it("keeps when a workspace's workers were seen, when it's a time", () => {
    const ws = (seen: unknown) => normalizePrefs({ workspaces: [{ dir: "/a", open: true, workers_seen: seen }] }).workspaces[0].workers_seen;
    expect(ws(1700000000000)).toBe(1700000000000);
    expect(ws("yesterday")).toBeUndefined();
    expect(ws(-1)).toBeUndefined();
  });
  it("keeps the files settings when they're right", () => {
    expect(normalizePrefs({ files: true, show_hidden: true, chat_width: 612.4 })).toMatchObject({ files: true, show_hidden: true, chat_width: 612 });
    expect(normalizePrefs({ files: "yes", show_hidden: 1, chat_width: -5 })).toMatchObject({ files: false, show_hidden: false, chat_width: 0 });
    expect(normalizePrefs({ files_width: 300.6 })).toMatchObject({ files_width: 301 });
    expect(normalizePrefs({ files_width: 20000 })).toMatchObject({ files_width: 0 });
    expect(normalizePrefs({})).toMatchObject({ updates: "auto" });
    expect(normalizePrefs({ updates: "off" })).toMatchObject({ updates: "off" });
    expect(normalizePrefs({ updates: "sometimes" })).toMatchObject({ updates: "auto" });
    expect(normalizePrefs({}).width).toBe("full");
    expect(normalizePrefs({}).advanced).toBe(false); // simple until asked
    expect(normalizePrefs({ advanced: true }).advanced).toBe(true);
    expect(normalizePrefs({ advanced: "yes" }).advanced).toBe(false);
    expect(normalizePrefs({ chat_sidebar_pinned: true }).chat_sidebar_pinned).toBe(true);
    expect(normalizePrefs({}).chat_sidebar_pinned).toBe(false);
    expect(normalizePrefs({ width: "readable" }).width).toBe("readable");
    expect(normalizePrefs({})).toMatchObject({ doc_width: "full", editor_zoom: 100 });
    expect(normalizePrefs({ doc_width: "readable", editor_zoom: 124.6 })).toMatchObject({ doc_width: "readable", editor_zoom: 125 });
    expect(normalizePrefs({ doc_width: "wide", editor_zoom: 300 })).toMatchObject({ doc_width: "full", editor_zoom: 100 });
    expect(normalizePrefs({}).gpu).toBe("on");
    expect(normalizePrefs({ gpu: "off" }).gpu).toBe("off");
    expect(normalizePrefs({ gpu: "maybe" }).gpu).toBe("on");
    expect(normalizePrefs({ width: "huge" }).width).toBe("full");
  });
});

describe("markdown css", () => {
  it.each<[string, unknown, string]>([
    ["missing", undefined, ""],
    ["not a string", 42, ""],
    ["kept", ".markdown { --doc-accent: teal; }", ".markdown { --doc-accent: teal; }"],
    ["capped", "a".repeat(maxMarkdownCSS + 5), "a".repeat(maxMarkdownCSS)],
  ])("%s", (_name, v, want) => {
    const p = normalizePrefs({ markdown_css_light: v, markdown_css_dark: v });
    expect(p.markdown_css_light).toBe(want);
    expect(p.markdown_css_dark).toBe(want);
  });
});

describe("keeping the preferences", () => {
  const keeper = () => {
    const saved: Prefs[] = [];
    const shown: Prefs[] = [];
    const errors: unknown[] = [];
    const k = new PrefsKeeper({ show: (p) => shown.push(p), save: async (p) => saved.push(p), error: (e) => errors.push(e) });
    return { k, saved, shown, errors };
  };
  const mine: Prefs = { ...defaultPrefs, theme: "dark", workspaces: [{ dir: "/w/shop", name: "Shop", open: true }] };

  it.each([
    {
      name: "a change before the load waits, and is made to what loads",
      run: (k: PrefsKeeper) => {
        k.update((p) => openWorkspace(p, "/w/notes"));
        k.loaded(mine);
      },
      want: { theme: "dark", dirs: ["/w/shop", "/w/notes"], saves: 1, errors: 0 },
    },
    {
      name: "loading alone saves nothing",
      run: (k: PrefsKeeper) => k.loaded(mine),
      want: { theme: "dark", dirs: ["/w/shop"], saves: 0, errors: 0 },
    },
    {
      name: "a change after the load is saved",
      run: (k: PrefsKeeper) => {
        k.loaded(mine);
        k.update((p) => ({ ...p, theme: "light" }));
      },
      want: { theme: "light", dirs: ["/w/shop"], saves: 1, errors: 0 },
    },
    {
      name: "unread: changes show but are never saved over the file",
      run: (k: PrefsKeeper) => {
        k.update((p) => openWorkspace(p, "/w/notes"));
        k.unread("disk error");
        k.update((p) => ({ ...p, theme: "light" }));
        k.loaded(mine); // too late: ignored
      },
      want: { theme: "light", dirs: ["/w/notes"], saves: 0, errors: 1 },
    },
  ])("$name", async ({ run, want }) => {
    const { k, saved, shown, errors } = keeper();
    run(k);
    await k.saved();
    expect(k.prefs.theme).toBe(want.theme);
    expect(k.prefs.workspaces.map((w) => w.dir)).toEqual(want.dirs);
    expect(shown.at(-1)).toBe(k.prefs);
    expect(saved).toHaveLength(want.saves);
    if (want.saves) expect(saved.at(-1)).toEqual(k.prefs);
    expect(errors).toHaveLength(want.errors);
  });

  it("saves one after another, ending with the latest", async () => {
    const order: string[] = [];
    let release!: () => void;
    const first = new Promise<void>((r) => (release = r));
    const k = new PrefsKeeper({
      show: () => {},
      save: async (p) => {
        if (order.length === 0) {
          order.push(`start ${p.theme}`);
          await first;
        }
        order.push(`saved ${p.theme}`);
      },
      error: () => {},
    });
    k.loaded(defaultPrefs);
    k.update((p) => ({ ...p, theme: "dark" }));
    k.update((p) => ({ ...p, theme: "light" }));
    release();
    await k.saved();
    expect(order).toEqual(["start dark", "saved dark", "saved light"]);
  });
});
