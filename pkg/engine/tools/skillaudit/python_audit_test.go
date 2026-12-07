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

func TestPythonAuditRules(t *testing.T) {
	monolithic := strings.Repeat("x = 1\n", 455)
	longFn := "def big():\n" + strings.Repeat("    x = 1\n", 72)
	deepFn := "def deep():\n    if a:\n        if b:\n            if c:\n                if d:\n                    if e:\n                        pass\n"
	bareExcept := "try:\n    x()\nexcept:\n    pass\n"
	libPrint := "def greet():\n    print('hello')\n"
	mainPrint := "if __name__ == '__main__':\n    print('cli')\n"
	dryA := "A = 'a very long repeated python string literal exceeding forty characters'\n"
	dryB := "B = 'a very long repeated python string literal exceeding forty characters'\n"
	testBranch := "def test_cases():\n    if True:\n        assert True\n    else:\n        assert False\n"

	cases := []struct {
		name     string
		files    map[string][]byte
		wantRule string
		wantHit  bool
	}{
		{"monolithic-file", map[string][]byte{"big.py": []byte(monolithic)}, "monolithic-file", true},
		{"long-function", map[string][]byte{"long.py": []byte(longFn)}, "long-function", true},
		{"deep-nesting", map[string][]byte{"deep.py": []byte(deepFn)}, "deep-nesting", true},
		{"bare-except", map[string][]byte{"ex.py": []byte(bareExcept)}, "bare-except", true},
		{"library-print", map[string][]byte{"lib.py": []byte(libPrint)}, "library-print", true},
		{"main-print-ok", map[string][]byte{"cli.py": []byte(mainPrint)}, "library-print", false},
		{"dry-repeated-literal", map[string][]byte{"a.py": []byte(dryA), "b.py": []byte(dryB)}, "dry-repeated-literal", true},
		{"test-branching", map[string][]byte{"test_app.py": []byte(testBranch)}, "test-branching", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runReport(t, memWorkspace{files: tc.files}, "python.audit")
			assert.Equal(t, tc.wantHit, hasRule(rep, tc.wantRule), "findings: %+v", rep.Findings)
		})
	}
}
