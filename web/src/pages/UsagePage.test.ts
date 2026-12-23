import { readFileSync } from "node:fs"
import { join } from "node:path"
import { describe, it, expect, vi, beforeEach, beforeAll, afterAll } from "vitest"
import { render, screen, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { flushPromises } from "@vue/test-utils"
import { createRouter, createMemoryHistory } from "vue-router"

// The page has a fallback for a browser with no ResizeObserver. Remove the setup stub for this file.
const savedObserver = (globalThis as any).ResizeObserver
beforeAll(() => {
  delete (globalThis as any).ResizeObserver
})
afterAll(() => {
  if (savedObserver) (globalThis as any).ResizeObserver = savedObserver
})

const h = vi.hoisted(() => ({
  resets: 0,
  live: null as null | {
    load: () => Promise<void>
    refresh: () => Promise<void>
    opts?: { events?: string[] }
  },
}))
vi.mock("../api/client", () => ({
  api: vi.fn(),
  runCommand: vi.fn(),
  ApiError: class extends Error {},
}))
vi.mock("../stores/ui", async () => ({
  ...(await vi.importActual<object>("../stores/ui")),
  toast: vi.fn(),
}))
vi.mock("../lib/errors", () => ({
  friendlyError: (e: unknown) => (e instanceof Error ? e.message : String(e)),
}))
vi.mock("../lib/live", async () => {
  const actual = await vi.importActual<object>("../lib/live")
  const { onMounted, ref } = await import("vue")
  const { toast } = await import("../stores/ui")
  const { friendlyError } = await import("../lib/errors")
  return {
    ...actual,
    useLiveData: (load: () => Promise<void>, opts?: any) => {
      h.live = { load, opts, refresh: async () => {} }
      const state = ref<"loading" | "ready" | "error">("loading")
      const error = ref("")
      const status = ref<number | null>(null)
      let passed = false
      const refresh = async () => {
        try {
          await load()
          state.value = "ready"
          error.value = ""
          passed = true
          status.value = null
        } catch (e) {
          if (passed) toast(friendlyError(e), "error")
          else {
            state.value = "error"
            status.value =
              typeof (e as { status?: unknown }).status === "number"
                ? (e as { status: number }).status
                : null
            error.value = friendlyError(e)
          }
        }
      }
      h.live.refresh = refresh
      onMounted(() => void refresh())
      return {
        status,
        stale: ref(false),
        updatedAt: ref(null),
        refresh,
        state,
        error,
        reset: () => {
          h.resets++
          passed = false
          state.value = "loading"
          error.value = ""
        },
      }
    },
  }
})
// DataTable measures its wrapper with useElementSize. jsdom has no layout, so the test sets the width.
const box = vi.hoisted(() => ({ width: 2000 }))
vi.mock("@vueuse/core", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@vueuse/core")>()
  const { ref } = await import("vue")
  return {
    ...actual,
    useElementSize: () => ({ width: ref(box.width), height: ref(0), stop: () => {} }),
  }
})
import { ApiError, api } from "../api/client"
import { session } from "../stores/session"
import { toast } from "../stores/ui"
import UsagePage from "./UsagePage.vue"

const Blank = { render: () => null }
const usage = {
  range: "30d",
  session_id: "",
  rows: [
    {
      model: "glm-4.6",
      provider: "primary · zai",
      calls: 1102,
      in: 27900000,
      cached: 24100000,
      write: 1200000,
      out: 940000,
      hit_pct: 86,
      hit_known: true,
      tok_per_sec: 62,
      usd: 12.8812,
      priced: true,
    },
    {
      model: "deepseek-chat",
      provider: "backup · deepseek",
      calls: 96,
      in: 2600000,
      cached: 1690000,
      write: 0,
      out: 110000,
      hit_pct: 65,
      hit_known: true,
      tok_per_sec: 48,
      usd: 1.1203,
      priced: false,
    },
  ],
  total_usd: 14.0015,
  unpriced: true,
  compactions: 12,
}
const daily = {
  range: "30d",
  from: "2026-11-19",
  to: "2026-11-20",
  days: [
    { day: "2026-11-19", model: "glm-4.6", usd: 0.5, unpriced: false, in: 1, out: 1 },
    { day: "2026-11-19", model: "deepseek-chat", usd: 0.25, unpriced: true, in: 1, out: 1 },
    { day: "2026-11-20", model: "glm-4.6", usd: 1.0, unpriced: false, in: 1, out: 1 },
  ],
}
const cron = {
  range: "30d",
  jobs: [{ job_id: "j1", job_name: "nightly-backup", usd: 0.312, unpriced: false }],
  flagged: [
    { job_id: "j1", job_name: "nightly-backup", at: "2026-11-19T01:00:00Z", usd: 0.9, median: 0.3 },
  ],
}

