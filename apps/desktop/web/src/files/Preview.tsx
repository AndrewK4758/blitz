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

import { lazy, Suspense, useEffect, useMemo, useRef, useState } from "react";
import { mdiOpenInNew } from "@mdi/js";
import { files } from "../api";
import { canCall, openDocument } from "../desktop";
import { message } from "../errors";
import { t } from "../i18n";
import { Button, useSnackbar } from "@blitz/webui";
import { takeAnchor } from "../events";
import { Markdown, MarkdownDocProvider, scrollToHeading } from "../Markdown";
import { playsVideo, type PreviewKind } from "./previewKind";
import { inlineHtml, previewSandbox, type HtmlLoaders } from "./htmlPreview";
import { absolutePath, type ExternalRootInfo } from "./roots";

const emptyRoots: readonly ExternalRootInfo[] = [];

import { showFound } from "./find";
import { TableView } from "./TableView";

const PdfView = lazy(() => import("./PdfView").then((m) => ({ default: m.PdfView })));

/**
 * A file shown rather than edited (FIL-54): Markdown rendered from the
 * editor's current text, an HTML page from it in a sandboxed frame, an SVG from it as an image, and images, PDFs and
 * sound from the file's bytes (ReadPreview), PDFs drawn with pdf.js and
 * sound in the system's player.
 */
export function Preview({ dir, path, kind, text, line, find, onFound, externalRoots = emptyRoots }: { dir: string; path: string; kind: PreviewKind; text?: string; line?: number; find?: Found; onFound?: () => void; externalRoots?: readonly ExternalRootInfo[] }) {
  if (kind === "markdown") return <MarkdownPreview dir={dir} path={path} text={text ?? ""} find={find} onFound={onFound} externalRoots={externalRoots} />;
  if (kind === "table") return <TableView dir={dir} path={path} line={line} />;
  if (kind === "svg") return <SvgPreview text={text ?? ""} name={path} />;
  if (kind === "html") return <HtmlPreview dir={dir} path={path} text={text ?? ""} externalRoots={externalRoots} />;
  if (kind === "docx") return <DocxPreview dir={dir} path={path} externalRoots={externalRoots} />;
  return <FilePreview dir={dir} path={path} kind={kind} />;
}

/** A search hit to show: the source line it's at and the words to mark. */
export interface Found {
  line: number;
  terms: string[];
}

// A Markdown file as a document (document.css), whose relative links start
// at its folder; opened from a link to one of its headings, it scrolls
// there; opened from a search hit, it shows the hit's line with the words
// marked, until it closes or its text changes.
function MarkdownPreview({ dir, path, text, find, onFound, externalRoots }: { dir: string; path: string; text: string; find?: Found; onFound?: () => void; externalRoots?: readonly ExternalRootInfo[] }) {
  const box = useRef<HTMLDivElement>(null);
  const doc = useMemo(() => ({ dir, path, externalRoots }), [dir, path, externalRoots]);
  useEffect(() => {
    const anchor = takeAnchor(dir, path);
    if (anchor) requestAnimationFrame(() => scrollToHeading(box.current?.querySelector(".markdown > *") ?? null, anchor));
  }, [dir, path]);
  const [found, setFound] = useState<Found>();
  useEffect(() => {
    if (find) setFound(find);
  }, [find]);
  const foundRef = useRef(onFound);
  foundRef.current = onFound;
  useEffect(() => {
    if (!found || !text) return;
    let clear = () => {};
    const frame = requestAnimationFrame(() => {
      if (box.current) clear = showFound(box.current, found.line, found.terms);
      foundRef.current?.();
    });
    return () => {
      cancelAnimationFrame(frame);
      clear();
    };
  }, [found, text]);
  return (
    <div className="preview preview-markdown" ref={box}>
      <MarkdownDocProvider value={doc}>
        <Markdown text={text} />
      </MarkdownDocProvider>
    </div>
  );
}

function SvgPreview({ text, name }: { text: string; name: string }) {
  // As an image, so nothing in it runs.
  const [url, setURL] = useState("");
  useEffect(() => {
    const u = URL.createObjectURL(new Blob([text], { type: "image/svg+xml" }));
    setURL(u);
    return () => URL.revokeObjectURL(u);
  }, [text]);
  if (!url) return null;
  return (
    <div className="preview preview-image">
      <img src={url} alt={name} />
    </div>
  );
}

