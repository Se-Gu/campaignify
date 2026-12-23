// data-testid values shared by the components and the end-to-end test
// (web/e2e). The e2e test selects only through these names, so visual
// changes never break it.
//
// Contract file (Wave 0): frozen after Gate 0.

export const TESTIDS = {
  // Composer: brief
  briefInput: 'brief-input',
  briefSubmit: 'brief-submit',

  // Composer: segment card
  segmentCard: 'segment-card',
  segmentName: 'segment-name',
  segmentRuleText: 'segment-rule-text',
  segmentCountMatched: 'segment-count-matched',
  segmentCountSms: 'segment-count-sms',
  segmentCountEmail: 'segment-count-email',
  segmentAssumptions: 'segment-assumptions',
  segmentUnsupported: 'segment-unsupported',
  segmentEdit: 'segment-edit', // opens the group builder (D25)
  segmentRegenerate: 'segment-regenerate',
  segmentError: 'segment-error',

  // Composer: group builder
  builder: 'segment-builder',
  builderAddGroup: 'builder-add-group',
  builderGroup: 'builder-group', // one per group
  builderAddCondition: 'builder-add-condition', // inside a group
  builderCondition: 'builder-condition', // one per condition
  builderRemoveCondition: 'builder-remove-condition',
  builderSave: 'builder-save',
  builderError: 'builder-error',

  // Composer: copy cards
  copyGenerate: 'copy-generate',
  copySms: 'copy-sms', // textarea
  copySmsCounter: 'copy-sms-counter',
  copySmsEncoding: 'copy-sms-encoding',
  copySubject: 'copy-subject',
  copySubjectCounter: 'copy-subject-counter',
  copyBody: 'copy-body',
  copyStreaming: 'copy-streaming', // visible while the copy streams
  copyStaleBanner: 'copy-stale-banner',
  copyRegenerate: 'copy-regenerate',
  copySave: 'copy-save',
  copyError: 'copy-error',

  // Composer: preview and approval
  previewPanel: 'preview-panel',
  previewSample: 'preview-sample', // one per recipient
  approveButton: 'approve-button',
  approveError: 'approve-error',

  // Dashboard
  dashboard: 'dashboard',
  dashboardStatus: 'dashboard-status',
  dashboardChannel: 'dashboard-channel', // one per channel, with data-channel="sms|email"
  dashboardSent: 'dashboard-sent',
  dashboardRetrying: 'dashboard-retrying',
  dashboardFailed: 'dashboard-failed',
  dashboardDropped: 'dashboard-dropped',
  dashboardThroughput: 'dashboard-throughput',
  dashboardErrors: 'dashboard-errors',

  // Campaign list
  campaignList: 'campaign-list',
  campaignRow: 'campaign-row',
  newCampaign: 'new-campaign',
} as const

export type TestId = (typeof TESTIDS)[keyof typeof TESTIDS]
