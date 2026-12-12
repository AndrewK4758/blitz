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

import { useCallback, useEffect, useRef, useState } from "react";
import { watchWorkerFailures } from "./workerFailures";
import { useCountUse } from "./activity";
import { appName, OrgBanner, OrgDocumentDialog, startBranding, TermsGate, useOrgBranding } from "./orgBranding";
import { mdiAlertOutline, mdiFolderOpenOutline, mdiLightningBolt, mdiNotePlusOutline, mdiRestart, mdiServerOff } from "@mdi/js";
import { config as configAPI, onServiceLost, workspaces as workspaceAPI } from "./api";
import { appVersion, chooseWorkspace, type LicenseText, installService, onAppMenu, onDeepLink, onNotificationOpen, restartService, serviceStatus, type ServiceStatus, setAppMenu, toggleFullscreen } from "./desktop";
import { checkService, scratchWorkspaceDir, type ServiceCheck, serviceInfo, shownVersion } from "./serviceVersion";
import { loginStartWait, restartDone, useRestarting } from "./serviceRestart";
import { useStopGuard } from "./stopGuard";
import { CommandPalette } from "./CommandPalette";
import { SearchDialog } from "./SearchDialog";
import type { SearchSource } from "./search";
import { ErrorBoundary } from "./ErrorBoundary";
import { applyUserLanguage, t, useLanguage } from "./i18n";
import { message, reason } from "./errors";
import { globalHome } from "./workersOverview";
import { compose, goToFileEvent, loadSession, openDocsEvent, openSettingsEvent, searchWorkspaceEvent, showLicenseEvent, showUsageEvent, showView } from "./events";
import { DocsDrawer, type DocsAt } from "./docs/DocsDrawer";
import { UnsavedDialog } from "./files/EditorPane";
import { LicenseDrawer } from "./LicenseDrawer";
import { UsageDrawer } from "./UsageDrawer";
import { FlowRunAlerts } from "./FlowRunAlerts";
import { TaskAlerts } from "./TaskAlerts";
import { TasksDialog } from "./TasksPanel";
import { showTasks } from "./humanTasks";
import { Brand, MenuBar } from "./MenuBar";
import { unsavedIn } from "./files/unsaved";
import { closeWorkspace, displayName, openWorkspace, openWorkspaces, recentWorkspaces } from "./prefs";
import { SettingsDrawer, type Section } from "./SettingsDrawer";
import { ConnectModelCard } from "./ProviderSettings";
import { StatusBar } from "./StatusBar";
import { ComposerDock, focusComposerEvent, isFocusComposerKey } from "./composerDock";
import { forgetStatus } from "./status";
import { AppStateProvider, useApp } from "./state";
import { Button, Dialog, Icon, SnackbarProvider, useSnackbar } from "@blitz/webui";
import { DrawerProvider, DrawerSlot } from "@blitz/webui";
import { restart, useAutoUpdate } from "./updates";
import { ScratchThreadList, ScratchWorkspaceView } from "./ScratchThreads";
import { Workspace } from "./Workspace";

/**
 * The window: its preferences and service check, then the workspaces (or
 * the welcome page), with the dialogs and banners over them.
 */
export function App() {
  return (
    <ErrorBoundary>
      <AppStateProvider>
        <SnackbarProvider>
          <Shell />
        </SnackbarProvider>
      </AppStateProvider>
    </ErrorBoundary>
  );
}

type Service = { state: "checking" } | { state: "down"; status: ServiceStatus } | { state: "up" } | { state: "lost" };

/** Polls the service's status every interval while wanted. */
function useServiceStatus() {
  const [service, setService] = useState<Service>({ state: "checking" });
  const [error, setError] = useState("");
  const check = useCallback(async () => {
    try {
      const s = await serviceStatus();
      if (s.running) restartDone(); // a restart or start the app asked for is over (DSK-51d)
      setService((cur) => (s.running ? (cur.state === "up" ? cur : { state: "up" }) : { state: "down", status: s }));
    } catch (e) {
      setError(String(e));
    }
  }, []);
  useEffect(() => {
    check();
  }, [check]);
  // A call that finds the service gone: show it, and look again until it's back.
  useEffect(() => onServiceLost(() => setService((cur) => (cur.state === "up" ? { state: "lost" } : cur))), []);
  useEffect(() => {
    if (service.state !== "down" && service.state !== "lost") return;
    const t = setInterval(check, 2500);
    return () => clearInterval(t);
  }, [service.state, check]);
  return { service, error, check, setError };
}

