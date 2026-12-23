# Design references

Two mockups for the frontend redesign, generated with ChatGPT (see
[ai-sessions/README.md](../../ai-sessions/README.md#other-ai-tools)).

- [`home.png`](home.png): new campaign brief and the campaign list.
- [`review.png`](review.png): review before approval, details on the left and
  the preview on the right.

They set the visual direction: flat white surfaces, thin borders, one orange
accent kept for the main action, dense tables, and a single sans-serif face.
They are a reference, not a specification. Where they disagree with what the
app does, the app wins:

| Mockup | What we build instead | Why |
|---|---|---|
| Branded email: logo, photo, button | The real subject and plain-text body in a fixed template, filled in for a sample recipient | Copy is plain text by design (architecture §7.3); there are no brand assets or product images to show |
| "insider one" logo | Campaignify | It is not our brand |
| Channel checkboxes | Both channels, with reach per channel | Approval sends on both channels; selecting channels would change a contract |
| Filter, row menus, "Saved", avatar | Left out | No backend behind them |
| Search | Filters the loaded list in the browser | No search endpoint; the list is small |
| "Partial failure" status | "Completed · N failed" | The statuses are draft, ready, sending and completed |
| "Approve & send" button | "Approve version N and send" | The version on the button is what the server checks; it stops approving copy that changed under you |
| Copy edited in place in the preview | "Edit copy" swaps the preview for the editor with live counters | One editor, one validator; the preview is rendered by the server from saved copy |
| "From" line in the email | To and Subject only | There is no sender setting |

The case also requires screens the mockups leave out, redesigned to match:
live copy streaming, character counters checked against worst-case
placeholders, how the brief was read and what was left out of the rule, the
consent breakdown, and the live sending page.
