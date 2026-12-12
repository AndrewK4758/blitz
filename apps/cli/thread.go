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

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/retail-cortex/blitz/pkg/config"
	"github.com/retail-cortex/blitz/pkg/i18n"
	"github.com/retail-cortex/blitz/pkg/socket"
	pb "github.com/retail-cortex/blitz/proto/blitz/v1"
	"github.com/spf13/cobra"
)

// Implements: SRV-08

type threadRecord struct {
	ID             string          `json:"id"`
	Title          string          `json:"title,omitempty"`
	Agent          string          `json:"agent,omitempty"`
	Workspace      string          `json:"workspace,omitempty"`
	Worktree       string          `json:"worktree,omitempty"`
	WorktreePath   string          `json:"worktree_path,omitempty"`
	WorktreeBranch string          `json:"worktree_branch,omitempty"`
	Lifecycle      string          `json:"lifecycle,omitempty"`
	Pinned         bool            `json:"pinned,omitempty"`
	MessageCount   int32           `json:"message_count"`
	Created        string          `json:"created,omitempty"`
	Updated        string          `json:"updated,omitempty"`
	Messages       []threadMessage `json:"messages,omitempty"`
}

type threadMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
	Kind string `json:"kind,omitempty"`
	Time string `json:"time,omitempty"`
}

type threadSendResult struct {
	SessionID string  `json:"session_id"`
	RunID     string  `json:"run_id,omitempty"`
	Status    string  `json:"status"`
	Output    string  `json:"output,omitempty"`
	Error     string  `json:"error,omitempty"`
	Calls     int32   `json:"calls,omitempty"`
	Input     int64   `json:"input,omitempty"`
	OutputTok int64   `json:"output_tokens,omitempty"`
	CostUSD   float64 `json:"cost_usd,omitempty"`
}

func threadRecordOf(s *pb.SessionInfo, includeMessages bool) threadRecord {
	if s == nil {
		return threadRecord{}
	}
	rec := threadRecord{
		ID:             s.Id,
		Title:          s.Title,
		Agent:          s.Agent,
		Workspace:      s.Workspace,
		Worktree:       s.Worktree,
		WorktreePath:   s.WorktreePath,
		WorktreeBranch: s.WorktreeBranch,
		Lifecycle:      s.Lifecycle,
		Pinned:         s.Pinned,
		MessageCount:   s.MessageCount,
	}
	if s.Created != nil {
		rec.Created = s.Created.AsTime().UTC().Format(time.RFC3339)
	}
	if s.Updated != nil {
		rec.Updated = s.Updated.AsTime().UTC().Format(time.RFC3339)
	}
	if includeMessages {
		for _, m := range s.Messages {
			msg := threadMessage{Role: m.Role, Text: m.Text, Kind: m.Kind}
			if m.Time != nil {
				msg.Time = m.Time.AsTime().UTC().Format(time.RFC3339)
			}
			rec.Messages = append(rec.Messages, msg)
		}
	}
	return rec
}

func attachSessionService(ctx context.Context, g *globalFlags) (pb.SessionServiceClient, string, error) {
	cfg, err := loadConfig(g)
	if err != nil {
		return nil, "", err
	}
	dir, err := filepath.Abs(config.ExpandHome(cfg.Tools.WorkspaceDir))
	if err != nil {
		return nil, "", err
	}
	sock, err := ensureService(ctx)
	if err != nil {
		return nil, "", err
	}
	return pb.NewSessionServiceClient(socket.Client(sock), socket.BaseURL), dir, nil
}

// newThreadCommand is `blitz thread start|send|show|list` over SessionService
// (Implements: SRV-08).
func newThreadCommand(g *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "thread",
		Short: "Start, drive, inspect, and list Blitz threads over the daemon",
	}
	cmd.AddCommand(
		newThreadStartCommand(g),
		newThreadSendCommand(g),
		newThreadShowCommand(g),
		newThreadListCommand(g),
	)
	return cmd
}

