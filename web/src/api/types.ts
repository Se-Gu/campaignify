// Wire types of the HTTP API. They mirror backend/internal/httpapi/dto.go
// and events.go field for field; docs/api.md documents them and
// contracts/fixtures holds an example of each.
//
// Contract file (Wave 0): frozen after Gate 0. Change it only together with
// dto.go, the fixtures and docs/api.md.

export type CampaignStatus = 'draft' | 'ready' | 'sending' | 'completed'
export type Channel = 'sms' | 'email'
export type ContentField = 'sms' | 'email_subject' | 'email_body'

// ---- Errors ---------------------------------------------------------------

export type ErrorCode =
  | 'invalid_request' // 400
  | 'not_found' // 404
  | 'validation_failed' // 422, fields
  | 'no_valid_segment' // 409
  | 'not_editable' // 409
  | 'not_ready' // 409
  | 'version_conflict' // 409
  | 'generation_failed' // 422, fields, attempts, last_output
  | 'model_refused' // 422
  | 'model_max_tokens' // 502
  | 'model_timeout' // 504
  | 'model_unavailable' // 502
  | 'internal' // 500

export interface FieldError {
  /** e.g. "groups[0].conditions[1].values[2]" or "sms"; "" for the whole document */
  path: string
  code: string
  message: string
}

export interface ErrorBody {
  code: ErrorCode
  message: string
  fields?: FieldError[]
  attempts?: number
  /** the last invalid model output, when it was valid JSON (a Rule or a Content) */
  last_output?: unknown
}

export interface ErrorResponse {
  error: ErrorBody
}

// ---- Segment rule (backend/internal/segment/rule.go) ----------------------

export type Logic = 'and' | 'or'
export type TextOperator = 'is' | 'is_not'
export type CompareOperator = 'eq' | 'neq' | 'gt' | 'gte' | 'lt' | 'lte'

export interface AttributeTextCondition {
  type: 'attribute_text'
  attribute: string
  operator: TextOperator
  values: string[]
}

export interface AttributeNumberCondition {
  type: 'attribute_number'
  attribute: string
  operator: CompareOperator
  value: number
}

export interface EventCondition {
  type: 'event'
  event: string
  count_operator: CompareOperator
  count: number
  in_the_last_days: number
}

export type Condition = AttributeTextCondition | AttributeNumberCondition | EventCondition

export interface Group {
  operator: Logic
  conditions: Condition[]
}

export interface Rule {
  segment_name: string
  groups_operator: Logic
  groups: Group[]
  assumptions: string[]
  unsupported: string[]
}

export interface ChannelCounts {
  reachable: number
  no_consent: number
  invalid_address: number
  duplicate_address: number
}

/** For each channel: matched = reachable + no_consent + invalid_address + duplicate_address. */
export interface Counts {
  matched: number
  sms: ChannelCounts
  email: ChannelCounts
}

// ---- Builder schema: GET /api/segment-schema ------------------------------

export interface Option {
  value: string
  label: string
}

export interface AttributeDef {
  name: string
  label: string
  type: 'attribute_text' | 'attribute_number'
  values?: Option[]
  min?: number
  max?: number
}

export interface EventDef {
  name: string
  label: string
}

export interface SchemaLimits {
  max_groups: number
  max_conditions_per_group: number
  max_values: number
  min_days: number
  max_days: number
  min_count: number
  max_count: number
  max_segment_name_length: number
}

export interface SegmentSchema {
  limits: SchemaLimits
  logic: Option[]
  condition_types: Option[]
  attributes: AttributeDef[]
  events: EventDef[]
  text_operators: Option[]
  compare_operators: Option[]
}

// ---- Content (backend/internal/content/types.go) --------------------------

export interface Content {
  sms: string
  email_subject: string
  email_body: string
}

export type Encoding = 'gsm7' | 'ucs2'

export interface FieldMeasure {
  field: ContentField
  length: number
  worst_case: number
  limit: number
}

export interface SMSInfo {
  encoding: Encoding
  units: number
  parts: number
  non_gsm: string[]
}

export interface Measurement {
  sms: FieldMeasure
  email_subject: FieldMeasure
  email_body: FieldMeasure
  sms_info: SMSInfo
}

// ---- Campaigns ------------------------------------------------------------

export interface SegmentResponse {
  rule: Rule
  rule_text: string
  counts: Counts
  /** Longest value of each placeholder among the reachable audience, in code points. */
  placeholder_lengths: Record<string, number>
}

export interface CampaignResponse {
  id: string
  brief: string
  status: CampaignStatus
  version: number
  segment: SegmentResponse | null
  content: Content | null
  copy_stale: boolean
  approved_version: number | null
  approved_at: string | null
  completed_at: string | null
  created_at: string
  updated_at: string
}

export interface CampaignSummary {
  id: string
  brief: string
  segment_name: string
  status: CampaignStatus
  created_at: string
  approved_at: string | null
  completed_at: string | null
}

export interface CampaignListResponse {
  campaigns: CampaignSummary[]
}

export interface CreateCampaignRequest {
  brief: string
}

export interface ApproveRequest {
  version: number
}

export interface ApproveResponse {
  campaign_id: string
  version: number
  approved_at: string
  messages: { sms: number; email: number }
}

export interface PreviewSMS {
  text: string
  length: number
  encoding: Encoding
  parts: number
}

export interface PreviewEmail {
  subject: string
  subject_length: number
  body: string
  html: string
}

export interface PreviewSample {
  user_id: number
  name: string
  city: string
  sms: PreviewSMS | null
  email: PreviewEmail | null
}

export interface PreviewResponse {
  samples: PreviewSample[]
  measurement: Measurement
}

export interface ConsentRequest {
  gdpr_optin?: boolean
  sms_optin?: boolean
  email_optin?: boolean
}

export interface ConsentResponse {
  user_id: number
  gdpr_optin: boolean
  sms_optin: boolean
  email_optin: boolean
  updated_at: string
}

// ---- SSE events -----------------------------------------------------------

export const SSE_EVENTS = {
  contentDelta: 'content.delta',
  contentReset: 'content.reset',
  contentDone: 'content.done',
  contentError: 'content.error',
  progress: 'progress',
  progressEnd: 'progress.end',
} as const

export interface ContentDeltaEvent {
  attempt: number
  field: ContentField
  text: string
}

export interface ContentResetEvent {
  attempt: number
  errors: FieldError[]
}

export interface ContentDoneEvent {
  campaign: CampaignResponse
}

/** content.error carries an ErrorBody. */
export type ContentErrorEvent = ErrorBody

export interface ChannelProgress {
  channel: Channel
  total: number
  queued: number
  sending: number
  retrying: number
  sent: number
  failed: number
  dropped: number
  sent_last_5s: number
}

export interface RecentErrorEntry {
  message_id: string
  channel: Channel
  status: 'retrying' | 'failed' | 'dropped'
  error: string
  http_status: number | null
  at: string
}

export interface ProgressResponse {
  campaign_id: string
  status: CampaignStatus
  channels: ChannelProgress[]
  recent_errors: RecentErrorEntry[]
  at: string
}
