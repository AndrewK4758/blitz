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

package skills

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/retail-cortex/blitz/pkg/config"
)

// Evaluation is what a skill may do under a host policy: for each setting,
// the stricter of what the skill asks for and what the policy allows.
type Evaluation struct {
	Tier   HITLTier // approval tier its scripts run at
	Bypass bool     // Tier0BypassAll granted: the skill asked and the policy allows it
	// Network is granted: the skill asked (custom_hints.network) and is on
	// the policy's allowlist.
	Network bool
	// Env are the host environment variables the skill asked for that the
	// policy passes through; Withheld are the ones it doesn't.
	Env, Withheld []string
	Hash          string // ContentHash, "" if it couldn't be computed
	Scripts       []ScriptVerdict
	// NeedsReview means the skill's scripts, on disk, weren't reviewed and
	// trusted with this content (SK-108): each run asks first.
	NeedsReview bool
	// Blocked are reasons none of the skill's scripts may run.
	Blocked []string
}

// ScriptVerdict is whether one script may run, and with what limits.
type ScriptVerdict struct {
	Name           string
	Allowed        bool
	Reasons        []string // why it may not run
	TimeoutSeconds int      // capped by the policy
	Dependencies   []string
}

// Runnable reports whether any script may run.
func (e Evaluation) Runnable() bool {
	for _, s := range e.Scripts {
		if s.Allowed {
			return true
		}
	}
	return false
}

// goos is the operating system scripts run on (a variable for tests).
var goos = runtime.GOOS

// platformReason is why a script of language can't run on os ("" when it
// can): shell scripts need macOS or Linux, cmd scripts Windows.
func platformReason(l ScriptLanguage, os string) string {
	switch {
	case l.Platform() == "unix" && os == "windows":
		return "shell scripts run on macOS and Linux, not Windows"
	case l.Platform() == "windows" && os != "windows":
		return "cmd scripts run on Windows only"
	}
	return ""
}

