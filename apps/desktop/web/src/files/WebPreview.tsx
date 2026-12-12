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

import { useEffect, useRef, useState } from "react";
import {
  mdiArrowLeft,
  mdiArrowRight,
  mdiCameraOutline,
  mdiClose,
  mdiConsoleLine,
  mdiContentSaveOutline,
  mdiCookieOutline,
  mdiCrosshairsGps,
  mdiDraw,
  mdiMessagePlusOutline,
  mdiOpenInNew,
  mdiRefresh,
  mdiRobotOutline,
  mdiSelectionDrag,
  mdiWeb,
} from "@mdi/js";
import { webElementBlock } from "../attachments";
import { agentBrowser, openURL, previewBounds, previewCancelPick, previewCapture, previewConsole, previewContent, previewNavigate, previewOpen, previewPickElement, previewVisible } from "../desktop";
import { message } from "../errors";
import { addWeb, compose } from "../events";
import { t } from "../i18n";
import { Button, Icon, IconButton, Menu, useSnackbar } from "@blitz/webui";
import { ImportCookiesDialog } from "./ImportCookiesDialog";
import { RegionAnnotator } from "./RegionAnnotator";
import { SaveWebDialog } from "./SaveWebDialog";
import type { EditorModel, Tab } from "./useEditor";
import { consoleBlock, covered, openedPreviews, overlays, pageBlock, webId, webTabName } from "./webTabs";

// The previews this page has opened in the window (a tab shown again
// keeps its page); a closed tab's leaves (useEditor).
const opened = openedPreviews;

/** Takes the window's view id as opened: the agent's (AB-03), which it opened itself. */
export const adoptPreview = (id: string) => opened.add(id);

/** Runs act, then done; a failure (thrown or rejected) goes to fail, said on the tab's bar. */
export async function attempt(act: () => Promise<unknown>, done: () => void, fail: (message: string) => void) {
  try {
    await act();
  } catch (e) {
    return fail(message(e));
  }
  done();
}

/**
 * A web page in the editor (spec_038_electron EL-100): its toolbar (back,
 * forward, reload, the address, Add to chat) over the place the window's
 * view of the page fills. The view is drawn above the page, so it's
 * hidden while a menu, a dialog or a drawer overlaps it, and while the tab
 * isn't shown.
 */
