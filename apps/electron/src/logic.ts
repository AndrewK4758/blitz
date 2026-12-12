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

// What the Electron main process decides that needs no Electron, kept
// apart to be tested plainly: the host's link, which links leave the
// window, the macOS menu, and the checks on what the page asks for
// (.agents/specs/007 DESK-06).

/** The calls the page makes to the window (the rest go to the host, /host/). */
export const windowMethods = [
  "ChooseWorkspace",
  // A file for a form's path field (a SQLite database).
  "ChooseFile",
  "Notify",
  "OpenURL",
  // A workspace's page on the loopback server, for a browser (EL-102).
  "ServePage",
  "PrintPDF",
  "SetAppearance",
  "SetMenu",
  "SetUnsaved",
  "PendingLinks",
  "ToggleFullscreen",
  "Quit",
  // The tasks window's: opens the app's own window (EL-110).
  "OpenApp",
  // The web preview (EL-100).
  "PreviewOpen",
  "PreviewBounds",
  "PreviewVisible",
  "PreviewNavigate",
  "PreviewClose",
  "PreviewCapture",
  "PreviewContent",
  "PreviewConsole",
  "PreviewPrintPDF",
  "PreviewPicture",
  // Built-in browser DOM element picker (Implements: DESK-11, DSK-125).
  "PreviewPickElement",
  "PreviewCancelPick",
  // The Files view's drags to and from the computer (EL-15).
  "DragOut",
  "TrashDropped",
  // A browser profile's sign-in window (EL-16).
  "SignInWindow",
  // The agent's browser in the app (EL-17).
  "AgentBrowserOpen",
  "AgentBrowserSend",
  "AgentBrowserClose",
  "AgentBrowserTakeOver",
] as const;
export type WindowMethod = (typeof windowMethods)[number];

/** What the tasks window may call (EL-110): it has no editor, menu or previews. */
export const taskWindowMethods: readonly WindowMethod[] = ["OpenURL", "SetAppearance", "OpenApp"];

/** The events the window sends the page. */
export const pageEvents = ["menu:about", "menu:settings", "deeplink:open", "notification:open", "preview:state", "tasks:open", "agentbrowser:message", "agentbrowser:closed"] as const;
export type PageEvent = (typeof pageEvents)[number];

/** A link to the page, and the fingerprint of the certificate its server has. */
export interface PageLink {
  url: string;
  fingerprint: string;
}

/**
 * The link to the page in a line blitz-tray --serve wrote: a one-time
 * link on the loopback address, over HTTPS, with its server's certificate
 * ({"url": "https://127.0.0.1:<port>/open?t=<hex>", "fingerprint": "AB:…"},
 * SHA-256 as colon-separated hex), or undefined for anything else.
 */
export function parseLink(line: string): PageLink | undefined {
  let url: unknown, fingerprint: unknown;
  try {
    ({ url, fingerprint } = JSON.parse(line) as { url?: unknown; fingerprint?: unknown });
  } catch {
    return undefined;
  }
  if (typeof url !== "string" || typeof fingerprint !== "string" || !/^([0-9A-F]{2}:){31}[0-9A-F]{2}$/.test(fingerprint)) return undefined;
  try {
    const u = new URL(url);
    if (u.protocol !== "https:" || u.hostname !== "127.0.0.1" || !u.port || u.pathname !== "/open" || !/^[0-9a-f]+$/.test(u.searchParams.get("t") ?? "")) return undefined;
  } catch {
    return undefined;
  }
  return { url, fingerprint };
}

/** A ping the host asks the app to send (spec_054_active_installs AI-14). */
export type RelayPing = { id: string; url: string; body: Record<string, string> };

/**
 * The host's "ping" line ({"ping": {"id", "url", "body"}}): its daily
 * ping, for the app to send through the system's network. undefined for
 * anything else; the address is HTTPS (or HTTP on the loopback, for
 * tests) and the body flat strings.
 */
export function parsePing(line: string): RelayPing | undefined {
  let ping: unknown;
  try {
    ({ ping } = JSON.parse(line) as { ping?: unknown });
  } catch {
    return undefined;
  }
  if (!ping || typeof ping !== "object") return undefined;
  const { id, url, body } = ping as { id?: unknown; url?: unknown; body?: unknown };
  if (typeof id !== "string" || !id || typeof url !== "string" || !body || typeof body !== "object" || Array.isArray(body)) return undefined;
  if (!Object.values(body).every((v) => typeof v === "string")) return undefined;
  try {
    const u = new URL(url);
    if (u.protocol !== "https:" && !(u.protocol === "http:" && (u.hostname === "127.0.0.1" || u.hostname === "localhost"))) return undefined;
  } catch {
    return undefined;
  }
  return { id, url, body: body as Record<string, string> };
}

/**
 * The ping's JSON with its proxy field: "Y" when the system sends it
 * through a proxy (Chromium's answer for its address, "PROXY host:port;
 * DIRECT" and the like), "N" when it goes direct. Which proxy is never
 * said.
 */
