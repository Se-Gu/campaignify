// @vitest-environment node

import { describe, expect, it, vi } from 'vitest'
import { segmentSchemaFixture } from '../__tests__/fixtures.ts'
import { ApiError } from '../api/client.ts'
import type { SegmentSchema } from '../api/types.ts'
import { createSchemaLoader } from './segmentSchema.ts'

const schema = segmentSchemaFixture()

describe('createSchemaLoader', () => {
  it('fetches once for concurrent and later loads', async () => {
    const fetchSchema = vi.fn(() => Promise.resolve(schema))
    const loader = createSchemaLoader(fetchSchema)

    const a = loader.load()
    expect(loader.state.loading).toBe(true)
    const b = loader.load()
    await Promise.all([a, b])
    await loader.load()

    expect(fetchSchema).toHaveBeenCalledTimes(1)
    expect(loader.state).toEqual({ schema, loading: false, error: null })
  })

  it('keeps the server error, does not reject, and tries again on the next load', async () => {
    const body = { code: 'internal' as const, message: 'database is down' }
    const fetchSchema = vi
      .fn<() => Promise<SegmentSchema>>()
      .mockRejectedValueOnce(new ApiError(500, body))
      .mockResolvedValueOnce(schema)
    const loader = createSchemaLoader(fetchSchema)

    await expect(loader.load()).resolves.toBeUndefined()
    expect(loader.state).toEqual({ schema: null, loading: false, error: body })

    await loader.load()
    expect(fetchSchema).toHaveBeenCalledTimes(2)
    expect(loader.state).toEqual({ schema, loading: false, error: null })
  })

  it('turns an unexpected failure into a generic error', async () => {
    const loader = createSchemaLoader(() => Promise.reject(new TypeError('boom')))
    await loader.load()
    expect(loader.state.error?.code).toBe('internal')
    expect(loader.state.schema).toBeNull()
  })
})
