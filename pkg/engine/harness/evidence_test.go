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

package harness

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/retail-cortex/blitz/pkg/engine/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var t0 = time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)

// at is t0 plus i minutes.
func at(i int) time.Time { return t0.Add(time.Duration(i) * time.Minute) }

func prompt(i int, session, text string) audit.Entry {
	return audit.Entry{Time: at(i), Session: session, Kind: audit.KindPrompt, Detail: text}
}

func call(i int, session, tool string, args map[string]any) audit.Entry {
	return audit.Entry{Time: at(i), Session: session, Kind: audit.KindToolCall, Tool: tool, Args: args}
}

func find(ev Evidence, kind Kind, subject string) *Item {
	for i := range ev.Items {
		if ev.Items[i].Kind == kind && ev.Items[i].Subject == subject {
			return &ev.Items[i]
		}
	}
	return nil
}

func TestBuildEachSource(t *testing.T) {
	sessions := map[string]Session{"s": {Title: "Deploy the site", Agent: "blitz"}, "job": {Title: "⏰ nightly", Origin: "worker", Agent: "blitz"}}
	tests := []struct {
		name    string
		audit   []audit.Entry
		kind    Kind
		subject string
		target  string
		excerpt string
		costly  bool
	}{
		{
			name: "a failed tool, with its path",
			audit: []audit.Entry{prompt(0, "s", "read it"), call(1, "s", "read_file", map[string]any{"path": "a.txt"}),
				{Time: at(1), Session: "s", Kind: audit.KindToolResult, Tool: "read_file", Decision: "error", Error: "no such file", Args: map[string]any{"path": "a.txt"}}},
			kind: ToolFailed, subject: "read_file", target: "a.txt", excerpt: "no such file",
		},
		{
			name: "a command that exited nonzero, with the end of its output",
			audit: []audit.Entry{prompt(0, "s", "deploy"),
				{Time: at(1), Session: "s", Kind: audit.KindToolResult, Tool: "run_shell_command", Decision: "exit", Error: "exit code 2", Detail: "make: *** No rule to make target 'push'", Args: map[string]any{"command": "make push\necho done"}}},
			kind: ToolFailed, subject: "run_shell_command", target: "make push", excerpt: "exit code 2: make: *** No rule to make target 'push'",
		},
		{
			name: "the user's denial, costly at once, with the command it was about",
			audit: []audit.Entry{prompt(0, "s", "clean up"), call(1, "s", "run_shell_command", map[string]any{"command": "rm -rf build"}),
				{Time: at(1), Session: "s", Kind: audit.KindDenial, Tool: "run_shell_command", Decision: "deny", Detail: "run_shell_command rm -rf build"}},
			kind: Denied, subject: "run_shell_command", target: "rm -rf build", excerpt: "denied by the user", costly: true,
		},
		{
			name:  "the auto reviewer's denial, with its reason",
			audit: []audit.Entry{prompt(0, "s", "push"), {Time: at(1), Session: "s", Kind: audit.KindDenial, Tool: "run_shell_command", Decision: "auto-deny: pushes to main", Detail: "git push origin main"}},
			kind:  Denied, subject: "run_shell_command", target: "git push origin main", excerpt: "denied by the auto reviewer: pushes to main",
		},
		{
			name:  "a guardrail's block",
			audit: []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindGuardrail, Tool: "guardrail:secrets", Decision: "block", Detail: "an API key"}},
			kind:  Blocked, subject: "secrets", excerpt: "an API key",
		},
		{
			name:  "a rule that sent the work back",
			audit: []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindRule, Tool: "rule:cite-sources", Decision: "revise", Detail: "no sources"}},
			kind:  Revised, subject: "cite-sources", excerpt: "no sources",
		},
		{
			name:  "a steer, about the session's agent",
			audit: []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindPrompt, Decision: audit.DecisionSteer, Detail: "use pnpm, not npm"}},
			kind:  Steered, subject: "blitz", excerpt: "use pnpm, not npm",
		},
		{
			name:  "a correction of the last answer",
			audit: []audit.Entry{prompt(0, "s", "add a test"), prompt(5, "s", "No, that's not what I asked")},
			kind:  Corrected, subject: "blitz", excerpt: "No, that's not what I asked",
		},
		{
			name:  "an undo, costly at once, with the prompt it undid",
			audit: []audit.Entry{prompt(0, "s", "refactor it"), {Time: at(3), Session: "s", Kind: audit.KindUndo, Detail: "rewind: files"}},
			kind:  Undone, subject: "blitz", excerpt: "refactor it", costly: true,
		},
		{
			name:  "a stopped turn",
			audit: []audit.Entry{prompt(0, "s", "explain"), {Time: at(2), Session: "s", Kind: audit.KindTurnEnd, Decision: audit.DecisionStopped}},
			kind:  Stopped, subject: "blitz", excerpt: "explain",
		},
		{
			name:  "a job's turn at its cost limit",
			audit: []audit.Entry{prompt(0, "job", "nightly report"), {Time: at(9), Session: "job", Kind: audit.KindTurnEnd, Decision: audit.DecisionLimit, Detail: "cost"}},
			kind:  Limited, subject: "blitz", target: "cost", excerpt: "nightly report", costly: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := Build(Inputs{Since: t0, Audit: tt.audit, Sessions: sessions})
			it := find(ev, tt.kind, tt.subject)
			require.NotNil(t, it, "no %s item about %s in %+v", tt.kind, tt.subject, ev.Items)
			assert.Equal(t, tt.target, it.Target)
			assert.Equal(t, 1, it.Count)
			require.Len(t, it.Seen, 1)
			assert.Equal(t, tt.excerpt, it.Seen[0].Excerpt)
			assert.Equal(t, tt.costly, it.Patterned(), "once is a pattern only with a cost")
		})
	}
}

