import { shortTime } from "./time"

// Returns a short local time, or a dash for an empty or zero time, for example "Nov 19, 08:05".
export function timeOrDash(t: string | null | undefined): string {
  return shortTime(t) || "—"
}

// Returns money with 4 places by default, plus "+" when some cost has no price, for example "$0.0291+".
export function usd(n: number, o?: { unpriced?: boolean; digits?: number }): string {
  return "$" + n.toFixed(o?.digits ?? 4) + (o?.unpriced ? "+" : "")
}

// Returns a token count as "512", "61.4k", or "1.3M".
export function tokens(n: number): string {
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1) + "M"
  if (n >= 1000) return (n / 1000).toFixed(1) + "k"
  return String(n)
}

// Returns a count in millions, for example "31.2M" or "1.05M".
export function millions(n: number): string {
  const m = n / 1e6
  return (m >= 10 ? m.toFixed(1) : m.toFixed(2)) + "M"
}

// Returns a time in milliseconds as seconds, for example "4.2 s".
export function seconds(ms: number): string {
  return (ms / 1000).toFixed(1) + " s"
}

// Returns the elapsed time like the Go function obs.FormatElapsed: "48s", "4m10s", "1h02m".
export function elapsed(ms: number): string {
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`
  return `${Math.floor(m / 60)}h${String(m % 60).padStart(2, "0")}m`
}