export function pingBody(body: Record<string, string>, proxyRule: string): string {
  const first = proxyRule.split(";")[0]?.trim().toUpperCase() ?? "";
  return JSON.stringify({ ...body, proxy: first === "" || first === "DIRECT" ? "N" : "Y" });
}

/**
 * Whether a certificate is the page server's: on the loopback address,
 * with the fingerprint blitz-tray --serve named (pinned). The window
 * trusts that one certificate, made by the server as it started, and
 * leaves every other to Chromium's own checks.
 */
export function isPageCertificate(hostname: string, fingerprint: string, pinned: string): boolean {
  return pinned !== "" && hostname === "127.0.0.1" && fingerprint === pinned;
}

/** How soon after renewing the page server's certificate another error may renew it again (ms). */
export const renewEvery = 60_000;

/**
 * Whether a failed request means the page server needs a new certificate:
 * a certificate error (net::ERR_CERT_…) on the page's own origin, and none
 * renewed in the last renewEvery, so a server that keeps failing isn't
 * started again and again.
 */
export function shouldRenew(error: string, url: string, origin: string, lastRenew: number, now: number): boolean {
  return origin !== "" && error.startsWith("net::ERR_CERT_") && originOf(url) === origin && now - lastRenew >= renewEvery;
}

/**
 * How the host (blitz-tray --serve) is started again when it stops on its
 * own (EL-02): a run shorter than quickMs counts as a quick exit.
 */
export const hostRestart = { quickMs: 10_000, baseMs: 1_000, maxMs: 30_000, maxQuick: 6 };

/**
 * How long to wait before starting the host again after quickExits quick
 * exits in a row: at once after a long run, then 1 s, 2 s, 4 s … (at most
 * maxMs), and undefined (give up, and say so) after more than maxQuick.
 */
export function restartDelay(quickExits: number): number | undefined {
  if (quickExits <= 0) return 0;
  if (quickExits > hostRestart.maxQuick) return undefined;
  return Math.min(hostRestart.baseMs * 2 ** (quickExits - 1), hostRestart.maxMs);
}

/** The origin of a URL ("" when it isn't one). */
export function originOf(url: string): string {
  try {
    return new URL(url).origin;
  } catch {
    return "";
  }
}

/**
 * Whether a link may open outside the window, in the system's browser or
 * mail program: web and mail links only, never file: or other schemes.
 */
export function isExternal(raw: string): boolean {
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return false;
  }
  switch (u.protocol) {
    case "http:":
    case "https:":
      return u.hostname !== "";
    case "mailto:":
      return u.pathname !== "";
  }
  return false;
}

/** The macOS app menu's words (the page sends them in its language). */
export interface MenuLabels {
  about: string;
  settings: string;
  hide: string;
  hide_others: string;
  show_all: string;
  quit: string;
}

export const englishMenu: MenuLabels = {
  about: "About Blitz",
  settings: "Settings…",
  hide: "Hide Blitz",
  hide_others: "Hide Others",
  show_all: "Show All",
  quit: "Quit Blitz",
};

/** The labels the page sent, English where one is missing or isn't text. */
export function menuLabels(v: unknown): MenuLabels {
  const o = (v && typeof v === "object" ? v : {}) as Record<string, unknown>;
  const out = { ...englishMenu };
  for (const k of Object.keys(englishMenu) as (keyof MenuLabels)[]) {
    const s = o[k];
    if (typeof s === "string" && s.trim() !== "") out[k] = s;
  }
  return out;
}

/** An item of the app menu: a page event, an Electron role, or a separator. */
export type MenuItem = { label: string; accelerator?: string; event?: PageEvent; role?: "hide" | "hideOthers" | "unhide" | "quit" } | "separator";

/** The macOS app menu (as the desktop app's appmenu.go); Edit and Window follow it. */
export function appMenu(l: MenuLabels): MenuItem[] {
  return [
    { label: l.about, event: "menu:about" },
    "separator",
    { label: l.settings, accelerator: "CmdOrCtrl+,", event: "menu:settings" },
    "separator",
    { label: l.hide, accelerator: "CmdOrCtrl+H", role: "hide" },
    { label: l.hide_others, accelerator: "CmdOrCtrl+Alt+H", role: "hideOthers" },
    { label: l.show_all, role: "unhide" },
    "separator",
    { label: l.quit, accelerator: "CmdOrCtrl+Q", role: "quit" },
  ];
}

/** What the page says about its editor's unsaved changes: message "" when there are none. */
export interface Unsaved {
  message: string;
  quit: string;
  cancel: string;
}

/** The unsaved changes the page sent (none, for anything that isn't). */
export function unsaved(v: unknown): Unsaved {
  const o = (v && typeof v === "object" ? v : {}) as Record<string, unknown>;
  const s = (k: string) => (typeof o[k] === "string" ? (o[k] as string) : "");
  const message = s("message");
  return message ? { message, quit: s("quit") || "Quit", cancel: s("cancel") || "Cancel" } : { message: "", quit: "", cancel: "" };
}

