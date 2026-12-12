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

// Implements: DESK-12, DSK-127

import type { WorkspacePlugin } from "./gen/blitz/v1/workspace_pb";
import { t } from "./i18n";

/** A completion item offered for `/plugin <name> <subcmd>` in the composer. */
export interface PluginCompletion {
  key: string;
  /** Shown as inline code in the completion list. */
  display: string;
  /** Short description beside the item. */
  detail: string;
  /** Full draft text to insert when chosen. */
  insert: string;
  /** Whether the completion already matches the current draft verbatim. */
  exact: boolean;
}

/** Where in a `/plugin …` draft the user is completing: the first word (plugin or action) or a plugin's subcommand. */
export type PluginCompletionTarget =
  | { stage: "plugin"; query: string }
  | { stage: "subcommand"; plugin: string; query: string };

/**
 * Splits a `/plugin` argument string into argv tokens, honoring single and
 * double quotes and backslash escapes inside double quotes.
 */
export function splitPluginArgs(raw: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quote: "'" | '"' | "" = "";
  let inToken = false;
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (quote) {
      if (ch === "\\" && quote === '"' && i + 1 < raw.length) {
        cur += raw[++i];
      } else if (ch === quote) {
        quote = "";
      } else {
        cur += ch;
      }
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      inToken = true;
    } else if (/\s/.test(ch)) {
      if (inToken) {
        out.push(cur);
        cur = "";
        inToken = false;
      }
    } else {
      cur += ch;
      inToken = true;
    }
  }
  if (inToken) out.push(cur);
  return out;
}

/**
 * Returns the active `/plugin …` completion target when the composer draft is
 * completing a plugin name or declared micro-CLI subcommand, else `null`.
 */
export function pluginCompletionAt(draft: string): PluginCompletionTarget | null {
  const m = /^\s*\/plugin(\s+)([\s\S]*)$/i.exec(draft);
  if (!m) return null;
  const rest = m[2];
  if (rest.includes("\n")) return null;
  // Stage 1: `/plugin ` or `/plugin prefix` (no second whitespace yet).
  if (!/\s/.test(rest)) {
    return { stage: "plugin", query: rest.toLowerCase() };
  }
  // Stage 2: `/plugin <name> ` or `/plugin <name> <subcmd>` (no third token).
  const sub = /^(\S+)\s+(\S*)$/.exec(rest);
  if (!sub) return null;
  const plugin = sub[1];
  if (plugin.toLowerCase() === "list" || plugin.toLowerCase() === "manage") return null;
  return { stage: "subcommand", plugin, query: sub[2].toLowerCase() };
}

/**
 * Builds composer autocomplete entries for `/plugin <name> <subcmd>` from the
 * workspace's loaded plugins (Implements: DESK-12, DSK-127).
 */
export function pluginOptions(draft: string, plugins: readonly WorkspacePlugin[]): PluginCompletion[] {
  const target = pluginCompletionAt(draft);
  if (!target) return [];
  const trimmed = draft.trim();

  if (target.stage === "plugin") {
    const q = target.query;
    const items: PluginCompletion[] = [];
    const builtins: { name: string; detail: string }[] = [
      { name: "list", detail: t("desktop.plugin.cmd_list_desc") },
      { name: "manage", detail: t("desktop.plugin.cmd_manage_desc") },
    ];
    for (const b of builtins) {
      if (!q || b.name.startsWith(q)) {
        const insert = `/plugin ${b.name}`;
        items.push({ key: `builtin:${b.name}`, display: b.name, detail: b.detail, insert, exact: trimmed === insert });
      }
    }
    const sorted = [...plugins].sort((a, b) => a.name.localeCompare(b.name));
    for (const p of sorted) {
      const low = p.name.toLowerCase();
      if (!q || low.startsWith(q) || low.includes(q)) {
        const hasCli = !!p.cli && p.cli.commands.length > 0;
        const insert = `/plugin ${p.name}${hasCli ? " " : ""}`;
        items.push({
          key: `plugin:${p.name}`,
          display: p.name,
          detail: p.description || p.version || "",
          insert,
          exact: trimmed === `/plugin ${p.name}`,
        });
      }
    }
    return items.slice(0, 12);
  }

  const plugin = plugins.find((p) => p.name.toLowerCase() === target.plugin.toLowerCase());
  if (!plugin) return [];
  const q = target.query;
  const items: PluginCompletion[] = [];
  for (const cmd of plugin.cli?.commands ?? []) {
    const low = cmd.name.toLowerCase();
    if (!q || low.startsWith(q) || low.includes(q)) {
      const insert = `/plugin ${plugin.name} ${cmd.name} `;
      items.push({
        key: `cmd:${plugin.name}:${cmd.name}`,
        display: cmd.usage || cmd.name,
        detail: cmd.summary,
        insert,
        exact: trimmed === `/plugin ${plugin.name} ${cmd.name}`,
      });
    }
  }
  if (!q || "--help".startsWith(q) || "help".startsWith(q)) {
    const insert = `/plugin ${plugin.name} --help`;
    items.push({
      key: `cmd:${plugin.name}:--help`,
      display: "--help",
      detail: t("desktop.plugin.cmd_help_desc", { name: plugin.name }),
      insert,
      exact: trimmed === insert,
    });
  }
  return items.slice(0, 12);
}

