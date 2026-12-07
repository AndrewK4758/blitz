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

import { Window } from "happy-dom";
import { act } from "react";
import type { Root } from "react-dom/client";
import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from "vitest";

// The workspace's files, as FileService lists them: folders by path.
const fs = vi.hoisted(() => {
  const FOLDER = 2; // FileKind.FOLDER, checked below
  const FILE = 1;
  const tree = new Map<string, { name: string; kind: number; hidden?: boolean; agentRule?: string; readOnly?: boolean; git?: string }[]>();
  const externalRoots: { path: string; readOnly: boolean }[] = [];
  const renames: { from: string; to: string }[] = [];
  const copies: { from: string; to: string }[] = [];
  const deletes: string[] = [];
  const created: string[] = [];
  const writes: { path: string; text: string }[] = [];
  let listCalls = 0;
  let repo = false;
  const entry = (folder: string, e: { name: string; kind: number; hidden?: boolean; agentRule?: string; readOnly?: boolean; git?: string }) => ({
    git: "",
    hidden: false,
    agentRule: "",
    readOnly: false,
    staged: "",
    ...e,
    path: folder ? `${folder}/${e.name}` : e.name,
  });
  return {
    FOLDER,
    FILE,
    tree,
    externalRoots,
    renames,
    copies,
    deletes,
    created,
    writes,
    get listCalls() {
      return listCalls;
    },
    set repo(v: boolean) {
      repo = v;
    },
    reset() {
      tree.clear();
      externalRoots.length = 0;
      renames.length = 0;
      copies.length = 0;
      deletes.length = 0;
      created.length = 0;
      writes.length = 0;
      listCalls = 0;
      repo = false;
      tree.set("", [
        { name: "a", kind: FOLDER },
        { name: "x.md", kind: FILE },
      ]);
      tree.set("a", [{ name: "b", kind: FOLDER }]);
      tree.set("a/b", []);
    },
    files: {
      listDir: async ({ path, showHidden }: { path: string; showHidden?: boolean }) => {
        listCalls++;
        const entries = (tree.get(path) ?? []).map((e) => entry(path, e)).filter((e) => showHidden || !e.hidden);
        return {
          entries,
          truncated: false,
          repo: path === "" ? repo : false,
          externalRoots: path === "" ? externalRoots.map((r) => ({ ...r })) : [],
        };
      },
      createFolder: async ({ path }: { path: string }) => {
        created.push(path);
        const parent = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";
        tree.set(parent, [...(tree.get(parent) ?? []), { name: path.slice(path.lastIndexOf("/") + 1), kind: FOLDER }]);
        tree.set(path, []);
        return {};
      },
      writeFile: async ({ path, text }: { path: string; text: string }) => {
        writes.push({ path, text });
        const parent = path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "";
        tree.set(parent, [...(tree.get(parent) ?? []), { name: path.slice(path.lastIndexOf("/") + 1), kind: FILE }]);
        return { version: "v1" };
      },
      renameFile: async ({ from, to }: { from: string; to: string }) => {
        renames.push({ from, to });
        const name = (p: string) => p.slice(p.lastIndexOf("/") + 1);
        const parent = (p: string) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "");
        const moved = tree.get(parent(from))!.find((e) => e.name === name(from))!;
        tree.set(parent(from), tree.get(parent(from))!.filter((e) => e !== moved));
        tree.set(parent(to), [...(tree.get(parent(to)) ?? []), { ...moved, name: name(to) }]);
        return {};
      },
      copyFile: async ({ from, to }: { from: string; to: string }) => {
        copies.push({ from, to });
        const name = (p: string) => p.slice(p.lastIndexOf("/") + 1);
        const parent = (p: string) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "");
        const src = tree.get(parent(from))?.find((e) => e.name === name(from));
        if (src) tree.set(parent(to), [...(tree.get(parent(to)) ?? []), { ...src, name: name(to) }]);
        return {};
      },
      deleteFile: async ({ path }: { path: string }) => {
        deletes.push(path);
        const name = (p: string) => p.slice(p.lastIndexOf("/") + 1);
        const parent = (p: string) => (p.includes("/") ? p.slice(0, p.lastIndexOf("/")) : "");
        tree.set(parent(path), (tree.get(parent(path)) ?? []).filter((e) => e.name !== name(path)));
        return { restoreId: "" };
      },
    },
  };
});

