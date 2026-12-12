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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"connectrpc.com/connect"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
)

// StopReason is the normalized protocol-agnostic reason a turn ended
// (Implements: ACP-04).
type StopReason string

const (
	// StopReasonEndTurn indicates the turn finished normally.
	StopReasonEndTurn StopReason = "end_turn"
	// StopReasonMaxTokens indicates the model hit its output token limit.
	StopReasonMaxTokens StopReason = "max_tokens"
	// StopReasonMaxTurnRequests indicates the turn hit its max model call limit.
	StopReasonMaxTurnRequests StopReason = "max_turn_requests"
	// StopReasonRefusal indicates the model or a prompt hook refused the turn.
	StopReasonRefusal StopReason = "refusal"
	// StopReasonCancelled indicates the turn was cancelled by the client.
	StopReasonCancelled StopReason = "cancelled"
)

// TurnUsage holds token and cost metrics for a completed turn
// (Implements: ACP-05).
type TurnUsage struct {
	InputTokens       int64
	OutputTokens      int64
	CachedReadTokens  int64
	CachedWriteTokens int64
	ThoughtTokens     int64
	TotalTokens       int64
	ContextUsed       int64
	ContextSize       int64
	CostUSD           float64
	Priced            bool
}

// TurnResult is returned by Core.RunTurn upon completion (Implements: ACP-04).
type TurnResult struct {
	StopReason StopReason
	Usage      *TurnUsage
}

// ToolCallEvent represents an agent tool invocation emitted during a turn
// (Implements: ACP-05).
type ToolCallEvent struct {
	ID      string
	Name    string
	Args    map[string]any
	Partial bool
}

// ToolResultEvent represents a tool's execution result emitted during a turn
// (Implements: ACP-05).
type ToolResultEvent struct {
	ID     string
	Name   string
	Result map[string]any
}

// TaskItem represents one task in Blitz's plan / todo list (Implements: ACP-05).
type TaskItem struct {
	Content string
	Status  string
}

// NoticeEvent represents a non-transcript status or error notice from blitzd
// (Implements: ACP-05).
type NoticeEvent struct {
	Text      string
	Error     bool
	Transient bool
}

// TurnEventSink receives protocol-agnostic streaming updates and interactive
// prompts during Core.RunTurn (Implements: ACP-02, ACP-05, ACP-06).
type TurnEventSink interface {
	OnText(ctx context.Context, text string, thought bool) error
	OnToolCall(ctx context.Context, ev ToolCallEvent) error
	OnToolResult(ctx context.Context, ev ToolResultEvent) error
	OnTasks(ctx context.Context, tasks []TaskItem) error
	OnNotice(ctx context.Context, ev NoticeEvent) error
	OnUsage(ctx context.Context, usage TurnUsage) error
	RequestApproval(ctx context.Context, ev ApprovalEvent) (pb.Decision, error)
	AskQuestion(ctx context.Context, ev QuestionEvent) (string, error)
}

// RunTurn executes a prompt in sessionID against blitzd, streaming events into
// sink and bridging approvals and questions asynchronously without stalling
// the RunTurn stream (Implements: ACP-04, ACP-05, ACP-06).
func (c *Core) RunTurn(ctx context.Context, sessionID string, input PromptInput, sink TurnEventSink) (TurnResult, error) {
	if c == nil {
		return TurnResult{}, ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return TurnResult{}, fmt.Errorf("%w: sessionId is required", ErrInvalidParams)
	}
	if sink == nil {
		return TurnResult{}, fmt.Errorf("%w: event sink is required", ErrInvalidParams)
	}

	dir, err := c.sessionCwd(sessionID)
	if err != nil {
		return TurnResult{}, err
	}
	pbTurn, err := c.buildTurn(ctx, dir, input)
	if err != nil {
		return TurnResult{}, err
	}

	turnID := newTurnID()
	turnCtx, cancelTurn := context.WithCancel(ctx)
	if err := c.registerTurn(sessionID, dir, turnID, cancelTurn); err != nil {
		cancelTurn()
		return TurnResult{}, err
	}

	var turnWG sync.WaitGroup
	finished := false
	defer func() {
		cancelTurn()
		c.clearTurn(sessionID, turnID)
		if !finished {
			c.stopTurnBestEffort(dir, turnID)
		}
		turnWG.Wait()
	}()

	stream, err := c.clients.Sessions.RunTurn(turnCtx, connect.NewRequest(&pb.RunTurnRequest{
		Workspace: dir,
		SessionId: sessionID,
		TurnId:    turnID,
		Turn:      pbTurn,
	}))
	if err != nil {
		if isCancelledErr(err, ctx, turnCtx) {
			return TurnResult{StopReason: StopReasonCancelled}, nil
		}
		return TurnResult{}, fmt.Errorf("start turn: %w", err)
	}
	defer func() { _ = stream.Close() }()

	res, completed, err := c.streamTurnEvents(ctx, turnCtx, dir, sessionID, stream, sink, &turnWG)
	finished = completed
	return res, err
}