const mdEscape = (s: string) => s.replace(/([\\*_[\]|<>])/g, "\\$1");
const inlineCode = (s: string) => "`" + s.replace(/`/g, "'") + "`";

/** Trust status label for a plugin in Markdown notices. */
export function pluginTrustStatusLabel(p: Pick<WorkspacePlugin, "trusted" | "hashChanged" | "hasSymlink">): string {
  if (p.hasSymlink) return t("desktop.settings.plugins.trust_symlink");
  if (p.hashChanged) return t("desktop.settings.plugins.trust_changed");
  if (p.trusted) return t("desktop.settings.plugins.trust_trusted");
  return t("desktop.settings.plugins.trust_needs");
}

/** Formats loaded workspace plugins as Markdown for `/plugin` and `/plugin list`. */
export function formatPluginList(plugins: readonly WorkspacePlugin[]): string {
  if (plugins.length === 0) return t("desktop.plugin.none_loaded");
  const lines = plugins.map((p) => {
    const trust = pluginTrustStatusLabel(p);
    const cmds = p.cli?.commands.length ? ` — ${p.cli.commands.map((c) => inlineCode(c.name)).join(", ")}` : "";
    const ver = p.version ? ` ${mdEscape(p.version)}` : "";
    const desc = p.description ? `: ${mdEscape(p.description)}` : "";
    return `- **${mdEscape(p.name)}**${ver} (${mdEscape(trust)})${desc}${cmds}`;
  });
  return `**${mdEscape(t("desktop.plugin.loaded_title", { count: plugins.length }))}**\n\n${lines.join("\n")}`;
}

/** Formats a single plugin's capabilities and declared CLI subcommands as Markdown for `/plugin <name> --help`. */
export function formatPluginHelp(p: WorkspacePlugin): string {
  const header = `**${mdEscape(p.name)}**${p.version ? ` ${mdEscape(p.version)}` : ""} (${mdEscape(pluginTrustStatusLabel(p))})`;
  const parts: string[] = [header];
  if (p.description) parts.push(mdEscape(p.description));
  if (p.hash) parts.push(`${t("desktop.plugin.audit_hash")}: ${inlineCode(p.hash)}`);
  if (p.cli) {
    const meta = [
      `${t("desktop.plugin.audit_runtime")}: ${inlineCode(p.cli.runtime)}`,
      p.cli.entrypoint ? `${t("desktop.plugin.audit_entrypoint")}: ${inlineCode(p.cli.entrypoint)}` : "",
      p.cli.binary ? `${t("desktop.plugin.audit_binary")}: ${inlineCode(p.cli.binary)}` : "",
      p.cli.source ? `${t("desktop.plugin.audit_go_source")}: ${inlineCode(p.cli.source)}` : "",
    ].filter(Boolean);
    parts.push(meta.join(" · "));
    if (p.cli.commands.length > 0) {
      const cmdLines = p.cli.commands.map((c) => {
        const caps = [
          c.writesWorkspace ? t("desktop.plugin.cap_writes") : "",
          c.network ? t("desktop.plugin.cap_network") : "",
          c.reloadWorkspace ? t("desktop.plugin.cap_reload") : "",
        ].filter(Boolean);
        const capStr = caps.length ? ` [${caps.join(", ")}]` : "";
        const sumStr = c.summary ? ` — ${mdEscape(c.summary)}` : "";
        return `- ${inlineCode(`/plugin ${p.name} ${c.usage || c.name}`)}${capStr}${sumStr}`;
      });
      parts.push(`**${mdEscape(t("desktop.plugin.audit_commands"))}**\n\n${cmdLines.join("\n")}`);
    }
  } else {
    parts.push(t("desktop.plugin.no_cli"));
  }
  return parts.join("\n\n");
}