vi.mock("../api", () => ({ files: fs.files }));
vi.mock("./watch", () => ({ watchFolders: () => () => {} }));
vi.mock("./language", async (orig) => ({ ...(await orig<typeof import("./language")>()), languageSession: () => ({ worstProblems: () => new Map(), subscribeAll: () => () => {} }) }));
vi.mock("../state", async (orig) => {
  const { defaultPrefs } = await import("../prefs");
  const app = { prefs: { ...defaultPrefs, advanced: true, files_compact: "on" }, update: () => {} };
  return { ...(await orig<typeof import("../state")>()), useApp: () => app, useAdvanced: () => true };
});

const win = new Window({ url: "http://localhost/" });
win.document.write("<!doctype html><html><head></head><body></body></html>");
let FilesShelf: typeof import("./FilesShelf").FilesShelf;
let SnackbarProvider: typeof import("@blitz/webui").SnackbarProvider;
let configChanged: typeof import("../events").configChanged;
let createRoot: typeof import("react-dom/client").createRoot;
let t: typeof import("../i18n").t;
beforeAll(async () => {
  const w = win as unknown as Record<string, unknown>;
  for (const name of ["window", "document", "navigator", "Node", "Element", "HTMLElement", "HTMLButtonElement", "HTMLInputElement", "Text", "DocumentFragment", "MutationObserver", "ResizeObserver", "Event", "MouseEvent", "KeyboardEvent", "DragEvent", "DataTransfer", "CustomEvent", "FocusEvent", "CSS", "getComputedStyle"]) {
    const v = w[name];
    vi.stubGlobal(name, typeof v === "function" && /^[a-z]/.test(name) ? (v as (...a: unknown[]) => unknown).bind(win) : v);
  }
  vi.stubGlobal("requestAnimationFrame", (f: () => void) => setTimeout(f, 0));
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  ({ FilesShelf } = await import("./FilesShelf"));
  ({ SnackbarProvider } = await import("@blitz/webui"));
  ({ configChanged } = await import("../events"));
  ({ t } = await import("../i18n"));
  const { FileKind } = await import("../gen/blitz/v1/file_pb");
  expect([FileKind.FILE, FileKind.FOLDER]).toEqual([fs.FILE, fs.FOLDER]);
  ({ createRoot } = await import("react-dom/client"));
}, 60_000);
afterAll(() => {
  vi.unstubAllGlobals();
  void win.happyDOM.close();
});

let root: Root | undefined;
let host: HTMLDivElement | undefined;
afterEach(() => {
  act(() => root?.unmount());
  host?.remove();
  root = host = undefined;
});

// Lets the shelf's listings land.
const settle = () => act(() => new Promise<void>((r) => setTimeout(r, 20)));

async function mount(readOnly = "") {
  fs.reset();
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  const noop = () => {};
  act(() => root!.render(<FilesShelf dir="/w" width={260} onResize={noop} showHidden={false} onToggleHidden={noop} active={null} refresh={0} reveal={null} onOpen={noop} onMoved={noop} onChanged={noop} onClose={noop} readOnly={readOnly} />));
  await settle();
}

// A Viewer's clone (EN-60) says its files only read, and offers no new
// file or folder (security review files#6).
describe("FilesShelf, read-only", () => {
  it("shows why, without the new-file buttons", async () => {
    await mount("you're a Viewer of Plans");
    expect(host!.querySelector(".files-read-only")?.textContent).toContain("you're a Viewer of Plans");
    expect(host!.querySelector(`[aria-label="${t("desktop.files.new_file")}"]`)).toBeNull();
  });
  it("shows nothing of it when files can change", async () => {
    await mount();
    expect(host!.querySelector(".files-read-only")).toBeNull();
    expect(host!.querySelector(`[aria-label="${t("desktop.files.new_file")}"]`)).not.toBeNull();
  });
});

const row = (path: string) => host!.querySelector<HTMLElement>(`[data-path="${CSS.escape(path)}"]`);

// A drag of a row onto target, as the browser sends it.
async function drag(from: HTMLElement, to: HTMLElement) {
  const data = new DataTransfer();
  const send = (type: string, target: HTMLElement) => {
    const ev = new DragEvent(type, { bubbles: true, cancelable: true });
    Object.defineProperty(ev, "dataTransfer", { value: data }); // happy-dom doesn't take it from the init
    return target.dispatchEvent(ev);
  };
  act(() => void send("dragstart", from));
  act(() => void send("dragover", to));
  act(() => void send("drop", to));
  await settle();
}

