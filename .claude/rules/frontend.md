# Frontend (20% of the score)

The case requires Vue.js. The core user flow must be complete and coherent end
to end.

## The flow the UI must carry

1. Write a brief.
2. See the generated segment:
   - in a form a marketer can read, not only raw JSON;
   - how many people it reaches per channel, after consent.
3. Watch the SMS and email content stream in.
4. Before approving:
   - preview, rendered for real sample recipients;
   - edit, with live limits (SMS 160, subject 80);
   - approve.
5. Watch sending live per channel: sent, failed, skipped and retrying.

## Rules

- Every async step has loading, error and empty states. LLM failures and
  validation errors show a way to retry or edit.
- The backend is the source of truth for validation. Client-side checks only
  mirror it for instant feedback.
- Double-clicking or double-submitting approve is safe: the button state covers
  the UI and idempotency covers the server.
- The API is same-origin: served behind one host, with no CORS workarounds. No
  secrets go into the bundle.
- The UI is deliberate and polished, not a template default: consistent spacing,
  type and colour, and accessible labels.
- Logic-heavy pieces get unit tests (stream parsing, counters). One end-to-end
  test covers the full flow.