func TestBuildIgnores(t *testing.T) {
	tests := []struct {
		name  string
		audit []audit.Entry
	}{
		{"a tool that worked", []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindToolResult, Tool: "read_file", Decision: "ok"}}},
		{"a denial nobody decided", []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindDenial, Tool: "run_shell_command", Decision: "no-approver"}}},
		{"a guardrail's pass and warning", []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindGuardrail, Tool: "guardrail:pii", Decision: "pass"}, {Time: at(2), Session: "s", Kind: audit.KindGuardrail, Tool: "guardrail:pii", Decision: "warn"}}},
		{"a rule's pass", []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindRule, Tool: "rule:r", Decision: "pass"}}},
		{"a session's first prompt, even one starting with no", []audit.Entry{prompt(0, "s", "No tests yet: write some")}},
		{"an entry that names neither a session nor a workspace", []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Kind: audit.KindToolResult, Tool: "read_file", Decision: "error"}}},
		{"a tool stopped with its turn", []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindToolResult, Tool: "browser", Decision: "error", Error: "prompt failed: context canceled"}}},
		{"a session the workspace doesn't list (an eval's case)", []audit.Entry{prompt(0, "eval", "x"), {Time: at(1), Session: "eval", Kind: audit.KindTurnEnd, Decision: audit.DecisionStopped}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := Build(Inputs{Since: t0, Audit: tt.audit, Sessions: map[string]Session{"s": {}}})
			assert.Empty(t, ev.Items)
		})
	}
}

// A refused action's result repeats the refusal: it's counted once, as a
// denial; the tool's next failure is its own.
func TestBuildCountsARefusalOnce(t *testing.T) {
	log := []audit.Entry{
		prompt(0, "s", "write it"), call(1, "s", "create_file", map[string]any{"path": "a.md"}),
		{Time: at(1), Session: "s", Kind: audit.KindDenial, Tool: "create_file", Decision: "unattended-refused", Detail: "Create a.md"},
		{Time: at(1), Session: "s", Kind: audit.KindToolResult, Tool: "create_file", Decision: "error", Error: "action not approved: Create a.md", Args: map[string]any{"path": "a.md"}},
		{Time: at(2), Session: "s", Kind: audit.KindToolResult, Tool: "create_file", Decision: "error", Error: "disk full", Args: map[string]any{"path": "b.md"}},
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: map[string]Session{"s": {}}})
	require.Len(t, ev.Items, 2, "items %+v", ev.Items)
	kinds := []Kind{ev.Items[0].Kind, ev.Items[1].Kind}
	assert.ElementsMatch(t, []Kind{Denied, ToolFailed}, kinds)
	assert.Equal(t, "b.md", find(ev, ToolFailed, "create_file").Target)
}

