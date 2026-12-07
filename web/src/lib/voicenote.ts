import { computed, onBeforeUnmount, ref, type ComputedRef, type Ref } from "vue"

function pickType(): string {
  for (const t of ["audio/webm;codecs=opus", "audio/mp4"]) {
    if (typeof MediaRecorder !== "undefined" && MediaRecorder.isTypeSupported(t)) return t
  }
  return ""
}

// Records a voice note while the record button is held. It calls onNote with the file.
export function useVoiceNote(h: {
  onNote: (file: File) => void
  onError: (err: unknown) => void
}): {
  recording: Ref<boolean>
  recMs: Ref<number>
  hint: ComputedRef<string>
  start: (e: PointerEvent) => Promise<void>
  stop: () => void
} {
  const recording = ref(false)
  const recMs = ref(0)
  let recorder: MediaRecorder | null = null
  let stream: MediaStream | null = null
  let chunks: Blob[] = []
  let timer: ReturnType<typeof setInterval> | undefined
  let t0 = 0
  let released = false

  async function start(e: PointerEvent): Promise<void> {
    e.preventDefault()
    if (recording.value) return
    released = false
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: true })
      if (released) {
        stream.getTracks().forEach((t) => t.stop())
        stream = null
        return
      }
      const type = pickType()
      recorder = type ? new MediaRecorder(stream, { mimeType: type }) : new MediaRecorder(stream)
      chunks = []
      recorder.ondataavailable = (ev) => {
        if (ev.data.size > 0) chunks.push(ev.data)
      }
      const rec = recorder
      rec.onstop = () => {
        const mime = rec.mimeType || type || "audio/webm"
        const ext = mime.includes("mp4") ? "m4a" : mime.includes("ogg") ? "ogg" : "webm"
        const file = new File(chunks, `voice-${Date.now()}.${ext}`, { type: mime })
        stream?.getTracks().forEach((t) => t.stop())
        stream = null
        recorder = null
        h.onNote(file)
      }
      rec.start()
      recording.value = true
      t0 = Date.now()
      recMs.value = 0
      timer = setInterval(() => {
        recMs.value = Date.now() - t0
      }, 100)
      window.addEventListener("pointerup", stop)
      window.addEventListener("pointercancel", stop)
    } catch (err) {
      stream?.getTracks().forEach((t) => t.stop())
      stream = null
      recorder = null
      h.onError(err)
    }
  }

  // Ends the voice note and sends it.
  function stop(): void {
    released = true
    window.removeEventListener("pointerup", stop)
    window.removeEventListener("pointercancel", stop)
    clearInterval(timer)
    recording.value = false
    if (recorder && recorder.state !== "inactive") recorder.stop()
  }

  const hint = computed(() => {
    if (!recording.value) return ""
    return recMs.value < 200
      ? "Recording… release to send"
      : `${(recMs.value / 1000).toFixed(1)} s · release to send`
  })

  onBeforeUnmount(() => {
    clearInterval(timer)
    window.removeEventListener("pointerup", stop)
    window.removeEventListener("pointercancel", stop)
    stream?.getTracks().forEach((t) => t.stop())
  })

  return { recording, recMs, hint, start, stop }
}
