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

// Implements: DESK-09, SES-64, DSK-121 — Pull Request creation dialog with AI-drafted title & body.
import { mdiAlertCircleOutline, mdiCreationOutline, mdiSourcePull } from "@mdi/js";
import { useCallback, useEffect, useState } from "react";
import { Button, Dialog, Field, Icon, useSnackbar } from "@blitz/webui";
import { workspaces } from "./api";
import { message as errorMessage } from "./errors";
import type { Branch, PullRequestInfo } from "./gen/blitz/v1/workspace_pb";
import { t } from "./i18n";

/** Props for PullRequestDialog. */
export interface PullRequestDialogProps {
  dir: string;
  defaultBase?: string;
  sessionId?: string;
  onClose: () => void;
  onCreated?: (pr: PullRequestInfo) => void;
}

/** Dialog for creating a GitHub pull request with AI-drafted title and body (Implements: DESK-09, DSK-121). */
export function PullRequestDialog({ dir, defaultBase = "", sessionId = "", onClose, onCreated }: PullRequestDialogProps) {
  const snack = useSnackbar();
  const [title, setTitle] = useState("");
  const [body, setBody] = useState("");
  const [baseBranch, setBaseBranch] = useState(defaultBase);
  const [draft, setDraft] = useState(false);
  const [branches, setBranches] = useState<Branch[]>([]);
  const [drafting, setDrafting] = useState(false);
  const [creating, setCreating] = useState(false);
  const [problem, setProblem] = useState("");
  const [error, setError] = useState("");

  const runDraft = useCallback(
    async (base: string) => {
      setDrafting(true);
      setError("");
      setProblem("");
      try {
        const res = await workspaces.createPullRequest({
          workspace: dir,
          baseBranch: base,
          draftOnly: true,
        });
        if (res.title) setTitle(res.title);
        if (res.body) setBody(res.body);
        if (res.baseBranch && !base) setBaseBranch(res.baseBranch);
        setProblem(res.problem);
      } catch (e) {
        setError(errorMessage(e));
      } finally {
        setDrafting(false);
      }
    },
    [dir],
  );

  useEffect(() => {
    let live = true;
    workspaces
      .listBranches({ workspace: dir })
      .then((r) => live && setBranches(r.branches))
      .catch(() => {});
    void runDraft(defaultBase);
    return () => {
      live = false;
    };
  }, [dir, defaultBase, runDraft]);

  const branchNames = Array.from(
    new Set([
      ...(baseBranch ? [baseBranch] : []),
      ...branches.filter((b) => !b.remote).map((b) => b.name),
    ]),
  );

  const canCreate = title.trim().length > 0 && !drafting && !creating;

  const submit = async () => {
    if (!canCreate) return;
    setCreating(true);
    setError("");
    try {
      const res = await workspaces.createPullRequest({
        workspace: dir,
        title: title.trim(),
        body,
        baseBranch: baseBranch.trim(),
        draft,
        draftOnly: false,
        sessionId,
      });
      if (res.pullRequest) {
        snack(t("desktop.pr.created", { number: res.pullRequest.number }));
        onCreated?.(res.pullRequest);
      }
      onClose();
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setCreating(false);
    }
  };

  return (
    <Dialog
      title={t("desktop.pr.create_title")}
      icon={mdiSourcePull}
      wide
      className="pr-dialog"
      onClose={onClose}
      headerActions={
        <Button small icon={mdiCreationOutline} disabled={drafting || creating} onClick={() => void runDraft(baseBranch)} title={t("desktop.pr.redraft_hint")}>
          {t("desktop.pr.redraft")}
        </Button>
      }
      footer={
        <>
          <Button onClick={onClose}>{t("desktop.cancel")}</Button>
          <Button variant="filled" icon={mdiSourcePull} disabled={!canCreate} onClick={() => void submit()}>
            {creating ? t("desktop.pr.creating") : t("desktop.pr.create")}
          </Button>
        </>
      }
    >
      {error && (
        <div className="card error row">
          <Icon path={mdiAlertCircleOutline} /> {error}
        </div>
      )}
      {drafting && <div className="progress" role="progressbar" aria-label={t("desktop.pr.drafting")} />}
      <div className="column">
        <Field label={t("desktop.pr.field_title")} supporting={problem ? t("desktop.pr.draft_problem", { problem }) : undefined}>
          {(id) => (
            <input
              id={id}
              className="input"
              autoFocus
              value={title}
              disabled={drafting && title === ""}
              placeholder={drafting ? t("desktop.pr.drafting") : t("desktop.pr.field_title_placeholder")}
              onChange={(e) => setTitle(e.target.value)}
            />
          )}
        </Field>
        <Field label={t("desktop.pr.field_base")}>
          {(id) =>
            branchNames.length > 0 ? (
              <select id={id} className="select" value={baseBranch} onChange={(e) => setBaseBranch(e.target.value)}>
                {branchNames.map((name) => (
                  <option key={name} value={name}>
                    {name}
                  </option>
                ))}
              </select>
            ) : (
              <input id={id} className="input mono" value={baseBranch} onChange={(e) => setBaseBranch(e.target.value)} />
            )
          }
        </Field>
        <Field label={t("desktop.pr.field_body")}>
          {(id) => (
            <textarea
              id={id}
              className="input mono pr-body"
              rows={8}
              spellCheck
              value={body}
              disabled={drafting && body === ""}
              placeholder={t("desktop.pr.field_body_placeholder")}
              onChange={(e) => setBody(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                  e.preventDefault();
                  void submit();
                }
              }}
            />
          )}
        </Field>
        <label className="row pr-draft-toggle">
          <input type="checkbox" checked={draft} onChange={(e) => setDraft(e.target.checked)} />
          <span>{t("desktop.pr.draft_toggle")}</span>
        </label>
      </div>
    </Dialog>
  );
}
