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

import { ExternalOriginBadge } from "./ExternalDirContextToggle";
import { GradeBadge } from "./studio/GradeBadge";
import { useOnConfigChanged } from "./workspaceSettings";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { mdiAlertCircleOutline, mdiArrowLeft, mdiChevronDown, mdiChevronRight, mdiClose, mdiContentSaveOutline, mdiDeleteOutline, mdiFlaskOutline, mdiPlus, mdiRefresh, mdiRobotOutline, mdiUndoVariant } from "@mdi/js";
import { workspaces } from "./api";
import { message } from "./errors";
import { t, tn } from "./i18n";
import { ModelInput, useModelCatalog } from "./ModelInput";
import { AgentScope, type AgentFile, type EvalFile } from "./gen/blitz/v1/workspace_pb";
import { addTools, advancedCount, agentFromForm, agentPath, deleteTarget, emptyAgentForm, newAgentForm, fileName, formFromAgent, invalidFields, sameForm, toolChoices, validAgentName, type AgentField, type AgentForm } from "./agentForm";
import { agencies, efforts, modes, withUnknown } from "./options";
import { DraftButton } from "./studio/Draft";
import { MarkdownField } from "./studio/MarkdownField";
import { evalsForAgent, runInBackground } from "./studio/evalCoverage";
import { Button, Dialog, Field, Icon, IconButton, Segmented, Switch, useSnackbar } from "@blitz/webui";
import { workerName } from "./workerForm";
import type { ItemIntent } from "./intent";

/** How often the open editor asks for the agent files again. */
const agentsPollMs = 5000;

/** What the editor shows: an agent file (by path), a new agent, or nothing. */
type Open = { path: string } | { path: "" } | null;

/**
 * The agents of one scope, the workspace's (.agents/agents) or the user's
 * (~/.blitz/agents), and a form for each of an agent file's settings,
 * its prompt and the model settings it runs with. The user's
 * (Settings › Resources › Agents) are listed beside the form; the
 * workspace's are Studio › Resources › Agents' list, the form sliding in over it
 * (slide), opened from intent.
 * context is the workspace asked for the tools and models to offer (the
 * user's agents have none of their own; "" offers none, and tools are
 * typed).
 */