func (c *Core) streamTurnEvents(
	ctx, turnCtx context.Context,
	dir, sessionID string,
	stream *connect.ServerStreamForClient[pb.RunTurnResponse],
	sink TurnEventSink,
	turnWG *sync.WaitGroup,
) (TurnResult, bool, error) {
	for stream.Receive() {
		ev := stream.Msg().GetEvent()
		if ev == nil {
			continue
		}
		res, done, err := c.handleTurnEvent(turnCtx, dir, sessionID, ev, sink, turnWG)
		if done {
			return res, true, nil
		}
		if err != nil {
			if isCancelledErr(err, ctx, turnCtx) {
				return TurnResult{StopReason: StopReasonCancelled}, false, nil
			}
			return TurnResult{}, false, err
		}
	}

	if err := stream.Err(); err != nil {
		if isCancelledErr(err, ctx, turnCtx) {
			return TurnResult{StopReason: StopReasonCancelled}, false, nil
		}
		return TurnResult{}, false, fmt.Errorf("turn stream: %w", err)
	}
	if ctx.Err() != nil || turnCtx.Err() != nil {
		return TurnResult{StopReason: StopReasonCancelled}, false, nil
	}
	return TurnResult{StopReason: StopReasonEndTurn}, true, nil
}

// CancelSession cancels any in-flight turn for sessionID locally and signals
// blitzd via SessionService.StopTurn (Implements: ACP-04).
func (c *Core) CancelSession(ctx context.Context, sessionID string) error {
	if c == nil {
		return ErrInvalidParams
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("%w: sessionId is required", ErrInvalidParams)
	}

	c.mu.Lock()
	st := c.sessions[sessionID]
	var (
		cwd    string
		turnID string
		cancel context.CancelFunc
	)
	if st != nil {
		cwd = st.cwd
		turnID = st.turnID
		cancel = st.cancelTurn
	}
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if turnID == "" || cwd == "" {
		return nil
	}

	stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), stopTurnTimeout)
	defer stopCancel()
	_, err := c.clients.Sessions.StopTurn(stopCtx, connect.NewRequest(&pb.StopTurnRequest{
		Workspace: cwd,
		TurnId:    turnID,
	}))
	if err != nil && connect.CodeOf(err) != connect.CodeNotFound {
		return fmt.Errorf("stop turn %s: %w", turnID, err)
	}
	return nil
}

func (c *Core) handleTurnEvent(
	turnCtx context.Context,
	dir, sessionID string,
	ev *pb.TurnEvent,
	sink TurnEventSink,
	turnWG *sync.WaitGroup,
) (TurnResult, bool, error) {
	switch k := ev.Kind.(type) {
	case *pb.TurnEvent_Text:
		return TurnResult{}, false, emitText(turnCtx, k.Text, sink)
	case *pb.TurnEvent_ToolCall:
		return TurnResult{}, false, c.emitToolCall(turnCtx, sessionID, k.ToolCall, sink)
	case *pb.TurnEvent_ToolResult:
		return TurnResult{}, false, c.emitToolResult(turnCtx, sessionID, k.ToolResult, sink)
	case *pb.TurnEvent_Tasks:
		return TurnResult{}, false, emitTasks(turnCtx, k.Tasks, sink)
	case *pb.TurnEvent_Notice:
		return TurnResult{}, false, emitNotice(turnCtx, k.Notice, sink)
	case *pb.TurnEvent_ApprovalRequest:
		if k.ApprovalRequest != nil {
			c.dispatchApproval(turnCtx, dir, sessionID, k.ApprovalRequest, sink, turnWG)
		}
	case *pb.TurnEvent_Question:
		if k.Question != nil {
			c.dispatchQuestion(turnCtx, dir, k.Question, sink, turnWG)
		}
	case *pb.TurnEvent_Finished:
		return c.finishTurn(turnCtx, sessionID, k.Finished, sink), true, nil
	}
	return TurnResult{}, false, nil
}

func emitText(ctx context.Context, txt *pb.Text, sink TurnEventSink) error {
	if txt == nil || txt.GetRepeat() || txt.GetText() == "" {
		return nil
	}
	return sink.OnText(ctx, txt.GetText(), txt.GetThought())
}

