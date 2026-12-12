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

package bridge

import (
	"context"
	"sync"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// ApprovalEvent describes a tool action awaiting user authorization
// (Implements: ACP-06).
type ApprovalEvent struct {
	RequestID      string
	Tool           string
	ToolCallID     string
	Kind           pb.ActionKind
	Detail         string
	Diff           string
	ScopeLabel     string
	Key            string
	Targets        []string
	MustAsk        bool
	ReviewerDenied string
}

// QuestionChoice describes a structured option on a QuestionEvent
// (Implements: ACP-06).
type QuestionChoice struct {
	Label   string
	Summary string
	Details string
	Why     string
}

// QuestionEvent represents an ask_user_question prompt emitted by the agent
// (Implements: ACP-06).
type QuestionEvent struct {
	RequestID   string
	Question    string
	Options     []string
	MultiSelect bool
	Choices     []QuestionChoice
	Order       string
	Secret      bool
}

// dispatchApproval handles a pb.ApprovalRequest asynchronously on workGroup so
// the RunTurn stream never stalls and always fails closed (DECISION_DENY) on
// error, timeout, cancellation, or disconnect (Implements: ACP-06, ACP-08).
func (c *Core) dispatchApproval(
	turnCtx context.Context,
	dir, sessionID string,
	req *pb.ApprovalRequest,
	sink TurnEventSink,
	turnWG *sync.WaitGroup,
) {
	ev := ApprovalEvent{
		RequestID:      req.GetRequestId(),
		Tool:           req.GetTool(),
		ToolCallID:     c.pendingToolFor(sessionID, req.GetTool(), req.GetRequestId()),
		Kind:           req.GetKind(),
		Detail:         req.GetDetail(),
		Diff:           req.GetDiff(),
		ScopeLabel:     req.GetScopeLabel(),
		Key:            req.GetKey(),
		Targets:        append([]string(nil), req.GetTargets()...),
		MustAsk:        req.GetMustAsk(),
		ReviewerDenied: req.GetReviewerDenied(),
	}

	turnWG.Add(1)
	c.wg.Go("approval:"+req.GetRequestId(), func() {
		defer turnWG.Done()
		decision := c.resolvePermission(turnCtx, ev, sink)
		c.sendDecision(turnCtx, dir, req.GetRequestId(), decision)
	})
}

func (c *Core) resolvePermission(turnCtx context.Context, ev ApprovalEvent, sink TurnEventSink) pb.Decision {
	if turnCtx.Err() != nil {
		return pb.Decision_DECISION_DENY
	}
	d, err := sink.RequestApproval(turnCtx, ev)
	if err != nil {
		c.logger.Debug("approval request failed; failing closed with DENY",
			"request_id", ev.RequestID,
			"error", err,
		)
		return pb.Decision_DECISION_DENY
	}
	if turnCtx.Err() != nil || !isValidDecision(d) {
		return pb.Decision_DECISION_DENY
	}
	return d
}

func (c *Core) sendDecision(turnCtx context.Context, dir, requestID string, decision pb.Decision) {
	approveCtx, cancel := context.WithTimeout(context.WithoutCancel(turnCtx), stopTurnTimeout)
	defer cancel()
	if _, err := c.clients.Sessions.Approve(approveCtx, connect.NewRequest(&pb.ApproveRequest{
		Workspace: dir,
		RequestId: requestID,
		Decision:  decision,
	})); err != nil {
		c.logger.Debug("send approve decision failed",
			"request_id", requestID,
			"decision", decision.String(),
			"error", err,
		)
	}
}

// dispatchQuestion handles a pb.Question asynchronously on workGroup so the
// RunTurn stream never stalls and unblocks cleanly on cancel/disconnect
// (Implements: ACP-06, ACP-08).
func (c *Core) dispatchQuestion(
	turnCtx context.Context,
	dir string,
	q *pb.Question,
	sink TurnEventSink,
	turnWG *sync.WaitGroup,
) {
	ev := buildQuestionEvent(q)

	turnWG.Add(1)
	c.wg.Go("question:"+q.GetRequestId(), func() {
		defer turnWG.Done()
		answer := c.resolveAnswer(turnCtx, ev, sink)
		c.sendAnswer(turnCtx, dir, q.GetRequestId(), answer)
	})
}

func buildQuestionEvent(q *pb.Question) QuestionEvent {
	choices := make([]QuestionChoice, 0, len(q.GetChoices()))
	for _, ch := range q.GetChoices() {
		if ch == nil {
			continue
		}
		choices = append(choices, QuestionChoice{
			Label:   ch.GetLabel(),
			Summary: ch.GetSummary(),
			Details: ch.GetDetails(),
			Why:     ch.GetWhy(),
		})
	}
	return QuestionEvent{
		RequestID:   q.GetRequestId(),
		Question:    q.GetQuestion(),
		Options:     append([]string(nil), q.GetOptions()...),
		MultiSelect: q.GetMultiSelect(),
		Choices:     choices,
		Order:       q.GetOrder(),
		Secret:      q.GetSecret(),
	}
}

func (c *Core) resolveAnswer(turnCtx context.Context, ev QuestionEvent, sink TurnEventSink) string {
	if turnCtx.Err() != nil {
		return ""
	}
	ans, err := sink.AskQuestion(turnCtx, ev)
	if err != nil {
		c.logger.Debug("question elicitation failed; answering empty",
			"request_id", ev.RequestID,
			"error", err,
		)
		return ""
	}
	if turnCtx.Err() != nil {
		return ""
	}
	return ans
}

func (c *Core) sendAnswer(turnCtx context.Context, dir, requestID, answer string) {
	ansCtx, cancel := context.WithTimeout(context.WithoutCancel(turnCtx), stopTurnTimeout)
	defer cancel()
	if _, err := c.clients.Sessions.Answer(ansCtx, connect.NewRequest(&pb.AnswerRequest{
		Workspace: dir,
		RequestId: requestID,
		Answer:    answer,
	})); err != nil {
		c.logger.Debug("send question answer failed",
			"request_id", requestID,
			"error", err,
		)
	}
}

func (c *Core) recordPendingTool(sessionID, id, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[sessionID]
	if st == nil {
		return
	}
	if st.seenTools == nil {
		st.seenTools = make(map[string]toolSnapshot)
	}
	if _, exists := st.seenTools[id]; !exists {
		st.toolOrder = append(st.toolOrder, id)
	}
	st.seenTools[id] = toolSnapshot{id: id, name: name}
}

func (c *Core) clearPendingTool(sessionID, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[sessionID]
	if st == nil {
		return
	}
	delete(st.seenTools, id)
}

func (c *Core) pendingToolFor(sessionID, toolName, fallbackID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.sessions[sessionID]
	if st != nil {
		for i := len(st.toolOrder) - 1; i >= 0; i-- {
			id := st.toolOrder[i]
			if snap, ok := st.seenTools[id]; ok && snap.name == toolName {
				return snap.id
			}
		}
	}
	return fallbackID
}

func isValidDecision(d pb.Decision) bool {
	switch d {
	case pb.Decision_DECISION_DENY,
		pb.Decision_DECISION_ONCE,
		pb.Decision_DECISION_SESSION,
		pb.Decision_DECISION_ALWAYS:
		return true
	}
	return false
}
