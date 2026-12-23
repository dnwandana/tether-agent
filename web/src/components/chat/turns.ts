import type { MessageView, ToolView } from "../../api/types.gen"
import type { LiveTool } from "../../stores/turn"

export type StepItem = { kind: "tool"; tool: ToolView } | { kind: "note"; text: string }

export interface TurnGroup {
  user: MessageView | null
  rows: MessageView[]
  steps: StepItem[]
  answer: MessageView | null
}

/** Returns the tools that the steps block shows. todo_list has its own plan card. */
export function visibleTools(tools: ToolView[]): ToolView[] {
  return tools.filter((t) => t.name !== "todo_list")
}

function stepsOf(rows: MessageView[]): StepItem[] {
  const steps: StepItem[] = []
  rows.forEach((row, i) => {
    if (i < rows.length - 1 && row.text.trim() !== "") {
      steps.push({ kind: "note", text: row.text })
    }
    for (const tool of visibleTools(row.tools ?? [])) {
      steps.push({ kind: "tool", tool })
    }
  })
  return steps.some((s) => s.kind === "tool") ? steps : []
}

/** Groups the drawn rows into turns. Each turn has its user row, its assistant rows, its steps, and its answer. */
export function groupTurns(messages: MessageView[]): TurnGroup[] {
  const groups: TurnGroup[] = []
  let open: TurnGroup | null = null
  for (const row of messages) {
    if (row.role === "user") {
      open = { user: row, rows: [], steps: [], answer: null }
      groups.push(open)
    } else if (row.role === "assistant") {
      if (!open) {
        open = { user: null, rows: [], steps: [], answer: null }
        groups.push(open)
      }
      open.rows.push(row)
    } else if (row.role === "summary") {
      open = null
      groups.push({ user: null, rows: [row], steps: [], answer: null })
    }
  }
  for (const g of groups) {
    if (g.user === null && g.rows.length === 1 && g.rows[0].role === "summary") {
      continue
    }
    g.answer = g.rows.length > 0 ? g.rows[g.rows.length - 1] : null
    g.steps = stepsOf(g.rows)
  }
  return groups
}

/** Returns the time of the steps in ms. During a turn it counts from the oldest start. After a turn it adds the durations. */
export function stepsTime(steps: StepItem[], running: boolean, now: number): number {
  const tools = steps.flatMap((s) => (s.kind === "tool" ? [s.tool] : []))
  if (!running) return tools.reduce((n, t) => n + t.duration_ms, 0)
  let oldest = NaN
  for (const t of tools) {
    const since = (t as LiveTool).since
    const start = typeof since === "number" ? since : Date.parse(t.started_at)
    if (Number.isNaN(start)) continue
    if (Number.isNaN(oldest) || start < oldest) oldest = start
  }
  return Number.isNaN(oldest) ? 0 : Math.max(0, now - oldest)
}
