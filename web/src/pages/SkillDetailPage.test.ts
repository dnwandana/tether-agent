import { readFileSync } from "node:fs"
import { join } from "node:path"
import { describe, it, expect, vi, beforeEach } from "vitest"
import { flushPromises } from "@vue/test-utils"
import { cleanup, render, screen, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { defineComponent, h as hv } from "vue"
import { createRouter, createMemoryHistory } from "vue-router"

const h = vi.hoisted(() => ({
  resets: 0,
  follow: new Map<string, (t: unknown) => void>(),
  live: null as null | {
    load: () => Promise<void>
    refresh: () => Promise<void>
    opts?: { events?: string[]; filter?: (n: string, d: unknown) => boolean }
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
  confirm: vi.fn(),
  isSecure: vi.fn(() => true),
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
        } catch (e) {
          if (passed) toast(friendlyError(e), "error")
          else {
            state.value = "error"
            error.value = friendlyError(e)
            status.value = (e as { status?: number }).status ?? null
          }
        }
      }
      h.live.refresh = refresh
      onMounted(() => void refresh())
      return {
        stale: ref(false),
        updatedAt: ref(null),
        refresh,
        state,
        error,
        status,
        reset: () => {
          h.resets++
          passed = false
          state.value = "loading"
          error.value = ""
        },
      }
    },
    followTask: (id: string, fn: (t: unknown) => void) => {
      h.follow.set(id, fn)
      return () => h.follow.delete(id)
    },
  }
})
import { api, ApiError } from "../api/client"
import { confirm, rememberListQuery, toast, ui } from "../stores/ui"
import SkillDetailPage from "./SkillDetailPage.vue"
import { fullTime, shortTime } from "../lib/time"

const Blank = { render: () => null }
const row = (o: object) => ({
  name: "release-notes",
  description: "Writes the release notes.",
  trust: "community",
  source: "github.com/agentskills/release-notes",
  commit: "8c41d0e",
  pinned: false,
  verdict: "caution",
  required_env: ["GH_TOKEN"],
  check: "",
  update: false,
  actions: ["update", "uninstall"],
  last_read: null,
  kept: false,
  ...o,
})
const view = (o: object = {}, r: object = {}) => ({
  skill: row(r),
  body: "# release-notes\n\n<script>alert(1)</script>",
  body_cut: false,
  cron_jobs: [],
  files: ["SKILL.md", "scripts/notes.sh"],
  ref: "v1.4.0",
  installed_at: "2026-11-02T10:00:00Z",
  updated_at: "2026-11-14T10:00:00Z",
  content_hash: "ab12",
  override: false,
  findings: [
    {
      severity: "medium",
      category: "persistence",
      description: "Writes a cron entry",
      file: "SKILL.md",
      line: 41,
      match: "crontab -l",
      pattern: "cron_persistence",
    },
  ],
  unscanned: ["big.bin"],
  ...o,
})
const task = (o: object) => ({
  id: "t1",
  kind: "skills",
  state: "running",
  text: "",
  subject: "release-notes",
  code: "",
  waiting: false,
  ...o,
})

// Keeps the last props of the stubbed children.
const seen: { note: any; file: any } = { note: null, file: null }
const NoteStub = defineComponent({
  name: "ResultNote",
  props: ["note"],
  setup(p) {
    return () => ((seen.note = p.note), p.note ? hv("div", p.note.text) : null)
  },
})
const FileStub = defineComponent({
  name: "FileViewer",
  props: ["skill", "path", "line"],
  setup(p) {
    return () => ((seen.file = { skill: p.skill, path: p.path, line: p.line }), hv("div"))
  },
})

async function mk(path = "/skills/release-notes", stubs: Record<string, unknown> = {}) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: "/skills", name: "skills", component: Blank },
      { path: "/skills/:name", name: "skill", component: SkillDetailPage },
    ],
  })
  await router.push(path)
  const user = userEvent.setup()
  const r = render(SkillDetailPage, {
    global: {
      plugins: [router],
      stubs: { FileViewer: FileStub, ResultNote: NoteStub, ...stubs },
    },
  })
  await flushPromises()
  return { ...r, router, user }
}
const btn = (name: string) => screen.getByRole("button", { name })
const note = () => seen.note
const bodyRows = () =>
  screen.getAllByRole("row").filter((r) => within(r).queryAllByRole("cell").length > 0)