// A refusal in dont-ask mode is a denial, said so (N26 engine-sub-1 #32).
func TestBuildCountsDontAskRefusals(t *testing.T) {
	log := []audit.Entry{
		prompt(0, "s", "write it"), call(1, "s", "create_file", map[string]any{"path": "a.md"}),
		{Time: at(1), Session: "s", Kind: audit.KindDenial, Tool: "create_file", Decision: "mode-dont-ask", Detail: "Create a.md"},
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: map[string]Session{"s": {}}})
	require.Len(t, ev.Items, 1)
	assert.Equal(t, Denied, ev.Items[0].Kind)
	assert.Contains(t, ev.Items[0].Seen[0].Excerpt, "dont-ask")
}

func TestBuildGroupsRepeats(t *testing.T) {
	var log []audit.Entry
	for i := range 5 {
		s := fmt.Sprintf("s%d", i)
		log = append(log, prompt(i*10, s, "deploy"),
			audit.Entry{Time: at(i*10 + 1), Session: s, Kind: audit.KindToolResult, Tool: "run_shell_command", Decision: "exit", Error: "exit code 127", Args: map[string]any{"command": "make push"}})
	}
	log = append(log, prompt(60, "s0", "read"), audit.Entry{Time: at(61), Session: "s0", Kind: audit.KindToolResult, Tool: "read_file", Decision: "error", Error: "gone", Args: map[string]any{"path": "x"}})
	sessions := map[string]Session{}
	for i := range 5 {
		sessions[fmt.Sprintf("s%d", i)] = Session{Title: fmt.Sprintf("Deploy %d", i)}
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: sessions})

	require.Len(t, ev.Items, 2)
	it := ev.Items[0]
	assert.Equal(t, "make push", it.Target, "the pattern comes first")
	assert.Equal(t, 5, it.Count)
	assert.True(t, it.Patterned())
	assert.Equal(t, at(1), it.First)
	assert.Equal(t, at(41), it.Last)
	require.Len(t, it.Seen, maxSeen, "it cites the latest three")
	assert.Equal(t, "Deploy 4", it.Seen[0].Title, "newest first")
	assert.Equal(t, "read_file", ev.Items[1].Subject)
	assert.False(t, ev.Items[1].Patterned())
	assert.Equal(t, 1, ev.Patterns(), "the tile counts the items that are patterns")
}

func TestBuildBlamesSkillsAndAgentsInTurnsThatWentWrong(t *testing.T) {
	log := []audit.Entry{
		// A turn with the deploy skill that failed, and one that went well.
		prompt(0, "s", "deploy"), call(1, "s", "activate_skill", map[string]any{"skill_name": "deploy"}),
		{Time: at(2), Session: "s", Kind: audit.KindToolResult, Tool: "run_shell_command", Decision: "exit", Error: "exit code 1", Args: map[string]any{"command": "make push"}},
		prompt(10, "s", "deploy again"), call(11, "s", "run_skill_script", map[string]any{"skill": "deploy"}),
		// A turn that invoked qa and was stopped.
		prompt(20, "s", "review it"), call(21, "s", "invoke_agent", map[string]any{"agent_name": "qa"}),
		{Time: at(22), Session: "s", Kind: audit.KindTurnEnd, Decision: audit.DecisionStopped},
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: map[string]Session{"s": {Agent: "blitz"}}, Fixes: map[string][]string{"skill/deploy": {"Say which make target pushes"}}})

	assert.Equal(t, map[string]int{"skill/deploy": 2, "agent/qa": 1}, ev.Used)
	sk := find(ev, Skill, "deploy")
	require.NotNil(t, sk)
	assert.Equal(t, 1, sk.Count, "one of its two turns went wrong")
	assert.Equal(t, "deploy", sk.Seen[0].Excerpt, "the prompt of the turn")
	assert.Equal(t, 1, sk.Seen[0].Turn)
	assert.Equal(t, []string{"Say which make target pushes"}, sk.Fixes, "the health judge's fix")
	qa := find(ev, Agent, "qa")
	require.NotNil(t, qa)
	assert.Equal(t, 3, qa.Seen[0].Turn)
}