func newThreadStartCommand(g *globalFlags) *cobra.Command {
	var title, worktreeName, worktreeRef string
	var worktree, asJSON bool
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start a new thread in the workspace",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, dir, err := attachSessionService(cmd.Context(), g)
			if err != nil {
				return err
			}
			res, err := svc.NewSession(cmd.Context(), connect.NewRequest(&pb.NewSessionRequest{
				Workspace:    dir,
				Worktree:     worktree || worktreeName != "" || worktreeRef != "",
				WorktreeName: worktreeName,
				WorktreeRef:  worktreeRef,
			}))
			if err != nil {
				return err
			}
			sess := res.Msg.Session
			if t := strings.TrimSpace(title); t != "" {
				targetDir := cmp.Or(sess.WorktreePath, dir)
				if renamed, rerr := svc.RenameSession(cmd.Context(), connect.NewRequest(&pb.RenameSessionRequest{
					Workspace: targetDir,
					Title:     t,
				})); rerr == nil && renamed.Msg.Session != nil {
					sess = renamed.Msg.Session
				}
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), threadRecordOf(sess, false))
			}
			if sess.WorktreeBranch != "" {
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("thread.started_worktree", "id", sess.Id, "branch", sess.WorktreeBranch, "path", sess.WorktreePath))
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), i18n.T("thread.started", "id", sess.Id))
			return nil
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "Optional initial title for the thread")
	cmd.Flags().BoolVar(&worktree, "worktree", false, "Start the thread in a new isolated git worktree")
	cmd.Flags().StringVar(&worktreeName, "worktree-name", "", "Optional short name for the new worktree")
	cmd.Flags().StringVar(&worktreeRef, "ref", "", "Git ref to branch the worktree from (default HEAD)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func newThreadSendCommand(g *globalFlags) *cobra.Command {
	var wait, plan, asJSON bool
	var maxTurns int
	var maxCostUSD float64
	cmd := &cobra.Command{
		Use:   "send <session-id> <prompt...>",
		Short: "Send a prompt to a thread (--wait streams until the turn finishes)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			sessionID := strings.TrimSpace(args[0])
			prompt := strings.Join(args[1:], " ")
			if prompt == "-" {
				data, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return err
				}
				prompt = strings.TrimSpace(string(data))
			}
			if strings.TrimSpace(prompt) == "" {
				return withCode(exitUsage, errors.New("prompt is required"))
			}
			svc, dir, err := attachSessionService(cmd.Context(), g)
			if err != nil {
				return err
			}
			turn := &pb.Turn{
				Text:       prompt,
				Plan:       plan,
				MaxTurns:   int32(maxTurns),
				MaxCostUsd: maxCostUSD,
			}
			if !wait {
				resp, err := svc.StartBackground(cmd.Context(), connect.NewRequest(&pb.StartBackgroundRequest{
					Workspace: dir,
					SessionId: sessionID,
					Turn:      turn,
				}))
				if err != nil {
					return err
				}
				run := resp.Msg.Run
				if asJSON {
					return writeJSON(cmd.OutOrStdout(), threadSendResult{
						SessionID: cmp.Or(run.SessionId, sessionID),
						RunID:     run.Id,
						Status:    run.State,
					})
				}
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("thread.sent_bg", "id", run.Id, "session", cmp.Or(run.SessionId, sessionID)))
				return nil
			}
			ctx, stop := interruptible(cmd.Context())
			defer stop()
			stream, err := svc.RunTurn(ctx, connect.NewRequest(&pb.RunTurnRequest{
				Workspace: dir,
				SessionId: sessionID,
				Turn:      turn,
			}))
			if err != nil {
				return err
			}
			var finished *pb.TurnFinished
			var wrote bool
			for stream.Receive() {
				ev := stream.Msg().Event
				switch k := ev.Kind.(type) {
				case *pb.TurnEvent_Text:
					if !asJSON && !k.Text.Thought && !k.Text.Repeat && k.Text.Text != "" {
						fmt.Fprint(cmd.OutOrStdout(), k.Text.Text)
						wrote = true
					}
				case *pb.TurnEvent_Finished:
					finished = k.Finished
				}
			}
			if err := stream.Err(); err != nil {
				return err
			}
			if asJSON {
				res := threadSendResult{SessionID: sessionID, Status: "done"}
				if finished != nil {
					res.Output = finished.Output
					if finished.After != nil {
						res.Calls = finished.After.Calls
						res.Input = finished.After.Input
						res.OutputTok = finished.After.Output
						res.CostUSD = finished.After.CostUsd
					}
					if finished.Error != nil {
						res.Status = "failed"
						res.Error = finished.Error.Message
					}
				}
				if err := writeJSON(cmd.OutOrStdout(), res); err != nil {
					return err
				}
				if res.Error != "" {
					return errors.New(res.Error)
				}
				return nil
			}
			if wrote {
				fmt.Fprintln(cmd.OutOrStdout())
			}
			if finished != nil && finished.Error != nil {
				return errors.New(finished.Error.Message)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "Wait for the turn to complete and print the reply")
	cmd.Flags().BoolVar(&plan, "plan", false, "Run in read-only plan mode")
	cmd.Flags().IntVar(&maxTurns, "max-turns", 0, "Stop after this many model calls (0 = unlimited)")
	cmd.Flags().Float64Var(&maxCostUSD, "max-cost-usd", 0, "Stop once the turn exceeds this cost in USD (0 = unlimited)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func newThreadShowCommand(g *globalFlags) *cobra.Command {
	var asJSON bool
	var limit int
	cmd := &cobra.Command{
		Use:   "show [session-id]",
		Short: "Show a thread's metadata and transcript (defaults to the active session)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			svc, dir, err := attachSessionService(cmd.Context(), g)
			if err != nil {
				return err
			}
			var sess *pb.SessionInfo
			if len(args) == 1 {
				res, err := svc.LoadSession(cmd.Context(), connect.NewRequest(&pb.LoadSessionRequest{
					Workspace: dir,
					Ref:       args[0],
				}))
				if err != nil {
					return withCode(exitUsage, err)
				}
				sess = res.Msg.Session
			} else {
				res, err := svc.GetActiveSession(cmd.Context(), connect.NewRequest(&pb.GetActiveSessionRequest{
					Workspace: dir,
				}))
				if err != nil {
					return err
				}
				if res.Msg.Session == nil {
					return withCode(exitUsage, errors.New("no active session"))
				}
				sess = res.Msg.Session
			}
			rec := threadRecordOf(sess, true)
			if limit > 0 && len(rec.Messages) > limit {
				rec.Messages = rec.Messages[len(rec.Messages)-limit:]
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), rec)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, i18n.T("thread.show_header", "id", rec.ID, "title", cmp.Or(rec.Title, "-"), "agent", cmp.Or(rec.Agent, "-")))
			if rec.WorktreeBranch != "" {
				fmt.Fprintln(out, i18n.T("thread.show_worktree", "branch", rec.WorktreeBranch, "path", rec.WorktreePath))
			}
			if len(rec.Messages) == 0 {
				fmt.Fprintln(out, i18n.T("thread.show_messages_none"))
				return nil
			}
			for _, m := range rec.Messages {
				role := i18n.T("thread.role_model")
				if m.Role == "user" {
					role = i18n.T("thread.role_user")
				}
				fmt.Fprintf(out, "\n[%s]\n%s\n", role, m.Text)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "Show only the last N messages (0 = all)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func newThreadListCommand(g *globalFlags) *cobra.Command {
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List threads in this workspace (--all: every workspace)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			svc, dir, err := attachSessionService(cmd.Context(), g)
			if err != nil {
				return err
			}
			res, err := svc.ListSessions(cmd.Context(), connect.NewRequest(&pb.ListSessionsRequest{
				Workspace: dir,
				All:       all,
			}))
			if err != nil {
				return err
			}
			items := make([]threadRecord, len(res.Msg.Sessions))
			for i, s := range res.Msg.Sessions {
				items[i] = threadRecordOf(s, false)
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), items)
			}
			if len(items) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("thread.none"))
				return nil
			}
			for _, s := range items {
				title := cmp.Or(s.Title, "-")
				fmt.Fprintf(cmd.OutOrStdout(), "%s  %s  %s\n", s.ID, title, i18n.N("session.messages", int(s.MessageCount)))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "List threads across every workspace")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}
