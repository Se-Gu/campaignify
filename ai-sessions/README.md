# AI session records

Raw records of the AI sessions used to build this project.

## Contents

- `claude-code/<session-id>.jsonl`: raw Claude Code transcripts, one per
  session.
- `claude-code/<session-id>/subagents/`: transcripts of subagents spawned in
  that session (research, documentation lookups).
- `claude-code/<session-id>/tool-results/`: large tool outputs that Claude Code
  stores next to the transcript.

## What was changed, and why

The transcripts are unedited except for privacy masking. The masking is done by
`scripts/sessions/sessions.py export`; nothing is edited by hand.

- **Harness context** about the author's machine and account, which is unrelated
  to this project, is replaced with `[redacted: …]` markers. This covers:
  - the system prompt snapshot;
  - instruction files from outside this repository;
  - tool, skill, agent and connector listings;
  - working directories;
  - account identifiers and e-mail;
  - raw API request copies, which duplicate the conversation together with
    that context.
- **Connector tool results:** results of account-level connector tools are
  replaced, because they return data from outside this project. Connector tool
  names other than the ones this project uses appear as `[redacted-tool]`.
- **Names, addresses and paths:**
  - private names and identifiers appear as `[redacted]`;
  - e-mail addresses outside public or example domains appear as
    `[redacted-email]`;
  - the home directory appears as `~`.
- **Images:** text masking cannot see inside a picture, and a pasted
  screenshot can show the rest of the author's screen. So every image is
  replaced with an `[image removed: …]` marker, except screenshots of this app
  that the headless container browser saved and Claude read back to check the
  UI. The design mockups that were pasted into a session are committed in
  [`docs/design/`](../docs/design/) instead.

Conversation turns, tool calls and tool results are otherwise as recorded.
Nothing is summarised or reordered, and nothing else is removed.

The early sessions ran before the isolated setup described below existed, so
they carry more redaction markers than later ones.

## Verification

`python3 -I scripts/sessions/sessions.py check` scans every file git would
commit for:

- private terms;
- secrets;
- unredacted harness context;
- connector tool names;
- unknown e-mail addresses;
- images outside the screenshots described above.

The git pre-commit hook in `.githooks/` runs the same check on every commit. The
term list is private and kept outside the repository. The tool never prints a
matched value.

## Isolated sessions

Later sessions run with a dedicated Claude Code config directory and claude.ai
connectors off. Instruction files from outside the repo are excluded. See
`scripts/claude-isolated.sh`. `sessions.py audit` reports what a raw
transcript contains before export, in counts only.

## Other AI tools

- **ChatGPT**, for the frontend redesign: it produced the two mockups in
  [`docs/design/`](../docs/design/) and a proposed implementation approach.
  Claude Code reviewed that proposal in the session that follows it and
  rejected part of it (React, Tailwind, Radix, the borrowed logo); the reasons
  are in that session and in `docs/design/README.md`. Chat:
  https://chatgpt.com/share/6b2c371d-83d8-83ed-83f7-e5d9891837fb