/** Whether the service holding the socket is the one this app expects (DSK-51a). */
function useServiceVersion(up: boolean) {
  const [state, setState] = useState<ServiceCheck>({ app: "", stale: "" });
  const check = useCallback(async () => {
    try {
      const next = await checkService(await appVersion());
      setState(next);
      return next;
    } catch {
      return undefined; // an unreachable service is reported by the status checks
    }
  }, []);
  useEffect(() => {
    if (up) check();
  }, [up, check]);
  return { ...state, check };
}

/** Says the service is stale, and restarts it with the matching version. */
function StaleService({ state, check }: { state: ServiceCheck; check: () => Promise<ServiceCheck | undefined> }) {
  const { stale, info, app } = state;
  const snack = useSnackbar();
  const [bin, setBin] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const { guard, dialog: stopping } = useStopGuard();
  useEffect(() => {
    serviceStatus().then((s) => setBin(s.service), () => setBin(""));
  }, []);
  const restart = async () => {
    setBusy(true);
    setError("");
    try {
      // Stops the stale service (its login item, else its process) and
      // starts this app's blitzd, at login too.
      await restartService(info?.pid ?? 0);
      for (let i = 0; i < 30; i++) {
        await new Promise((r) => setTimeout(r, 1000));
        const now = await check();
        if (now && !now.stale) {
          snack(t("desktop.service.restarted", { version: shownVersion(now.info?.version ?? "?") }));
          return;
        }
      }
      setError(t("desktop.service.still_stale"));
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };
  // An update (the app's own, or a package's) leaves the old service
  // running: it's restarted with this app's at once, once, asking first
  // only when runs would stop. The button stays for when that fails.
  const tried = useRef(false);
  useEffect(() => {
    if (!bin || tried.current) return;
    tried.current = true;
    guard(() => void restart());
  }, [bin]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <div className="banner">
      <Icon path={mdiServerOff} />
      <span className="spacer">
        {t(`desktop.service.stale.${stale}`, { service: shownVersion(info?.version ?? "?"), app: shownVersion(app), path: info?.executable ?? "" })}
        {bin === "" && <span className="muted"> {t("desktop.service.no_blitzd")}</span>}
        {error && <span className="error-text"> {error}</span>}
      </span>
      {bin ? (
        <Button variant="tonal" small disabled={busy} onClick={() => guard(() => void restart())}>
          {busy ? t("desktop.service.restarting") : t("desktop.service.restart")}
        </Button>
      ) : null}
      {stopping}
    </div>
  );
}

function Shell() {
  const { prefs, loaded, update, prefsError, activity, stop } = useApp();
  const language = useLanguage(); // the whole window follows a language change
  const [confirmClose, setConfirmClose] = useState<string | null>(null);
  const snack = useSnackbar();
  const { service, error, check, setError } = useServiceStatus();
  // The organization's look, kept current while the service is up (EN-50).
  const up = service.state === "up";
  useEffect(() => (up ? startBranding() : undefined), [up]);
  // The terminal's language setting and the user's catalogs (BL-DSK-41).
  useEffect(() => {
    if (service.state !== "up") return;
    configAPI
      .getInterfaceLanguage({})
      .then((r) => applyUserLanguage(r.locale, r.catalogs))
      .catch(() => {}); // an older service: the system's language
  }, [service.state]);
  // The open workspaces' failed worker runs, for their badges (BL-WK-11).
  const seen = JSON.stringify(openWorkspaces(prefs).map((w) => [w.dir, w.workers_seen ?? 0]));
  useEffect(() => {
    if (service.state === "up") watchWorkerFailures(Object.fromEntries(JSON.parse(seen)));
  }, [seen, service.state]);
  const version = useServiceVersion(service.state === "up");
  // The window in use counts the install as active, once a day
  // (spec_054_active_installs).
  useCountUse();
  // The app's update: looked for when it opens (every five days at most),
  // downloaded, then offered with Restart (spec_038_electron EL-90).
  useAutoUpdate(loaded && service.state === "up" && prefs.updates !== "off", (s) =>
    snack(t("desktop.update.snack", { version: s.latest }), {
      action: { label: t("desktop.update.restart_short"), run: () => void restart((m) => snack(m, { error: true })) },
    }),
  );
  // The Settings dialog, open on a section, and for the settings file a
  // workspace's (null: closed).
  const [settingsAt, setSettingsAt] = useState<{ section: Section; scope?: string; connect?: string } | null>(null);
  const [restartAsk, setRestartAsk] = useState<number | null>(null); // the service to restart for new settings (its pid)
  // A workspace's own settings are its Studio › Settings (STU-12): asked
  // for (the Workspaces menu's pencil, the status bar, the palette, an
  // older link), the workspace is shown with Studio open on them.
  const showSettings = useCallback(
    (at: { section: Section; scope?: string; connect?: string }) => {
      if (at.section === "workspaces" && at.scope) {
        const dir = at.scope;
        setSettingsAt(null);
        update((p) => openWorkspace(p, dir));
        showView({ dir, view: "studio", studio: "settings" });
        return;
      }
      setSettingsAt(at);
    },
    [update],
  );
  const openSettings = useCallback((section: Section, scope?: string) => showSettings({ section, scope }), [showSettings]);
  // The user docs (Help, the palette, /docs), open on a page.
  const [docsAt, setDocsAt] = useState<DocsAt | null>(null);
  useEffect(() => {
    const f = (e: Event) => setDocsAt((e as CustomEvent<DocsAt>).detail);
    window.addEventListener(openDocsEvent, f);
    return () => window.removeEventListener(openDocsEvent, f);
  }, []);
  // A slash command (/config) asks for a section.
  useEffect(() => {
    const f = (e: Event) => {
      const d = (e as CustomEvent<{ section: Section; scope?: string; connect?: string }>).detail;
      showSettings({ section: d.section, scope: d.scope, connect: d.connect });
    };
    window.addEventListener(openSettingsEvent, f);
    return () => window.removeEventListener(openSettingsEvent, f);
  }, [showSettings]);
  // macOS's app menu: its words in the window's language, and its About
  // Blitz and Settings… (DSK-101).
  useEffect(() => {
    setAppMenu({
      about: t("desktop.appmenu.about"),
      settings: t("desktop.appmenu.settings"),
      hide: t("desktop.appmenu.hide"),
      hide_others: t("desktop.appmenu.hide_others"),
      show_all: t("desktop.appmenu.show_all"),
      quit: t("desktop.appmenu.quit"),
    });
  }, [language]);
  useEffect(() => onAppMenu((item) => setSettingsAt({ section: item === "about" ? "about" : "appearance" })), []);
  const [paletteOpen, setPaletteOpen] = useState(false);
  // Workspace search, open with the query it starts with (null: closed).
  const [searchOpen, setSearchOpen] = useState<{ query: string; sources?: SearchSource[]; folder?: string } | null>(null);
  // Cmd/Ctrl+K opens the command palette, and Cmd/Ctrl+P (Go to file) the
  // same, files first; Cmd/Ctrl+, the settings; F11 (and ⌃⌘F on macOS)
  // makes the window full screen.
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.shiftKey && e.key.toLowerCase() === "f") {
        e.preventDefault();
        setSearchOpen({ query: "" });
      } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPaletteOpen((o) => !o);
      } else if ((e.metaKey || e.ctrlKey) && !e.shiftKey && e.key.toLowerCase() === "p") {
        e.preventDefault();
        setPaletteOpen(true);
      } else if ((e.metaKey || e.ctrlKey) && e.key === ",") {
        e.preventDefault();
        setSettingsAt({ section: "providers" });
      } else if (isFocusComposerKey(e)) {
        e.preventDefault();
        window.dispatchEvent(new Event(focusComposerEvent));
      } else if (e.key === "F11" || (e.metaKey && e.ctrlKey && e.key.toLowerCase() === "f")) {
        e.preventDefault();
        toggleFullscreen().catch(() => {});
      }
    };
    const goTo = () => setPaletteOpen(true);
    const search = (e: Event) => {
      const d = (e as CustomEvent<{ query?: string; sources?: SearchSource[]; folder?: string }>).detail;
      setSearchOpen({ query: d?.query ?? "", sources: d?.sources, folder: d?.folder });
    };
    window.addEventListener("keydown", key);
    window.addEventListener(goToFileEvent, goTo);
    window.addEventListener(searchWorkspaceEvent, search);
    return () => {
      window.removeEventListener("keydown", key);
      window.removeEventListener(goToFileEvent, goTo);
      window.removeEventListener(searchWorkspaceEvent, search);
    };
  }, []);
  // The pinned composer's bar, once it's rendered.
  const [dockEl, setDockEl] = useState<HTMLDivElement | null>(null);
  // Bumped when the service comes back, so workspaces reload what they show.
  const [generation, setGeneration] = useState(0);
  const [wasLost, setWasLost] = useState(false);

  useEffect(() => {
    if (service.state === "lost") setWasLost(true);
    if (service.state === "up" && wasLost) {
      setWasLost(false);
      setGeneration((g) => g + 1);
      snack(t("desktop.app.reconnected"));
    }
  }, [service.state, wasLost, snack]);
  useEffect(() => {
    if (prefsError) snack(prefsError, { error: true });
  }, [prefsError, snack]);
  // A file dropped outside the chat mustn't make the web view open it.
  useEffect(() => {
    const stop = (e: DragEvent) => e.preventDefault();
    window.addEventListener("dragover", stop);
    window.addEventListener("drop", stop);
    return () => {
      window.removeEventListener("dragover", stop);
      window.removeEventListener("drop", stop);
    };
  }, []);
  // A click on a notification shows its workspace.
  // A notification about tasks (no folder) opens the tasks dialog.
  useEffect(() => onNotificationOpen((dir) => (dir ? update((p) => openWorkspace(p, dir)) : showTasks())), [update]);
  // A blitz://open link opens its folder with the prompt filled in, not
  // sent; blitz://workers (the tray's) opens it on its workers, or
  // Settings › Jobs for the global ones; blitz://processes (the tray's)
  // shows the Processes view, in its folder or the one shown.
  const activeDir = useRef("");
  activeDir.current = prefs.workspaces.find((w) => w.dir === prefs.active && w.open)?.dir ?? "";
  useEffect(
    () =>
      onDeepLink(async (link) => {
        if (link.view === "processes") {
          const dir = link.dir || activeDir.current;
          if (!dir) return;
          update((p) => openWorkspace(p, dir));
          showView({ dir, view: "processes", process: link.process, processIn: dir });
          return;
        }
        // The global workers' (the home workspace's) are in Settings › Jobs.
        if (link.view === "workers" && link.dir === (await globalHome())) {
          setSettingsAt({ section: "workers", scope: link.worker });
          return;
        }
        update((p) => openWorkspace(p, link.dir));
        if (link.view) {
          showView({ dir: link.dir, view: link.view, workflow: link.workflow, run: link.run, worker: link.worker });
          return;
        }
        if (link.prompt) compose({ dir: link.dir, text: link.prompt });
        snack(t("desktop.link_opened", { dir: displayName({ dir: link.dir, name: "" }) }));
      }),
    [update, snack],
  );

  const open = useCallback(async () => {
    const dir = await chooseWorkspace().catch((e) => (snack(String(e), { error: true }), ""));
    if (dir) update((p) => openWorkspace(p, dir));
  }, [update, snack]);

  const doClose = useCallback(
    async (dir: string) => {
      update((p) => closeWorkspace(p, dir));
      forgetStatus(dir);
      try {
        await workspaceAPI.closeWorkspace({ workspace: dir });
      } catch (e) {
        // Another client's turn keeps it open in the service; the tab goes anyway.
        if (reason(e) !== "TURN_RUNNING") snack(message(e), { error: true });
      }
      snack(t("desktop.app.closed", { name: displayName(prefs.workspaces.find((w) => w.dir === dir) ?? { dir }) }), {
        action: { label: t("desktop.undo"), run: () => update((p) => openWorkspace(p, dir)) },
      });
    },
    [update, snack, prefs.workspaces],
  );
  // Unsaved files are discarded, and a turn running here stopped, only
  // once the user agrees.
  const [unsavedClose, setUnsavedClose] = useState<string | null>(null);
  // The license dialog, from Settings › System › About or /license.
  const [license, setLicense] = useState<LicenseText | null>(null);
  useEffect(() => {
    const f = (e: Event) => setLicense((e as CustomEvent<{ which: LicenseText }>).detail.which);
    window.addEventListener(showLicenseEvent, f);
    return () => window.removeEventListener(showLicenseEvent, f);
  }, []);
  // Historical usage & cost drawer (Implements: SRV-08).
  const [usageAt, setUsageAt] = useState<{ dir?: string } | null>(null);
  useEffect(() => {
    const f = (e: Event) => setUsageAt((e as CustomEvent<{ dir?: string }>).detail ?? {});
    window.addEventListener(showUsageEvent, f);
    return () => window.removeEventListener(showUsageEvent, f);
  }, []);
  const close = useCallback(
    (dir: string, unsavedOK = false) => (!unsavedOK && unsavedIn(dir) ? setUnsavedClose(dir) : activity[dir]?.running ? setConfirmClose(dir) : doClose(dir)),
    [activity, doClose],
  );

  if (!loaded || service.state === "checking") return <Splash text={error || t("desktop.app.starting")} />;
  if (service.state === "down") return <ServiceDown status={service.status} onStarted={check} error={error} setError={setError} />;

  const open_ = openWorkspaces(prefs);
  const pinned = prefs.composer === "pinned" && open_.length > 0;
  return (
    <DrawerProvider>
      <div className="shell">
        <main className="main">
          {service.state === "lost" && <LostBanner />}
          {service.state === "up" && version.stale && <StaleService state={version} check={version.check} />}
          {service.state === "up" && <OrgBanner />}
          <div className="main-row">
            <div className="main-col">
              {open_.length === 0 && <Welcome onOpen={open} onClose={close} onSettings={openSettings} onSearch={() => setPaletteOpen(true)} />}
              <ComposerDock.Provider value={pinned ? dockEl : null}>
                {open_.map((w) => (
                  <Workspace
                    key={`${w.dir}#${generation}`}
                    ws={w}
                    visible={w.dir === prefs.active}
                    onOpenWorkspace={open}
                    onCloseWorkspace={close}
                    onSettings={openSettings}
                    onSearch={() => setPaletteOpen(true)}
                  />
                ))}
              </ComposerDock.Provider>
            </div>
            {/* The views (Settings, Docs, Changes, Workers, …) slide down here, over the middle. */}
            <DrawerSlot />
          </div>
        </main>
        {/* The pinned composer's bar, across every panel. */}
        {pinned && <div className="composer-dock" ref={setDockEl} />}
        <StatusBar serviceUp={service.state === "up"} version={version.info?.version} onWorkspaceSettings={(dir) => openSettings("workspaces", dir)} />
        {service.state === "up" && <TermsGate />}
        <OrgDocumentDialog />
        {unsavedClose && (
          <UnsavedDialog
            names={[displayName(prefs.workspaces.find((w) => w.dir === unsavedClose) ?? { dir: unsavedClose })]}
            count={unsavedIn(unsavedClose)}
            onDiscard={() => {
              const dir = unsavedClose;
              setUnsavedClose(null);
              close(dir, true);
            }}
            onCancel={() => setUnsavedClose(null)}
          />
        )}
        {docsAt && <DocsDrawer key={`${docsAt.page ?? "(last)"}#${docsAt.anchor ?? ""}`} initial={docsAt} onClose={() => setDocsAt(null)} />}
        {settingsAt && (
          <SettingsDrawer
            initial={settingsAt.section}
            scope={settingsAt.scope}
            connect={settingsAt.connect}
            onClose={(restartNeeded) => {
              setSettingsAt(null);
              if (restartNeeded) {
                // Settings changed what the service started with: offer to restart it (DSK-51c).
                serviceInfo().then(
                  (info) => info?.settingsChanged && setRestartAsk(info.pid),
                  () => undefined,
                );
              }
            }}
          />
        )}
        {restartAsk !== null && <RestartForSettings pid={restartAsk} onClose={() => setRestartAsk(null)} />}
        {license && <LicenseDrawer initial={license} onClose={() => setLicense(null)} />}
        {usageAt && <UsageDrawer dir={usageAt.dir ?? prefs.active} onClose={() => setUsageAt(null)} />}
        <TasksDialog />
        <TaskAlerts />
        <FlowRunAlerts />
        {searchOpen !== null && prefs.active && <SearchDialog dir={prefs.active} initialQuery={searchOpen.query} initialSources={searchOpen.sources} initialFolder={searchOpen.folder} onClose={() => setSearchOpen(null)} />}
        {paletteOpen && <CommandPalette onClose={() => setPaletteOpen(false)} onOpenWorkspace={open} onSettings={(section = "appearance", scope) => openSettings(section, scope)} />}
        {confirmClose && (
          <Dialog
            title={t("desktop.app.stop_close.title")}
            icon={mdiAlertOutline}
            onClose={() => setConfirmClose(null)}
            footer={
              <>
                <Button onClick={() => setConfirmClose(null)}>{t("desktop.cancel")}</Button>
                <Button
                  variant="filled"
                  danger
                  onClick={async () => {
                    const dir = confirmClose;
                    setConfirmClose(null);
                    await stop(dir);
                    doClose(dir);
                  }}
                >
                  {t("desktop.app.stop_close")}
                </Button>
              </>
            }
          >
            <p className="muted">{t("desktop.app.stop_close.body", { name: displayName(prefs.workspaces.find((w) => w.dir === confirmClose) ?? { dir: confirmClose }) })}</p>
          </Dialog>
        )}
      </div>
    </DrawerProvider>
  );
}

