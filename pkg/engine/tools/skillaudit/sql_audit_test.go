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
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSQLAuditRules(t *testing.T) {
	selectStar := "SELECT * FROM users LIMIT 10;\n"
	implicitJoin := "SELECT u.id FROM users u, orders o WHERE u.id = o.user_id LIMIT 10;\n"
	nested := "SELECT id FROM users WHERE id IN (SELECT user_id FROM orders WHERE item_id IN (SELECT id FROM items)) LIMIT 5;\n"
	cteOK := "WITH cte AS (SELECT id FROM items) SELECT id FROM users WHERE id IN (SELECT id FROM cte) LIMIT 5;\n"
	unbounded := "SELECT id, name FROM users;\n"
	aggregateOK := "SELECT COUNT(*) FROM users;\n"
	inlineConcat := `package db
func q(id string) string { return "SELECT name FROM users WHERE id = " + id }
`
	dryA := "SELECT id, email, created_at FROM users WHERE active = true LIMIT 50;\n"
	dryB := "SELECT id, email, created_at FROM users WHERE active = true LIMIT 50;\n"

	cases := []struct {
		name     string
		files    map[string][]byte
		wantRule string
		wantHit  bool
	}{
		{"sql-select-star", map[string][]byte{"q.sql": []byte(selectStar)}, "sql-select-star", true},
		{"sql-implicit-join", map[string][]byte{"q.sql": []byte(implicitJoin)}, "sql-implicit-join", true},
		{"sql-nested-subqueries", map[string][]byte{"q.sql": []byte(nested)}, "sql-nested-subqueries", true},
		{"sql-cte-ok", map[string][]byte{"q.sql": []byte(cteOK)}, "sql-nested-subqueries", false},
		{"sql-unbounded-select", map[string][]byte{"q.sql": []byte(unbounded)}, "sql-unbounded-select", true},
		{"sql-aggregate-ok", map[string][]byte{"q.sql": []byte(aggregateOK)}, "sql-unbounded-select", false},
		{"sql-string-concat", map[string][]byte{"db.go": []byte(inlineConcat)}, "sql-string-concat", true},
		{"sql-skips-test-inline", map[string][]byte{"db_test.go": []byte(inlineConcat)}, "sql-string-concat", false},
		{"dry-repeated-query", map[string][]byte{"a.sql": []byte(dryA), "b.sql": []byte(dryB)}, "dry-repeated-query", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := runReport(t, memWorkspace{files: tc.files}, "sql.audit")
			assert.Equal(t, tc.wantHit, hasRule(rep, tc.wantRule), "findings: %+v", rep.Findings)
		})
	}
}
