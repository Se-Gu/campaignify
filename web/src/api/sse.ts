// A server-sent events parser that works on arbitrary chunks.
//
// The content stream is a POST, so the browser cannot use EventSource; it
// reads the response body with fetch and feeds the bytes here. Network chunks
// can split an event, a line, a "\r\n" pair or a multi-byte UTF-8 character
// anywhere, so the parser keeps every partial piece until it is complete.
// It follows the WHATWG event-stream rules: lines end in \n, \r or \r\n;
// lines starting with ":" are comments (keepalives); a blank line dispatches
// the event; several data lines join with "\n"; an event with no data line is
// not dispatched; an unterminated event at end of stream is discarded.

export interface SseEvent {
  /** the `event:` field, or "message" when absent */
  event: string
  /** the `data:` lines joined with "\n" */
  data: string
  /** the last `id:` seen on this stream, or null */
  id: string | null
}

const LF = 10
const CR = 13

export class SseParser {
  private decoder = new TextDecoder('utf-8')
  /** the start of a line whose terminator has not arrived yet */
  private partialLine = ''
  /** the previous chunk ended in "\r"; a leading "\n" in the next one belongs to it */
  private pendingCR = false
  private started = false
  private eventName = ''
  private dataLines: string[] = []
  private hasData = false
  private lastId: string | null = null

  /** Feeds raw bytes; multi-byte characters split across chunks are kept. */
  feedBytes(chunk: Uint8Array): SseEvent[] {
    return this.feed(this.decoder.decode(chunk, { stream: true }))
  }

  /** Feeds decoded text. Use either feedBytes or feed on one parser, not both. */
  feed(chunk: string): SseEvent[] {
    const out: SseEvent[] = []
    let text = chunk
    if (!this.started && text.length > 0) {
      this.started = true
      if (text.charCodeAt(0) === 0xfeff) text = text.slice(1)
    }
    if (this.pendingCR && text.length > 0) {
      this.pendingCR = false
      if (text.charCodeAt(0) === LF) text = text.slice(1)
    }
    let lineStart = 0
    for (let i = 0; i < text.length; i++) {
      const c = text.charCodeAt(i)
      if (c !== LF && c !== CR) continue
      const line = this.partialLine + text.slice(lineStart, i)
      this.partialLine = ''
      this.processLine(line, out)
      if (c === CR) {
        if (i + 1 < text.length) {
          if (text.charCodeAt(i + 1) === LF) i++
        } else {
          this.pendingCR = true
        }
      }
      lineStart = i + 1
    }
    this.partialLine += text.slice(lineStart)
    return out
  }

  /**
   * Ends the stream: flushes the decoder and returns any events completed by
   * the flushed text. An event without its closing blank line is dropped.
   */
  end(): SseEvent[] {
    const out = this.feed(this.decoder.decode())
    this.partialLine = ''
    this.eventName = ''
    this.dataLines = []
    this.hasData = false
    return out
  }

  private processLine(line: string, out: SseEvent[]) {
    if (line === '') {
      this.dispatch(out)
      return
    }
    if (line.charCodeAt(0) === 0x3a /* ':' */) return
    const colon = line.indexOf(':')
    const field = colon === -1 ? line : line.slice(0, colon)
    let value = colon === -1 ? '' : line.slice(colon + 1)
    if (value.startsWith(' ')) value = value.slice(1)
    switch (field) {
      case 'event':
        this.eventName = value
        break
      case 'data':
        this.dataLines.push(value)
        this.hasData = true
        break
      case 'id':
        if (!value.includes('\0')) this.lastId = value
        break
      default:
        // "retry" and unknown fields are ignored.
        break
    }
  }

  private dispatch(out: SseEvent[]) {
    if (this.hasData) {
      out.push({
        event: this.eventName === '' ? 'message' : this.eventName,
        data: this.dataLines.join('\n'),
        id: this.lastId,
      })
    }
    this.eventName = ''
    this.dataLines = []
    this.hasData = false
  }
}

/**
 * Reads an event-stream body to the end, calling onEvent for each event in
 * order. Resolves when the body ends; rejects if reading fails or the signal
 * aborts (the reader is cancelled so the server sees the disconnect).
 */
export async function readSseStream(
  body: ReadableStream<Uint8Array>,
  onEvent: (ev: SseEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const reader = body.getReader()
  const parser = new SseParser()
  const onAbort = () => {
    void reader.cancel().catch(() => undefined)
  }
  const throwIfAborted = () => {
    if (signal?.aborted) throw signal.reason ?? new DOMException('Aborted', 'AbortError')
  }
  signal?.addEventListener('abort', onAbort, { once: true })
  try {
    for (;;) {
      throwIfAborted()
      const { done, value } = await reader.read()
      // A cancelled reader reports done; that is an abort, not a clean end.
      throwIfAborted()
      if (done) break
      for (const ev of parser.feedBytes(value)) onEvent(ev)
    }
    for (const ev of parser.end()) onEvent(ev)
  } catch (err) {
    void reader.cancel().catch(() => undefined)
    throw err
  } finally {
    signal?.removeEventListener('abort', onAbort)
    reader.releaseLock()
  }
}
