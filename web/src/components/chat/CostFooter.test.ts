import { describe, expect, it } from "vitest"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import { render } from "@testing-library/vue"
import CostFooter from "./CostFooter.vue"

const cost = {
  model: "glm-4.6",
  provider: "zai",
  calls: 6,
  in: 61400,
  cached: 52000,
  out: 2300,
  usd: 0.0291,
  unpriced: false,
  seconds: 38,
  answered_by: "",
}
const foot = (c: Element) => c.querySelector('[data-slot="message-footer"]')!

describe("CostFooter", () => {
  it("draws the model, the counts, the money, and the time in mono", () => {
    const r = render(CostFooter, { props: { cost } })
    expect(foot(r.container).className).toContain("font-mono")
  })

  it("shows the turn cost", () => {
    const r = render(CostFooter, { props: { cost } })
    expect(
      Array.from(foot(r.container).querySelectorAll("span")).map((s) => s.textContent!.trim()),
    ).toEqual(["glm-4.6", "6 calls", "61.4k in (52.0k cached)", "2.3k out", "$0.0291", "38 s"])
  })

  it("marks an unknown price and a fallback answer", () => {
    const r = render(CostFooter, {
      props: {
        cost: {
          ...cost,
          unpriced: true,
          answered_by: "backup",
          in: 1_250_000,
          out: 512,
          seconds: 125,
        },
      },
    })
    const t = foot(r.container).textContent!
    expect(t).toContain("glm-4.6 · answered by backup")
    expect(t).toContain("1.3M in")
    expect(t).toContain("512 out")
    expect(t).toContain("$0.0291+")
    expect(t).toContain("2 m 5 s")
  })

  it("uses lib/format for tokens and money", () => {
    const src = readFileSync(join(import.meta.dirname, "CostFooter.vue"), "utf8")
    expect(src).not.toMatch(/function tokens\(/)
    expect(src).not.toMatch(/toFixed\(/)
  })
})
