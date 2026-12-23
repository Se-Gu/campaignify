// Fixture mode for the Vite dev server (`npm run dev:fixtures`): serves /api
// from a manifest of canned responses, so the web can be built before the
// backend exists. Dev server only; never part of the production bundle.
//
// Manifest (default ../contracts/fixtures/routes.json, override with env
// FIXTURES_MANIFEST); file paths are relative to the manifest's directory:
//   { "routes": [
//     { "method": "GET",  "path": "/api/campaigns/:id", "status": 200, "json": "http/x.json" },
//     { "method": "POST", "path": "/api/x/:id/stream", "status": 200, "sse": "sse/x.sse", "event_delay_ms": 40 }
//   ] }
// First match wins; `:name` matches exactly one non-empty path segment; the
// query string is ignored.

import { existsSync, readFileSync } from 'node:fs'
import type { IncomingMessage, ServerResponse } from 'node:http'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Plugin } from 'vite'

export interface FixtureRoute {
  method: string
  path: string
  status?: number
  json?: string
  sse?: string
  event_delay_ms?: number
}

export interface FixtureManifest {
  routes: FixtureRoute[]
}

export const DEFAULT_MANIFEST = fileURLToPath(
  new URL('../../contracts/fixtures/routes.json', import.meta.url),
)

/** Parses and checks a manifest; throws with a precise message if it is malformed. */
export function parseManifest(text: string): FixtureManifest {
  const data: unknown = JSON.parse(text)
  if (typeof data !== 'object' || data === null || !Array.isArray((data as FixtureManifest).routes)) {
    throw new Error('fixture manifest: expected an object with a "routes" array')
  }
  const routes = (data as FixtureManifest).routes
  routes.forEach((r, i) => {
    if (typeof r.method !== 'string' || typeof r.path !== 'string') {
      throw new Error(`fixture manifest: route ${i} needs string "method" and "path"`)
    }
    if ((r.json === undefined) === (r.sse === undefined)) {
      throw new Error(`fixture manifest: route ${i} needs exactly one of "json" or "sse"`)
    }
  })
  return { routes }
}

/** Strips the query string and splits a path into its segments. */
function segments(path: string): string[] {
  const noQuery = path.split('?', 1)[0] ?? ''
  return noQuery.split('/')
}

/** Reports whether a route pattern such as /api/campaigns/:id matches a request path. */
export function matchPath(pattern: string, path: string): boolean {
  const want = segments(pattern)
  const got = segments(path)
  if (want.length !== got.length) return false
  return want.every((w, i) => {
    const g = got[i] ?? ''
    return w.startsWith(':') ? g.length > 0 : w === g
  })
}

/** Returns the first route matching the method and path (query ignored), or undefined. */
export function findRoute(
  routes: FixtureRoute[],
  method: string,
  url: string,
): FixtureRoute | undefined {
  const m = method.toUpperCase()
  return routes.find((r) => r.method.toUpperCase() === m && matchPath(r.path, url))
}

/** Splits an SSE file into events: events are separated by one or more blank lines. */
export function splitSseEvents(text: string): string[] {
  return text
    .replace(/\r\n?/g, '\n')
    .split(/\n[ \t]*\n/)
    .map((e) => e.replace(/^\n+|\n+$/g, ''))
    .filter((e) => e.length > 0)
}

export function notFoundBody(method: string, url: string): string {
  const path = url.split('?', 1)[0]
  return JSON.stringify({
    error: { code: 'not_found', message: `no fixture for ${method.toUpperCase()} ${path}` },
  })
}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))

/** Builds the connect middleware; `log` receives the single missing-manifest warning. */
export function createFixtureMiddleware(manifestPath: string, log: (msg: string) => void) {
  const baseDir = dirname(manifestPath)
  let warned = false

  // Read on every request so edits to the fixtures show up without a restart.
  function load(): FixtureManifest | undefined {
    if (!existsSync(manifestPath)) {
      if (!warned) {
        log(`fixtures: manifest not found at ${manifestPath}; every /api request returns 404`)
        warned = true
      }
      return undefined
    }
    return parseManifest(readFileSync(manifestPath, 'utf8'))
  }

  return async (req: IncomingMessage, res: ServerResponse, next: (err?: unknown) => void) => {
    const url = req.url ?? '/'
    if (url !== '/api' && !url.startsWith('/api/') && !url.startsWith('/api?')) return next()
    const method = req.method ?? 'GET'
    try {
      const route = findRoute(load()?.routes ?? [], method, url)
      if (!route) {
        res.statusCode = 404
        res.setHeader('Content-Type', 'application/json')
        res.end(notFoundBody(method, url))
        return
      }
      res.statusCode = route.status ?? 200
      if (route.json !== undefined) {
        res.setHeader('Content-Type', 'application/json')
        res.end(readFileSync(resolve(baseDir, route.json)))
        return
      }
      const events = splitSseEvents(readFileSync(resolve(baseDir, route.sse ?? ''), 'utf8'))
      res.setHeader('Content-Type', 'text/event-stream')
      res.setHeader('Cache-Control', 'no-cache')
      res.flushHeaders()
      const delay = route.event_delay_ms ?? 0
      for (const [i, event] of events.entries()) {
        if (res.destroyed) return
        if (i > 0 && delay > 0) await sleep(delay)
        res.write(`${event}\n\n`)
      }
      res.end()
    } catch (err) {
      next(err)
    }
  }
}

/** Vite plugin: active only for `vite --mode fixtures` (dev server). */
export function fixtures(): Plugin {
  return {
    name: 'campaignify-fixtures',
    apply: (_config, env) => env.command === 'serve' && env.mode === 'fixtures',
    configureServer(server) {
      const manifest = process.env.FIXTURES_MANIFEST
        ? resolve(process.env.FIXTURES_MANIFEST)
        : DEFAULT_MANIFEST
      server.config.logger.info(`fixtures: serving /api from ${manifest}`)
      server.middlewares.use(
        createFixtureMiddleware(manifest, (msg) => server.config.logger.warn(msg)),
      )
    },
  }
}
