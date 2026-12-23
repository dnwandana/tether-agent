import { flushPromises, mount } from "@vue/test-utils"
import { defineComponent, effectScope, h, onMounted, ref } from "vue"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

const bus = vi.hoisted(() => ({
  events: new Map<string, ((d: unknown) => void)[]>(),
  reconnect: [] as (() => void)[],
}))
vi.mock("./bus", () => ({
  onEvent: (name: string, fn: (d: unknown) => void) => {
    const list = bus.events.get(name) ?? []
    list.push(fn)
    bus.events.set(name, list)
    return () =>
      bus.events.set(
        name,
        (bus.events.get(name) ?? []).filter((f) => f !== fn),
      )
  },
  onReconnected: (fn: () => void) => {
    bus.reconnect.push(fn)
    return () => (bus.reconnect = bus.reconnect.filter((f) => f !== fn))
  },
}))
vi.mock("../stores/ui", () => ({ toast: vi.fn() }))
vi.mock("../router", () => ({ restorePendingScroll: vi.fn() }))
vi.mock("../api/client", () => {
  class ApiError extends Error {
    status: number
    constructor(status: number, message: string) {
      super(message)
      this.status = status
    }
  }
  return { api: vi.fn(), ApiError }
})

import { followTask, useLiveData, useLoad } from "./live"
import { toast } from "../stores/ui"
import { restorePendingScroll } from "../router"
import { api, ApiError } from "../api/client"

const fire = (name: string, data: unknown = {}) => bus.events.get(name)?.forEach((f) => f(data))
const reconnect = () => bus.reconnect.forEach((f) => f())
const focus = () => document.dispatchEvent(new Event("visibilitychange"))

function host(load: () => Promise<void>, opts?: Parameters<typeof useLiveData>[1]) {
  let live!: ReturnType<typeof useLiveData>
  const w = mount(
    defineComponent({
      setup() {
        live = useLiveData(load, opts)
        return () => h("div")
      },
    }),
  )
  return { w, live: () => live }
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date(2026, 10, 23, 9, 0, 0))
  bus.events.clear()
  bus.reconnect = []
  vi.mocked(restorePendingScroll).mockClear()
  vi.mocked(api).mockReset()
  vi.mocked(toast).mockClear()
  Object.defineProperty(document, "hidden", { configurable: true, get: () => false })
})
afterEach(() => vi.useRealTimers())

describe("useLiveData", () => {
  it("loads on mount, sets the time, and restores the scroll after the first load", async () => {
    const load = vi.fn(async () => {})
    const { live } = host(load)
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(1)
    expect(live().updatedAt.value).toEqual(new Date(2026, 10, 23, 9, 0, 0))
    expect(restorePendingScroll).toHaveBeenCalledTimes(1)
    await live().refresh()
    expect(restorePendingScroll).toHaveBeenCalledTimes(1)
  })

  it("reloads on a listed event that passes the filter", async () => {
    const load = vi.fn(async () => {})
    host(load, {
      events: ["job.run"],
      filter: (_n, d) => (d as { job_id: string }).job_id === "j1",
    })
    await flushPromises()
    fire("job.run", { job_id: "j2", status: "ok" })
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(1)
    fire("job.run", { job_id: "j1", status: "ok" })
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(2)
  })

  it("runs one follow-up load for many triggers during a load", async () => {
    let done!: () => void
    const load = vi.fn(() => new Promise<void>((r) => (done = r)))
    host(load, { events: ["held"] })
    fire("held")
    fire("held")
    fire("held")
    expect(load).toHaveBeenCalledTimes(1)
    done()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(2)
    done()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(2)
  })

  it("waits 10 s after the last load before a focus reload", async () => {
    const load = vi.fn(async () => {})
    host(load)
    await flushPromises()
    vi.advanceTimersByTime(9_999)
    focus()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(1)
    focus()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(2)
  })

  it("joins a reconnect and a focus in the same 10 s", async () => {
    const load = vi.fn(async () => {})
    host(load)
    await flushPromises()
    vi.advanceTimersByTime(30_000)
    reconnect()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(2)
    vi.advanceTimersByTime(2_000)
    focus()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(2)
  })

  it("adds no focus listener before the component mounts", async () => {
    const load = vi.fn(async () => {})
    const scope = effectScope()
    scope.run(() => useLiveData(load))
    vi.advanceTimersByTime(60_000)
    focus()
    await flushPromises()
    expect(load).not.toHaveBeenCalled()
    scope.stop()
  })

  it("does not reload on focus when focus is false", async () => {
    const load = vi.fn(async () => {})
    host(load, { focus: false })
    await flushPromises()
    vi.advanceTimersByTime(60_000)
    focus()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(1)
  })

  it("keeps the old data, sets stale, and keeps a mounted child component", async () => {
    const mounts = vi.fn()
    const Child = defineComponent({
      setup() {
        onMounted(mounts)
        return () => h("form", { class: "child" })
      },
    })
    let done!: () => void
    const rows = ref(["a"])
    let live!: ReturnType<typeof useLiveData>
    const w = mount(
      defineComponent({
        setup() {
          live = useLiveData(
            () =>
              new Promise<void>((r) => {
                done = () => {
                  rows.value = [...rows.value, "b"]
                  r()
                }
              }),
            { events: ["held"] },
          )
          return () =>
            h("div", { class: { dim: live.stale.value } }, [
              h(Child),
              ...rows.value.map((x) => h("p", x)),
            ])
        },
      }),
    )
    done()
    await flushPromises()
    fire("held")
    await flushPromises()
    expect(live.stale.value).toBe(true)
    expect(w.findAll("p").map((p) => p.text())).toEqual(["a", "b"])
    done()
    await flushPromises()
    expect(live.stale.value).toBe(false)
    expect(w.findAll("p")).toHaveLength(3)
    expect(mounts).toHaveBeenCalledTimes(1)
  })

  it("removes its listeners on unmount", async () => {
    const load = vi.fn(async () => {})
    const { w } = host(load, { events: ["held"] })
    await flushPromises()
    w.unmount()
    fire("held")
    reconnect()
    vi.advanceTimersByTime(60_000)
    focus()
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(1)
  })
})