func TestBuildCaps(t *testing.T) {
	var log []audit.Entry
	for i := range MaxItems + 5 {
		log = append(log, prompt(2*i, "s", "x"), audit.Entry{Time: at(2*i + 1), Session: "s", Kind: audit.KindToolResult, Tool: "read_file", Decision: "error", Args: map[string]any{"path": fmt.Sprint(i)}})
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: map[string]Session{"s": {}}})
	assert.Len(t, ev.Items, MaxItems)
	assert.Equal(t, 5, ev.Dropped)
	assert.Equal(t, fmt.Sprint(MaxItems+4), ev.Items[0].Target, "the most recent kept")
}

func TestText(t *testing.T) {
	log := []audit.Entry{
		prompt(0, "s", "deploy"), call(1, "s", "activate_skill", map[string]any{"skill_name": "deploy"}),
		{Time: at(2), Session: "s", Kind: audit.KindToolResult, Tool: "run_shell_command", Decision: "exit", Error: "exit code 127", Detail: "make: not found", Args: map[string]any{"command": "make push"}},
		{Time: at(3), Session: "s", Kind: audit.KindToolResult, Tool: "run_shell_command", Decision: "exit", Error: "exit code 127", Detail: "line one\nline two", Args: map[string]any{"command": "make push"}},
		{Time: at(4), Session: "s", Kind: audit.KindDenial, Tool: "web_fetch", Decision: "deny", Detail: "https://x.example", Agent: "qa"},
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: map[string]Session{"s": {Title: "Ship it", Origin: "worker"}}, Fixes: map[string][]string{"skill/deploy": {"Name the target"}}})
	got := ev.Text()
	for _, want := range []string{
		"Evidence since 2026-10-20: 3 items, 2 of them patterns.",
		`"Ship it" [worker run] turn 1 agent qa: denied by the user`,
		"- [pattern] tool_failed run_shell_command `make push` ×2 (2026-10-20 – 2026-10-20)",
		`· 2026-10-20 09:03 "Ship it" [worker run] turn 1: exit code 127: line one ⏎ line two`,
		"- skill deploy ×1",
		"· health check suggests: Name the target",
		"Turns each skill and agent was in: skill/deploy 1;",
	} {
		assert.Contains(t, got, want)
	}
}

