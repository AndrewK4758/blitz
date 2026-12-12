---
title: Safety
weight: 20
---

Blitz's guardrails are layered: approvals and permission rules decide what may run, the file sandbox and the OS sandbox limit what it can reach when it does, and checkpoints and the audit log let you see and undo what happened. [Sandboxing and trust](../architecture/security.md) explains the design. Specs: [approvals](../about/specs/spec_005_approvals.md), [file tools](../about/specs/spec_006_filetools.md), [shell](../about/specs/spec_007_shell.md).

## Approvals

File edits show a coloured diff before you approve them. Answer `y` for once, `s` for the rest of the session, `a` for always (saved to `~/.blitz/approvals.json`), or `n` for no. Commands are remembered by their exact text within a workspace, edits per workspace, web requests per host, and MCP tools per server and tool. With no one to ask, sensitive actions are denied unless allowed in the settings.

## Plans and task lists

In plan mode, with `/plan`, or when the agent chooses to plan first, it presents a plan for approval: approving it carries it out, and typing feedback makes it revise. `[blitz] plan_review` sets when plans are required: `always`, `agent-decides` (the default) or `never`. For work with several steps, the agent keeps a task list, shown as a checklist that updates as it goes; in the desktop app each item shows how long it has been running, and once done, how long it took. A background agent's card shows its running time the same way.

## Permission modes

| Mode | What runs without asking |
|---|---|
| `default` | Reads; everything else asks |
| `accept-edits` | File changes in the workspace too; commands still ask |
| `auto` | A reviewer model decides what would ask you, with a reason; `ask` rules still ask you |
| `plan` | Every prompt is planned; tools that change anything are refused |
| `dont-ask` | Anything that would ask is refused instead (for CI and scripts) |
| `bypass` | Everything; only while the OS sandbox is active, and deny rules, blocked paths and the sandboxes still apply |
| `unsafe` | Everything, and commands run **outside** the OS sandbox: they can read and change anything you can, your keys and other projects included. Deny rules, guardrails and the file tools' blocked paths still apply. Only you choose it, each time (`/mode unsafe`, `--permission-mode unsafe`, or the status bar's mode menu, which asks you to confirm): it's never kept in settings, can't be chosen while the agent is working (a turn, a background task or process), and never by a project's settings, an agent, the agent itself or a `blitz` its commands start; not while you're connected to an organization either. `fafo` is the same mode |

