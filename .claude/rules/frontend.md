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

## Visual system (the redesign, D28)

- `docs/design/` holds the reference mockups and the list of places where the
  app departs from them. Reproduce the direction; do not redesign it.
- Every colour, type size, radius and gap comes from the tokens in
  `web/src/styles.css`; a literal one in a component is a bug. Layout
  dimensions (column widths, icon sizes) may be literal.
- One family (Geist, self-hosted) and Lucide icons at a consistent stroke.
- Flat white surfaces, 1 px borders, structure from whitespace and dividers.
- Orange (`--action`) is the one main action on a screen, nothing else. Links
  and emphasis are ink and weight, not colour.
- Not allowed: gradients, decorative shadows, glass, large radii, cards inside
  cards, coloured icon tiles, sparkle or "AI" icons, illustrations, extra
  dashboard metrics, and controls with nothing behind them.
- After changing a screen, render it in the container browser at 1600×1000
  and 375 px, compare with the reference, and fix what differs before calling
  it done. Compilation and passing tests are not a visual check.