func TestAbout(t *testing.T) {
	log := []audit.Entry{
		prompt(0, "s", "deploy"), call(1, "s", "activate_skill", map[string]any{"skill_name": "deploy"}), call(2, "s", "invoke_agent", map[string]any{"agent_name": "qa"}),
		{Time: at(3), Session: "s", Kind: audit.KindToolResult, Tool: "run_skill_script", Decision: "exit", Error: "exit code 1", Args: map[string]any{"skill": "deploy"}},
		{Time: at(4), Session: "s", Kind: audit.KindToolResult, Tool: "read_file", Decision: "error", Args: map[string]any{"path": "x"}},
		{Time: at(5), Session: "s", Kind: audit.KindRule, Tool: "rule:cite", Decision: "revise"},
		{Time: at(6), Session: "s", Kind: audit.KindDenial, Tool: "run_shell_command", Decision: "deny", Detail: "rm -rf x"},
		{Time: at(7), Session: "s", Kind: audit.KindTurnEnd, Decision: audit.DecisionStopped},
	}
	ev := Build(Inputs{Since: t0, Audit: log, Sessions: map[string]Session{"s": {Agent: "blitz"}}})
	kinds := func(e Evidence) []string {
		var out []string
		for _, it := range e.Items {
			out = append(out, string(it.Kind)+" "+it.Subject)
		}
		slices.Sort(out)
		return out
	}
	tests := []struct {
		about string
		want  []string
		used  map[string]int
	}{
		{"skills", []string{"skill deploy", "tool_failed run_skill_script"}, map[string]int{"skill/deploy": 1}},
		{"agents", []string{"agent qa", "denied run_shell_command", "stopped blitz"}, map[string]int{"agent/qa": 1}},
		{"rules", []string{"denied run_shell_command", "revised cite"}, map[string]int{}},
	}
	for _, tt := range tests {
		t.Run(tt.about, func(t *testing.T) {
			got := ev.About(tt.about)
			assert.Equal(t, tt.want, kinds(got))
			assert.Equal(t, tt.used, got.Used)
		})
	}
	assert.Len(t, ev.About("").Items, len(ev.Items), "everything")
}

func TestTextWithoutTheAuditLog(t *testing.T) {
	assert.Contains(t, Build(Inputs{Since: t0, NoAudit: true}).Text(), "the audit log is off")
}

func TestBuildWithoutSessionsReadsEverything(t *testing.T) {
	ev := Build(Inputs{Since: t0, Audit: []audit.Entry{prompt(0, "s", "x"), {Time: at(1), Session: "s", Kind: audit.KindTurnEnd, Decision: audit.DecisionStopped}}})
	require.Len(t, ev.Items, 1)
	assert.Equal(t, "blitz", ev.Items[0].Subject, "an unknown session's agent is the default")
}

func TestIsCorrection(t *testing.T) {
	tests := []struct {
		prompt string
		want   bool
	}{
		{"No, use the other file", true},
		{"no", true},
		{"That's wrong: the port is 8080", true},
		{"that’s not it", true},
		{"It still fails with the same error", true},
		{"Please undo that", false},
		{"undo that", true},
		{"The build doesn't work after your change", true},
		{"No es lo que pedí", true},
		{"Sigue fallando", true},
		{"Eso está mal", true},
		{"Non, pas ce fichier", true},
		{"Ce n'est pas ce que j'ai demandé", true},
		{"Ça ne marche pas", true},
		{"No worries, carry on", false},
		{"Nothing else, thanks", false},
		{"Now add a test", false},
		{"Add a wrong-password test", false},
		{"/undo", false},
		{"", false},
		{"Notes: make it shorter", false},
	}
	for _, tt := range tests {
		t.Run(tt.prompt, func(t *testing.T) {
			assert.Equal(t, tt.want, IsCorrection(tt.prompt))
		})
	}
}

func result(i int, session, tool, decision string, args map[string]any) audit.Entry {
	return audit.Entry{Time: at(i), Session: session, Kind: audit.KindToolResult, Tool: tool, Decision: decision, Error: "failed", Args: args}
}