function Splash({ text }: { text: string }) {
  return (
    <div className="splash">
      <div className="drag-region" />
      <Icon path={mdiLightningBolt} size="lg" className="brand-mark" />
      <p className="muted">{text}</p>
    </div>
  );
}

/** The service stopped answering: reconnecting, or restarting when the app asked it to (DSK-51, DSK-51d). */
function LostBanner() {
  const on = useRestarting();
  return (
    <div className="banner">
      <Icon path={mdiServerOff} />
      <span>{on === "restart" ? t("desktop.service.restarting_now") : t("desktop.app.lost")}</span>
      <div className="progress spacer" role="progressbar" aria-label={on === "restart" ? t("desktop.service.restarting_now") : t("desktop.app.lost")} />
    </div>
  );
}

/**
 * Settings closed after changing the global settings the service started
 * with (SVC-06b): it asks to restart the service, which then uses them;
 * runs going in it are asked about first (DSK-51b).
 */
function RestartForSettings({ pid, onClose }: { pid: number; onClose: () => void }) {
  const snack = useSnackbar();
  const { guard, dialog: stopping } = useStopGuard();
  const restartNow = () =>
    guard(() => {
      onClose();
      restartService(pid).catch((e: unknown) => snack(message(e), { error: true }));
    });
  return (
    <>
      <Dialog
        title={t("desktop.service.settings_changed_title")}
        icon={mdiRestart}
        onClose={onClose}
        footer={
          <>
            <Button onClick={onClose}>{t("desktop.service.later")}</Button>
            <Button variant="filled" onClick={restartNow}>
              {t("desktop.service.restart_now")}
            </Button>
          </>
        }
      >
        <p>{t("desktop.service.settings_changed")}</p>
      </Dialog>
      {stopping}
    </>
  );
}

