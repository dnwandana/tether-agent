import { flushPromises } from "@vue/test-utils"
import { render, screen, waitFor, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { defineComponent, h, ref } from "vue"
import { createMemoryHistory, createRouter } from "vue-router"

vi.mock("../api/client", () => ({
  api: vi.fn(),
  ApiError: class extends Error {},
}))
vi.mock("../api/stream", () => ({ retryNow: vi.fn() }))
import { retryNow } from "../api/stream"
import StatusSheet from "./StatusSheet.vue"
import { status } from "../stores/status"
import { prefs } from "../stores/ui"

async function mount(open = true) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: ["chat", "models", "system", "usage"].map((name) => ({
      name,
      path: "/" + name,
      component: { render: () => null },
    })),
  })
  router.push("/chat")
  await router.isReady()
  const isOpen = ref(open)
  const Host = defineComponent({
    render: () =>
      h(StatusSheet, {
        open: isOpen.value,
        "onUpdate:open": (v: boolean) => (isOpen.value = v),
      }),
  })
  const r = render(Host, { global: { plugins: [router] } })
  await flushPromises()
  return { ...r, router, isOpen }
}
const setup = () => userEvent.setup({ pointerEventsCheck: 0 })
const sheet = () => screen.getByRole("dialog", { name: "Status" })

beforeEach(() => {
  vi.mocked(retryNow).mockClear()
  prefs.sound = true
  prefs.theme = "system"
  Object.assign(status, {
    model: "glm-4.6",
    entry: "primary",
    fallback: false,
    fallback_cause: "",
    running: 2,
    running_batches: 1,
    running_acp: 0,
    running_shell: 1,
    browser_on: false,
    spend24h: 1.8421,
    unpriced: true,
    stream: "open",
    offlineSince: null,
  })
})
afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

