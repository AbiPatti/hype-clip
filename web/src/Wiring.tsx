import { last, type State } from './state.ts'

interface Part {
  x: number
  y: number
  w: number
  name: string
  job: string
  up: boolean
  outside?: boolean // not our program
}

const H = 50

// Each wire: its path, the label on it, and where the label goes.
const wires = {
  chat: { d: 'M190 33H290', label: 'WebSocket', x: 240, y: 25 },
  batch: { d: 'M480 33H580', label: 'Twirp', x: 530, y: 25 },
  spike: { d: 'M790 33H890', label: 'Twirp', x: 840, y: 25 },
  clip: { d: 'M1080 33H1180', label: 'HTTPS', x: 1130, y: 25 },
  counts: { d: 'M650 58V112', label: 'counts', x: 622, y: 89 },
  news: { d: 'M790 137H890', label: 'pub/sub', x: 840, y: 129 },
  clipNews: { d: 'M985 58V84H740V112', label: '', x: 0, y: 0 },
  push: { d: 'M1080 137H1180', label: 'SSE', x: 1130, y: 129 },
}

/** The real system, drawn live: a dot travels each wire when something actually went through. */
export function Wiring({ state }: { state: State }) {
  const s = state.status
  const replay = !!s?.replay
  const rate = state.channels.reduce((sum, c) => sum + (last(c.points)?.rate ?? 0), 0)
  const flowing = !!s?.watching.length && state.channels.length > 0
  const spikes = Object.keys(state.arrived).length
  const made = Object.keys(state.shown).length
  const parts: Part[] = [
    { x: 0, y: 8, w: 190, name: replay ? 'Recorded chat' : 'Twitch chat', job: flowing ? `${rate.toFixed(0)} messages a second` : 'silent', up: true, outside: true },
    { x: 290, y: 8, w: 190, name: 'ingest', job: flowing ? 'collects every message' : 'waiting for channels', up: !!s?.ingest },
    { x: 580, y: 8, w: 210, name: 'hype', job: flowing ? `scores ${state.channels.length} ${state.channels.length === 1 ? 'chat' : 'chats'} every second` : 'nothing to score yet', up: !!s?.hype },
    { x: 890, y: 8, w: 190, name: 'clipper', job: s?.practice ? 'practice, no real clips' : 'asks for the clip', up: !!s?.clipper },
    { x: 1180, y: 8, w: 180, name: 'Twitch', job: replay ? 'not asked in a replay' : s?.practice ? 'not asked in practice' : 'cuts the video', up: true, outside: true },
    { x: 580, y: 112, w: 210, name: 'Redis', job: replay ? 'not needed in a replay' : 'remembers what normal is', up: replay || !!s?.redis, outside: replay },
    { x: 890, y: 112, w: 190, name: 'api', job: 'pushes updates out', up: state.connected },
    { x: 1180, y: 112, w: 180, name: 'This page', job: `${state.beats.toLocaleString()} updates so far`, up: true, outside: true },
  ]
  const on = state.connected && flowing
  return (
    <section className="wiring" aria-label="How the system is doing">
      <header>
        <h2>How it works, live</h2>
        <p>
          {replay
            ? 'The dots are real updates. In a replay the services share one program and skip Redis.'
            : 'The dots are real updates moving between separate programs.'}
        </p>
      </header>
      <div className="wiring-scroll" tabIndex={0} role="group" aria-label="Diagram">
        <svg viewBox="-2 0 1364 168" role="img" aria-label={parts.map((p) => `${p.name}: ${p.up ? p.job : 'not running'}`).join('. ')}>
          {Object.entries(wires).map(([key, w]) => (
            <g key={key}>
              <path d={w.d} className="wire" />
              {w.label && (
                <text x={w.x} y={w.y} className="wire-label">
                  {replay && key === 'chat' ? 'file' : w.label}
                </text>
              )}
            </g>
          ))}
          {on &&
            (replay ? (['chat', 'batch', 'push'] as const) : (['chat', 'batch', 'counts', 'news', 'push'] as const)).map((k, i) => (
              <circle key={`${k}${state.beats}`} r="4" className="pulse" style={{ offsetPath: `path("${wires[k].d}")`, animationDelay: `${i * 110}ms` }} />
            ))}
          {spikes > 0 && (
            <circle key={`spike${spikes}`} r="6" className="pulse hot" style={{ offsetPath: `path("${wires.spike.d}")` }} />
          )}
          {made > 0 &&
            !replay &&
            (s?.practice ? (['clipNews'] as const) : (['clip', 'clipNews'] as const)).map((k) => (
              <circle key={`${k}${made}`} r="6" className="pulse hot" style={{ offsetPath: `path("${wires[k].d}")`, animationDelay: '300ms' }} />
            ))}
          {parts.map((p) => (
            <g key={p.name} className={`part ${p.outside ? 'outside' : ''} ${p.up ? '' : 'down'}`}>
              <rect x={p.x} y={p.y} width={p.w} height={H} rx="3" />
              <text x={p.x + 12} y={p.y + 21} className="part-name">
                {p.name}
              </text>
              <text x={p.x + 12} y={p.y + 39} className="part-job">
                {p.up ? p.job : 'not running'}
              </text>
            </g>
          ))}
        </svg>
      </div>
    </section>
  )
}