A workspace starts in `auto` unless you choose another with `--permission-mode`, `[blitz] permission_mode`, or `/mode` in a session. To restrict one workspace, choose its mode in its settings (**Studio › Settings**, Behaviour) or from the mode menu in the desktop's status bar: either way it's kept for that workspace, and new chats and the workspace after a restart open in it. Bypass can only be picked while the OS sandbox is on; unsafe is never reached with Shift+Tab, only by name. `/mode` changes it until the workspace closes. A [workflow](workflows.md#its-permission-mode) runs in its own mode, but never a looser one than its workspace's.

In the `auto` mode the reviewer sees the action (and its diff), the last few messages and what you tell it about your environment, and answers allow or deny. For a file change, Blitz tells it the full paths and that they're inside the workspace, and a denial that says they're outside it doesn't count: you're asked. When you're in the chat, a denial comes to you with the reviewer's reason: **Allow anyway** lets it run, **Deny** sends the reason back to the agent. A run nobody is watching (a background task) gets the denial. Every decision is in the audit log (`auto-allow`, `auto-deny`, then yours); the reviewer's tokens count in `/cost`. When the reviewer can't answer (or takes more than two minutes), you're asked. A small, fast model is enough:

```toml
[permissions.auto]
model = "gemini/gemini-4-argon"
environment = "Our repositories are under github.com/acme; pushing branches is fine, pushing to main isn't. Hosts: *.acme.dev."
```

A project's `.blitz/settings.toml` can't set it. Jobs ignore the mode: they get exactly their own permissions.

Without `[permissions.auto] model`, the chat's own model is the reviewer. When that's a model on your computer (Ollama), it would judge its own actions, and a small one does that badly, so the workspace uses **Ask** instead: the status bar shows ⚠ **Ask**, and choosing **Auto** again stays on Ask until you set a reviewer model and open the workspace again. Switching to a cloud model gives Auto back.

## Permission rules

Rules say what runs without asking (`allow`), always asks (`ask`), or never runs (`deny`), in every mode. Deny wins over ask, and ask over allow:

```toml
[permissions]
allow = ["shell(go test *)", "shell(git status)", "write(docs/**)", "web(*.go.dev)"]
ask   = ["shell(git push *)", "write(.github/**)"]
deny  = ["shell(rm -rf *)", "read(secrets/**)", "mcp(github:delete_*)", "web_search"]
```

A shell rule names a command with any arguments: `shell(ls)` covers `ls -la`, `shell(git log)` covers `git log --oneline` (but not `git logs`). With `*` or `?` it's a glob over the whole command (`shell(go test *)`, `shell(git * --force*)`), and `re:` starts a regular expression that must match the whole command (`shell(re:git (log|show)( .*)?)`). A command that writes a file through a redirection (`ls > out.txt`) always asks, whatever allows the command.

Rules live in the global settings, and a workspace's own add to them: in the desktop app, **Settings › Access › Permissions** for the global rules and **Studio › Settings** › a workspace's **Permission rules** for its own, where a rule is checked as you type it and can be tried on a command before it's saved. From the command line:

```bash
blitz config permissions                                   # the rules, and the built-in ones
blitz config permissions allow 'shell(make)' --workspace   # this workspace only
blitz config permissions deny 'shell(git push --force)'
blitz config permissions check 'shell(git log)' 'git log --oneline | head'
blitz config permissions remove 'shell(make)' --workspace
```

**Built-in read-only rules.** Unless `[permissions] read_only_defaults = false` (or `blitz config permissions defaults off`), these run without asking: `ls`, `pwd`, `cat`, `head`, `tail`, `wc`, `stat`, `du`, `df`, `which`, `grep`, `rg`, `diff`, `git status`, `git log`, `git show`, `git diff`, `git blame` and `git rev-parse`. They still ask with `git … --output` or `--ext-diff` and `rg … --pre` (which write a file or run a program), and with a redirection to a file. A deny or ask rule of your own overrides any of them; a workspace can turn them on or off for itself.

Kinds: `shell(…)`, checked on every sub-command, through pipes, `bash -c` and wrappers; `write(…)`, `delete(…)` and `read(…)`, path globs as blocked paths take them: a name without a slash (`*.pem`) at any depth, `~/…` or an absolute path for that location, else relative to the workspace (`read` rules only deny); `web(host)`, `search(provider)`, `mcp(server:tool)`, `skill(name)`, `agent(name)`, or a bare tool name. Claude Code's spellings (`Bash(…)`, `Edit(…)`) work too. `/permissions` lists and changes the rules for the session (`--save` writes them to the global settings, `--workspace` to the workspace's), and `--allow` and `--deny` add them for one run. `/permissions remove` doesn't take out a project's rules (from `.blitz/settings.toml`, changed in that file) or the built-in ones (turned off with `read_only_defaults`): it says where to change them. Every rule is checked before it's saved, in the settings file too.

## File sandbox

File tools reach only the workspace, plus `sandbox.allowed_paths` (read-write; `--add-dir <dir>` adds one for a run) and `sandbox.read_only_paths`, enforced with Go's `os.Root`: no `..` or symlink escapes. `sandbox.blocked_paths` (by default `~/.ssh`, cloud credentials and Blitz's own settings, which hold its keys) are never readable or writable, by the file tools or by commands, including through symlinks, `grep` and `list_files`. `sandbox.hidden_paths` (by default `.env` files, keys and certificates such as `*.pem`) are kept from the model only: the file tools never read them, but the agent can create one, and commands use them as any program does, so `pip` finds your system's certificates and your app's tests read its `.env`. A private key that a command prints is masked before the model sees it. A pattern takes `*`, `**`, `?`, a class such as `id_[rd]sa`, and alternatives such as `**/*.{pem,key}`.

Manage external directories per workspace under **Settings › Workspaces › External directories** or with `blitz config external-dirs` (`list`, `add [--files-only]`, `set-mode`, `set-context <path> <true|false>`, `remove`). Global (`~/.blitz/.env.toml`) and workspace (`~/.blitz/workspaces/<ws>/.env.toml`) entries merge additively, with `read_only_paths` overriding `allowed_paths` on overlap and `sandbox.files_only_paths` opting specific mounts out of automatic context discovery; filesystem roots (`/`), `$HOME`, OS system directories, and credential stores are rejected; `.blitz/settings.toml` cannot configure `allowed_paths`, `read_only_paths`, or `files_only_paths`; and writable linked git worktrees keep their `.git` pointer file and in-root git control files read-only. Active context-enabled external directories also contribute skills, agents, commands, memory, rules, workflows, guardrails, and read-only specs (without loading external `.agents/hooks.json` or MCP servers, and keeping external script skills and `permission_mode` trust fail-closed), while context-only toggles reload open workspaces live without closing terminals. Active mounted external directories also appear in the Files shelf (with read-only enforcement on read-only mounts), `@`-mentions, Go-to-File, workspace search, and the knowledge graph, respecting blocked-path rules per root.

## Command policy