/** The themes the window takes (nativeTheme.themeSource). */
export function theme(v: unknown): "system" | "light" | "dark" {
  return v === "light" || v === "dark" ? v : "system";
}

/** 15 mm, in inches: the PDF's margins, as the desktop app prints them. */
const margin = 15 / 25.4;

/** printToPDF's options for A4 or Letter paper (A4 for anything else). */
export function printOptions(pageSize: unknown) {
  return {
    pageSize: pageSize === "Letter" ? ("Letter" as const) : ("A4" as const),
    margins: { top: margin, bottom: margin, left: margin, right: margin },
    printBackground: true,
  };
}

/** The longest prompt a blitz:// link may carry (as deeplink.go). */
export const maxLinkPrompt = 20000;

/** A blitz:// link's folder, and its prompt (open) or view (workers, a workflow's run, or the processes). */
export interface DeepLink {
  dir: string;
  prompt: string;
  view?: "workers" | "workflows" | "processes";
  /** For workflows: the workflow, and the run to show on its canvas. */
  workflow?: string;
  run?: string;
  /** For workers: the job to open (its details), else the list. */
  worker?: string;
  /** For processes: the process to open (its output), else the list. */
  process?: number;
}

/**
 * Reads blitz://open?dir=<folder>&prompt=<text> and, from the tray,
 * blitz://workers?dir=<folder>[&worker=<name>] (the folder's jobs, or
 * one job's details) and
 * blitz://workflow?dir=<folder>&workflow=<name>[&run=<id>] (a workflow's
 * canvas, on a run; EL-111) and
 * blitz://processes?dir=<folder>[&id=<n>] (the agents' processes, one's
 * output; spec_052_processes): the folder must be an absolute path (whether
 * it's a folder is the main process's to check), the prompt at most
 * maxLinkPrompt characters, the workflow named. Undefined otherwise.
 */
export function parseDeepLink(raw: string, home = ""): DeepLink | undefined {
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return undefined;
  }
  if (u.protocol !== "blitz:") return undefined;
  const action = (u.host || u.pathname.replace(/^\/+/, "")).replace(/\/$/, "");
  if (action !== "open" && action !== "workers" && action !== "workflow" && action !== "processes") return undefined;
  let dir = u.searchParams.get("dir") ?? "";
  if (home && (dir === "~" || dir.startsWith("~/"))) dir = home + dir.slice(1);
  const absolute = dir.startsWith("/") || /^[A-Za-z]:[\\/]/.test(dir);
  if (!absolute) return undefined;
  if (action === "workers") {
    const worker = [...(u.searchParams.get("worker") ?? "")].slice(0, 200).join("");
    return worker ? { dir, prompt: "", view: "workers", worker } : { dir, prompt: "", view: "workers" };
  }
  if (action === "processes") {
    const id = Number(u.searchParams.get("id") ?? "");
    return Number.isInteger(id) && id > 0 ? { dir, prompt: "", view: "processes", process: id } : { dir, prompt: "", view: "processes" };
  }
  if (action === "workflow") {
    const cut = (s: string | null) => [...(s ?? "")].slice(0, 200).join("");
    const workflow = cut(u.searchParams.get("workflow"));
    if (!workflow) return undefined;
    return { dir, prompt: "", view: "workflows", workflow, run: cut(u.searchParams.get("run")) };
  }
  const prompt = u.searchParams.get("prompt") ?? "";
  if ([...prompt].length > maxLinkPrompt) return undefined;
  return { dir, prompt };
}

/**
 * What blitz://tasks asks (EL-110), from the tray when a workflow's human
 * task waits: to notify first (notify=1, with the notification's title
 * and body in the user's language) or open the tasks window at once.
 * Undefined for any other link.
 */
export interface TasksLink {
  notify: boolean;
  title: string;
  body: string;
}

export function parseTasksLink(raw: string): TasksLink | undefined {
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return undefined;
  }
  const action = (u.host || u.pathname.replace(/^\/+/, "")).replace(/\/$/, "");
  if (u.protocol !== "blitz:" || action !== "tasks") return undefined;
  const cut = (s: string | null) => [...(s ?? "")].slice(0, 200).join("");
  return { notify: u.searchParams.get("notify") === "1", title: cut(u.searchParams.get("title")) || "Blitz", body: cut(u.searchParams.get("body")) };
}

/**
 * What blitz://run says (spec_043_workflows WF-19), from the tray when a
 * workflow run fails with the app's window closed: the notification's
 * title and body (in the user's language), and the run to open when it's
 * clicked (its workspace, an absolute folder; its workflow; its ID).
 * Undefined for any other link, or one without a folder.
 */
export interface RunLink {
  title: string;
  body: string;
  open: DeepLink;
}