// A failed call carries what worked after it in its turn (HE-60).
func TestBuildSaysWhatWorked(t *testing.T) {
	sh := func(c string) map[string]any { return map[string]any{"command": c} }
	tests := []struct {
		name  string
		audit []audit.Entry
		then  string
	}{
		{"another command", []audit.Entry{prompt(0, "s", "deploy"),
			call(1, "s", "run_shell_command", sh("make push")), result(1, "s", "run_shell_command", "exit", sh("make push")),
			call(2, "s", "read_file", map[string]any{"path": "Makefile"}), result(2, "s", "read_file", "ok", nil),
			call(3, "s", "run_shell_command", sh("make deploy")), result(3, "s", "run_shell_command", "ok", nil)}, "make deploy"},
		{"the same call, made again", []audit.Entry{prompt(0, "s", "test"),
			call(1, "s", "run_shell_command", sh("go test ./...")), result(1, "s", "run_shell_command", "exit", sh("go test ./...")),
			call(2, "s", "run_shell_command", sh("go test ./...")), result(2, "s", "run_shell_command", "ok", nil)}, retried},
		{"nothing worked", []audit.Entry{prompt(0, "s", "deploy"),
			call(1, "s", "run_shell_command", sh("make push")), result(1, "s", "run_shell_command", "exit", sh("make push")),
			call(2, "s", "read_file", map[string]any{"path": "Makefile"}), result(2, "s", "read_file", "ok", nil)}, ""},
		{"only in its own turn", []audit.Entry{prompt(0, "s", "deploy"),
			call(1, "s", "run_shell_command", sh("make push")), result(1, "s", "run_shell_command", "exit", sh("make push")),
			prompt(2, "s", "something else"),
			call(3, "s", "run_shell_command", sh("make deploy")), result(3, "s", "run_shell_command", "ok", nil)}, ""},
		{"only in its own session", []audit.Entry{prompt(0, "s", "deploy"), prompt(0, "other", "deploy"),
			call(1, "s", "run_shell_command", sh("make push")), result(1, "s", "run_shell_command", "exit", sh("make push")),
			call(2, "other", "run_shell_command", sh("make deploy")), result(2, "other", "run_shell_command", "ok", nil)}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := Build(Inputs{Since: t0, Audit: tt.audit})
			it := find(ev, ToolFailed, "run_shell_command")
			require.NotNil(t, it)
			require.Len(t, it.Seen, 1)
			assert.Equal(t, tt.then, it.Seen[0].Then)
			if tt.then != "" {
				assert.Contains(t, ev.Text(), "→ then worked: `"+tt.then+"`")
			}
		})
	}
}

// Scratch work done again in another session is a pattern; within one
// session it's what scratch is for (HE-61).
func TestBuildFindsScratchWorkDoneTwice(t *testing.T) {
	write := func(i int, s, p string) audit.Entry { return call(i, s, "create_file", map[string]any{"path": p}) }
	run := func(i int, s, c string) audit.Entry {
		return call(i, s, "run_shell_command", map[string]any{"command": c})
	}
	ev := Build(Inputs{Since: t0, Audit: []audit.Entry{
		prompt(0, "a", "get the data"), write(1, "a", ".agents/scratch/prices.csv"), write(2, "a", ".agents/scratch/prices.csv"),
		run(3, "a", "python3 .agents/scratch/fetch.py --all"), write(4, "a", ".agents/scratch/notes.md"),
		prompt(10, "b", "get the data again"), write(11, "b", "/home/me/shop/.agents/scratch/prices.csv"),
		run(12, "b", "cd x && python3 .agents/scratch/fetch.py"), write(13, "b", "src/.agents/scratchy/x"),
	}})
	remade := find(ev, ScratchRemade, "scratch")
	require.NotNil(t, remade)
	assert.Equal(t, ".agents/scratch/prices.csv", remade.Target)
	assert.Equal(t, 2, remade.Count, "sessions, not writes")
	assert.True(t, remade.Patterned())
	script := find(ev, ScratchScript, "scratch")
	require.NotNil(t, script)
	assert.Equal(t, ".agents/scratch/fetch.py", script.Target)
	assert.Equal(t, 2, script.Count)
	for _, it := range ev.Items {
		assert.NotEqual(t, ".agents/scratch/notes.md", it.Target, "used in one session only")
	}
}

