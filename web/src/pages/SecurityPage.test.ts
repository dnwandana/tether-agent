import { describe, it, expect, vi, beforeEach } from "vitest"
import { flushPromises } from "@vue/test-utils"
import { render, screen, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { defineComponent, h as hv } from "vue"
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
import { api, runCommand, ApiError } from "../api/client"
import { confirm, toast, ui } from "../stores/ui"
import { emitEvents } from "../lib/bus"
import SecurityPage from "./SecurityPage.vue"

const view = {
  mode: "guarded",
  mode_default: false,
  chat_mode: "guarded",
  modes: [
    {
      scope: "dashboard",
      mode: "guarded",
      set_at: "0001-01-01T00:00:00Z",
      scope_label: "Dashboard",
    },
    {
      scope: "telegram:-100:7",
      mode: "read-only",
      set_at: "2026-11-12T10:00:00Z",
      scope_label: "Telegram › Ops › topic 7",
    },
  ],
  log_scopes: ["dashboard", "telegram:-100:7"],
  log_scope_labels: { dashboard: "Dashboard", "telegram:-100:7": "Telegram › Ops › topic 7" },
  grants: [
    {
      rule: "git push",
      description: "Push to a remote",
      preview: "git push origin main",
      workdir: "~/projects/ledger",
      via: "make",
      programs: ["git"],
      server: "",
      tool_name: "",
      created: "2026-11-15T10:00:00Z",
      remove: "/approvals remove 1 a1b2c3d4",
    },
  ],
  remove_all: "/approvals remove all f00dbabe",
  grants_off: true,
  grants_off_cause: "bad row 7",
  secrets: [
    {
      name: "GITHUB_TOKEN",
      state: "set",
      commands: ["gh"],
      failed_at: "0001-01-01T00:00:00Z",
      pins: [{ path: "/usr/bin/gh", sha256: "ab12" }],
      set: "/secrets set GITHUB_TOKEN",
      unpin: "/secrets unpin GITHUB_TOKEN",
    },
    {
      name: "PYPI_TOKEN",
      state: "not set",
      commands: ["twine upload"],
      failed_at: "0001-01-01T00:00:00Z",
      pins: [],
      set: "/secrets set PYPI_TOKEN",
      unpin: "/secrets unpin PYPI_TOKEN",
    },
  ],
  process_mode: "smart",
  cron_mode: "deny",
  fixed: {
    protected_paths: ["~/.ssh/", "~/.tether/state.db"],
    human_only: ["password change"],
    mcp_classes: { gmail: { send: 2, read: 5 }, slack: { send: 1 } },
    acp_presets: [],
    acp_workdirs: [],
    toolsets: { telegram: ["all"] },
  },
}
const logPage = {
  total: 412,
  rows: [
    {
      at: "2026-11-20T14:05:00Z",
      scope: "Dashboard",
      kind: "chat",
      tool: "terminal",
      rule: "recursive delete",
      class: "",
      decision: "allowed",
      source: "owner",
      answer: "once",
      preview: "rm -rf build/",
    },
    {
      at: "2026-11-20T13:21:00Z",
      scope: "Telegram › DM",
      kind: "chat",
      tool: "mcp_gmail.send_message",
      rule: "mcp send",
      class: "send",
      decision: "denied",
      source: "owner",
      answer: "deny",
      preview: "to: x",
    },
  ],
}

const card = (kind: string) => ({
  id: "c",
  kind,
  header: "",
  preview: "",
  session_id: "",
  at: "",
})

// Keeps the last props of the stubbed children, so the tests can check them.
const seen: { note: any; log: any; rules: any } = { note: null, log: null, rules: null }
const NoteStub = defineComponent({
  name: "ResultNote",
  props: ["note"],
  setup(p) {
    return () => {
      seen.note = p.note
      return p.note ? hv("div", p.note.text) : null
    }
  },
})
const LogStub = defineComponent({
  name: "ApprovalLog",
  props: ["scopes", "scopeLabels"],
  setup(p) {
    return () => ((seen.log = { ...p }), hv("div", "approval log"))
  },
})
const RulesStub = defineComponent({
  name: "RulesTab",
  props: ["fixed", "processMode", "chatMode", "cronMode"],
  setup(p) {
    return () => ((seen.rules = { ...p }), hv("div", "rules tab"))
  },
})

async function mk(path = "/security", stubs: Record<string, unknown> = {}) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [{ path: "/security", name: "security", component: SecurityPage }],
  })
  await router.push(path)
  const r = render(SecurityPage, {
    global: { plugins: [router], stubs: { DevicesTable: true, ResultNote: NoteStub, ...stubs } },
  })
  await flushPromises()
  return { ...r, router, user: userEvent.setup() }
}
const tab = async (user: any, label: string) => {
  await user.click(screen.getAllByRole("tab").find((t) => t.textContent!.startsWith(label))!)
  await flushPromises()
}
const btn = (name: string) => screen.getByRole("button", { name })
// The body rows of all tables: a header row has no cell.
const bodyRows = () =>
  screen.getAllByRole("row").filter((r) => within(r).queryAllByRole("cell").length > 0)
