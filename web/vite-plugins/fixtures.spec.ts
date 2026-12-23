// @vitest-environment node
import { createServer, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'
import { fileURLToPath } from 'node:url'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import {
  createFixtureMiddleware,
  findRoute,
  matchPath,
  notFoundBody,
  parseManifest,
  splitSseEvents,
} from './fixtures.ts'
import sample from './__fixtures__/routes.json'

const manifestPath = fileURLToPath(new URL('./__fixtures__/routes.json', import.meta.url))
const routes = parseManifest(JSON.stringify(sample)).routes

describe('matchPath', () => {
  it.each([
    ['/api/campaigns/:id', '/api/campaigns/c-1', true],
    ['/api/campaigns/:id', '/api/campaigns/c-1?x=1', true],
    ['/api/campaigns/:id', '/api/campaigns/', false],
    ['/api/campaigns/:id', '/api/campaigns/c-1/extra', false],
    ['/api/campaigns/:id', '/api/campaigns', false],
    ['/api/campaigns/:id/content/generate', '/api/campaigns/a/content/generate', true],
    ['/api/campaigns', '/api/campaigns/', false],
  ])('%s vs %s -> %s', (pattern, path, want) => {
    expect(matchPath(pattern, path)).toBe(want)
  })
})

describe('findRoute', () => {
  it('returns the first match, so a literal listed first beats a parameter', () => {
    expect(findRoute(routes, 'GET', '/api/campaigns/new')?.json).toBe('http/campaign-new.json')
    expect(findRoute(routes, 'GET', '/api/campaigns/c-9')?.json).toBe('http/campaign.json')
  })
  it('matches the method case-insensitively and requires it to match', () => {
    expect(findRoute(routes, 'post', '/api/campaigns')?.status).toBe(201)
    expect(findRoute(routes, 'DELETE', '/api/campaigns/c-1')).toBeUndefined()
  })
})

describe('parseManifest', () => {
  it('rejects a manifest without routes', () => {
    expect(() => parseManifest('{}')).toThrow(/routes/)
  })
  it('rejects a route with both json and sse', () => {
    const bad = { routes: [{ method: 'GET', path: '/api/x', json: 'a', sse: 'b' }] }
    expect(() => parseManifest(JSON.stringify(bad))).toThrow(/exactly one/)
  })
})

describe('splitSseEvents', () => {
  it('splits on blank lines, normalises CRLF and drops empty events', () => {
    expect(splitSseEvents('event: a\ndata: 1\n\nevent: b\r\ndata: 2\r\n\r\n\n\n')).toEqual([
      'event: a\ndata: 1',
      'event: b\ndata: 2',
    ])
  })
  it('keeps a multi-line data event together', () => {
    expect(splitSseEvents('data: 1\ndata: 2\n')).toEqual(['data: 1\ndata: 2'])
  })
})

describe('middleware over HTTP', () => {
  let server: Server
  let base: string
  const warnings: string[] = []

  async function serve(manifest: string): Promise<void> {
    const mw = createFixtureMiddleware(manifest, (m) => warnings.push(m))
    server = createServer((req, res) => {
      void mw(req, res, () => {
        res.statusCode = 418
        res.end('next')
      })
    })
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r))
    base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  }

  describe('with a manifest', () => {
    beforeAll(() => serve(manifestPath))
    afterAll(() => new Promise<void>((r) => server.close(() => r())))

    it('serves a json fixture with its status', async () => {
      const res = await fetch(`${base}/api/campaigns`, { method: 'POST' })
      expect(res.status).toBe(201)
      expect(res.headers.get('content-type')).toBe('application/json')
      expect(await res.json()).toEqual({ id: 'c-1', status: 'draft' })
    })

    it('streams an sse fixture event by event', async () => {
      const res = await fetch(`${base}/api/campaigns/c-1/content/generate?x=1`, { method: 'POST' })
      expect(res.headers.get('content-type')).toBe('text/event-stream')
      expect(res.headers.get('cache-control')).toBe('no-cache')
      expect(await res.text()).toBe(
        'event: delta\ndata: {"text":"Hi"}\n\n' +
          'event: delta\ndata: {"text":" there"}\n\n' +
          'event: done\ndata: {}\n\n',
      )
    })

    it('answers 404 with the error shape when nothing matches', async () => {
      const res = await fetch(`${base}/api/nope?q=1`)
      expect(res.status).toBe(404)
      expect(await res.json()).toEqual(JSON.parse(notFoundBody('GET', '/api/nope')))
      expect(JSON.parse(notFoundBody('get', '/api/nope?q=1')).error.message).toBe(
        'no fixture for GET /api/nope',
      )
    })

    it('passes non-api requests on', async () => {
      expect((await fetch(`${base}/apiary`)).status).toBe(418)
    })
  })

  describe('without a manifest', () => {
    beforeAll(() => serve('/nonexistent/routes.json'))
    afterAll(() => new Promise<void>((r) => server.close(() => r())))

    it('returns 404 for every /api request and warns once', async () => {
      expect((await fetch(`${base}/api/campaigns`)).status).toBe(404)
      expect((await fetch(`${base}/api/campaigns/c-1`)).status).toBe(404)
      expect(warnings.filter((w) => w.includes('manifest not found'))).toHaveLength(1)
    })
  })
})
