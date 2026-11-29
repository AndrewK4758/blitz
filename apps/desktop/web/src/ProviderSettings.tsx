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

import { OrgUsageCard } from "./OrgUsage";
import { useCallback, useEffect, useState, type KeyboardEvent } from "react";
import { mdiAlertCircleOutline, mdiCheckCircleOutline, mdiLoading, mdiMinusCircleOutline, mdiLockOutline, mdiOpenInNew } from "@mdi/js";
import { config } from "./api";
import { openURL } from "./desktop";
import { message } from "./errors";
import { configChanged, configChangedEvent } from "./events";
import { KeySource, type ConfigChange, type DescribeConfigResponse, type EnterpriseState, type ListedModel, type ListModelsResponse, type ProviderConfig, type SignInStatus } from "./gen/blitz/v1/config_pb";
import { modelDetail, providerName } from "./ModelMenu";
import { language, t, tn } from "./i18n";
import { checkModelRef } from "./models";
import { ModelInput, refreshModelCatalog, useModelCatalog } from "./ModelInput";
import { Button, Chip, Icon, MultiSelect, Segmented, useSnackbar } from "@blitz/webui";
import { keyPages, listedProviders, noProviderReady, providerState, type OllamaProbe, type ProviderFacts, type ProviderState } from "./providerStatus";
import { useAdvanced } from "./state";
import { showsSignIn } from "./simpleMode";
import { SignInPanel } from "./SignInPanel";
import { signInProvider } from "./signin";
import { apiFormProblems, fromApiForm, sameApiForm, toApiForm, type ApiForm } from "./apiForm";
import { ApiProviderForm } from "./ApiProviderForm";

/** The providers that take API keys. */
const keyed3 = ["gemini", "anthropic", "openai"];
/** The providers that list their models, activated rather than used (spec_061 MOD-40, MOD-42). */
const menuProviders = ["gemini", "anthropic", "openai", "ollama"];
const providerNames: Record<string, string> = { gemini: "Gemini", anthropic: "Anthropic", openai: "OpenAI", ollama: "Ollama", antigravity: "Google Antigravity", "claude-acp": "Claude Code (ACP)" };
/** A provider's name in the list (the api provider's is a description: a custom gateway). */
const nameOf = (p: string) => (p === "api" ? t("desktop.keys.provider.api") : (providerNames[p] ?? p));

const sourceKeys: Record<KeySource, string> = {
  [KeySource.UNSPECIFIED]: "none",
  [KeySource.NONE]: "none",
  [KeySource.KEYCHAIN]: "keychain",
  [KeySource.PLAIN]: "plain",
  [KeySource.OBFUSCATED]: "obfuscated",
  [KeySource.ENVIRONMENT]: "environment",
  [KeySource.INHERITED]: "inherited",
};

/** The key is written in this scope's file (so it can be removed here). */
const inFile = (p: ProviderConfig) => p.keySource === KeySource.KEYCHAIN || p.keySource === KeySource.PLAIN || p.keySource === KeySource.OBFUSCATED;

/** Where a provider's key comes from, when it has one. */
const hasKey = (p?: ProviderConfig) => !!p && !p.keyMissing && p.keySource !== KeySource.NONE && p.keySource !== KeySource.UNSPECIFIED;

/**
 * The sign-ins each provider takes besides an API key (config's
 * authMethods): Google Cloud ADC, and an account (OAuth). OpenAI and
 * Ollama take a key only.
 */
const authMethods: Record<string, string[]> = { gemini: ["adc", "oauth"], anthropic: ["oauth", "adc"] };

/** A sign-in method's name: an account's says whose (Google, Anthropic). */
const methodLabel = (provider: string, m: string) => t(m === "oauth" ? `desktop.keys.auth.oauth.${provider}` : `desktop.keys.auth.${m}`);

/** Whether a method signs in on Vertex AI (a project and location). */
const onVertex = (provider: string, m: string) => m === "adc" || (m === "oauth" && provider === "gemini");

/** Logical provider tabs for reduced complexity on screen. */
export type ProviderTab = "general" | "google" | "anthropic" | "openai" | "ollama" | "org";

/**
 * What the form saves as one change: the provider, the default model, and
 * how the provider signs in: an API key (a new one, or "" to keep the
 * current one), Google Cloud's ADC (a project and location) or an ant
 * OAuth profile; for the api provider, its endpoint, headers and script.
 */
interface Choice {
  provider: string;
  model: string;
  method: string;
  key: string;
  projectId: string;
  location: string;
  profile: string;
  api: ApiForm;
}

/**
 * The provider the scope uses: its own, else, globally, Gemini (the
 * default); a workspace with none follows the global settings ("").
 */
const effectiveProvider = (provider: string, workspace: string) => provider || (workspace ? "" : "gemini");

/** The model saved for provider: its own, or, for the one in use, a scope-wide one over it. */
const savedModel = (d: DescribeConfigResponse, provider: string, inUse: boolean) => (inUse && d.defaultModel) || d.models[provider] || "";

/** The choice as saved in the scope, for provider (the one in use unless model is given). */
function savedChoice(d: DescribeConfigResponse, provider: string, model = savedModel(d, provider, true)): Choice {
  const p = d.providers.find((x) => x.name === provider);
  return { provider, model, method: p?.auth || "api_key", key: "", projectId: p?.projectId ?? "", location: p?.location ?? "", profile: p?.profile ?? "", api: toApiForm(d.api) };
}

const sameChoice = (a: Choice, b: Choice) =>
  a.provider === b.provider &&
  a.model.trim() === b.model.trim() &&
  a.method === b.method &&
  a.key.trim() === "" &&
  a.projectId.trim() === b.projectId &&
  a.location.trim() === b.location &&
  a.profile.trim() === b.profile &&
  (a.provider !== "api" || sameApiForm(a.api, b.api));

/**
 * What the providers' list needs besides DescribeConfig: the sign-ins on
 * the machine running the service (GetSignIn) and whether Ollama answers
 * there, each asked once per scope (again when asked to: after a change).
 */
function useProviderFacts(workspace: string, desc: DescribeConfigResponse | undefined): [ProviderFacts | undefined, () => void] {
  const [signIns, setSignIns] = useState<Record<string, SignInStatus | undefined>>({});
  const [ollama, setOllama] = useState<OllamaProbe>();
  const [n, setN] = useState(0);
  useEffect(() => {
    let live = true;
    config.getSignIn({ workspace }).then(
      (r) => live && setSignIns(Object.fromEntries(r.statuses.map((x) => [x.provider, x]))),
      () => live && setSignIns({ google: undefined, anthropic: undefined }),
    );
    config.listModels({ workspace, providers: ["ollama"] }).then(
      (r) => {
        const o = r.providers.find((x) => x.provider === "ollama");
        if (live) setOllama({ running: !!o && !o.error, models: o?.ids.length ?? 0 });
      },
      () => live && setOllama({ running: false, models: 0 }),
    );
    return () => {
      live = false;
    };
  }, [workspace, n]);
  const refresh = useCallback(() => setN((x) => x + 1), []);
  return [desc && { desc, signIns, ollama }, refresh];
}

