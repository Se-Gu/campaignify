# Architecture and decisions

The architecture is judged on:

- fit to the problem;
- clear separation of responsibilities;
- security, scalability and maintainability considered;
- no needless complexity;
- alternatives and trade-offs weighed.

The "why" counts as much as the "what".

## The architecture is locked once agreed

- `docs/architecture.md` is the design. Code follows it.
- During implementation, only bug fixes and edge cases are in scope. Changing a
  component, the data flow, storage, the queue or a public contract needs the
  user's explicit approval and a DECISIONS.md entry before any code.
- If the code and the doc disagree, stop and raise it. Do not silently pick one.

## Design rules

- Each component has one job:
  - HTTP handlers hold no business logic;
  - the delivery worker knows nothing about the LLM;
  - the LLM layer knows nothing about SQL.
- Security properties (consent, SQL safety, rate limits) live in code, never
  only in a prompt.
- Pick the well-understood option unless there is a stated reason not to. Each
  added container or dependency has a reason in DECISIONS.md.
- For every choice, name its scale limit and the next step past it. Do not build
  for a scale we don't need.

## DECISIONS.md entries

Each significant decision gets a short entry:

- context;
- the decision;
- alternatives considered;
- why this one;
- consequences, including what we gave up.

When a decision changes, update its entry. A stale entry is worse than none.