export function parseRunLink(raw: string): RunLink | undefined {
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return undefined;
  }
  const action = (u.host || u.pathname.replace(/^\/+/, "")).replace(/\/$/, "");
  if (u.protocol !== "blitz:" || action !== "run") return undefined;
  const dir = u.searchParams.get("dir") ?? "";
  if (!(dir.startsWith("/") || /^[A-Za-z]:[\\/]/.test(dir))) return undefined;
  const cut = (s: string | null) => [...(s ?? "")].slice(0, 200).join("");
  return {
    title: cut(u.searchParams.get("title")) || "Blitz",
    body: cut(u.searchParams.get("body")),
    open: { dir, prompt: "", view: "workflows", workflow: cut(u.searchParams.get("workflow")), run: cut(u.searchParams.get("run")) },
  };
}

/** The page's one-time link, opening on the tasks window (the page server keeps tasks). */
export const tasksURL = (link: string) => link + (link.includes("?") ? "&" : "?") + "tasks";

/** Whether raw is blitz://show: the window, brought forward (the sign-in page's Open Blitz). */
export function isShowLink(raw: string): boolean {
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return false;
  }
  return u.protocol === "blitz:" && (u.host || u.pathname.replace(/^\/+/, "")).replace(/\/$/, "") === "show";
}

/** The blitz:// links among a command line's arguments. */
export const linkArgs = (argv: readonly string[]) => argv.filter((a) => a.startsWith("blitz:"));

/** Whether the page may call method on the window. */
export const isWindowMethod = (method: unknown): method is WindowMethod => typeof method === "string" && (windowMethods as readonly string[]).includes(method);

/** The i-th argument, as text ("" when it isn't). */
export const text = (args: readonly unknown[], i: number) => (typeof args[i] === "string" ? (args[i] as string) : "");

/**
 * The address a web preview opens (EL-101): http and https only, never
 * file: or other schemes. One without a scheme gets http:// for this
 * machine (localhost:3000) and https:// elsewhere; undefined for anything
 * that isn't a web address.
 */