describe("StatusSheet", () => {
  it("is a bottom sheet named Status", async () => {
    await mount()
    expect(sheet().className).toContain("bottom-0")
    expect(sheet().className).toContain("max-h-[85dvh]")
    expect(sheet().className).toContain("pb-[env(safe-area-inset-bottom)]")
  })

  it("links the model, the running work, and the spend to their pages", async () => {
    const user = setup()
    const { router, isOpen } = await mount()
    const model = within(sheet()).getByRole("link", { name: /glm-4\.6/ })
    expect(model.getAttribute("href")).toBe("/models")
    expect(model.textContent).toContain("primary")
    expect(within(model).getByText("glm-4.6").className).toContain("font-mono")
    const work = within(sheet()).getByRole("link", { name: /2 running/ })
    expect(work.getAttribute("href")).toBe("/system")
    expect(within(work).getByText("delegation batches").className).toContain("sr-only")
    expect(within(work).getByText("background processes").className).toContain("sr-only")
    const spend = within(sheet()).getByRole("link", { name: /Spend 24 h/ })
    expect(spend.getAttribute("href")).toBe("/usage")
    expect(within(spend).getByText("$1.84+").className).toContain("font-mono")
    await user.click(spend)
    await flushPromises()
    expect(router.currentRoute.value.name).toBe("usage")
    expect(isOpen.value).toBe(false)
  })

  it("shows a fallback with an icon and a word", async () => {
    Object.assign(status, { fallback: true, fallback_cause: "HTTP 503" })
    await mount()
    const model = within(sheet()).getByRole("link", { name: /glm-4\.6/ })
    expect(model.textContent).toContain("fallback answers · HTTP 503")
    expect(within(model).getByText("fallback").className).toContain("sr-only")
    expect(model.querySelector("svg.lucide-triangle-alert")!.getAttribute("class")).toContain(
      "text-warning",
    )
  })

  it("shows the offline time and retries now", async () => {
    vi.useFakeTimers()
    const user = userEvent.setup({
      advanceTimers: vi.advanceTimersByTime,
      pointerEventsCheck: 0,
    })
    vi.setSystemTime(new Date(2026, 10, 23, 9, 1, 5))
    Object.assign(status, {
      stream: "reconnecting",
      offlineSince: new Date(2026, 10, 23, 9, 0, 0).getTime(),
    })
    await mount()
    expect(within(sheet()).getByText("Offline 1:05")).toBeTruthy()
    await vi.advanceTimersByTimeAsync(1000)
    expect(within(sheet()).getByText("Offline 1:06")).toBeTruthy()
    await user.click(within(sheet()).getByRole("button", { name: "Try now" }))
    expect(retryNow).toHaveBeenCalledTimes(1)
  })

  it("shows no offline line while the stream is open", async () => {
    await mount()
    expect(within(sheet()).queryByRole("button", { name: "Try now" })).toBeNull()
    expect(sheet().textContent).not.toContain("Offline")
  })

  it("sets the theme and stays open", async () => {
    const user = setup()
    const { isOpen } = await mount()
    const group = within(sheet()).getByRole("group", { name: "Theme" })
    const buttons = within(group).getAllByRole("button")
    expect(buttons.map((b) => b.textContent?.trim())).toEqual(["System", "Dark", "Light"])
    expect(buttons.map((b) => b.getAttribute("aria-pressed"))).toEqual(["true", "false", "false"])
    await user.click(buttons[1])
    expect(prefs.theme).toBe("dark")
    expect(buttons[1].getAttribute("aria-pressed")).toBe("true")
    expect(isOpen.value).toBe(true)
  })

  it("turns the sound off with a switch", async () => {
    const user = setup()
    await mount()
    const sound = within(sheet()).getByRole("switch", {
      name: "Sound on a new card",
    })
    expect(sound.getAttribute("aria-checked")).toBe("true")
    await user.click(sound)
    expect(prefs.sound).toBe(false)
    expect(sound.getAttribute("aria-checked")).toBe("false")
  })

  it("asks for notifications only on a tap", async () => {
    const user = setup()
    const ask = vi.fn(async () => "granted")
    vi.stubGlobal(
      "Notification",
      Object.assign(function () {}, {
        permission: "default",
        requestPermission: ask,
      }),
    )
    vi.stubGlobal("isSecureContext", true)
    await mount()
    expect(ask).not.toHaveBeenCalled()
    await user.click(within(sheet()).getByRole("button", { name: "Turn on notifications…" }))
    expect(ask).toHaveBeenCalledTimes(1)
    expect(
      within(sheet()).queryByRole("button", {
        name: "Turn on notifications…",
      }),
    ).toBeNull()
  })

  it("shows no notification button on plain HTTP", async () => {
    vi.stubGlobal(
      "Notification",
      Object.assign(function () {}, {
        permission: "default",
        requestPermission: vi.fn(),
      }),
    )
    vi.stubGlobal("isSecureContext", false)
    await mount()
    expect(sheet().textContent).not.toContain("Turn on notifications…")
  })

  it("closes on Esc", async () => {
    const user = setup()
    const { isOpen } = await mount()
    await user.keyboard("{Escape}")
    await waitFor(() => expect(isOpen.value).toBe(false))
  })

  it("closes when the width reaches 600 px", async () => {
    let cb: ((e: { matches: boolean }) => void) | null = null
    const asked: string[] = []
    const mql = {
      matches: false,
      media: "(min-width: 600px)",
      addEventListener: vi.fn((_: string, f: (e: { matches: boolean }) => void) => (cb = f)),
      removeEventListener: vi.fn(),
    }
    vi.stubGlobal("matchMedia", (q: string) => (asked.push(q), mql))
    const { isOpen, unmount } = await mount()
    expect(asked).toContain("(min-width: 600px)")
    expect(isOpen.value).toBe(true)
    cb!({ matches: true })
    await waitFor(() => expect(isOpen.value).toBe(false))
    unmount()
    expect(mql.removeEventListener).toHaveBeenCalled()
  })

  it("does not stay open at 600 px and up", async () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === "(min-width: 600px)",
      media: q,
      addEventListener: () => {},
      removeEventListener: () => {},
    }))
    const { isOpen } = await mount()
    await waitFor(() => expect(isOpen.value).toBe(false))
  })
})
