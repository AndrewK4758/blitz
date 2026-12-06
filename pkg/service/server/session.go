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
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/retail-cortex/blitz/pkg/api"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/images"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// sessionService implements SessionService.
type sessionService struct{ s *Server }

func (h sessionService) ListSessions(ctx context.Context, r req[pb.ListSessionsRequest]) (*connect.Response[pb.ListSessionsResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	list, err := w.ListSessions(r.Msg.All)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.ListSessionsResponse{Sessions: sessionMsgs(list)})
}

func (h sessionService) GetActiveSession(ctx context.Context, r req[pb.GetActiveSessionRequest]) (*connect.Response[pb.GetActiveSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	out := &pb.GetActiveSessionResponse{}
	if s, found := w.ActiveSession(); found {
		out.Session = sessionMsg(s)
	}
	return ok(out)
}

func (h sessionService) NewSession(ctx context.Context, r req[pb.NewSessionRequest]) (*connect.Response[pb.NewSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, err := w.NewSession()
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.NewSessionResponse{Session: sessionMsg(s)})
}

func (h sessionService) OpenSession(ctx context.Context, r req[pb.OpenSessionRequest]) (*connect.Response[pb.OpenSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, resumed, err := w.OpenSession(r.Msg.Resume, r.Msg.ContinueLatest)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.OpenSessionResponse{Session: sessionMsg(s), Resumed: resumed})
}

func (h sessionService) LoadSession(ctx context.Context, r req[pb.LoadSessionRequest]) (*connect.Response[pb.LoadSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, branched, err := w.LoadSession(r.Msg.Ref)
	if err != nil {
		return nil, apiError(connect.CodeNotFound, "SESSION_NOT_FOUND", err, "ref", r.Msg.Ref)
	}
	return ok(&pb.LoadSessionResponse{Session: sessionMsg(s), Branched: branched})
}

func (h sessionService) ListSessionTools(ctx context.Context, r req[pb.ListSessionToolsRequest]) (*connect.Response[pb.ListSessionToolsResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	list, err := w.SessionTools(r.Msg.SessionId)
	if err != nil {
		return nil, apiError(connect.CodeNotFound, "SESSION_NOT_FOUND", err, "ref", r.Msg.SessionId)
	}
	out := &pb.ListSessionToolsResponse{}
	for _, t := range list {
		m := &pb.SessionTool{Turn: int32(t.Turn), Prompt: t.Prompt, Call: &pb.ToolCall{Id: t.ID, Name: t.Name, Args: structMsg(t.Args)}}
		if t.Result != nil {
			m.Result = &pb.ToolResult{Id: t.ID, Name: t.Name, Result: structMsg(t.Result)}
		}
		out.Tools = append(out.Tools, m)
	}
	return ok(out)
}

func (h sessionService) GetReasoning(ctx context.Context, r req[pb.GetReasoningRequest]) (*connect.Response[pb.GetReasoningResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	turn := -1
	if r.Msg.Turn != nil {
		turn = int(r.Msg.GetTurn())
	}
	got, err := w.Reasoning(r.Msg.SessionId, turn)
	if err != nil {
		return nil, apiError(connect.CodeNotFound, "SESSION_NOT_FOUND", err, "ref", r.Msg.SessionId)
	}
	return ok(reasoningMsg(got))
}

func (h sessionService) SaveSnapshot(ctx context.Context, r req[pb.SaveSnapshotRequest]) (*connect.Response[pb.SaveSnapshotResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, err := w.SaveSnapshot(r.Msg.Name, r.Msg.Force)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.SaveSnapshotResponse{Snapshot: sessionMsg(s)})
}

func (h sessionService) MoveSession(ctx context.Context, r req[pb.MoveSessionRequest]) (*connect.Response[pb.MoveSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, err := w.MoveSession(r.Msg.SessionId)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.MoveSessionResponse{Session: sessionMsg(s)})
}

func (h sessionService) RenameSession(ctx context.Context, r req[pb.RenameSessionRequest]) (*connect.Response[pb.RenameSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, err := w.RenameSession(r.Msg.Title)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.RenameSessionResponse{Session: sessionMsg(s)})
}

func (h sessionService) SetSessionModel(ctx context.Context, r req[pb.SetSessionModelRequest]) (*connect.Response[pb.SetSessionModelResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	p, err := w.SetSessionModel(ctx, r.Msg.SessionId, r.Msg.Model)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.SetSessionModelResponse{Preview: modelPreviewMsg(p)})
}

func (h sessionService) PreviewSessionModel(ctx context.Context, r req[pb.PreviewSessionModelRequest]) (*connect.Response[pb.PreviewSessionModelResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	p, err := w.PreviewSessionModel(ctx, r.Msg.SessionId, r.Msg.Model)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.PreviewSessionModelResponse{Preview: modelPreviewMsg(p)})
}

func (h sessionService) GetSessionOptimizer(ctx context.Context, r req[pb.GetSessionOptimizerRequest]) (*connect.Response[pb.GetSessionOptimizerResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	o, err := w.SessionOptimizer(ctx, r.Msg.SessionId)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.GetSessionOptimizerResponse{Settings: optimizerMsg(o)})
}

func (h sessionService) SetSessionOptimizer(ctx context.Context, r req[pb.SetSessionOptimizerRequest]) (*connect.Response[pb.SetSessionOptimizerResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	o, err := w.SetSessionOptimizer(ctx, r.Msg.SessionId, optimizerFromMsg(r.Msg.Settings))
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.SetSessionOptimizerResponse{Settings: optimizerMsg(o)})
}

// optimizerMsg is o on the wire.
func optimizerMsg(o api.OptimizerSettings) *pb.OptimizerSettings {
	return &pb.OptimizerSettings{Enabled: o.Enabled, Mode: o.Mode, MaxToolTokens: int32(o.MaxToolTokens), StripFiller: o.StripFiller}
}

// optimizerFromMsg is m off the wire (nil: the zero value, off).
func optimizerFromMsg(m *pb.OptimizerSettings) api.OptimizerSettings {
	return api.OptimizerSettings{Enabled: m.GetEnabled(), Mode: m.GetMode(), MaxToolTokens: int(m.GetMaxToolTokens()), StripFiller: m.GetStripFiller()}
}

func (h sessionService) GetSessionTiers(ctx context.Context, r req[pb.GetSessionTiersRequest]) (*connect.Response[pb.GetSessionTiersResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	t, err := w.SessionTiers(ctx, r.Msg.SessionId)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.GetSessionTiersResponse{Settings: tiersMsg(t)})
}

func (h sessionService) SetSessionTiers(ctx context.Context, r req[pb.SetSessionTiersRequest]) (*connect.Response[pb.SetSessionTiersResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	t, err := w.SetSessionTiers(ctx, r.Msg.SessionId, tiersFromMsg(r.Msg.Settings))
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.SetSessionTiersResponse{Settings: tiersMsg(t)})
}

// tiersMsg is t on the wire (Implements: TIER-10).
func tiersMsg(t api.TierSettings) *pb.TierSettings {
	return &pb.TierSettings{
		Enabled:               t.Enabled,
		Lightweight:           t.Lightweight,
		Mid:                   t.Mid,
		Frontier:              t.Frontier,
		Escalate:              t.Escalate,
		EscalateAfterFailures: int32(t.EscalateAfterFailures),
		EscalateBudgetPct:     int32(t.EscalateBudgetPct),
		EdgeCompress:          t.EdgeCompress,
		EdgeCompressBytes:     int32(t.EdgeCompressBytes),
		VerifyDiff:            t.VerifyDiff,
		DynamicEffort:         t.DynamicEffort,
	}
}

// tiersFromMsg is m off the wire (nil: the zero value, off).
func tiersFromMsg(m *pb.TierSettings) api.TierSettings {
	return api.TierSettings{
		Enabled:               m.GetEnabled(),
		Lightweight:           m.GetLightweight(),
		Mid:                   m.GetMid(),
		Frontier:              m.GetFrontier(),
		Escalate:              m.GetEscalate(),
		EscalateAfterFailures: int(m.GetEscalateAfterFailures()),
		EscalateBudgetPct:     int(m.GetEscalateBudgetPct()),
		EdgeCompress:          m.GetEdgeCompress(),
		EdgeCompressBytes:     int(m.GetEdgeCompressBytes()),
		VerifyDiff:            m.GetVerifyDiff(),
		DynamicEffort:         m.GetDynamicEffort(),
	}
}

func (h sessionService) DeleteSession(ctx context.Context, r req[pb.DeleteSessionRequest]) (*connect.Response[pb.DeleteSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	if err := w.DeleteSession(ctx, r.Msg.SessionId); err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.DeleteSessionResponse{})
}

func (h sessionService) ForkSession(ctx context.Context, r req[pb.ForkSessionRequest]) (*connect.Response[pb.ForkSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	s, err := w.ForkSession(ctx, int(r.Msg.Turn))
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.ForkSessionResponse{Session: sessionMsg(s)})
}

func (h sessionService) ExportSession(ctx context.Context, r req[pb.ExportSessionRequest]) (*connect.Response[pb.ExportSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	md, err := w.ExportSession(r.Msg.SessionId)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.ExportSessionResponse{Markdown: md})
}

// turn is the API's turn as the engine runs it, for RunTurn and
// StartBackground alike: its images, its context, and the note of files
// whose two versions sync kept (EN-63), told once, added to its prompt
// (the transcript keeps what the person wrote).
func (s *Server) turn(w *workspace, dir string, t *pb.Turn) (api.Turn, error) {
	var imgs []*images.Image
	for _, id := range t.ImageIds {
		img, err := w.image(id)
		if err != nil {
			return api.Turn{}, err
		}
		imgs = append(imgs, img)
	}
	added := contextBlocks(t.Context)
	prompt := t.Prompt
	if note := s.conflictNote(dir); note != "" {
		prompt = cmp.Or(prompt, t.Text) + "\n\n" + note
	}
	return api.Turn{
		Text: t.Text, Prompt: prompt, Plan: t.Plan, ReadOnly: t.ReadOnly, Aside: t.Aside, Accepted: t.Accepted,
		Images: imgs, MaxTurns: int(t.MaxTurns), FetchGrants: t.FetchGrants,
		MaxCostUSD: t.MaxCostUsd, Timeout: t.GetTimeout().AsDuration(), Command: t.Command, Context: added,
	}, nil
}

// RunTurn runs a turn and streams its events. Events are sent from one
// goroutine at a time (the send lock), since the agent and approval
// requests can produce them concurrently. A turn with a turn_id runs in
// the service and outlives the stream (liveturn.go, SVC-20a).
func (h sessionService) RunTurn(ctx context.Context, r req[pb.RunTurnRequest], stream *connect.ServerStream[pb.RunTurnResponse]) error {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return err
	}
	if r.Msg.TurnId != "" {
		lt, err := h.s.liveTurn(ctx, w, r.Msg)
		if err != nil {
			return err
		}
		return lt.watch(ctx, h.s.broker, r.Msg.AfterSeq, func(seq uint64, ev *pb.TurnEvent) error {
			return stream.Send(&pb.RunTurnResponse{Event: ev, Seq: seq})
		})
	}
	t := r.Msg.Turn
	if t == nil {
		return apiError(connect.CodeInvalidArgument, "INVALID_TURN", errors.New("turn is required"))
	}
	turn, err := h.s.turn(w, r.Msg.Workspace, t)
	if err != nil {
		return err
	}

	var mu sync.Mutex
	var sendErr error
	send := func(ev *pb.TurnEvent) {
		mu.Lock()
		defer mu.Unlock()
		if sendErr == nil {
			sendErr = stream.Send(&pb.RunTurnResponse{Event: ev})
		}
	}
	ctx = withSink(ctx, send)
	turn.OnAccepted = func() { send(&pb.TurnEvent{Kind: &pb.TurnEvent_Accepted{Accepted: &pb.Accepted{}}}) }
	res, runErr := w.Run(ctx, r.Msg.SessionId, turn, func(e api.Event) { send(eventMsg(e)) })

	send(&pb.TurnEvent{Kind: &pb.TurnEvent_Finished{Finished: &pb.TurnFinished{
		Output: res.Output, Before: usageMsg(res.Before), After: usageMsg(res.After), Leftover: res.Leftover, Error: errorInfo(runErr),
	}}})
	if sendErr != nil {
		return fmt.Errorf("sending turn events: %w", sendErr)
	}
	return nil
}

func (h sessionService) Steer(ctx context.Context, r req[pb.SteerRequest]) (*connect.Response[pb.SteerResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	if err := w.Steer(ctx, r.Msg.SessionId, r.Msg.Text); err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.SteerResponse{})
}

func (h sessionService) GetUsage(ctx context.Context, r req[pb.GetUsageRequest]) (*connect.Response[pb.GetUsageResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	if id := r.Msg.SessionId; id != "" {
		calls, totals, err := w.SessionLedgerOf(id)
		if err != nil {
			return nil, toAPI(err)
		}
		res := &pb.GetUsageResponse{Usage: usageMsg(totals.All), ByModel: usageGroupsMsg(totals.ByModel), ByPurpose: usageGroupsMsg(totals.ByPurpose)}
		if r.Msg.Calls {
			for _, c := range calls {
				res.Calls = append(res.Calls, usageCallMsg(c))
			}
		}
		return ok(res)
	}
	u, err := w.SessionUsage()
	if err != nil {
		return nil, toAPI(err)
	}
	c, err := w.Context(r.Msg.Parts)
	if err != nil {
		return nil, toAPI(err)
	}
	res := &pb.GetUsageResponse{Usage: usageMsg(u), AutoCompact: c.AutoCompact, Threshold: int32(c.Threshold), Keep: int32(c.Keep)}
	for _, p := range c.Parts {
		res.Parts = append(res.Parts, &pb.ContextPart{Name: p.Name, Tokens: p.Tokens})
	}
	calls, totals, err := w.SessionLedger()
	if err != nil {
		return nil, toAPI(err)
	}
	res.ByModel, res.ByPurpose = usageGroupsMsg(totals.ByModel), usageGroupsMsg(totals.ByPurpose)
	if r.Msg.Calls {
		for _, c := range calls {
			res.Calls = append(res.Calls, usageCallMsg(c))
		}
	}
	return ok(res)
}

func (h sessionService) Compact(ctx context.Context, r req[pb.CompactRequest]) (*connect.Response[pb.CompactResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.Compact(ctx, r.Msg.Focus)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.CompactResponse{EventsCompacted: int32(res.EventsCompacted), SummaryChars: int32(res.SummaryChars), Before: usageMsg(res.Before), After: usageMsg(res.After)})
}

func goalMsg(g api.Goal) *pb.Goal {
	return &pb.Goal{Condition: g.Condition, Continues: int32(g.Continues), Max: int32(g.Max), Last: g.Last}
}

func (h sessionService) SetGoal(ctx context.Context, r req[pb.SetGoalRequest]) (*connect.Response[pb.SetGoalResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	g, err := w.SetGoal(r.Msg.Condition)
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.SetGoalResponse{Goal: goalMsg(g)})
}

func (h sessionService) GetGoal(ctx context.Context, r req[pb.GetGoalRequest]) (*connect.Response[pb.GetGoalResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	g, err := w.Goal()
	if err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.GetGoalResponse{Goal: goalMsg(g)})
}

func (h sessionService) ClearGoal(ctx context.Context, r req[pb.ClearGoalRequest]) (*connect.Response[pb.ClearGoalResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	if err := w.ClearGoal(); err != nil {
		return nil, toAPI(err)
	}
	return ok(&pb.ClearGoalResponse{})
}

func (h sessionService) SearchSession(ctx context.Context, r req[pb.SearchSessionRequest]) (*connect.Response[pb.SearchSessionResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	found, prompt := w.SearchSession(r.Msg.Terms)
	return ok(&pb.SearchSessionResponse{Found: int32(found), Prompt: prompt})
}

func (h sessionService) Approve(ctx context.Context, r req[pb.ApproveRequest]) (*connect.Response[pb.ApproveResponse], error) {
	if r.Msg.Decision == pb.Decision_DECISION_UNSPECIFIED {
		return nil, apiError(connect.CodeInvalidArgument, "INVALID_DECISION", errors.New("decision is required"))
	}
	if err := h.answer(ctx, r.Msg.Workspace, r.Msg.RequestId, reply{decision: decision(r.Msg.Decision)}); err != nil {
		return nil, err
	}
	return ok(&pb.ApproveResponse{})
}

func (h sessionService) Answer(ctx context.Context, r req[pb.AnswerRequest]) (*connect.Response[pb.AnswerResponse], error) {
	if err := h.answer(ctx, r.Msg.Workspace, r.Msg.RequestId, reply{text: r.Msg.Answer}); err != nil {
		return nil, err
	}
	return ok(&pb.AnswerResponse{})
}

// answer delivers a reply to a running turn's request, or else to one of
// the workspace's background tasks' requests.
func (h sessionService) answer(ctx context.Context, workspace, id string, rep reply) error {
	err := h.s.broker.answer(id, rep)
	if err == nil || workspace == "" {
		return err
	}
	w, werr := h.s.workspace(ctx, workspace)
	if werr != nil {
		return err
	}
	if terr := w.AnswerTaskRequest(id, rep.decision, rep.text); terr == nil {
		return nil
	}
	return err
}

func (h sessionService) ListRewindPoints(ctx context.Context, r req[pb.ListRewindPointsRequest]) (*connect.Response[pb.ListRewindPointsResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	points, err := w.RewindPoints()
	if err != nil {
		return nil, toAPI(err)
	}
	out := &pb.ListRewindPointsResponse{}
	for _, p := range points {
		out.Points = append(out.Points, &pb.RewindPoint{Index: int32(p.Index), Text: p.Text, Time: timestamppb.New(p.Time), Files: p.Files, Conversation: p.Conversation})
	}
	return ok(out)
}

func (h sessionService) Rewind(ctx context.Context, r req[pb.RewindRequest]) (*connect.Response[pb.RewindResponse], error) {
	w, err := h.s.workspace(ctx, r.Msg.Workspace)
	if err != nil {
		return nil, err
	}
	res, err := w.Rewind(ctx, int(r.Msg.Index), api.RewindMode(r.Msg.Mode), r.Msg.Force)
	if err != nil {
		return nil, toAPI(err)
	}
	c := res.Compacted
	return ok(&pb.RewindResponse{Mode: string(res.Mode), Restored: res.Restored, Prompt: res.Prompt,
		Compacted: &pb.CompactResponse{EventsCompacted: int32(c.EventsCompacted), SummaryChars: int32(c.SummaryChars), Before: usageMsg(c.Before), After: usageMsg(c.After)}})
}
