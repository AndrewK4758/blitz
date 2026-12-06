#!/usr/bin/env bash
# Copyright 2026 Retail Cortex
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# The monorepo's dependency rules (AGENTS.md, Layout; .agents/specs/002
# TOOL-02, TOOL-03), checked on the build graph. Libraries only: tests may
# use the engine and servicetest.
#
#   bazel run //tools:check_deps
set -euo pipefail
cd "${BUILD_WORKSPACE_DIRECTORY:-$(dirname "$0")/..}"

failed=0
# empty <what> <query>: the query must find nothing.
empty() {
	local out
	out="$(bazel query --noshow_progress --output=label "$2" 2>/dev/null)"
	if [ -n "$out" ]; then
		echo "✗ $1:" >&2
		sed 's/^/    /' <<<"$out" >&2
		failed=1
	else
		echo "✓ $1"
	fi
}

libs='kind("go_library", %s)'
# shellcheck disable=SC2059
{
	empty "front ends and the contract don't reach the engine" \
		"$(printf "$libs" 'deps(kind("go_library", //apps/tray/... + //apps/electron/... + //pkg/api/... + //pkg/client/... + //pkg/socket/...))') intersect //pkg/engine/..."
	empty "shared packages don't reach the apps" \
		"$(printf "$libs" 'deps(kind("go_library", //pkg/...))') intersect //apps/..."
	empty "the CLI doesn't reach the engine (every workspace runs in blitzd)" \
		"$(printf "$libs" 'deps(kind("go_library", //apps/cli/...))') intersect //pkg/engine/..."
	empty "the CLI doesn't reach the other apps" \
		"$(printf "$libs" 'deps(kind("go_library", //apps/cli/...))') intersect (//apps/service/... + //pkg/service/... + //apps/tray/... + //apps/electron/...)"
	empty "the service doesn't reach the other apps" \
		"$(printf "$libs" 'deps(kind("go_library", //apps/service/... + //pkg/service/...) except //pkg/service/servicetest/...)') intersect (//apps/cli/... + //apps/tray/... + //apps/electron/...)"
	empty "the Electron app's build tools don't reach the other apps" \
		"$(printf "$libs" 'deps(kind("go_library", //apps/electron/...))') intersect (//apps/cli/... + //apps/service/... + //pkg/service/... + //apps/tray/...)"
	empty "the tray doesn't reach the other apps or the engine" \
		"$(printf "$libs" 'deps(kind("go_library", //apps/tray/...))') intersect (//apps/cli/... + //apps/service/... + //pkg/service/... + //apps/electron/... + //pkg/engine/...)"
	empty "the page's host doesn't reach the engine (it runs in the tray, the desktop app's host)" \
		"$(printf "$libs" 'deps(kind("go_library", //pkg/pagehost/...))') intersect //pkg/engine/..."
	empty "no engine library is public" \
		'attr(visibility, "//visibility:public", kind("go_library", //pkg/engine/...))'
	# Outside this repository, only blitz-enterprise's shared connectors
	# reach engine libraries (its spec_013_connectors).
	if outside="$(grep -rn --include=BUILD.bazel '"@@//' pkg/engine | grep -v '"@@//internal/connectors:__pkg__"')"; then
		echo "✗ engine libraries are visible outside this repository only to blitz-enterprise's internal/connectors:" >&2
		sed 's/^/    /' <<<"$outside" >&2
		failed=1
	else
		echo "✓ engine libraries are visible outside this repository only to blitz-enterprise's internal/connectors"
	fi
	# The enterprise service builds on this repository, never the other
	# way (spec_053_enterprise EN-04).
	if enterprise="$(grep -rl --include='*.go' 'github.com/retail-cortex/blitz-enterprise' apps pkg tools build 2>/dev/null)"; then
		echo "✗ nothing here imports blitz-enterprise:" >&2
		sed 's/^/    /' <<<"$enterprise" >&2
		failed=1
	else
		echo "✓ nothing here imports blitz-enterprise"
	fi
}
exit $failed
