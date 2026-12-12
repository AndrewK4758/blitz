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

package plugins

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// CLIProtocol is the only supported plugin micro-CLI contract version (PLG-50).
// Implements: PLG-50
const CLIProtocol = "blitz-plugin-cli/v1"

// DefaultCLITimeout and MaxCLITimeout bound micro-CLI command execution (PLG-50).
const (
	DefaultCLITimeout = 60 * time.Second
	MaxCLITimeout     = 5 * time.Minute
)

// RuntimeKind identifies the execution runtime for a plugin micro-CLI (PLG-51).
// Implements: PLG-51
type RuntimeKind string

const (
	// RuntimePython runs a Python entrypoint inside an isolated PyEnvs venv.
	RuntimePython RuntimeKind = "python"
	// RuntimeGo runs a pre-built binary or compiles bundled Go source on demand.
	RuntimeGo RuntimeKind = "go"
)

// CLISpec is cli.toml: an executable micro-CLI bundled with a plugin
// (spec_033_plugins PLG-50, PLG-51).
// Implements: PLG-50, PLG-51
type CLISpec struct {
	Protocol     string       `toml:"protocol"`
	Runtime      RuntimeKind  `toml:"runtime"`
	Entrypoint   string       `toml:"entrypoint"`
	Python       string       `toml:"python"`
	Dependencies []string     `toml:"dependencies"`
	Binary       string       `toml:"binary"`
	Source       string       `toml:"source"`
	Timeout      string       `toml:"timeout"`
	Commands     []CLICommand `toml:"commands"`

	timeout time.Duration
}

// CLICommand is one [[commands]] entry in cli.toml (spec_033_plugins PLG-50).
// Implements: PLG-50
type CLICommand struct {
	Name            string   `toml:"name"`
	Summary         string   `toml:"summary"`
	Usage           string   `toml:"usage"`
	WritesWorkspace bool     `toml:"writes_workspace"`
	WriteScope      []string `toml:"write_scope"`
	Network         bool     `toml:"network"`
	ReloadWorkspace bool     `toml:"reload_workspace"`
}

// TimeoutDuration returns the validated command timeout, defaulting to
// DefaultCLITimeout (60s) and never exceeding MaxCLITimeout (5m).
// Implements: PLG-50
func (c *CLISpec) TimeoutDuration() time.Duration {
	if c == nil {
		return DefaultCLITimeout
	}
	if c.timeout > 0 {
		return c.timeout
	}
	if c.Timeout != "" {
		if d, err := time.ParseDuration(c.Timeout); err == nil && d > 0 {
			return min(d, MaxCLITimeout)
		}
	}
	return DefaultCLITimeout
}

// Command looks up a declared subcommand by name.
// Implements: PLG-50
func (c *CLISpec) Command(name string) (CLICommand, bool) {
	if c == nil {
		return CLICommand{}, false
	}
	for _, cmd := range c.Commands {
		if cmd.Name == name {
			return cmd, true
		}
	}
	return CLICommand{}, false
}

// ResolvedBinary expands {os} and {arch} placeholders in c.Binary for the
// given GOOS and GOARCH.
// Implements: PLG-51
func (c *CLISpec) ResolvedBinary(goos, goarch string) string {
	if c == nil || c.Binary == "" {
		return ""
	}
	return strings.NewReplacer("{os}", goos, "{arch}", goarch).Replace(c.Binary)
}

// summaryLines renders human-readable summary lines describing the micro-CLI
// runtime, dependencies, and declared commands for install/trust review.
// Implements: PLG-50, PLG-51
func (c *CLISpec) summaryLines() []string {
	var details []string
	switch c.Runtime {
	case RuntimePython:
		details = append(details, fmt.Sprintf("python: %s", c.Entrypoint))
		if c.Python != "" {
			details = append(details, "python "+c.Python)
		}
		if len(c.Dependencies) > 0 {
			details = append(details, "dependencies: "+strings.Join(c.Dependencies, ", "))
		}
	case RuntimeGo:
		var targets []string
		if c.Binary != "" {
			targets = append(targets, c.Binary)
		}
		if c.Source != "" {
			targets = append(targets, "source "+c.Source)
		}
		details = append(details, fmt.Sprintf("go: %s", strings.Join(targets, ", ")))
	}
	lines := []string{fmt.Sprintf("runs code: CLI (%s)", strings.Join(details, "; "))}
	for _, cmd := range c.Commands {
		lines = append(lines, cmd.summaryLine())
	}
	return lines
}