Every shell command is parsed and each sub-command checked: pipes, `$(…)`, `bash -c`, `find -exec`, and wrappers such as `env`, `xargs` and `timeout`. Disguises like `s\udo` or `{r,}m` are caught. `sandbox.commands.deny` always wins; if `sandbox.commands.allow` is set, only matching commands run. A command the parser can't read whole is checked on what it could read, then refused if any deny rule or allow-list is set, since a denied command can't be ruled out; with none, you're always asked about it, whatever the mode or remembered approvals. This is a guardrail; the OS sandbox is the boundary.

## OS sandbox

`sandbox.shell` is `required`, `auto` or `off`; unset, it's `required` on Linux and `auto` elsewhere (`BLITZ_SANDBOX_SHELL` overrides the settings). Shell commands, forged tools and stdio MCP servers run under Seatbelt on macOS or bubblewrap on Linux: writes go only to the writable roots, temporary and cache directories and `shell_writable_paths`; blocked paths are unreadable; the network is off when `allow_network = false` (other Unix sockets, such as an SSH agent's, still work); and Blitz's own socket, which would run commands outside the sandbox, is out of reach either way. `required` refuses to run commands without the sandbox: the workspace doesn't open, and the error (`SANDBOX_UNAVAILABLE` from the service, the desktop's and the CLI's message, a failed check in `blitz doctor`) says how to fix it or opt out.

Plugin micro-CLIs run in isolated `ScriptBox` sandboxes with clean environment variables and no network access by default. Commands that declare `writes_workspace = true` execute inside an isolated staging directory (`wsCopy`), blocking access to hidden or protected paths (`.env`, `.git`, keys) and presenting a unified diff before applying changes (toggleable via `review_writes`). Plugin trust is pinned globally to SHA-256 content hashes (`~/.blitz/plugin-trust.json`), invalidating upon file tamper or symlink introduction (`PLG-45`), and agent execution of plugin commands (`run_plugin_command`) requires explicit user opt-in (`allow_agent_tools`). See [Plugins](plugins.md).

On macOS, commands can't read inside your personal folders (Desktop, Documents, Downloads, Movies, Music, Pictures), iCloud Drive, Mail, Messages, Contacts, Calendars, Safari's data or other volumes. So a command that searches the disk skips them instead of making macOS ask whether Blitz may access them. A workspace inside one of them, such as a project in `~/Documents`, still works. To let commands read another folder there, add it to `read_only_paths`. On every system, a search of the whole disk or your home folder (`find / -name …`, `find ~`) is refused: agents find programs with `command -v`.