describe("useLiveData state", () => {
  it("is loading, then ready after the first load", async () => {
    const { live } = host(async () => {})
    expect(live().state.value).toBe("loading")
    await flushPromises()
    expect(live().state.value).toBe("ready")
    expect(live().error.value).toBe("")
  })

  it("shows the error state when the first load fails", async () => {
    const { live } = host(async () => {
      throw new Error("boom")
    })
    await flushPromises()
    expect(live().state.value).toBe("error")
    expect(live().error.value).toBe("boom")
    expect(toast).not.toHaveBeenCalled()
  })

  it("keeps ready and shows a toast when a later load fails", async () => {
    let fail = false
    const { live } = host(async () => {
      if (fail) throw new Error("boom")
    })
    await flushPromises()
    fail = true
    await live().refresh()
    expect(live().state.value).toBe("ready")
    expect(toast).toHaveBeenCalledWith("boom", "error")
  })

  it("keeps the HTTP status of a failed first load, and clears it after a pass", async () => {
    let fail = true
    const { live } = host(async () => {
      if (fail) throw new ApiError(502, "Bad Gateway")
    })
    await flushPromises()
    expect(live().state.value).toBe("error")
    expect(live().status.value).toBe(502)
    fail = false
    await live().refresh()
    expect(live().state.value).toBe("ready")
    expect(live().status.value).toBeNull()
  })

  it("gives status 0 when the gateway is offline", async () => {
    const off = host(async () => {
      throw new ApiError(0, "offline")
    })
    await flushPromises()
    expect(off.live().status.value).toBe(0)
    const net = host(async () => {
      throw new TypeError("Failed to fetch")
    })
    await flushPromises()
    expect(net.live().status.value).toBe(0)
  })

  it("gives no status for an error that is not an HTTP error", async () => {
    const { live } = host(async () => {
      throw new Error("boom")
    })
    await flushPromises()
    expect(live().state.value).toBe("error")
    expect(live().status.value).toBeNull()
  })

  it("keeps status null when a later load fails with a toast", async () => {
    let fail = false
    const { live } = host(async () => {
      if (fail) throw new ApiError(503, "Service Unavailable")
    })
    await flushPromises()
    fail = true
    await live().refresh()
    expect(live().state.value).toBe("ready")
    expect(live().status.value).toBeNull()
    expect(toast).toHaveBeenCalledTimes(1)
  })

  it("clears the status on reset", async () => {
    const { live } = host(async () => {
      throw new ApiError(404, "Not Found")
    })
    await flushPromises()
    expect(live().status.value).toBe(404)
    live().reset()
    expect(live().status.value).toBeNull()
  })

  it("shows the error state again after reset", async () => {
    let fail = false
    const { live } = host(async () => {
      if (fail) throw new Error("boom")
    })
    await flushPromises()
    live().reset()
    expect(live().state.value).toBe("loading")
    fail = true
    await live().refresh()
    expect(live().state.value).toBe("error")
    expect(live().error.value).toBe("boom")
  })

  it("drops a load that started before a reset and a refresh", async () => {
    const gates: { resolve: () => void; reject: (e: Error) => void }[] = []
    const load = vi.fn(
      () => new Promise<void>((resolve, reject) => gates.push({ resolve, reject })),
    )
    const { live } = host(load)
    await flushPromises()
    // The first load for the old key passes. A later load for the old key runs.
    gates[0].resolve()
    await flushPromises()
    const at = live().updatedAt.value
    vi.setSystemTime(new Date(2026, 10, 23, 9, 1, 0))
    void live().refresh()
    await flushPromises()
    live().reset()
    void live().refresh()
    gates[1].resolve()
    await flushPromises()
    expect(live().state.value).toBe("loading")
    expect(live().updatedAt.value).toEqual(at)
    expect(load).toHaveBeenCalledTimes(3)
    // A failure of the new key shows the error state, not a toast.
    gates[2].reject(new Error("boom"))
    await flushPromises()
    expect(live().state.value).toBe("error")
    expect(live().error.value).toBe("boom")
    expect(toast).not.toHaveBeenCalled()
  })

  it("drops a failed load that started before a reset and a refresh", async () => {
    const gates: { resolve: () => void; reject: (e: Error) => void }[] = []
    const { live } = host(
      () => new Promise<void>((resolve, reject) => gates.push({ resolve, reject })),
    )
    await flushPromises()
    live().reset()
    void live().refresh()
    gates[0].reject(new Error("old"))
    await flushPromises()
    expect(live().state.value).toBe("loading")
    expect(live().error.value).toBe("")
    expect(toast).not.toHaveBeenCalled()
    gates[1].resolve()
    await flushPromises()
    expect(live().state.value).toBe("ready")
  })

  it("counts a running load for the new key when no load follows the reset", async () => {
    const gates: { resolve: () => void; reject: (e: Error) => void }[] = []
    const { live } = host(
      () => new Promise<void>((resolve, reject) => gates.push({ resolve, reject })),
    )
    await flushPromises()
    live().reset()
    gates[0].reject(new Error("gone"))
    await flushPromises()
    expect(live().state.value).toBe("error")
    expect(live().error.value).toBe("gone")
    expect(gates).toHaveLength(1)
  })
})

