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

// Markdown as React elements (react-markdown), never raw HTML: HTML in the
// text shows as text. Web links open in the system browser after a click,
// never in the window; relative links open the workspace file or folder
// they name (FIL-56), and #anchors scroll to a heading. Pictures in the
// document (data: images) and, in a document, the workspace's are shown
// (files/pictures.ts); a web picture is never fetched (DSK-24): it shows
// as a link. A lone HTML <img> is such a picture too. In a document, the
// formatting HTML files/safeHtml.ts reads (<br />, <sub>, <kbd>, a
// centred <div>, <details>) is drawn as elements made from what it kept
// (spec_037_visual_editor VE-05a); other HTML, and a reply's, shows as
// nothing. ```mermaid blocks are drawn as diagrams (mermaid.tsx), and math
// ($…$ in a document, $$…$$ and ```math anywhere) by KaTeX (files/math.ts).
import { createContext, memo, useContext, useEffect, useState, type MouseEvent, type ReactNode } from "react";
import ReactMarkdown, { defaultUrlTransform, type Components, type Options, type UrlTransform } from "react-markdown";
import remarkGfm from "remark-gfm";
import remarkMath from "remark-math";
import { mdiImageOutline, mdiOpenInNew } from "@mdi/js";
import { files } from "./api";
import { CodeBlock } from "./CodeBlock";
import { canPreview, openURL } from "./desktop";
import { message } from "./errors";
import { openFile, openFileAt, openWeb, revealInTree } from "./events";
import { FileKind } from "./gen/blitz/v1/file_pb";
import { useFileLinks, useFileRef } from "./files/links";
import { resolveLink, slugger, type LinkTarget } from "./files/mdlinks";
import { githubMath } from "./files/math";
import { normalizeSlash, rootOf, type ExternalRootInfo } from "./files/roots";
import { parentOf } from "./files/tree";
import { isLocalLink } from "./files/webTabs";
import { htmlPicture, isDataImage, pictureURL } from "./files/pictures";
import { closingIndex, safeHTML, type SafeNode } from "./files/safeHtml";
import { t, useLanguage } from "./i18n";
import { MermaidBlock } from "./mermaid";
import type { DocTarget } from "./docs/index";
import { Icon, useSnackbar } from "@blitz/webui";

/** The Markdown file being shown: its workspace and its path in it. */
interface MarkdownDoc {
  dir: string;
  path: string;
  externalRoots?: readonly ExternalRootInfo[];
}

const DocContext = createContext<MarkdownDoc | null>(null);

/** Says which file the Markdown inside is (a preview), so relative links start at its folder. */
export const MarkdownDocProvider = DocContext.Provider;

/**
 * How a page of the user docs (docs/DocsDrawer.tsx) resolves its links and
 * pictures: to its pages, the website, or the pictures the app carries,
 * never the workspace's.
 */
export interface DocsLinks {
  link(href: string): DocTarget;
  picture(src: string): string | undefined;
  open(path: string, anchor?: string): void;
}

const DocsContext = createContext<DocsLinks | null>(null);

/** Says the Markdown inside is a page of the user docs. */
export const DocsLinksProvider = DocsContext.Provider;

/** Scrolls the document el is in to the heading with id. */
export function scrollToHeading(el: Element | null, id: string): boolean {
  const h = el?.closest(".markdown")?.querySelector(`[data-anchor="${CSS.escape(id)}"]`);
  h?.scrollIntoView({ behavior: "smooth", block: "start" });
  return !!h;
}

// Opens a path in the workspace: a file in the editor (at a line, or at a
// heading of a Markdown file), a folder in the tree; one that isn't there
// says so.
async function openPath(dir: string, to: Extract<LinkTarget, { kind: "path" }>, externalRoots: readonly ExternalRootInfo[] = []) {
  if (to.folder) return revealInTree({ dir, path: to.path });
  const extRoot = rootOf(to.path, externalRoots);
  if (extRoot && normalizeSlash(to.path) === extRoot) return revealInTree({ dir, path: extRoot });
  const parent = parentOf(to.path, externalRoots);
  const { entries } = await files.listDir({ workspace: dir, path: parent, showHidden: true });
  const entry = entries.find((e) => e.path === to.path);
  if (!entry) throw new Error(t("desktop.markdown.missing", { path: to.path }));
  if (entry.kind === FileKind.FOLDER) return revealInTree({ dir, path: to.path });
  if (to.anchor) return openFileAt({ dir, path: to.path }, to.anchor);
  openFile({ dir, path: to.path, line: to.line });
}