// The score counts the costly patterns twice (HE-62).
func TestScore(t *testing.T) {
	deny := func(i int) []audit.Entry {
		return []audit.Entry{call(i, "s", "run_shell_command", map[string]any{"command": "rm -rf build"}),
			{Time: at(i), Session: "s", Kind: audit.KindDenial, Tool: "run_shell_command", Decision: "deny"}}
	}
	fail := func(i int) []audit.Entry {
		return []audit.Entry{call(i, "s", "read_file", map[string]any{"path": "a.txt"}), result(i, "s", "read_file", "error", map[string]any{"path": "a.txt"})}
	}
	log := []audit.Entry{prompt(0, "s", "go")}
	log = append(log, deny(1)...)                                                                                                                        // a pattern, costly: 2
	log = append(append(log, fail(2)...), fail(3)...)                                                                                                    // a pattern: 1
	log = append(log, call(4, "s", "read_file", map[string]any{"path": "b.txt"}), result(4, "s", "read_file", "error", map[string]any{"path": "b.txt"})) // once: 0
	ev := Build(Inputs{Since: t0, Audit: log})
	assert.Equal(t, 2, ev.Patterns())
	assert.Equal(t, 3, ev.Score())
}

// TestTaskEconomicsAggregation verifies KindTaskOutcome audit records are
// aggregated by (agent, tier), preserved by About("agents"), and formatted in
// Text() for /reflect recalibration (Implements: TIER-13).
func TestTaskEconomicsAggregation(t *testing.T) {
	ev := Build(Inputs{
		Since: t0,
		Audit: []audit.Entry{
			{
				Time: at(1), Session: "s1", Kind: audit.KindTaskOutcome,
				Agent: "coder", Decision: "ok",
				Args: map[string]any{"tier": "mid", "escalated": false, "cost_usd": 0.02, "calls": float64(2), "failures": float64(0), "input_tokens": float64(800), "output_tokens": float64(200)},
			},
			{
				Time: at(2), Session: "s1", Kind: audit.KindTaskOutcome,
				Agent: "coder", Decision: "error",
				Args: map[string]any{"tier": "mid", "escalated": true, "cost_usd": 0.06, "calls": int64(6), "failures": int64(3), "input_tokens": int64(2400), "output_tokens": int64(600)},
			},
			{
				Time: at(3), Session: "s1", Kind: audit.KindTaskOutcome,
				Agent: "web-retriever", Decision: "ok",
				Args: map[string]any{"tier": "lightweight", "escalated": false, "cost_usd": float32(0.005), "calls": int(1), "failures": int(0), "input_tokens": int(400), "output_tokens": int(100)},
			},
			{
				Time: at(4), Session: "s1", Kind: audit.KindTaskOutcome,
				Decision: "ok",
				Args:     map[string]any{"cost_usd": 0, "calls": 1},
			},
		},
	})
	require.Len(t, ev.TaskEconomics, 3)
	assert.Equal(t, "blitz", ev.TaskEconomics[0].Agent)
	assert.Equal(t, "default", ev.TaskEconomics[0].Tier)

	coder := ev.TaskEconomics[1]
	assert.Equal(t, "coder", coder.Agent)
	assert.Equal(t, "mid", coder.Tier)
	assert.Equal(t, 2, coder.Tasks)
	assert.InDelta(t, 0.04, coder.AvgCostUSD, 1e-9)
	assert.InDelta(t, 4.0, coder.AvgCalls, 1e-9)
	assert.InDelta(t, 2000.0, coder.AvgTokens, 1e-9)
	assert.Equal(t, 1, coder.Escalated)
	assert.Equal(t, 1, coder.Failed)

	text := ev.Text()
	assert.Contains(t, text, "Task Economics:")
	assert.Contains(t, text, "- coder (mid): 2 tasks, avg $0.0400/task, avg 4.0 calls/task, 50% escalated, 50% failed, avg 2000 tok/task")
	assert.Contains(t, text, "- web-retriever (lightweight): 1 tasks, avg $0.0050/task, avg 1.0 calls/task, 0% escalated, 0% failed, avg 500 tok/task")

	assert.Equal(t, ev.TaskEconomics, ev.About("agents").TaskEconomics)
	assert.Empty(t, ev.About("skills").TaskEconomics)

	// Cover helper fallback branches cleanly.
	assert.Equal(t, float64(0), floatArg("bad"))
	assert.Equal(t, float64(5), floatArg(int64(5)))
	assert.Equal(t, int64(0), int64Arg("bad"))
}