// Evaluate applies policy p to skill s.
func Evaluate(s *Skill, p config.SkillPolicy) Evaluation {
	var ev Evaluation
	block := func(format string, args ...any) { ev.Blocked = append(ev.Blocked, fmt.Sprintf(format, args...)) }

	for _, prob := range s.Problems {
		block("definition: %s", prob)
	}
	if h, err := s.ContentHash(); err == nil {
		ev.Hash = h
	} else if len(s.Scripts) > 0 {
		block("content can't be hashed: %v", err)
	}
	if root := untrustedRoot(s, p.UntrustedRoots); root != "" {
		if s.OriginRoot != "" {
			block("it's in external directory (%s), whose scripts aren't trusted yet: blitz trust or review skill scripts", root)
		} else {
			block("it's the project's (%s), whose settings aren't trusted: blitz trust", root)
		}
	}
	if len(s.Scripts) > 0 && s.hostDir != "" && p.Reviewed != nil && !p.Reviewed(s.hostDir, ev.Hash) {
		ev.NeedsReview = true // built-in skills are Blitz's own
	}
	if len(p.TrustedHashes) > 0 && !slices.Contains(p.TrustedHashes, ev.Hash) {
		block("its content (%s) isn't in skills.policy.trusted_hashes", orNone(ev.Hash))
	}
	for _, t := range s.ToolRequirements {
		scopes := t.Scopes
		if len(scopes) == 0 {
			scopes = []string{""}
		}
		for _, sc := range scopes {
			ref := t.Name
			if sc != "" {
				ref += ":" + sc
			}
			if g := matchAny(p.DenyTools, ref); g != "" {
				block("needs %s, denied by skills.policy.deny_tools (%s)", ref, g)
			}
		}
	}

	ev.Tier, ev.Bypass = effectiveTier(s, p)

	hints := s.ExecutionHints
	if hints.NeedsNetwork() {
		if strings.EqualFold(p.Network, "allowlist") && slices.Contains(p.NetworkAllow, s.Name) {
			ev.Network = true
		} else {
			block("needs the network, which skills.policy doesn't allow it (network_allow)")
		}
	}
	if hints != nil {
		for _, name := range hints.EnvironmentVariables {
			if matchAny(p.EnvPassthrough, name) != "" {
				ev.Env = append(ev.Env, name)
			} else {
				ev.Withheld = append(ev.Withheld, name)
			}
		}
	}

	for _, sc := range s.Scripts {
		v := ScriptVerdict{Name: sc.Name, Dependencies: sc.Dependencies, Reasons: slices.Clone(ev.Blocked)}
		if s.confined && sc.RelativePath != "" && (!inBundle(sc.RelativePath) || s.isBlockedBundlePath(sc.RelativePath)) {
			v.Reasons = append(v.Reasons, fmt.Sprintf("script %q is blocked by sandbox policy", sc.RelativePath))
		}
		if sc.Language == LanguageBuiltin {
			if s.HostDir() != "" {
				v.Reasons = append(v.Reasons, "builtin scripts are only available to built-in skills")
			}
		} else if !slices.ContainsFunc(p.Languages, func(l string) bool { return strings.EqualFold(l, string(sc.Language)) }) {
			v.Reasons = append(v.Reasons, fmt.Sprintf("language %q isn't in skills.policy.languages", orNone(string(sc.Language))))
		}
		if r := platformReason(sc.Language, goos); r != "" {
			v.Reasons = append(v.Reasons, r)
		}
		v.TimeoutSeconds = sc.TimeoutSeconds
		if v.TimeoutSeconds == 0 && hints != nil {
			v.TimeoutSeconds = hints.TimeoutSeconds
		}
		if p.MaxTimeoutSeconds > 0 && (v.TimeoutSeconds == 0 || v.TimeoutSeconds > p.MaxTimeoutSeconds) {
			v.TimeoutSeconds = p.MaxTimeoutSeconds
		}
		check := checkDependency
		if sc.Language.Node() {
			check = checkNPMDependency
		}
		for _, dep := range sc.Dependencies {
			if r := check(dep, p.Packages); r != "" {
				v.Reasons = append(v.Reasons, r)
			}
		}
		v.Allowed = len(v.Reasons) == 0
		ev.Scripts = append(ev.Scripts, v)
	}
	return ev
}

// effectiveTier is the stricter of the skill's declared tier and the
// policy's minimum. Tier 0 (no approval) needs both the skill and the
// policy to allow a bypass; otherwise it becomes tier 3.
func effectiveTier(s *Skill, p config.SkillPolicy) (HITLTier, bool) {
	declared := s.DeclaredTier()
	if declared == Tier0BypassAll {
		if p.AllowHITLBypass && s.ExecutionHints != nil && s.ExecutionHints.AllowHITLBypass {
			return Tier0BypassAll, true
		}
		return Tier3MandatoryApproval, false
	}
	floor := Tier1AutoRead + HITLTier(max(p.MinHITLTier-1, 0)) // min_hitl_tier 0 or 1 -> tier 1
	floor = min(floor, Tier3MandatoryApproval)
	return max(declared, floor), false
}

// requirementRE is a plain PEP 508 requirement: a name, optional extras,
// and version specifiers. URLs, paths and pip options are not.
var requirementRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(\[[A-Za-z0-9._,\s-]+\])?\s*((?:[<>=!~]=?|===)\s*[A-Za-z0-9.*+!_-]+(?:\s*,\s*(?:[<>=!~]=?|===)\s*[A-Za-z0-9.*+!_-]+)*)?\s*(;.*)?$`)

// checkDependency returns why dep isn't allowed, or "".
func checkDependency(dep string, p config.PackagePolicy) string {
	m := requirementRE.FindStringSubmatch(strings.TrimSpace(dep))
	if m == nil {
		return fmt.Sprintf("dependency %q isn't a plain package requirement (URLs, paths and pip options aren't allowed)", dep)
	}
	name := normalizePackage(m[1])
	if g := matchAny(normalizeAll(p.Deny), name); g != "" {
		return fmt.Sprintf("dependency %s is denied by skills.policy.packages.deny (%s)", name, g)
	}
	if len(p.Allow) > 0 && matchAny(normalizeAll(p.Allow), name) == "" {
		return fmt.Sprintf("dependency %s isn't in skills.policy.packages.allow", name)
	}
	if p.RequireHashes && !exactPin(m[3]) {
		return fmt.Sprintf("dependency %q must be pinned with == (skills.policy.packages.require_hashes)", dep)
	}
	return ""
}

// npmSpecRE is a plain npm dependency: a (possibly scoped) name and an
// optional version or range. Tarballs, git, file and alias specs are not.
var npmSpecRE = regexp.MustCompile(`^((?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*)(?:@([0-9A-Za-z.^~<>=|*+\s-]+))?$`)

// exactVersionRE is one exact semver version.
var exactVersionRE = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`)