// A folder holding only a folder shows on one row ("a / b", FIL-47); each
// of its folders is still a folder to select and drop into (#110).
describe("FilesShelf's compacted folders", () => {
  it("takes a drop into the chain's first folder by its name", async () => {
    await mount();
    act(() => row("a")!.click());
    await settle();
    // The chain's row is b's, a is one of its names.
    expect(row("a")).toBeNull();
    const part = host!.querySelector<HTMLElement>('[data-folder="a"]');
    expect(part?.textContent).toBe("a");
    expect(row("a/b")?.textContent).toContain("a/b");

    await drag(row("x.md")!, part!);
    expect(fs.renames).toEqual([{ from: "x.md", to: "a/x.md" }]);
    // a holds a file now: its own row again, open, with b and x.md in it.
    expect(row("a")?.getAttribute("aria-expanded")).toBe("true");
    expect(row("a/x.md")).not.toBeNull();
  });

  it("still drops on the chain's last folder by the rest of the row", async () => {
    await mount();
    act(() => row("a")!.click());
    await settle();
    await drag(row("x.md")!, row("a/b")!);
    expect(fs.renames).toEqual([{ from: "x.md", to: "a/b/x.md" }]);
  });

  it("selects the chain's first folder by its name", async () => {
    await mount();
    act(() => row("a")!.click());
    await settle();
    const part = host!.querySelector<HTMLElement>('[data-folder="a"]')!;
    act(() => part.click());
    expect(part.classList.contains("selected")).toBe(true);
    expect(row("a/b")?.classList.contains("selected")).toBe(false);
    expect(row("a/b")?.getAttribute("aria-expanded")).toBe("true"); // a click on a name doesn't close the chain
  });

  // The new name's field shows under the chain's row: a has no row of its own.
  it("makes a new folder in the chain's first folder", async () => {
    await mount();
    act(() => row("a")!.click());
    await settle();
    act(() => host!.querySelector<HTMLElement>('[data-folder="a"]')!.click());
    const newFolder = [...host!.querySelectorAll<HTMLButtonElement>("button[aria-label]")].find((b) => b.getAttribute("aria-label") === t("desktop.files.new_folder"))!;
    act(() => newFolder.click());
    await settle();
    const input = host!.querySelector<HTMLInputElement>(".tree-input");
    expect(input, "the name's field").not.toBeNull();
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "c");
      input!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => void input!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await settle();
    expect(fs.created).toEqual(["a/c"]);
    expect(row("a")?.getAttribute("aria-expanded"), "a holds two folders now: its own row, open").toBe("true");
    expect(row("a/c")).not.toBeNull();
  });

  // A closed folder holding only a folder: New Folder opens it, and it joins
  // the chain's row (still closed at b); the field shows under that row.
  it("shows the field for a new folder in a closed folder that holds only one", async () => {
    await mount();
    expect(row("a")?.getAttribute("aria-expanded")).toBe("false");
    act(() => void row("a")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    await settle();
    const item = [...document.querySelectorAll<HTMLElement>(".context-menu [role=menuitem], .context-menu button")].find((b) => b.textContent?.includes(t("desktop.files.new_folder")));
    act(() => item!.click());
    await settle();
    expect(row("a/b"), "a and b on one row").not.toBeNull();
    const input = host!.querySelector<HTMLInputElement>(".tree-input");
    expect(input, "the name's field").not.toBeNull();
    expect(document.activeElement).toBe(input);
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "c");
      input!.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => void input!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await settle();
    expect(fs.created).toEqual(["a/c"]);
    expect(row("a/c")).not.toBeNull();
  });

  // The same from the name's right-click menu.
  it.each([
    ["new_folder", ".tree-input"],
    ["new_file", ".tree-input"],
  ])("opens %s's field from the chain's first folder's menu", async (key, field) => {
    await mount();
    act(() => row("a")!.click());
    await settle();
    const part = host!.querySelector<HTMLElement>('[data-folder="a"]')!;
    act(() => void part.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    await settle();
    const item = [...document.querySelectorAll<HTMLElement>(".context-menu [role=menuitem], .context-menu button")].find((b) => b.textContent?.includes(t(`desktop.files.${key}`)));
    expect(item, "the menu's item").toBeDefined();
    act(() => item!.click());
    await settle();
    const input = host!.querySelector<HTMLInputElement>(field);
    expect(input, "the name's field").not.toBeNull();
    expect(document.activeElement).toBe(input);
  });
});