/**
 * Follows a link in a document (FIL-56): a web or mail link in the system
 * browser (one to this machine's web server in a web tab, where the window
 * shows them: spec_038_electron EL-102), #heading to it in el's document,
 * a workspace path in the editor or the tree; fail says why not.
 */
export function followLink(href: string, doc: { dir: string; path: string; externalRoots?: readonly ExternalRootInfo[] }, el: Element, fail: (message: string) => void) {
  follow(resolveLink(href, doc.path, doc.externalRoots, doc.dir), href, doc, doc.dir, el, fail, doc.externalRoots);
}

function follow(to: LinkTarget, href: string, doc: { path: string } | null, dir: string | undefined, el: Element, fail: (message: string) => void, externalRoots?: readonly ExternalRootInfo[]) {
  const failed = (err: unknown) => fail(message(err));
  if (to.kind === "url") {
    if (dir && canPreview() && isLocalLink(to.href)) openWeb({ dir, url: to.href });
    else openURL(to.href).catch(failed);
  }
  else if (to.kind === "anchor") scrollToHeading(el, to.id);
  else if (to.kind === "outside") fail(t("desktop.markdown.outside", { href }));
  else if (doc && to.path === doc.path && !to.folder && !to.line) {
    if (to.anchor) scrollToHeading(el, to.anchor);
  } else if (dir !== undefined) openPath(dir, to, externalRoots).catch(failed);
}

// A link in a page of the user docs: another page, a heading, or the web.
function DocsLink({ docs, href, children }: { docs: DocsLinks; href: string; children?: ReactNode }) {
  const snack = useSnackbar();
  const to = docs.link(href);
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    e.preventDefault();
    if (to.kind === "page") docs.open(to.path, to.anchor);
    else if (to.kind === "anchor") scrollToHeading(e.currentTarget, to.id);
    else openURL(to.href).catch((err) => snack(message(err), { error: true }));
  };
  return (
    <a href={href} title={to.kind === "url" ? to.href : href} onClick={onClick}>
      {children}
      {to.kind === "url" && <Icon path={mdiOpenInNew} size="sm" className="link-icon" />}
    </a>
  );
}

function Link({ href, children }: { href?: string; children?: ReactNode }) {
  const snack = useSnackbar();
  const doc = useContext(DocContext);
  const docs = useContext(DocsContext);
  const links = useFileLinks();
  if (!href) return <>{children}</>;
  if (docs) return <DocsLink docs={docs} href={href}>{children}</DocsLink>;
  const externalRoots = doc?.externalRoots ?? links?.externalRoots ?? [];
  const dir = doc?.dir ?? links?.dir;
  let to = resolveLink(href, doc ? doc.path : null, externalRoots, dir ?? "");
  // In the chat, only paths to files the workspace has are links to them.
  if (to.kind === "path" && !doc && !(links?.known.has(to.path) || (to.folder && to.path))) to = { kind: "url", href };
  if (to.kind === "anchor" && !doc) to = { kind: "url", href };
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    e.preventDefault();
    follow(to, href, doc, dir, e.currentTarget, (m) => snack(m, { error: true }), externalRoots);
  };
  return (
    <a href={href} title={href} onClick={onClick}>
      {children}
      {to.kind === "url" && <Icon path={mdiOpenInNew} size="sm" className="link-icon" />}
    </a>
  );
}

// Inline code that names a file in the workspace opens it in the editor.
function InlineCode({ text }: { text: string }) {
  const ref = useFileRef(text);
  if (!ref) return <code className="inline-code">{text}</code>;
  return (
    <code
      className="inline-code file-link"
      role="link"
      tabIndex={0}
      title={t("desktop.files.open_path", { path: ref.path })}
      onClick={(e) => {
        // Inside a link, the file wins.
        e.preventDefault();
        e.stopPropagation();
        ref.open();
      }}
      onKeyDown={(e) => e.key === "Enter" && ref.open()}
    >
      {text}
    </code>
  );
}

// The text in a heading (react-markdown's hast node), for its id.
type Hast = { type: string; value?: string; children?: Hast[]; properties?: Record<string, unknown>; position?: { start: { line: number } } };
function textOf(n: Hast | undefined): string {
  if (!n) return "";
  if (n.type === "text") return n.value ?? "";
  return (n.children ?? []).map(textOf).join("");
}

