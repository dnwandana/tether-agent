import { it, expect, vi, beforeEach, afterEach } from "vitest"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import { cleanup, fireEvent, render, screen } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { flushPromises } from "@vue/test-utils"
import { defineComponent, h } from "vue"
import type { ToolView } from "../../api/types.gen"

vi.mock("../../api/client", () => ({
  api: vi.fn(),
  runCommand: vi.fn(),
  ApiError: class extends Error {},
}))
vi.mock("../../stores/ui", async (orig) => ({ ...(await orig<object>()), toast: vi.fn() }))
import { api } from "../../api/client"
import { toast } from "../../stores/ui"
import { session } from "../../stores/session"
import { status } from "../../stores/status"
import TurnDrawer from "./TurnDrawer.vue"

const tool = {
  call: "call_1",
  name: "terminal",
  emoji: "💻",
  preview: "go test ./...",
  args: '{"command":"go test ./..."}',
  state: "done",
  duration_ms: 1200,
  text: "ok\n[exit code: 0]",
  cut: false,
} as ToolView

function width(px: number) {
  window.matchMedia = ((q: string) => {
    const min = /min-width:\s*(\d+)px/.exec(q)
    const max = /max-width:\s*(\d+)px/.exec(q)
    const matches = (!min || px >= Number(min[1])) && (!max || px <= Number(max[1]))
    return { matches, media: q, addEventListener() {}, removeEventListener() {} }
  }) as any
}
// The stub shows the text of the tool and the count of its inner calls, and it sends show-all on a
// click.
const ToolResult = defineComponent({
  props: ["tool"],
  emits: ["show-all"],
  setup:
    (p, { emit }) =>
    () =>
      h(
        "button",
        { type: "button", onClick: () => emit("show-all", p.tool) },
        "show all " + p.tool.text + (p.tool.calls ? " calls " + p.tool.calls.length : ""),
      ),
})
const mk = (t: ToolView | null = tool, open = true) =>
  render(TurnDrawer, { props: { open, tool: t }, global: { stubs: { ToolResult } } })
// The scrim of PanelFrame.
const scrim = () => document.querySelector('[data-slot="panel-scrim"]') as HTMLElement

beforeEach(() => width(800))
afterEach(() => cleanup())

it("closes when a side panel opens, so only one side column shows", async () => {
  const { emitted, rerender } = mk()
  document.dispatchEvent(new CustomEvent("tether:panel-open"))
  expect(emitted().close).toHaveLength(1)
  await rerender({ open: false, tool })
  document.dispatchEvent(new CustomEvent("tether:panel-open"))
  expect(emitted().close).toHaveLength(1)
})

it("shows the tool call", () => {
  mk()
  expect(screen.getByText("Turn details")).toBeTruthy()
  expect(screen.getByText("call_1")).toBeTruthy()
  expect(screen.getByText("1.2 s")).toBeTruthy()
  expect(document.querySelector("pre")!.textContent).toBe('{\n  "command": "go test ./..."\n}')
  expect(screen.getByText("done")).toBeTruthy()
})

it("shows the icon of the tool name and the mode from MODES", () => {
  status.mode = "guarded"
  status.mode_default = false
  mk({ ...tool, emoji: "📖" })
  const name = screen.getByText("terminal")
  expect(name.parentElement!.querySelector("svg.lucide-square-terminal")).not.toBeNull()
  expect(document.body.textContent).not.toContain("📖")
  const mode = screen.getByText("Mode").nextElementSibling!
  expect(mode.textContent!.trim()).toBe("Guarded")
  expect(mode.querySelector("svg.lucide-shield")).not.toBeNull()
  status.mode = "odd"
})

it("adds the default mark to the mode row", () => {
  status.mode = "auto"
  status.mode_default = true
  mk(tool)
  const mode = screen.getByText("Mode").nextElementSibling!
  expect(mode.textContent!.replace(/\s+/g, " ").trim()).toBe("Auto (default)")
  status.mode_default = false
  status.mode = "odd"
})

it("shows the hint with no tool", () => {
  mk(null)
  expect(
    screen.getByText("Select a tool line to see its full arguments and its result."),
  ).toBeTruthy()
})

it("closes on the close button, the scrim, and Esc", async () => {
  const user = userEvent.setup()
  const { emitted } = mk()
  await user.click(screen.getByRole("button", { name: /^Close/ }))
  await fireEvent.click(scrim())
  await user.keyboard("{Escape}")
  expect(emitted().close).toHaveLength(3)
})

it("ignores Esc when it is closed", async () => {
  const user = userEvent.setup()
  const { emitted } = mk(tool, false)
  await user.keyboard("{Escape}")
  expect(emitted().close).toBeUndefined()
})

it("ignores Esc that another layer took first", async () => {
  const user = userEvent.setup()
  const { emitted } = mk()
  const layer = document.createElement("div")
  layer.setAttribute("data-dismissable-layer", "")
  document.body.appendChild(layer)
  await user.keyboard("{Escape}")
  expect(emitted().close).toBeUndefined()
  layer.remove()
  await user.keyboard("{Escape}")
  expect(emitted().close).toHaveLength(1)
})