On Linux, install `bubblewrap` and allow unprivileged user namespaces. Ubuntu 24.04 restricts them through AppArmor (`sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`, or an AppArmor profile for bwrap), and Docker's default seccomp profile blocks them. The narrowest fix is `blitz security fix-apparmor` (or **Allow bubblewrap** in the desktop's Settings › System › Service): it installs an AppArmor profile, `/etc/apparmor.d/blitz-bwrap`, that lets bwrap alone create user namespaces while every other program stays restricted, asking for your password once (`blitz security` says what it finds; it shows the commands if you'd rather run them yourself). It does this only for a system `bwrap` (owned by root, in folders only root can change), never one in a folder of yours such as `~/.local/bin`. Until then Blitz won't run commands on Linux; to run them unsandboxed instead, set `[sandbox] shell = "auto"` in `~/.blitz/.env.toml` (`/sandbox` and `blitz doctor` then say why it's off). Settings files that `blitz config init` wrote before this change say `shell = "auto"` themselves, and keep it. bubblewrap can only hide paths that exist when a command starts, so a blocked file that a command creates is visible to that same command; macOS blocks it at once.

On Windows, commands run in PowerShell (PowerShell 7's `pwsh` when it's installed, else Windows PowerShell; `tools.command_shell` picks `cmd`, `bash` or a path instead), and the sandbox runs each one with a restricted copy of your sign-in that can write, create and delete only in the writable roots, the temporary folder, the tool caches in `%LOCALAPPDATA%` and your home folder (Go's, pip's, uv's, npm's, pnpm's, Yarn's, Playwright's and PowerShell's) and `shell_writable_paths`; read-only paths and blocked paths that name one folder can't be written either. Blitz allows those folders to a security identifier of its own, kept in `~/.blitz/run/windows-sandbox-sid`, by adding an entry to each folder's permissions the first time (in a big workspace this takes a moment, once); remove them with `icacls <folder> /remove <that SID>`. Folders that let everyone write (such as `C:\Users\Public`) aren't protected either: PowerShell can't start without that. PowerShell puts itself in ConstrainedLanguage mode under the sandbox: commands, pipelines, cmdlets and programs run as usual, but `Add-Type` and most direct .NET calls don't, and output isn't switched to UTF-8. Unlike macOS and Linux, reading isn't limited and `allow_network = false` doesn't turn the network off: `/sandbox` and `blitz doctor` say so. Programs that write elsewhere (to the registry under HKCU, a global npm install, Docker's pipe) fail in the sandbox: add the folder to `shell_writable_paths`, or switch to unsafe mode for that command. Skill scripts don't run on Windows yet.

## Background processes

Background processes never outlive Blitz. Exiting with processes running asks whether to kill them or wait; a second Ctrl+C force-quits. Each process group is guarded so it's killed if Blitz dies, even by `SIGKILL`.

**Ones that look bad.** Blitz watches what each process and its children use, and flags one that has kept a core busy for 2 minutes (**Busy**), that's over 2 GB or keeps growing (**Memory**), or whose chat was deleted or has been quiet for 2 hours (**Left running**). A flag only tells you; nothing is stopped for you. Change the limits under `[processes]` (`cpu_percent`, `busy_for`, `memory_mb`, `growth_window`, `left_after`). CPU and memory aren't measured on Windows.

**In the app.** The board icon at the far left of the status bar turns green while processes run (amber when one is flagged, grey when none do); hover over it for how many. Click it for the **Processes** menu: each process under its workspace, with how long it has run, its CPU and memory and its flags. Hover over one for **Stop**, or choose **Stop flagged** to end every flagged one. Pick one, or **Output and details…**, to read its last lines of output.

**In the CLI.** `/processes` lists this workspace's (`/processes all` every workspace's), `/processes log <id>` shows one's output, and `/processes stop <id>`, `/processes stop flagged` or `/processes stop all` stops them.

**From the tray.** The tray's **Processes** menu lists every background process an agent started that's still running, in every open workspace, each with its workspace, what it uses, **Show in Blitz** and **Stop**, so a dev server or a watcher left behind can be found and ended without opening the chat that started it. Its title counts the flagged ones.

## Secrets

Child processes don't inherit credential variables (`sandbox.scrub_env`: `*_API_KEY`, `*_SECRET` and more). Blitz's sign-ins stay its own: `~/.config/gcloud` is blocked, and so is the `ant` command's directory (`~/.config/anthropic`) unless Claude signs in with it. With `[sandbox] share_adc = true` (your settings only; a project can't set it) and a provider on Google Cloud ADC, the agent's commands get that sign-in: each its own copy of the credentials file, named by `GOOGLE_APPLICATION_CREDENTIALS` and removed when the command ends, so code that calls Google Cloud works from them. The copy holds a refresh token, which a command with the network could send anywhere: turn it on only for workspaces you trust. The audit log, the diagnostic log and telemetry mask secrets. Sessions, history, approvals and audit files are owner-only.

**Keys in commits.** A repository Blitz sets up (`/setup`, or the window's **Make it a repository**) gets a pre-commit hook, `.githooks/pre-commit`, that stops a commit adding an API key, a token or a private key, and names the file and line with the value masked. Commit the `.githooks` folder so collaborators get it (`git config core.hooksPath .githooks` in their clone). For a repository you already have: **Changes › Protect against committing keys**, or `blitz security install-hook`. A false alarm: add `blitz:allow-secret` to the line, or `git commit --no-verify`. A repository that uses husky or pre-commit is left alone: add `blitz security scan-secrets --staged` to its hooks.

## Checkpoints and undo

Before a file tool changes a file, Blitz keeps a copy, grouped by prompt, so `/undo` can put it back. `/undo` takes back the latest turn of the chat you run it from, including what its sub-agents and background tasks changed; another chat's turns in the same workspace are left alone, and a chat with nothing of its own to undo says so. Checkpoints are kept between runs in `~/.blitz/checkpoints/<workspace>/` (owner-only, stored by content hash), up to `[checkpoints] max_bytes` (64 MiB) and `max_age_days` (30). `/rewind` goes back to before any earlier prompt: its files, the conversation, or both. Only the file tools' changes are tracked: if a file changed since, by a command or by you, `/undo` stops and says so (`--force` overwrites).

## Audit log

`~/.blitz/audit/audit-YYYY-MM-DD.jsonl` records prompts, tool calls and results, approvals, denials, hook decisions and undos, plus your own `!` commands and `/search web` queries.

## Web

`web_fetch` only reaches public addresses, checked after DNS resolution and on every redirect: no `localhost`, private ranges or cloud metadata. It needs approval per host unless the host is in `web.allow_domains`, and caps the response size. The agent's `web_search` asks before each query leaves your machine. A model with its provider's own search, fetch or code execution uses those instead, without asking: they run on the provider's side, which already has the conversation. A `deny` rule for `web_search` or `web_fetch`, plan mode (no code execution) and `[tools] provider = false` still apply ([the model's own tools](search.md#the-models-own-tools)). The `browser` tool follows the same rules for every site it opens, and all its traffic goes through Blitz, which refuses local and private addresses unless `browser.allow_local` is set, or, for private ones, the site is one of the browser profile's own ([the browser](search.md#the-browser)).
