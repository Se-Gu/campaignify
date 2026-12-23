# Working with AI (judged from the raw session logs)

Evaluators read the raw transcripts in `ai-sessions/`. They look for:

- how the problem was framed and structured for the AI;
- where the human steered;
- where an AI suggestion was questioned or rejected;
- how diffs were reviewed and output verified.

Tests and reviews done only by AI do not replace the human's own verification.

## How Claude works in this repo

- Before non-trivial work, state the plan and the alternatives in a few lines.
  When the choice belongs to the user, let them make it.
- Disagree when there is a reason. Name the weak points of the user's idea and
  of your own output.
- After each meaningful change, give a short **review focus**: the 2-4 places in
  the diff most likely to be wrong (concurrency, SQL, validation, retry math).
  Point at risk instead of summarising the diff.
- Never claim something works without running it. Report the command and its
  real result. When something was not run, say so plainly.
- When you find a bug in code written earlier in the project, call it out
  explicitly. Do not fix it quietly.
- When the user overrides a suggestion on a technical point, follow the user and
  record the decision in DECISIONS.md.

## Commits

- Small commits, one logical change each. The message says why.
- Never rewrite history: no squash, no rebase or amend of pushed commits, no
  force push.
- Commit only when the user asks or agrees.

## Session records (`ai-sessions/`)

- Every Claude Code session on this project goes in as its raw `.jsonl`,
  including subagent transcripts (`<session-id>/subagents/`). The `/export` text
  may sit next to it but is not enough on its own, because it omits tool output.
- claude.ai chats: share links. Other AI tools: name the tool and its purpose,
  and add the export or link. If prompts were prepared with another AI tool, say
  so.
- Mask secrets and personal data, and change nothing else. Do not summarise,
  reorder or delete conversation content.

## Isolation is a red line

Nothing from the author's other projects, work or accounts may reach this repo
or its session records.

- Run Claude Code for this repo only in the isolated setup:
  - `scripts/claude-isolated.sh`, which runs a preflight and refuses to start
    when isolation is missing;
  - or VS Code opened on this folder alone, whose local, gitignored
    `.vscode/settings.json` sets the same environment.
- Never read, list or search outside this repository, except:
  - the transcript directory;
  - the private term list.

  Tool output lands in the transcript, so anything that reads those prints
  counts, shapes and locations only, never values. `sessions.py` covers the
  routine cases.
- Project files stay in this repository. Do not sync, upload or copy them to
  cloud drives, document tools or any other workspace.
- Never quote private context in commands or messages, not even to check for it.
  Checks go through `sessions.py`, which reads the private term list itself and
  prints no matched values.
- Session files reach `ai-sessions/` only through
  `python3 -I scripts/sessions/sessions.py export`, never by copying by hand.
- `python3 -I scripts/sessions/sessions.py audit --src <transcript dir>` shows
  what a raw transcript carries.
- The pre-commit hook (`git config core.hooksPath .githooks`) blocks private
  content. Never bypass it with `--no-verify`.
- If a session cannot be shared, explain why in `ai-sessions/README.md`.
- Changes made after the last recorded session also need a record, so copying
  the final sessions is the last step before submission.
