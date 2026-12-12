// Copyright 2026 Retail Cortex
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"

	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/engine/commands"
	"github.com/retail-cortex/blitz/pkg/engine/runtime"
	"github.com/retail-cortex/blitz/pkg/engine/skills"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

type commandDir struct {
	dir, source string
	originRoot  string
	subDir      string
	readOnly    bool
}

// commandDirs are where command files live, with their source: context-enabled
// external directories first, then the user's own, plugins, and finally the
// workspace's (later entries win).
func (w *Workspace) commandDirs() []commandDir {
	var out []commandDir
	states := w.contextExternalDirs()
	for i := len(states) - 1; i >= 0; i-- {
		st := states[i]
		if st.FilesOnly || st.Dir == "" {
			continue
		}
		for _, d := range []string{".blitz/commands", ".claude/commands", ".agents/workflows"} {
			out = append(out, commandDir{
				dir:        filepath.Join(st.Dir, filepath.FromSlash(d)),
				source:     "external",
				originRoot: st.Dir,
				subDir:     d,
				readOnly:   !st.Writable,
			})
		}
	}
	out = append(out, commandDir{dir: config.ExpandHome("~/.blitz/commands"), source: "user"})
	w.cfgMu.RLock()
	pluginCmdDirs := slices.Clone(w.cfg.PluginCommandDirs)
	w.cfgMu.RUnlock()
	for _, d := range pluginCmdDirs { // plugins' before the project's, which win
		out = append(out, commandDir{dir: d.Dir, source: "plugin " + d.Plugin})
	}
	for _, d := range []string{".blitz/commands", ".claude/commands", ".agents/workflows"} {
		out = append(out, commandDir{dir: filepath.Join(w.Dir(), filepath.FromSlash(d)), source: "project"})
	}
	return out
}

// skillTools are the tools /skill-name allows (SK-82a): the skill's
// allowed-tools (or Castor's allowed_tools), read as a command's, and the
// skill tools that read its files and run its scripts; none when it names
// none (no limit).
func skillTools(s *skills.Skill) []string {
	list := commands.ToolList(cmp.Or(s.AllowedTools, s.AllowedToolsLegacy))
	if len(list) == 0 {
		return nil
	}
	return append(list, "activate_skill", "read_skill_file", "run_skill_script")
}

// commands returns every command by name: bundled, then skills (as
// /skill-name), then the user's and the project's, a later one winning.
// Files are read each time, so a new command works without restarting.
func (w *Workspace) commands() (map[string]commands.Command, error) {
	byName := map[string]commands.Command{}
	for _, c := range commands.Bundled() {
		byName[c.Name] = c
	}
	for _, s := range w.skills.List() {
		name := strings.ToLower(s.Name)
		if _, taken := byName[name]; taken || !commands.ValidName(name) {
			continue
		}
		body := fmt.Sprintf("Use the skill %q for this request: $ARGUMENTS\n\nThe skill's instructions:\n\n%s", s.Name, s.Content)
		if s.OriginRoot != "" {
			mode := cmp.Or(s.Mode, string(config.ModeReadOnly))
			body = fmt.Sprintf("Use the skill %q [external: %s, %s] for this request: $ARGUMENTS\n\nThe skill's instructions:\n\n%s", s.Name, s.OriginRoot, mode, s.Content)
		}
		byName[name] = commands.Command{
			Name: name, Description: s.Description, ArgumentHint: s.ArgumentHint, Source: "skill",
			OriginRoot:   s.OriginRoot,
			ReadOnly:     s.OriginRoot != "" && s.Mode != string(config.ModeReadWrite),
			Body:         body,
			AllowedTools: skillTools(s),
		}
	}
	var errs []error
	for _, d := range w.commandDirs() {
		var (
			list []commands.Command
			err  error
		)
		if d.originRoot != "" {
			list, err = w.loadExternalCommands(d.originRoot, d.subDir, d.source)
		} else {
			list, err = commands.Load(d.dir, d.source)
		}
		if err != nil {
			errs = append(errs, err)
		}
		for _, c := range list {
			c.OriginRoot = d.originRoot
			c.ReadOnly = d.readOnly
			byName[c.Name] = c
		}
	}
	return byName, errors.Join(errs...)
}