/** The outcome of trying a pasted key (CheckApiKey), for the key it was tried with. */
interface KeyCheck {
  key: string;
  busy: boolean;
  works?: boolean;
  error?: string;
  models?: number;
}

/**
 * Tries the key in the form a moment after it stops changing, so the
 * form says whether it works before it's saved.
 */
function useKeyCheck(workspace: string, provider: string, method: string, typed: string): KeyCheck | undefined {
  const [check, setCheck] = useState<KeyCheck>();
  useEffect(() => {
    const key = typed.trim();
    if (!key || method !== "api_key" || !keyed3.includes(provider)) {
      setCheck(undefined);
      return;
    }
    setCheck({ key, busy: true });
    const done = (c: KeyCheck) => setCheck((was) => (was?.key === key ? c : was));
    const id = setTimeout(() => {
      config.checkApiKey({ workspace, provider, key }).then(
        (r) => done({ key, busy: false, works: r.works, error: r.error, models: r.models.length }),
        (e) => done({ key, busy: false, works: false, error: message(e) }),
      );
    }, keyCheckDelay);
    return () => clearTimeout(id);
  }, [workspace, provider, method, typed]);
  return check;
}

/** How long after the last keystroke a pasted or typed key is tried (ms). */
const keyCheckDelay = 500;

/**
 * Maps a provider to its logical settings tab.
 */
function tabForProvider(p: string): ProviderTab {
  switch (p) {
    case "gemini":
    case "antigravity":
      return "google";
    case "anthropic":
    case "claude-acp":
      return "anthropic";
    case "openai":
      return "openai";
    case "ollama":
      return "ollama";
    case "api":
      return "org";
    default:
      return "general";
  }
}

/**
 * A scope's provider and its sign-in with logical groupings for General,
 * Google (Gemini & Antigravity), Anthropic, OpenAI, Ollama, and Organization.
 */
