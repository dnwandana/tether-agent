import { describe, expect, it } from "vitest"
import { groupTurns, stepsTime, visibleTools, type StepItem } from "./turns"

const tool = (call: string, over = {}) => ({
  call,
  name: "terminal",
  emoji: "",
  preview: "go test ./...",
  args: "{}",
  state: "done",
  duration_ms: 1000,
  started_at: "",
  text: "ok",
  cut: false,
  ...over,
})
const msg = (id: number, role: string, text: string, over = {}) => ({
  id,
  role,
  created: "",
  text,
  reasoning: "",
  reasoning_tokens: 0,
  model: "glm-4.6",
  provider: "zai",
  in: 0,
  out: 0,
  cached: 0,
  latency_ms: 0,
  first_ms: 0,
  cost_usd: 0,
  unpriced: false,
  answered_by: "",
  compacted: false,
  files: [],
  tools: [] as ReturnType<typeof tool>[],
  ...over,
})
const ids = (rows: { id: number }[]) => rows.map((r) => r.id)

describe("visibleTools", () => {
  it("drops todo_list and keeps the order", () => {
    const list = [tool("c1"), tool("c2", { name: "todo_list" }), tool("c3", { name: "patch" })]
    expect(visibleTools(list).map((t) => t.call)).toEqual(["c1", "c3"])
  })
})

describe("groupTurns", () => {
  it("puts the assistant rows after a user message into one turn", () => {
    const t1 = tool("c1", { name: "read_file" })
    const t2 = tool("c2")
    const [g, ...rest] = groupTurns([
      msg(1, "user", "Fix the test."),
      msg(2, "assistant", "I will read the file.", { tools: [t1] }),
      msg(3, "assistant", "The test passes now.", { tools: [t2] }),
    ])
    expect(rest).toEqual([])
    expect(g.user?.id).toBe(1)
    expect(ids(g.rows)).toEqual([2, 3])
    expect(g.answer?.id).toBe(3)
    expect(g.steps).toEqual([
      { kind: "note", text: "I will read the file." },
      { kind: "tool", tool: t1 },
      { kind: "tool", tool: t2 },
    ])
  })

  it("starts a new turn at each user message", () => {
    const groups = groupTurns([
      msg(1, "user", "a"),
      msg(2, "assistant", "b"),
      msg(3, "user", "c"),
      msg(4, "assistant", "d"),
    ])
    expect(groups.map((g) => [g.user?.id, ids(g.rows)])).toEqual([
      [1, [2]],
      [3, [4]],
    ])
  })

  it("keeps the rows before the first user message as a turn with no user", () => {
    const t = tool("c1")
    const [g] = groupTurns([
      msg(5, "assistant", "Step one.", { tools: [t] }),
      msg(6, "assistant", "Done."),
      msg(7, "user", "Next."),
    ])
    expect(g.user).toBeNull()
    expect(g.answer?.id).toBe(6)
    expect(g.steps).toEqual([
      { kind: "note", text: "Step one." },
      { kind: "tool", tool: t },
    ])
  })

  it("gives no steps to a turn with only todo_list calls", () => {
    const [g] = groupTurns([
      msg(1, "user", "Plan it."),
      msg(2, "assistant", "Plan made.", {
        tools: [tool("t1", { name: "todo_list" })],
      }),
      msg(3, "assistant", "Done."),
    ])
    expect(g.steps).toEqual([])
    expect(ids(g.rows)).toEqual([2, 3])
    expect(g.answer?.id).toBe(3)
  })

  it("skips an empty step text", () => {
    const t = tool("c1")
    const [g] = groupTurns([
      msg(1, "user", "Go."),
      msg(2, "assistant", "  ", { tools: [t] }),
      msg(3, "assistant", "Done."),
    ])
    expect(g.steps).toEqual([{ kind: "tool", tool: t }])
  })

  it("puts a summary row in a group of its own", () => {
    const groups = groupTurns([
      msg(1, "user", "old question"),
      msg(2, "assistant", "old answer"),
      msg(-1, "summary", "The short summary"),
      msg(3, "user", "new"),
    ])
    expect(groups.map((g) => [g.user?.id ?? null, ids(g.rows), g.answer?.id ?? null])).toEqual([
      [1, [2], 2],
      [null, [-1], null],
      [3, [], null],
    ])
  })

  it("skips a row of another role", () => {
    const [g] = groupTurns([msg(1, "user", "a"), msg(2, "tool", "raw"), msg(3, "assistant", "b")])
    expect(ids(g.rows)).toEqual([3])
  })
})

describe("stepsTime", () => {
  const step = (over = {}): StepItem => ({
    kind: "tool",
    tool: tool("c", over),
  })

  it("adds the durations after a turn", () => {
    const steps = [
      step({ duration_ms: 1200 }),
      { kind: "note", text: "x" } as StepItem,
      step({ duration_ms: 3400 }),
    ]
    expect(stepsTime(steps, false, 0)).toBe(4600)
  })

  it("counts from the oldest start during a turn", () => {
    const steps = [
      step({ started_at: "2026-12-21T10:01:00Z" }),
      step({ started_at: "2026-12-21T10:00:00Z" }),
    ]
    expect(stepsTime(steps, true, Date.parse("2026-12-21T10:02:40Z"))).toBe(160_000)
  })

  it("uses since over started_at", () => {
    const steps = [step({ started_at: "2026-12-21T10:00:00Z", since: 1_000 })]
    expect(stepsTime(steps, true, 61_000)).toBe(60_000)
  })

  it("gives 0 during a turn with no known start", () => {
    expect(stepsTime([step({ started_at: "" })], true, 61_000)).toBe(0)
  })
})
