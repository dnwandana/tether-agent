import { mount } from "@vue/test-utils"
import { defineComponent, h } from "vue"
import { beforeEach, describe, expect, it, vi } from "vitest"
import type { TaskView } from "../api/types.gen"

const live = vi.hoisted(() => ({
  fns: [] as ((t: TaskView) => void)[],
  stops: [] as ReturnType<typeof vi.fn>[],
}))
vi.mock("./live", () => ({
  followTask: (_id: string, fn: (t: TaskView) => void) => {
    live.fns.push(fn)
    const stop = vi.fn()
    live.stops.push(stop)
    return stop
  },
}))
import { taskEnded, useTask } from "./task"

const view = (state: string): TaskView =>
  ({
    id: "t1",
    kind: "doctor",
    state,
    text: "x",
    waiting: false,
  }) as unknown as TaskView

function host() {
  let api!: ReturnType<typeof useTask>
  const w = mount(defineComponent({ setup: () => ((api = useTask()), () => h("div")) }))
  return { w, api }
}

beforeEach(() => {
  live.fns = []
  live.stops = []
})

describe("taskEnded", () => {
  it.each([
    ["done", true],
    ["error", true],
    ["lost", true],
    ["running", false],
    ["", false],
  ])("%s gives %s", (k, want) => expect(taskEnded(k)).toBe(want))
})

describe("useTask", () => {
  it("calls onProgress for a running task and onEnd one time at the end", () => {
    const { api } = host()
    const progress = vi.fn()
    const end = vi.fn()
    api.follow("t1", { onProgress: progress, onEnd: end })
    live.fns[0](view("running"))
    live.fns[0](view("done"))
    live.fns[0](view("error"))
    expect(progress).toHaveBeenCalledTimes(1)
    expect(end).toHaveBeenCalledTimes(1)
    expect(end.mock.calls[0][0].state).toBe("done")
    expect(live.stops[0]).toHaveBeenCalledTimes(1)
  })

  it("stops each open follow on unmount", () => {
    const { w, api } = host()
    api.follow("t1", { onEnd: vi.fn() })
    api.follow("t2", { onEnd: vi.fn() })
    w.unmount()
    expect(live.stops[0]).toHaveBeenCalledTimes(1)
    expect(live.stops[1]).toHaveBeenCalledTimes(1)
  })

  it("stops a follow that starts after unmount at once", () => {
    const { w, api } = host()
    w.unmount()
    const end = vi.fn()
    api.follow("t1", { onEnd: end })
    expect(live.stops[0]).toHaveBeenCalledTimes(1)
    live.fns[0](view("done"))
    expect(end).not.toHaveBeenCalled()
  })

  it("ends on a lost task", () => {
    const { api } = host()
    const end = vi.fn()
    api.follow("t1", { onEnd: end })
    live.fns[0](view("lost"))
    expect(end).toHaveBeenCalledTimes(1)
    expect(live.stops[0]).toHaveBeenCalledTimes(1)
  })
})
