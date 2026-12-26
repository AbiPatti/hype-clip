import { useEffect, useState } from 'react'
import { Chart } from './Chart.tsx'
import { Clips, Detail } from './Clips.tsx'
import { setChannels, useLive } from './live.ts'
import { turnOnMotion, useCalm } from './motion.ts'
import { last, type Channel, type State } from './state.ts'
import { Setup } from './Setup.tsx'
import { Wiring } from './Wiring.tsx'
import { Words } from './Words.tsx'

const STALE = 6000

function mood(c: Channel, state: State, now: number): { word: string; text: string; hot: boolean } {
  const p = last(c.points)
  if (!p || now - state.lag - p.t > STALE) return { word: 'No signal', text: 'Nothing has been heard from this chat for a while.', hot: false }
  if (!p.ready) return { word: 'Listening', text: 'Learning what normal sounds like here. This takes a minute.', hot: false }
  const text = `${p.rate.toFixed(1)} messages a second. Normal here is ${p.normal.toFixed(1)}.`
  if (p.score >= state.threshold) return { word: 'Erupting', text, hot: true }
  if (p.score >= state.threshold * 0.45) return { word: 'Getting louder', text, hot: false }
  return { word: 'Calm', text, hot: false }
}

const busiest = (list: Channel[]) =>
  list.reduce<Channel | undefined>((a, b) => (!a || (last(b.points)?.normal ?? 0) > (last(a.points)?.normal ?? 0) ? b : a), undefined)?.name

export function App() {
  const state = useLive()
  const [pinned, setPinned] = useState<string | null>(null)
  const [followed, setFollowed] = useState<string | null>(null)
  const [open, setOpen] = useState<string | null>(null)
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [])

  const [choosing, setChoosing] = useState(false)
  const still = useCalm()
  const spike = state.latestSpike
  useEffect(() => {
    if (spike) setFollowed(spike.channel)
  }, [spike])
  const start = busiest(state.channels)
  useEffect(() => {
    if (!followed && start) setFollowed(start)
  }, [followed, start])

  const focus = [pinned, followed, start].map((n) => state.channels.find((c) => c.name === n)).find((c) => c)
  const replay = state.status?.replay
  const p = focus && last(focus.points)
  const listening = state.connected && !replay && !!state.status?.watching.length
  const feel = focus && mood(focus, state, now)

  return (
    <div className="page">
      <header className="top">
        <h1>HypeClip</h1>
        <p>Listens to Twitch chats. When a crowd erupts, it saves the clip.</p>
        <div className="controls">
          {still && <button onClick={turnOnMotion}>Turn on motion</button>}
          {pinned && <button onClick={() => setPinned(null)}>Follow the action</button>}
          {listening && <button onClick={() => setChoosing(true)}>Change channels</button>}
          {listening && <Stop />}
          <Mode state={state} replay={replay} />
        </div>
      </header>

      <main>
        <div className="desk">
          {focus && feel ? (
            <section className={feel.hot ? 'recorder hot' : 'recorder'} aria-label={`${focus.name}'s chat`}>
              <div className="heading">
                <h2>{focus.name}</h2>
                <div className="mood">
                  <strong>{feel.word}</strong>
                  <span>{feel.text}</span>
                </div>
                <div className="score">
                  <b>{p?.ready ? p.score.toFixed(1) : '–'}</b>
                  <span>hype score</span>
                </div>
              </div>
              <Chart key={focus.name} channel={focus} threshold={state.threshold} lag={state.lag} seconds={150} />
              <Words key={`${focus.name} words`} words={focus.words} beat={state.beats} />
            </section>
          ) : (
            <Idle state={state} />
          )}

          {state.channels.length > 1 && (
            <nav className="others" aria-label="Channels">
              {state.channels.map((c) => {
                const m = mood(c, state, now)
                return (
                  <button key={c.name} className={m.hot ? 'hot' : ''} aria-pressed={c === focus} onClick={() => setPinned(c.name)}>
                    <span className="others-name">{c.name}</span>
                    <span className="others-mood">{m.word}</span>
                    <Chart channel={c} threshold={state.threshold} lag={state.lag} seconds={90} small />
                  </button>
                )
              })}
            </nav>
          )}
        </div>
        <Clips state={state} onOpen={setOpen} />
      </main>

      <Wiring state={state} />
      {choosing && listening && <Setup state={state} onClose={() => setChoosing(false)} />}
      <Detail state={state} id={open} onClose={() => setOpen(null)} />
      <p className="sr-only" aria-live="polite">
        {spike ? `${spike.channel}'s chat is erupting` : ''}
      </p>
    </div>
  )
}

function Idle({ state }: { state: State }) {
  const s = state.status
  if (state.connected && s?.ingest && !s.replay && s.watching.length === 0) return <Setup state={state} />
  let title = 'Connecting'
  let text = 'Waiting for the server. This page connects by itself.'
  if (state.connected && s?.watching.length) {
    title = 'Tuning in'
    text = s.replay ? 'Loading the recording.' : `Joining ${s.watching.join(', ')}. The first second of chat appears here.`
  } else if (state.connected && s) {
    title = 'Not listening'
    text = "The ingest service isn't running. Start the whole system with: go run ./cmd/up"
  }
  return (
    <section className="recorder idle">
      <h2>{title}</h2>
      <p>{text}</p>
    </section>
  )
}

function Stop() {
  const [failed, setFailed] = useState(false)
  return <button onClick={() => setChannels([]).catch(() => setFailed(true))}>{failed ? "Couldn't stop, try again" : 'Stop listening'}</button>
}

function Mode({ state, replay }: { state: State; replay: string | undefined }) {
  if (!state.connected) return <p className="mode off">Reconnecting</p>
  if (!replay && !state.status?.watching.length) return <p className="mode off">Not listening</p>
  if (!replay) return <p className="mode">{state.status?.practice ? 'Live, practice mode' : 'Live, saving clips'}</p>
  const day = new Date(`${replay}T12:00`).toLocaleDateString([], { day: 'numeric', month: 'long', year: 'numeric' })
  return <p className="mode">Replay of real chat from {day}</p>
}