export function AgentEditor({
  workspace,
  scope,
  context = workspace,
  intent,
  list,
  slide,
  onDirty,
  onEvals,
  evalsIn = workspace,
  listFooter,
}: {
  workspace: string;
  scope: AgentScope;
  context?: string;
  intent?: ItemIntent;
  /** The agents listed beside the form (the user's always; a workspace's in Studio). */
  list?: boolean;
  /** The list fills the pane and the form slides in over it, closed by Cancel or Save (Studio's). */
  slide?: boolean;
  /** Hears whether the form holds unsaved changes (Studio's drawer asks before closing). */
  onDirty?: (dirty: boolean) => void;
  /** Opens Studio › Resources › Agents › Evals for an agent: its eval, or a draft of one (Studio's; the agents' evals are shown when set). */
  onEvals?: (agent: string) => void;
  /** The workspace whose evals cover the agents: this one, or for the global agents the home workspace (EV-40). */
  evalsIn?: string;
  /** Shown under the list: in Studio, the global agents with their switches for this workspace (STU-15). */
  listFooter?: ReactNode;
}) {
  const snack = useSnackbar();
  const [evals, setEvals] = useState<EvalFile[]>([]);
  const [files, setFiles] = useState<AgentFile[]>([]);
  const [externalFiles, setExternalFiles] = useState<AgentFile[]>([]);
  const [dir, setDir] = useState("");
  const [error, setError] = useState("");
  const [open, setOpen] = useState<Open>(null);
  // The form, and what it was when loaded or saved (to tell unsaved edits).
  const [form, setForm] = useState<AgentForm>(emptyAgentForm);
  const [base, setBase] = useState<AgentForm>(emptyAgentForm);
  const [named, setNamed] = useState(false); // the name was typed, not made from the display name
  const [problems, setProblems] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState(false);
  // A switch waiting for the user to drop unsaved edits.
  const [pending, setPending] = useState<(() => void) | null>(null);
  const [tools, setTools] = useState<string[]>([]);
  const [models, setModels] = useState<string[]>([]);
  const catalog = useModelCatalog(context);

  const dirty = open !== null && !sameForm(form, base);
  useEffect(() => onDirty?.(dirty), [dirty, onDirty]);
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;
  const openRef = useRef(open);
  openRef.current = open;

  const refresh = useCallback(async () => {
    try {
      const [res, extRes] = await Promise.all([
        workspaces.listAgentFiles({ workspace, scope }),
        scope === AgentScope.WORKSPACE && workspace
          ? workspaces.listAgentFiles({ workspace, scope: AgentScope.EXTERNAL }).catch(() => ({ files: [] as AgentFile[] }))
          : Promise.resolve({ files: [] as AgentFile[] }),
      ]);
      setFiles(res.files);
      setExternalFiles(extRes.files);
      if (onEvals && evalsIn) workspaces.listEvals({ workspace: evalsIn }).then((r) => setEvals(r.evals), () => {});
      setDir(res.dir);
      setError("");
      // The open file changed on disk: shown again, unless it has unsaved edits.
      const cur = openRef.current;
      if (cur?.path && !dirtyRef.current) {
        const f = res.files.find((x) => x.path === cur.path) ?? extRes.files.find((x) => x.path === cur.path);
        if (!f) setOpen(null);
        else if (f.agent) {
          const loaded = formFromAgent(f.agent);
          setBase((b) => (sameForm(b, loaded) ? b : loaded));
          setForm((x) => (sameForm(x, loaded) ? x : loaded));
        }
      }
    } catch (e) {
      setError(message(e));
    }
  }, [workspace, scope, evalsIn]);
  // Files added or edited on disk show up: the list is asked for again
  // while the editor is open.
  useEffect(() => {
    void refresh();
    const timer = setInterval(refresh, agentsPollMs);
    return () => clearInterval(timer);
  }, [refresh]);
  useOnConfigChanged(workspace, () => {
    void refresh();
  });

  // Every tool an agent can be given, and the models to offer, from the
  // context workspace.
  useEffect(() => {
    if (!context) return;
    workspaces.listTools({ workspace: context, all: true }).then(
      (r) => setTools(r.tools.map((x) => x.name)),
      () => {},
    );
    Promise.all([workspaces.listAgents({ workspace: context }), workspaces.getModelSettings({ workspace: context }), workspaces.getModel({ workspace: context })]).then(
      ([a, all, m]) => setModels([...new Set([m.provider ? `${m.provider}/${m.name}` : m.name, ...a.agents.map((x) => x.pinnedModel), ...Object.keys(all.all)].filter(Boolean))]),
      () => {},
    );
  }, [context]);

  // Runs go, asking first when there are unsaved edits.
  const leave = (go: () => void) => (dirty ? setPending(() => go) : go());

  const show = (f: AgentFile, then?: () => void) =>
    leave(() => {
      const loaded = f.agent ? formFromAgent(f.agent) : emptyAgentForm;
      setOpen({ path: f.path });
      setForm(loaded);
      setBase(loaded);
      setNamed(true);
      setProblems([]);
      then?.();
    });

  const startNew = () =>
    leave(() => {
      setOpen({ path: "" });
      setForm(newAgentForm);
      setBase(newAgentForm);
      setNamed(false);
      setProblems([]);
    });

  // The user's agents (Settings › Resources › Agents) keep their list
  // beside the form; Studio's slide over theirs.
  const listed = slide || (list ?? scope === AgentScope.USER);
  // Back to the list (slide), asking first when there are unsaved edits.
  const close = () => leave(() => setOpen(null));

  // What Studio asked for: a new agent, or one to edit or delete, once
  // the list has it.
  const handled = useRef(0);
  const act = useRef({ show, startNew });
  act.current = { show, startNew };
  useEffect(() => {
    if (!intent || intent.n === handled.current) return;
    if (intent.kind === "new") {
      handled.current = intent.n;
      act.current.startNew();
      return;
    }
    const f = files.find((x) => x.path === intent.id) ?? externalFiles.find((x) => x.path === intent.id);
    if (!f) return;
    handled.current = intent.n;
    act.current.show(f, intent.kind === "delete" && !f.readOnly ? () => setDeleting(true) : undefined);
  }, [intent, files, externalFiles]);

  const file = open?.path ? (files.find((f) => f.path === open.path) ?? externalFiles.find((f) => f.path === open.path)) : undefined;
  const readOnly = Boolean(file?.readOnly);
  // The agent the open file defines (a rename replaces it).
  const previous = file?.agent?.name ?? "";
  const invalid = invalidFields(form);
  const set = <K extends keyof AgentForm>(k: K, v: AgentForm[K]) => setForm((x) => ({ ...x, [k]: v }));

  const save = async () => {
    if (readOnly || busy || invalid.length) return;
    setBusy(true);
    setProblems([]);
    try {
      const res = await workspaces.saveAgentFile({ workspace, scope, previousName: previous, agent: agentFromForm(form) });
      if (res.problems.length || !res.file) {
        setProblems(res.problems);
        return;
      }
      const saved = res.file.agent ? formFromAgent(res.file.agent) : form;
      setOpen({ path: res.file.path });
      setForm(saved);
      setBase(saved);
      const covering = onEvals ? evalsForAgent(evals, saved.name) : [];
      // Its evals are offered, not run: each run is model calls.
      if (covering.length)
        snack(tn("desktop.evals.saved_covered", covering.length, { name: saved.name }), {
          action: { label: tn("desktop.evals.run_them", covering.length), run: () => void runInBackground(workspace, covering.map((e) => e.name), snack) },
        });
      else snack(t("desktop.agents.saved", { name: saved.name }));
      if (slide) setOpen(null);
      await refresh();
    } catch (e) {
      setProblems([message(e)]);
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    setDeleting(false);
    try {
      await workspaces.deleteAgentFile({ workspace, scope, ...deleteTarget(file?.path ?? "", previous) });
      snack(t("desktop.agents.deleted", { name: previous || fileName(file?.path ?? "") }));
      setOpen(null);
      await refresh();
    } catch (e) {
      snack(message(e), { error: true });
    }
  };

  const where = file?.readOnly ? file.path : agentPath(dir, form.name);
  // Where it's saved, Delete, Revert or Cancel, and Save, below the form.
  const actions = (path: string) => (
    <>
      <span className="t-body-sm muted spacer ellipsis agent-where" title={where}>
        {where && t("desktop.agents.where", { path: where })}
      </span>
      {readOnly ? (
        <Button onClick={() => (slide ? close() : setOpen(null))}>{t("desktop.close")}</Button>
      ) : (
        <>
          {previous && (
            <Button danger icon={mdiDeleteOutline} onClick={() => setDeleting(true)}>
              {t("desktop.agents.delete")}
            </Button>
          )}
          {dirty && path !== "" && (
            <Button icon={mdiUndoVariant} onClick={() => setForm(base)}>
              {t("desktop.agents.revert")}
            </Button>
          )}
          {(path === "" || slide) && (
            <Button onClick={() => (slide ? close() : setOpen(null))}>{t("desktop.cancel")}</Button>
          )}
          <Button variant="filled" icon={mdiContentSaveOutline} disabled={busy || invalid.length > 0 || (!dirty && path !== "")} onClick={() => void save()}>
            {t("desktop.agents.save")}
          </Button>
        </>
      )}
    </>
  );
  const fieldError = (k: AgentField) => (invalid.includes(k) && (k !== "name" || form.name) && (k !== "description" || form.description || form.name) ? t(`desktop.agents.invalid.${k}`) : undefined);

  return (
    <div className={`agent-editor ${slide ? `slide-pane ${open !== null ? "is-open" : ""}` : listed ? "agent-editor-user" : ""}`}>
      <div className="split">
      {listed && (
      <aside className={`split-side ${slide ? "slide-list" : ""}`} inert={slide && open !== null}>
        <div className="row side-head">
          <span className="t-title-sm spacer">{t(slide ? "desktop.studio.agents" : scope === AgentScope.USER ? "desktop.agents.user_title" : "desktop.agents.workspace_title")}</span>
          <IconButton icon={mdiPlus} label={t("desktop.agents.new")} small onClick={startNew} />
          {!slide && <IconButton icon={mdiRefresh} label={t("desktop.refresh")} small onClick={() => void refresh()} />}
        </div>
        {dir && (
          <p className="t-body-sm muted agent-dir" title={dir}>
            {/* In Studio, as its other kinds say it: the folder in the workspace. */}
            {t("desktop.agents.in", { path: slide && workspace && dir.startsWith(workspace + "/") ? dir.slice(workspace.length + 1) : dir })}
          </p>
        )}
        {error && (
          <div className="card error row small-card">
            <Icon path={mdiAlertCircleOutline} size="sm" /> {error}
          </div>
        )}
        {files.length === 0 && !error && (
          <div className="stack" style={{ gap: 8 }}>
            <p className="muted t-body-sm">{t("desktop.agents.none")}</p>
            <Button small variant="tonal" icon={mdiPlus} onClick={startNew}>
              {t("desktop.agents.new")}
            </Button>
          </div>
        )}
        <div className="list">
          {open?.path === "" && (
            <button className="list-item active">
              <Icon path={mdiRobotOutline} />
              <span className="lines">
                <span className="ellipsis">{form.name.trim() || t("desktop.agents.unnamed")}</span>
                <small className="ellipsis">{t("desktop.agents.unsaved")}</small>
              </span>
            </button>
          )}
          {files.map((f) => {
            const name = fileName(f.path, f.agent?.name);
            const agent = f.agent?.name;
            const covered = onEvals && agent ? evalsForAgent(evals, agent).length : 0;
            return (
              <div key={f.path} className={`list-item agent-row ${open?.path === f.path ? "active" : ""} ${f.problem ? "has-problem" : ""}`}>
                <button type="button" className="row-open" title={f.problem || f.path} onClick={() => show(f)}>
                  <Icon path={f.problem ? mdiAlertCircleOutline : mdiRobotOutline} className={f.problem ? "error-text" : undefined} />
                  <span className="lines">
                    <span className="ellipsis">
                      {f.agent?.displayName || name} <GradeBadge kind="agent" name={agent || name} />
                    </span>
                    <small className={`ellipsis ${f.problem ? "error-text" : ""}`}>{f.problem ? t("desktop.agents.broken") : f.agent?.description}</small>
                  </span>
                </button>
                {/* Its evals, one click away: the count opens them, none offers a draft (STU-13). */}
                {onEvals && agent && !f.problem && (
                  <span className="trailing">
                    <Button small variant="text" icon={mdiFlaskOutline} onClick={() => onEvals(agent)}>
                      {covered > 0 ? tn("desktop.agents.evals_count", covered) : t("desktop.agents.evals_none")}
                    </Button>
                  </span>
                )}
              </div>
            );
          })}
        </div>
        {externalFiles.length > 0 && (
          <section className="stack external-agents" style={{ gap: 4, marginTop: 12 }}>
            <span className="t-title-sm">{t("desktop.agents.external_title")}</span>
            <span className="t-body-sm muted">{t("desktop.agents.external_hint")}</span>
            <div className="list">
              {externalFiles.map((f) => {
                const name = fileName(f.path, f.agent?.name);
                const agent = f.agent?.name;
                return (
                  <div key={f.path} className={`list-item agent-row ${open?.path === f.path ? "active" : ""} ${f.problem ? "has-problem" : ""}`}>
                    <button type="button" className="row-open" title={f.problem || f.path} onClick={() => show(f)}>
                      <Icon path={f.problem ? mdiAlertCircleOutline : mdiRobotOutline} className={f.problem ? "error-text" : undefined} />
                      <span className="lines">
                        <span className="row wrap" style={{ gap: 6 }}>
                          <span className="ellipsis">{f.agent?.displayName || name}</span>
                          {agent && <GradeBadge kind="agent" name={agent} />}
                          <ExternalOriginBadge originRoot={f.sourceRoot} readOnly />
                        </span>
                        <small className={`ellipsis ${f.problem ? "error-text" : ""}`}>{f.problem ? t("desktop.agents.broken") : f.agent?.description}</small>
                      </span>
                    </button>
                  </div>
                );
              })}
            </div>
          </section>
        )}
        {listFooter}
      </aside>
      )}
      <section className={`split-main ${slide ? "slide-detail" : ""}`} inert={slide && open === null}>
        {slide && open !== null && (
          <div className="row slide-back">
            <IconButton icon={mdiArrowLeft} label={t("desktop.agents.back")} onClick={close} />
            <h2 className="t-headline spacer ellipsis">{form.displayName.trim() || form.name.trim() || (open.path ? fileName(open.path) : t("desktop.agents.new"))}</h2>
            {dirty && <span className="t-body-sm muted">{t("desktop.agents.unsaved")}</span>}
          </div>
        )}
        {!listed && error && (
          <div className="card error row small-card">
            <Icon path={mdiAlertCircleOutline} size="sm" /> {error}
          </div>
        )}
        {!listed && files.length === 0 && open === null && !error && (
          <div className="stack agents-empty" style={{ gap: 12 }}>
            <p className="muted">{t("desktop.agents.none")}</p>
            <Button variant="tonal" icon={mdiPlus} onClick={startNew}>
              {t("desktop.agents.new")}
            </Button>
          </div>
        )}
        {listed && !slide && open === null && files.length > 0 && <p className="muted">{t("desktop.agents.choose")}</p>}
        {open !== null && file?.problem && !file.agent && (
          <div className="worker">
            {!slide && <h2 className="t-headline">{fileName(file.path)}</h2>}
            <div className="card error stack" style={{ gap: 4 }}>
              <span className="row" style={{ gap: 6 }}>
                <Icon path={mdiAlertCircleOutline} size="sm" /> {t("desktop.agents.broken_detail")}
              </span>
              <code className="t-body-sm">{file.problem}</code>
            </div>
            <p className="t-body-sm muted">{t("desktop.agents.broken_fix", { path: file.path })}</p>
            <div className="row">
              <Button danger icon={mdiDeleteOutline} onClick={() => setDeleting(true)}>
                {t("desktop.agents.delete")}
              </Button>
            </div>
          </div>
        )}
        {open !== null && !(file?.problem && !file.agent) && (
          <div className="worker agent-form">
            {!slide && (
              <div className="row">
                <h2 className="t-headline spacer ellipsis">{form.displayName.trim() || form.name.trim() || t("desktop.agents.new")}</h2>
                {dirty && <span className="t-body-sm muted">{t("desktop.agents.unsaved")}</span>}
              </div>
            )}
            {file?.problem && (
              <div className="card error row small-card">
                <Icon path={mdiAlertCircleOutline} size="sm" /> {file.problem}
              </div>
            )}
            {readOnly && (
              <div className="card notice row small-card">
                <Icon path={mdiAlertCircleOutline} size="sm" /> {t("desktop.extdirs.external_readonly", { root: file?.sourceRoot || "" })}
              </div>
            )}
            <fieldset disabled={readOnly} className="stack" style={{ gap: 12, border: 0, padding: 0, margin: 0, minWidth: 0 }}>
            <div className="pair">
              <Field label={t("desktop.agents.display_name")}>
                {(id) => (
                  <input
                    id={id}
                    className="input"
                    value={form.displayName}
                    placeholder={t("desktop.agents.display_name_placeholder")}
                    onChange={(e) => setForm((x) => ({ ...x, displayName: e.target.value, name: named ? x.name : workerName(e.target.value) }))}
                  />
                )}
              </Field>
              <Field label={t("desktop.agents.description")} supporting={t("desktop.agents.description_hint")} error={fieldError("description")}>
                {(id) => <input id={id} className="input" value={form.description} onChange={(e) => set("description", e.target.value)} />}
              </Field>
            </div>
            <MarkdownField
              label={t("desktop.agents.prompt")}
              supporting={t("desktop.agents.prompt_hint", { placeholder: "{agency_instructions}" })}
              value={form.prompt}
              rows={8}
              placeholder={t("desktop.agents.prompt_placeholder")}
              onValue={(v) => set("prompt", v)}
              dir={workspace || context}
              workspace={scope === AgentScope.WORKSPACE ? workspace : ""}
              disabled={readOnly}
              tools={!readOnly && <DraftButton workspace={workspace || context} kind="agent" name={form.displayName || form.name} description={form.description} current={form.prompt} onUse={(text) => set("prompt", text)} disabled={!(workspace || context)} />}
            />
            <label className="row agent-switch">
              <Switch checked={form.background} label={t("desktop.agents.background")} onChange={(v) => set("background", v)} />
              <span className="t-label">{t("desktop.agents.background")}</span>
            </label>
            {onEvals && previous && (
              <div className="row agent-evals" style={{ gap: 8 }}>
                <Icon path={mdiFlaskOutline} className="muted" />
                <span className="stack spacer" style={{ gap: 0 }}>
                  <span className="t-label">{t("desktop.evals.title")}</span>
                  <span className="t-body-sm muted">
                    {evalsForAgent(evals, previous).length
                      ? evalsForAgent(evals, previous)
                          .map((e) => (e.lastRun ? t("desktop.evals.agent_eval_run", { name: e.name, status: t(`desktop.evals.status.${e.lastRun.status}`) }) : t("desktop.evals.agent_eval", { name: e.name })))
                          .join(" · ")
                      : t("desktop.evals.agent_none")}
                  </span>
                </span>
                <Button small icon={mdiFlaskOutline} onClick={() => onEvals(previous)}>
                  {evalsForAgent(evals, previous).length ? t("desktop.evals.open_evals") : t("desktop.evals.write_evals")}
                </Button>
              </div>
            )}
            <Advanced form={form} set={set} fieldError={fieldError}>
              <Field label={t("desktop.agents.name")} supporting={t("desktop.agents.name_hint")} error={fieldError("name")}>
                {(id) => (
                  <input
                    id={id}
                    className="input mono"
                    value={form.name}
                    spellCheck={false}
                    aria-invalid={!!form.name && !validAgentName(form.name.trim())}
                    onChange={(e) => {
                      setNamed(true);
                      set("name", e.target.value);
                    }}
                  />
                )}
              </Field>
              <div className="pair">
                <Field label={t("desktop.rs.model")}>
                  {(id) => (
                    <ModelInput
                      id={id}
                      value={form.defaultModel}
                      onChange={(v) => set("defaultModel", v)}
                      catalog={catalog}
                      extras={models}
                      placeholder={t("desktop.agents.model_placeholder")}
                      hint={t("desktop.agents.model_hint")}
                    />
                  )}
                </Field>
                <Field label={t("desktop.rs.agency")} supporting={withUnknown(agencies(), form.agencyLevel).find((a) => a.value === (form.agencyLevel || "high"))?.detail}>
                  {(id) => (
                    <select id={id} className="select" value={form.agencyLevel} onChange={(e) => set("agencyLevel", e.target.value)}>
                      <option value="">{t("desktop.agents.agency_default")}</option>
                      {withUnknown(agencies(), form.agencyLevel).map((a) => (
                        <option key={a.value} value={a.value}>
                          {a.label}
                        </option>
                      ))}
                    </select>
                  )}
                </Field>
              </div>
              <div className="pair">
                <Field label={t("desktop.rs.mode")} supporting={form.permissionMode ? withUnknown(modes(), form.permissionMode).find((m) => m.value === form.permissionMode)?.detail : t("desktop.agents.mode_hint")}>
                  {(id) => (
                    <select id={id} className="select" value={form.permissionMode} onChange={(e) => set("permissionMode", e.target.value)}>
                      <option value="">{t("desktop.agents.mode_default")}</option>
                      {withUnknown(modes(), form.permissionMode).map((m) => (
                        <option key={m.value} value={m.value}>
                          {m.label}
                        </option>
                      ))}
                    </select>
                  )}
                </Field>
                <Field label={t("desktop.agents.max_turns")} supporting={t("desktop.agents.max_turns_hint")} error={fieldError("maxTurns")}>
                  {(id) => <input id={id} className="input" type="number" min={0} step={1} value={form.maxTurns} placeholder={t("desktop.agents.max_turns_placeholder")} onChange={(e) => set("maxTurns", e.target.value)} />}
                </Field>
              </div>
              <div className="row wrap agent-isolation">
                <span className="t-label spacer">{t("desktop.agents.isolation")}</span>
                <Segmented
                  small
                  label={t("desktop.agents.isolation")}
                  value={form.isolation || "none"}
                  onChange={(v) => set("isolation", v === "worktree" ? "worktree" : "")}
                  options={[
                    { value: "none", label: t("desktop.agents.isolation_none") },
                    { value: "worktree", label: t("desktop.agents.isolation_worktree") },
                  ]}
                />
              </div>
              <ToolPicker offered={tools} chosen={form.tools} onChange={(v) => set("tools", v)} />
            </Advanced>
            </fieldset>
            {form.tools.length === 0 && (
              <div className="card warn row small-card" role="note">
                <Icon path={mdiAlertCircleOutline} size="sm" /> {t("desktop.agents.no_tools")}
              </div>
            )}
            {problems.length > 0 && (
              <div className="card error stack" role="alert" style={{ gap: 4 }}>
                {problems.map((p) => (
                  <span key={p} className="row t-body-sm" style={{ gap: 6 }}>
                    <Icon path={mdiAlertCircleOutline} size="sm" /> {p}
                  </span>
                ))}
              </div>
            )}
            <div className={`row wrap agent-actions ${slide ? "slide-actions" : ""}`}>{actions(open.path)}</div>
          </div>
        )}
      </section>
      </div>
      {deleting &&
        createPortal(
        <Dialog
          title={t("desktop.agents.delete_title", { name: previous || fileName(file?.path ?? "") })}
          icon={mdiDeleteOutline}
          onClose={() => setDeleting(false)}
          footer={
            <>
              <Button onClick={() => setDeleting(false)}>{t("desktop.cancel")}</Button>
              <Button variant="filled" danger onClick={() => void remove()}>
                {t("desktop.agents.delete")}
              </Button>
            </>
          }
        >
          <p>{t("desktop.agents.delete_body", { path: file?.path ?? "" })}</p>
        </Dialog>,
          document.body,
        )}
      {pending &&
        createPortal(
        <Dialog
          title={t("desktop.agents.discard_title")}
          icon={mdiUndoVariant}
          onClose={() => setPending(null)}
          footer={
            <>
              <Button onClick={() => setPending(null)}>{t("desktop.cancel")}</Button>
              <Button
                variant="filled"
                danger
                onClick={() => {
                  const go = pending;
                  setPending(null);
                  go();
                }}
              >
                {t("desktop.agents.discard")}
              </Button>
            </>
          }
        >
          <p>{t("desktop.agents.discard_body", { name: form.name.trim() || t("desktop.agents.unnamed") })}</p>
        </Dialog>,
          document.body,
        )}
    </div>
  );
}

/**
 * The tools an agent (or a skill) may use: a box for each tool offered
 * and each it already names, and a field to add one by name.
 */
export function ToolPicker({ offered, chosen, onChange }: { offered: string[]; chosen: string[]; onChange: (tools: string[]) => void }) {
  const [adding, setAdding] = useState("");
  const all = toolChoices(offered, chosen);
  const toggle = (name: string, on: boolean) => onChange(on ? [...chosen, name] : chosen.filter((x) => x !== name));
  const add = () => {
    onChange(addTools(chosen, adding));
    setAdding("");
  };
  return (
    <fieldset className="field agent-tools">
      <legend className="t-label">{t("desktop.agents.tools", { count: chosen.length })}</legend>
      {all.length > 0 && (
        <div className="agent-tool-grid">
          {all.map((name) => (
            <label key={name} className="agent-tool">
              <input type="checkbox" checked={chosen.includes(name)} onChange={(e) => toggle(name, e.target.checked)} />
              <code className="ellipsis">{name}</code>
            </label>
          ))}
        </div>
      )}
      <div className="row" style={{ gap: 8 }}>
        <input
          className="input mono"
          value={adding}
          placeholder={t("desktop.agents.tool_add_placeholder")}
          aria-label={t("desktop.agents.tool_add")}
          spellCheck={false}
          onChange={(e) => setAdding(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              add();
            }
          }}
        />
        <Button small disabled={!adding.trim()} onClick={add}>
          {t("desktop.agents.tool_add")}
        </Button>
      </div>
      <span className="t-body-sm muted">{t(offered.length ? "desktop.agents.tools_hint" : "desktop.agents.tools_hint_typed")}</span>
    </fieldset>
  );
}