export function previewURL(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  let s = raw.trim();
  if (!s) return undefined;
  // A scheme (http:, file:, javascript:), not a host and its port (localhost:3000).
  if (!/^[a-z][a-z0-9+.-]*:(?!\d)/i.test(s)) {
    const host = s.startsWith("[") ? s.slice(0, s.indexOf("]") + 1) : (s.split(/[/:?#]/)[0] ?? "");
    s = (isLocalHost(host) ? "http://" : "https://") + s;
  }
  let u: URL;
  try {
    u = new URL(s);
  } catch {
    return undefined;
  }
  if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.hostname) return undefined;
  return u.href;
}

/** Where a typed search goes (EL-101a): Google, with the words as its query. */
export const searchURL = (words: string) => `https://www.google.com/search?q=${encodeURIComponent(words)}`;

/**
 * What the address bar opens (EL-101a): a web address as previewURL takes
 * it, else a Google search for the words. Words are anything with a space,
 * or a bare word that isn't a host (no dot, no port, not this machine's,
 * not an IPv6 address).
 * Other schemes (file:, javascript:) are still refused, not searched.
 */
export function addressURL(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const s = raw.trim();
  if (!s) return undefined;
  if (/\s/.test(s)) return searchURL(s);
  if (/^[a-z][a-z0-9+.-]*:(?!\d)/i.test(s)) return previewURL(s);
  const host = s.split(/[/?#]/)[0] ?? "";
  if (!s.startsWith("[") && !host.includes(".") && !/:\d+$/.test(host) && !isLocalHost(host)) return searchURL(s);
  return previewURL(s) ?? searchURL(s);
}

/** Whether a host name is this machine's (localhost, 127.0.0.1, [::1]). */
export function isLocalHost(host: string): boolean {
  const h = host.toLowerCase();
  return h === "localhost" || h.endsWith(".localhost") || h === "127.0.0.1" || h === "[::1]" || h === "::1";
}

/** A preview's ID from the page: letters, digits, - and _, up to 64. */
export const previewId = (v: unknown): string | undefined => (typeof v === "string" && /^[\w-]{1,64}$/.test(v) ? v : undefined);

/** Where a preview goes in the window, in the page's pixels. */
export interface Bounds {
  x: number;
  y: number;
  width: number;
  height: number;
}

/** The bounds the page sent, whole and not negative; undefined when they aren't bounds. */
export function bounds(v: unknown): Bounds | undefined {
  if (typeof v !== "object" || v === null) return undefined;
  const o = v as Record<string, unknown>;
  const out: Record<string, number> = {};
  for (const k of ["x", "y", "width", "height"]) {
    const n = o[k];
    if (typeof n !== "number" || !Number.isFinite(n)) return undefined;
    out[k] = Math.min(Math.max(0, Math.round(n)), 100_000);
  }
  return out as unknown as Bounds;
}

/** What the preview's toolbar asks of it (an address opens with PreviewOpen). */
export type PreviewStep = "back" | "forward" | "reload" | "stop";

/** A step the page asked for; undefined for one it can't ask for. */
export const previewStep = (v: unknown): PreviewStep | undefined => (v === "back" || v === "forward" || v === "reload" || v === "stop" ? v : undefined);

/** The console errors a preview keeps, the latest. */
export const maxConsoleLines = 200;

/**
 * A preview's console message as kept for Add to chat (EL-104): errors
 * only, with where they came from; undefined for the rest.
 */
export function consoleLine(level: string, message: string, source: string, line: number): string | undefined {
  if (level !== "error") return undefined;
  const at = source ? ` (${source}${line ? `:${line}` : ""})` : "";
  return message.slice(0, 4000) + at;
}

/** Adds a line to the kept ones, dropping the oldest past maxConsoleLines. */
export function keepLine(lines: string[], line: string): void {
  lines.push(line);
  if (lines.length > maxConsoleLines) lines.splice(0, lines.length - maxConsoleLines);
}

/** The largest page or selection Add to chat takes, as HTML (the service's limit too). */
export const maxContentHTML = 2 << 20;

/**
 * What Add to chat reads from a preview (EL-104), run in a world of its own
 * so the page's scripts can't change what it sees: the address, the title,
 * the page's HTML and the selection's, each cut to maxContentHTML.
 */
export const contentScript = `(() => {
  const max = ${maxContentHTML};
  const cut = (s) => (s.length > max ? s.slice(0, max) : s);
  const sel = window.getSelection();
  let selection = "";
  if (sel && sel.rangeCount && !sel.isCollapsed) {
    const box = document.createElement("div");
    for (let i = 0; i < sel.rangeCount; i++) box.appendChild(sel.getRangeAt(i).cloneContents());
    selection = box.innerHTML;
  }
  const root = document.documentElement;
  return { url: location.href, title: document.title, html: cut(root ? root.outerHTML : ""), selection: cut(selection) };
})()`;

/** What PreviewContent answers: the page's address, title, HTML and selection. */
export interface PreviewContent {
  url: string;
  title: string;
  html: string;
  selection: string;
}

/** The content script's answer, as strings; empty where it gave none. */
export function previewContent(v: unknown): PreviewContent {
  const o = (typeof v === "object" && v !== null ? v : {}) as Record<string, unknown>;
  const str = (k: string) => (typeof o[k] === "string" ? (o[k] as string).slice(0, maxContentHTML) : "");
  return { url: str("url"), title: str("title"), html: str("html"), selection: str("selection") };
}

/**
 * Whether the window draws without the graphics card (EL-07): BLITZ_GPU=off,
 * or the gpu preference off in desktop.json (Settings › Appearance › Use
 * the graphics card, on Linux), read before Electron starts.
 */
export function gpuOff(env: Record<string, string | undefined>, prefs: string | undefined): boolean {
  if (env.BLITZ_GPU === "off") return true;
  try {
    return (JSON.parse(prefs ?? "{}") as { gpu?: unknown }).gpu === "off";
  } catch {
    return false;
  }
}

/**
 * Run in the printed page once it has loaded, in a world of its own (the
 * page's scripts are off, and so are timers, so the main process does the
 * waiting): makes every font the page declares load (layout may not have
 * asked for them yet) and every picture decode. Printing straight away
 * printed pictures as blank space while a font was still loading (KaTeX's,
 * inlined with font-display: block).
 */
export const printLoadScript = `(() => {
  for (const f of Array.from(document.fonts)) f.load().catch(() => {});
  for (const i of Array.from(document.images)) i.decode().catch(() => {});
  return true;
})()`;

/** Whether the printed page's fonts and pictures are ready to draw (laying it out, so they're drawn next). */
export const printCheckScript = `(() => {
  const ready = document.fonts.status === "loaded" && Array.from(document.images).every((i) => i.complete);
  if (ready && document.body) document.body.getBoundingClientRect();
  return ready;
})()`;

/** How long printing waits for fonts and pictures at most, and how often it looks. */
export const printWait = { deadlineMs: 10_000, everyMs: 50, settleMs: 150 };

/**
 * Waits until check says the page is ready, or the deadline: check is
 * asked every printWait.everyMs (a failed check counts as ready: printing
 * goes ahead), then the page has printWait.settleMs to paint.
 */
export async function waitForPrint(check: () => Promise<unknown>, sleep = (ms: number) => new Promise((r) => setTimeout(r, ms)), now = Date.now): Promise<void> {
  const deadline = now() + printWait.deadlineMs;
  while (now() < deadline) {
    const ready = await check().catch(() => true);
    if (ready === true) break;
    await sleep(printWait.everyMs);
  }
  await sleep(printWait.settleMs);
}

/**
 * Races work against an ms timeout, rejecting with message if it expires,
 * and always clears the timer when work settles.
 */
export function withTimeout<T>(work: Promise<T>, ms: number, message: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error(message)), ms);
  });
  return Promise.race([work, timeout]).finally(() => {
    if (timer !== undefined) clearTimeout(timer);
  });
}

