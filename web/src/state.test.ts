import assert from 'node:assert/strict'
import { test } from 'node:test'
import { empty, isPractice, journey, mergeClips, reduce, type Clip, type ClipStatus, type Reading, type State } from './state.ts'

const T0 = Date.parse('2026-12-26T12:00:00Z')

function reading(channel: string, sec: number, spike = false): Reading {
  return {
    score: { channel, at: new Date(T0 + sec * 1000).toISOString(), ready: true, score: 1, rate: 1, normal: 1, emote_share: 0, chatters: 1 },
    spike,
    words: [],
  }
}

function clip(id: string, status: ClipStatus, more: Partial<Clip> = {}): Clip {
  const at = (ms: number) => new Date(T0 + ms).toISOString()
  return {
    id,
    status,
    moment: {
      channel_login: 'xqc', spike_at: at(3000), score: 6, rate: 5, normal: 1, chatters: 20, top_word: 'LOL', top_count: 9,
      chat_sent_at: at(0), chat_received_at: at(1200), detected_at: at(3100),
    },
    reason: '', url: '', embed_url: '', thumbnail_url: '', duration: 0,
    accepted_at: at(3101), created_at: null, ready_at: null,
    ...more,
  }
}

const hear = (s: State, sec: number, ...names: string[]) =>
  reduce(s, { type: 'readings', now: T0 + sec * 1000 + 50, data: { threshold: 5, readings: names.map((n) => reading(n, sec)) } })

test('a repeated or older reading is ignored', () => {
  let s = hear(empty, 1, 'xqc')
  s = hear(s, 2, 'xqc')
  assert.equal(hear(s, 2, 'xqc'), s)
  assert.equal(hear(s, 1, 'xqc'), s)
})

test('reloading after a gap fills it and keeps readings that arrived meanwhile', () => {
  let s = hear(empty, 1, 'xqc')
  s = hear(s, 9, 'xqc') // disconnected from 2 to 8
  s = reduce(s, {
    type: 'channels',
    data: { threshold: 5, channels: [{ name: 'xqc', history: [1, 2, 3, 4, 5, 6, 7, 8].map((n) => reading('xqc', n)) }] },
  })
  assert.deepEqual(s.channels[0]!.points.map((p) => (p.t - T0) / 1000), [1, 2, 3, 4, 5, 6, 7, 8, 9])
})

test('an old list does not undo a live clip event', () => {
  const live = [clip('a', 'CLIP_STATUS_READY')]
  assert.equal(mergeClips(live, [clip('a', 'CLIP_STATUS_CREATING')])[0]!.status, 'CLIP_STATUS_READY')
  assert.equal(mergeClips([clip('a', 'CLIP_STATUS_CREATING')], live)[0]!.status, 'CLIP_STATUS_READY')
})

test('only a spike happening now takes over the screen', () => {
  const at = (now: number) =>
    reduce(empty, { type: 'readings', now, data: { threshold: 5, readings: [reading('xqc', 0, true)] } }).latestSpike
  assert.equal(at(T0 + 100)?.channel, 'xqc')
  assert.equal(at(T0 + 60_000), null)
})

test('the journey adds up, and clocks that disagree never give a negative step', () => {
  const c = clip('a', 'CLIP_STATUS_PROCESSING', { created_at: new Date(T0 + 3300).toISOString() })
  const hops = journey(c, T0 + 3350, false)
  assert.deepEqual(hops.map((h) => h.to), [1200, 3100, 3101, 3300, 3350])
  c.moment.chat_received_at = new Date(T0 - 70).toISOString()
  assert.ok(journey(c, undefined, false).every((h) => h.to >= h.from))
})

test('a dry run is never presented as a real clip', () => {
  assert.equal(isPractice(clip('a', 'CLIP_STATUS_READY', { url: '(dry run, no clip was made)' }), false), true)
  assert.equal(isPractice(clip('a', 'CLIP_STATUS_READY', { url: 'https://www.twitch.tv/x' }), true), false)
})