const tone = (el: HTMLElement) => el.closest("[data-tone]")?.getAttribute("data-tone")
// The h1 of the page. The Markdown of SKILL.md can hold its own h1.
const pageTitle = () =>
  screen.getAllByRole("heading", { level: 1 }).find((x) => !x.closest(".typeset"))!
const text = () => document.body.textContent!.replace(/\s+/g, " ")
const flat = (el: HTMLElement) => el.textContent!.replace(/\s+/g, " ")
const end = async (t: object) => {
  h.follow.get("t1")!(task(t))
  await flushPromises()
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
      return hv("div", [slots.action?.(), slots.aside?.(), slots.default?.(), slots.after?.()])
    }
  },
})
const panel = () => flat(screen.getByRole("tabpanel"))
const openTab = async (user: ReturnType<typeof userEvent.setup>, name: RegExp) => {
  await user.click(screen.getByRole("tab", { name }))
  await flushPromises()
}
const pickMenu = async (user: ReturnType<typeof userEvent.setup>, name: string) => {
  await user.click(btn("More actions"))
  await user.click(await screen.findByRole("menuitem", { name }))
  await flushPromises()
}
const click = async (user: ReturnType<typeof userEvent.setup>, name: string) => {
  await user.click(btn(name))
  await flushPromises()
}