func emitNotice(ctx context.Context, notice *pb.Notice, sink TurnEventSink) error {
	if notice == nil {
		return nil
	}
	return sink.OnNotice(ctx, NoticeEvent{
		Text:      notice.GetText(),
		Error:     notice.GetError(),
		Transient: notice.GetTransient(),
	})
}

func (c *Core) emitToolCall(ctx context.Context, sessionID string, tc *pb.ToolCall, sink TurnEventSink) error {
	if tc == nil || tc.GetPartial() {
		return nil
	}
	id := firstNonEmpty(tc.GetId(), newTurnID())
	c.recordPendingTool(sessionID, id, tc.GetName())
	var args map[string]any
	if tc.GetArgs() != nil {
		args = tc.GetArgs().AsMap()
	}
	return sink.OnToolCall(ctx, ToolCallEvent{
		ID:      id,
		Name:    tc.GetName(),
		Args:    args,
		Partial: tc.GetPartial(),
	})
}

func (c *Core) emitToolResult(ctx context.Context, sessionID string, tr *pb.ToolResult, sink TurnEventSink) error {
	if tr == nil {
		return nil
	}
	c.clearPendingTool(sessionID, tr.GetId())
	var result map[string]any
	if tr.GetResult() != nil {
		result = tr.GetResult().AsMap()
	}
	return sink.OnToolResult(ctx, ToolResultEvent{
		ID:     tr.GetId(),
		Name:   tr.GetName(),
		Result: result,
	})
}

func emitTasks(ctx context.Context, tasks *pb.Tasks, sink TurnEventSink) error {
	if tasks == nil {
		return nil
	}
	items := make([]TaskItem, 0, len(tasks.GetItems()))
	for _, it := range tasks.GetItems() {
		if it != nil {
			items = append(items, TaskItem{Content: it.GetContent(), Status: it.GetStatus()})
		}
	}
	return sink.OnTasks(ctx, items)
}

func (c *Core) finishTurn(ctx context.Context, sessionID string, fin *pb.TurnFinished, sink TurnEventSink) TurnResult {
	usage := buildTurnUsage(fin.GetBefore(), fin.GetAfter())
	if usage != nil {
		if err := sink.OnUsage(ctx, *usage); err != nil {
			c.logger.Debug("emit usage update failed", "session_id", sessionID, "error", err)
		}
	}
	return TurnResult{
		StopReason: mapStopReason(fin.GetError(), ctx.Err()),
		Usage:      usage,
	}
}

func newTurnID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "acp-" + hex.EncodeToString(b[:])
}

func isCancelledErr(err error, ctx, turnCtx context.Context) bool {
	if ctx.Err() != nil || turnCtx.Err() != nil {
		return true
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	return connect.CodeOf(err) == connect.CodeCanceled
}

func mapStopReason(errInfo *pb.ErrorInfo, ctxErr error) StopReason {
	if ctxErr != nil {
		return StopReasonCancelled
	}
	if errInfo == nil || errInfo.GetReason() == "" {
		return StopReasonEndTurn
	}
	switch errInfo.GetReason() {
	case "OUTPUT_LIMIT":
		return StopReasonMaxTokens
	case "MAX_TURNS":
		return StopReasonMaxTurnRequests
	case "PROMPT_BLOCKED", "MODEL_REFUSED", "BLOCKED", "RECITATION":
		return StopReasonRefusal
	default:
		msg := strings.ToLower(errInfo.GetMessage())
		if strings.Contains(msg, "canceled") || strings.Contains(msg, "cancelled") || strings.Contains(msg, "stopped") {
			return StopReasonCancelled
		}
		return StopReasonEndTurn
	}
}

func buildTurnUsage(before, after *pb.Usage) *TurnUsage {
	if after == nil {
		return nil
	}
	input := after.GetInput()
	output := after.GetOutput()
	cached := after.GetCached()
	cacheWrite := after.GetCacheWrite()
	reasoning := after.GetReasoning()
	if before != nil {
		if d := input - before.GetInput(); d >= 0 {
			input = d
		}
		if d := output - before.GetOutput(); d >= 0 {
			output = d
		}
		if d := cached - before.GetCached(); d >= 0 {
			cached = d
		}
		if d := cacheWrite - before.GetCacheWrite(); d >= 0 {
			cacheWrite = d
		}
		if d := reasoning - before.GetReasoning(); d >= 0 {
			reasoning = d
		}
	}
	return &TurnUsage{
		InputTokens:       input,
		OutputTokens:      output,
		CachedReadTokens:  cached,
		CachedWriteTokens: cacheWrite,
		ThoughtTokens:     reasoning,
		TotalTokens:       input + output,
		ContextUsed:       after.GetLastPrompt(),
		CostUSD:           after.GetCostUsd(),
		Priced:            after.GetPriced(),
	}
}
