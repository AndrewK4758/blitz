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

package skillaudit

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGoAuditRules(t *testing.T) {
	longBody := "package p\nfunc longFn() {\n" + strings.Repeat("\t_ = 1\n", 82) + "}\n"
	complexBody := "package p\nfunc complexFn(a, b bool) {\n" +
		strings.Repeat("\tif a && b {\n\t}\n", 7) + "}\n"
	monolithic := "package p\n" + strings.Repeat("// line\n", 505)
	dryA := "package p\nconst a = \"this is a sufficiently long repeated string literal for dry check\"\n"
	dryB := "package p\nconst b = \"this is a sufficiently long repeated string literal for dry check\"\n"
	testFile := `package p
import "testing"

func helperWithoutCall(t *testing.T) {
	t.Log("hi")
}

func helperWithCall(t *testing.T) {
	t.Helper()
	t.Log("hi")
}

func TestLoopBranch(t *testing.T) {
	for _, tc := range []bool{true, false} {
		if tc {
			t.Log("yes")
		} else {
			t.Log("no")
		}
	}
}
`

	cases := []struct {
		name     string
		files    map[string][]byte
		args     []string
		wantRule string
		wantHit  bool
	}{
		{"monolithic-file", map[string][]byte{"big.go": []byte(monolithic)}, nil, "monolithic-file", true},
		{"max-lines-override", map[string][]byte{"small.go": []byte("package p\nvar a = 1\nvar b = 2\n")}, []string{"--max-lines=2"}, "monolithic-file", true},
		{"long-function", map[string][]byte{"long.go": []byte(longBody)}, nil, "long-function", true},
		{"high-complexity", map[string][]byte{"cx.go": []byte(complexBody)}, nil, "high-complexity", true},
		{"dry-repeated-literal", map[string][]byte{"a.go": []byte(dryA), "b.go": []byte(dryB)}, nil, "dry-repeated-literal", true},
		{"test-helper-missing", map[string][]byte{"p_test.go": []byte(testFile)}, nil, "test-helper-missing", true},
		{"test-branching-in-loop", map[string][]byte{"p_test.go": []byte(testFile)}, nil, "test-branching-in-loop", true},
		{"skips-struct-tags", map[string][]byte{"a.go": []byte("package p\ntype A struct { X string `json:\"long_repeated_struct_tag_that_exceeds_forty_chars\"` }\n"), "b.go": []byte("package p\ntype B struct { X string `json:\"long_repeated_struct_tag_that_exceeds_forty_chars\"` }\n")}, nil, "dry-repeated-literal", false},
		{"clean-file", map[string][]byte{"clean.go": []byte("package p\nfunc ok() int { return 1 }\n")}, nil, "long-function", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runReport(t, memWorkspace{files: tc.files}, "go.audit", tc.args...)
			assert.Equal(t, tc.wantHit, hasRule(rep, tc.wantRule), "findings: %+v", rep.Findings)
		})
	}
}

func TestGoAuditASTAndEdgeCases(t *testing.T) {
	// Exercises &&, ||, switch/case, select/comm, range in goComplexity,
	// ForStmt & t.Run if/else branching, non-testing helpers, .pb.go skipping,
	// and unparseable syntax skipping.
	allComplexitySrc := `package p
func mega(a, b, c bool, xs []int, ch1, ch2 chan int) int {
	if (a && b) || (b && c) || (a || c) {
		return 1
	}
	for range xs {
		if a {
			return 2
		}
	}
	switch len(xs) {
	case 0:
		return 0
	case 1:
		return 1
	case 2:
		return 2
	case 3:
		return 3
	default:
	}
	select {
	case <-ch1:
		return 4
	case <-ch2:
		return 5
	}
	return 6
}
`
	testBranchingSrc := `package p
import "testing"

func helperNoParams() {}
func helperNonTesting(x int) int { return x }

func TestForLoopBranch(t *testing.T) {
	for i := 0; i < 2; i++ {
		if i == 0 {
			t.Log("zero")
		} else {
			t.Log("nonzero")
		}
	}
}

func TestTRunBranch(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		if true {
			t.Log("a")
		} else {
			t.Log("b")
		}
	})
}
`

	cases := []struct {
		name     string
		files    map[string][]byte
		wantScan int
		wantRule string
		wantHit  bool
	}{
		{
			name:     "ast complexity with && || switch select range",
			files:    map[string][]byte{"cx.go": []byte(allComplexitySrc)},
			wantScan: 1,
			wantRule: "high-complexity",
			wantHit:  true,
		},
		{
			name:     "for-loop branching and t.Run branching in test",
			files:    map[string][]byte{"a_test.go": []byte(testBranchingSrc)},
			wantScan: 1,
			wantRule: "test-branching-in-loop",
			wantHit:  true,
		},
		{
			name:     "skips pb.go and unparseable go file",
			files:    map[string][]byte{"api.pb.go": []byte("package pb\n"), "broken.go": []byte("package p\nfunc broken( {\n")},
			wantScan: 1, // broken.go is counted in FilesScanned before parser skips it; api.pb.go is skipped
			wantRule: "long-function",
			wantHit:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runReport(t, memWorkspace{files: tc.files}, "go.audit")
			assert.Equal(t, tc.wantScan, rep.FilesScanned)
			assert.Equal(t, tc.wantHit, hasRule(rep, tc.wantRule), "findings: %+v", rep.Findings)
		})
	}

	// Cancelled context stops runGoAudit cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := Run(ctx, memWorkspace{files: map[string][]byte{"a.go": []byte("package p\n")}}, "go.audit", nil)
	require.ErrorIs(t, err, context.Canceled)
}
