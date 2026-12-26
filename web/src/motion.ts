import { useSyncExternalStore } from 'react'

// The page holds still if the computer asks for less motion, unless the viewer turns motion on here.
const KEY = 'hypeclip-motion'
const query = matchMedia('(prefers-reduced-motion: reduce)')
const listeners = new Set<() => void>()
let chosen = false
try {
  chosen = localStorage.getItem(KEY) === 'on'
} catch {
  // Storage can be blocked. The choice then lasts until the page is closed.
}

export const calm = () => query.matches && !chosen

function apply() {
  document.documentElement.toggleAttribute('data-calm', calm())
  listeners.forEach((f) => f())
}
query.addEventListener('change', apply)
apply()

export function turnOnMotion() {
  chosen = true
  try {
    localStorage.setItem(KEY, 'on')
  } catch {
    // See above.
  }
  apply()
}

export function useCalm(): boolean {
  return useSyncExternalStore((f) => {
    listeners.add(f)
    return () => listeners.delete(f)
  }, calm)
}