export function ProviderSettings({ workspace, compact }: { workspace: string; compact?: boolean }) {
  const snack = useSnackbar();
  const advanced = useAdvanced();
  const [tab, setTab] = useState<ProviderTab>("general");
  const [googleSubTab, setGoogleSubTab] = useState<"gemini" | "antigravity">("gemini");
  const [anthropicSubTab, setAnthropicSubTab] = useState<"api" | "acp">("api");
  const [desc, setDesc] = useState<DescribeConfigResponse>();
  const [error, setError] = useState("");
  const [modelError, setModelError] = useState("");
  const [busy, setBusy] = useState(false);
  const [choice, setChoice] = useState<Choice>({ provider: "", model: "", method: "api_key", key: "", projectId: "", location: "", profile: "", api: toApiForm() });

  // Antigravity settings state
  const [agPath, setAgPath] = useState("agy");
  const [agTransport, setAgTransport] = useState("stdio");
  const [agSocket, setAgSocket] = useState("");
  const [claudePath, setClaudePath] = useState("claude");
  const [claudeTransport, setClaudeTransport] = useState("stdio");
  const [claudeSocket, setClaudeSocket] = useState("");

  // The chosen provider's own models: the field never offers another's.
  const catalog = useModelCatalog(workspace, choice.provider);
  const [facts, refreshFacts] = useProviderFacts(workspace, desc);
  const keyCheck = useKeyCheck(workspace, choice.provider, choice.method, choice.key);
  // Connected to an organization, its models are the models (spec_053 EN-20).
  const [org, setOrg] = useState<EnterpriseState | null>(null);
  useEffect(() => {
    config.getEnterprise({ check: false }).then(
      (r) => setOrg(r.state ?? null),
      () => setOrg(null),
    );
  }, [workspace]);

  // Reads the scope; fresh also starts the choice over from what's saved.
  const load = useCallback(
    async (fresh?: boolean) => {
      try {
        const d = await config.describeConfig({ workspace });
        setDesc(d);
        if (fresh) setChoice(savedChoice(d, effectiveProvider(d.provider, workspace)));
        setError("");
      } catch (e) {
        setError(message(e));
      }
    },
    [workspace],
  );
  useEffect(() => {
    load(true);
  }, [load]);

  // Runs one change, reloads, and tells the workspaces.
  const act = async (f: () => Promise<{ change?: ConfigChange }>, done?: string, fresh?: boolean) => {
    setBusy(true);
    setError("");
    try {
      const { change } = await f();
      setModelError(change?.modelError ?? "");
      if (done && !change?.modelError) snack(done);
      refreshModelCatalog(workspace);
      configChanged({ dir: workspace });
      refreshFacts();
      await load(fresh);
      return true;
    } catch (e) {
      setError(message(e));
      return false;
    } finally {
      setBusy(false);
    }
  };

  if (!desc) return <p className="muted">{error || t("desktop.checking")}</p>;
  const orgModels = org?.url ? <OrganizationModels workspace={workspace} org={org} desc={desc} onSaved={() => void load()} /> : null;
  const allowedOwn = org?.url ? org.ownProviders : null;
  const shownProviders = allowedOwn ? listedProviders.filter((p) => allowedOwn.some((o) => o.provider === p)) : listedProviders;

  const keyed = desc.providers.find((p) => p.name === choice.provider);
  const others = authMethods[choice.provider] ?? [];
  const saved = savedChoice(desc, effectiveProvider(desc.provider, workspace));
  const dirty = !sameChoice(choice, saved);
  const modelCheck = checkModelRef(choice.model, catalog, choice.provider || desc.provider);
  const isAPI = choice.provider === "api";
  const apiProblems = isAPI ? apiFormProblems(choice.api) : [];
  const apiTouched = isAPI && !sameApiForm(choice.api, saved.api);
  const blocked = !!modelCheck.error || apiProblems.length > 0;
  const listsModels = menuProviders.includes(choice.provider);

  const save = () =>
    dirty &&
    !busy &&
    !blocked &&
    act(
      () =>
        config.setProvider({
          workspace,
          provider: choice.provider,
          keepDefault: listsModels,
          defaultModel: listsModels ? "" : modelCheck.value,
          key: choice.method === "api_key" ? choice.key.trim() : "",
          auth: others.length ? { method: choice.method, projectId: choice.projectId.trim(), location: choice.location.trim(), profile: choice.profile.trim() } : undefined,
          api: isAPI ? fromApiForm(choice.api) : undefined,
        }),
      t("desktop.keys.provider_saved"),
      true,
    );

  const pick = (p: string, method?: string) => {
    if (busy) return;
    setChoice({ ...savedChoice(desc, p, savedModel(desc, p, p === saved.provider)), ...(method ? { method } : {}) });
    const targetTab = tabForProvider(p);
    setTab(targetTab);
    if (targetTab === "google") {
      setGoogleSubTab(p === "antigravity" ? "antigravity" : "gemini");
    } else if (targetTab === "anthropic") {
      setAnthropicSubTab(p === "claude-acp" ? "acp" : "api");
    }
  };

  const use = (p: string) =>
    act(() => config.setProvider({ workspace, provider: p, defaultModel: desc.models[p] ?? "" }), p ? t("desktop.keys.now_using", { provider: nameOf(p) }) : t("desktop.keys.now_global"), true);

  const ready = (p: string) => !!facts && providerState(p, facts).ready;
  const isActive = (p: string) => (desc.activeProviders.length ? desc.activeProviders.includes(p) : ready(p));
  const defaultProvider = effectiveProvider(desc.provider, workspace);
  const setActive = (p: string, on: boolean) => {
    if (!on && p === defaultProvider) {
      snack(t("desktop.keys.default_is_theirs", { provider: nameOf(p) }), { error: true });
      return;
    }
    const base = desc.activeProviders.length ? desc.activeProviders : listedProviders.filter((x) => ready(x) && menuProviders.includes(x));
    const next = on ? [...new Set([...base, p])] : base.filter((x) => x !== p);
    void act(() => config.setConfigValue({ workspace, key: "llm.providers", value: next.join(",") }), t(on ? "desktop.keys.activated" : "desktop.keys.deactivated", { provider: nameOf(p) }));
  };

  const isAntigravityActive = saved.provider === "antigravity" || desc.activeProviders.includes("antigravity");
  const disableAntigravity = async () => {
    await act(async () => {
      if (saved.provider === "antigravity") {
        await config.setProvider({
          workspace,
          provider: "gemini",
          defaultModel: desc.models["gemini"] ?? "",
        });
      }
      if (desc.activeProviders.includes("antigravity")) {
        const next = desc.activeProviders.filter((x) => x !== "antigravity");
        await config.setConfigValue({ workspace, key: "llm.providers", value: next.join(",") });
      }
      return { change: undefined };
    }, t("desktop.keys.deactivated", { provider: nameOf("antigravity") }), true);
    pick("gemini");
  };

  const saveAntigravity = async (asActive = false) => {
    await act(async () => {
      if (asActive) {
        await config.setProvider({
          workspace,
          provider: "antigravity",
          defaultModel: choice.provider === "antigravity" && choice.model ? choice.model : desc.models["antigravity"] || "default",
        });
      } else if (choice.provider === "antigravity" && choice.model) {
        await config.setConfigValue({ workspace, key: "llm.antigravity.model", value: choice.model.trim() });
      }
      if (agPath && agPath !== "agy") {
        await config.setConfigValue({ workspace, key: "llm.antigravity.path", value: agPath.trim() });
      }
      if (agTransport) {
        await config.setConfigValue({ workspace, key: "llm.antigravity.transport", value: agTransport });
      }
      if (agSocket) {
        await config.setConfigValue({ workspace, key: "llm.antigravity.socket_path", value: agSocket.trim() });
      }
      return { change: undefined };
    }, t("desktop.keys.provider_saved"), true);
  };

  const isClaudeACPActive = saved.provider === "claude-acp" || desc.activeProviders.includes("claude-acp");
  const disableClaudeACP = async () => {
    await act(async () => {
      if (saved.provider === "claude-acp") {
        await config.setProvider({
          workspace,
          provider: "anthropic",
          defaultModel: desc.models["anthropic"] ?? "",
        });
      }
      if (desc.activeProviders.includes("claude-acp")) {
        const next = desc.activeProviders.filter((x) => x !== "claude-acp");
        await config.setConfigValue({ workspace, key: "llm.providers", value: next.join(",") });
      }
      return { change: undefined };
    }, t("desktop.keys.deactivated", { provider: nameOf("claude-acp") }), true);
    pick("anthropic");
  };

  const saveClaudeACP = async (asActive = false) => {
    await act(async () => {
      if (asActive) {
        await config.setProvider({
          workspace,
          provider: "claude-acp",
          defaultModel: choice.provider === "claude-acp" && choice.model ? choice.model : desc.models["claude-acp"] || "claude-sonnet-4-6",
        });
      } else if (choice.provider === "claude-acp" && choice.model) {
        await config.setConfigValue({ workspace, key: "llm.claude_acp.model", value: choice.model.trim() });
      }
      if (claudePath && claudePath !== "claude") {
        await config.setConfigValue({ workspace, key: "llm.claude_acp.path", value: claudePath.trim() });
      }
      if (claudeTransport) {
        await config.setConfigValue({ workspace, key: "llm.claude_acp.transport", value: claudeTransport });
      }
      if (claudeSocket) {
        await config.setConfigValue({ workspace, key: "llm.claude_acp.socket_path", value: claudeSocket.trim() });
      }
      return { change: undefined };
    }, t("desktop.keys.provider_saved"), true);
  };

  const onEnter = (e: KeyboardEvent) => e.key === "Enter" && save();
  const set = (field: keyof Choice) => (e: { target: { value: string } }) => setChoice({ ...choice, [field]: e.target.value });
  const text = (field: "projectId" | "location" | "profile", label: string, placeholder: string) => (
    <label className="field">
      <span className="t-label">{t(label)}</span>
      <input className="input mono" value={choice[field]} placeholder={t(placeholder)} spellCheck={false} disabled={busy} onChange={set(field)} onKeyDown={onEnter} />
    </label>
  );
  const signIn = showsSignIn(advanced, choice.method);

  const providerTabs = [
    { value: "general" as const, label: t("desktop.keys.tabs.general") },
    { value: "google" as const, label: t("desktop.keys.tabs.google") },
    { value: "anthropic" as const, label: t("desktop.keys.tabs.anthropic") },
    { value: "openai" as const, label: t("desktop.keys.tabs.openai") },
    { value: "ollama" as const, label: t("desktop.keys.tabs.ollama") },
    { value: "org" as const, label: t("desktop.keys.tabs.org") },
  ];

  return (
    <div className="stack provider-settings" style={{ gap: 12 }}>
      <Segmented<ProviderTab>
        label={t("desktop.keys.provider")}
        value={tab}
        onChange={(nextTab) => {
          setTab(nextTab);
          if (nextTab === "google" && choice.provider !== "gemini" && choice.provider !== "antigravity") {
            setGoogleSubTab("gemini");
            pick("gemini");
          } else if (nextTab === "anthropic" && choice.provider !== "anthropic" && choice.provider !== "claude-acp") {
            setAnthropicSubTab("api");
            pick("anthropic");
          } else if (nextTab === "openai" && choice.provider !== "openai") pick("openai");
          else if (nextTab === "ollama" && choice.provider !== "ollama") pick("ollama");
          else if (nextTab === "org" && choice.provider !== "api") pick("api");
        }}
        options={providerTabs}
      />

      {/* GENERAL TAB */}
      {tab === "general" && (
        <div className="stack" style={{ gap: 12 }}>
          <p className="t-body-sm muted">
            <Icon path={mdiLockOutline} size="sm" /> {t(workspace ? "desktop.keys.intro_workspace" : "desktop.keys.intro", { store: desc.secretStore })}
          </p>
          {!allowedOwn && <DefaultModel workspace={workspace} desc={desc} busy={busy} act={act} />}
          <div className="list provider-list" role="radiogroup" aria-label={t("desktop.keys.provider")}>
            {workspace && (
              <ProviderRow
                name={t("desktop.keys.use_global")}
                state={{ key: "global", tone: "none", ready: true }}
                selected={choice.provider === ""}
                inUse={saved.provider === ""}
                busy={busy}
                onSelect={() => pick("")}
                onUse={() => use("")}
              />
            )}
            {shownProviders.map((p) => (
              <ProviderRow
                key={p}
                name={nameOf(p)}
                state={facts ? providerState(p, facts) : { key: "checking", tone: "checking", ready: false }}
                selected={choice.provider === p}
                inUse={menuProviders.includes(p) ? isActive(p) : saved.provider === p}
                active={menuProviders.includes(p)}
                busy={busy}
                onSelect={() => pick(p)}
                onUse={() => (menuProviders.includes(p) ? setActive(p, true) : use(p))}
                onDeactivate={
                  menuProviders.includes(p)
                    ? () => setActive(p, false)
                    : p === "antigravity" && isAntigravityActive
                    ? disableAntigravity
                    : p === "claude-acp" && isClaudeACPActive
                    ? disableClaudeACP
                    : undefined
                }
                onSetUp={(method) => pick(p, method)}
              />
            ))}
          </div>
        </div>
      )}

      {/* GOOGLE TAB (Gemini & Antigravity) */}
      {tab === "google" && (
        <div className="stack" style={{ gap: 12 }}>
          <Segmented<"gemini" | "antigravity">
            small
            label={t("desktop.keys.provider")}
            value={googleSubTab}
            onChange={(sub) => {
              setGoogleSubTab(sub);
              pick(sub);
            }}
            options={[
              { value: "gemini", label: nameOf("gemini") },
              { value: "antigravity", label: t("desktop.keys.antigravity_title") },
            ]}
          />

          {/* Gemini Card */}
          {googleSubTab === "gemini" && (
            <section className={`card provider-choice ${compact ? "compact" : ""}`}>
              <div className="row" style={{ gap: 8, alignItems: "center" }}>
                <span className="t-title-sm spacer">{nameOf("gemini")}</span>
                {saved.provider === "gemini" ? (
                  <Chip className="static" selected icon={mdiCheckCircleOutline}>
                    {t(menuProviders.includes("gemini") ? "desktop.keys.active" : "desktop.keys.in_use")}
                  </Chip>
                ) : (
                  <Button small variant="tonal" disabled={busy} onClick={() => use("gemini")}>
                    {t("desktop.keys.use")}
                  </Button>
                )}
                {keyPages["gemini"] && choice.method === "api_key" && !hasKey(desc.providers.find((p) => p.name === "gemini")) && (
                  <Button small icon={mdiOpenInNew} onClick={() => void openURL(keyPages["gemini"])}>
                    {t("desktop.keys.get_key")}
                  </Button>
                )}
              </div>
              {choice.provider === "gemini" && (
                <>
                  <MenuModels workspace={workspace} provider="gemini" desc={desc} busy={busy} act={act} />
                  {keyed && others.length > 0 && signIn && (
                    <div className="field">
                      <span className="t-label">{t("desktop.keys.sign_in")}</span>
                      <Segmented
                        small
                        label={t("desktop.keys.sign_in")}
                        value={choice.method}
                        options={["api_key", ...others].map((m) => ({ value: m, label: methodLabel("gemini", m) }))}
                        onChange={(method) => !busy && setChoice({ ...choice, method })}
                      />
                    </div>
                  )}
                  {keyed && onVertex("gemini", choice.method) && (
                    <div className="pair even">
                      {text("projectId", "desktop.keys.project", "desktop.keys.project_placeholder")}
                      {text("location", "desktop.keys.location", "desktop.keys.location_placeholder")}
                    </div>
                  )}
                  {keyed && choice.method === "api_key" && (
                    <label className="field single">
                      <span className="t-label">{t("desktop.keys.key_label", { provider: "Gemini" })}</span>
                      <input
                        className="input mono"
                        type="password"
                        autoComplete="off"
                        spellCheck={false}
                        value={choice.key}
                        placeholder={t(hasKey(keyed) ? "desktop.keys.key_keep" : "desktop.keys.key_placeholder")}
                        disabled={busy}
                        onChange={set("key")}
                        onKeyDown={onEnter}
                      />
                      {keyCheck && <KeyCheckLine check={keyCheck} />}
                    </label>
                  )}
                  {keyed && choice.method !== "api_key" && (
                    <SignInPanel workspace={workspace} provider={signInProvider(choice.method, "gemini")} profile={choice.method === "oauth" ? choice.profile : ""} />
                  )}
                  {keyed && choice.method === "api_key" && <KeyStatus workspace={workspace} p={keyed} busy={busy} act={act} />}
                  <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
                    <Button small disabled={!dirty || busy} onClick={() => setChoice(saved)}>
                      {t("desktop.file.revert")}
                    </Button>
                    <Button small variant="filled" disabled={!dirty || busy || blocked} onClick={save}>
                      {t("desktop.keys.save")}
                    </Button>
                  </div>
                </>
              )}
            </section>
          )}

          {/* Antigravity Card */}
          {googleSubTab === "antigravity" && (
            <section className={`card provider-choice ${compact ? "compact" : ""}`}>
              <div className="row" style={{ gap: 8, alignItems: "center" }}>
                <span className="t-title-sm spacer">{t("desktop.keys.antigravity_title")}</span>
                <Chip className="static" selected icon={mdiCheckCircleOutline}>
                  {t("desktop.keys.antigravity_license_tag")}
                </Chip>
                {isAntigravityActive ? (
                  <>
                    <Chip className="static" selected icon={mdiCheckCircleOutline}>
                      {t(saved.provider === "antigravity" ? "desktop.keys.in_use" : "desktop.keys.active")}
                    </Chip>
                    <Button small variant="text" disabled={busy} onClick={disableAntigravity}>
                      {t("desktop.keys.deactivate")}
                    </Button>
                  </>
                ) : (
                  <Button small variant="tonal" disabled={busy} onClick={() => saveAntigravity(true)}>
                    {t("desktop.keys.use")}
                  </Button>
                )}
              </div>
              <p className="t-body-sm muted">{t("desktop.keys.antigravity_desc")}</p>
              <label className="field single">
                <span className="t-label">{t("desktop.keys.default_model")}</span>
                <ModelInput
                  value={choice.provider === "antigravity" ? choice.model : desc.models["antigravity"] || "default"}
                  onChange={(model) => setChoice((c) => ({ ...c, provider: "antigravity", model }))}
                  catalog={catalog}
                  provider="antigravity"
                  placeholder={t("desktop.keys.model_placeholder")}
                  disabled={busy}
                  onKeyDown={onEnter}
                />
              </label>
              <label className="field single">
                <span className="t-label">{t("desktop.keys.antigravity_path")}</span>
                <input className="input mono" value={agPath} placeholder={t("desktop.keys.antigravity_path_placeholder")} disabled={busy} onChange={(e) => setAgPath(e.target.value)} />
              </label>
              <div className="field single">
                <span className="t-label">{t("desktop.keys.antigravity_transport")}</span>
                <select className="select" value={agTransport} disabled={busy} onChange={(e) => setAgTransport(e.target.value)}>
                  <option value="stdio">{t("desktop.keys.antigravity_transport_stdio")}</option>
                  <option value="socket">{t("desktop.keys.antigravity_transport_socket")}</option>
                </select>
              </div>
              {agTransport === "socket" && (
                <label className="field single">
                  <span className="t-label">{t("desktop.keys.antigravity_socket")}</span>
                  <input className="input mono" value={agSocket} placeholder={t("desktop.keys.antigravity_socket_placeholder")} disabled={busy} onChange={(e) => setAgSocket(e.target.value)} />
                </label>
              )}
              <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
                <Button small variant="filled" disabled={busy} onClick={() => saveAntigravity(saved.provider === "antigravity")}>
                  {t("desktop.keys.save")}
                </Button>
              </div>
            </section>
          )}
        </div>
      )}

      {/* ANTHROPIC TAB */}
      {tab === "anthropic" && (
        <div className="stack" style={{ gap: 12 }}>
          <Segmented<"api" | "acp">
            small
            label={t("desktop.keys.provider")}
            value={anthropicSubTab}
            onChange={(sub) => {
              setAnthropicSubTab(sub);
              pick(sub === "api" ? "anthropic" : "claude-acp");
            }}
            options={[
              { value: "api", label: t("desktop.keys.anthropic_api_title") },
              { value: "acp", label: t("desktop.keys.claude_acp_title") },
            ]}
          />

          {/* Claude API Card */}
          {anthropicSubTab === "api" && (
            <section className={`card provider-choice ${compact ? "compact" : ""}`}>
              <div className="row" style={{ gap: 8, alignItems: "center" }}>
                <span className="t-title-sm spacer">{nameOf("anthropic")}</span>
                {saved.provider === "anthropic" ? (
                  <Chip className="static" selected icon={mdiCheckCircleOutline}>
                    {t(menuProviders.includes("anthropic") ? "desktop.keys.active" : "desktop.keys.in_use")}
                  </Chip>
                ) : (
                  <Button small variant="tonal" disabled={busy} onClick={() => use("anthropic")}>
                    {t("desktop.keys.use")}
                  </Button>
                )}
                {keyPages["anthropic"] && choice.method === "api_key" && !hasKey(desc.providers.find((p) => p.name === "anthropic")) && (
                  <Button small icon={mdiOpenInNew} onClick={() => void openURL(keyPages["anthropic"])}>
                    {t("desktop.keys.get_key")}
                  </Button>
                )}
              </div>
              <MenuModels workspace={workspace} provider="anthropic" desc={desc} busy={busy} act={act} />
              {keyed && others.length > 0 && signIn && (
                <div className="field">
                  <span className="t-label">{t("desktop.keys.sign_in")}</span>
                  <Segmented
                    small
                    label={t("desktop.keys.sign_in")}
                    value={choice.method}
                    options={["api_key", ...others].map((m) => ({ value: m, label: methodLabel("anthropic", m) }))}
                    onChange={(method) => !busy && setChoice({ ...choice, method })}
                  />
                </div>
              )}
              {keyed && onVertex("anthropic", choice.method) && (
                <div className="pair even">
                  {text("projectId", "desktop.keys.project", "desktop.keys.project_placeholder")}
                  {text("location", "desktop.keys.location", "desktop.keys.location_placeholder")}
                </div>
              )}
              {keyed && choice.method === "oauth" && <div className="single">{text("profile", "desktop.keys.profile", "desktop.keys.profile_placeholder")}</div>}
              {keyed && choice.method === "api_key" && (
                <label className="field single">
                  <span className="t-label">{t("desktop.keys.key_label", { provider: "Anthropic" })}</span>
                  <input
                    className="input mono"
                    type="password"
                    autoComplete="off"
                    spellCheck={false}
                    value={choice.key}
                    placeholder={t(hasKey(keyed) ? "desktop.keys.key_keep" : "desktop.keys.key_placeholder")}
                    disabled={busy}
                    onChange={set("key")}
                    onKeyDown={onEnter}
                  />
                  {keyCheck && <KeyCheckLine check={keyCheck} />}
                </label>
              )}
              {keyed && choice.method !== "api_key" && (
                <SignInPanel workspace={workspace} provider={signInProvider(choice.method, "anthropic")} profile={choice.method === "oauth" ? choice.profile : ""} />
              )}
              {keyed && choice.method === "api_key" && <KeyStatus workspace={workspace} p={keyed} busy={busy} act={act} />}
              {keyed && !compact && advanced && <BaseURL workspace={workspace} p={keyed} busy={busy} act={act} />}
              <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
                <Button small disabled={!dirty || busy} onClick={() => setChoice(saved)}>
                  {t("desktop.file.revert")}
                </Button>
                <Button small variant="filled" disabled={!dirty || busy || blocked} onClick={save}>
                  {t("desktop.keys.save")}
                </Button>
              </div>
            </section>
          )}

          {/* Claude Code (ACP) Card */}
          {anthropicSubTab === "acp" && (
            <section className={`card provider-choice ${compact ? "compact" : ""}`}>
              <div className="row" style={{ gap: 8, alignItems: "center" }}>
                <span className="t-title-sm spacer">{t("desktop.keys.claude_acp_title")}</span>
                <Chip className="static" selected icon={mdiCheckCircleOutline}>
                  {t("desktop.keys.claude_acp_license_tag")}
                </Chip>
                {isClaudeACPActive ? (
                  <>
                    <Chip className="static" selected icon={mdiCheckCircleOutline}>
                      {t(saved.provider === "claude-acp" ? "desktop.keys.in_use" : "desktop.keys.active")}
                    </Chip>
                    <Button small variant="text" disabled={busy} onClick={disableClaudeACP}>
                      {t("desktop.keys.deactivate")}
                    </Button>
                  </>
                ) : (
                  <Button small variant="tonal" disabled={busy} onClick={() => saveClaudeACP(true)}>
                    {t("desktop.keys.use")}
                  </Button>
                )}
              </div>
              <p className="t-body-sm muted">{t("desktop.keys.claude_acp_desc")}</p>
              <label className="field single">
                <span className="t-label">{t("desktop.keys.default_model")}</span>
                <ModelInput
                  value={choice.provider === "claude-acp" ? choice.model : desc.models["claude-acp"] || "claude-sonnet-4-6"}
                  onChange={(model) => setChoice((c) => ({ ...c, provider: "claude-acp", model }))}
                  catalog={catalog}
                  provider="claude-acp"
                  placeholder={t("desktop.keys.model_placeholder")}
                  disabled={busy}
                  onKeyDown={onEnter}
                />
              </label>
              <label className="field single">
                <span className="t-label">{t("desktop.keys.claude_acp_path")}</span>
                <input className="input mono" value={claudePath} placeholder={t("desktop.keys.claude_acp_path_placeholder")} disabled={busy} onChange={(e) => setClaudePath(e.target.value)} />
              </label>
              <div className="field single">
                <span className="t-label">{t("desktop.keys.claude_acp_transport")}</span>
                <select className="select" value={claudeTransport} disabled={busy} onChange={(e) => setClaudeTransport(e.target.value)}>
                  <option value="stdio">{t("desktop.keys.claude_acp_transport_stdio")}</option>
                  <option value="socket">{t("desktop.keys.claude_acp_transport_socket")}</option>
                </select>
              </div>
              {claudeTransport === "socket" && (
                <label className="field single">
                  <span className="t-label">{t("desktop.keys.claude_acp_socket")}</span>
                  <input className="input mono" value={claudeSocket} placeholder={t("desktop.keys.claude_acp_socket_placeholder")} disabled={busy} onChange={(e) => setClaudeSocket(e.target.value)} />
                </label>
              )}
              <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
                <Button small variant="filled" disabled={busy} onClick={() => saveClaudeACP(saved.provider === "claude-acp")}>
                  {t("desktop.keys.save")}
                </Button>
              </div>
            </section>
          )}
        </div>
      )}

      {/* OPENAI TAB */}
      {tab === "openai" && (
        <section className={`card provider-choice ${compact ? "compact" : ""}`}>
          <div className="row" style={{ gap: 8, alignItems: "center" }}>
            <span className="t-title-sm spacer">{nameOf("openai")}</span>
            {saved.provider === "openai" ? (
              <Chip className="static" selected icon={mdiCheckCircleOutline}>
                {t(menuProviders.includes("openai") ? "desktop.keys.active" : "desktop.keys.in_use")}
              </Chip>
            ) : (
              <Button small variant="tonal" disabled={busy} onClick={() => use("openai")}>
                {t("desktop.keys.use")}
              </Button>
            )}
            {keyPages["openai"] && !hasKey(desc.providers.find((p) => p.name === "openai")) && (
              <Button small icon={mdiOpenInNew} onClick={() => void openURL(keyPages["openai"])}>
                {t("desktop.keys.get_key")}
              </Button>
            )}
          </div>
          <MenuModels workspace={workspace} provider="openai" desc={desc} busy={busy} act={act} />
          {keyed && (
            <label className="field single">
              <span className="t-label">{t("desktop.keys.key_label", { provider: "OpenAI" })}</span>
              <input
                className="input mono"
                type="password"
                autoComplete="off"
                spellCheck={false}
                value={choice.key}
                placeholder={t(hasKey(keyed) ? "desktop.keys.key_keep" : "desktop.keys.key_placeholder")}
                disabled={busy}
                onChange={set("key")}
                onKeyDown={onEnter}
              />
              {keyCheck && <KeyCheckLine check={keyCheck} />}
            </label>
          )}
          {keyed && <KeyStatus workspace={workspace} p={keyed} busy={busy} act={act} />}
          {keyed && !compact && advanced && <BaseURL workspace={workspace} p={keyed} busy={busy} act={act} />}
          <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
            <Button small disabled={!dirty || busy} onClick={() => setChoice(saved)}>
              {t("desktop.file.revert")}
            </Button>
            <Button small variant="filled" disabled={!dirty || busy || blocked} onClick={save}>
              {t("desktop.keys.save")}
            </Button>
          </div>
        </section>
      )}

      {/* OLLAMA TAB */}
      {tab === "ollama" && (
        <section className={`card provider-choice ${compact ? "compact" : ""}`}>
          <div className="row" style={{ gap: 8, alignItems: "center" }}>
            <span className="t-title-sm spacer">{nameOf("ollama")}</span>
            {saved.provider === "ollama" ? (
              <Chip className="static" selected icon={mdiCheckCircleOutline}>
                {t(menuProviders.includes("ollama") ? "desktop.keys.active" : "desktop.keys.in_use")}
              </Chip>
            ) : (
              <Button small variant="tonal" disabled={busy} onClick={() => (menuProviders.includes("ollama") ? setActive("ollama", true) : use("ollama"))}>
                {t("desktop.keys.use")}
              </Button>
            )}
            {keyPages["ollama"] && !facts?.ollama?.running && (
              <Button small icon={mdiOpenInNew} onClick={() => void openURL(keyPages["ollama"])}>
                {t("desktop.keys.get_ollama")}
              </Button>
            )}
          </div>
          <p className="t-body-sm muted">{t("desktop.keys.ollama_limits")}</p>
          <MenuModels workspace={workspace} provider="ollama" desc={desc} busy={busy} act={act} />
          {keyed && !compact && advanced && <BaseURL workspace={workspace} p={keyed} busy={busy} act={act} />}
          <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
            <Button small disabled={!dirty || busy} onClick={() => setChoice(saved)}>
              {t("desktop.file.revert")}
            </Button>
            <Button small variant="filled" disabled={!dirty || busy || blocked} onClick={save}>
              {t("desktop.keys.save")}
            </Button>
          </div>
        </section>
      )}

      {/* ORGANIZATION TAB */}
      {tab === "org" && (
        <div className="stack" style={{ gap: 12 }}>
          {orgModels}
          {allowedOwn && (
            <div className="stack own-providers-note" style={{ gap: 4 }}>
              <span className="t-title-sm">{t("desktop.org.own_title")}</span>
              <span className="t-body-sm muted">
                {t("desktop.org.own_allowed", {
                  providers: allowedOwn.map((o) => (o.models.length ? t("desktop.org.own_models", { provider: nameOf(o.provider), models: o.models.join(", ") }) : nameOf(o.provider))).join("; "),
                })}
              </span>
            </div>
          )}
          <section className={`card provider-choice ${compact ? "compact" : ""}`}>
            <div className="row" style={{ gap: 8, alignItems: "center" }}>
              <span className="t-title-sm spacer">{t("desktop.keys.provider.api")}</span>
              {saved.provider === "api" ? (
                <Chip className="static" selected icon={mdiCheckCircleOutline}>
                  {t("desktop.keys.in_use")}
                </Chip>
              ) : (
                <Button small variant="tonal" disabled={busy} onClick={() => use("api")}>
                  {t("desktop.keys.use")}
                </Button>
              )}
            </div>
            <ApiProviderForm
              form={choice.api}
              onChange={(api) => setChoice((c) => ({ ...c, provider: "api", api }))}
              problems={apiTouched ? apiProblems : []}
              busy={busy}
              onEnter={onEnter}
              advanced={advanced}
              listed={saved.api.baseUrl && saved.api.listsModels ? () => gatewayModels(workspace) : undefined}
            />
            {saved.provider === "api" && saved.api.baseUrl && <MenuModels workspace={workspace} provider="api" desc={desc} busy={busy} act={act} />}
            <div className="row" style={{ justifyContent: "flex-end", gap: 8 }}>
              <Button small disabled={!dirty || busy} onClick={() => setChoice(saved)}>
                {t("desktop.file.revert")}
              </Button>
              <Button small variant="filled" disabled={!dirty || busy || blocked} onClick={save}>
                {t("desktop.keys.save")}
              </Button>
            </div>
          </section>
        </div>
      )}

      {modelError && (
        <p className="card warn row t-body-sm">
          <Icon path={mdiAlertCircleOutline} size="sm" />
          <span>{t("desktop.keys.model_error", { reason: modelError })}</span>
        </p>
      )}
      {error && <p className="error-text">{error}</p>}
    </div>
  );
}