// ListCommands returns the custom slash commands, by name. Files that
// don't parse are reported through the workspace's warnings.
func (w *Workspace) ListCommands() []api.CommandInfo {
	byName, err := w.commands()
	if err != nil {
		w.warnOnce(err.Error())
	}
	out := make([]api.CommandInfo, 0, len(byName))
	for _, c := range byName {
		out = append(out, api.CommandInfo{Name: c.Name, Description: c.Description, ArgumentHint: c.ArgumentHint, Source: c.Source, OriginRoot: c.OriginRoot, ReadOnly: c.ReadOnly})
	}
	// Workflows run as /name (spec_043_workflows), over a command of the same name.
	for _, f := range w.Workflows() {
		out = slices.DeleteFunc(out, func(c api.CommandInfo) bool { return c.Name == f.Name })
		originRoot, readOnly := w.externalCommandOrigin(f.Path)
		out = append(out, api.CommandInfo{Name: f.Name, Description: cmp.Or(f.Description, i18n.T("flow.command")), ArgumentHint: i18n.T("flow.argument"), Source: "workflow", OriginRoot: originRoot, ReadOnly: readOnly})
	}
	// MCP servers' prompts, as /mcp__<server>__<prompt> (PAR-MCP-03).
	for _, p := range w.tools.MCP().Prompts(context.Background(), mcpPromptWait) {
		hint := ""
		for _, a := range p.Arguments {
			hint += " " + a + "="
		}
		out = append(out, api.CommandInfo{Name: p.Command(), Description: p.Description, ArgumentHint: strings.TrimSpace(hint), Source: "mcp:" + p.Server})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// expandCommand turns a turn whose Text is "/name args" into the
// command's prompt and the options its frontmatter asks for.
func (w *Workspace) expandCommand(ctx context.Context, t *api.Turn) ([]runtime.ExecOption, error) {
	line := strings.TrimPrefix(strings.TrimSpace(t.Text), "/")
	name, args, _ := strings.Cut(line, " ")
	name, args = commands.Alias(strings.ToLower(name), args)
	if strings.HasPrefix(name, "mcp__") {
		prompt, err := w.mcpPrompt(ctx, name, args)
		if err != nil {
			return nil, err
		}
		t.Prompt = prompt
		return nil, nil
	}
	byName, _ := w.commands()
	c, ok := byName[name]
	if !ok {
		return nil, fmt.Errorf("%w: /%s", api.ErrUnknownCommand, name)
	}
	t.Prompt = c.Expand(args)
	if c.Plan { // read-only, with the command's own instructions
		t.ReadOnly = "/" + name
	}
	var opts []runtime.ExecOption
	if c.Agent != "" {
		if _, ok := w.agents.Get(c.Agent); !ok {
			return nil, &api.UnknownAgentError{Name: c.Agent}
		}
		opts = append(opts, runtime.WithAgent(c.Agent))
	}
	if c.Model != "" {
		llm, err := w.newModel(ctx, w.settings(), c.Model)
		if err != nil {
			return nil, fmt.Errorf("/%s: model %q: %s", name, c.Model, ModelErrorSummary(err, w.settings()))
		}
		opts = append(opts, runtime.WithModel(llm))
	}
	if c.AllowedTools != nil {
		opts = append(opts, runtime.WithAllowedTools(c.AllowedTools))
	}
	return opts, nil
}

// mcpPromptWait bounds how long listing commands waits for each MCP
// server's prompts.
const mcpPromptWait = 5 * time.Second

// mcpPrompt runs the MCP prompt /mcp__<server>__<prompt> names, with args
// given as name=value, or in the prompt's order.
func (w *Workspace) mcpPrompt(ctx context.Context, command, args string) (string, error) {
	for _, p := range w.tools.MCP().Prompts(ctx, mcpPromptWait) {
		if !strings.EqualFold(p.Command(), command) {
			continue
		}
		values := map[string]string{}
		next := 0
		for _, word := range strings.Fields(args) {
			if k, v, ok := strings.Cut(word, "="); ok && slices.Contains(p.Arguments, k) {
				values[k] = v
				continue
			}
			for next < len(p.Arguments) && values[p.Arguments[next]] != "" {
				next++
			}
			if next == len(p.Arguments) {
				return "", fmt.Errorf("/%s takes %d arguments: %s", command, len(p.Arguments), strings.Join(p.Arguments, ", "))
			}
			values[p.Arguments[next]] = word
		}
		for _, r := range p.Required {
			if values[r] == "" {
				return "", fmt.Errorf("/%s needs %s=", command, r)
			}
		}
		return w.tools.MCP().GetPrompt(ctx, p.Server, p.Name, values)
	}
	return "", fmt.Errorf("%w: /%s", api.ErrUnknownCommand, command)
}