func (cmd CLICommand) summaryLine() string {
	var flags []string
	if cmd.WritesWorkspace {
		flags = append(flags, "writes_workspace")
	}
	if cmd.Network {
		flags = append(flags, "network")
	}
	line := "runs code: CLI command " + cmd.Name
	if len(flags) > 0 {
		line += " [" + strings.Join(flags, ", ") + "]"
	}
	if cmd.Summary != "" {
		line += ": " + cmd.Summary
	}
	return line
}

// pep440ClauseRE matches a single PEP 440 version specifier clause
// (e.g. ">=3.11", "<3.13", "~=3.11", "==3.12.*").
var pep440ClauseRE = regexp.MustCompile(`^\s*(~=|===|==|!=|<=|>=|<|>)\s*([0-9][0-9.]*)(\.\*)?\s*$`)

// readCLI decodes and validates cli.toml inside dir (PLG-43, PLG-50, PLG-51).
// Implements: PLG-50, PLG-51
func readCLI(dir string) (*CLISpec, error) {
	path := filepath.Join(dir, CLIFile)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("must be a regular file")
	}
	var c CLISpec
	md, err := toml.DecodeFile(path, &c)
	if err == nil {
		err = undecodedHint(md, "")
	}
	if err != nil {
		return nil, err
	}
	if err := validateCLISpec(dir, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func validateCLISpec(dir string, c *CLISpec) error {
	if c.Protocol != CLIProtocol {
		return fmt.Errorf("protocol %q: want %q", c.Protocol, CLIProtocol)
	}
	d, err := parseCLITimeout(c.Timeout)
	if err != nil {
		return err
	}
	c.timeout = d
	switch c.Runtime {
	case RuntimePython:
		if err := validatePythonCLI(dir, c); err != nil {
			return err
		}
	case RuntimeGo:
		if err := validateGoCLI(dir, c); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported runtime %q (want %q or %q)", c.Runtime, RuntimePython, RuntimeGo)
	}
	return validateCLICommands(c.Commands)
}

func parseCLITimeout(raw string) (time.Duration, error) {
	if raw == "" {
		return DefaultCLITimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("timeout %q: %w", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("timeout %q must be positive", raw)
	}
	if d > MaxCLITimeout {
		return 0, fmt.Errorf("timeout %s exceeds maximum %s", d, MaxCLITimeout)
	}
	return d, nil
}

func validatePythonCLI(dir string, c *CLISpec) error {
	if c.Binary != "" || c.Source != "" {
		return errors.New("binary and source are only valid for runtime = \"go\"")
	}
	if c.Entrypoint == "" {
		return errors.New("python runtime requires entrypoint")
	}
	full, err := confinedRelPath(dir, c.Entrypoint)
	if err != nil {
		return fmt.Errorf("entrypoint %q: %w", c.Entrypoint, err)
	}
	info, err := os.Lstat(full)
	if err != nil {
		return fmt.Errorf("entrypoint %q: %w", c.Entrypoint, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("entrypoint %q must be a regular file", c.Entrypoint)
	}
	if !withinDir(dir, full) {
		return fmt.Errorf("entrypoint %q escapes plugin directory", c.Entrypoint)
	}
	if c.Python != "" {
		if err := validatePEP440(c.Python); err != nil {
			return err
		}
	}
	return validateDependencies(c.Dependencies)
}

func validateDependencies(deps []string) error {
	for _, dep := range deps {
		trimmed := strings.TrimSpace(dep)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.ContainsAny(dep, "\r\n\x00") {
			return fmt.Errorf("invalid dependency %q", dep)
		}
	}
	return nil
}

func validateGoCLI(dir string, c *CLISpec) error {
	if c.Entrypoint != "" || c.Python != "" || len(c.Dependencies) > 0 {
		return errors.New("entrypoint, python, and dependencies are only valid for runtime = \"python\"")
	}
	if c.Binary == "" && c.Source == "" {
		return errors.New("go runtime requires binary or source")
	}
	var hasBinary, hasSource bool
	if c.Binary != "" {
		var err error
		hasBinary, err = validateGoBinary(dir, c)
		if err != nil {
			return err
		}
	}
	if c.Source != "" {
		var err error
		hasSource, err = validateGoSource(dir, c.Source)
		if err != nil {
			return err
		}
	}
	if !hasBinary && !hasSource {
		return fmt.Errorf("go runtime: neither binary (%q for %s/%s) nor source (%q) exists in plugin directory",
			c.ResolvedBinary(runtime.GOOS, runtime.GOARCH), runtime.GOOS, runtime.GOARCH, c.Source)
	}
	return nil
}

func validateGoBinary(dir string, c *CLISpec) (bool, error) {
	resolved := c.ResolvedBinary(runtime.GOOS, runtime.GOARCH)
	full, err := confinedRelPath(dir, resolved)
	if err != nil {
		return false, fmt.Errorf("binary %q: %w", c.Binary, err)
	}
	candidates := []string{full}
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(full), ".exe") {
		candidates = append(candidates, full+".exe")
	}
	for _, cand := range candidates {
		info, err := os.Lstat(cand)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("binary %q: %w", resolved, err)
		}
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("binary %q must be a regular file", resolved)
		}
		if !withinDir(dir, cand) {
			return false, fmt.Errorf("binary %q escapes plugin directory", resolved)
		}
		return true, nil
	}
	return false, nil
}

