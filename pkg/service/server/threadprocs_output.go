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

package server

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/retail-cortex/blitz/pkg/api"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// Implements: PR-02

const (
	// maxThreadOutputLines bounds recent event lines kept per thread process.
	maxThreadOutputLines = 60

	// maxThreadOutputLineRunes bounds the length of one stored event line.
	maxThreadOutputLineRunes = 300
)

func (tp *threadProc) recordEvent(ev *pb.TurnEvent) {
	if tp == nil || ev == nil {
		return
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	switch k := ev.Kind.(type) {
	case *pb.TurnEvent_Text:
		tp.recordTextEventLocked(k.Text)
	case *pb.TurnEvent_ToolCall:
		tp.recordToolCallEventLocked(k.ToolCall)
	case *pb.TurnEvent_Finished:
		tp.recordFinishedEventLocked(k.Finished)
	default:
		if line, ok := formatThreadNoticeLine(ev); ok {
			tp.flushTextLocked()
			tp.appendLineLocked(line)
		}
	}
}

func (tp *threadProc) recordTextEventLocked(t *pb.Text) {
	if t == nil || t.Thought || t.Text == "" {
		return
	}
	if t.Partial {
		tp.textBuf.WriteString(t.Text)
		if tp.textBuf.Len() >= 256 || strings.Contains(t.Text, "\n") {
			tp.flushTextLocked()
		}
		return
	}
	tp.flushTextLocked()
	tp.appendLinesLocked(t.Text)
}

func (tp *threadProc) recordToolCallEventLocked(tc *pb.ToolCall) {
	if tc == nil || tc.Partial {
		return
	}
	tp.flushTextLocked()
	tp.appendLineLocked("[tool] " + tc.Name)
}

func (tp *threadProc) recordFinishedEventLocked(fin *pb.TurnFinished) {
	if fin == nil {
		return
	}
	tp.flushTextLocked()
	if fin.Error != nil && fin.Error.Message != "" {
		tp.appendLineLocked("[error] " + normalizeInline(fin.Error.Message))
	} else if len(tp.recent) == 0 && strings.TrimSpace(fin.Output) != "" {
		tp.appendLinesLocked(fin.Output)
	}
}

func formatThreadNoticeLine(ev *pb.TurnEvent) (string, bool) {
	switch k := ev.Kind.(type) {
	case *pb.TurnEvent_ApprovalRequest:
		if k.ApprovalRequest == nil {
			return "", false
		}
		return fmt.Sprintf("[approval] %s: %s", k.ApprovalRequest.Tool, normalizeInline(k.ApprovalRequest.Detail)), true
	case *pb.TurnEvent_Question:
		if k.Question == nil {
			return "", false
		}
		return "[question] " + normalizeInline(k.Question.Question), true
	case *pb.TurnEvent_Notice:
		if k.Notice == nil || strings.TrimSpace(k.Notice.Text) == "" {
			return "", false
		}
		return "[notice] " + normalizeInline(k.Notice.Text), true
	case *pb.TurnEvent_FlowStep:
		if k.FlowStep == nil {
			return "", false
		}
		name := cmp.Or(k.FlowStep.Title, k.FlowStep.Id)
		return fmt.Sprintf("[step] %s: %s", name, k.FlowStep.Status), true
	default:
		return "", false
	}
}

func (tp *threadProc) flushTextLocked() {
	if tp.textBuf.Len() == 0 {
		return
	}
	text := tp.textBuf.String()
	tp.textBuf.Reset()
	tp.appendLinesLocked(text)
}

func (tp *threadProc) appendLinesLocked(text string) {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		tp.appendLineLocked(line)
	}
}

func (tp *threadProc) appendLineLocked(line string) {
	line = truncateRunes(line, maxThreadOutputLineRunes)
	tp.recent = append(tp.recent, line)
	if over := len(tp.recent) - maxThreadOutputLines; over > 0 {
		tp.recent = append([]string(nil), tp.recent[over:]...)
	}
}

func (tp *threadProc) formatOutput() (string, api.ProcessInfo) {
	if tp == nil {
		return "", api.ProcessInfo{}
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	end := time.Now()
	if !tp.running && !tp.ended.IsZero() {
		end = tp.ended
	}
	runtime := max(0, end.Sub(tp.started))
	info := api.ProcessInfo{
		ID:        tp.id,
		Command:   tp.command,
		Running:   tp.running,
		ExitCode:  tp.exitCode,
		RuntimeMs: runtime.Milliseconds(),
		Session:   tp.sessionID,
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Thread: %s\n", tp.command)
	fmt.Fprintf(&b, "Status: %s\n", tp.status)
	if tp.sessionID != "" {
		fmt.Fprintf(&b, "Session: %s\n", tp.sessionID)
	}
	fmt.Fprintf(&b, "Runtime: %s\n", runtime.Round(time.Millisecond))
	if tp.prompt != "" {
		fmt.Fprintf(&b, "Prompt: %s\n", tp.prompt)
	}
	if tp.errText != "" {
		fmt.Fprintf(&b, "Error: %s\n", tp.errText)
	}
	pending := strings.TrimSpace(tp.textBuf.String())
	if len(tp.recent) > 0 || pending != "" {
		b.WriteString("\n")
		for _, line := range tp.recent {
			b.WriteString(line)
			b.WriteByte('\n')
		}
		if pending != "" {
			b.WriteString(truncateRunes(pending, maxThreadOutputLineRunes))
			b.WriteByte('\n')
		}
	}
	return b.String(), info
}
