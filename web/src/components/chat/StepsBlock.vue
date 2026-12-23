<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, watch } from "vue"
import { CheckIcon, XIcon } from "@lucide/vue"
import type { ToolView } from "../../api/types.gen"
import { Trace } from "@/components/ui/trace"
import { Spinner } from "@/components/ui/spinner"
import ToolLine from "./ToolLine.vue"
import { stepsTime, type StepItem } from "./turns"
import { elapsed, seconds } from "../../lib/format"

const props = defineProps<{
  steps: StepItem[]
  running: boolean
  error?: boolean
  selected?: string | null
  now?: number
}>()
const emit = defineEmits<{ tool: [t: ToolView] }>()

// While a turn runs, the body shows only this many of the newest items.
const LIVE_ITEMS = 3

const bodyId = useId()
const open = ref(props.running)
const showAll = ref(false)

// The block keeps its own clock when the parent gives no `now`.
const clock = ref(Date.now())
let tick: ReturnType<typeof setInterval> | null = null
function stopTick(): void {
  if (tick) clearInterval(tick)
  tick = null
}
watch(
  () => props.running && props.now === undefined,
  (on) => {
    stopTick()
    if (on) {
      clock.value = Date.now()
      tick = setInterval(() => (clock.value = Date.now()), 1000)
    }
  },
  { immediate: true },
)
onBeforeUnmount(stopTick)

watch(
  () => props.running,
  (on) => {
    open.value = on
    showAll.value = false
  },
)

const tools = computed(() => props.steps.flatMap((s) => (s.kind === "tool" ? [s.tool] : [])))
const toolCount = computed(() => tools.value.length)
const failed = computed(() => tools.value.filter((t) => t.state === "error").length)
const stateWord = computed(() => {
  if (props.running) return "running"
  if (props.error && failed.value === 0) return "error"
  return "done"
})
const bad = computed(() => failed.value > 0 || !!props.error)
const timeText = computed(() => {
  if (props.running) {
    const ms = stepsTime(props.steps, true, props.now ?? clock.value)
    return ms > 0 ? elapsed(ms) : ""
  }
  const ms = stepsTime(props.steps, false, 0)
  return ms > 0 ? seconds(ms) : ""
})
const hidden = computed(() =>
  props.running && !showAll.value ? Math.max(0, props.steps.length - LIVE_ITEMS) : 0,
)
const items = computed(() => props.steps.slice(hidden.value))
</script>

<template>
  <div data-slot="steps-block" class="rounded-md border bg-card">
    <button
      type="button"
      class="flex min-h-11 w-full items-center gap-2 rounded-md px-3 text-left text-sm text-muted-foreground"
      :aria-expanded="open"
      :aria-controls="bodyId"
      @click="open = !open"
    >
      <Spinner v-if="running" aria-hidden="true" class="size-4" />
      <XIcon v-else-if="bad" aria-hidden="true" class="size-4 text-destructive" />
      <CheckIcon v-else aria-hidden="true" class="size-4 text-success" />
      <span>{{ toolCount === 1 ? "1 step" : toolCount + " steps" }}</span> ·
      <span>{{ stateWord }}</span>
      <template v-if="failed > 0">
        · <span>{{ failed }} failed</span></template
      >
      <template v-if="timeText !== ''">
        · <span class="font-mono">{{ timeText }}</span></template
      >
    </button>
    <Trace v-if="open" :id="bodyId" class="flex flex-col gap-1 px-3 pb-3">
      <button
        v-if="hidden > 0"
        type="button"
        class="min-h-11 self-start text-sm text-muted-foreground underline"
        @click="showAll = true"
      >
        {{ hidden === 1 ? "1 earlier step" : hidden + " earlier steps" }}
      </button>
      <template v-for="(step, i) in items" :key="i">
        <ToolLine
          v-if="step.kind === 'tool'"
          :tool="step.tool"
          :selected="selected === step.tool.call"
          @select="emit('tool', step.tool)"
        />
        <p v-else class="whitespace-pre-wrap text-sm text-muted-foreground">{{ step.text }}</p>
      </template>
    </Trace>
  </div>
</template>
