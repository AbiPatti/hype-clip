import { useEffect, useLayoutEffect, useRef } from 'react'
import { clockTime, penTips } from './Chart.tsx'
import { calm } from './motion.ts'
import { isPractice, journey, type Clip, type State } from './state.ts'

function outcome(c: Clip, practice: boolean): string {
  if (practice) return c.status === 'CLIP_STATUS_READY' ? 'Practice run, no clip made' : 'Practice run'
  switch (c.status) {
    case 'CLIP_STATUS_PROCESSING':
      return 'Twitch is cutting the video'
    case 'CLIP_STATUS_READY':
      return `Clip saved, ${Math.round(c.duration)} seconds`
    case 'CLIP_STATUS_MISSED':
      return 'Too late to clip'
    case 'CLIP_STATUS_SKIPPED':
      return 'Skipped'
    case 'CLIP_STATUS_REFUSED':
      return 'Twitch said no'
    case 'CLIP_STATUS_FAILED':
      return 'Twitch never finished it'
    default:
      return 'Asking Twitch for a clip'
  }
}

function day(t: string): string {
  const d = new Date(t)
  return d.toDateString() === new Date().toDateString()
    ? clockTime(d.getTime())
    : d.toLocaleDateString([], { day: 'numeric', month: 'short' }) + ', ' + clockTime(d.getTime())
}

export function Clips({ state, onOpen }: { state: State; onOpen: (id: string) => void }) {
  const replay = !!state.status?.replay
  return (
    <section className="clips">
      <h2>Caught moments</h2>
      {!state.clipsKnown && <p className="note">The clipper is offline, so older clips can't be listed.</p>}
      {state.loaded && state.clipsKnown && state.clips.length === 0 && (
        <p className="note">Nothing yet. The first time a chat crosses the clip line, the moment lands here.</p>
      )}
      <ol>
        {state.clips.map((c) => (
          <Card key={c.id} clip={c} practice={isPractice(c, replay)} fresh={!!state.arrived[c.id]} onOpen={onOpen} />
        ))}
      </ol>
    </section>
  )
}

function Card({ clip, practice, fresh, onOpen }: { clip: Clip; practice: boolean; fresh: boolean; onOpen: (id: string) => void }) {
  const ref = useRef<HTMLLIElement>(null)
  const m = clip.moment
  useLayoutEffect(() => {
    const el = ref.current!
    if (!fresh || calm()) return
    // A copy flies, because the scrolling list would cut the card itself off at its edge.
    const ghost = el.cloneNode(true) as HTMLElement
    ghost.classList.add('ghost')
    ghost.inert = true
    const land = () => {
      ghost.remove()
      el.style.opacity = ''
    }
    el.style.opacity = '0'
    // Two frames later, because a spike also switches the chart to its channel.
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => {
        const to = el.getBoundingClientRect()
        const from = penTips.get(m.channel_login)?.()
        Object.assign(ghost.style, { left: `${to.x}px`, top: `${to.y}px`, width: `${to.width}px` })
        document.body.append(ghost)
        const start = from
          ? `translate(${from.x - to.x}px, ${from.y - to.y}px) scale(${from.width / to.width}, ${from.height / to.height})`
          : 'translateY(-24px)'
        ghost.animate([{ transform: start }, { transform: 'none' }], {
          duration: 900,
          easing: 'cubic-bezier(.5,0,.15,1)',
        }).onfinish = land
      })
    })
    return () => {
      cancelAnimationFrame(frame)
      land()
    }
    // Only when the card first appears.
  }, [])

  return (
    <li ref={ref} className={fresh ? 'card fresh' : 'card'}>
      <button onClick={() => onOpen(clip.id)}>
        <span className="shot">
          {clip.thumbnail_url ? <img src={clip.thumbnail_url} alt="" loading="lazy" /> : <b>{m.score.toFixed(1)}</b>}
        </span>
        <span className="facts">
          <span className="first">
            <strong>{m.channel_login}</strong>
            <time dateTime={m.spike_at}>{day(m.spike_at)}</time>
          </span>
          <span>{m.top_word ? `“${m.top_word}” ×${m.top_count}` : `${m.chatters} people at once`}</span>
          <span className="outcome">{outcome(clip, practice)}</span>
        </span>
      </button>
    </li>
  )
}

const seconds = (ms: number) => (ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`)

export function Detail({ state, id, onClose }: { state: State; id: string | null; onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null)
  const clip = state.clips.find((c) => c.id === id)
  useEffect(() => {
    if (clip) ref.current!.showModal()
  }, [clip?.id])
  if (!clip) return null

  const m = clip.moment
  const practice = isPractice(clip, !!state.status?.replay)
  const hops = journey(clip, state.shown[clip.id], practice)
  const total = hops[hops.length - 1]?.to ?? 0
  const made = clip.created_at && !practice
  const wait = clip.ready_at && clip.created_at ? Date.parse(clip.ready_at) - Date.parse(clip.created_at) : 0
  const embed = clip.embed_url && `${clip.embed_url}&parent=${location.hostname}`
  return (
    <dialog
      ref={ref}
      className="detail"
      aria-labelledby="detail-title"
      onClose={onClose}
      onClick={(e) => e.target === ref.current && ref.current.close()}
    >
      <div className="detail-body">
        <header>
          <h2 id="detail-title">{m.channel_login}</h2>
          <p>
            {m.chatters} people sent {m.rate.toFixed(1)} messages a second. Normal here is {m.normal.toFixed(1)}.
          </p>
          <button className="close" onClick={() => ref.current!.close()}>
            Close
          </button>
        </header>
        {embed && <iframe src={embed} title={`Clip of ${m.channel_login}`} allowFullScreen />}
        {!embed && practice && (
          <p className="note">
            This spike came from a practice run. Every step below really ran, except that Twitch wasn't asked for a clip.
          </p>
        )}
        {!embed && !practice && (
          <p className="note">
            {outcome(clip, false)}
            {clip.reason && `: ${clip.reason}`}
          </p>
        )}

        <h3>
          {seconds(total)} from the first chat message to {made ? 'the clip' : 'the decision'}
        </h3>
        <ol className="trace">
          {hops.map((h, i) => (
            <li key={i}>
              <span className="who">{h.name}</span>
              <span className="did">{h.what}</span>
              <span className="lane">
                <i style={{ left: `${(h.from / total) * 100}%`, width: `max(3px, ${((h.to - h.from) / total) * 100}%)` }} />
              </span>
              <span className="took">{seconds(h.to - h.from)}</span>
            </li>
          ))}
        </ol>
        <p className="after">
          The first step compares Twitch's clock with this computer's, so it's only as exact as the two agree.
        </p>
        {made && wait > 0 && <p>Twitch then took {seconds(wait)} to make the video watchable.</p>}
        {clip.url.startsWith('https://') && (
          <a href={clip.url} target="_blank" rel="noreferrer">
            Open the clip on Twitch
          </a>
        )}
      </div>
    </dialog>
  )
}
