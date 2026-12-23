// The group builder's component interface (implementation plan §7).
//
// Contract file (Wave 4): frozen from the start of Wave 4. W4-web-builder
// implements SegmentBuilder.vue against it; W4-web-flow embeds the builder
// only through it. Change it only with the user's approval.
//
// Who does what:
// - The builder edits a local draft of `rule`, mirrors the backend's
//   validation for instant feedback, and emits `save` with the whole rule
//   only when its own checks pass. It owns the save button
//   (TESTIDS.builderSave) and shows `errors` (TESTIDS.builderError).
// - The flow owns the request: it sends `PUT /api/campaigns/{id}/segment`
//   on `save`, sets `saving` while it is in flight, and passes the 422 field
//   errors back as `errors`. The backend stays the source of truth.
// - When `rule` changes (a saved or regenerated segment), the builder
//   discards its draft and starts again from the new rule.
// - `segment_name` is editable. `assumptions` and `unsupported` are the
//   model's notes: the builder carries them through unchanged.

import type { FieldError, Rule, SegmentSchema } from '../../api/types.ts'

export interface SegmentBuilderProps {
  /** What the builder may offer: GET /api/segment-schema. */
  schema: SegmentSchema
  /** The current segment rule, the starting point of the draft. */
  rule: Rule
  /** Field errors from the last save (422), with paths such as
   * "groups[0].conditions[1].values[2]"; empty or absent when none. */
  errors?: FieldError[]
  /** A save is in flight: the save button is disabled. */
  saving?: boolean
  /** The campaign can no longer be edited: everything is read-only. */
  disabled?: boolean
}

export interface SegmentBuilderEmits {
  /** The marketer saved a draft that passed the builder's own checks. */
  save: [rule: Rule]
  /** The marketer closed the builder without saving. */
  cancel: []
  /** The draft differs from `rule` (true) or matches it again (false). */
  dirty: [dirty: boolean]
}
