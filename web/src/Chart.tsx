import { useEffect, useRef, useState, type KeyboardEvent, type PointerEvent } from 'react'
import { calm } from './motion.ts'
import { last, type Channel, type Point } from './state.ts'

const INK = '#14201b'
const SIGNAL = '#d8321a'
const PAPER = '#f1f0e4'
const GRID = '#dde3d3'
const GRID_STRONG = '#c3d0bf'
const LABEL = '#52645a'

// Where each channel's pen is on screen, so a new clip can appear to come off the paper there.
export const penTips = new Map<string, () => DOMRect>()

interface Props {
  channel: Channel
  threshold: number
  lag: number
  seconds: number // how much time fits across the paper
  small?: boolean
}

interface View {
  now: number
  top: number // score at the top edge
  width: number
  height: number
  base: number // y of a score of 0
  roof: number // y of the top score
}

const EDGE = 16 // the strip with the sprocket holes
const penRoom = (small?: boolean) => (small ? 14 : 84)

/** A strip-chart recorder: the paper moves left under a pen that follows the score. */
export function Chart(props: Props) {
  const canvas = useRef<HTMLCanvasElement>(null)
  const latest = useRef(props)
  const view = useRef<View>({ now: 0, top: 0, width: 0, height: 0, base: 0, roof: 0 })
  const [picked, setPicked] = useState<Point | null>(null)
  const tip = useRef<HTMLDivElement>(null)
  const pickedRef = useRef(picked)
  useEffect(() => {
    latest.current = props
    pickedRef.current = picked
  })

  useEffect(() => {
    const el = canvas.current!
    const ctx = el.getContext('2d')!
    const v = view.current
    let frame = 0
    let drawn = 0
    const size = new ResizeObserver(() => {
      const box = el.getBoundingClientRect()
      const ratio = Math.min(devicePixelRatio, 2)
      v.width = box.width
      v.height = box.height
      v.base = props.small ? box.height - 5 : box.height - EDGE - 26
      v.roof = props.small ? 5 : EDGE + 6
      el.width = Math.round(box.width * ratio)
      el.height = Math.round(box.height * ratio)
      ctx.setTransform(ratio, 0, 0, ratio, 0, 0)
      drawn = 0
    })
    size.observe(el)
    const loop = (time: number) => {
      frame = requestAnimationFrame(loop)
      if (v.width === 0 || (calm() && time - drawn < 1000 && drawn > 0)) return
      drawn = time
      draw(ctx, v, latest.current, pickedRef.current)
      if (tip.current && pickedRef.current) placeTip(tip.current, v, latest.current, pickedRef.current)
    }
    frame = requestAnimationFrame(loop)
    return () => {
      cancelAnimationFrame(frame)
      size.disconnect()
    }
  }, [])

  const { name } = props.channel
  useEffect(() => {
    if (props.small) return
    penTips.set(name, () => {
      const box = canvas.current!.getBoundingClientRect()
      const p = last(latest.current.channel.points)
      const v = view.current
      // Nothing is drawn yet if the chart only just switched to this channel.
      const y = p && v.top > 0 ? scoreY(v, Math.min(p.score, v.top)) : box.height / 4
      return new DOMRect(box.right - penRoom() - 20, box.top + y - 20, 40, 40)
    })
    return () => void penTips.delete(name)
  }, [name, props.small])

  const onMove = (e: PointerEvent) => {
    const v = view.current
    const x = e.clientX - e.currentTarget.getBoundingClientRect().left
    const t = v.now - ((v.width - penRoom() - x) / (v.width - penRoom())) * props.seconds * 1000
    let best: Point | undefined
    for (const p of visible(props, v)) if (!best || Math.abs(p.t - t) < Math.abs(best.t - t)) best = p
    setPicked(best ?? null)
  }
  const onKey = (e: KeyboardEvent) => {
    const step = { ArrowLeft: -1, ArrowRight: 1 }[e.key]
    if (!step) return
    e.preventDefault()
    const list = visible(props, view.current)
    const at = picked ? list.findIndex((p) => p.t === picked.t) : list.length
    setPicked(list[Math.max(0, Math.min(list.length - 1, at + step))] ?? null)
  }

  if (props.small) return <canvas ref={canvas} className="chart chart-small" aria-hidden="true" />
  return (
    <div className="chart-box">
      <canvas
        ref={canvas}
        className="chart"
        tabIndex={0}
        role="img"
        aria-label={`How hyped ${name}'s chat has been over the last ${Math.round(props.seconds / 60)} minutes. Use the arrow keys to read values.`}
        onPointerMove={onMove}
        onPointerLeave={() => setPicked(null)}
        onKeyDown={onKey}
        onBlur={() => setPicked(null)}
      />
      {picked && (
        <div ref={tip} className="tip" role="status">
          <strong>{picked.ready ? picked.score.toFixed(1) : 'No score yet'}</strong>
          <span>
            {picked.rate.toFixed(1)} messages a second
            <br />
            {picked.normal.toFixed(1)} is normal here
            <br />
            {picked.chatters} people, {clockTime(picked.t, true)}
          </span>
        </div>
      )}
    </div>
  )
}