func validateGoSource(dir, source string) (bool, error) {
	full, err := confinedRelPath(dir, source)
	if err != nil {
		return false, fmt.Errorf("source %q: %w", source, err)
	}
	info, err := os.Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("source %q: %w", source, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		return false, fmt.Errorf("source %q must be a directory or regular file", source)
	}
	if !withinDir(dir, full) {
		return false, fmt.Errorf("source %q escapes plugin directory", source)
	}
	return true, nil
}

func validateCLICommands(cmds []CLICommand) error {
	if len(cmds) == 0 {
		return errors.New("at least one [[commands]] entry is required")
	}
	seen := make(map[string]struct{}, len(cmds))
	for _, cmd := range cmds {
		if !validName.MatchString(cmd.Name) {
			return fmt.Errorf("command name %q: lower-case letters, digits, '.', '_' and '-'", cmd.Name)
		}
		if _, dup := seen[cmd.Name]; dup {
			return fmt.Errorf("duplicate command %q", cmd.Name)
		}
		seen[cmd.Name] = struct{}{}
		for _, glob := range cmd.WriteScope {
			if err := validateWriteScopeGlob(glob); err != nil {
				return fmt.Errorf("command %q write_scope %q: %w", cmd.Name, glob, err)
			}
		}
	}
	return nil
}

func validateWriteScopeGlob(glob string) error {
	if strings.TrimSpace(glob) == "" {
		return errors.New("must not be empty")
	}
	if strings.ContainsRune(glob, '\x00') {
		return errors.New("must not contain NUL")
	}
	if strings.HasPrefix(glob, "/") || strings.HasPrefix(glob, "\\") || filepath.IsAbs(glob) {
		return errors.New("must be a relative glob")
	}
	slash := strings.ReplaceAll(glob, "\\", "/")
	if slices.Contains(strings.Split(slash, "/"), "..") {
		return errors.New("must not contain '..'")
	}
	if _, err := filepath.Match(slash, ""); err != nil {
		return fmt.Errorf("invalid glob syntax: %w", err)
	}
	return nil
}

func validatePEP440(spec string) error {
	for _, clause := range strings.Split(spec, ",") {
		if strings.TrimSpace(clause) == "" {
			return fmt.Errorf("python %q: empty specifier clause", spec)
		}
		m := pep440ClauseRE.FindStringSubmatch(clause)
		if m == nil {
			return fmt.Errorf("python %q: invalid PEP 440 specifier %q", spec, strings.TrimSpace(clause))
		}
		if m[1] == "~=" && !strings.Contains(strings.Trim(m[2], "."), ".") {
			return fmt.Errorf("python %q: ~= requires at least major.minor", spec)
		}
	}
	return nil
}

// confinedRelPath verifies raw is a relative path that cannot escape dir.
func confinedRelPath(dir, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("path must not be empty")
	}
	if strings.ContainsRune(raw, '\x00') {
		return "", errors.New("path must not contain NUL")
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") || filepath.IsAbs(raw) {
		return "", errors.New("must be a relative path inside the plugin directory")
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	if slices.Contains(strings.Split(slash, "/"), "..") {
		return "", errors.New("must not contain '..'")
	}
	rel := filepath.FromSlash(slash)
	if !filepath.IsLocal(rel) {
		return "", errors.New("escapes plugin directory")
	}
	return filepath.Join(dir, rel), nil
}

// withinDir reports whether target resolves inside dir after following
// symbolic links.
func withinDir(dir, target string) bool {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realDir, realTarget)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
