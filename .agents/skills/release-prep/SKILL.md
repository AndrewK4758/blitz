---
name: release-prep
description: Guides preparing, validating, and staging a new release for Blitz
---

# Release Preparation

Prepares a version release, verifying formatting, third-party dependency attributions, race test execution, and coverage floors.

Serves:
- `.agents/specs/001-overview.md`
- `.agents/specs/002-monorepo-toolchain.md`

## Procedure

1. **Execute release verification suite**:
   ```bash
   .agents/scripts/release-check.sh
   ```

2. **Update third-party notices**:
   If any dependencies were updated, ensure `THIRD_PARTY_NOTICES` is updated:
   ```bash
   tools/third_party_notices.sh
   ```

3. **Draft release notes**:
   - Add new release documentation under `docs/content/releases/blitz-vX.Y.Z.md`.
   - Update `docs/data/release.json` if building documentation previews.

4. **Run final preflight gate**:
   ```bash
   .agents/scripts/preflight.sh
   ```

5. **Verify git working tree status**:
   - Ensure all modified files and updated notices are staged.
   - Run pre-commit secret scans (`blitz security scan-secrets --staged` or standard git hooks).
