<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from "vue"
import type { ToolView } from "../../api/types.gen"
import { api } from "../../api/client"
import { session } from "../../stores/session"
import { toast } from "../../stores/ui"
import { turn } from "../../stores/turn"
import { cards } from "../../stores/cards"
import { status } from "../../stores/status"
import { Badge } from "@/components/ui/badge"
import { Separator } from "@/components/ui/separator"
import { MODES, toolIcon, modeDefaultMark } from "../../lib/glyphs"
import { seconds } from "../../lib/format"
import PanelFrame from "../PanelFrame.vue"
import ToolResult from "./ToolResult.vue"

const props = defineProps<{ open: boolean; tool: ToolView | null }>()
const emit = defineEmits<{ close: [] }>()

// The detail copy of the selected tool: after "Show all", or for a finished execute_code
// call, because only the detail route has the inner calls. It is null for another call.
const full = ref<ToolView | null>(null)
// True after "Show all": the drawer then shows the full text of the detail copy.
const fullText = ref(false)
const shownTool = computed(() => {
  const t = props.tool
  const d = full.value
  if (!t || !d || d.call !== t.call) return t
  if (fullText.value) return d
  // A script keeps its own text and takes only the inner calls and the interrupted state. The
  // route can answer before the agent saves the tool row, and then its text is empty. The
  // route also answers for the first call of a repeated id, so other args mean another call.
  if (d.args !== t.args) return t
  return { ...t, calls: d.calls, state: d.state === "interrupted" ? d.state : t.state }
})

// Loads the detail route of a tool call: the full text of a cut result, and the inner
// calls of a script.
async function load(call: string, all: boolean): Promise<void> {
  const sid = session.id
  try {
    const v = await api<ToolView>(
      "GET",
      "/api/sessions/" + encodeURIComponent(sid) + "/tools/" + encodeURIComponent(call),
    )
    // A late answer for another call or another session does not replace the copy.
    if (props.tool?.call !== call || session.id !== sid) return
    full.value = v
    if (all) fullText.value = true
  } catch (e) {
    toast(e instanceof Error ? e.message : String(e), "error")
  }
}

// Loads the full text of a tool result that the server cut at 16 KB.
function showAll(t: ToolView): Promise<void> {
  return load(t.call, true)
}

watch(
  [() => props.tool?.call, () => props.tool?.name, () => props.tool?.state],
  ([call, name, state]) => {
    full.value = null
    fullText.value = false
    if (call && name === "execute_code" && state !== "running") void load(call, false)
  },
  { immediate: true },
)

const argsText = computed(() => {
  const raw = props.tool?.args ?? ""
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
})
// The state of the call. "interrupted" is a script with no tool row and no running turn.
const state = computed(() =>
  shownTool.value?.state === "interrupted" ? "interrupted" : (props.tool?.state ?? ""),
)
const stateText = computed(() =>
  state.value === "running" || state.value === "error" || state.value === "interrupted"
    ? state.value
    : "done",
)
const stateClass = computed(() =>
  state.value === "running"
    ? "text-info"
    : state.value === "error" || state.value === "interrupted"
      ? "text-destructive"
      : "text-success",
)
const duration = computed(() => {
  const ms = props.tool?.duration_ms ?? 0
  return ms > 0 ? seconds(ms) : "—"
})
// The icon and the label of the current mode. An unknown mode shows as typed.
const mode = computed(() => MODES[status.mode] ?? null)
const modelLabel = computed(() =>
  status.entry ? `${status.model} (${status.entry})` : status.model,
)

// A side panel on Chat takes the side column, so the drawer closes.
function onPanelOpen(): void {
  if (props.open) emit("close")
}

onMounted(() => {
  document.addEventListener("tether:panel-open", onPanelOpen)
})
onUnmounted(() => {
  document.removeEventListener("tether:panel-open", onPanelOpen)
})
</script>

<template>
  <PanelFrame
    :open="open"
    title="Turn details"
    dock-query="(min-width: 1024px)"
    @request-close="emit('close')"
  >
    <div class="flex flex-col gap-3 text-sm">
      <template v-if="tool">
        <div class="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
          Tool call
        </div>
        <div class="flex items-center gap-2">
          <component :is="toolIcon(tool.name)" class="size-4 shrink-0" />
          <b class="font-mono font-semibold">{{ tool.name }}</b>
          <Badge variant="outline" :class="stateClass">{{ stateText }}</Badge>
        </div>
        <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
          <dt>Call ID</dt>
          <dd class="font-mono">{{ tool.call }}</dd>
          <dt>Duration</dt>
          <dd>{{ duration }}</dd>
        </dl>
        <div class="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
          Arguments
        </div>
        <pre
          class="overflow-x-auto whitespace-pre-wrap rounded-md border bg-muted p-3 font-mono text-xs"
          >{{ argsText }}</pre>
        <div class="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
          Result
        </div>
        <div v-if="tool.state === 'running'" class="text-muted-foreground">No result yet.</div>
        <ToolResult v-else :tool="shownTool ?? tool" @show-all="showAll" />
      </template>
      <div v-else class="text-muted-foreground">
        Select a tool line to see its full arguments and its result.
      </div>
      <Separator />
      <div class="text-xs font-semibold uppercase tracking-wide text-muted-foreground">
        This session
      </div>
      <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
        <dt>Mode</dt>
        <dd class="flex items-center gap-1">
          <template v-if="mode"
            ><component :is="mode.icon" class="size-4" /> {{ mode.label
            }}{{ modeDefaultMark(status.mode_default) }}</template
          >
          <template v-else>{{ status.mode }}</template>
        </dd>
        <dt>Model</dt>
        <dd>{{ modelLabel }}</dd>
        <dt>Effort</dt>
        <dd>{{ session.effort || "default" }}</dd>
        <dt>Waiting cards</dt>
        <dd>{{ cards.open.length }}</dd>
        <dt>Queue</dt>
        <dd>{{ turn.queue.length }}</dd>
      </dl>
    </div>
  </PanelFrame>
</template>
