import { useEffect, useRef, useState, type FormEvent } from 'react'
import { setChannels } from './live.ts'
import type { State } from './state.ts'

const KEY = 'hypeclip-channels'

function remembered(): string[] {
  try {
    const list: unknown = JSON.parse(localStorage.getItem(KEY) ?? '[]')
    return Array.isArray(list) ? list.filter((x) => typeof x === 'string') : []
  } catch {
    return []
  }
}

// Accepts what people paste: names, lists of names, and links to a channel.
function parse(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((x) => x.toLowerCase().replace(/^(https?:\/\/)?((www|m)\.)?twitch\.tv\//, '').replace(/^@/, '').replace(/[/?#].*$/, ''))
    .filter(Boolean)
}

/** Chooses which chats to listen to: the start screen, or a dialog while listening. */
export function Setup({ state, onClose }: { state: State; onClose?: () => void }) {
  const s = state.status
  const [names, setNames] = useState(() => (s?.watching.length ? s.watching : remembered()))
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const dialog = useRef<HTMLDialogElement>(null)
  useEffect(() => dialog.current?.showModal(), [])

  const all = [...new Set([...names, ...parse(text)])]
  const add = (e: FormEvent) => {
    e.preventDefault()
    setNames(all)
    setText('')
    setProblem('')
  }
  const start = async () => {
    setNames(all)
    setText('')
    setBusy(true)
    setProblem('')
    try {
      await setChannels(all)
      try {
        localStorage.setItem(KEY, JSON.stringify(all))
      } catch {
        // Remembering the choice is only a convenience.
      }
      onClose?.()
    } catch (e) {
      setProblem(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
  }

  const body = (
    <div className="setup">
      <h2>{onClose ? 'Change channels' : 'Pick some streams'}</h2>
      <p>Choose Twitch channels that are live now. HypeClip needs about a minute to learn what normal sounds like in each chat.</p>
      <form onSubmit={add}>
        <input
          value={text}
          onChange={(e) => setText(e.target.value)}
          placeholder="Channel name or link"
          aria-label="Channel name or link"
          autoCapitalize="none"
          autoComplete="off"
          spellCheck={false}
          autoFocus
        />
        <button disabled={!text.trim()}>Add</button>
      </form>
      {names.length > 0 && (
        <ul aria-label="Chosen channels">
          {names.map((n) => (
            <li key={n}>
              <button onClick={() => setNames(names.filter((x) => x !== n))} aria-label={`Remove ${n}`}>
                {n}
                <span>Remove</span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {(problem || s?.problem) && (
        <p className="problem" role="alert">
          {problem || `Listening stopped: ${s?.problem}`}
        </p>
      )}
      <div className="actions">
        <button className="go" disabled={busy || all.length === 0} onClick={start}>
          {busy ? 'Joining the chats' : onClose ? 'Save' : 'Start listening'}
        </button>
        {onClose && <button onClick={() => dialog.current?.close()}>Cancel</button>}
      </div>
      <p className="fine">
        {!s?.clipper
          ? "The clipper isn't running, so moments won't be clipped."
          : s.practice
            ? 'Practice mode: moments are detected, but no clips are made on Twitch.'
            : 'Clips are real. They are public on Twitch, under the account that is logged in.'}
      </p>
    </div>
  )
  if (!onClose) return <section className="recorder idle">{body}</section>
  return (
    <dialog ref={dialog} className="detail setup-dialog" aria-label="Change channels" onClose={onClose} onClick={(e) => e.target === dialog.current && dialog.current.close()}>
      <div className="detail-body">{body}</div>
    </dialog>
  )
}