async function mk() {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: "/usage", name: "usage", component: UsagePage },
      { path: "/jobs/:id", name: "job", component: Blank },
    ],
  })
  await router.push("/usage")
  const user = userEvent.setup()
  const r = render(UsagePage, { global: { plugins: [router], stubs: {} } })
  await flushPromises()
  return { ...r, user }
}

const reply = (d: object, c: object = cron, u: object = usage) =>
  vi.mocked(api).mockImplementation(async () => ({ usage: u, daily: d, cron: c }) as any)
const dayRow = (model: string, usd: number) => ({
  day: "2026-11-19",
  model,
  usd,
  unpriced: false,
  in: 1,
  out: 1,
})
const d = (day: string) => ({ day, model: "m", usd: 1, unpriced: false, in: 1, out: 1 })
const btn = (name: string) => screen.getByRole("button", { name })
// The chart bars: each bar is a button named "<label>: $<total>".
const bars = () => screen.queryAllByRole("button", { name: /: \$\d/ })
const axis = (c: HTMLElement, a: "x" | "y") =>
  [...c.querySelectorAll(`[data-axis="${a}"] > span`)].map((s) => s.textContent!.trim())
const labels = (c: HTMLElement) => axis(c, "x")
const ticks = (c: HTMLElement) => axis(c, "y")
const shown = (c: HTMLElement) => labels(c).filter((s) => s !== "")
const bodyRows = (el: HTMLElement) =>
  within(el)
    .getAllByRole("row")
    .filter((r) => within(r).queryAllByRole("cell").length > 0)
const modelHeads = () =>
  within(screen.getAllByRole("table")[0])
    .getAllByRole("columnheader")
    .map((c) => c.textContent!.trim())
const cronRegion = () => screen.getByRole("region", { name: "Cron cost by job" })
const one = (usd: number) => ({
  range: "30d",
  from: "2026-11-19",
  to: "2026-11-19",
  days: [{ ...dayRow("m", usd) }],
})
let cb: (e: { contentRect: { width: number } }[]) => void = () => {}