type Act = (f: () => Promise<{ change?: ConfigChange }>, done?: string, fresh?: boolean) => Promise<boolean>;

// What can be done about the chosen provider's key, when anything can:
// secure one written in the file, or remove one kept here.
function KeyStatus({ workspace, p, busy, act }: { workspace: string; p: ProviderConfig; busy: boolean; act: Act }) {
  const insecure = p.keySource === KeySource.PLAIN || p.keySource === KeySource.OBFUSCATED;
  const name = providerNames[p.name] ?? p.name;
  if (!insecure && !inFile(p) && !p.keyMissing) return null;
  const source = p.keyMissing ? "missing" : sourceKeys[p.keySource];
  return (
    <div className="row wrap key-status" style={{ gap: 8 }}>
      <small className={`spacer ${insecure || p.keyMissing ? "warn-text" : "muted"}`}>
        {t(`desktop.keys.source.${source}.detail`, { provider: name, project: p.projectId || t("desktop.keys.project_from_env"), profile: p.profile || t("desktop.keys.profile_placeholder") })}
      </small>
      {insecure && (
        <Button small variant="tonal" disabled={busy} onClick={() => act(() => config.secureApiKey({ workspace, provider: p.name }), t("desktop.keys.secured", { provider: name }))}>
          {t("desktop.keys.secure")}
        </Button>
      )}
      {inFile(p) && (
        <Button small danger disabled={busy} onClick={() => act(() => config.removeApiKey({ workspace, provider: p.name }), t("desktop.keys.removed", { provider: name }))}>
          {t("desktop.keys.remove")}
        </Button>
      )}
    </div>
  );
}