/**
 * Everything beyond the name, description, instructions and background:
 * children (the file name, model, agency, mode, max turns, isolation and
 * tools), then the model settings the agent runs with, over its model's
 * own. Folded until opened; it opens itself when a field in it is wrong.
 */
function Advanced({
  form,
  set,
  fieldError,
  children,
}: {
  form: AgentForm;
  set: <K extends keyof AgentForm>(k: K, v: AgentForm[K]) => void;
  fieldError: (k: AgentField) => string | undefined;
  children: ReactNode;
}) {
  const count = advancedCount(form);
  const [open, setOpen] = useState(false);
  const wrong = (["name", "defaultModel", "maxTurns", "temperature", "topP", "maxTokens", "thinkingBudget"] as const).some((k) => fieldError(k));
  useEffect(() => {
    if (wrong) setOpen(true);
  }, [wrong]);
  const number = (k: "thinkingBudget" | "maxTokens", label: string, help: string, min: number, step: number) => (
    <Field label={label} supporting={help} error={fieldError(k)}>
      {(id) => <input id={id} className="input" type="number" min={min} step={step} value={form[k]} placeholder={t("desktop.agents.from_model")} onChange={(e) => set(k, e.target.value)} />}
    </Field>
  );
  return (
    <div className="agent-advanced">
      <button type="button" className="panel-divider agent-advanced-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
        <Icon path={open ? mdiChevronDown : mdiChevronRight} size="sm" />
        <span className="t-label">{count ? t("desktop.agents.advanced_count", { count }) : t("desktop.agents.advanced")}</span>
      </button>
      {open && (
        <div className="stack" style={{ gap: 14 }}>
          <p className="t-body-sm muted">{t("desktop.agents.advanced_hint")}</p>
          {children}
          <h3 className="t-title-sm agent-subhead">{t("desktop.agents.model_settings")}</h3>
          <p className="t-body-sm muted">{t("desktop.agents.model_settings_hint")}</p>
          <div className="pair">
            <Field label={t("desktop.rs.effort")} supporting={form.effort ? efforts().find((e) => e.value === form.effort)?.detail : t("desktop.agents.effort_hint")}>
              {(id) => (
                <select id={id} className="select" value={form.effort} onChange={(e) => set("effort", e.target.value)}>
                  <option value="">{t("desktop.agents.from_model")}</option>
                  {efforts()
                    .filter((e) => e.value)
                    .map((e) => (
                      <option key={e.value} value={e.value}>
                        {e.label}
                      </option>
                    ))}
                </select>
              )}
            </Field>
            {number("thinkingBudget", t("desktop.rs.budget"), t("desktop.rs.budget_help"), 0, 1024)}
          </div>
          <div className="pair">
            <RangeField label={t("desktop.rs.temperature")} value={form.temperature} min={0} max={2} step={0.05} error={fieldError("temperature")} onChange={(v) => set("temperature", v)} />
            <RangeField label={t("desktop.rs.top_p")} value={form.topP} min={0.01} max={1} step={0.01} error={fieldError("topP")} onChange={(v) => set("topP", v)} />
          </div>
          <div className="pair">{number("maxTokens", t("desktop.rs.max_tokens"), t("desktop.agents.max_tokens_hint"), 1, 256)}</div>
        </div>
      )}
    </div>
  );
}

/** A number set with a slider or typed; empty is the model's own, and the clear button empties it. */
function RangeField({ label, value, min, max, step, error, onChange }: { label: string; value: string; min: number; max: number; step: number; error?: string; onChange: (v: string) => void }) {
  const n = value.trim() === "" ? undefined : Number(value);
  return (
    <div className="field">
      <label className="row">
        <span className="spacer t-label">{label}</span>
        {n === undefined && <span className="muted t-body-sm">{t("desktop.agents.from_model")}</span>}
        <input className="input slider-value" type="number" min={min} max={max} step={step} value={value} onChange={(e) => onChange(e.target.value)} />
        {n !== undefined && <IconButton icon={mdiClose} label={t("desktop.agents.clear", { setting: label })} small onClick={() => onChange("")} />}
      </label>
      <input type="range" aria-label={label} min={min} max={max} step={step} value={n !== undefined && Number.isFinite(n) ? n : min} className={n === undefined ? "unset" : ""} onChange={(e) => onChange(e.target.value)} />
      {error && <span className="t-body-sm error-text">{error}</span>}
    </div>
  );
}