it("closes on a swipe down of more than 70 px on a phone", async () => {
  width(390)
  const { emitted } = mk()
  const title = screen.getByText("Turn details")
  const touch = (fn: typeof fireEvent.touchStart, y: number) =>
    fn(title, { touches: [{ clientY: y }], changedTouches: [{ clientY: y }] })
  await touch(fireEvent.touchStart, 100)
  await touch(fireEvent.touchMove, 130)
  await touch(fireEvent.touchEnd, 130)
  expect(emitted().close).toBeUndefined()
  await touch(fireEvent.touchStart, 100)
  await touch(fireEvent.touchMove, 200)
  await touch(fireEvent.touchEnd, 200)
  expect(emitted().close).toHaveLength(1)
})

it("fetches the full text on show-all", async () => {
  session.id = "s/1"
  vi.mocked(api).mockResolvedValueOnce({ ...tool, call: "call/1", text: "FULL TEXT", cut: false })
  const user = userEvent.setup()
  mk({ ...tool, call: "call/1", text: "cut", cut: true })
  await user.click(screen.getByRole("button", { name: "show all cut" }))
  await flushPromises()
  expect(api).toHaveBeenCalledWith("GET", "/api/sessions/s%2F1/tools/call%2F1")
  expect(screen.getByRole("button", { name: "show all FULL TEXT" })).toBeTruthy()
})

it("toasts an error when show-all fails", async () => {
  vi.mocked(api).mockRejectedValueOnce(new Error("Not found."))
  vi.mocked(toast).mockClear()
  const user = userEvent.setup()
  mk({ ...tool, cut: true })
  await user.click(screen.getByRole("button", { name: /^show all/ }))
  await flushPromises()
  expect(toast).toHaveBeenCalledWith("Not found.", "error")
})

const mode = () => document.querySelector("[data-mode]")!.getAttribute("data-mode")
// noop is the first value of a resolver that a test replaces.
const noop = () => {}

it("docks at 1024 px and wider, is modal below, and is a sheet below 600 px", () => {
  width(1280)
  const a = mk()
  expect(mode()).toBe("docked")
  a.unmount()
  width(800)
  const b = mk()
  expect(mode()).toBe("modal")
  b.unmount()
  width(390)
  mk()
  expect(mode()).toBe("sheet")
})

const script = {
  ...tool,
  call: "call_9",
  name: "execute_code",
  args: '{"code":"print(1)"}',
  text: "from list",
} as ToolView
const inner = [
  { seq: 1, tool: "web_fetch", args: "https://example.com", duration_ms: 5, failed: false },
]

it("loads the inner calls of a finished execute_code call and keeps its own text", async () => {
  session.id = "s1"
  vi.mocked(api).mockClear()
  vi.mocked(api).mockResolvedValueOnce({ ...script, text: "FROM DETAIL", calls: inner })
  mk(script)
  await flushPromises()
  expect(api).toHaveBeenCalledWith("GET", "/api/sessions/s1/tools/call_9")
  expect(screen.getByRole("button", { name: "show all from list calls 1" })).toBeTruthy()
})

it("shows the text that comes after an early answer of the detail route", async () => {
  session.id = "s1"
  // The route answers before the agent saves the tool row: no text yet.
  vi.mocked(api).mockResolvedValueOnce({ ...script, state: "running", text: "", calls: inner })
  const r = mk({ ...script, text: "" })
  await flushPromises()
  await r.rerender({ open: true, tool: { ...script, text: "late text" } })
  expect(screen.getByRole("button", { name: "show all late text calls 1" })).toBeTruthy()
  expect(screen.getByText("done")).toBeTruthy()
})

it("takes no inner calls from the detail route of another call with the same id", async () => {
  session.id = "s1"
  vi.mocked(api).mockResolvedValueOnce({
    ...script,
    args: '{"code":"print(2)"}',
    text: "FIRST CALL",
    calls: inner,
  })
  mk(script)
  await flushPromises()
  expect(screen.getByRole("button", { name: "show all from list" })).toBeTruthy()
})

it("drops a late answer of the detail route after a change of the session", async () => {
  session.id = "s1"
  let answer: (v: ToolView) => void = noop
  vi.mocked(api).mockReturnValueOnce(new Promise<ToolView>((r) => (answer = r)) as never)
  mk(script)
  session.id = "s2"
  answer({ ...script, calls: inner })
  await flushPromises()
  expect(screen.getByRole("button", { name: "show all from list" })).toBeTruthy()
  session.id = "s1"
})

it("does not load the detail route for a running script or for another tool", async () => {
  vi.mocked(api).mockClear()
  const a = mk({ ...tool, call: "call_8", name: "execute_code", state: "running" })
  await flushPromises()
  a.unmount()
  mk(tool)
  await flushPromises()
  expect(api).not.toHaveBeenCalled()
})

it("shows interrupted when the detail route has no tool row for the script", async () => {
  session.id = "s1"
  vi.mocked(api).mockResolvedValueOnce({
    ...script,
    call: "call_7",
    state: "interrupted",
    text: "",
  })
  mk({ ...script, call: "call_7" })
  await flushPromises()
  expect(screen.getByText("interrupted")).toBeTruthy()
})

it("uses lib/format for the run time", () => {
  const src = readFileSync(join(import.meta.dirname, "TurnDrawer.vue"), "utf8")
  expect(src).not.toMatch(/function seconds\(/)
  expect(src).not.toMatch(/\/ 1000\)\.toFixed\(1\)/)
})