// A picture: shown when it's in the document or the workspace, else a
// link to it. Export as PDF puts the picture in (files/printPage.ts), by
// the marks on its wrapper.
function Picture({ src, alt, width, height }: { src: string; alt: string; width?: string; height?: string }) {
  const doc = useContext(DocContext);
  const docs = useContext(DocsContext);
  const links = useFileLinks();
  const dir = doc?.dir ?? links?.dir ?? "";
  const externalRoots = doc?.externalRoots ?? links?.externalRoots;
  const [url, setUrl] = useState(() => (isDataImage(src) ? src.trim() : (docs?.picture(src) ?? "")));
  useEffect(() => {
    if (docs) return; // the docs' pictures are the app's own
    let live = true;
    void pictureURL(dir, doc ? doc.path : null, src, externalRoots).then((u) => live && setUrl(u));
    return () => {
      live = false;
    };
  }, [dir, doc, docs, src, externalRoots]);
  return (
    <span className="md-image" data-src={src} data-alt={alt}>
      {url ? (
        <img src={url} alt={alt} title={alt || undefined} width={width} height={height} loading="lazy" draggable={false} />
      ) : (
        <Link href={src}>
          <Icon path={mdiImageOutline} size="sm" /> {alt || "image"}
        </Link>
      )}
    </span>
  );
}

// data: images survive (react-markdown drops data: URLs); every other URL
// as react-markdown allows.
const urlTransform: UrlTransform = (url, key, node) => (key === "src" && node.tagName === "img" && isDataImage(url) ? url.trim() : defaultUrlTransform(url));

// A lone HTML <img> becomes a Markdown picture (its src, alt and size
// only); the rest of the HTML is skipped (skipHtml).
type MdNode = { type: string; value?: string; url?: string; alt?: string; title?: null; children?: MdNode[]; data?: { hName?: string; hProperties?: Record<string, string> } };
function htmlPictures() {
  const walk = (n: MdNode) => {
    n.children?.forEach((c, i, all) => {
      const pic = c.type === "html" && c.value ? htmlPicture(c.value) : null;
      if (pic) {
        const hProperties: Record<string, string> = {};
        if (pic.width) hProperties.width = pic.width;
        if (pic.height) hProperties.height = pic.height;
        all[i] = { type: "image", url: pic.src, alt: pic.alt, title: null, data: { hProperties } };
      } else walk(c);
    });
  };
  return (tree: MdNode) => walk(tree);
}

// A document's HTML that files/safeHtml.ts can draw becomes a blitz-html
// element holding its source (an element's tags and what's between them
// as one); the rest stays HTML, which skipHtml drops (VE-05a).
type Pos = { start: { offset?: number }; end: { offset?: number } };
type HtmlMdNode = MdNode & { position?: Pos };
function documentHTML() {
  const walk = (n: HtmlMdNode, text: string) => {
    const kids = n.children as HtmlMdNode[] | undefined;
    if (!kids) return;
    for (let i = 0; i < kids.length; i++) {
      const c = kids[i];
      if (c.type !== "html") {
        walk(c, text);
        continue;
      }
      const j = closingIndex(kids, i);
      const last = j > i ? kids[j] : c;
      const source = j > i ? text.slice(c.position?.start.offset ?? 0, last.position?.end.offset ?? 0) : (c.value ?? "");
      if (!safeHTML(source)) continue;
      kids.splice(i, j > i ? j - i + 1 : 1, { type: "blitzHtml", data: { hName: "blitz-html", hProperties: { dataSource: source } } });
    }
  };
  return (tree: HtmlMdNode, file: { value?: unknown }) => walk(tree, String(file.value ?? ""));
}

// HTML drawn from what files/safeHtml.ts kept: links as the document's
// others, pictures from the document or the workspace only.
function SafeHtml({ nodes }: { nodes: SafeNode[] }) {
  return (
    <>
      {nodes.map((n, i) => {
        if (typeof n === "string") return n;
        const { title, align, colspan, rowspan, start, open } = n.attrs;
        const kids = <SafeHtml nodes={n.children} />;
        if (n.tag === "a") return <Link key={i} href={n.attrs.href}>{kids}</Link>;
        if (n.tag === "img") return n.attrs.src ? <Picture key={i} src={n.attrs.src} alt={n.attrs.alt ?? ""} width={n.attrs.width} height={n.attrs.height} /> : null;
        const Tag = n.tag as "div";
        const props: Record<string, unknown> = { title, align, colSpan: colspan, rowSpan: rowspan, start, open: open === undefined ? undefined : true };
        return (
          <Tag key={i} {...props}>
            {n.children.length ? kids : undefined}
          </Tag>
        );
      })}
    </>
  );
}

