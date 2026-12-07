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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTSAndReactAuditRules(t *testing.T) {
	monolithic := strings.Repeat("export const x = 1;\n", 455)
	longFn := "export function big() {\n" + strings.Repeat("  const x = 1;\n", 82) + "}\n"
	deep := "function f() {\n  if (a) {\n    if (b) {\n      if (c) {\n        if (d) {\n          if (e) {\n          }\n        }\n      }\n    }\n  }\n}\n"
	unsafeAny := "const x: any = 1;\nconst y = x as any;\n// @ts-ignore\n// @ts-expect-error\n"
	dryA := "const a = 'a very long repeated typescript string literal exceeding forty chars';\n"
	dryB := "const b = 'a very long repeated typescript string literal exceeding forty chars';\n"
	testBranch := "it('works', () => {\n  if (cond) {\n    expect(1).toBe(1);\n  }\n});\n"
	reactOversized := strings.Repeat("export const A = () => <div />;\n", 255)
	reactBad := "export const List = ({ items }) => items.map((x, index) => <div key={index} onClick={() => {}}>{x}</div>);\n"

	cases := []struct {
		name     string
		entry    string
		files    map[string][]byte
		wantRule string
		wantHit  bool
	}{
		{"ts-monolithic", "typescript.audit", map[string][]byte{"big.ts": []byte(monolithic)}, "monolithic-file", true},
		{"ts-long-fn", "typescript.audit", map[string][]byte{"long.ts": []byte(longFn)}, "long-function", true},
		{"ts-deep-nesting", "typescript.audit", map[string][]byte{"deep.ts": []byte(deep)}, "deep-nesting", true},
		{"ts-unsafe-any", "typescript.audit", map[string][]byte{"any.ts": []byte(unsafeAny)}, "unsafe-any", true},
		{"ts-dry", "typescript.audit", map[string][]byte{"a.ts": []byte(dryA), "b.ts": []byte(dryB)}, "dry-repeated-literal", true},
		{"ts-test-branching", "typescript.audit", map[string][]byte{"app.test.ts": []byte(testBranch)}, "test-branching", true},
		{"react-oversized", "react.audit", map[string][]byte{"App.tsx": []byte(reactOversized)}, "oversized-component", true},
		{"react-index-key", "react.audit", map[string][]byte{"List.jsx": []byte(reactBad)}, "react-index-key", true},
		{"react-clickable-div", "react.audit", map[string][]byte{"List.jsx": []byte(reactBad)}, "react-clickable-div", true},
		{"ts-skips-jsx", "typescript.audit", map[string][]byte{"List.jsx": []byte(reactBad)}, "react-index-key", false},
		{"ts-skips-any-in-comment", "typescript.audit", map[string][]byte{"ok.ts": []byte("// never use : any or as any here\nexport const x: number = 1;\n")}, "unsafe-any", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runReport(t, memWorkspace{files: tc.files}, tc.entry)
			assert.Equal(t, tc.wantHit, hasRule(rep, tc.wantRule), "findings: %+v", rep.Findings)
		})
	}
}
