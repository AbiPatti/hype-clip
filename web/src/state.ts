// What the page knows, and how each event changes it. No browser or React code, so it can be tested alone.

export interface Word {
  text: string
  count: number
  emote_id: string
}

interface Score {
  channel: string
  at: string
  ready: boolean
  score: number
  rate: number
  normal: number
  emote_share: number
  chatters: number
}

export interface Reading {
  score: Score
  spike: boolean
  words: Word[]
}

export interface Readings {
  readings: Reading[]
  threshold: number
}

export interface Channels {
  channels: { name: string; history: Reading[] }[]
  threshold: number
}

export type ClipStatus =
  | 'CLIP_STATUS_UNSPECIFIED'
  | 'CLIP_STATUS_CREATING'
  | 'CLIP_STATUS_PROCESSING'
  | 'CLIP_STATUS_READY'
  | 'CLIP_STATUS_MISSED'
  | 'CLIP_STATUS_SKIPPED'
  | 'CLIP_STATUS_REFUSED'
  | 'CLIP_STATUS_FAILED'

export interface Clip {
  id: string
  moment: {
    channel_login: string
    spike_at: string
    score: number
    rate: number
    normal: number
    chatters: number
    top_word: string
    top_count: number
    chat_sent_at: string | null
    chat_received_at: string | null
    detected_at: string | null
  }
  status: ClipStatus
  reason: string
  url: string
  embed_url: string
  thumbnail_url: string
  duration: number
  accepted_at: string | null
  created_at: string | null
  ready_at: string | null
}

export interface Status {
  ingest: boolean
  hype: boolean
  redis: boolean
  clipper: boolean
  replay: string
  watching: string[]
  problem: string
  practice: boolean // the clipper only pretends to make clips
}

export interface Point {
  t: number // milliseconds
  ready: boolean
  score: number
  rate: number
  normal: number
  chatters: number
  spike: boolean
}

export interface Channel {
  name: string
  points: Point[] // oldest first
  words: Word[]
}

export interface State {
  loaded: boolean
  connected: boolean
  threshold: number
  channels: Channel[] // sorted by name
  clips: Clip[] // newest first
  clipsKnown: boolean // false if the list couldn't be read
  status: Status | null
  lag: number // how far the newest reading is behind this computer's clock, in ms
  beats: number // readings received
  // When a clip that was made while the page was open first showed up, and first counted as created.
  arrived: Record<string, number>
  shown: Record<string, number>
  latestSpike: { channel: string; at: number } | null
}

export type Event =
  | { type: 'connection'; up: boolean }
  | { type: 'channels'; data: Channels }
  | { type: 'clips'; data: Clip[] | null }
  | { type: 'status'; data: Status }
  | { type: 'readings'; data: Readings; now: number }
  | { type: 'clip'; data: Clip; now: number }

export const empty: State = {
  loaded: false,
  connected: false,
  threshold: 3.5,
  channels: [],
  clips: [],
  clipsKnown: true,
  status: null,
  lag: 0,
  beats: 0,
  arrived: {},
  shown: {},
  latestSpike: null,
}

const KEEP_POINTS = 300
const KEEP_CLIPS = 100

function toPoint(r: Reading): Point {
  const { at, ready, score, rate, normal, chatters } = r.score
  return { t: Date.parse(at), ready, score, rate, normal, chatters, spike: r.spike }
}

export function last<T>(list: T[]): T | undefined {
  return list[list.length - 1]
}

// A clip only moves forward. A list read just before a live event must not undo that event.
function progress(c: Clip): number {
  switch (c.status) {
    case 'CLIP_STATUS_UNSPECIFIED':
    case 'CLIP_STATUS_CREATING':
      return 0
    case 'CLIP_STATUS_PROCESSING':
      return 1
    default:
      return 2
  }
}

export function mergeClips(have: Clip[], incoming: Clip[]): Clip[] {
  const byId = new Map(have.map((c) => [c.id, c]))
  for (const c of incoming) {
    const old = byId.get(c.id)
    if (!old || progress(c) >= progress(old)) byId.set(c.id, c)
  }
  return [...byId.values()]
    .sort((a, b) => Date.parse(b.moment.spike_at) - Date.parse(a.moment.spike_at))
    .slice(0, KEEP_CLIPS)
}