describe("FilesShelf external directories", () => {
  async function mountExternal(showHidden = false) {
    fs.reset();
    fs.repo = true;
    fs.externalRoots.push(
      { path: "/ext/ro", readOnly: true },
      { path: "/ext/rw", readOnly: false },
      { path: "/w/vendor-ro", readOnly: true },
    );
    fs.tree.set("/ext/ro", [
      { name: "notes.md", kind: fs.FILE, readOnly: true },
      { name: "index.html", kind: fs.FILE, readOnly: true },
      { name: ".env", kind: fs.FILE, hidden: true, agentRule: "blocked", readOnly: true },
    ]);
    fs.tree.set("/ext/rw", [{ name: "rw.md", kind: fs.FILE, readOnly: false }]);

    host = document.body.appendChild(document.createElement("div"));
    root = createRoot(host);
    const noop = () => {};
    act(() =>
      root!.render(
        <SnackbarProvider>
          <FilesShelf
            dir="/w"
            width={260}
            onResize={noop}
            showHidden={showHidden}
            onToggleHidden={noop}
            active={null}
            refresh={0}
            reveal={null}
            onOpen={noop}
            onMoved={noop}
            onChanged={noop}
            onClose={noop}
          />
        </SnackbarProvider>,
      ),
    );
    await settle();
  }

  const menuLabels = () => [...document.querySelectorAll<HTMLElement>(".context-menu [role=menuitem], .context-menu button")].map((b) => b.textContent ?? "");

  it("renders external RO/RW roots under section header while excluding nested workspace subdirs", async () => {
    await mountExternal();
    expect(host!.querySelector(".tree-section-head")?.textContent).toBe(t("desktop.files.external_section"));
    const roHeader = row("/ext/ro");
    const rwHeader = row("/ext/rw");
    expect(roHeader).not.toBeNull();
    expect(rwHeader).not.toBeNull();
    expect(roHeader!.getAttribute("draggable")).toBe("false");
    expect(rwHeader!.getAttribute("draggable")).toBe("false");
    expect(roHeader!.textContent).toContain(t("desktop.files.external_read_only"));
    expect(host!.querySelector('[data-external-root="/w/vendor-ro"]')).toBeNull();
  });

  it("enforces read-only gating on menus and keyboard shortcuts for external RO entries", async () => {
    await mountExternal(true);
    act(() => row("/ext/ro")!.click());
    await settle();

    const noteRow = row("/ext/ro/notes.md")!;
    const envRow = row("/ext/ro/.env")!;
    expect(noteRow).not.toBeNull();
    expect(noteRow.getAttribute("draggable")).toBe("false");
    expect(envRow).not.toBeNull();
    expect(envRow.getAttribute("draggable")).toBe("false");

    // Context menu on RO root header and RO files hides all mutating/primary-only actions.
    act(() => void row("/ext/ro")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    await settle();
    let labels = menuLabels();
    expect(labels).not.toContain(t("desktop.files.new_file"));
    expect(labels).not.toContain(t("desktop.files.new_folder"));
    expect(labels).not.toContain(t("desktop.files.rename"));
    expect(labels).not.toContain(t("desktop.files.delete"));
    expect(labels).not.toContain(t("desktop.files.picture_here"));
    expect(labels.some((l) => l.includes(t("desktop.files.find_in_folder")))).toBe(true);
    expect(labels.some((l) => l.includes(t("desktop.files.copy_path")))).toBe(true);

    act(() => void noteRow.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    await settle();
    labels = menuLabels();
    expect(labels).toContain(t("desktop.files.open"));
    expect(labels.some((l) => l.startsWith(t("desktop.files.copy")))).toBe(true);
    expect(labels.some((l) => l.includes(t("desktop.files.add_file_to_context")))).toBe(true);
    expect(labels).not.toContain(t("desktop.files.rename"));
    expect(labels).not.toContain(t("desktop.files.delete"));
    expect(labels.some((l) => l.startsWith(t("desktop.files.cut")))).toBe(false);
    expect(labels.some((l) => l.startsWith(t("desktop.files.duplicate")))).toBe(false);
    expect(labels).not.toContain(t("desktop.files.open_in_browser"));

    // Blocked .env inside RO omits add_file_to_context while staying read-only.
    act(() => void envRow.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })));
    await settle();
    expect(menuLabels().some((l) => l.includes(t("desktop.files.add_file_to_context")))).toBe(false);

    // Keyboard shortcuts F2 / Delete / Ctrl+X / Ctrl+D do not mutate RO files or headers.
    const treeEl = host!.querySelector<HTMLElement>('[role="tree"]')!;
    act(() => noteRow.click());
    await settle();
    for (const ev of [
      new KeyboardEvent("keydown", { key: "F2", bubbles: true }),
      new KeyboardEvent("keydown", { key: "Delete", bubbles: true }),
      new KeyboardEvent("keydown", { key: "x", ctrlKey: true, bubbles: true }),
      new KeyboardEvent("keydown", { key: "d", ctrlKey: true, bubbles: true }),
    ]) {
      act(() => void treeEl.dispatchEvent(ev));
    }
    await settle();
    expect(host!.querySelector(".tree-input")).toBeNull();
    expect(fs.deletes).toEqual([]);
    expect(noteRow.classList.contains("cut")).toBe(false);
  });

  it("refuses cross-root cut+paste cleanly while allowing cross-root copy+paste and RW writes", async () => {
    await mountExternal();
    const treeEl = host!.querySelector<HTMLElement>('[role="tree"]')!;

    // Cut primary x.md and try pasting into /ext/rw -> refused with snackbar notice.
    act(() => row("x.md")!.click());
    await settle();
    act(() => void treeEl.dispatchEvent(new KeyboardEvent("keydown", { key: "x", ctrlKey: true, bubbles: true })));
    act(() => row("/ext/rw")!.click());
    await settle();
    act(() => void treeEl.dispatchEvent(new KeyboardEvent("keydown", { key: "v", ctrlKey: true, bubbles: true })));
    await settle();
    expect(fs.renames).toEqual([]);
    expect(document.body.querySelector(".snackbar")?.textContent).toContain(t("desktop.files.cross_root_move_unsupported"));

    // Copy primary x.md and paste into /ext/rw -> copies cleanly.
    act(() => row("x.md")!.click());
    await settle();
    act(() => void treeEl.dispatchEvent(new KeyboardEvent("keydown", { key: "c", ctrlKey: true, bubbles: true })));
    act(() => row("/ext/rw")!.click());
    await settle();
    act(() => void treeEl.dispatchEvent(new KeyboardEvent("keydown", { key: "v", ctrlKey: true, bubbles: true })));
    await settle();
    expect(fs.copies).toEqual([{ from: "x.md", to: "/ext/rw/x.md" }]);
  });

  it("reloads and reflects added or removed external roots on configChanged", async () => {
    await mountExternal();
    expect(row("/ext/ro")).not.toBeNull();
    fs.externalRoots.splice(0, fs.externalRoots.length, { path: "/ext/rw", readOnly: false });
    act(() => configChanged({ dir: "/w" }));
    await settle();
    expect(row("/ext/ro")).toBeNull();
    expect(row("/ext/rw")).not.toBeNull();
  });

  it("renders nested external roots without duplicate rows and locks ancestor folders with RO descendants", async () => {
    await mountExternal();
    fs.externalRoots.push({ path: "/ext/ro/sub-rw", readOnly: false });
    fs.tree.set("/ext/ro", [{ name: "sub-rw", kind: fs.FOLDER, readOnly: false }]);
    fs.tree.set("/ext/ro/sub-rw", [{ name: "inside.ts", kind: fs.FILE, readOnly: false }]);
    fs.tree.set("parent", [
      { name: "vendor-ro", kind: fs.FOLDER, readOnly: true },
      { name: "note.txt", kind: fs.FILE, readOnly: false },
    ]);
    fs.tree.set("", [
      { name: "parent", kind: fs.FOLDER },
      { name: "x.md", kind: fs.FILE },
    ]);
    act(() => configChanged({ dir: "/w" }));
    await settle();

    // Expanding /ext/ro renders /ext/ro/sub-rw exactly once (no duplicate depth-0 section).
    act(() => row("/ext/ro")!.click());
    await settle();
    expect(host!.querySelectorAll('[data-path="/ext/ro/sub-rw"]')).toHaveLength(1);

    // Expanding parent loads vendor-ro (readOnly=true); deleting/renaming/cutting parent is blocked, while New file works.
    act(() => row("parent")!.click());
    await settle();
    const treeEl = host!.querySelector<HTMLElement>('[role="tree"]')!;
    act(() => void treeEl.dispatchEvent(new KeyboardEvent("keydown", { key: "Delete", bubbles: true })));
    act(() => void treeEl.dispatchEvent(new KeyboardEvent("keydown", { key: "F2", bubbles: true })));
    await settle();
    expect(fs.deletes).toEqual([]);
    expect(host!.querySelector(".tree-input")).toBeNull();

    act(() => row("parent")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 10, clientY: 10 })));
    await settle();
    const labels = menuLabels();
    expect(labels.some((s) => s.includes(t("desktop.files.new_file")))).toBe(true);
    expect(labels.some((s) => s.includes(t("desktop.files.delete")))).toBe(false);
    expect(labels.some((s) => s.includes(t("desktop.files.rename")))).toBe(false);
  });
});
