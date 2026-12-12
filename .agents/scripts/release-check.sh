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

# Validates preflight checks, third-party notices, test coverage, and clean git state for release.
# How to run: .agents/scripts/release-check.sh
# Needs: Bazel 9.2, git, bash
set -euo pipefail
cd "$(dirname "$0")/../.."

echo "=== 1. Preflight checks ==="
.agents/scripts/preflight.sh

echo "=== 2. Third-party notices validation ==="
tools/third_party_notices.sh

echo "=== 3. Test coverage suite (race enabled) ==="
tools/coverage.sh --config=race

echo "=== 4. Go vulnerability check (govulncheck) ==="
vuln_targets=()
for p in linux_amd64 darwin_arm64 windows_amd64; do
  vuln_targets+=("//apps/cli:blitz_$p" "//apps/service:blitzd_$p")
done
bazel build --strip=never "${vuln_targets[@]}"
for t in "${vuln_targets[@]}"; do
  bazel run @org_golang_x_vuln//cmd/govulncheck -- -mode=binary "$PWD/$(bazel cquery --strip=never --output=files "$t")"
done

echo "=== 5. Git status inspection ==="
if [ -n "$(git status --porcelain)" ]; then
  echo "⚠️ Warning: Working directory contains uncommitted changes or generated updates:"
  git status --short
else
  echo "✓ Working directory is clean."
fi

echo "✓ Release checks finished."
