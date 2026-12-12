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

import { useState } from "react";
import { mdiCookieOutline } from "@mdi/js";
import { Button, Dialog, useSnackbar } from "@blitz/webui";
import { workspaces } from "../api";
import { message } from "../errors";
import { t } from "../i18n";

/** Extracts a hostname suggestion from a preview URL for cookie import. */
export function defaultCookieDomain(url: string): string {
  try {
    return new URL(url).hostname;
  } catch {
    return "";
  }
}

/**
 * Dialog for importing domain cookies from a local Chrome, Safari, or Firefox
 * profile into an isolated Blitz preview browser profile (Implements: DESK-11, DSK-125).
 */
export function ImportCookiesDialog({ dir, url, profile, onClose }: { dir: string; url: string; profile?: string; onClose: () => void }) {
  const snack = useSnackbar();
  const [browser, setBrowser] = useState<"chrome" | "safari" | "firefox">("chrome");
  const [domainsText, setDomainsText] = useState(() => defaultCookieDomain(url));
  const [profileName, setProfileName] = useState(profile ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const domains = [...new Set(domainsText.split(/[\s,]+/).map((d) => d.trim().toLowerCase()).filter(Boolean))];

  const submit = async () => {
    if (domains.length === 0) return;
    setBusy(true);
    setError("");
    try {
      const res = await workspaces.importBrowserCookies({
        workspace: dir,
        profileName: profileName.trim(),
        sourceBrowser: browser,
        sourceProfile: "",
        domains,
      });
      snack(t("desktop.web.cookies.imported", { count: res.imported, profile: res.profileName }));
      onClose();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      title={t("desktop.web.cookies.title")}
      icon={mdiCookieOutline}
      onClose={onClose}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {t("desktop.cancel")}
          </Button>
          <Button variant="filled" disabled={busy || domains.length === 0} onClick={() => void submit()}>
            {t("desktop.web.cookies.import")}
          </Button>
        </>
      }
    >
      <div className="stack" style={{ gap: 12 }}>
        <p className="t-body-sm muted">{t("desktop.web.cookies.intro")}</p>
        <label className="field">
          <span className="t-label">{t("desktop.web.cookies.browser")}</span>
          <select className="select" value={browser} disabled={busy} onChange={(e) => setBrowser(e.target.value as "chrome" | "safari" | "firefox")}>
            <option value="chrome">{t("desktop.web.cookies.browser.chrome")}</option>
            <option value="safari">{t("desktop.web.cookies.browser.safari")}</option>
            <option value="firefox">{t("desktop.web.cookies.browser.firefox")}</option>
          </select>
        </label>
        <label className="field">
          <span className="t-label">{t("desktop.web.cookies.domains")}</span>
          <input
            className="input mono"
            value={domainsText}
            placeholder={t("desktop.web.cookies.domains_placeholder")}
            spellCheck={false}
            disabled={busy}
            onChange={(e) => setDomainsText(e.target.value)}
          />
          <span className="t-body-sm muted">{t("desktop.web.cookies.domains_hint")}</span>
        </label>
        <label className="field">
          <span className="t-label">{t("desktop.web.cookies.profile")}</span>
          <input
            className="input mono"
            value={profileName}
            placeholder={t("desktop.web.cookies.profile_placeholder")}
            spellCheck={false}
            disabled={busy}
            onChange={(e) => setProfileName(e.target.value)}
          />
        </label>
        {error && (
          <p className="t-body-sm error-text" role="alert">
            {error}
          </p>
        )}
      </div>
    </Dialog>
  );
}