const toneIcons: Record<ProviderState["tone"], string> = { ok: mdiCheckCircleOutline, warn: mdiAlertCircleOutline, danger: mdiAlertCircleOutline, none: mdiMinusCircleOutline, checking: mdiLoading };
const toneClasses: Record<ProviderState["tone"], string> = { ok: "signin-ok", warn: "warn-text", danger: "error-text", none: "muted", checking: "muted" };

/**
 * A provider in the list: where it stands, and what's quickest from
 * there: In use, Use (ready as it is) or Set up (found on this machine).
 */
function ProviderRow({
  name,
  state,
  selected,
  inUse,
  active,
  busy,
  onSelect,
  onUse,
  onDeactivate,
  onSetUp,
}: {
  name: string;
  state: ProviderState;
  selected: boolean;
  inUse: boolean;
  active?: boolean;
  busy: boolean;
  onSelect: () => void;
  onUse: () => void;
  onDeactivate?: () => void;
  onSetUp?: (method: string) => void;
}) {
  const tone = inUse && state.tone === "none" ? "warn" : state.tone;
  return (
    <div className={`list-item provider-row ${selected ? "active" : ""}`}>
      <button type="button" role="radio" aria-checked={selected} className="row-open" onClick={onSelect}>
        <Icon path={toneIcons[tone]} spin={tone === "checking"} className={toneClasses[tone]} />
        <span className="lines spacer">
          <span className="ellipsis">{name}</span>
          <small className="ellipsis">{typeof state.params?.count === "number" ? tn(`desktop.keys.status.${state.key}`, state.params.count) : t(`desktop.keys.status.${state.key}`, state.params)}</small>
        </span>
      </button>
      <span className="trailing">
        {inUse ? (
          <>
            <Chip className="static" selected icon={mdiCheckCircleOutline}>
              {t(active ? "desktop.keys.active" : "desktop.keys.in_use")}
            </Chip>
            {onDeactivate && (
              <Button small variant="text" disabled={busy} onClick={onDeactivate}>
                {t("desktop.keys.deactivate")}
              </Button>
            )}
          </>
        ) : state.ready ? (
          <Button small variant="tonal" disabled={busy} onClick={onUse}>
            {t(active ? "desktop.keys.activate" : "desktop.keys.use")}
          </Button>
        ) : state.found && onSetUp ? (
          <Button small disabled={busy} onClick={() => onSetUp(state.found!)}>
            {t("desktop.keys.set_up")}
          </Button>
        ) : null}
      </span>
    </div>
  );
}

