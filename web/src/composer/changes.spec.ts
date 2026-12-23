import { describe, expect, it } from 'vitest'
import { readFixture } from '../__tests__/fixtures.ts'
import type { CampaignResponse } from '../api/types.ts'
import { describeChanges } from './changes.ts'

const ready = () => readFixture<CampaignResponse>('campaign-ready.json')
const stale = () => readFixture<CampaignResponse>('campaign-stale.json')

describe('describeChanges', () => {
  it('names an audience edit, the reach it moved and the copy it left behind', () => {
    const lines = describeChanges(ready(), stale())
    expect(lines.join('\n')).toContain('The audience rule changed')
    expect(lines.join('\n')).toContain('The copy was written for an earlier audience.')
  })

  it('reports a changed reach per channel with both numbers', () => {
    const before = ready()
    const after = ready()
    after.version += 1
    after.segment!.counts.sms.reachable = before.segment!.counts.sms.reachable + 9
    const lines = describeChanges(before, after)
    expect(lines).toEqual([
      `SMS reach went from ${before.segment!.counts.sms.reachable} to ${after.segment!.counts.sms.reachable}.`,
    ])
  })

  it('names which copy field changed', () => {
    const before = ready()
    const after = ready()
    after.version += 1
    after.content!.email_subject += '!'
    expect(describeChanges(before, after)).toEqual(['The email subject changed.'])
  })

  it('says the campaign is no longer editable when it was approved elsewhere', () => {
    const after = ready()
    after.status = 'sending'
    expect(describeChanges(ready(), after)).toContain('The campaign is now sending.')
  })

  it('never returns an empty explanation', () => {
    const after = ready()
    after.version += 1
    const lines = describeChanges(ready(), after)
    expect(lines).toHaveLength(1)
    expect(lines[0]).toContain(`from ${ready().version} to ${after.version}`)
  })
})