export function WebPreview({ tab, model }: { tab: Tab & { web: NonNullable<Tab["web"]> }; model: EditorModel }) {
  const id = webId(tab.path);
  const web = tab.web;
  const place = useRef<HTMLDivElement>(null);
  const [address, setAddress] = useState(web.url);
  const [editing, setEditing] = useState(false);
  const [error, setError] = useState("");
  const [started, setStarted] = useState(opened.has(id));
  const [saving, setSaving] = useState(false);
  const [importingCookies, setImportingCookies] = useState(false);
  const [picking, setPicking] = useState(false);
  const [annotating, setAnnotating] = useState<{ rawPng: Uint8Array; imageUrl: string } | null>(null);
  const snack = useSnackbar();

  // Revoke object URL if the preview unmounts while annotating, and cancel any active DOM picker.
  useEffect(() => {
    return () => {
      if (picking) void previewCancelPick(id);
    };
  }, [id, picking]);

  useEffect(() => {
    const url = annotating?.imageUrl;
    return () => {
      if (url) URL.revokeObjectURL(url);
    };
  }, [annotating?.imageUrl]);

  // The address follows the page, unless it's being typed.
  useEffect(() => {
    if (!editing) setAddress(web.url);
  }, [web.url, editing]);

  // An address opens in the tab's view (made the first time); the
  // toolbar's buttons move it.
  const go = async (to: string) => {
    setError("");
    try {
      const url = await previewOpen(id, to, web.profile ?? "", web.reach);
      opened.add(id);
      setStarted(true);
      model.setWeb(tab.path, { url, loading: true });
    } catch (e) {
      setError(message(e));
    }
  };
  const step = (s: "back" | "forward" | "reload" | "stop") => void previewNavigate(id, s).catch((e) => setError(message(e)));
  // A tab opened with an address loads it; one without asks for one.
  useEffect(() => {
    if (!opened.has(id) && web.url) void go(web.url);
    // go reads the tab; this runs once a tab.
  }, [id]);

  // The view goes where the placeholder is, shown while nothing covers it.
  // While region annotation is active, the native Electron view is hidden so
  // the interactive HTML5 canvas renders on top (Implements: DESK-11, DSK-125).
  useEffect(() => {
    if (!started) return;
    if (annotating) {
      void previewVisible(id, false);
      return;
    }
    const el = place.current;
    if (!el) return;
    let frame = 0;
    let last = "";
    const measure = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        const r = el.getBoundingClientRect();
        const others = [...document.querySelectorAll<HTMLElement>(overlays)].map((o) => o.getBoundingClientRect());
        const show = el.offsetParent !== null && r.width > 0 && r.height > 0 && !covered(r, others);
        const now = `${show}:${Math.round(r.left)},${Math.round(r.top)},${Math.round(r.width)},${Math.round(r.height)}`;
        if (now === last) return;
        last = now;
        if (show) void previewBounds(id, { x: r.left, y: r.top, width: r.width, height: r.height });
        void previewVisible(id, show);
      });
    };
    measure();
    const sized = new ResizeObserver(measure);
    sized.observe(el);
    const changed = new MutationObserver(measure);
    changed.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ["hidden", "class", "style"] });
    window.addEventListener("resize", measure);
    document.addEventListener("transitionend", measure, true);
    return () => {
      cancelAnimationFrame(frame);
      sized.disconnect();
      changed.disconnect();
      window.removeEventListener("resize", measure);
      document.removeEventListener("transitionend", measure, true);
      void previewVisible(id, false);
    };
  }, [id, started, annotating]);

  // Implements: DESK-11, DSK-125 — DOM element picker overlay in the Electron preview view.
  const pickElement = async () => {
    if (picking) {
      setPicking(false);
      await previewCancelPick(id);
      return;
    }
    setPicking(true);
    try {
      const picked = await previewPickElement(id);
      if (picked) {
        addWeb({
          dir: model.dir,
          block: webElementBlock({ ...picked, url: picked.url || web.url, title: picked.title || web.title }),
        });
      }
    } catch (e) {
      snack(t("desktop.web.add_failed", { error: message(e) }), { error: true });
    } finally {
      setPicking(false);
    }
  };

  // Implements: DESK-11, DSK-125 — Capture screenshot, hide native view, annotate on canvas, restore on done.
  const startAnnotate = async () => {
    if (picking) {
      setPicking(false);
      await previewCancelPick(id);
    }
    try {
      const rawPng = await previewCapture(id);
      await previewVisible(id, false);
      const imageUrl = URL.createObjectURL(new Blob([rawPng as BlobPart], { type: "image/png" }));
      setAnnotating({ rawPng, imageUrl });
    } catch (e) {
      snack(t("desktop.web.add_failed", { error: message(e) }), { error: true });
    }
  };

  const closeAnnotate = () => {
    setAnnotating(null);
    void previewVisible(id, true);
  };

  const attachAnnotated = (png: Uint8Array, note: string) => {
    const name = `${webTabName(web.url, web.title)}-annotated.png`.replace(/[/\\:]/g, "-");
    addWeb({ dir: model.dir, image: { name, data: png } });
    if (note.trim()) compose({ dir: model.dir, text: note.trim(), append: true });
    closeAnnotate();
  };

  // Add to chat: the page, the selection, a screenshot, an element, an annotated region, or console errors.
  const add = async (what: "page" | "selection" | "screenshot" | "console" | "element" | "annotate") => {
    if (what === "element") return void pickElement();
    if (what === "annotate") return void startAnnotate();
    try {
      if (what === "screenshot") {
        const data = await previewCapture(id);
        addWeb({ dir: model.dir, image: { name: `${webTabName(web.url, web.title)}.png`.replace(/[/\\:]/g, "-"), data } });
      } else if (what === "console") {
        const lines = await previewConsole(id);
        if (!lines.length) return snack(t("desktop.web.no_errors"));
        addWeb({ dir: model.dir, block: consoleBlock(web.url, web.title, lines) });
      } else {
        const c = await previewContent(id);
        if (what === "selection" && !c.selection) return snack(t("desktop.web.no_selection"));
        addWeb({ dir: model.dir, block: pageBlock(c, what) });
      }
      // The chip in the composer says it was added (a snackbar would hide the page).
    } catch (e) {
      snack(t("desktop.web.add_failed", { error: message(e) }), { error: true });
    }
  };

  return (
    <>
      <div className="editor-head web-bar">
        <IconButton icon={mdiArrowLeft} label={t("desktop.web.back")} small disabled={!web.back} onClick={() => step("back")} />
        <IconButton icon={mdiArrowRight} label={t("desktop.web.forward")} small disabled={!web.forward} onClick={() => step("forward")} />
        {web.loading && started ? (
          <IconButton icon={mdiClose} label={t("desktop.web.stop")} small onClick={() => step("stop")} />
        ) : (
          <IconButton icon={mdiRefresh} label={t("desktop.web.reload")} small disabled={!started} onClick={() => step("reload")} />
        )}
        <form
          className="web-address-form"
          onSubmit={(e) => {
            e.preventDefault();
            setEditing(false);
            if (address.trim()) void go(address.trim());
          }}
        >
          <input
            className="web-address"
            value={address}
            placeholder={t("desktop.web.address")}
            aria-label={t("desktop.web.address")}
            spellCheck={false}
            autoFocus={!web.url}
            onFocus={(e) => (setEditing(true), e.currentTarget.select())}
            onBlur={() => setEditing(false)}
            onChange={(e) => setAddress(e.target.value)}
          />
        </form>
        <IconButton icon={mdiCrosshairsGps} label={t("desktop.web.pick_element")} small selected={picking} disabled={!started || !!annotating} onClick={() => void pickElement()} />
        <IconButton icon={mdiDraw} label={t("desktop.web.annotate_region")} small selected={!!annotating} disabled={!started || !!annotating} onClick={() => void startAnnotate()} />
        <IconButton icon={mdiCookieOutline} label={t("desktop.web.import_cookies")} small disabled={!started} onClick={() => setImportingCookies(true)} />
        <IconButton icon={mdiContentSaveOutline} label={t("desktop.web.save.title")} small disabled={!started || !web.url} onClick={() => setSaving(true)} />
        <IconButton icon={mdiOpenInNew} label={t("desktop.web.open_browser")} small disabled={!web.url} onClick={() => void openURL(web.url).catch((e) => snack(message(e), { error: true }))} />
        <Menu
          trigger={(props) => (
            <Button {...props} small icon={mdiMessagePlusOutline} disabled={!started}>
              {t("desktop.web.add_to_chat")}
            </Button>
          )}
          placement="down end"
          items={[
            { label: t("desktop.web.pick_element"), icon: mdiCrosshairsGps, onSelect: () => void add("element") },
            { label: t("desktop.web.annotate_region"), icon: mdiDraw, onSelect: () => void add("annotate") },
            { label: t("desktop.web.add_page"), icon: mdiWeb, onSelect: () => void add("page") },
            { label: t("desktop.web.add_selection"), icon: mdiSelectionDrag, onSelect: () => void add("selection") },
            { label: t("desktop.web.add_screenshot"), icon: mdiCameraOutline, onSelect: () => void add("screenshot") },
            { label: t("desktop.web.add_console"), icon: mdiConsoleLine, onSelect: () => void add("console") },
          ]}
        />
      </div>
      {picking && (
        <div className="card row t-body-sm web-picker-bar" role="status">
          <Icon path={mdiCrosshairsGps} size="sm" />
          <span className="spacer">{t("desktop.web.picking_hint")}</span>
          <Button small onClick={() => void pickElement()}>
            {t("desktop.cancel")}
          </Button>
        </div>
      )}
      {web.agent && (
        // The agent drives this page (spec_050_agent_browser AB-03): the
        // user can take it over, or stop the agent's browsing.
        <div className="card row t-body-sm web-agent-bar" role="status">
          <Icon path={mdiRobotOutline} size="sm" />
          <span className="spacer">{t("desktop.web.agent_browsing")}</span>
          <Button small onClick={() => void attempt(() => agentBrowser.takeOver(id), () => model.setWeb(tab.path, { agent: false }), setError)}>
            {t("desktop.web.take_over")}
          </Button>
          <Button small onClick={() => void attempt(() => agentBrowser.close(id), () => model.close(tab.path), setError)}>
            {t("desktop.web.stop_agent")}
          </Button>
        </div>
      )}
      <div className="editor-body">
        {error && (
          <p className="editor-note error-text" role="alert">
            {error}
          </p>
        )}
        {!started && !error && (
          <p className="editor-note muted">
            <Icon path={mdiWeb} size="sm" /> {t("desktop.web.empty")}
          </p>
        )}
        {annotating && <RegionAnnotator imageUrl={annotating.imageUrl} rawPng={annotating.rawPng} onAttach={attachAnnotated} onCancel={closeAnnotate} />}
        <div className="web-view" ref={place} hidden={!started || !!annotating} />
      </div>
      {saving && <SaveWebDialog dir={model.dir} id={id} url={web.url} title={web.title} onClose={() => setSaving(false)} />}
      {importingCookies && <ImportCookiesDialog dir={model.dir} url={web.url} profile={web.profile} onClose={() => setImportingCookies(false)} />}
    </>
  );
}