/**
 * The organization's models, while Blitz is connected to its service.
 */
function OrganizationModels({ workspace, org, desc, onSaved }: { workspace: string; org: EnterpriseState; desc: DescribeConfigResponse; onSaved: () => void }) {
  const snack = useSnackbar();
  const [models, setModels] = useState<ListedModel[] | null>(null);
  const [listError, setListError] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    config.listModels({ workspace, providers: ["enterprise"] }).then(
      (r) => {
        const p = r.providers.find((x) => x.provider === "enterprise");
        setModels(p?.models ?? []);
        setListError(p?.error ?? "");
      },
      (e) => setListError(message(e)),
    );
  }, [workspace, org.signedIn]);
  const name = org.name || org.url;
  const current = desc.defaultModel.startsWith("enterprise/") ? desc.defaultModel.slice("enterprise/".length) : "";
  const choose = async (id: string) => {
    setBusy(true);
    setError("");
    try {
      const { change } = await config.setConfigValue({ workspace, key: "blitz.default_model", value: id ? `enterprise/${id}` : "" });
      if (change?.modelError) setError(change.modelError);
      else snack(t("desktop.keys.provider_saved"));
      configChanged({ dir: workspace });
      onSaved();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="stack provider-settings" style={{ gap: 12 }}>
      <p className="t-body-sm muted">
        <Icon path={mdiLockOutline} size="sm" /> {t("desktop.org.models_intro", { org: name })}
      </p>
      <div className="list provider-list" role="radiogroup" aria-label={t("desktop.keys.provider")}>
        <ProviderRow
          name={name}
          state={org.signedIn ? { key: "org_signed_in", params: { email: org.email }, tone: "ok", ready: true } : { key: "org_signed_out", tone: "warn", ready: false }}
          selected
          inUse
          busy={busy}
          onSelect={() => {}}
          onUse={() => {}}
        />
      </div>
      <section className="card provider-choice">
        <span className="t-title-sm">{name}</span>
        <label className="field single">
          <span className="t-label">{t("desktop.keys.default_model")}</span>
          <select className="select" value={current} disabled={busy || !org.signedIn || models === null} onChange={(e) => void choose(e.target.value)}>
            <option value="">{t("desktop.org.model_default")}</option>
            {current && !models?.some((m) => m.id === current) && <option value={current}>{current}</option>}
            {models?.map((m) => (
              <option key={m.id} value={m.id}>
                {m.isDefault ? t("desktop.org.model_is_default", { name: m.displayName || m.id }) : m.displayName || m.id}
              </option>
            ))}
          </select>
        </label>
        {(() => {
          const m = models?.find((x) => (current ? x.id === current : x.isDefault));
          const facts = m ? modelFacts(m) : "";
          return facts ? <p className="t-body-sm muted org-model-facts">{facts}</p> : null;
        })()}
        {!org.signedIn ? (
          <p className="t-body-sm muted">{t("desktop.org.models_sign_in")}</p>
        ) : listError ? (
          <p className="error-text t-body-sm">{listError}</p>
        ) : models?.length === 0 ? (
          <p className="t-body-sm muted">{t("desktop.org.no_models")}</p>
        ) : null}
        {error && <p className="error-text t-body-sm">{error}</p>}
      </section>
      {org.signedIn && <OrgUsageCard />}
    </div>
  );
}