// An HTML page from the editor's text, its relative files put inline
// (htmlPreview.ts), in a sandboxed frame where its scripts don't run and
// that reaches neither the app, its storage nor the service. Redrawn a
// moment after typing stops.
function HtmlPreview({ dir, path, text, externalRoots }: { dir: string; path: string; text: string; externalRoots?: readonly ExternalRootInfo[] }) {
  const [doc, setDoc] = useState<string>();
  const first = useRef(true);
  useEffect(() => {
    let live = true;
    const load: HtmlLoaders = {
      text: (p) => files.readFile({ workspace: dir, path: p }).then((f) => (f.binary || f.tooLarge ? Promise.reject(new Error(p)) : f.text)),
      dataURL: (p) =>
        files.readPreview({ workspace: dir, path: p }).then(
          (r) =>
            new Promise<string>((res, rej) => {
              const reader = new FileReader();
              reader.onload = () => res(String(reader.result));
              reader.onerror = () => rej(reader.error);
              reader.readAsDataURL(new Blob([r.data as Uint8Array<ArrayBuffer>], { type: r.mime }));
            }),
        ),
    };
    const timer = setTimeout(() => void inlineHtml(text, path, load, externalRoots).then((d) => live && setDoc(d), () => live && setDoc(text)), first.current ? 0 : 400);
    first.current = false;
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [dir, path, text, externalRoots]);
  if (doc === undefined) return null;
  return (
    <div className="preview preview-html">
      <iframe title={path} sandbox={previewSandbox} srcDoc={doc} />
    </div>
  );
}

// A Word document as its text: the service reads it as Markdown, shown as
// Markdown files are (read-only; Open in the system's viewer for the rest).
function DocxPreview({ dir, path, externalRoots }: { dir: string; path: string; externalRoots?: readonly ExternalRootInfo[] }) {
  const [text, setText] = useState<string>();
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    setText(undefined);
    setError("");
    files.readPreview({ workspace: dir, path }).then(
      (r) => live && setText(new TextDecoder().decode(r.data)),
      (e) => live && setError(message(e)),
    );
    return () => {
      live = false;
    };
  }, [dir, path]);
  if (error) return <p className="preview error-text t-body-sm" style={{ padding: 16 }}>{error}</p>;
  if (text === undefined) return null;
  return <MarkdownPreview dir={dir} path={path} text={text} externalRoots={externalRoots} />;
}

function FilePreview({ dir, path, kind }: { dir: string; path: string; kind: PreviewKind }) {
  const [url, setURL] = useState("");
  const [bytes, setBytes] = useState<Uint8Array>();
  const [error, setError] = useState("");
  const [size, setSize] = useState("");
  const snack = useSnackbar();
  useEffect(() => {
    let live = true;
    let made = "";
    setURL("");
    setError("");
    if (kind === "video" && !playsVideo(path)) return; // the system's player plays it
    files.readPreview({ workspace: dir, path }).then(
      (r) => {
        if (!live) return;
        if (kind === "pdf") setBytes(r.data);
        made = URL.createObjectURL(new Blob([r.data as Uint8Array<ArrayBuffer>], { type: r.mime }));
        setURL(made);
      },
      (e) => live && setError(message(e)),
    );
    return () => {
      live = false;
      if (made) URL.revokeObjectURL(made);
    };
  }, [dir, path, kind]);
  const external = canCall("OpenDocument") && (
    <Button small icon={mdiOpenInNew} onClick={() => openDocument(absolutePath(dir, path)).catch((e) => snack(message(e), { error: true }))}>
      {t("desktop.files.open_viewer")}
    </Button>
  );
  if (kind === "video" && !playsVideo(path))
    return (
      <div className="preview preview-audio">
        <p className="editor-note muted">{t("desktop.files.no_player")}</p>
        {external}
      </div>
    );
  if (error) return <p className="editor-note error-text">{error}</p>;
  if (!url) return <p className="editor-note muted">{t("desktop.checking")}</p>;
  if (kind === "video")
    return (
      <div className="preview preview-video">
        <video controls src={url} aria-label={path} />
        {external}
      </div>
    );
  if (kind === "audio")
    return (
      <div className="preview preview-audio">
        <audio controls src={url} aria-label={path} />
        {external}
      </div>
    );
  if (kind === "pdf")
    return (
      <>
        <Suspense fallback={<p className="editor-note muted">{t("desktop.checking")}</p>}>{bytes && <PdfView data={bytes} name={path} />}</Suspense>
        {external && <div className="preview-bar">{external}</div>}
      </>
    );
  return (
    <div className="preview preview-image">
      <img src={url} alt={path} onLoad={(e) => setSize(`${e.currentTarget.naturalWidth} × ${e.currentTarget.naturalHeight}`)} />
      <span className="row" style={{ gap: 8 }}>
        {size && <span className="preview-size t-body-sm muted">{size}</span>}
        {external}
      </span>
    </div>
  );
}
