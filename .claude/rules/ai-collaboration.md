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
- The raw `.jsonl` contains the system prompt and every loaded instruction file,
  including CLAUDE.md files from parent directories. These hold private context
  from outside this project. Mask them with a scripted, reviewable step: a list
  of terms and their replacements. Then grep the output to confirm nothing is
  left.
- If a session cannot be shared, explain why in `ai-sessions/README.md`.
- Changes made after the last recorded session also need a record, so copying
  the final sessions is the last step before submission.