/** Whether the key being typed works, once it's been tried. */
function KeyCheckLine({ check }: { check: KeyCheck }) {
  if (check.busy) return <span className="supporting t-body-sm muted">{t("desktop.keys.check.busy")}</span>;
  return check.works ? (
    <span className="supporting t-body-sm ok-text">{tn("desktop.keys.check.works", check.models ?? 0)}</span>
  ) : (
    <span className="supporting t-body-sm error-text">{t("desktop.keys.check.failed", { error: check.error ?? "" })}</span>
  );
}

// The provider's address, for a proxy or a compatible server.
function BaseURL({ workspace, p, busy, act }: { workspace: string; p: ProviderConfig; busy: boolean; act: Act }) {
  const [baseURL, setBaseURL] = useState(p.baseUrl);
  useEffect(() => setBaseURL(p.baseUrl), [p.baseUrl]);
  return (
    <label className="field single">
      <span className="t-label">{t("desktop.keys.base_url")}</span>
      <input
        className="input mono"
        value={baseURL}
        placeholder={t(workspace ? "desktop.keys.use_global" : "desktop.keys.base_url_placeholder")}
        disabled={busy}
        onChange={(e) => setBaseURL(e.target.value)}
        onBlur={() => baseURL !== p.baseUrl && act(() => config.setConfigValue({ workspace, key: `llm.${p.name}.base_url`, value: baseURL.trim() }))}
        onKeyDown={(e) => e.key === "Enter" && (e.target as HTMLInputElement).blur()}
      />
    </label>
  );
}