beforeEach(() => {
  box.width = 2000
  h.resets = 0
  vi.mocked(toast).mockReset()
  window.matchMedia = ((q: string) => ({
    matches: false,
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as any
  vi.mocked(api)
    .mockReset()
    .mockImplementation(async () => ({ usage, daily, cron }) as any)
})

describe("UsagePage", () => {
  it("draws one row for one model under two providers", async () => {
    const r = usage.rows[0]
    reply(daily, cron, { ...usage, rows: [r, { ...r, provider: "backup · zai", calls: 7 }] })
    await mk()
    const rows = screen
      .getAllByRole("row")
      .filter(
        (t) => t.textContent!.includes("glm-4.6") && within(t).queryAllByRole("cell").length > 0,
      )
    expect(rows).toHaveLength(2)
  })

  it("loads the usage of 30 days and shows the tiles", async () => {
    await mk()
    expect(api).toHaveBeenCalledTimes(1)
    expect(api).toHaveBeenCalledWith("GET", "/api/usage?range=30d")
    for (const s of [
      "$14.00+",
      "96 calls have no price",
      "1198",
      "across 2 models",
      "30.5M · 1.05M",
      "85%",
      "12 compactions",
    ])
      expect(screen.getByText(s)).toBeTruthy()
  })

  it("shows the model table with the hit rate and the unpriced mark", async () => {
    await mk()
    const text = document.body.textContent!
    expect(text).toContain("86%")
    expect(text).toContain("$1.1203+")
    expect(text).not.toContain("💸")
    const jobRow = bodyRows(cronRegion()).find((r) => r.textContent!.includes("nightly-backup"))!
    expect(jobRow.querySelector("svg.lucide-circle-dollar-sign")!.classList).toContain(
      "text-warning",
    )
    expect(within(jobRow).getByText("cost alert").classList).toContain("sr-only")
    expect(jobRow.textContent).toContain("1")
    // A space keeps the word and the count apart for a screen reader.
    expect(jobRow.textContent).toMatch(/cost alert 1/)
    expect(
      within(cronRegion()).getByRole("link", { name: "nightly-backup" }).getAttribute("href"),
    ).toBe("/jobs/j1")
  })

  it("draws one stacked bar for each day", async () => {
    await mk()
    const b = bars()
    expect(b).toHaveLength(2)
    expect([...b[0].querySelectorAll("i")].map((i) => i.getAttribute("style"))).toEqual([
      "height: 50%;",
      "height: 25%;",
    ])
    expect(b[1].querySelector("i")!.getAttribute("data-series")).toBe("s1")
  })

  it("loads again for another range", async () => {
    const { user } = await mk()
    await user.click(
      within(screen.getByRole("group", { name: "Range" })).getByRole("button", { name: "Today" }),
    )
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/usage?range=today")
  })

  it("shows the error state on the first failure, and Retry loads again", async () => {
    vi.mocked(api).mockRejectedValueOnce(new Error("HTTP 500"))
    const { user } = await mk()
    expect(screen.getByRole("alert").textContent).toContain("HTTP 500")
    await user.click(screen.getByRole("button", { name: "Retry" }))
    await flushPromises()
    expect(screen.queryByRole("alert")).toBeNull()
    expect(screen.getByText("$14.00+")).toBeTruthy()
  })

  it("keeps the data and shows a toast when a reload fails", async () => {
    await mk()
    vi.mocked(api).mockRejectedValueOnce(new Error("boom"))
    await h.live!.refresh()
    await flushPromises()
    expect(screen.getByText("$14.00+")).toBeTruthy()
    expect(toast).toHaveBeenCalledWith("boom", "error")
  })

  it("resets the live state on a range click, so a failure shows the error state", async () => {
    const { user } = await mk()
    vi.mocked(api).mockRejectedValueOnce(new Error("range failed"))
    await user.click(
      within(screen.getByRole("group", { name: "Range" })).getByRole("button", { name: "Today" }),
    )
    await flushPromises()
    expect(h.resets).toBe(1)
    expect(screen.getByRole("alert").textContent).toContain("range failed")
  })

  it("shows the empty text when there are no rows", async () => {
    reply(
      { range: "today", from: "", to: "", days: [] },
      { range: "today", jobs: [], flagged: [] },
      { ...usage, rows: [] },
    )
    const { user } = await mk()
    expect(screen.getByText("No usage in this range.")).toBeTruthy()
    await user.click(btn("Show 30 days"))
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/usage?range=30d")
  })

  it("groups the models after the 5th as Other with six series classes", async () => {
    reply({
      range: "30d",
      from: "2026-11-19",
      to: "2026-11-19",
      days: ["a", "b", "c", "d", "e", "f", "g"].map((m, i) => dayRow(m, 7 - i)),
    })
    const { container } = await mk()
    expect(
      [...container.querySelectorAll("[data-legend]")].map((l) => [
        l.textContent!.trim(),
        l.querySelector("i")!.getAttribute("data-series"),
      ]),
    ).toEqual([
      ["a", "s1"],
      ["b", "s2"],
      ["c", "s3"],
      ["d", "s4"],
      ["e", "s5"],
      ["Other", "s6"],
    ])
    expect(bars()[0].querySelectorAll('i[data-series="s6"]')).toHaveLength(1)
  })

  it("puts the dates on the x-axis and makes each bar a button", async () => {
    const { container } = await mk()
    expect(labels(container)).toEqual(["Nov 19", "Nov 20"])
    const bar = bars()[0]
    expect(bar.tagName).toBe("BUTTON")
    expect(bar.getAttribute("type")).toBe("button")
    expect(bar.getAttribute("aria-label")).toBe("Nov 19: $0.75")
  })

  it("marks a day with a flagged cron run", async () => {
    await mk()
    const b = bars()
    const spike = b[0].querySelector("[data-spike]")!
    expect(spike.tagName.toLowerCase()).toBe("svg")
    expect(spike.classList).toContain("lucide-circle-dollar-sign")
    expect(spike.classList).toContain("text-warning")
    expect(spike.getAttribute("aria-hidden")).toBe("true")
    expect(b[1].querySelector("[data-spike]")).toBeNull()
  })

  it("shows the days as a table", async () => {
    const { container, user } = await mk()
    await user.click(btn("View as table"))
    const t = screen.getByRole("table", { name: "Spend per day" })
    expect(
      within(t)
        .getAllByRole("columnheader")
        .map((x) => x.textContent!.trim()),
    ).toEqual(["Day", "Total", "Tokens in · out", "Top model"])
    expect(
      within(bodyRows(t)[0])
        .getAllByRole("cell")
        .map((x) => x.textContent!.trim()),
    ).toEqual(["Nov 19", "$0.75", "2 · 2", "glm-4.6"])
    expect(container.querySelector('[data-chart="bars"]')).toBeNull()
  })

  it("groups the range All by week above 60 days and by month above 365 days", async () => {
    reply({
      range: "all",
      from: "2026-09-01",
      to: "2026-11-09",
      days: [d("2026-09-01"), d("2026-09-02"), d("2026-11-09")],
    })
    const { container, user } = await mk()
    await user.click(btn("All"))
    await flushPromises()
    expect(labels(container)).toHaveLength(11)
    expect(labels(container).filter(Boolean)).toEqual([
      "Aug 31",
      "Sep 14",
      "Sep 28",
      "Oct 12",
      "Oct 26",
      "Nov 9",
    ])
    reply({
      range: "all",
      from: "2025-01-05",
      to: "2026-02-01",
      days: [d("2025-01-05"), d("2025-01-20"), d("2026-02-01")],
    })
    await user.click(btn("7 days"))
    await user.click(btn("All"))
    await flushPromises()
    expect(labels(container)).toHaveLength(14)
    expect(labels(container).filter(Boolean)).toEqual([
      "Jan 2025",
      "Mar 2025",
      "May 2025",
      "Jul 2025",
      "Sep 2025",
      "Nov 2025",
      "Feb 2026",
    ])
  })

  it("hides the chart and the cron card for This session and shows the title", async () => {
    session.title = "Release prep"
    const { container, user } = await mk()
    await user.click(btn("This session"))
    await flushPromises()
    expect(container.querySelector('[data-chart="bars"]')).toBeNull()
    expect(document.body.textContent).not.toContain("Cron cost by job")
    expect(document.body.textContent).toContain("This session: Release prep")
    session.title = ""
  })

  it("lists the flagged runs and adds a total row to the cron table", async () => {
    await mk()
    expect(screen.getByRole("region", { name: "Flagged runs" }).textContent).toContain(
      "2026-11-19 · $0.9000 · median $0.3000",
    )
    const rows = bodyRows(cronRegion())
    expect(rows[rows.length - 1].textContent).toContain("Total · 1 job")
    expect(rows[rows.length - 1].textContent).toContain("$0.3120")
    const total = rows[rows.length - 1]
    expect(total.querySelector("svg.lucide-circle-dollar-sign")).not.toBeNull()
    expect(within(total).getByText("cost alert").classList).toContain("sr-only")
    expect(total.textContent).toMatch(/cost alert \d/)
  })

  it("shows a deleted job as text", async () => {
    reply(daily, {
      ...cron,
      jobs: [{ job_id: "j9", job_name: "", usd: 0.1, unpriced: false }],
      flagged: [],
    })
    await mk()
    expect(screen.queryAllByRole("link").some((a) => a.getAttribute("href") === "/jobs/j9")).toBe(
      false,
    )
    expect(cronRegion().textContent).toContain("Deleted job")
  })

  it("fills each day from from to to, and shows one bar for Today", async () => {
    reply({ ...daily, from: "2026-11-17", to: "2026-11-21" })
    const { user } = await mk()
    expect(bars().map((b) => b.getAttribute("aria-label"))).toEqual([
      "Nov 17: $0.00",
      "Nov 18: $0.00",
      "Nov 19: $0.75",
      "Nov 20: $1.00",
      "Nov 21: $0.00",
    ])
    await user.click(btn("View as table"))
    expect(bodyRows(screen.getByRole("table", { name: "Spend per day" }))).toHaveLength(5)
    reply({ range: "today", from: "2026-11-20", to: "2026-11-20", days: [d("2026-11-20")] })
    await user.click(btn("View as chart"))
    await user.click(btn("Today"))
    await flushPromises()
    expect(bars()).toHaveLength(1)
  })

  it("spaces the labels by the width of the bar area, not the card", async () => {
    reply({ ...daily, from: "2026-10-21", to: "2026-11-20" })
    ;(globalThis as any).ResizeObserver = class {
      constructor(f: typeof cb) {
        cb = f
      }
      observe() {}
      disconnect() {}
    }
    const spy = vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(function (
      this: Element,
    ) {
      return this.getAttribute("data-chart") === "bars" ? 300 : 0
    })
    try {
      const { container } = await mk()
      cb([{ contentRect: { width: 600 } }])
      await flushPromises()
      expect(shown(container)).toHaveLength(4) // 300 px of bars: step 6, not step 3
    } finally {
      spy.mockRestore()
      delete (globalThis as any).ResizeObserver
    }
  })

  it("shows round ticks for a normal, a small, and a zero max", async () => {
    expect(ticks((await mk()).container)).toEqual(["$1", "$0.50", "$0"])
    reply(one(0.0013))
    expect(ticks((await mk()).container)).toEqual(["$0.002", "$0.001", "$0"])
    reply(one(0))
    expect(ticks((await mk()).container)).toEqual(["$1", "$0.50", "$0"])
  })

  it("spaces the labels by the measured width and keeps two ticks on a short chart", async () => {
    expect("ResizeObserver" in globalThis).toBe(false)
    reply({ ...daily, from: "2026-10-21", to: "2026-11-20" })
    // 31 bars at the default 600 px: step 3. A middle label keeps 1.5 steps from each end,
    // because the first and the last label grow inward by their full width.
    const first = await mk()
    expect(shown(first.container)).toHaveLength(9)
    const at = labels(first.container)
      .map((s, i) => (s ? i : -1))
      .filter((i) => i >= 0)
    expect(at).toEqual([0, 6, 9, 12, 15, 18, 21, 24, 30])
    first.unmount()
    ;(globalThis as any).ResizeObserver = class {
      constructor(f: typeof cb) {
        cb = f
      }
      observe() {}
      disconnect() {}
    }
    const spy = vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(function (
      this: Element,
    ) {
      return this.getAttribute("data-chart") === "bars" ? 120 : 0
    })
    try {
      const w = await mk()
      cb([{ contentRect: { width: 300 } }])
      await flushPromises()
      expect(shown(w.container)).toHaveLength(4) // step 6
      cb([{ contentRect: { width: 0 } }])
      await flushPromises()
      expect(shown(w.container)).toHaveLength(4) // a width of 0 keeps the last width
      expect(ticks(w.container)).toEqual(["$1", "$0"])
    } finally {
      spy.mockRestore()
      delete (globalThis as any).ResizeObserver
    }
  })

  it("opens the tooltip on hover and click, and closes it on Esc and an outside tap", async () => {
    const { user } = await mk()
    await user.hover(bars()[0])
    for (const s of [
      "Nov 19",
      "glm-4.6",
      "$0.5000",
      "deepseek-chat",
      "$0.2500",
      "Total",
      "$0.7500+",
    ])
      expect(screen.getByRole("tooltip").textContent).toContain(s)
    await user.click(bars()[1])
    await user.click(bars()[1])
    expect(screen.getByRole("tooltip").textContent).toContain("Nov 20")
    await user.keyboard("{Escape}")
    expect(screen.queryByRole("tooltip")).toBeNull()
    await user.click(bars()[1])
    await user.click(document.body)
    expect(screen.queryByRole("tooltip")).toBeNull()
  })

  it("shows no cron total when no job ran", async () => {
    reply(daily, { ...cron, jobs: [], flagged: [] })
    await mk()
    expect(screen.queryByText(/Total · 0 jobs/)).toBeNull()
  })

  it("marks an unpriced job cost in the cron table", async () => {
    reply(daily, { ...cron, jobs: [{ ...cron.jobs[0], unpriced: true }] })
    await mk()
    const rows = bodyRows(cronRegion())
    expect(rows[0].textContent).toContain("$0.3120+")
    expect(rows[rows.length - 1].textContent).toContain("$0.3120+")
  })

  it("reloads only on a focus and a reconnect", async () => {
    await mk()
    expect(h.live!.opts?.events).toBeUndefined()
  })

  it("uses no legacy class", async () => {
    const { container } = await mk()
    expect(
      container.querySelector(
        ".page-h, .seg, .grid-4, .tile, .eyebrow, .sbars, .sbar, .axis-x, .axis-y, .lg, .usage-tip, .popover, .section-h, .cron-cost, .flagged, .li, .btn, .s1",
      ),
    ).toBeNull()
  })

  it("shows the cron total in the footer on each page and not in the range", async () => {
    const jobs = Array.from({ length: 25 }, (_, i) => ({
      job_id: `j${i + 1}`,
      job_name: `job-${i + 1}`,
      usd: 0.1,
      unpriced: false,
    }))
    reply(daily, { ...cron, jobs, flagged: [] })
    const { user } = await mk()
    const region = cronRegion()
    expect(within(region).getByText("1–20 of 25")).toBeTruthy()
    expect(within(region).getAllByRole("link")).toHaveLength(20)
    expect(within(region).getByText("Total · 25 jobs")).toBeTruthy()
    expect(region.textContent).toContain("$2.5000")
    const nav = within(region).getByRole("navigation", { name: "Cron cost by job pages" })
    await user.click(within(nav).getByRole("button", { name: "Next Page" }))
    expect(within(region).getByText("21–25 of 25")).toBeTruthy()
    expect(within(region).getAllByRole("link")).toHaveLength(5)
    expect(within(region).getByText("Total · 25 jobs")).toBeTruthy()
  })

  it("hides Cached, Hit, and Tok/s while the model table is narrow", async () => {
    box.width = 800
    await mk()
    expect(modelHeads()).toEqual(["Model", "Provider", "Calls", "In", "Out", "Cost"])
  })

  it("shows every model column while the model table fits", async () => {
    await mk()
    expect(modelHeads()).toEqual([
      "Model",
      "Provider",
      "Calls",
      "In",
      "Cached",
      "Write",
      "Hit",
      "Out",
      "Tok/s",
      "Cost",
    ])
  })

  it("pages the model table with its own stored size", async () => {
    localStorage.setItem("tether.rows.usage-models", "10")
    const many = Array.from({ length: 12 }, (_, i) => ({ ...usage.rows[0], model: `m${i + 1}` }))
    reply(daily, cron, { ...usage, rows: many })
    await mk()
    expect(screen.getByRole("navigation", { name: "Usage by model pages" })).toBeTruthy()
    expect(screen.getByText("1–10 of 12")).toBeTruthy()
  })

  it("shows the cache writes in the Write column", async () => {
    await mk()
    const table = screen.getAllByRole("table")[0]
    const glm = bodyRows(table).find((r) => r.textContent!.includes("glm-4.6"))!
    expect(within(glm).getByText("1.20M")).toBeTruthy()
    const deepseek = bodyRows(table).find((r) => r.textContent!.includes("deepseek-chat"))!
    expect(within(deepseek).getByText("0.00M")).toBeTruthy()
  })
})

it("shows the page title and the Range group in the page header", async () => {
  await mk()
  expect(screen.getByRole("heading", { level: 1, name: "Usage" })).toBeTruthy()
  expect(screen.getByRole("group", { name: "Range" })).toBeTruthy()
})

it("shows the HTTP status of a failed first load", async () => {
  vi.mocked(api).mockRejectedValueOnce(
    Object.assign(new (ApiError as any)("bad gateway"), { status: 502 }),
  )
  await mk()
  const alert = screen.getByRole("alert")
  expect(alert.textContent).toContain("HTTP 502")
})

it("shows the model and the cron sections with their counts", async () => {
  await mk()
  const n = bodyRows(screen.getAllByRole("table")[0]).length
  const models = screen.getByRole("heading", { name: /^Usage by model/ })
  expect(within(models).getByText(String(n))).toBeTruthy()
  const cronHead = within(cronRegion()).getByRole("heading", { name: /^Cron cost by job/ })
  expect(within(cronHead).getByText("1")).toBeTruthy()
})

it("uses lib/format", () => {
  const src = readFileSync(join(import.meta.dirname, "UsagePage.vue"), "utf8")
  expect(src).not.toMatch(/function (usd|when|millions)\(/)
  expect(src).not.toMatch(/shortTime\([^)]*\) \|\| "—"/)
})
