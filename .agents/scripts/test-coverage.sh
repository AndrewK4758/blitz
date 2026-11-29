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

# Runs local test suite with race detection and verifies coverage against floor.txt (≥94%).
# How to run: .agents/scripts/test-coverage.sh [bazel-flags...]
# Needs: Bazel 9.2, bash
set -euo pipefail
cd "$(dirname "$0")/../.."

echo "=== Running test suite with race detector and checking coverage floor ==="
tools/coverage.sh --config=race "$@"
echo "✓ Test coverage meets or exceeds CI threshold!"