// checkNPMDependency is checkDependency for a TypeScript script's npm
// packages, under [skills.policy.packages.npm] (BL-SK-01).
func checkNPMDependency(dep string, p config.PackagePolicy) string {
	m := npmSpecRE.FindStringSubmatch(strings.TrimSpace(dep))
	if m == nil {
		return fmt.Sprintf("dependency %q isn't a plain npm package (name or name@version; tarballs, git and file specs aren't allowed)", dep)
	}
	name := m[1]
	if g := matchAny(p.NPM.Deny, name); g != "" {
		return fmt.Sprintf("dependency %s is denied by skills.policy.packages.npm.deny (%s)", name, g)
	}
	if len(p.NPM.Allow) > 0 && matchAny(p.NPM.Allow, name) == "" {
		return fmt.Sprintf("dependency %s isn't in skills.policy.packages.npm.allow", name)
	}
	if p.NPM.RequireExact && !exactVersionRE.MatchString(strings.TrimSpace(m[2])) {
		return fmt.Sprintf("dependency %q must name an exact version, name@1.2.3 (skills.policy.packages.npm.require_exact)", dep)
	}
	return ""
}

func exactPin(spec string) bool {
	spec = strings.TrimSpace(spec)
	return strings.HasPrefix(spec, "==") && !strings.Contains(spec, ",") && !strings.Contains(spec, "*")
}

var packageSepRE = regexp.MustCompile(`[-_.]+`)

// normalizePackage is a package name's canonical form (PEP 503).
func normalizePackage(name string) string {
	return packageSepRE.ReplaceAllString(strings.ToLower(name), "-")
}

func normalizeAll(globs []string) []string {
	out := make([]string, len(globs))
	for i, g := range globs {
		out[i] = normalizePackage(g)
	}
	return out
}

// matchAny returns the first glob that matches s (case-insensitively), or "".
func matchAny(globs []string, s string) string {
	for _, g := range globs {
		if ok, _ := path.Match(strings.ToLower(g), strings.ToLower(s)); ok {
			return g
		}
	}
	return ""
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// untrustedRoot is the root in roots that skill s lies in, or "".
func untrustedRoot(s *Skill, roots []string) string {
	dir := s.HostDir()
	if dir == "" {
		return ""
	}
	dirClean := filepath.Clean(dir)
	dirReal := dirClean
	if real, err := filepath.EvalSymlinks(dirClean); err == nil {
		dirReal = real
	}
	fold := goos == "windows" || goos == "darwin"
	relUnder := func(root, cand string) bool {
		r, c := filepath.Clean(root), filepath.Clean(cand)
		if fold {
			r, c = strings.ToLower(r), strings.ToLower(c)
		}
		rel, err := filepath.Rel(r, c)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
	}
	for _, r := range roots {
		if r == "" {
			continue
		}
		if relUnder(r, dirClean) || relUnder(r, dirReal) {
			return r
		}
		if rReal, err := filepath.EvalSymlinks(r); err == nil && (relUnder(rReal, dirClean) || relUnder(rReal, dirReal)) {
			return r
		}
	}
	return ""
}
