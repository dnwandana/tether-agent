import { render, screen, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { describe, expect, it } from "vitest"
import StepsBlock from "./StepsBlock.vue"
import type { StepItem } from "./turns"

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
const step = (call: string, over = {}): StepItem => ({
  kind: "tool",
  tool: tool(call, over),
})
const note = (text: string): StepItem => ({ kind: "note", text })
const header = () => screen.getByRole("button", { name: /^\d+ steps? · / })
const lines = () => screen.queryAllByRole("button", { name: /terminal/ })
const done = [
  step("c1", { duration_ms: 1000 }),
  note("I will run the tests."),
  step("c2", { duration_ms: 2000 }),
  step("c3", { duration_ms: 1600 }),
]
// Five running steps "step 1" to "step 5" that start at 10:00:00.
const live = Array.from({ length: 5 }, (_, i) =>
  step("r" + (i + 1), {
    state: "running",
    text: "",
    preview: "step " + (i + 1),
    started_at: `2026-12-21T10:00:0${i}Z`,
  }),
)
const at = Date.parse("2026-12-21T10:02:40Z")

describe("StepsBlock", () => {
  it("shows the count, done, and the time after a turn, closed", () => {
    render(StepsBlock, { props: { steps: done, running: false } })
    const h = screen.getByRole("button", { name: "3 steps · done · 4.6 s" })
    expect(h.getAttribute("aria-expanded")).toBe("false")
    expect(h.querySelector("svg.lucide-check")).not.toBeNull()
    expect(within(h).getByText("4.6 s").className).toContain("font-mono")
    expect(lines()).toHaveLength(0)
    expect(screen.queryByText("I will run the tests.")).toBeNull()
  })

  it("opens on a tap and emits the tool of a step", async () => {
    const user = userEvent.setup()
    const { emitted } = render(StepsBlock, {
      props: { steps: done, running: false },
    })
    await user.click(header())
    expect(header().getAttribute("aria-expanded")).toBe("true")
    expect(lines()).toHaveLength(3)
    expect(screen.getByText("I will run the tests.")).toBeTruthy()
    await user.click(lines()[1])
    expect((emitted().tool[0] as [{ call: string }])[0].call).toBe("c2")
  })

  it("shows done · 1 failed when a step failed", () => {
    render(StepsBlock, {
      props: {
        steps: [step("c1"), step("c2", { state: "error", text: "FAIL\n[exit code: 1]" })],
        running: false,
      },
    })
    const h = screen.getByRole("button", {
      name: "2 steps · done · 1 failed · 2.0 s",
    })
    expect(h.querySelector("svg.lucide-x")).not.toBeNull()
  })

  it("shows error when the turn ended with an error", () => {
    render(StepsBlock, {
      props: {
        steps: [step("c1", { duration_ms: 100 })],
        running: false,
        error: true,
      },
    })
    expect(screen.getByRole("button", { name: "1 step · error · 0.1 s" })).toBeTruthy()
  })

  it("is open during a turn and shows the last 3 steps", async () => {
    const user = userEvent.setup()
    render(StepsBlock, { props: { steps: live, running: true, now: at } })
    const h = screen.getByRole("button", { name: "5 steps · running · 2m40s" })
    expect(h.getAttribute("aria-expanded")).toBe("true")
    expect(lines().map((b) => b.textContent)).toEqual([
      expect.stringContaining('"step 3"'),
      expect.stringContaining('"step 4"'),
      expect.stringContaining('"step 5"'),
    ])
    await user.click(screen.getByRole("button", { name: "2 earlier steps" }))
    expect(lines()).toHaveLength(5)
    expect(screen.queryByRole("button", { name: "2 earlier steps" })).toBeNull()
  })

  it("closes when the turn ends", async () => {
    const { rerender } = render(StepsBlock, {
      props: { steps: live, running: true, now: at },
    })
    await rerender({ running: false })
    expect(header().getAttribute("aria-expanded")).toBe("false")
  })

  it("marks the selected step", async () => {
    const user = userEvent.setup()
    render(StepsBlock, {
      props: { steps: done, running: false, selected: "c2" },
    })
    await user.click(header())
    const line = lines()[1]
    expect(line.getAttribute("aria-expanded")).toBe("true")
    expect(line.getAttribute("data-selected")).toBe("true")
    expect(lines()[0].getAttribute("aria-expanded")).toBe("false")
  })

  it("keeps its root element when steps arrive", async () => {
    const { container, rerender } = render(StepsBlock, {
      props: { steps: live.slice(0, 1), running: true, now: at },
    })
    const root = container.querySelector('[data-slot="steps-block"]')
    await rerender({ steps: live.slice(0, 2) })
    expect(container.querySelector('[data-slot="steps-block"]')).toBe(root)
    expect(container.querySelectorAll('[data-slot="steps-block"]')).toHaveLength(1)
  })
})
