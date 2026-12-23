# Submission checklist (go through it before sending the link)

- [ ] The repo is public. In a fresh clone, `docker compose up` works with no
      `.env`.
- [ ] In a fresh clone, `make test` passes with only Docker and no API key.
- [ ] README: setup, architecture summary and known limitations are current.
      The real-API claim, if made, comes with evidence.
- [ ] DECISIONS.md and CLAUDE.md exist and agree with the code.
- [ ] `ai-sessions/` holds the raw records of every session, subagents and the
      latest changes included. They are masked, and a grep for private terms
      comes back empty.
- [ ] The commit history is small, meaningful steps and was never rewritten.
- [ ] No API keys, passwords or personal data in the repo or its history.
- [ ] Reply All to the case email with the repo link. Keep the repo public until
      the evaluation ends.
