import { useEffect, useState } from 'react'
import type { Word } from './state.ts'

const LINGER = 4 // seconds a word stays after people stop saying it
const SHOWN = 9

function emoteUrl(id: string): string {
  const [provider, rest] = id.split(':')
  switch (rest && provider) {
    case '7tv':
      return `https://cdn.7tv.app/emote/${rest}/2x.webp`
    case 'bttv':
      return `https://cdn.betterttv.net/emote/${rest}/2x`
    case 'ffz':
      return `https://cdn.frankerfacez.com/emote/${rest}/2`
    default:
      return `https://static-cdn.jtvnw.net/emoticons/v2/${encodeURIComponent(id)}/default/light/2.0`
  }
}

interface Heard extends Word {
  quiet: number // seconds since it was last said
}

/** The words and emotes several people are using right now. Bigger means more people. */
export function Words({ words, beat }: { words: Word[]; beat: number }) {
  const [heard, setHeard] = useState<Heard[]>([])
  useEffect(() => {
    // Words keep their place while they last. Sorting every second would be unreadable.
    setHeard((old) => {
      const now = new Map(words.map((w) => [w.text, w]))
      const kept = old
        .map((h) => (now.has(h.text) ? { ...now.get(h.text)!, quiet: 0 } : { ...h, quiet: h.quiet + 1 }))
        .filter((h) => h.quiet <= LINGER)
      const fresh = words.filter((w) => !old.some((h) => h.text === w.text)).map((w) => ({ ...w, quiet: 0 }))
      const all = [...kept, ...fresh]
      while (all.length > SHOWN) {
        const weakest = all.reduce((a, b) => (b.quiet > a.quiet || (b.quiet === a.quiet && b.count < a.count) ? b : a))
        all.splice(all.indexOf(weakest), 1)
      }
      return all
    })
  }, [words, beat])

  return (
    <section className="words" aria-label="What chat is saying">
      <h2>Chat is saying</h2>
      {heard.length === 0 ? (
        <p className="words-none">Everyone is saying something different.</p>
      ) : (
        <ul>
          {heard.map((h) => (
            <li key={h.text} className={h.quiet ? 'fading' : ''} style={{ fontSize: `${Math.min(56, 20 + h.count * 3)}px` }}>
              <Token word={h} />
              <b>×{h.count}</b>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

function Token({ word }: { word: Word }) {
  const [broken, setBroken] = useState(false)
  if (!word.emote_id || broken) return <span className="word">{word.text}</span>
  return <img src={emoteUrl(word.emote_id)} alt={word.text} title={word.text} onError={() => setBroken(true)} />
}
