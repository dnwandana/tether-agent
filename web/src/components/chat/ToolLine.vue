<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from "vue"
import type { ToolView } from "../../api/types.gen"
import { CheckIcon, ChevronDownIcon, ChevronRightIcon, XIcon } from "@lucide/vue"
import { toolIcon } from "../../lib/glyphs"
import { seconds } from "../../lib/format"
import { TraceDescription, TraceIcon, TraceLine, TraceTitle } from "@/components/ui/trace"

const props = defineProps<{ tool: ToolView & { since?: number }; selected?: boolean }>()
const emit = defineEmits<{ select: [] }>()

// The time shows from this age of a running call, in ms.
const SHOW_AFTER_MS = 10_000

// The clock runs only while the call runs and the start is known.
const now = ref(Date.now())
let tick: ReturnType<typeof setInterval> | null = null
function stopTick(): void {
  if (tick) clearInterval(tick)
  tick = null
}
watch(
  () => props.tool.state === "running" && props.tool.since !== undefined,
  (on) => {
    stopTick()
    if (on) {
      now.value = Date.now()
      tick = setInterval(() => (now.value = Date.now()), 1000)
    }
  },
  { immediate: true },
)
onBeforeUnmount(stopTick)

// Returns the elapsed time like the Go function obs.FormatElapsed: "48s", "4m10s", "1h02m".
function elapsed(ms: number): string {
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`
  return `${Math.floor(m / 60)}h${String(m % 60).padStart(2, "0")}m`
}
const runTime = computed(() => {
  if (props.tool.since === undefined) return ""
  const ms = Math.max(0, now.value - props.tool.since)
  return ms >= SHOW_AFTER_MS ? elapsed(ms) : ""
})

// Returns the state of a finished call: ok is false for an error, and word is "done",
// "exit N", or "error".
function stateOf(t: ToolView): { ok: boolean; word: string } {
  if (t.state !== "error") return { ok: true, word: "done" }
  const all = [...t.text.matchAll(/^\[exit code: (-?\d+)\]$/gm)]
  if (all.length > 0) return { ok: false, word: "exit " + all[all.length - 1][1] }
  return { ok: false, word: "error" }
}
</script>

<template>
  <button
    v-if="props.tool.name !== 'todo_list'"
    type="button"
    class="rounded-md px-1 data-[selected=true]:bg-muted"
    :aria-expanded="!!props.selected"
    :data-selected="props.selected || undefined"
    @click="emit('select')"
  >
    <TraceLine
      :status="
        props.tool.state === 'running'
          ? 'running'
          : props.tool.state === 'error'
            ? 'error'
            : undefined
      "
    >
      <TraceIcon><component :is="toolIcon(props.tool.name)" /></TraceIcon>
      <TraceTitle>
        {{ props.tool.name }}
        <template v-if="props.tool.preview !== ''"> "{{ props.tool.preview }}"</template>
      </TraceTitle>
      <TraceDescription>
        <template v-if="props.tool.state === 'running'"
          >running<template v-if="runTime !== ''"> · {{ runTime }}</template></template
        >
        <template v-else>
          {{ seconds(props.tool.duration_ms) }} ·
          <CheckIcon v-if="stateOf(props.tool).ok" class="inline size-3 text-success" />
          <XIcon v-else class="inline size-3 text-destructive" />
          {{ stateOf(props.tool).word }}
        </template>
      </TraceDescription>
      <TraceIcon v-if="props.tool.text !== ''">
        <ChevronDownIcon v-if="props.selected" /><ChevronRightIcon v-else />
      </TraceIcon>
    </TraceLine>
  </button>
</template>