function ServiceDown({ status, onStarted, error, setError }: { status: ServiceStatus; onStarted: () => void; error: string; setError: (s: string) => void }) {
  const [busy, setBusy] = useState(false);
  // On its way (DSK-51d): a restart or start the app asked for, or a
  // service that starts at login given a moment to come up by itself.
  const on = useRestarting();
  const [since] = useState(() => Date.now());
  const [fresh, setFresh] = useState(status.installed);
  useEffect(() => {
    if (!fresh) return;
    const timer = setTimeout(() => setFresh(false), Math.max(0, since + loginStartWait - Date.now()));
    return () => clearTimeout(timer);
  }, [fresh, since]);
  const coming = on === "restart" ? t("desktop.service.restarting_now") : on === "start" || busy || fresh ? t("desktop.service.starting_now") : "";
  const install = async () => {
    setError("");
    setBusy(true);
    try {
      // Up after all (it was busy, or starting): left as it is, with the
      // runs going in it; installing would stop it.
      if (!(await serviceStatus()).running) await installService();
      onStarted();
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="splash">
      <div className="drag-region" />
      <div className="splash-card">
        <Icon path={mdiLightningBolt} size="lg" className="brand-mark" />
        <h1 className="t-headline">{t("desktop.service.start_title")}</h1>
        <p className="muted">{t("desktop.service.explain")}</p>
        {coming ? (
          <div className="stack" style={{ gap: 8, alignItems: "center" }}>
            <div className="progress" role="progressbar" aria-label={coming} style={{ width: 200 }} />
            <p className="muted">{coming}</p>
          </div>
        ) : status.service ? (
          <Button variant="filled" onClick={install} disabled={busy}>
            {status.installed ? t("desktop.service.start") : t("desktop.service.install")}
          </Button>
        ) : (
          <p className="error-text">{t("desktop.service.no_blitzd")}</p>
        )}
        <p className="t-body-sm muted">{t("desktop.service.waiting_socket", { socket: status.socket })}</p>
        {error && <p className="error-text">{error}</p>}
      </div>
    </div>
  );
}

function Welcome({ onOpen, onClose, onSettings, onSearch }: { onOpen: () => void; onClose: (dir: string) => void; onSettings: (section: Section, scope?: string) => void; onSearch: () => void }) {
  const org = useOrgBranding();
  const { prefs, update } = useApp();
  const recent = recentWorkspaces(prefs).slice(0, 6);
  // Implements: DESK-10, DSK-124 — project-less scratch threads backed by ~/.blitz/scratch-workspace.
  const [scratchDir, setScratchDir] = useState("");
  const [inScratch, setInScratch] = useState(false);

  useEffect(() => {
    let live = true;
    void scratchWorkspaceDir().then((dir) => {
      if (live && dir) setScratchDir(dir);
    });
    return () => {
      live = false;
    };
  }, []);

  const openScratch = (sessionId?: string) => {
    if (!scratchDir) return;
    if (sessionId) loadSession({ dir: scratchDir, id: sessionId });
    setInScratch(true);
  };

  return (
    <div className="welcome">
      <header className="topbar drag-region welcome-bar">
        <div className="topbar-lead">
          <Brand />
        </div>
        <MenuBar onSearch={onSearch} onSettings={onSettings} onOpenWorkspace={onOpen} onCloseWorkspace={onClose} />
      </header>
      {inScratch && scratchDir ? (
        <ScratchWorkspaceView scratchDir={scratchDir} onBack={() => setInScratch(false)} onPromoted={() => setInScratch(false)} />
      ) : (
        <div className="welcome-body">
          <h1 className="t-display">{t("desktop.welcome.title", { app: appName(org) })}</h1>
          <p className="t-title muted">{t("desktop.welcome.body")}</p>
          <ConnectModelCard onSetUp={() => onSettings("providers")} />
          <div className="welcome-actions">
            <Button variant="filled" icon={mdiFolderOpenOutline} onClick={onOpen}>
              {t("desktop.workspace.open_one")}
            </Button>
            {scratchDir && (
              <Button variant="tonal" icon={mdiNotePlusOutline} onClick={() => openScratch()}>
                {t("desktop.scratch.start")}
              </Button>
            )}
          </div>
          {scratchDir && <ScratchThreadList scratchDir={scratchDir} onSelect={(id) => openScratch(id)} />}
          {recent.length > 0 && (
            <>
              <h2 className="t-title-sm muted welcome-recent">{t("desktop.recent")}</h2>
              <div className="recent-grid">
                {recent.map((w) => (
                  <button key={w.dir} className="recent-card" onClick={() => update((p) => openWorkspace(p, w.dir))} title={w.dir}>
                    <span className="t-title ellipsis">{displayName(w)}</span>
                    <span className="t-body-sm muted ellipsis">{w.description || w.dir}</span>
                  </button>
                ))}
              </div>
            </>
          )}
        </div>
      )}
    </div>
  );
}
