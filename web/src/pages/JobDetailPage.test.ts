import { describe, it, expect, vi, beforeEach } from "vitest"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import { defineComponent, h, onMounted } from "vue"
import { render, screen, within, cleanup } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { flushPromises } from "@vue/test-utils"
import { createRouter, createMemoryHistory } from "vue-router"

vi.mock("../api/client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/client")>()),
  api: vi.fn(),
  runCommand: vi.fn(),
}))
vi.mock("../stores/ui", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../stores/ui")>()),
  toast: vi.fn(),
  confirm: vi.fn(),
}))
import { api, runCommand } from "../api/client"
import { confirm, toast } from "../stores/ui"
import JobDetailPage from "./JobDetailPage.vue"
import { ApiError } from "../api/client"
import { emitEvents } from "../lib/bus"
import { shortTime } from "../lib/time"
import { timeOrDash } from "../lib/format"
const notFound = () =>
  Object.assign(Object.create(ApiError.prototype), {
    status: 404,
    serverText: "No job with this id.",
    message: "No job with this id.",
  })
const hhmm = (iso: string) =>
  new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" })

let mounts = 0
const JobForm = defineComponent({
  name: "JobForm",
  props: ["job"],
  emits: ["saved", "cancel", "dirty"],
  setup(_, { emit }) {
    onMounted(() => mounts++)
    return () =>
      h("button", { type: "button", onClick: () => emit("dirty", true) }, "Make the form dirty")
  },
})
const Blank = { render: () => null }
const run = (id: number) => ({
  id,
  started_at: "2026-11-20T07:00:00Z",
  finished_at: "2026-11-20T07:00:02Z",
  duration_ms: 2100,
  status: "error",
  delivery: "failed",
  output: "HTTP 401",
  delivery_err: "",
  session_id: "cron:j2:1",
  cost_usd: 0.0021,
  cost_known: true,
  cost_flag: false,
})
const detail = {
  job: {
    id: "j2",
    icon: "⚠",
    name: "gh-notify",
    schedule: "0 7 * * 1-5",
    next_run: "0001-01-01T00:00:00Z",
    last_run: "2026-11-20T07:00:00Z",
    last_status: "error",
    fail_streak: 3,
    enabled: true,
    watch: false,
    draft_only: false,
    ok: 4,
    pause_reason: "",
    history_off: false,
    state: "failing",
    cost_7d_usd: 0.0192,
    cost_7d_known: true,
    cost_7d_unpriced: false,
  },
  prompt: "p",
  script: "",
  workdir: "",
  deliver: "telegram:123",
  model: "",
  effort: "low",
  skills: ["github"],
  toolsets: [],
  no_agent: false,
  continuity: false,
  repeat_left: 0,
  last_output: "",
  last_error: "github: HTTP 401: bad credentials",
  watch_output: "",
  watch_limit_hit: false,
  prompt_masked: false,
  deliver_label: "",
  fail_limit: 0,
  last7: [run(1), run(2), run(3), run(4), run(5), run(6), run(7)].map((r, i) => ({
    ...r,
    status: i < 4 ? "ok" : "error",
  })),
  week_ok: 4,
  week_total: 7,
  runs_total: 38,
}

async function mk(path = "/jobs/j2", stubs: Record<string, unknown> = {}) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: "/jobs", name: "jobs", component: Blank },
      { path: "/jobs/:id", name: "job", component: JobDetailPage },
      { path: "/sessions/:id", name: "transcript", component: Blank },
    ],
  })
  await router.push(path)
  const r = render(JobDetailPage, {
    global: { plugins: [router], stubs: { JobForm, ...stubs } },
  })
  await flushPromises()
  return { ...r, router }
}
// Keeps the last props of DetailLayout and draws its slots.
const seenLayout: { props: Record<string, any> | null } = { props: null }
const LayoutSpy = defineComponent({
  name: "DetailLayout",
  props: ["parent", "title", "chip", "facts", "tabs", "menu", "updatedAt", "stale", "tab"],
  emits: ["refresh", "menu", "update:tab"],
  setup(p, { slots }) {
    return () => {
      seenLayout.props = { ...p }
      return h("div", [slots.action?.(), slots.aside?.(), slots.default?.(), slots.after?.()])
    }
  },
})
const apiErr = (status: number, text: string) =>
  Object.assign(Object.create(ApiError.prototype), {
    status,
    serverText: text,
    message: text,
  })
