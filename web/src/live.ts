import { useEffect, useReducer } from 'react'
import { empty, reduce, type Channels, type Clip, type Event, type Readings, type State, type Status } from './state.ts'

async function ask<T>(method: string, body: object = {}): Promise<T> {
  const res = await fetch(`/twirp/hypeclip.dashboard.v1.DashboardService/${method}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!res.ok) {
    const problem = (await res.json().catch(() => null)) as { msg?: string } | null
    throw new Error(problem?.msg ?? `${method} failed (${res.status})`)
  }
  return res.json() as Promise<T>
}

/** Replaces the channels being listened to. An empty list stops. Rejects with a message fit to show. */
export async function setChannels(channels: string[]): Promise<void> {
  await ask('SetChannels', { channels })
}

// Events only cover what happens while we listen, so the current state is read whenever listening
// starts. Listening comes first: anything that happens during the read arrives as an event.
function refresh(send: (e: Event) => void) {
  ask<Channels>('GetChannels').then((data) => send({ type: 'channels', data }), () => {})
  ask<Status>('GetStatus').then((data) => send({ type: 'status', data }), () => {})
  ask<{ clips: Clip[] }>('ListClips', { limit: 50 }).then(
    (data) => send({ type: 'clips', data: data.clips }),
    () => send({ type: 'clips', data: null }),
  )
}

function listen(send: (e: Event) => void): () => void {
  let source: EventSource
  let retry: ReturnType<typeof setTimeout>
  const open = () => {
    source = new EventSource('/events')
    const on = <T>(name: string, fn: (data: T) => void) =>
      source.addEventListener(name, (e) => fn(JSON.parse((e as MessageEvent<string>).data) as T))
    source.onopen = () => {
      send({ type: 'connection', up: true })
      refresh(send)
    }
    source.onerror = () => {
      send({ type: 'connection', up: false })
      // The browser reconnects by itself, except after an error page.
      if (source.readyState === EventSource.CLOSED) retry = setTimeout(open, 2000)
    }
    on<Readings>('readings', (data) => send({ type: 'readings', data, now: Date.now() }))
    on<Clip>('clip', (data) => send({ type: 'clip', data, now: Date.now() }))
    on<Status>('status', (data) => send({ type: 'status', data }))
    on('resync', () => refresh(send))
  }
  open()
  return () => {
    clearTimeout(retry)
    source.close()
  }
}

export function useLive(): State {
  const [state, send] = useReducer(reduce, empty)
  useEffect(() => listen(send), [])
  return state
}