/** The largest picture Save to workspace downloads (EL-106). */
export const maxPictureBytes = 10 << 20;

/** A picture's file extension by its type ("" for what isn't a picture Save to workspace keeps). */
export function pictureExtension(contentType: string): string {
  const type = contentType.split(";")[0].trim().toLowerCase();
  return { "image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp", "image/svg+xml": "svg", "image/avif": "avif", "image/x-icon": "ico", "image/vnd.microsoft.icon": "ico", "image/bmp": "bmp" }[type] ?? "";
}

/** The absolute paths in a, a list from the page; anything else is left out. */
export function absolutePaths(a: unknown, isAbsolute: (p: string) => boolean): string[] {
  if (!Array.isArray(a)) return [];
  return a.filter((p): p is string => typeof p === "string" && p !== "" && !p.includes("\0") && isAbsolute(p));
}

/**
 * The paths of files dropped on the page, as its preload read them from
 * the drop (webUtils.getPathForFile): the only ones TrashDropped moves to
 * the trash, so the page can't name others (EL-15). The newest max are
 * kept.
 */
export class DroppedPaths {
  private paths: string[] = [];
  constructor(private readonly max = 1000) {}

  /** Remembers paths. */
  add(paths: readonly string[]) {
    for (const p of paths) {
      this.paths = this.paths.filter((x) => x !== p);
      this.paths.push(p);
    }
    if (this.paths.length > this.max) this.paths = this.paths.slice(-this.max);
  }

  /** Those of paths that were dropped, forgotten as they're taken. */
  take(paths: readonly string[]): string[] {
    const taken = paths.filter((p, i) => this.paths.includes(p) && paths.indexOf(p) === i);
    this.paths = this.paths.filter((p) => !taken.includes(p));
    return taken;
  }
}

/** A browser profile's name as the page names it (lowercase letters, digits, - and _), or undefined. */
export function profileName(v: unknown): string | undefined {
  return typeof v === "string" && /^[a-z0-9][a-z0-9_-]{0,31}$/.test(v) ? v : undefined;
}

/** The Electron partition of browser profile name (EL-16): its own cookies and storage, kept. */
export const profilePartition = (name: string) => `persist:profile-${name}`;

/**
 * What the agent's view may reach (EL-17): not denied, and private
 * addresses only when allowed, or for the browser profile's own sites
 * (sites: an intranet over VPN or split-horizon DNS, EL-17b).
 */
export interface AgentReach {
  allowLocal: boolean;
  deny: string[];
  sites?: string[];
}

/**
 * The strictest of two reaches: no private addresses, and both deny
 * lists. A session's requests without a view (a worker's) are held to
 * it (EL-17).
 */
export function strictestReach(had: AgentReach | undefined, reach: AgentReach): AgentReach {
  const deny = [...new Set([...(had?.deny ?? []), ...reach.deny])];
  // Only the sites every view had: a session is one profile's, so these are its sites.
  const sites = had ? (had.sites ?? []).filter((s) => (reach.sites ?? []).includes(s)) : (reach.sites ?? []);
  return sites.length ? { allowLocal: false, deny, sites } : { allowLocal: false, deny };
}

/** Whether host, a name, is one of the reach's profile sites (EL-17b). */
export function profileSite(host: string, reach: AgentReach): boolean {
  return !isAddress(host) && (reach.sites ?? []).some((p) => matchDomain(host, p));
}

/** The list of strings in v, a list from the page; anything else is left out. */
export function stringList(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && x !== "") : [];
}

/** Whether host matches pattern, a domain or a glob of one ("*.example.com" is example.com's subdomains and itself). */
export function matchDomain(host: string, pattern: string): boolean {
  const h = host.toLowerCase().replace(/\.$/, "");
  const p = pattern.toLowerCase().trim();
  if (p.startsWith("*.")) return h === p.slice(2) || h.endsWith(p.slice(1));
  return h === p;
}

/** The 16-bit groups of IPv6 address s (a zone and a trailing dotted IPv4 part allowed), or undefined. */
export function ipv6Groups(s: string): number[] | undefined {
  let a = s.toLowerCase().replace(/%.*$/, "");
  const tail = /^(.*:)(\d+\.\d+\.\d+\.\d+)$/.exec(a);
  if (tail) {
    const v4 = ipv4Bytes(tail[2]);
    if (!v4) return undefined;
    a = tail[1] + ((v4[0] << 8) | v4[1]).toString(16) + ":" + ((v4[2] << 8) | v4[3]).toString(16);
  }
  const halves = a.split("::");
  if (halves.length > 2) return undefined;
  const part = (h: string) => (h === "" ? [] : h.split(":"));
  const head = part(halves[0]);
  const rest = halves.length === 2 ? part(halves[1]) : [];
  const fill = 8 - head.length - rest.length;
  if (halves.length === 2 ? fill < 1 : fill !== 0) return undefined;
  const groups = [...head, ...Array<string>(halves.length === 2 ? fill : 0).fill("0"), ...rest];
  if (!groups.every((g) => /^[0-9a-f]{1,4}$/.test(g))) return undefined;
  return groups.map((g) => parseInt(g, 16));
}

