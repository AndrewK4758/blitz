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

package optimizer

import (
	"fmt"

	"google.golang.org/genai"
)

// Stats are the characters one Apply saved.
type Stats struct {
	// PromptChars were saved from user prompts.
	PromptChars int
	// ToolChars were saved from tool results.
	ToolChars int
}

// Total is all the characters saved.
func (s Stats) Total() int { return s.PromptChars + s.ToolChars }

// Apply is contents optimized by s (OPT-02..07): user prompt text by s's
// profile, and the results of tools prunable reports true for by
// PruneToolOutput. Nothing in contents is changed; changed messages and
// parts are copies, so the session's stored events keep everything. With s
// off, contents is returned as is. A panic is recovered: contents comes
// back unchanged with the error, to be logged and sent as it was.
func Apply(contents []*genai.Content, s Settings, prunable func(name string) bool) (out []*genai.Content, st Stats, err error) {
	if !s.Enabled || len(contents) == 0 {
		return contents, Stats{}, nil
	}
	defer func() {
		if r := recover(); r != nil {
			out, st, err = contents, Stats{}, fmt.Errorf("optimizer: %v", r)
		}
	}()
	s = s.Resolve()
	optimize := OptimizeGeneral
	if s.Mode == ModeCoding {
		optimize = OptimizeCoding
	}
	if prunable == nil {
		prunable = Prunable
	}
	maxChars := s.MaxToolChars()
	for i, c := range contents {
		var cp *genai.Content
		if c != nil {
			for j, p := range c.Parts {
				q := optimizePart(p, c.Role, s.Filler(), optimize, prunable, maxChars, &st)
				if q == nil {
					continue
				}
				if cp == nil {
					cp = &genai.Content{Role: c.Role, Parts: append([]*genai.Part(nil), c.Parts...)}
				}
				cp.Parts[j] = q
			}
		}
		if cp == nil {
			if out != nil {
				out = append(out, c)
			}
			continue
		}
		if out == nil {
			out = append(make([]*genai.Content, 0, len(contents)), contents[:i]...)
		}
		out = append(out, cp)
	}
	if out == nil {
		return contents, st, nil
	}
	return out, st, nil
}

// optimizePart is a changed copy of p, or nil when nothing about it changes.
func optimizePart(p *genai.Part, role string, filler bool, optimize func(string, bool) string, prunable func(string) bool, maxChars int, st *Stats) *genai.Part {
	switch {
	case p == nil:
		return nil
	case p.FunctionResponse != nil:
		fr := p.FunctionResponse
		if fr.Response == nil || !prunable(fr.Name) {
			return nil
		}
		resp, saved := PruneToolOutput(fr.Response, maxChars)
		if saved == 0 {
			return nil
		}
		st.ToolChars += saved
		r := *fr
		r.Response = resp
		q := *p
		q.FunctionResponse = &r
		return &q
	case role == genai.RoleUser && p.Text != "" && !p.Thought:
		t := optimize(p.Text, filler)
		if len(t) >= len(p.Text) {
			return nil
		}
		st.PromptChars += len(p.Text) - len(t)
		q := *p
		q.Text = t
		return &q
	}
	return nil
}
