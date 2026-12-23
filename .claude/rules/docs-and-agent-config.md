# Documentation and agent configuration

The repo should be easy for another developer or coding agent to pick up.
Wrong or stale docs count against us more than missing ones: a dead command, a
wrong file name or an outdated rule. Little and correct beats a lot and stale.

## Required files

- `README.md`:
  - setup steps;
  - a short architecture summary;
  - **Known limitations** (never delete it; keep it current);
  - whether the real Claude API was tried, with the evidence.
- `DECISIONS.md`: the decisions, the alternatives and the reasons.
- `CLAUDE.md`:
  - committed, never gitignored;
  - holds the commands, the architecture map and project-specific rules.
- `.env.example`.
- `ai-sessions/` (see `ai-collaboration.md`).

## Rules

- A change to commands, file layout, env vars, endpoints or behaviour updates the
  affected docs in the same commit.
- Every command in any doc is one we have actually run. Do not document planned
  commands as if they exist.
- Keep CLAUDE.md short:
  - commands;
  - where things live;
  - rules that the code does not make obvious.

  Link to other docs instead of copying them.
- At submission, these `.claude/rules/` files and any hooks or skills match the
  code. Remove whatever no longer applies.
- Directory names make module boundaries obvious.
