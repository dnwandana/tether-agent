<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, type Component } from "vue"
import {
  BotIcon,
  GitBranchIcon,
  GlobeIcon,
  SquareTerminalIcon,
  TriangleAlertIcon,
} from "@lucide/vue"
import { retryNow } from "../api/stream"
import { Button, buttonVariants } from "@/components/ui/button"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Switch } from "@/components/ui/switch"
import { guardOutside } from "@/lib/layer"
import { cn } from "@/lib/utils"
import { usd } from "../lib/format"
import { GLYPH_TONE_CLASS } from "../lib/glyphs"
import { ICONS } from "../lib/icons"
import { status } from "../stores/status"
import { isSecure, prefs, setTheme, type Theme } from "../stores/ui"

const open = defineModel<boolean>("open", { required: true })

const THEME_ROWS: { value: Theme; label: string; icon: Component }[] = [
  { value: "system", label: "System", icon: ICONS.monitor },
  { value: "dark", label: "Dark", icon: ICONS.moon },
  { value: "light", label: "Light", icon: ICONS.sun },
]
const ROW = "flex min-h-11 w-full items-center justify-start gap-2 px-4"

const spend = computed(() => usd(status.spend24h, { unpriced: status.unpriced, digits: 2 }))

const runningList = computed(() => {
  const parts: { icon: Component; n: string; word: string }[] = []
  if (status.running_batches > 0)
    parts.push({
      icon: GitBranchIcon,
      n: String(status.running_batches),
      word: "delegation batches",
    })
  if (status.running_acp > 0)
    parts.push({ icon: BotIcon, n: String(status.running_acp), word: "ACP sessions" })
  if (status.running_shell > 0)
    parts.push({
      icon: SquareTerminalIcon,
      n: String(status.running_shell),
      word: "background processes",
    })
  if (status.browser_on) parts.push({ icon: GlobeIcon, n: "", word: "browser" })
  return parts
})

// The offline time as m:ss. The timer runs only while the stream is "reconnecting".
const now = ref(Date.now())
let tick: ReturnType<typeof setInterval> | null = null
function stopTick(): void {
  if (tick) clearInterval(tick)
  tick = null
}
watch(
  () => status.stream,
  (s) => {
    stopTick()
    if (s === "reconnecting") {
      now.value = Date.now()
      tick = setInterval(() => (now.value = Date.now()), 1000)
    }
  },
  { immediate: true },
)
const offlineFor = computed(() => {
  const sec = Math.max(0, Math.floor((now.value - (status.offlineSince ?? now.value)) / 1000))
  return `${Math.floor(sec / 60)}:${String(sec % 60).padStart(2, "0")}`
})

const canAskNotify = ref(isSecure() && globalThis.Notification?.permission === "default")

// Asks for the notification permission. Only the button calls it.
function askPermission(): void {
  canAskNotify.value = false
  try {
    void globalThis.Notification.requestPermission()
  } catch {
    // A browser can block the request.
  }
}

// The sheet is for a phone. A wide screen has the status bar, so the sheet closes there.
const wideMq = globalThis.matchMedia?.("(min-width: 600px)")
function onWide(e: { matches: boolean }): void {
  if (e.matches) open.value = false
}
onMounted(() => {
  if (wideMq?.matches) open.value = false
  wideMq?.addEventListener?.("change", onWide)
})
onBeforeUnmount(() => {
  stopTick()
  wideMq?.removeEventListener?.("change", onWide)
})
</script>

<template>
  <Sheet v-model:open="open">
    <SheetContent
      side="bottom"
      :aria-describedby="undefined"
      class="max-h-[85dvh] pb-[env(safe-area-inset-bottom)]"
      @pointer-down-outside="guardOutside"
      @interact-outside="guardOutside"
    >
      <SheetHeader>
        <SheetTitle>Status</SheetTitle>
      </SheetHeader>
      <div
        data-slot="status-body"
        class="flex min-h-0 flex-1 flex-col gap-1 overflow-y-auto px-2 pb-2"
      >
        <RouterLink
          :to="{ name: 'models' }"
          :class="cn(buttonVariants({ variant: 'ghost' }), ROW)"
          @click="open = false"
        >
          <span class="text-muted-foreground">Model</span>{{ " " }}
          <template v-if="status.fallback">
            <TriangleAlertIcon :class="GLYPH_TONE_CLASS.warn" aria-hidden="true" />
            <span class="sr-only">fallback</span>{{ " " }}
            <b class="font-mono">{{ status.model }}</b
            >{{ " " }}
            <span>fallback answers · {{ status.fallback_cause }}</span>
          </template>
          <template v-else>
            <b class="font-mono">{{ status.model }}</b
            >{{ " " }}
            <span class="text-muted-foreground">{{ status.entry }}</span>
          </template>
        </RouterLink>
        <RouterLink
          :to="{ name: 'system' }"
          :class="cn(buttonVariants({ variant: 'ghost' }), ROW)"
          @click="open = false"
        >
          <span class="text-muted-foreground">Running work</span>{{ " " }}
          <b>{{ status.running }} running</b>
          <template v-for="p in runningList" :key="p.word">
            {{ " "
            }}<span class="text-muted-foreground inline-flex items-center gap-0.5">
              <component :is="p.icon" aria-hidden="true" />{{ p.n
              }}<span class="sr-only">{{ p.word }}</span>
            </span>
          </template>
        </RouterLink>
        <RouterLink
          :to="{ name: 'usage' }"
          :class="cn(buttonVariants({ variant: 'ghost' }), ROW)"
          @click="open = false"
        >
          <span class="text-muted-foreground">Spend 24 h</span>{{ " " }}
          <b class="font-mono">{{ spend }}</b>
        </RouterLink>
        <div
          v-if="status.stream === 'reconnecting'"
          class="text-warning flex min-h-11 items-center gap-2 px-4"
        >
          <span>Offline {{ offlineFor }}</span>
          <Button variant="outline" size="sm" @click="retryNow">Try now</Button>
        </div>
        <div role="group" aria-label="Theme" class="flex flex-col gap-1">
          <Button
            v-for="t in THEME_ROWS"
            :key="t.value"
            variant="ghost"
            :class="ROW"
            :aria-pressed="prefs.theme === t.value"
            :data-active="prefs.theme === t.value ? '' : undefined"
            @click="setTheme(t.value)"
          >
            <component :is="t.icon" aria-hidden="true" />
            {{ t.label }}
          </Button>
        </div>
        <div class="flex min-h-11 items-center justify-between gap-2 px-4">
          <label for="status-sheet-sound">Sound on a new card</label>
          <Switch
            id="status-sheet-sound"
            :model-value="prefs.sound"
            @update:model-value="(v) => (prefs.sound = v)"
          />
        </div>
        <Button v-if="canAskNotify" variant="ghost" :class="ROW" @click="askPermission">
          <component :is="ICONS.bell" aria-hidden="true" />
          Turn on notifications…
        </Button>
      </div>
    </SheetContent>
  </Sheet>
</template>