const components = {
  a: ({ href, children }) => <Link href={href}>{children}</Link>,
  img: ({ src, alt, width, height }) =>
    typeof src === "string" && src ? <Picture src={src} alt={alt ?? ""} width={width === undefined ? undefined : String(width)} height={height === undefined ? undefined : String(height)} /> : <span>{alt}</span>,
  pre: ({ children }) => <>{children}</>,
  code: ({ className, children }) => {
    const text = String(children ?? "");
    const lang = /language-([\w+-]+)/.exec(className ?? "")?.[1];
    if (lang === "mermaid") return <MermaidBlock source={text.replace(/\n$/, "")} />;
    // Fenced blocks have a language or span lines; the rest is inline code.
    if (lang || text.includes("\n")) return <CodeBlock lang={lang ?? ""}>{text.replace(/\n$/, "")}</CodeBlock>;
    return <InlineCode text={text} />;
  },
  "blitz-html": ({ node }: { node?: { properties?: Record<string, unknown> } }) => {
    const nodes = safeHTML(String(node?.properties?.dataSource ?? ""));
    return nodes ? <SafeHtml nodes={nodes} /> : null;
  },
  table: ({ children }) => (
    <div className="table-wrap">
      <table>{children}</table>
    </div>
  ),
} as Components;

// A document's headings get ids (as GitHub's), for #anchor links, and a
// # beside them that scrolls there.
function headings(): Components {
  const next = slugger();
  const heading =
    (Tag: "h1" | "h2" | "h3" | "h4" | "h5" | "h6") =>
    ({ node, children }: { node?: unknown; children?: ReactNode }) => {
      const id = next(textOf(node as Hast));
      return (
        <Tag data-anchor={id} data-line={(node as Hast | undefined)?.position?.start.line}>
          {children}
          <a className="heading-anchor" href={`#${id}`} aria-label={t("desktop.markdown.anchor")} onClick={(e) => (e.preventDefault(), scrollToHeading(e.currentTarget, id))}>
            #
          </a>
        </Tag>
      );
    };
  return { h1: heading("h1"), h2: heading("h2"), h3: heading("h3"), h4: heading("h4"), h5: heading("h5"), h6: heading("h6") };
}

// A document's elements keep the source line each starts at (data-line),
// so a search hit can show where its line is in the preview.
function sourceLines() {
  const mark = (n: Hast) => {
    if (n.type === "element" && n.position) n.properties = { ...n.properties, dataLine: n.position.start.line };
    n.children?.forEach(mark);
  };
  return (tree: Hast) => mark(tree);
}
// Documents take $…$ as GitHub does; the chat only $$…$$ (and ```math),
// so a reply's prices stay prices.
const docRemark = [remarkGfm, remarkMath, githubMath, htmlPictures, documentHTML];
const chatRemark = [remarkGfm, [remarkMath, { singleDollarTextMath: false }], htmlPictures] as NonNullable<Options["remarkPlugins"]>;

// KaTeX loads the first time a text has math (its own chunk, mathRender.ts);
// until it's there, math shows as its source.
type Rehype = NonNullable<Options["rehypePlugins"]>;
let rehypeMath: Rehype[number] | null = null;
let loadingMath: Promise<void> | null = null;
const hasMath = /\$|```\s*math/;
function loadMath(): Promise<void> {
  loadingMath ??= import("./files/mathRender").then((m) => void (rehypeMath = m.rehypeMath));
  return loadingMath;
}
function useMath(text: string): boolean {
  const wants = hasMath.test(text);
  const [, loaded] = useState(0);
  useEffect(() => {
    if (wants && !rehypeMath) void loadMath().then(() => loaded((n) => n + 1));
  }, [wants]);
  return wants && !!rehypeMath;
}

/** Markdown rendered (see the file's header for what it never does). */
export const Markdown = memo(function Markdown({ text }: { text: string }) {
  useLanguage();
  const doc = useContext(DocContext);
  const docs = useContext(DocsContext);
  const math = useMath(text);
  const rehype: Rehype = [...(doc ? [sourceLines] : []), ...(math && rehypeMath ? [rehypeMath] : [])];
  const document = !!doc || !!docs; // a document's math and headings, not a reply's
  return (
    <div className="markdown">
      <ReactMarkdown remarkPlugins={document ? docRemark : chatRemark} rehypePlugins={rehype} components={document ? { ...components, ...headings() } : components} urlTransform={urlTransform} skipHtml>
        {text}
      </ReactMarkdown>
    </div>
  );
});