beforeEach(() => {
  seen.note = null
  seen.file = null
  h.follow.clear()
  h.live = null
  ui.trayOpen = false
  window.matchMedia = ((q: string) => ({
    matches: false,
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as any
  vi.mocked(api)
    .mockReset()
    .mockImplementation(async (m: string, p: string) => {
      if (m === "POST") return { task_id: "t1" } as any
      if (p.startsWith("/api/tasks")) return [] as any
      return view() as any
    })
  vi.mocked(confirm).mockReset().mockResolvedValue(true)
  vi.mocked(toast).mockReset()
})

const finding = (severity: string) => ({
  severity,
  category: "c",
  description: "d" + severity,
  file: "SKILL.md",
  line: 3,
  match: "m",
  pattern: "p",
})

describe("SkillDetailPage", () => {
  it("passes the verdict chip, the facts, the tabs, and the menu to DetailLayout", async () => {
    await mk(undefined, { DetailLayout: LayoutSpy })
    expect(seenLayout.props).toMatchObject({
      parent: "skills",
      title: "/release-notes",
      chip: { text: "caution", tone: "warn" },
      tabs: [
        { id: "doc", label: "SKILL.md" },
        { id: "scan", label: "Guard scan", count: 1 },
        { id: "files", label: "Files", count: 2 },
        { id: "source", label: "Source" },
      ],
      menu: [{ label: "Uninstall", act: "uninstall", danger: true }],
    })
    expect(seenLayout.props!.facts).toEqual([
      { label: "Trust", value: "community" },
      { label: "Guard", value: "1 finding · 1 not scanned", tone: "warn" },
      { label: "Run", value: "/release-notes" },
      { label: "Needs", value: "GH_TOKEN" },
      { label: "Used by", value: "no cron jobs" },
      { label: "Last read", value: "Never read" },
    ])
    expect(btn("Update")).toBeTruthy()
  })

  it("shows a dangerous verdict in the chip on each tab", async () => {
    vi.mocked(api).mockResolvedValue(view({}, { verdict: "dangerous" }))
    await mk(undefined, { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.chip).toEqual({ text: "dangerous", tone: "danger" })
    cleanup()
    await mk("/skills/release-notes?tab=source")
    expect(screen.getByRole("tab", { name: /Source/ }).getAttribute("aria-selected")).toBe("true")
    expect(text()).toContain("dangerous")
  })

  it("shows no chip and no Guard scan tab for a builtin skill", async () => {
    vi.mocked(api).mockResolvedValue(
      view({ findings: [] }, { trust: "builtin", source: "", commit: "", actions: ["reset"] }),
    )
    await mk(undefined, { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.chip).toBeUndefined()
    expect(seenLayout.props!.tabs.map((x: { id: string }) => x.id)).toEqual([
      "doc",
      "files",
      "source",
    ])
    expect(seenLayout.props!.menu).toEqual([{ label: "Reset", act: "reset" }])
  })

  it("shows the owner override and the status chips in the facts", async () => {
    vi.mocked(api).mockResolvedValue(
      view({ override: true }, { check: "modified locally", update: true }),
    )
    await mk(undefined, { DetailLayout: LayoutSpy })
    expect(seenLayout.props!.facts).toContainEqual({
      label: "Override",
      value: "Owner override",
      tone: "warn",
    })
    expect(seenLayout.props!.facts).toContainEqual({
      label: "Check",
      value: "update available, modified locally",
      tone: "warn",
    })
  })

  it("takes the menu away and shows Running… while a task runs", async () => {
    const { user } = await mk(undefined, { DetailLayout: LayoutSpy })
    await click(user, "Update")
    expect(seenLayout.props!.menu).toBeUndefined()
    expect(seenLayout.props!.facts).toContainEqual({ label: "Task", value: "Running…" })
  })

  it("keeps the selected tab in the tab query", async () => {
    const { user, router } = await mk()
    expect(screen.getByRole("tab", { name: /SKILL\.md/ }).getAttribute("aria-selected")).toBe(
      "true",
    )
    await openTab(user, /Files/)
    expect(router.currentRoute.value.query.tab).toBe("files")
  })

  it("shows the HTTP status of a failed first load", async () => {
    vi.mocked(api).mockRejectedValueOnce(Object.assign(new Error("Bad gateway"), { status: 502 }))
    await mk()
    const alert = screen.getByRole("alert")
    expect(alert.textContent).toContain("Bad gateway")
    expect(alert.textContent).toContain("HTTP 502")
  })

  it("draws two findings at the same place and marks critical and high as bad", async () => {
    vi.mocked(api).mockResolvedValue(
      view({ findings: [finding("critical"), finding("high"), finding("medium")] }),
    )
    await mk("/skills/release-notes?tab=scan")
    const rows = bodyRows()
    expect(rows).toHaveLength(3)
    const badges = rows.map((r) => {
      const b = r.querySelector<HTMLElement>("[data-tone]")!
      return [b.textContent!.trim(), tone(b) === "bad"]
    })
    expect(badges).toEqual([
      ["critical", true],
      ["high", true],
      ["medium", false],
    ])
  })

  it("shows the error text of a failed task in a result note", async () => {
    const { user } = await mk()
    await click(user, "Update")
    await end({ state: "error", text: "network down" })
    expect(note()).toMatchObject({ title: "/release-notes", kind: "error", text: "network down" })
  })

  it("reloads the detail only at the end of a skills task", async () => {
    await mk()
    expect(h.live!.opts!.events).toEqual(["task"])
    const f = h.live!.opts!.filter!
    expect(f("task", task({ state: "done" }))).toBe(true)
    expect(f("task", task({ state: "running" }))).toBe(false)
    expect(f("task", task({ kind: "backup", state: "done" }))).toBe(false)
  })

  it("opens a support file in the viewer", async () => {
    const { user } = await mk("/skills/release-notes?tab=files")
    await click(user, "scripts/notes.sh")
    expect(seen.file).toEqual({ skill: "release-notes", path: "scripts/notes.sh", line: null })
  })

  it("links a finding to its line and shows its pattern", async () => {
    const { user } = await mk("/skills/release-notes?tab=scan")
    expect(screen.getByText("cron_persistence")).toBeTruthy()
    await click(user, "SKILL.md:41")
    expect(seen.file).toEqual({ skill: "release-notes", path: "SKILL.md", line: 41 })
  })

  it("shows the description, the env, the run line, the override, and the unscanned files", async () => {
    vi.mocked(api).mockImplementation(
      async (m: string, p: string) =>
        (p.startsWith("/api/tasks") ? [] : view({ override: true })) as any,
    )
    await mk("/skills/release-notes?tab=scan")
    expect(text()).toContain("Writes the release notes.")
    expect(text()).toContain("GH_TOKEN")
    expect(text()).toContain("/release-notes")
    expect(text()).toContain("Owner override")
    expect(text()).toContain("Not scanned: big.bin")
  })

  it("offers Update anyway after a caution refusal and posts force", async () => {
    const { user } = await mk()
    await click(user, "Update")
    await end({ state: "error", code: "need_force", text: "caution: 1 finding" })
    expect(note()).toMatchObject({ kind: "warn", text: "caution: 1 finding" })
    await click(user, "Update anyway…")
    expect(confirm).toHaveBeenCalledWith({
      title: "Update /release-notes anyway?",
      body: "The skill guard rated it caution. A confirm card follows in Waiting.",
      confirmLabel: "Update anyway",
      danger: true,
    })
    expect(api).toHaveBeenCalledWith("POST", "/api/skills/release-notes/update", { force: true })
  })

  it("opens the terminal panel after a dangerous refusal", async () => {
    const { user } = await mk()
    await click(user, "Update")
    await end({ state: "error", code: "need_override", text: "dangerous: 2 findings" })
    expect(text()).toContain("tether skills update release-notes")
    expect(text()).toContain("The terminal asks you to type the name of the skill.")
    expect(text()).not.toContain("--force")
  })

  it("disables the actions while a task runs and tells the owner to answer the card", async () => {
    const { user } = await mk()
    await click(user, "Update")
    expect((btn("Update") as HTMLButtonElement).disabled).toBe(true)
    expect(text()).toContain("Running…")
    await end({ waiting: true })
    expect(screen.getByText("Answer the card in Waiting.")).toBeTruthy()
    await click(user, "Open Waiting")
    expect(ui.trayOpen).toBe(true)
    await end({ state: "done", text: "" })
    expect(toast).toHaveBeenCalledWith("Updated /release-notes. It loads in new sessions.", "ok")
  })

  it("asks one confirm before an uninstall and says Not removed. after No on the card", async () => {
    const { user, router } = await mk()
    await pickMenu(user, "Uninstall")
    await vi.waitFor(() => expect(h.follow.has("t1")).toBe(true))
    expect(confirm).toHaveBeenCalledWith({
      title: "Remove /release-notes?",
      body: "A confirm card follows in Waiting.",
      confirmLabel: "Remove",
      danger: true,
    })
    await end({ state: "error", text: "Remove /x?\nCancelled.\ncancelled" })
    expect(toast).toHaveBeenCalledWith("Not removed.", "info")
    expect(router.currentRoute.value.name).toBe("skill")
  })

  it("stops following a task when the page unmounts", async () => {
    const { user, unmount } = await mk()
    await user.click(btn("Update"))
    await vi.waitFor(() => expect(h.follow.has("t1")).toBe(true))
    unmount()
    expect(h.follow.has("t1")).toBe(false)
  })

  it("stops a follow that starts after the page unmounts", async () => {
    const { user, unmount } = await mk()
    let post!: (v: unknown) => void
    vi.mocked(api).mockImplementationOnce(() => new Promise((r) => (post = r)) as never)
    await click(user, "Update")
    unmount()
    post({ task_id: "t1" })
    await flushPromises()
    expect(h.follow.has("t1")).toBe(false)
  })

  it("keeps the shown skill when a reload fails", async () => {
    await mk()
    vi.mocked(api).mockRejectedValueOnce(new Error("The gateway did not answer."))
    await h.live!.refresh()
    await flushPromises()
    expect(pageTitle().textContent).toBe("/release-notes")
    expect(screen.queryByText("The gateway did not answer.")).toBeNull()
    expect(toast).toHaveBeenCalledWith("The gateway did not answer.", "error")
  })

  it("shows the error state on the first failure, and Retry loads again", async () => {
    vi.mocked(api).mockRejectedValueOnce(new Error("HTTP 500"))
    const { user } = await mk()
    expect(screen.getByRole("alert").textContent).toContain("HTTP 500")
    await user.click(screen.getByRole("button", { name: "Retry" }))
    await flushPromises()
    expect(pageTitle().textContent).toBe("/release-notes")
  })

  it("keeps the data and shows a toast when a reload fails", async () => {
    await mk()
    vi.mocked(api).mockRejectedValueOnce(new Error("boom"))
    await h.live!.refresh()
    await flushPromises()
    expect(pageTitle().textContent).toBe("/release-notes")
  })

  it("shows the error state for a 404 after a passed load", async () => {
    await mk()
    const gone = Object.assign(new (ApiError as any)("gone"), { status: 404 })
    vi.mocked(api).mockRejectedValueOnce(gone)
    await h.live!.refresh()
    await flushPromises()
    expect(screen.getByRole("alert")).toBeTruthy()
  })

  it("goes back to Skills after an uninstall", async () => {
    const { user, router } = await mk()
    await pickMenu(user, "Uninstall")
    await end({ state: "done", text: "Removed." })
    await flushPromises()
    expect(router.currentRoute.value.name).toBe("skills")
  })

  it("goes back to the remembered Skills list after an uninstall", async () => {
    rememberListQuery("skills", { tab: "catalog", page: "2" })
    const { user, router } = await mk()
    await pickMenu(user, "Uninstall")
    await end({ state: "done", text: "Removed." })
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ tab: "catalog", page: "2" })
    rememberListQuery("skills", {})
  })

  it("shows the lost text when the gateway restarted", async () => {
    const { user } = await mk()
    await click(user, "Update")
    await end({ state: "lost" })
    expect(note()).toMatchObject({
      kind: "error",
      text: "The gateway restarted. The result of the task is lost.",
    })
  })

  it("shows SKILL.md as safe Markdown, the lock data, and the findings", async () => {
    const { container, user } = await mk()
    expect(api).toHaveBeenCalledWith("GET", "/api/skills/release-notes")
    expect(container.querySelector(".typeset")).not.toBeNull()
    expect(container.querySelector(".typeset script")).toBeNull()
    expect(text()).toContain("1 finding · 1 not scanned")
    expect(btn("Update")).toBeTruthy()
    await openTab(user, /Source/)
    expect(text()).toContain("8c41d0e")
    await openTab(user, /Guard scan/)
    expect(text()).toContain("SKILL.md:41")
    await openTab(user, /Files/)
    expect(text()).toContain("scripts/notes.sh")
  })

  it("shows no scan for a builtin skill", async () => {
    vi.mocked(api).mockResolvedValue(
      view(
        { findings: [], ref: "", installed_at: "", updated_at: "", content_hash: "" },
        { trust: "builtin", source: "", commit: "", actions: ["reset"] },
      ),
    )
    await mk("/skills/release-notes?tab=source")
    expect(screen.queryByRole("tab", { name: /Guard scan/ })).toBeNull()
    expect(screen.getByText("Not installed from a source.")).toBeTruthy()
    expect(screen.queryByRole("button", { name: "Update" })).toBeNull()
  })

  it("shows the install date in the shared short format", async () => {
    const { container } = await mk("/skills/release-notes?tab=source")
    const dd = container.querySelector('[data-test="installed-at"]')!
    expect(dd.textContent!.trim()).toBe(shortTime("2026-11-02T10:00:00Z"))
    const span = dd.querySelector("span")!
    expect(span.getAttribute("title")).toBe(fullTime("2026-11-02T10:00:00Z"))
    expect(span.classList.contains("whitespace-nowrap")).toBe(true)
    const upd = container.querySelector('[data-test="updated-at"] span')!
    expect(upd.classList.contains("whitespace-nowrap")).toBe(true)
  })

  it("shows a dash for an empty install date", async () => {
    vi.mocked(api).mockResolvedValue(view({ installed_at: "", updated_at: "" }) as any)
    const { container } = await mk("/skills/release-notes?tab=source")
    expect(container.querySelector('[data-test="installed-at"]')!.textContent!.trim()).toBe("—")
  })

  it("uses no legacy class", async () => {
    const { container } = await mk()
    expect(
      container.querySelector(
        ".page-h, .back, .chip, .btn, .li, .grid-2, .card-h, .kv, .md, .section-h, .mono, .c-3",
      ),
    ).toBeNull()
  })

  it("renders SKILL.md as a document with no break for a soft line break", async () => {
    vi.mocked(api).mockResolvedValue(view({ body: "line one\nline two" }))
    const { container } = await mk()
    expect(container.querySelector(".typeset br")).toBeNull()
    expect(container.querySelector(".typeset")!.textContent).toContain("line one")
    expect(text()).not.toContain("The text is cut at 256 KiB.")
  })

  it("says that a long SKILL.md is cut", async () => {
    vi.mocked(api).mockResolvedValue(view({ body_cut: true }))
    await mk()
    expect(panel()).toContain("The text is cut at 256 KiB. Open SKILL.md in Files to read it all.")
  })

  it("shows one tab for each card group", async () => {
    await mk()
    expect(screen.getAllByRole("tab")).toHaveLength(4)
    for (const n of [/SKILL\.md/, /Guard scan/, /Files/, /Source/])
      expect(screen.getByRole("tab", { name: n })).toBeTruthy()
  })

  it("lists the cron jobs that use the skill", async () => {
    vi.mocked(api).mockResolvedValue(view({ cron_jobs: ['"nightly" (j_12)'] }))
    await mk()
    expect(text()).toContain('"nightly" (j_12)')
  })

  it("says no cron jobs for an empty list", async () => {
    await mk()
    expect(text()).toContain("no cron jobs")
  })

  it("says unknown when the server cannot read the cron jobs", async () => {
    vi.mocked(api).mockResolvedValue(view({ cron_jobs: null }))
    await mk()
    expect(text()).toContain("unknown")
  })

  it("puts the flagged files first with their finding count", async () => {
    vi.mocked(api).mockResolvedValue(
      view({
        files: ["SKILL.md", "a.md", "scripts/z.sh"],
        findings: [
          { ...finding("high"), file: "scripts/z.sh" },
          { ...finding("medium"), file: "scripts/z.sh" },
        ],
      }),
    )
    await mk("/skills/release-notes?tab=files")
    const files = screen.getByRole("tabpanel")
    expect(screen.getByRole("tab", { name: /Files/ }).textContent).toContain("3")
    expect(
      within(files)
        .getAllByRole("button")
        .map((b) => b.textContent!.trim()),
    ).toEqual(["scripts/z.sh", "a.md", "SKILL.md"])
    const count = within(files).getByText("2")
    expect(tone(count)).toBe("bad")
    expect(count.getAttribute("title")).toBe("2 findings")
  })

  it("shows 8 files and then Show all", async () => {
    const ten = Array.from({ length: 10 }, (_, i) => `f${i}.md`)
    vi.mocked(api).mockResolvedValue(view({ files: ten, findings: [] }))
    const { user } = await mk("/skills/release-notes?tab=files")
    const files = screen.getByRole("tabpanel")
    const fileButtons = () =>
      within(files)
        .queryAllByRole("button")
        .filter((b) => b.textContent!.trim().endsWith(".md"))
    expect(fileButtons()).toHaveLength(8)
    await user.click(within(files).getByRole("button", { name: "Show all 10" }))
    await flushPromises()
    expect(fileButtons()).toHaveLength(10)
  })

  it("shows the finding count on each flagged file after Show all", async () => {
    const ten = Array.from({ length: 10 }, (_, i) => `f${i}.md`)
    vi.mocked(api).mockResolvedValue(
      view({ files: ten, findings: ten.map((f) => ({ ...finding("high"), file: f })) }),
    )
    const { user } = await mk("/skills/release-notes?tab=files")
    const files = screen.getByRole("tabpanel")
    await user.click(within(files).getByRole("button", { name: "Show all 10" }))
    await flushPromises()
    expect(within(files).getAllByTitle("1 finding")).toHaveLength(10)
  })

  it("counts the findings of each severity and scrolls to the findings", async () => {
    vi.mocked(api).mockResolvedValue(
      view({
        findings: [finding("critical"), finding("high"), finding("high"), finding("medium")],
      }),
    )
    // web/vitest.setup.ts gives jsdom a scrollIntoView stub. The spy wraps it.
    const scroll = vi.spyOn(Element.prototype, "scrollIntoView")
    try {
      const { user, router } = await mk()
      expect(text()).toContain("4 findings · 1 not scanned")
      const findingsLink = btn("See the findings")
      expect(findingsLink.querySelector("svg.lucide-arrow-down")).not.toBeNull()
      await user.click(findingsLink)
      await flushPromises()
      expect(router.currentRoute.value.query.tab).toBe("scan")
      expect(panel()).toContain("1 critical, 2 high, 1 medium")
      expect(scroll.mock.contexts).toContain(document.getElementById("skill-findings"))
    } finally {
      scroll.mockRestore()
    }
  })

  it("shows No findings and no findings table for a clean skill", async () => {
    vi.mocked(api).mockResolvedValue(view({ findings: [], unscanned: [] }))
    await mk("/skills/release-notes?tab=scan")
    expect(panel()).toContain("No findings.")
    expect(screen.queryByRole("button", { name: "See the findings" })).toBeNull()
    expect(screen.queryByRole("table")).toBeNull()
  })

  it("pages the findings table", async () => {
    vi.mocked(api).mockResolvedValue(
      view({ findings: Array.from({ length: 11 }, () => finding("medium")) }),
    )
    await mk("/skills/release-notes?tab=scan")
    expect(screen.getByRole("navigation", { name: "Guard findings pages" })).toBeTruthy()
  })

  it("links back to the skill list with its last query", async () => {
    rememberListQuery("skills", { tab: "catalog", page: "2" })
    try {
      await mk()
      const back = screen.getByRole("link", { name: "Skills" })
      expect(back.getAttribute("href")).toBe("/skills?tab=catalog&page=2")
    } finally {
      rememberListQuery("skills", {})
    }
  })

  it("shows the last read time", async () => {
    await mk()
    screen.getByText("Never read")
  })
  it("keeps a skill with the switch", async () => {
    vi.mocked(api).mockImplementation(async (m: string, p: string) => {
      if (m === "POST") return { task_id: "t1" } as any
      if (p.startsWith("/api/tasks")) return [] as any
      return view({}, { source: "", actions: [], kept: false, name: "demo" }) as any
    })
    const { user } = await mk()
    await user.click(screen.getByRole("switch", { name: "Keep this skill" }))
    await flushPromises()
    expect(api).toHaveBeenCalledWith("POST", "/api/skills/release-notes/keep")
    await end({ state: "done" })
    expect(toast).toHaveBeenCalledWith("Kept /release-notes. The curator never archives it.", "ok")
  })
  it("unkeeps a kept skill", async () => {
    vi.mocked(api).mockImplementation(async (m: string, p: string) => {
      if (m === "POST") return { task_id: "t1" } as any
      if (p.startsWith("/api/tasks")) return [] as any
      return view({}, { source: "", actions: [], kept: true }) as any
    })
    const { user } = await mk()
    const sw = screen.getByRole("switch", { name: "Keep this skill" })
    expect(sw.getAttribute("aria-checked")).toBe("true")
    await user.click(sw)
    await flushPromises()
    expect(api).toHaveBeenCalledWith("POST", "/api/skills/release-notes/unkeep")
  })
  it("shows no keep switch for a hub or a bundled skill", async () => {
    await mk()
    expect(screen.queryByRole("switch", { name: "Keep this skill" })).toBeNull()
  })
  it("shows no keep switch for a bundled skill", async () => {
    vi.mocked(api).mockImplementation(async (m: string, p: string) => {
      if (p.startsWith("/api/tasks")) return [] as any
      return view({}, { source: "", actions: ["reset"] }) as any
    })
    await mk()
    expect(screen.queryByRole("switch", { name: "Keep this skill" })).toBeNull()
  })
})

it("casts no table row", () => {
  const src = readFileSync(join(import.meta.dirname, "SkillDetailPage.vue"), "utf8")
  expect(src).not.toContain("as unknown as")
})

it("uses lib/format", () => {
  const src = readFileSync(join(import.meta.dirname, "SkillDetailPage.vue"), "utf8")
  expect(src).not.toMatch(/function (usd|when)\(/)
})
