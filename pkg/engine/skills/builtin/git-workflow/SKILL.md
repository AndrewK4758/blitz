---
name: git-workflow
description: Conventional commits, atomic checkpoints, and clean version control workflows
tags: [git, workflow, commits, devops]
version: "1.0.0"
author: "Blitz"
---
# Git Workflow & Atomic Checkpoints

1. **Atomic Commits**
   - Keep commits focused on a single change.
   - Commit as soon as tests pass and code compiles cleanly.

2. **Conventional Commit Formats**
   - `feat: [description]` for new capabilities
   - `fix: [description]` for bug fixes
   - `refactor: [description]` for structural improvements without behavioral change
   - `test: [description]` for adding or updating test cases
   - `chore: [description]` for dependency updates or build configurations
   - `checkpoint: [description]` for intermediate development checkpoints

3. **Commit, Push & PR Flow (Repo-Agnostic)**
   - **Verify first**: Check `git status` and `git diff`, and run the repository's build/test/format checks before staging.
   - **Stage & commit**: Stage intended files (`git add <paths>`) and commit with a conventional message. Never stage secrets, `.env` files, or scratch artifacts.
   - **Push**: Run `git push -u origin <branch>` (or `git push` if upstream is already set).
     - **SSH sandbox fallback (GitHub)**: If `git push` fails with `Permission denied (publickey)` or a `known_hosts` error on a GitHub SSH remote (`git@github.com:...`) while `gh auth status` is logged in, push over HTTPS using `gh` credentials without modifying `origin`:
       - Derive the HTTPS URL from `git remote get-url origin` (replacing `git@github.com:` with `https://github.com/`).
       - Run `git -c credential.helper='!gh auth git-credential' push -u <https-url> HEAD:<branch>`.
   - **Pull Request**: When asked to open or update a PR, run `gh pr create --fill` (or with explicit `--title`/`--body`), or `gh pr view` if one already exists for the branch.