const reply = (text: string, buttons: any[][] = []) => ({
  request_id: "r",
  text,
  buttons,
  edit: false,
})

beforeEach(() => {
  window.matchMedia = ((q: string) => ({
    matches: false,
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as any
  vi.mocked(api)
    .mockReset()
    .mockImplementation(
      async (_m: string, p: string) => (p === "/api/security" ? view : logPage) as any,
    )
  vi.mocked(runCommand).mockReset().mockResolvedValue(reply("Done."))
  vi.mocked(confirm).mockReset().mockResolvedValue(true)
  ui.trayOpen = false
  seen.note = seen.log = seen.rules = null
})

// Serves a view with the default auto for the dashboard scope.
const serveDefaultAuto = () =>
  vi
    .mocked(api)
    .mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/security"
          ? { ...view, mode: "auto", mode_default: true, chat_mode: "auto" }
          : logPage) as any,
    )

// Finds a paragraph by its text. The text can have a space at the edges.
const line = (t: string) =>
  screen.getByText((_, el) => el?.tagName === "P" && el.textContent?.trim() === t)
// The rows of the grant list that the paging test made.
const ruleRows = () => bodyRows().filter((r) => r.textContent!.includes("rule "))
// Returns the pager of the Always answers.
const grantPager = () => within(screen.getByRole("navigation", { name: "Always answers pages" }))

// Returns the mode cell of the row that holds the text.
const modeCell = (text: string) =>
  within(bodyRows().find((r) => r.textContent!.includes(text))!).getAllByRole("cell")[1]

describe("SecurityPage", () => {
  it("shows the text default next to the toggle group when no command set the mode", async () => {
    serveDefaultAuto()
    await mk()
    const dash = bodyRows().find((r) => r.textContent!.includes("this dashboard"))!
    expect(within(dash).getByText("default")).toBeTruthy()
  })

  it("shows no default text when a command set the mode", async () => {
    await mk()
    const dash = bodyRows().find((r) => r.textContent!.includes("this dashboard"))!
    expect(within(dash).queryByText("default")).toBeNull()
  })

  it("explains the default of a private chat and a group under the Modes table", async () => {
    serveDefaultAuto()
    await mk()
    line("A private chat with no stored mode is auto. A group with no stored mode is guarded.")
  })

  it("shows the Chat mode line between the Process mode line and the Cron mode line", async () => {
    serveDefaultAuto()
    await mk()
    const process = line("Process mode: smart")
    const chat = line("Chat mode: auto")
    const cron = line("Cron mode: deny")
    expect(process.nextElementSibling).toBe(chat)
    expect(chat.nextElementSibling).toBe(cron)
  })

  it("shows one line for each fixed mode and links to the Rules tab", async () => {
    const { user } = await mk("/security", { RulesTab: RulesStub })
    const first = line("Process mode: smart")
    line("Cron mode: deny")
    // The modes table and the fixed-modes card share one parent element.
    expect(first.closest("[data-slot=card]")!.parentElement!.querySelector("table")).not.toBeNull()
    await user.click(btn("What each mode does"))
    await flushPromises()
    expect(screen.getByRole("tab", { name: "Rules", selected: true })).toBeTruthy()
    expect(screen.getByText("rules tab")).toBeTruthy()
  })

  it("isolates the scope label of a mode in bdi", async () => {
    await mk()
    const bdi = screen.getByText("Telegram › Ops › topic 7")
    expect(bdi.tagName).toBe("BDI")
    expect(bdi.getAttribute("title")).toBe("Telegram › Ops › topic 7")
  })

  it("draws one row for each server and class", async () => {
    await mk("/security?tab=rules")
    expect(document.body.textContent).toContain("gmail")
    expect(document.body.textContent).toContain("slack")
    const rows = bodyRows().filter(
      (r) => /gmail|slack/.test(r.textContent!) && /send|read/.test(r.textContent!),
    )
    expect(rows).toHaveLength(3)
  })

  it("promises no check in the confirm of Auto when approvals.mode is off", async () => {
    vi.mocked(api).mockResolvedValue({ ...view, process_mode: "off" })
    const { user } = await mk()
    await user.click(btn("Auto"))
    await flushPromises()
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({
        body:
          "Now: Guarded.\n" +
          "Commands run with no question and no check in this scope, because approvals.mode is off. Hardline and human-only rules still apply.\n" +
          "A script can then add a dashboard session.",
      }),
    )
  })

  it("sets Auto through the confirm of the page and sends /mode auto confirm", async () => {
    const { user } = await mk()
    expect(document.body.textContent).toContain("View only. Send /mode in that chat.")
    expect(document.body.textContent).toContain("Telegram › Ops › topic 7")
    const group = screen.getByRole("group", { name: "Mode of the Dashboard" })
    expect(within(group).getAllByRole("button")).toHaveLength(3)
    await user.click(btn("Auto"))
    await flushPromises()
    expect(confirm).toHaveBeenCalledWith(
      expect.objectContaining({
        title: "Set Auto for the Dashboard?",
        body:
          "Now: Guarded.\n" +
          "Commands run with no question in this scope. A check model blocks a dangerous command that you did not ask for. A change of the config, the database, the secrets, or a program start still asks. Human-only rules still apply.\n" +
          "A script can then add a dashboard session.",
        confirmLabel: "Set Auto",
        danger: true,
      }),
    )
    expect(runCommand).toHaveBeenCalledTimes(1)
    expect(runCommand).toHaveBeenCalledWith("/mode auto confirm")
  })

  it("shows the stored auto mode as pressed, with the label Auto in the table", async () => {
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/security" ? { ...view, mode: "auto", mode_default: false } : logPage) as any,
    )
    await mk()
    expect(btn("Auto").getAttribute("aria-pressed")).toBe("true")
    expect(modeCell("this dashboard").textContent!.trim()).toBe("Auto")
    expect(modeCell("this dashboard").querySelector("svg.lucide-zap")).not.toBeNull()
    expect(document.body.textContent).not.toContain("Full")
  })

  it("shows the mode of each scope with its icon and no mark", async () => {
    await mk()
    expect(modeCell("this dashboard").textContent!.trim()).toBe("Guarded")
    expect(modeCell("this dashboard").querySelector("svg.lucide-shield")).not.toBeNull()
    expect(modeCell("Telegram › Ops › topic 7").textContent).toContain("Read-only")
    expect(modeCell("Telegram › Ops › topic 7").querySelector("svg.lucide-eye")).not.toBeNull()
    const group = screen.getByRole("group", { name: "Mode of the Dashboard" })
    expect(
      within(group)
        .getAllByRole("button")
        .map((b) => b.textContent!.trim()),
    ).toEqual(["Read-only", "Guarded", "Auto"])
    expect(group.querySelector("svg")).toBeNull()
    expect(document.body.textContent).not.toMatch(/[👁🛡⚡]/u)
  })

  it("names the Always answers with no mark", async () => {
    await mk("/security?tab=grants")
    expect(document.body.textContent).toContain(
      "“Always” answers. Session answers live in memory and are not listed.",
    )
    expect(document.body.textContent).not.toContain("✅")
  })

  it("sends nothing when the owner cancels the Auto confirm", async () => {
    vi.mocked(confirm).mockResolvedValue(false)
    const { user } = await mk()
    await user.click(btn("Auto"))
    await flushPromises()
    expect(runCommand).not.toHaveBeenCalled()
    expect(btn("Auto").getAttribute("aria-pressed")).toBe("false")
  })

  it("removes grants with the codes of the list and shows the damaged store", async () => {
    const { user } = await mk("/security?tab=grants")
    expect(screen.getByRole("alert").textContent!.replace(/\s+/g, " ").trim()).toBe(
      "Saved answers are off, because the answer store is damaged: bad row 7. Restart the gateway after you repair it.",
    )
    expect(document.body.textContent).toContain("Push to a remote")
    await user.click(btn("Remove"))
    await flushPromises()
    expect(runCommand).toHaveBeenCalledWith("/approvals remove 1 a1b2c3d4")
    await user.click(btn("Remove all…"))
    await flushPromises()
    expect(runCommand).toHaveBeenLastCalledWith("/approvals remove all f00dbabe")
  })

  it("mounts the approval log with the log scopes", async () => {
    await mk("/security?tab=log", { ApprovalLog: LogStub })
    expect(screen.getByText("approval log")).toBeTruthy()
    expect(seen.log.scopes).toEqual(["dashboard", "telegram:-100:7"])
    expect(seen.log.scopeLabels).toEqual({
      dashboard: "Dashboard",
      "telegram:-100:7": "Telegram › Ops › topic 7",
    })
  })

  it("unpins one program by its path from the Secrets tab", async () => {
    const { user } = await mk("/security?tab=secrets")
    const unpin = screen.getAllByRole("button", { name: "Unpin" })
    expect(unpin).toHaveLength(1)
    await user.click(unpin[0])
    await flushPromises()
    expect(runCommand).toHaveBeenLastCalledWith("/secrets unpin GITHUB_TOKEN /usr/bin/gh")
    expect(api).toHaveBeenLastCalledWith("GET", "/api/security")
  })

  it("passes the modes and the fixed rules to the Rules tab", async () => {
    await mk("/security?tab=rules", { RulesTab: RulesStub })
    expect(seen.rules.processMode).toBe("smart")
    expect(seen.rules.chatMode).toBe("guarded")
    expect(seen.rules.cronMode).toBe("deny")
  })

  it("shows the mode reply in a result note", async () => {
    vi.mocked(runCommand).mockResolvedValueOnce(reply("🧭 **Mode of this topic: read-only**"))
    const { user } = await mk()
    await user.click(btn("Read-only"))
    await flushPromises()
    expect(runCommand).toHaveBeenCalledWith("/mode read-only")
    expect(seen.note.text).toBe("🧭 **Mode of this topic: read-only**")
    expect(seen.note.kind).toBe("info")
  })

  it("names the tab Always answers and pages the grants", async () => {
    const many = Array.from({ length: 25 }, (_, i) => ({
      ...view.grants[0],
      rule: "rule " + i,
      remove: `/approvals remove ${i + 1} a1b2c3d4`,
    }))
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/security" ? { ...view, grants: many } : logPage) as any,
    )
    const { user } = await mk()
    await tab(user, "Always answers")
    expect(ruleRows()).toHaveLength(20)
    await user.click(grantPager().getByRole("button", { name: "Next Page" }))
    await flushPromises()
    expect(ruleRows()).toHaveLength(5)
  })

  it("shows the count of the grants on the tab", async () => {
    await mk()
    expect(within(screen.getAllByRole("tab")[1]).getByText(String(view.grants.length))).toBeTruthy()
  })

  it("goes back to the last page when a Remove empties the page", async () => {
    let rows = Array.from({ length: 21 }, (_, i) => ({
      ...view.grants[0],
      rule: "rule " + i,
      remove: `/approvals remove ${i + 1} a1b2c3d4`,
    }))
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/security" ? { ...view, grants: rows } : logPage) as any,
    )
    vi.mocked(runCommand).mockImplementationOnce(async () => {
      rows = rows.slice(0, 20)
      return reply("✅ Removed 1 Always answer.")
    })
    const { user } = await mk("/security?tab=grants")
    await user.click(grantPager().getByRole("button", { name: "Next Page" }))
    await user.click(btn("Remove"))
    await flushPromises()
    expect(document.body.textContent).toContain("1–20 of 20")
    expect(document.body.textContent).not.toContain("21–20")
    expect(grantPager().getByRole("button", { name: "Page 1" }).getAttribute("aria-current")).toBe(
      "page",
    )
  })

  it("shows the empty text of the Always answers", async () => {
    vi.mocked(api).mockImplementation(
      async (_m: string, p: string) =>
        (p === "/api/security" ? { ...view, grants: [] } : logPage) as any,
    )
    await mk("/security?tab=grants")
    expect(screen.getByText("An Always answer shows here.")).toBeTruthy()
  })

  it("shows the Remove reply in a result note", async () => {
    vi.mocked(runCommand).mockResolvedValueOnce(reply("✅ Removed 1 Always answer."))
    const { user } = await mk("/security?tab=grants")
    await user.click(btn("Remove"))
    await flushPromises()
    expect(seen.note.text).toBe("✅ Removed 1 Always answer.")
  })

  it("opens the tray after Set value", async () => {
    vi.mocked(runCommand).mockResolvedValueOnce(reply("🔑 Answer the card."))
    const { user } = await mk("/security?tab=secrets")
    await user.click(screen.getAllByRole("button", { name: "Set value…" })[0])
    await flushPromises()
    expect(runCommand).toHaveBeenCalledWith("/secrets set GITHUB_TOKEN")
    expect(ui.trayOpen).toBe(true)
    expect(seen.note.text).toBe("Type the value in a secret card in Waiting.")
  })

  it("loads again when a secret or an approval card closes", async () => {
    await mk()
    vi.mocked(api).mockClear()
    emitEvents([{ name: "card.done", data: card("clarify") }])
    await flushPromises()
    expect(api).not.toHaveBeenCalled()
    emitEvents([{ name: "card.done", data: card("secret") }])
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/security")
  })

  it("uses no legacy class", async () => {
    const { container } = await mk("/security?tab=grants")
    expect(
      container.querySelector(
        ".page-h, .page-stack, .chip, .seg, .btn, .bad-banner, .pager, .fixed-modes, .c-3, .t-12",
      ),
    ).toBeNull()
  })

  it("lets the mode buttons and the grant rule wrap, and puts Remove at the right edge", async () => {
    const { user } = await mk()
    const group = screen.getByRole("group", { name: "Mode of the Dashboard" })
    expect(group.closest("td")!.classList.contains("whitespace-normal")).toBe(true)
    await tab(user, "Always answers")
    const rule = screen.getByText("Push to a remote").closest("td")!
    expect(rule.classList.contains("whitespace-normal")).toBe(true)
    expect(btn("Remove").closest("td")!.classList.contains("text-right")).toBe(true)
    expect(screen.getByText("git push origin main").getAttribute("title")).toBe(
      "git push origin main",
    )
  })

  it("shows the error state on the first failure, and Retry loads again", async () => {
    vi.mocked(api).mockRejectedValueOnce(new Error("HTTP 500"))
    const user = userEvent.setup()
    await mk()
    expect(screen.getByRole("alert").textContent).toContain("HTTP 500")
    await user.click(screen.getByRole("button", { name: "Retry" }))
    await flushPromises()
    expect(screen.queryByRole("alert")).toBeNull()
    expect(screen.getByText(/Process mode/)).toBeTruthy()
  })

  it("shows the registry title in the page header", async () => {
    await mk()
    expect(screen.getByRole("heading", { level: 1, name: "Approvals and security" })).toBeTruthy()
  })

  it("shows the friendly text and the HTTP status of a failed first load", async () => {
    vi.mocked(api).mockRejectedValueOnce(new ApiError(502, "Bad Gateway"))
    await mk()
    const alert = screen.getByRole("alert")
    expect(alert.textContent).toContain("The gateway failed. See the log on System operations.")
    expect(alert.textContent).toContain("HTTP 502")
    expect(alert.textContent).not.toContain("/api/security")
  })

  it("keeps the data and shows a toast when a reload fails", async () => {
    await mk()
    vi.mocked(api).mockReset().mockRejectedValue(new Error("boom"))
    emitEvents([{ name: "card.done", data: card("approval") }])
    await flushPromises()
    expect(toast).toHaveBeenCalledWith("boom", "error")
    expect(screen.queryByRole("alert")).toBeNull()
    expect(screen.getByText(/Process mode/)).toBeTruthy()
  })
})