describe("useLoad", () => {
  it("sets the data and ready, or the error state", async () => {
    const ok = effectScope().run(() => useLoad(async () => 7))!
    expect(ok.state.value).toBe("loading")
    expect(ok.data.value).toBeUndefined()
    await ok.run()
    expect(ok.state.value).toBe("ready")
    expect(ok.data.value).toBe(7)
    expect(ok.error.value).toBe("")

    const bad = effectScope().run(() =>
      useLoad(async (): Promise<number> => {
        throw new Error("boom")
      }),
    )!
    await bad.run()
    expect(bad.state.value).toBe("error")
    expect(bad.error.value).toBe("boom")
    expect(toast).not.toHaveBeenCalled()
  })

  it("keeps the HTTP status of a failed run, and clears it after a pass", async () => {
    let err: unknown = new ApiError(404, "Not Found")
    const l = effectScope().run(() =>
      useLoad(async () => {
        if (err) throw err
        return 1
      }),
    )!
    expect(l.status.value).toBeNull()
    await l.run()
    expect(l.state.value).toBe("error")
    expect(l.status.value).toBe(404)
    err = new TypeError("Failed to fetch")
    await l.run()
    expect(l.status.value).toBe(0)
    err = new Error("boom")
    await l.run()
    expect(l.status.value).toBeNull()
    err = null
    await l.run()
    expect(l.state.value).toBe("ready")
    expect(l.status.value).toBeNull()
  })
})

const view = (state: string) => ({ id: "t1", kind: "skills", state, text: "" })

describe("followTask", () => {
  it("reads the task once, then follows the task event and each reconnect", async () => {
    vi.mocked(api).mockResolvedValue(view("running") as never)
    const seen: string[] = []
    const stop = followTask("t1", (t) => seen.push(t.state))
    await flushPromises()
    expect(api).toHaveBeenCalledWith("GET", "/api/tasks/t1")
    fire("task", { ...view("done"), id: "t9" })
    fire("task", view("done"))
    reconnect()
    await flushPromises()
    expect(api).toHaveBeenCalledTimes(2)
    expect(seen).toEqual(["running", "done", "running"])
    stop()
    fire("task", view("error"))
    expect(seen).toHaveLength(3)
  })

  it("drops a read that a newer task event overtook", async () => {
    let resolve!: (v: unknown) => void
    vi.mocked(api).mockReturnValue(new Promise((r) => (resolve = r)) as never)
    const seen: string[] = []
    followTask("t1", (t) => seen.push(t.state))
    fire("task", view("done"))
    resolve(view("running"))
    await flushPromises()
    expect(seen).toEqual(["done"])
  })

  it("drops an older read that ends after a newer read", async () => {
    const done: ((v: unknown) => void)[] = []
    vi.mocked(api).mockImplementation(() => new Promise((r) => done.push(r)) as never)
    const seen: string[] = []
    followTask("t1", (t) => seen.push(t.state))
    reconnect()
    done[1](view("done"))
    await flushPromises()
    done[0](view("running"))
    await flushPromises()
    expect(seen).toEqual(["done"])
  })

  it("reports a lost task on a 404", async () => {
    vi.mocked(api).mockRejectedValue(new ApiError(404, "not found"))
    const onUpdate = vi.fn()
    followTask("t1", onUpdate)
    await flushPromises()
    expect(onUpdate).toHaveBeenCalledWith(
      expect.objectContaining({
        id: "t1",
        state: "lost",
        text: "The gateway restarted. The result of the task is lost.",
      }),
    )
  })
})
