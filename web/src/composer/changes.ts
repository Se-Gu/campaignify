// What changed between the campaign the marketer reviewed and the one the
// server has now. Used after a version_conflict on approve: the campaign is
// reloaded and these lines tell the marketer what to look at again. Pure.

import type { CampaignResponse } from '../api/types.ts'

const fmt = new Intl.NumberFormat('en')

export function describeChanges(before: CampaignResponse, after: CampaignResponse): string[] {
  const out: string[] = []

  if (after.status !== before.status) {
    out.push(`The campaign is now ${after.status}.`)
  }

  const a = before.segment
  const b = after.segment
  if (a === null && b !== null) {
    out.push(`An audience was added: ${b.rule.segment_name}.`)
  } else if (a !== null && b === null) {
    out.push('The audience was removed.')
  } else if (a !== null && b !== null) {
    if (a.rule.segment_name !== b.rule.segment_name) {
      out.push(`The audience was renamed to "${b.rule.segment_name}".`)
    }
    if (a.rule_text !== b.rule_text) {
      out.push(`The audience rule changed: ${b.rule_text}`)
    }
    for (const ch of ['sms', 'email'] as const) {
      const was = a.counts[ch].reachable
      const now = b.counts[ch].reachable
      if (was !== now) {
        out.push(`${ch === 'sms' ? 'SMS' : 'Email'} reach went from ${fmt.format(was)} to ${fmt.format(now)}.`)
      }
    }
  }

  const x = before.content
  const y = after.content
  if (x === null && y !== null) {
    out.push('Copy was written.')
  } else if (x !== null && y === null) {
    out.push('The copy was removed.')
  } else if (x !== null && y !== null) {
    if (x.sms !== y.sms) out.push('The SMS text changed.')
    if (x.email_subject !== y.email_subject) out.push('The email subject changed.')
    if (x.email_body !== y.email_body) out.push('The email body changed.')
  }

  if (after.copy_stale && !before.copy_stale) {
    out.push('The copy was written for an earlier audience.')
  }

  if (out.length === 0) {
    out.push(`The version went from ${before.version} to ${after.version}, with no visible difference in audience or copy.`)
  }
  return out
}
