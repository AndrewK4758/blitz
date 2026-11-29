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

# Runs format, license headers, dependency isolation, and build tidy checks.
# How to run: .agents/scripts/preflight.sh
# Needs: Bazel 9.2, bash
set -euo pipefail
cd "$(dirname "$0")/../.."

echo "=== Running check_format (gofmt, gazelle, license headers) ==="
tools/check_format.sh

echo "=== Running dependency boundaries check ==="
bazel run --noshow_progress --ui_event_filters=-info,-stderr //tools:check_deps

echo "=== Running build & Go module tidy ==="
bazel run --noshow_progress --ui_event_filters=-info,-stderr //tools:tidy

echo "✓ All preflight checks passed successfully!"
