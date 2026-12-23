# LLM integration (25% of the score; "the most important part" of the case)

Calling Claude is not enough. Its output has to be made reliable.

## Requirements

- Claude's output is structured JSON, and the backend validates it before use.
- The segment rule is never executed as SQL. It is a constrained rule (allowed
  fields, operators and value types) that our code compiles into parameterised
  SQL.
- The brief is untrusted input (prompt injection). The defence is documented.
- Rule and content correctness are measured with an eval set: sample briefs and
  their expected results.
- Channel limits: SMS at most 160 characters, email subject at most 80
  characters. Placeholders such as `{{first_name}}` are supported.
- SMS and email content streams to the screen as it is generated.
- The API key comes from `ANTHROPIC_API_KEY` (or, through a gateway,
  `ANTHROPIC_AUTH_TOKEN` with `ANTHROPIC_BASE_URL`, D27), and `.env.example`
  is committed.
  With no key, the app runs end to end on a mock LLM, and every test runs on the
  mock.

## Rules

- Enforce safety in code, not in the prompt. Whatever the brief says, the model
  cannot:
  - select users who have not consented;
  - emit SQL;
  - call tools;
  - send anything.

  A human approves every campaign.
- Every model output and every human edit passes through the same validator.
  Unknown fields, operators or placeholders are rejected with a specific error.
- Count characters as Unicode code points (Go: `utf8.RuneCountInString`, never
  `len`). Check length against the worst-case rendered placeholders, not only
  against the template.
- When validation fails, make a bounded number of repair attempts that feed the
  exact errors back to the model. Then show the error to the user. Never pass
  invalid output on silently.
- Check `stop_reason` (`max_tokens`, `refusal`) before parsing.
- Claude API constraints that shape the design:
  - Structured outputs (`output_config.format`) do not allow recursive schemas
    or `minLength`/`maxLength`, so length and depth limits are enforced in code.
  - Assistant prefill returns a 400 on current models.
  - The model ID is configuration, never hard-coded in logic.
- Prompts live in versioned files. Each generation records its prompt version
  and model.
- Never log the API key. Prompts carry only synthetic seed data.
- Every injection pattern we claim to defend against has an eval case or a test.
- Only report eval numbers from runs whose command and output are in the repo.
  The README says whether the real API was tried, with evidence (outputs, logs,
  session excerpt).