export function reduce(s: State, e: Event): State {
  switch (e.type) {
    case 'connection':
      return { ...s, connected: e.up }

    case 'channels': {
      const channels = e.data.channels.map((c): Channel => {
        const points = c.history.map(toPoint)
        const end = last(points)?.t ?? 0
        const have = s.channels.find((x) => x.name === c.name)
        const newer = have?.points.filter((p) => p.t > end) ?? []
        return {
          name: c.name,
          points: [...points, ...newer].slice(-KEEP_POINTS),
          words: newer.length > 0 && have ? have.words : (last(c.history)?.words ?? []),
        }
      })
      return { ...s, loaded: true, channels, threshold: e.data.threshold || s.threshold }
    }

    case 'clips':
      return e.data ? { ...s, clips: mergeClips(s.clips, e.data), clipsKnown: true } : { ...s, clipsKnown: false }

    case 'status':
      return { ...s, status: e.data }

    case 'readings': {
      const channels = [...s.channels]
      let { latestSpike } = s
      let newest = 0
      for (const r of e.data.readings) {
        const p = toPoint(r)
        const i = channels.findIndex((c) => c.name === r.score.channel)
        const old = channels[i]
        if (old && p.t <= (last(old.points)?.t ?? 0)) continue
        newest = Math.max(newest, p.t)
        const next = { name: r.score.channel, points: [...(old?.points ?? []), p].slice(-KEEP_POINTS), words: r.words }
        if (old) channels[i] = next
        else channels.push(next)
        // A spike from chat that arrived late isn't happening now, so it shouldn't grab the screen.
        if (r.spike && e.now - p.t < 10_000) latestSpike = { channel: next.name, at: e.now }
      }
      if (newest === 0) return s
      channels.sort((a, b) => a.name.localeCompare(b.name))
      // Follow drops at once and rises slowly, so one late delivery doesn't jerk the chart.
      const lag = e.now - newest
      const steady = s.beats === 0 || lag < s.lag || lag - s.lag > 5000 ? lag : s.lag + (lag - s.lag) * 0.05
      return { ...s, channels, latestSpike, threshold: e.data.threshold, lag: steady, beats: s.beats + 1 }
    }

    case 'clip': {
      const clips = mergeClips(s.clips, [e.data])
      const { id, created_at } = e.data
      const known = s.clips.some((c) => c.id === id)
      return {
        ...s,
        clips,
        arrived: known ? s.arrived : { ...s.arrived, [id]: e.now },
        shown: created_at && !s.shown[id] ? { ...s.shown, [id]: e.now } : s.shown,
      }
    }
  }
}

/** True for a clip from replay or a dry run: every step ran except asking Twitch. */
export function isPractice(c: Clip, replay: boolean): boolean {
  const twitch = c.url.startsWith('https://')
  if (c.status === 'CLIP_STATUS_READY') return !twitch
  return replay && progress(c) < 2
}

export interface Hop {
  name: string
  what: string
  from: number // milliseconds since the chat message was sent
  to: number
}

/** The steps from chat message to clip that have been timed so far. */
export function journey(c: Clip, shownAt: number | undefined, practice: boolean): Hop[] {
  const m = c.moment
  const steps: [string, string, string | number | null | undefined][] = [
    ['Twitch', 'delivers the chat message', m.chat_received_at],
    ['hype', 'sees chat stay loud for 2 seconds', m.detected_at],
    ['clipper', 'takes the job and writes it down', c.accepted_at],
  ]
  if (!practice) {
    steps.push(['Twitch', 'agrees to make the clip', c.created_at])
    steps.push(['api', 'puts it on this page', shownAt])
  }
  const begin = m.chat_sent_at ?? m.chat_received_at ?? m.spike_at
  const zero = Date.parse(begin)
  const hops: Hop[] = []
  let from = 0
  for (const [name, what, at] of steps) {
    if (!at) continue
    // Twitch's clock and ours differ slightly, which could otherwise make a step end before it began.
    const to = Math.max(from, (typeof at === 'number' ? at : Date.parse(at)) - zero)
    hops.push({ name, what, from, to })
    from = to
  }
  return hops
}
