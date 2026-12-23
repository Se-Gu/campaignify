// Reads the frozen API fixtures (contracts/fixtures/http) for the unit tests.
// Not part of the app: tsconfig.build.json leaves __tests__ out, and only
// *.spec.ts files import it.

import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
// Node's own URL: under the jsdom environment the global URL is jsdom's.
import { fileURLToPath, URL as NodeURL } from 'node:url'
import type { CampaignResponse, ErrorResponse, SegmentResponse, SegmentSchema } from '../api/types.ts'

const HTTP = fileURLToPath(new NodeURL('../../../contracts/fixtures/http/', import.meta.url))

export function readFixture<T>(name: string): T {
  return JSON.parse(readFileSync(join(HTTP, name), 'utf8')) as T
}

export const segmentSchemaFixture = () => readFixture<SegmentSchema>('segment-schema.json')

export const errorFixture = (name: string) => readFixture<ErrorResponse>(name).error

/** Every campaign fixture that carries a segment, as [file name, segment]. */
export function campaignSegmentFixtures(): [string, SegmentResponse][] {
  return readdirSync(HTTP)
    .filter((f) => f.startsWith('campaign-') && f.endsWith('.json'))
    .map((f) => [f, readFixture<Partial<CampaignResponse>>(f)] as const)
    .flatMap(([f, c]) => (c.segment ? [[f, c.segment] as [string, SegmentResponse]] : []))
}