/**
 * The welcome page's card when no provider can be used yet.
 */
export function ConnectModelCard({ onSetUp }: { onSetUp: () => void }) {
  const [desc, setDesc] = useState<DescribeConfigResponse>();
  const [n, setN] = useState(0);
  useEffect(() => {
    let live = true;
    config.describeConfig({ workspace: "" }).then(
      (d) => live && setDesc(d),
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [n]);
  const [facts, refresh] = useProviderFacts("", desc);
  useEffect(() => {
    const on = () => {
      setN((x) => x + 1);
      refresh();
    };
    window.addEventListener(configChangedEvent, on);
    return () => window.removeEventListener(configChangedEvent, on);
  }, [refresh]);
  if (!facts || !noProviderReady(facts)) return null;
  return (
    <div className="card warn row connect-model">
      <Icon path={mdiAlertCircleOutline} />
      <span className="stack spacer" style={{ gap: 2 }}>
        <span className="t-title-sm">{t("desktop.welcome.connect_title")}</span>
        <span className="t-body-sm">{t("desktop.welcome.connect_body")}</span>
      </span>
      <Button variant="filled" onClick={onSetUp}>
        {t("desktop.welcome.connect_button")}
      </Button>
    </div>
  );
}

function modelFacts(m: ListedModel): string {
  const c = m.capabilities;
  const parts: string[] = [];
  if (c?.tools) parts.push(t("desktop.org.can.tools"));
  if (c?.images) parts.push(t("desktop.org.can.images"));
  if (c?.thinking) parts.push(t("desktop.org.can.thinking"));
  if (c?.context) parts.push(t("desktop.org.can.context", { k: Math.round(c.context / 1000).toLocaleString(language()) }));
  if (m.hasPrice) parts.push(t("desktop.org.model_price", { input: m.inputPerMtok.toFixed(2), output: m.outputPerMtok.toFixed(2) }));
  return parts.join(" · ");
}

/**
 * The default model: one choice of every active provider's models.
 */
function DefaultModel({ workspace, desc, busy, act }: { workspace: string; desc: DescribeConfigResponse; busy: boolean; act: Act }) {
  const [list, setList] = useState<ListModelsResponse | null>(null);
  useEffect(() => {
    config.listModels({ workspace, chatOnly: true, menu: true }).then(setList, () => setList(null));
  }, [workspace, desc]);
  const provider = effectiveProvider(desc.provider, workspace);
  const name = desc.defaultModel || desc.models[provider] || "";
  const current = name.includes("/") || !name ? name : `${provider}/${name}`;
  const refs = list?.providers.flatMap((p) => p.models.map((m) => `${p.provider}/${m.id}`)) ?? [];
  return (
    <label className="field single default-model">
      <span className="t-label">{t("desktop.keys.default_model")}</span>
      <select
        className="select"
        value={current}
        disabled={busy || !list}
        onChange={(e) => {
          const [p, ...rest] = e.target.value.split("/");
          void act(() => config.setProvider({ workspace, provider: p, defaultModel: rest.join("/") }), t("desktop.keys.default_set", { model: e.target.value }), true);
        }}
      >
        {!refs.includes(current) && (
          <option value={current}>{current || (provider ? `${providerName(provider)}: ${t("desktop.keys.model_placeholder")}` : t("desktop.keys.use_global"))}</option>
        )}
        {list?.providers.map((p) => (
          <optgroup key={p.provider} label={providerName(p.provider)}>
            {p.models.map((m) => (
              <option key={m.id} value={`${p.provider}/${m.id}`}>
                {m.displayName || m.id}
                {modelDetail(m) ? ` · ${modelDetail(m)}` : ""}
              </option>
            ))}
          </optgroup>
        ))}
      </select>
      <small className="muted">{t("desktop.keys.default_model_hint")}</small>
    </label>
  );
}

async function gatewayModels(workspace: string): Promise<string[]> {
  const pm = (await config.listModels({ workspace, providers: ["api"] })).providers.find((p) => p.provider === "api");
  if (pm?.error) throw new Error(pm.error);
  return pm?.models.map((m) => m.id) ?? [];
}

function MenuModels({ workspace, provider, desc, busy, act }: { workspace: string; provider: string; desc: DescribeConfigResponse; busy: boolean; act: Act }) {
  const [models, setModels] = useState<ListedModel[]>([]);
  useEffect(() => {
    config.listModels({ workspace, providers: [provider], chatOnly: true }).then(
      (r) => setModels(r.providers.find((p) => p.provider === provider)?.models ?? []),
      () => setModels([]),
    );
  }, [workspace, provider]);
  const chosen = desc.menuModels.find((m) => m.provider === provider)?.models ?? [];
  return (
    <div className="field single">
      <span className="t-label">{t("desktop.keys.menu_models")}</span>
      <MultiSelect
        label={t("desktop.keys.menu_models")}
        options={models.map((m) => ({ value: m.id, detail: modelDetail(m) || undefined }))}
        chosen={chosen}
        none={t("desktop.keys.menu_models_latest")}
        onChange={(v) => !busy && void act(() => config.setConfigValue({ workspace, key: `llm.${provider}.models`, value: v.join(",") }))}
      />
      <small className="muted">{t("desktop.keys.menu_models_hint")}</small>
    </div>
  );
}