/** The four bytes of dotted IPv4 address s, or undefined. */
export function ipv4Bytes(s: string): number[] | undefined {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s);
  const b = m?.slice(1).map(Number);
  return b && b.every((x) => x <= 255) ? b : undefined;
}

/**
 * The IPv4 address an IPv6 one carries, as the network delivers it:
 * IPv4-mapped (::ffff:a.b.c.d), IPv4-compatible (::a.b.c.d), NAT64
 * (64:ff9b::/96 and the local-use 64:ff9b:1::/48) and 6to4 (2002::/16).
 */
function embeddedIPv4(g: number[]): number[] | undefined {
  const v4 = (hi: number, lo: number) => [hi >> 8, hi & 255, lo >> 8, lo & 255];
  const zero = (from: number, to: number) => g.slice(from, to).every((x) => x === 0);
  if (zero(0, 5) && g[5] === 0xffff) return v4(g[6], g[7]);
  if (zero(0, 6) && (g[6] !== 0 || g[7] > 1)) return v4(g[6], g[7]);
  if (g[0] === 0x64 && g[1] === 0xff9b && (zero(2, 6) || g[2] === 1)) return v4(g[6], g[7]);
  if (g[0] === 0x2002) return v4(g[1], g[2]);
  return undefined;
}

/**
 * Whether the agent's view may reach address (an IP address, as typed or
 * as a name resolved to), as the headless browser's proxy decides for
 * what it dials (WEB-32): link-local (cloud metadata), multicast and
 * unspecified addresses never, loopback and private ones only with
 * allowLocal. Private ones (not loopback) are also allowed when site: the
 * name resolved is one of the profile's own sites (EL-17b). An IPv6
 * address carrying an IPv4 one (mapped, NAT64, 6to4) is judged by that;
 * what isn't an address isn't allowed.
 */
export function agentAddressAllowed(address: string, reach: AgentReach, site = false): boolean {
  let v4 = ipv4Bytes(address);
  const g = v4 ? undefined : ipv6Groups(address.replace(/^\[|\]$/g, ""));
  if (g) v4 = embeddedIPv4(g);
  if (v4) {
    const [a, b] = v4;
    if (a === 169 && b === 254) return false; // link-local: never
    if (a === 0 || a >= 224) return false; // unspecified, multicast, reserved
    const loopback = a === 127;
    const private_ = a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 100 && b >= 64 && b <= 127);
    return (!loopback && !private_) || reach.allowLocal || (private_ && site);
  }
  if (!g) return false;
  if ((g[0] & 0xffc0) === 0xfe80 || (g[0] & 0xff00) === 0xff00) return false; // link-local, multicast
  if (g.every((x) => x === 0)) return false; // unspecified
  const loopback = g.slice(0, 7).every((x) => x === 0) && g[7] === 1;
  const private_ = (g[0] & 0xfe00) === 0xfc00 || (g[0] & 0xffc0) === 0xfec0;
  return (!loopback && !private_) || reach.allowLocal || (private_ && site);
}

/** Whether host (a URL's hostname, brackets and all) is an IP address rather than a name. */
export function isAddress(host: string): boolean {
  return ipv4Bytes(host) !== undefined || ipv6Groups(host.replace(/^\[|\]$/g, "")) !== undefined;
}

/**
 * Whether the agent's view may request url (EL-17), as far as its text
 * tells: web and data addresses only, never a denied domain, an address
 * by agentAddressAllowed, and local names (localhost, .local, .internal)
 * only with allowLocal (.local and .internal ones also when a profile
 * site, EL-17b). A name's addresses are checked once resolved
 * (agentRequestResolved).
 */
export function agentRequestAllowed(raw: string, reach: AgentReach): boolean {
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return false;
  }
  if (u.protocol === "data:" || u.protocol === "blob:" || u.href === "about:blank") return true;
  if (u.protocol !== "http:" && u.protocol !== "https:" && u.protocol !== "ws:" && u.protocol !== "wss:") return false;
  const host = u.hostname.replace(/^\[|\]$/g, "").toLowerCase();
  if (reach.deny.some((d) => matchDomain(host, d))) return false;
  if (isAddress(host)) return agentAddressAllowed(host, reach);
  if (host === "localhost" || host.endsWith(".localhost")) return reach.allowLocal;
  const localName = host.endsWith(".local") || host.endsWith(".internal");
  return !localName || reach.allowLocal || profileSite(host, reach);
}

