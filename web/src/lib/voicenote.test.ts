import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { defineComponent, h } from "vue"
import { mount } from "@vue/test-utils"
import { useVoiceNote } from "./voicenote"

class FakeRecorder {
  static type = "audio/webm;codecs=opus"
  static last: FakeRecorder | null = null
  static isTypeSupported = (t: string) => t === FakeRecorder.type
  mimeType = ""
  state = "inactive"
  ondataavailable: unknown = null
  onstop: (() => void) | null = null
  constructor(_s: unknown, o?: { mimeType?: string }) {
    this.mimeType = o?.mimeType ?? ""
    FakeRecorder.last = this
  }
  start(): void {
    this.state = "recording"
  }
  stop(): void {
    this.state = "inactive"
    this.onstop?.()
  }
}

type Api = ReturnType<typeof useVoiceNote>

function host(handlers: { onNote: (f: File) => void; onError: (e: unknown) => void }) {
  let api!: Api
  const w = mount(
    defineComponent({
      setup() {
        api = useVoiceNote(handlers)
        return () => h("div")
      },
    }),
  )
  return { api, w }
}

function ev(): PointerEvent {
  return { preventDefault: vi.fn() } as unknown as PointerEvent
}

describe("useVoiceNote", () => {
  const stopTrack = vi.fn()
  let getUserMedia: ReturnType<typeof vi.fn>

  beforeEach(() => {
    vi.useFakeTimers()
    stopTrack.mockReset()
    FakeRecorder.type = "audio/webm;codecs=opus"
    FakeRecorder.last = null
    vi.stubGlobal("MediaRecorder", FakeRecorder)
    getUserMedia = vi.fn(async () => ({ getTracks: () => [{ stop: stopTrack }] }))
    vi.stubGlobal("navigator", { ...navigator, mediaDevices: { getUserMedia } })
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it("shows the hint while it records", async () => {
    const { api } = host({ onNote: vi.fn(), onError: vi.fn() })
    const e = ev()
    await api.start(e)
    expect(e.preventDefault).toHaveBeenCalled()
    expect(api.recording.value).toBe(true)
    expect(api.hint.value).toBe("Recording… release to send")
    vi.advanceTimersByTime(1500)
    expect(api.hint.value).toBe("1.5 s · release to send")
  })

  it.each([
    ["audio/webm;codecs=opus", /^voice-\d+\.webm$/],
    ["audio/mp4", /^voice-\d+\.m4a$/],
  ])("sends one file for %s on pointerup", async (type, name) => {
    FakeRecorder.type = type
    const onNote = vi.fn()
    const { api } = host({ onNote, onError: vi.fn() })
    await api.start(ev())
    window.dispatchEvent(new Event("pointerup"))
    expect(onNote).toHaveBeenCalledTimes(1)
    const file = onNote.mock.calls[0][0] as File
    expect(file).toBeInstanceOf(File)
    expect(file.name).toMatch(name)
    expect(stopTrack).toHaveBeenCalled()
    expect(api.recording.value).toBe(false)
  })

  it("calls onError when the microphone fails", async () => {
    const err = new Error("denied")
    getUserMedia.mockRejectedValueOnce(err)
    const onError = vi.fn()
    const { api } = host({ onNote: vi.fn(), onError })
    await api.start(ev())
    expect(onError).toHaveBeenCalledWith(err)
    expect(api.recording.value).toBe(false)
  })

  it("stops a late stream when the button is released first", async () => {
    let resolve!: (s: unknown) => void
    getUserMedia.mockReturnValueOnce(new Promise((r) => (resolve = r)))
    const { api } = host({ onNote: vi.fn(), onError: vi.fn() })
    const p = api.start(ev())
    api.stop()
    resolve({ getTracks: () => [{ stop: stopTrack }] })
    await p
    expect(stopTrack).toHaveBeenCalled()
    expect(FakeRecorder.last).toBeNull()
    expect(api.recording.value).toBe(false)
  })

  it("cleans up on unmount while it records", async () => {
    const remove = vi.spyOn(window, "removeEventListener")
    const clear = vi.spyOn(globalThis, "clearInterval")
    const { api, w } = host({ onNote: vi.fn(), onError: vi.fn() })
    await api.start(ev())
    w.unmount()
    const types = remove.mock.calls.map((c) => c[0])
    expect(types).toContain("pointerup")
    expect(types).toContain("pointercancel")
    expect(clear).toHaveBeenCalled()
    expect(stopTrack).toHaveBeenCalled()
  })
})