// Moves with the paper, and stays inside the frame.
function placeTip(el: HTMLElement, v: View, p: Props, q: Point) {
  const x = timeX(v, p, q.t)
  const { offsetWidth: w, offsetHeight: h } = el
  el.style.visibility = x < 0 ? 'hidden' : 'visible'
  const left = x + 14 + w > v.width ? x - 14 - w : x + 14
  const top = Math.max(6, Math.min(v.height - h - 6, scoreY(v, q.score) - h / 2))
  el.style.transform = `translate(${left}px, ${top}px)`
}

export function clockTime(t: number, seconds = false): string {
  return new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: seconds ? '2-digit' : undefined })
}

function visible({ channel, seconds }: Props, v: View): Point[] {
  return channel.points.filter((p) => p.t >= v.now - seconds * 1000 && p.t <= v.now)
}

function timeX(v: View, p: Props, t: number): number {
  const width = v.width - penRoom(p.small)
  return width - ((v.now - t) / (p.seconds * 1000)) * width
}

function scoreY(v: View, score: number): number {
  return v.base - (score / v.top) * (v.base - v.roof)
}

function draw(ctx: CanvasRenderingContext2D, v: View, p: Props, picked: Point | null) {
  const { channel, threshold, small } = p
  const w = v.width
  const h = v.height
  // One second behind, so there is always a next point to glide towards.
  v.now = Date.now() - p.lag - 1000

  const span = p.seconds * 1000
  const inView = channel.points.filter((q) => q.t >= v.now - span - 2000)
  const peak = inView.reduce((m, q) => Math.max(m, q.score), 0)
  const want = Math.max(threshold * 1.7, peak * 1.12)
  v.top = v.top === 0 || calm() ? want : v.top + (want - v.top) * 0.06

  ctx.fillStyle = PAPER
  ctx.fillRect(0, 0, w, h)

  // Paper grid. It is printed on the paper, so it moves with time.
  const stepT = small ? 15_000 : 5_000
  ctx.lineWidth = 1
  for (let t = Math.ceil((v.now - span) / stepT) * stepT; timeX(v, p, t) < w; t += stepT) {
    const x = Math.round(timeX(v, p, t)) + 0.5
    ctx.strokeStyle = t % 30_000 === 0 ? GRID_STRONG : GRID
    line(ctx, x, small ? 0 : EDGE, x, small ? h : h - EDGE)
    if (!small) {
      ctx.fillStyle = '#9db5a8'
      for (const y of [EDGE / 2, h - EDGE / 2]) {
        ctx.beginPath()
        ctx.arc(x, y, 3.2, 0, Math.PI * 2)
        ctx.fill()
      }
    }
  }
  if (!small) {
    const stepS = v.top > 24 ? 5 : v.top > 12 ? 2 : 1
    for (let s = 0; s < v.top; s += stepS) {
      const y = Math.round(scoreY(v, s)) + 0.5
      ctx.strokeStyle = s === 0 ? GRID_STRONG : GRID
      line(ctx, 0, y, w, y)
    }
    ctx.font = '12px "B612 Mono", monospace'
    ctx.fillStyle = LABEL
    ctx.textBaseline = 'alphabetic'
    for (let t = Math.ceil((v.now - span) / 60_000) * 60_000; t < v.now; t += 60_000) {
      const x = timeX(v, p, t)
      if (x > 4 && x < w - penRoom() - 50) ctx.fillText(clockTime(t), x + 5, h - EDGE - 7)
    }
  }

  const limit = scoreY(v, threshold)
  ctx.strokeStyle = LABEL
  ctx.lineWidth = small ? 1 : 1.5
  ctx.setLineDash([6, 4])
  line(ctx, 0, limit, w, limit)
  ctx.setLineDash([])
  if (!small) {
    const text = `Clip line, ${threshold}`
    ctx.font = '13px B612, sans-serif'
    ctx.fillStyle = PAPER
    ctx.fillRect(8, limit - 21, ctx.measureText(text).width + 8, 18)
    ctx.fillStyle = INK
    ctx.fillText(text, 12, limit - 7)
  }

  // The line, up to the pen. Seconds nobody listened to are left as gaps.
  const line2: { x: number; y: number }[][] = []
  let tip: { x: number; y: number; score: number } | null = null
  let prev: Point | null = null
  for (const q of inView) {
    if (!q.ready) {
      prev = null
      continue
    }
    if (!prev || q.t - prev.t > 1500) line2.push([])
    let { t, score } = q
    if (t > v.now) {
      if (!prev) break
      const part = (v.now - prev.t) / (t - prev.t)
      if (part < 0) break
      score = prev.score + (score - prev.score) * part
      t = v.now
    }
    const at = { x: timeX(v, p, t), y: scoreY(v, score) }
    last(line2)!.push(at)
    tip = { ...at, score }
    if (q.t > v.now) break
    prev = q
  }
  const trace = () => {
    ctx.beginPath()
    for (const run of line2) run.forEach((a, i) => (i ? ctx.lineTo(a.x, a.y) : ctx.moveTo(a.x, a.y)))
  }
  ctx.lineJoin = ctx.lineCap = 'round'
  ctx.lineWidth = small ? 1.5 : 2
  ctx.strokeStyle = INK
  trace()
  ctx.stroke()
  // Whatever is above the clip line is redrawn in the signal colour.
  ctx.save()
  ctx.beginPath()
  ctx.rect(0, 0, w, limit)
  ctx.clip()
  ctx.beginPath()
  for (const run of line2) {
    const a = run[0]
    const b = last(run)
    if (!a || !b) continue
    ctx.moveTo(a.x, v.base)
    run.forEach((q) => ctx.lineTo(q.x, q.y))
    ctx.lineTo(b.x, v.base)
  }
  ctx.fillStyle = 'rgba(216, 50, 26, 0.14)'
  ctx.fill()
  ctx.lineWidth = small ? 2 : 3
  ctx.strokeStyle = SIGNAL
  trace()
  ctx.stroke()
  ctx.restore()

  for (const q of inView) {
    if (!q.spike || q.t > v.now) continue
    const x = timeX(v, p, q.t)
    ctx.fillStyle = SIGNAL
    if (small) {
      ctx.fillRect(x - 1, 0, 2, 7)
      continue
    }
    ctx.fillRect(x - 0.75, EDGE + 2, 1.5, scoreY(v, q.score) - EDGE - 2)
    ctx.font = '700 13px B612, sans-serif'
    const text = `Spike ${q.score.toFixed(1)}`
    const tw = ctx.measureText(text).width + 14
    const left = x - tw < 0 ? x : x - tw
    ctx.fillRect(left, EDGE + 2, tw, 21)
    ctx.fillStyle = '#fff'
    ctx.fillText(text, left + 7, EDGE + 17)
  }

  if (picked && !small) {
    const x = timeX(v, p, picked.t)
    ctx.strokeStyle = INK
    ctx.lineWidth = 1
    line(ctx, x, EDGE, x, h - EDGE)
    if (picked.ready) dot(ctx, x, scoreY(v, picked.score), 5, picked.score >= threshold ? SIGNAL : INK)
  }

  if (!tip) return
  const hot = tip.score >= threshold
  if (small) {
    dot(ctx, tip.x, tip.y, 3.5, hot ? SIGNAL : INK)
    return
  }
  // The pen arm swings from a pivot in the housing on the right.
  const pivot = { x: w + 60, y: h / 2 }
  ctx.strokeStyle = INK
  ctx.lineWidth = 5
  line(ctx, pivot.x, pivot.y, tip.x + 12, tip.y + (pivot.y - tip.y) * (12 / (pivot.x - tip.x)))
  ctx.lineWidth = 2
  line(ctx, pivot.x, pivot.y, tip.x, tip.y)
  dot(ctx, tip.x, tip.y, hot ? 7 : 5, hot ? SIGNAL : INK)
}

function line(ctx: CanvasRenderingContext2D, x1: number, y1: number, x2: number, y2: number) {
  ctx.beginPath()
  ctx.moveTo(x1, y1)
  ctx.lineTo(x2, y2)
  ctx.stroke()
}

function dot(ctx: CanvasRenderingContext2D, x: number, y: number, r: number, color: string) {
  ctx.beginPath()
  ctx.arc(x, y, r + 2, 0, Math.PI * 2)
  ctx.fillStyle = PAPER
  ctx.fill()
  ctx.beginPath()
  ctx.arc(x, y, r, 0, Math.PI * 2)
  ctx.fillStyle = color
  ctx.fill()
}
