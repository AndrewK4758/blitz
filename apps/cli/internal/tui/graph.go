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

package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/retail-cortex/blitz/pkg/api"
	"github.com/retail-cortex/blitz/pkg/i18n"
)

func runSlashGraph(ctx context.Context, app *App, rest string, interrupts <-chan os.Signal) {
	q, err := parseSlashGraphQuery(rest)
	if err != nil {
		fmt.Printf("%s✗ %s%s\n", Yellow, safe(err.Error()), Reset)
		return
	}
	sctx, stop := cancelOnSignal(ctx, interrupts)
	res, err := app.Workspace.QueryGraph(sctx, q)
	stop()
	if err != nil {
		fmt.Printf("%s✗ %s%s\n", Red, safe(err.Error()), Reset)
		return
	}
	PrintGraphResult(os.Stdout, res)
}

func parseSlashGraphQuery(rest string) (api.GraphQuery, error) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return api.GraphQuery{Operation: "overview"}, nil
	}
	switch fields[0] {
	case "overview", "query", "neighbors", "path", "community":
		op := fields[0]
		args := fields[1:]
		switch op {
		case "path":
			q := api.GraphQuery{Operation: "path"}
			if len(args) >= 1 {
				q.Query = args[0]
			}
			if len(args) >= 2 {
				q.Target = strings.Join(args[1:], " ")
			}
			return q, nil
		case "community":
			q := api.GraphQuery{Operation: "community"}
			if len(args) >= 1 {
				id, err := strconv.Atoi(args[0])
				if err != nil {
					return api.GraphQuery{}, fmt.Errorf("invalid community ID %q", args[0])
				}
				q.CommunityID = id
			}
			return q, nil
		default:
			return api.GraphQuery{Operation: op, Query: strings.Join(args, " ")}, nil
		}
	default:
		return api.GraphQuery{Operation: "query", Query: strings.TrimSpace(rest)}, nil
	}
}

// PrintGraphResult writes a knowledge graph query result to out.
func PrintGraphResult(out io.Writer, res api.GraphResult) {
	if res.Text != "" {
		fmt.Fprint(out, res.Text)
		if !strings.HasSuffix(res.Text, "\n") {
			fmt.Fprintln(out)
		}
		return
	}
	if res.Summary != "" {
		fmt.Fprintln(out, res.Summary)
		return
	}
	fmt.Fprintln(out, i18n.T("graph.summary", "op", res.Operation, "nodes", len(res.Nodes), "edges", len(res.Edges), "communities", len(res.Communities)))
}
