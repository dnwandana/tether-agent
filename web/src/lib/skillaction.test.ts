import { mount } from "@vue/test-utils"
import { defineComponent, h } from "vue"
import { beforeEach, describe, expect, it, vi } from "vitest"
import type { TaskView } from "../api/types.gen"

const m = vi.hoisted(() => ({
  api: vi.fn(),
  confirm: vi.fn(),
  toast: vi.fn(),
  fns: [] as ((t: TaskView) => void)[],
}))
vi.mock("../api/client", () => ({ api: m.api }))
vi.mock("../stores/ui", () => ({ confirm: m.confirm, toast: m.toast }))
vi.mock("./errors", () => ({ friendlyError: (e: unknown) => String(e) }))
vi.mock("./live", () => ({
  followTask: (_id: string, fn: (t: TaskView) => void) => {
    m.fns.push(fn)
    return vi.fn()
  },
}))
import { useSkillAction } from "./skillaction"

const view = (state: string, waiting = false): TaskView =>
  ({ id: "t1", kind: "skills", state, text: "x", waiting }) as unknown as TaskView

function host(onDone = vi.fn()) {
  let a!: ReturnType<typeof useSkillAction>
  mount(defineComponent({ setup: () => ((a = useSkillAction({ onDone })), () => h("div")) }))
  return { a, onDone }
}

beforeEach(() => {
  m.api.mockReset()
  m.confirm.mockReset()
  m.toast.mockReset()
  m.fns = []
})

describe("useSkillAction", () => {
  it("posts the encoded name and toasts the verb", async () => {
    m.api.mockResolvedValue({ task_id: "t1" })
    const { a } = host()
    await a.start("a b", "update")
    expect(m.api).toHaveBeenCalledWith("POST", "/api/skills/a%20b/update")
    expect(m.toast).toHaveBeenCalledWith("Updating /a b…", "info")
  })

  it("posts force", async () => {
    m.api.mockResolvedValue({ task_id: "t1" })
    const { a } = host()
    await a.start("x", "update", true)
    expect(m.api).toHaveBeenCalledWith("POST", "/api/skills/x/update", { force: true })
  })

  it("asks a confirm for reset and stops on false", async () => {
    m.confirm.mockResolvedValue(false)
    const { a } = host()
    await a.start("x", "reset")
    expect(m.confirm).toHaveBeenCalledWith({
      title: "Reset /x?",
      body: "The bundled version replaces your local changes.",
      confirmLabel: "Reset",
    })
    expect(m.api).not.toHaveBeenCalled()
  })

  it("asks a confirm for uninstall", async () => {
    m.confirm.mockResolvedValue(false)
    const { a } = host()
    await a.start("x", "uninstall")
    expect(m.confirm).toHaveBeenCalledWith({
      title: "Remove /x?",
      body: "A confirm card follows in Waiting.",
      confirmLabel: "Remove",
      danger: true,
    })
  })

  it("toasts a failed post and stays idle", async () => {
    const e = new Error("boom")
    m.api.mockRejectedValue(e)
    const { a } = host()
    await a.start("x", "update")
    expect(m.toast).toHaveBeenCalledWith(String(e), "error")
    expect(a.busy.value).toBeNull()
  })

  it("sets busy, copies waiting, and ends with done", async () => {
    m.api.mockResolvedValue({ task_id: "t1" })
    const { a, onDone } = host()
    await a.start("x", "update")
    expect(a.busy.value).toEqual({ id: "t1", name: "x", action: "update", waiting: false })
    m.fns[0](view("running", true))
    expect(a.busy.value?.waiting).toBe(true)
    const t = view("done")
    m.fns[0](t)
    expect(onDone).toHaveBeenCalledWith("Updated", "x", true, t)
    expect(a.busy.value).toBeNull()
  })

  it("reports an error end", async () => {
    m.api.mockResolvedValue({ task_id: "t1" })
    const { a, onDone } = host()
    await a.start("x", "update")
    const t = view("error")
    m.fns[0](t)
    expect(onDone).toHaveBeenCalledWith("Updated", "x", false, t)
  })

  it("follows a task with no post", () => {
    const { a, onDone } = host()
    a.track("t9", "", "check")
    expect(m.api).not.toHaveBeenCalled()
    const t = view("done")
    m.fns[0](t)
    expect(onDone).toHaveBeenCalledWith("", "", true, t)
  })

  it("maps the verdicts to tones", () => {
    const { a } = host()
    expect(a.verdictTone("safe")).toBe("ok")
    expect(a.verdictTone("dangerous")).toBe("bad")
    expect(a.verdictTone("caution")).toBe("warn")
  })

  it("holds the verbs", () => {
    const { a } = host()
    expect(a.verbs).toEqual({
      install: ["Installing", "Installed"],
      update: ["Updating", "Updated"],
      uninstall: ["Uninstalling", "Uninstalled"],
      reset: ["Resetting", "Reset"],
      restore: ["Restoring", "Restored"],
      keep: ["Keeping", "Kept"],
      unkeep: ["Releasing", "Released"],
    })
  })
})