/**
 * Whether the agent's view may request url (EL-17), as the headless
 * browser's proxy decides for its pages (WEB-32): agentRequestAllowed,
 * then, for a name, every address it resolves to (resolve, the view's
 * session's resolver, so what's checked is what Chromium dials from its
 * cache) by agentAddressAllowed, private ones allowed for the profile's
 * own sites (EL-17b). A name that doesn't resolve is refused.
 */
export async function agentRequestResolved(raw: string, reach: AgentReach, resolve: (host: string) => Promise<string[]>): Promise<boolean> {
  if (!agentRequestAllowed(raw, reach)) return false;
  const u = new URL(raw);
  if (u.protocol !== "http:" && u.protocol !== "https:" && u.protocol !== "ws:" && u.protocol !== "wss:") return true;
  const host = u.hostname.replace(/^\[|\]$/g, "");
  if (isAddress(host)) return true;
  try {
    const addresses = await resolve(host);
    const site = profileSite(host, reach);
    return addresses.length > 0 && addresses.every((a) => agentAddressAllowed(a, reach, site));
  } catch {
    return false;
  }
}

/** A DevTools command the engine sent for the agent's view, or undefined. */
export interface DevToolsCommand {
  id: number;
  method: string;
  params?: Record<string, unknown>;
  sessionId?: string;
}

export function devToolsCommand(raw: unknown): DevToolsCommand | undefined {
  if (typeof raw !== "string") return undefined;
  let v: unknown;
  try {
    v = JSON.parse(raw);
  } catch {
    return undefined;
  }
  const c = v as Partial<DevToolsCommand> | null;
  if (!c || typeof c.id !== "number" || typeof c.method !== "string" || !/^[A-Z][A-Za-z]*\.[a-z][A-Za-z]*$/.test(c.method)) return undefined;
  if (c.params !== undefined && (typeof c.params !== "object" || c.params === null || Array.isArray(c.params))) return undefined;
  return { id: c.id, method: c.method, params: c.params, sessionId: typeof c.sessionId === "string" ? c.sessionId : undefined };
}

/**
 * Whether the agent may send method to its view: never the app's own
 * browser, other targets, or storage beyond the page's (EL-17): not
 * Storage, DOMStorage, IndexedDB or CacheStorage, nor the cookie methods
 * that reach every site's cookies in the view's profile.
 */
export function devToolsAllowed(method: string): boolean {
  if (/^(Browser|Target|SystemInfo|Storage|DOMStorage|IndexedDB|CacheStorage|Tethering|ServiceWorker)\./.test(method)) return false;
  return !/^Network\.(getAllCookies|getCookies|setCookie|setCookies|deleteCookies|clearBrowserCookies)$/.test(method);
}

/**
 * Whether the window's page may have a permission (main.ts's handler):
 * notifications, writing to the clipboard (copy), full screen, and the
 * microphone, audio only, for the page itself (spec_063_voice VOX-50: the
 * page asks only with voice on, and never for the camera).
 */
export function pagePermission(permission: string, requesting: string, origin: string, mediaTypes: readonly string[] = []): boolean {
  if (["notifications", "clipboard-sanitized-write", "fullscreen"].includes(permission)) return true;
  if (permission !== "media") return false;
  return !!origin && originOf(requesting) === origin && mediaTypes.length > 0 && mediaTypes.every((t) => t === "audio");
}

/**
 * Whether p is root or inside it, both real paths, compared as the disk
 * compares them (case-insensitively on macOS and Windows): a dropped file
 * inside the workspace is never moved to the Trash (security review
 * files#2).
 */
export function within(p: string, root: string, paths: { relative(from: string, to: string): string; isAbsolute(p: string): boolean }, foldCase = process.platform !== "linux"): boolean {
  const norm = (s: string) => (foldCase ? s.toLowerCase() : s);
  const rel = paths.relative(norm(root), norm(p));
  return rel === "" || (!rel.startsWith("..") && !paths.isAbsolute(rel));
}

/** Whether p is inside any root in roots (real paths checked disk-comparably). */
export function withinAnyRoot(p: string, roots: readonly string[], paths: { relative(from: string, to: string): string; isAbsolute(p: string): boolean }, foldCase = process.platform !== "linux"): boolean {
  return roots.some((r) => within(p, r, paths, foldCase));
}

/**
 * Resolves an optional folder-dialog starting path: expands a leading ~ to
 * home, keeps existing directories, maps existing files to their parent folder,
 * and falls back to undefined when empty or missing.
 */
export async function resolveDialogDir(
  raw: string,
  home: string,
  statKind: (p: string) => Promise<"dir" | "file" | "none">,
  dirname: (p: string) => string,
  join: (...parts: string[]) => string,
): Promise<string | undefined> {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  let candidate = trimmed;
  if (candidate === "~") candidate = home;
  else if (candidate.startsWith("~/") || candidate.startsWith("~\\")) candidate = join(home, candidate.slice(2));
  if (!candidate) return undefined;
  const kind = await statKind(candidate);
  if (kind === "dir") return candidate;
  if (kind === "file") return dirname(candidate);
  return undefined;
}

