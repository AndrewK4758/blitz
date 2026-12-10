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

package graph

import (
	"path"
	"runtime"
	"strings"
)

func isAbsExternalRef(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 &&
		((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func cleanExtRoot(r string) string {
	s := strings.ReplaceAll(strings.TrimSpace(r), `\`, "/")
	if s == "" || s == "/" {
		return ""
	}
	return strings.TrimRight(s, "/")
}

func matchExtPrefix(p, root string) bool {
	if root == "" {
		return false
	}
	fold := runtime.GOOS == "windows" || runtime.GOOS == "darwin" || (len(root) >= 2 && root[1] == ':')
	if len(p) == len(root) {
		if fold {
			return strings.EqualFold(p, root)
		}
		return p == root
	}
	if len(p) > len(root) && p[len(root)] == '/' {
		if fold {
			return strings.EqualFold(p[:len(root)], root)
		}
		return p[:len(root)] == root
	}
	return false
}

func trimExtRoot(p string, roots []string) (root, rel string, ok bool) {
	slash := strings.ReplaceAll(p, `\`, "/")
	best := ""
	for _, r := range roots {
		if matchExtPrefix(slash, r) && len(r) > len(best) {
			best = r
		}
	}
	if best == "" {
		return "", p, false
	}
	return best, strings.TrimPrefix(slash[len(best):], "/"), true
}

func inAnyExtRoot(p string, roots []string) bool {
	_, _, ok := trimExtRoot(p, roots)
	return ok
}

func hasExactExtRoot(p string, roots []string) bool {
	np := cleanExtRoot(p)
	if np == "" {
		return false
	}
	fold := runtime.GOOS == "windows" || runtime.GOOS == "darwin" || (len(np) >= 2 && np[1] == ':')
	for _, r := range roots {
		nr := cleanExtRoot(r)
		if nr == "" {
			continue
		}
		if fold || (len(nr) >= 2 && nr[1] == ':') {
			if strings.EqualFold(np, nr) {
				return true
			}
			continue
		}
		if np == nr {
			return true
		}
	}
	return false
}

func docStoredHash(d DocInput) string {
	if cr := cleanExtRoot(d.RootDir); cr != "" {
		return cr + "\x00" + d.Hash
	}
	return d.Hash
}

func rootScopeOf(ref string, extRoots []string) string {
	root, _, ok := trimExtRoot(ref, extRoots)
	if !ok {
		return ""
	}
	return root
}

func scopedID(prefix, rootDir, name string) string {
	if rootDir == "" {
		return prefix + name
	}
	return prefix + "ext:" + rootDir + "::" + name
}

func splitScopedSymTarget(tgt string) (rootScope, name string, ok bool) {
	if !strings.HasPrefix(tgt, "sym:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(tgt, "sym:")
	if after, hasExt := strings.CutPrefix(rest, "ext:"); hasExt {
		if rootScope, name, hasSep := strings.Cut(after, "::"); hasSep {
			return rootScope, name, true
		}
	}
	return "", rest, true
}

func extRootFromID(id string) string {
	colon := strings.IndexByte(id, ':')
	if colon < 0 {
		return ""
	}
	after, ok := strings.CutPrefix(id[colon+1:], "ext:")
	if !ok {
		return ""
	}
	root, _, hasSep := strings.Cut(after, "::")
	if !hasSep {
		return ""
	}
	return root
}

func docRelPath(d DocInput, extRoots []string) string {
	if d.RelPath != "" {
		return d.RelPath
	}
	if d.RootDir != "" {
		if cr := cleanExtRoot(d.RootDir); cr != "" {
			if _, rel, ok := trimExtRoot(d.Ref, []string{cr}); ok && rel != "" {
				return rel
			}
		}
	}
	if len(extRoots) > 0 {
		if _, rel, ok := trimExtRoot(d.Ref, extRoots); ok && rel != "" {
			return rel
		}
	}
	return d.Ref
}

func docRelDir(d DocInput) string {
	return path.Dir(docRelPath(d, nil))
}
