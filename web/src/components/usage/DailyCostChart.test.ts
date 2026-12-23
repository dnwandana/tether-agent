import { describe, it, expect } from "vitest"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import { render, screen } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import type { FlaggedRow } from "../../api/types.gen"
import DailyCostChart from "./DailyCostChart.vue"

const days = [
  { day: "2026-11-18", model: "glm-4.6", usd: 1.5, in: 1000, out: 200, unpriced: false },
  { day: "2026-11-19", model: "deepseek-chat", usd: 0.25, in: 500, out: 100, unpriced: true },
]

function mk(flagged: FlaggedRow[] = []) {
  const user = userEvent.setup()
  const r = render(DailyCostChart, {
    props: { daily: days, range: "7d", from: "2026-11-13", to: "2026-11-19", flagged },
  })
  return { user, ...r }
}

const bars = () => screen.getAllByRole("button", { name: /: \$/ })

describe("DailyCostChart", () => {
  it("gives series 1 the text color, so it differs from the green of series 4", () => {
    const { container } = mk()
    const s1 = container.querySelector('[data-legend] [data-series="s1"]')!
    expect(s1.className).toContain("bg-foreground")
    expect(s1.className).not.toContain("bg-primary")
    const src = readFileSync(join(import.meta.dirname, "DailyCostChart.vue"), "utf8")
    expect(src).not.toContain("bg-primary")
    expect(src).toContain('s4: "bg-success"')
  })

  it("draws one bar for each day of the span", () => {
    mk()
    expect(bars()).toHaveLength(7)
    expect(screen.getByRole("button", { name: "Nov 18: $1.50" })).toBeTruthy()
  })

  it("shows the models in the legend", () => {
    const { container } = mk()
    const names = [...container.querySelectorAll("[data-legend]")].map((e) => e.textContent)
    expect(names).toContain("glm-4.6")
    expect(names).toContain("deepseek-chat")
  })

  it("opens the tooltip on a click and closes it on Escape", async () => {
    const { user } = mk()
    await user.click(screen.getByRole("button", { name: /^Nov 19:/ }))
    const tip = screen.getByRole("tooltip")
    expect(tip.textContent).toContain("deepseek-chat $0.2500")
    expect(tip.textContent).toContain("Total $0.2500+")
    await user.keyboard("{Escape}")
    expect(screen.queryByRole("tooltip")).toBeNull()
  })

  it("switches between the chart and the table", async () => {
    const { user } = mk()
    await user.click(screen.getByRole("button", { name: "View as table" }))
    expect(screen.getByRole("table", { name: "Spend per day" })).toBeTruthy()
    expect(screen.getByRole("button", { name: "View as chart" })).toBeTruthy()
  })

  it("marks a day with a flagged run", () => {
    const flagged: FlaggedRow[] = [
      { job_id: "1", job_name: "nightly", at: "2026-11-18T10:00:00Z", usd: 2, median: 0.5 },
    ]
    mk(flagged)
    const b = screen.getByRole("button", { name: /^Nov 18:/ })
    expect(b.querySelector("[data-spike]")).not.toBeNull()
    expect(
      screen.getByRole("button", { name: /^Nov 19:/ }).querySelector("[data-spike]"),
    ).toBeNull()
  })
})
