---
title: Blitz 1.3.7
weight: 1
---

Blitz 1.3.7 adds an experimental optimizer for each conversation. It sends the model less: filler goes from your prompts, and noise from tool output, while the conversation itself keeps everything.

### Get started

1. Update Blitz. It updates itself, or run `sudo apt upgrade` or `brew upgrade --cask blitz`, or download it from the [GitHub release](https://github.com/retail-cortex/blitz/releases/tag/v1.3.7).
2. In a conversation, in the terminal or the desktop app, type `/optimize coding` (or `/optimize on` for the `general` mode). Blitz warns that the feature is experimental. `/optimize off` turns it off again.

### What's better

- **Leaner prompts.** Openers like "Hi, could you please…", "I'd like you to…" and "Would you mind…", sign-offs like "Thanks so much in advance!" and a closing ", please" are left out of what the model reads, at every sentence, not just the first. In `general` mode, runs of whitespace also collapse and JSON is minified. Code blocks, inline code, stack traces, file paths and pasted content are never changed.
- **Quieter tool output.** Results from shell commands, background processes, `web_fetch` and MCP tools lose terminal colour codes, progress-bar redraws, runs of blank lines and repeated lines. Output over the budget keeps its first 30% and its last 70%, so the error at the end of a long test run survives. `/optimize tokens 4000` sets the budget (2000 estimated tokens by default).
- **Nothing lost.** Only what is sent changes. The conversation keeps the full prompts and output, so `/optimize off` restores the full context from the next model call. `read_file`, search and edit results are never trimmed.
- **Per conversation.** Each conversation keeps its own settings, and snapshots carry them. With telemetry on, `blitz.optimizer.chars_saved` counts what the optimizer saved.

### Good to know

- The optimizer is off unless you turn it on, and it may reduce the agent's accuracy. Turn it off for work where every word of a prompt matters.
- In the desktop app it is a command for now (`/optimize`), not yet a switch in the window.
- Front ends can read and change the settings through the service's new `GetSessionOptimizer` and `SetSessionOptimizer` calls.