const tab = (name: RegExp) => screen.getByRole("tab", { name })
async function openTab(user: ReturnType<typeof userEvent.setup>, name: RegExp) {
  await user.click(tab(name))
  await flushPromises()
}
async function pick(user: ReturnType<typeof userEvent.setup>, name: string) {
  await user.click(screen.getByRole("button", { name: "More actions" }))
  await user.click(await screen.findByRole("menuitem", { name }))
  await flushPromises()
}
const alertWith = (text: string) =>
  screen.getAllByRole("alert").find((a) => a.textContent!.includes(text))!
const phoneMedia = () => {
  window.matchMedia = ((q: string) => ({
    matches: q.includes("max-width: 599px"),
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as any
}
const outputName = "Output of the run at " + hhmm("2026-11-20T07:00:00Z")

beforeEach(() => {
  mounts = 0
  window.matchMedia = ((q: string) => ({
    matches: false,
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as any
  vi.mocked(api)
    .mockReset()
    .mockImplementation(
      async (_m: string, p: string) => (p === "/api/jobs/j2" ? detail : [run(1), run(2)]) as any,
    )
  vi.mocked(runCommand).mockReset()
  vi.mocked(confirm).mockReset()
})

const withDetail = (extra: object, runs: unknown[] = [run(1)]) =>
  vi
    .mocked(api)
    .mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/jobs/j2" ? { ...detail, ...extra } : runs) as any,
    )

describe("JobDetailPage", () => {
  it("loads the job and the first page of runs", async () => {
    const user = userEvent.setup()
    await mk()
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2")
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2/runs?offset=0&limit=20")
    const failing = alertWith("Failing · 3 in a row.")
    expect(failing.textContent).toContain("github: HTTP 401: bad credentials")
    expect(failing.textContent).not.toContain("⚠")
    expect(failing.querySelector("svg.lucide-triangle-alert")).not.toBeNull()
    expect(screen.getByRole("button", { name: "Pause" })).toBeTruthy()
    const back = screen.getByRole("link", { name: "Jobs" })
    expect(back.getAttribute("href")).toBe("/jobs")
    expect(tab(/Runs/).getAttribute("aria-selected")).toBe("true")
    expect(screen.getByText(/4 of 7 OK · \$0\.0192/)).toBeTruthy()
    expect(screen.getByText("1–20 of 38")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2/runs?offset=20&limit=20")
  })

  it("shows the fail streak with the limit and survives null lists", async () => {
    withDetail({ skills: null, toolsets: null, fail_limit: 5 })
    await mk("/jobs/j2?tab=health")
    expect(screen.getByText(/3 \(pauses at 5\)/)).toBeTruthy()
  })

  it("shows the output of a run", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 })
    await mk()
    await user.click(screen.getAllByRole("button", { name: "Output" })[0])
    const dlg = screen.getByRole("dialog", { name: outputName })
    expect(dlg.querySelector("pre")!.textContent).toBe("HTTP 401")
  })

  it("deletes the job after the confirm of the command", async () => {
    const user = userEvent.setup()
    vi.mocked(runCommand)
      .mockResolvedValueOnce({
        request_id: "r1",
        text: "Delete gh-notify?\nThe run history goes too.",
        buttons: [[{ text: "🗑 Delete", data: "/jobs delete j2 confirm" }]],
        edit: false,
      })
      .mockResolvedValueOnce({
        request_id: "r2",
        text: "🗑 Deleted gh-notify.",
        buttons: [],
        edit: false,
      })
    vi.mocked(confirm).mockResolvedValue(true)
    const { router } = await mk()
    vi.mocked(api).mockImplementation(async (_m: string, p: string) => {
      if (p === "/api/jobs/j2" && vi.mocked(runCommand).mock.calls.length >= 2) throw notFound()
      return (p === "/api/jobs/j2" ? detail : [run(1), run(2)]) as any
    })
    await pick(user, "Delete…")
    expect(runCommand).toHaveBeenNthCalledWith(1, "/jobs delete j2")
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({ title: "Delete gh-notify?", confirmLabel: "🗑 Delete" }),
    )
    expect(runCommand).toHaveBeenNthCalledWith(2, "/jobs delete j2 confirm")
    expect(router.currentRoute.value.name).toBe("jobs")
  })

  it("shows the bad schedule banner", async () => {
    const user = userEvent.setup()
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/jobs/j2"
          ? {
              ...detail,
              job: {
                ...detail.job,
                enabled: false,
                pause_reason: "schedule",
                schedule: "0 9 * * 8",
              },
              last_error: "",
            }
          : []) as any,
    )
    await mk()
    const paused = alertWith("Paused: the schedule")
    expect(paused.textContent).toContain(
      "Paused: the schedule 0 9 * * 8 is not valid. Edit the schedule to resume.",
    )
    expect(paused.textContent).not.toContain("⏸")
    expect(paused.querySelector("svg.lucide-pause")).not.toBeNull()
    expect(screen.getByRole("button", { name: "Resume" })).toBeTruthy()
    await openTab(user, /Health/)
    expect(screen.getByText("The schedule is not valid")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "More actions" }))
    expect(screen.queryByRole("menuitem", { name: "Run now" })).toBeNull()
  })

  it("shows the pause reason of a changed script and of a removed user", async () => {
    const user = userEvent.setup()
    for (const [reason, text] of [
      ["script", "Paused: its script changed after you approved it."],
      ["owner", "Paused: the user who made it is no longer an owner."],
    ]) {
      withDetail({
        last_error: text,
        job: {
          ...detail.job,
          enabled: false,
          fail_streak: 0,
          state: "paused",
          pause_reason: reason,
        },
      })
      await mk()
      const paused = alertWith(text)
      expect(paused.textContent!.trim()).toBe(text)
      expect(paused.textContent).not.toContain("⏸")
      expect(paused.querySelector("svg.lucide-pause")).not.toBeNull()
      expect(screen.queryByText(/Failing/)).toBeNull()
      await openTab(user, /Health/)
      expect(screen.getByText(text, { selector: "dd" })).toBeTruthy()
      expect(screen.getByRole("button", { name: "Resume" })).toBeTruthy()
      cleanup()
    }
  })

  it("keeps the general text for a pause reason that the page does not know", async () => {
    withDetail({
      last_error: "x went wrong",
      job: { ...detail.job, enabled: false, state: "paused", pause_reason: "future" },
    })
    await mk()
    expect(alertWith("x went wrong").textContent).toContain("Failing")
    expect(screen.queryByText(/^Paused:/)).toBeNull()
  })

  it("shows the script of a no-agent job and the deliver label", async () => {
    withDetail({ no_agent: true, script: "disk.sh", deliver_label: "Ops chat" })
    await mk("/jobs/j2?tab=definition")
    const text = screen.getByRole("tabpanel").textContent!
    expect(text).toContain("Script")
    expect(text).toContain("disk.sh")
    expect(text).not.toContain("Prompt")
    expect(text).toContain("Ops chat")
    expect(text).not.toContain("telegram:123")
  })

  it("shows the last output, the watch limit, and the failure pause", async () => {
    withDetail({
      last_output: "3 new issues",
      watch_limit_hit: true,
      job: { ...detail.job, enabled: false, pause_reason: "failures" },
    })
    await mk("/jobs/j2?tab=health")
    expect(screen.getByText("3 new issues")).toBeTruthy()
    expect(screen.getByText("The watch limit is reached.")).toBeTruthy()
    expect(screen.getByText("Paused after 3 failures")).toBeTruthy()
  })

  it("keeps an unknown lead emoji of the model text in the last output", async () => {
    withDetail({ last_output: "🚀 Deployed v1" })
    await mk("/jobs/j2?tab=health")
    expect(screen.getByText("🚀 Deployed v1")).toBeTruthy()
  })

  it("has the Finished and Delivery error columns", async () => {
    await mk()
    const heads = screen.getAllByRole("columnheader").map((t) => t.textContent!.trim())
    expect(heads).toEqual(expect.arrayContaining(["Finished", "Delivery error"]))
  })

  it("opens the output as an expanded card on a phone", async () => {
    const user = userEvent.setup()
    phoneMedia()
    await mk()
    await user.click(screen.getAllByRole("button", { name: "Output" })[0])
    const card = screen.getByRole("region", { name: outputName })
    expect(card.textContent).toContain(outputName)
    const close = within(card).getByRole("button", { name: "Close" })
    expect(close.querySelector("svg.lucide-x")).not.toBeNull()
    expect(close.textContent!.trim()).toBe("")
    await user.click(close)
    expect(screen.queryByRole("region")).toBeNull()
  })

  it("shows the empty runs with Run now, and the history-off text", async () => {
    const user = userEvent.setup()
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/jobs/j2"
          ? {
              ...detail,
              runs_total: 0,
              last7: [],
              job: { ...detail.job, next_run: "2026-11-24T07:00:00Z" },
            }
          : []) as any,
    )
    vi.mocked(runCommand).mockResolvedValue({
      request_id: "r",
      text: "✅ Started.",
      buttons: [],
      edit: false,
    })
    const first = await mk()
    expect(
      screen.getByText(
        "No runs yet. The first run is at " + shortTime("2026-11-24T07:00:00Z") + ".",
      ),
    ).toBeTruthy()
    const runNow = screen.getAllByRole("button", { name: "Run now" })
    await user.click(runNow[runNow.length - 1])
    await flushPromises()
    expect(runCommand).toHaveBeenCalledWith("/jobs run j2")
    first.unmount()
    cleanup()
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/jobs/j2"
          ? { ...detail, job: { ...detail.job, history_off: true } }
          : []) as any,
    )
    await mk()
    expect(screen.getByText("Run history is off (cron.run_history is 0).")).toBeTruthy()
  })

  it("loads again only on the job.run event of this job", async () => {
    await mk()
    vi.mocked(api).mockClear()
    emitEvents([{ name: "job.run", data: { job_id: "j9", status: "ok" } }])
    await flushPromises()
    expect(api).not.toHaveBeenCalled()
    emitEvents([{ name: "job.run", data: { job_id: "j2", status: "ok" } }])
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2")
  })

  it("keeps the open form mounted on a live reload and passes its dirty state", async () => {
    const user = userEvent.setup({ pointerEventsCheck: 0 })
    await mk()
    await pick(user, "Edit")
    await user.click(screen.getByRole("button", { name: "Make the form dirty" }))
    const dlg = screen.getByRole("dialog", { name: "Edit gh-notify" })
    await user.click(within(dlg).getByRole("button", { name: "Close" }))
    expect(screen.getByText("Discard the changes?")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Keep editing" }))
    emitEvents([{ name: "job.run", data: { job_id: "j2", status: "ok" } }])
    await flushPromises()
    expect(mounts).toBe(1)
  })

  it("shows the 7-day cost of the job, the state chip, and a stopped run", async () => {
    withDetail({
      job: { ...detail.job, icon: "" },
      last7: [{ ...run(1), status: "stopped" }, ...detail.last7.slice(1)],
    })
    await mk("/jobs/j2?tab=health")
    expect(screen.getByText(/4 of 7 OK · \$0\.0192/)).toBeTruthy()
    expect(screen.getByRole("heading", { level: 1 }).textContent!.trim()).toBe("gh-notify")
    expect(document.body.textContent).toContain("failing")
    const bars = document.querySelectorAll("[data-bar]")
    expect(bars[bars.length - 1].getAttribute("data-bar")).toBe("stop")
  })

  it("shows a dash for a cost that is not known, and no Pause for a done job", async () => {
    withDetail({ job: { ...detail.job, state: "done", enabled: false, cost_7d_known: false } })
    await mk()
    expect(screen.getByText(/4 of 7 OK · —/)).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Resume" })).toBeNull()
    expect(screen.queryByRole("button", { name: "Pause" })).toBeNull()
  })

  it("shows the Go text of an error, an output, and a delivery error with no lead mark", async () => {
    const user = userEvent.setup()
    withDetail(
      {
        last_error: "⚠ Cron job gh-notify failed: HTTP 401",
        last_output: "⚠️ Cron job gh-notify is paused.",
      },
      [{ ...run(1), delivery_err: "⚠ telegram: chat not found", cost_flag: true }],
    )
    await mk()
    const failing = alertWith("Failing · 3 in a row.")
    expect(failing.textContent).toContain("Cron job gh-notify failed: HTTP 401")
    expect(failing.textContent).not.toContain("⚠")
    const err = screen.getByText("telegram: chat not found")
    expect(err.getAttribute("title")).toBe("telegram: chat not found")
    const row = screen
      .getAllByRole("row")
      .find((r) => r.textContent!.includes("telegram: chat not found"))!
    expect(row.querySelector("svg.lucide-circle-dollar-sign")!.classList).toContain("text-warning")
    expect(within(row).getByText("cost alert").classList).toContain("sr-only")
    expect(row.textContent).not.toContain("💸")
    await openTab(user, /Health/)
    expect(screen.getByText("Cron job gh-notify is paused.")).toBeTruthy()
  })

  it("passes the chip, the facts, the tabs, and the menu to DetailLayout", async () => {
    await mk("/jobs/j2", { DetailLayout: LayoutSpy })
    expect(seenLayout.props).toMatchObject({
      parent: "jobs",
      title: "gh-notify",
      chip: { text: "failing", tone: "warn" },
      tabs: [
        { id: "runs", label: "Runs", count: 38 },
        { id: "health", label: "Health" },
        { id: "definition", label: "Definition" },
      ],
      menu: [
        { label: "Run now", act: "run" },
        { label: "Edit", act: "edit" },
        { label: "Delete…", act: "delete", danger: true },
      ],
    })
    expect(seenLayout.props!.facts).toEqual([
      { label: "Schedule", value: expect.any(String) },
      { label: "Next run", value: timeOrDash("0001-01-01T00:00:00Z") },
      { label: "Last run", value: timeOrDash("2026-11-20T07:00:00Z") + " · error" },
      { label: "This week", value: "4 of 7 OK · $0.0192" },
    ])
    expect(screen.getByRole("button", { name: "Pause" })).toBeTruthy()
  })

  it("shows a waiting job with a neutral chip and a waiting run with no failure color", async () => {
    withDetail(
      { job: { ...detail.job, state: "waiting", last_status: "waiting", fail_streak: 0 } },
      [{ ...run(1), status: "waiting" }],
    )
    await mk("/jobs/j2", { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.chip).toEqual({ text: "waiting", tone: "neutral" })
    const badge = screen.getAllByText("waiting").find((e) => e.dataset.slot === "badge")!
    expect(badge.classList).toContain("bg-secondary")
    expect(badge.classList).not.toContain("bg-destructive")
  })

  it("shows draft only in the facts on the Runs tab", async () => {
    withDetail({ job: { ...detail.job, draft_only: true } })
    await mk("/jobs/j2", { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.facts).toContainEqual({
      label: "Delivery",
      value: "draft only",
      tone: "warn",
    })
    cleanup()
    await mk()
    expect(tab(/Runs/).getAttribute("aria-selected")).toBe("true")
    expect(document.body.textContent).toContain("draft only")
  })

  it("shows Resume, a warn chip, and no Run now for a job with a pause reason", async () => {
    withDetail({
      last_error: "",
      job: { ...detail.job, enabled: false, state: "paused", pause_reason: "script" },
    })
    await mk("/jobs/j2", { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.chip).toEqual({ text: "paused", tone: "warn" })
    expect(seenLayout.props!.menu).toEqual([
      { label: "Edit", act: "edit" },
      { label: "Delete…", act: "delete", danger: true },
    ])
    expect(screen.getByRole("button", { name: "Resume" })).toBeTruthy()
  })

  it("shows a done job with an ok chip and no main action", async () => {
    withDetail({ job: { ...detail.job, state: "done", enabled: false } })
    await mk("/jobs/j2", { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.chip).toEqual({ text: "done", tone: "ok" })
    expect(screen.queryByRole("button", { name: "Pause" })).toBeNull()
    expect(screen.queryByRole("button", { name: "Resume" })).toBeNull()
  })

  it("keeps the selected tab in the tab query", async () => {
    const user = userEvent.setup()
    const { router } = await mk()
    expect(tab(/Runs/).getAttribute("aria-selected")).toBe("true")
    await openTab(user, /Health/)
    expect(router.currentRoute.value.query.tab).toBe("health")
    expect(screen.getByRole("tabpanel").textContent).toContain("Fail streak")
  })

  it("opens the tab of the tab query", async () => {
    await mk("/jobs/j2?tab=definition")
    expect(tab(/Definition/).getAttribute("aria-selected")).toBe("true")
    expect(screen.getByRole("tabpanel").textContent).toContain("Deliver to")
  })

  it("shows the HTTP status of a failed first load, with no request path", async () => {
    vi.mocked(api).mockRejectedValueOnce(apiErr(502, "Bad gateway"))
    await mk()
    const alert = screen.getByRole("alert")
    expect(alert.textContent).toContain("HTTP 502")
    expect(alert.textContent).not.toContain("/api/jobs")
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy()
  })

  it("drops a late reply of an older runs request", async () => {
    const user = userEvent.setup()
    const { container } = await mk()
    let release!: (v: unknown) => void
    vi.mocked(api).mockImplementationOnce(() => new Promise((res) => (release = res)) as any)
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    withDetail({}, [{ ...run(41), duration_ms: 9900 }])
    emitEvents([{ name: "job.run", data: { job_id: "j2", status: "ok" } }])
    await flushPromises()
    release([{ ...run(21), duration_ms: 7700 }])
    await flushPromises()
    expect(container.textContent).toContain("9.9 s")
    expect(container.textContent).not.toContain("7.7 s")
  })

  it("moves to the last page of runs when the total shrinks", async () => {
    const user = userEvent.setup()
    await mk()
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    await flushPromises()
    withDetail({ runs_total: 15 }, [run(1), run(2)])
    vi.mocked(api).mockClear()
    emitEvents([{ name: "job.run", data: { job_id: "j2", status: "ok" } }])
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2/runs?offset=0&limit=20")
    expect(api).not.toHaveBeenCalledWith("GET", "/api/jobs/j2/runs?offset=20&limit=20")
    expect(screen.getByText("1–15 of 15")).toBeTruthy()
    expect(screen.queryByText(/No runs yet/)).toBeNull()
  })

  it("loads the page before when a page of runs comes back empty", async () => {
    const user = userEvent.setup()
    await mk()
    vi.mocked(api).mockImplementation(async (_m: string, p: string) => {
      if (p.includes("/runs?offset=20")) return [] as any
      if (p.includes("/runs?")) return [run(1), run(2)] as any
      return { ...detail, runs_total: 25 } as any
    })
    vi.mocked(api).mockClear()
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2/runs?offset=0&limit=20")
    expect(screen.queryByText("No rows to show.")).toBeNull()
  })

  it("reads the stored size of the runs and keeps a new size", async () => {
    localStorage.setItem("tether.rows.job-runs", "50")
    const user = userEvent.setup()
    await mk()
    expect(api).toHaveBeenCalledWith("GET", "/api/jobs/j2/runs?offset=0&limit=50")
    await user.selectOptions(screen.getByRole("combobox", { name: "Rows per page" }), "10")
    await flushPromises()
    expect(api).toHaveBeenLastCalledWith("GET", "/api/jobs/j2/runs?offset=0&limit=10")
    expect(localStorage.getItem("tether.rows.job-runs")).toBe("10")
  })

  it("shows the error state on the first failure, and Retry loads again", async () => {
    const user = userEvent.setup()
    const answer = vi.mocked(api).getMockImplementation()!
    vi.mocked(api).mockRejectedValueOnce(new Error("HTTP 500"))
    await mk()
    expect(screen.getByRole("alert").textContent).toContain("HTTP 500")
    vi.mocked(api).mockImplementation(answer)
    await user.click(screen.getByRole("button", { name: "Retry" }))
    await flushPromises()
    expect(tab(/Runs/)).toBeTruthy()
  })

  it("keeps the data and shows a toast when a reload fails", async () => {
    await mk()
    vi.mocked(api).mockRejectedValue(new Error("boom"))
    emitEvents([{ name: "job.run", data: { job_id: "j2" } }])
    await flushPromises()
    expect(tab(/Runs/)).toBeTruthy()
    expect(screen.queryByText("boom")).toBeNull()
    expect(toast).toHaveBeenCalledWith("boom", "error")
  })

  it("shows the error state after a passed load when another client deletes the job", async () => {
    await mk()
    vi.mocked(api).mockRejectedValue(notFound())
    emitEvents([{ name: "job.run", data: { job_id: "j2" } }])
    await flushPromises()
    expect(screen.getByRole("alert").textContent).toContain("No job with this id.")
    expect(screen.queryByRole("tab", { name: /Runs/ })).toBeNull()
  })
})

it("casts no table row", () => {
  const src = readFileSync(join(import.meta.dirname, "JobDetailPage.vue"), "utf8")
  expect(src).not.toContain("as unknown as")
})

it("uses lib/format", () => {
  const src = readFileSync(join(import.meta.dirname, "JobDetailPage.vue"), "utf8")
  expect(src).not.toMatch(/function (usd|when)\(/)
  expect(src).not.toMatch(/duration_ms \/ 1000\)\.toFixed\(1\)/)
})
