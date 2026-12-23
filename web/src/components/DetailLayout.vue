<script setup lang="ts">
import { computed, watch } from "vue"
import { RouterLink, useRoute, useRouter } from "vue-router"
import { CircleAlertIcon, CircleCheckIcon, ChevronLeftIcon, TriangleAlertIcon } from "@lucide/vue"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { GLYPH_TONE_CLASS } from "../lib/glyphs"
import { pageLabel, type PageName } from "../lib/pages"
import { listLink } from "../stores/ui"
import RowMenu from "./RowMenu.vue"
import Tabs from "./Tabs.vue"

type Tone = "ok" | "warn" | "danger" | "neutral"

const props = defineProps<{
  parent: PageName
  title: string
  chip?: { text: string; tone: Tone }
  facts?: { label: string; value: string; tone?: "warn" | "danger" }[]
  tabs?: { id: string; label: string; count?: number }[]
  menu?: { label: string; act: string; danger?: boolean }[]
  updatedAt?: Date | null
  stale?: boolean
}>()
const emit = defineEmits<{ refresh: []; menu: [act: string] }>()
const tab = defineModel<string>("tab")

const route = useRoute()
const router = useRouter()

const CHIP_CLASS: Record<Tone, string> = {
  ok: GLYPH_TONE_CLASS.ok,
  warn: GLYPH_TONE_CLASS.warn,
  danger: GLYPH_TONE_CLASS.bad,
  neutral: GLYPH_TONE_CLASS.muted,
}
const CHIP_ICON = {
  ok: CircleCheckIcon,
  warn: TriangleAlertIcon,
  danger: CircleAlertIcon,
  neutral: null,
} as const
function factClass(tone?: "warn" | "danger"): string {
  return tone ? FACT_CLASS[tone] : ""
}
const FACT_CLASS: Record<"warn" | "danger", string> = {
  warn: GLYPH_TONE_CLASS.warn,
  danger: GLYPH_TONE_CLASS.bad,
}

// The tab query is the source of truth. An unknown value selects the first tab.
const active = computed(() => {
  const list = props.tabs ?? []
  const q = route.query.tab
  const id = Array.isArray(q) ? q[0] : q
  if (typeof id === "string" && list.some((t) => t.id === id)) return id
  return list[0]?.id ?? ""
})

function select(id: string): void {
  if (id === active.value) return
  void router.replace({ query: { ...route.query, tab: id } })
}

// The model write is unconditional, because Vue skips a write that does not change the model.
watch(
  active,
  (a) => {
    if (a) tab.value = a
  },
  { immediate: true },
)
watch(tab, (v) => {
  if (!v || v === active.value) return
  if ((props.tabs ?? []).some((t) => t.id === v)) select(v)
  else tab.value = active.value
})
// An unknown tab query changes to the tab that shows. A route to another page, for example the
// list after a delete, keeps its own tab query.
const ownRoute = route.name
watch(
  () => route.query.tab,
  (q) => {
    const id = Array.isArray(q) ? q[0] : q
    if (route.name !== ownRoute) return
    if (typeof id === "string" && active.value !== "" && id !== active.value) {
      void router.replace({ query: { ...route.query, tab: active.value } })
    }
  },
  { immediate: true },
)

const tabModel = computed({
  get: () => active.value,
  set: (id: string) => select(id),
})

const time = computed(() => {
  const d = props.updatedAt
  if (!(d instanceof Date)) return ""
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`
})
</script>

<template>
  <div data-slot="detail-layout" class="flex flex-col gap-3">
    <nav aria-label="Breadcrumb">
      <ol class="flex items-center gap-1 text-sm text-muted-foreground">
        <li>
          <RouterLink
            :to="listLink(parent)"
            class="inline-flex items-center gap-1 hover:underline max-tab:min-h-11"
          >
            <ChevronLeftIcon class="size-4" aria-hidden="true" />{{ pageLabel(parent) }}
          </RouterLink>
        </li>
        <li aria-current="page" class="truncate text-foreground">{{ title }}</li>
      </ol>
    </nav>
    <div class="flex flex-wrap items-center gap-2">
      <h1 class="text-xl font-semibold tracking-tight">{{ title }}</h1>
      <Badge
        v-if="chip"
        variant="outline"
        data-part="chip"
        :data-tone="chip.tone"
        :class="CHIP_CLASS[chip.tone]"
      >
        <component :is="CHIP_ICON[chip.tone]" v-if="CHIP_ICON[chip.tone]" aria-hidden="true" />
        {{ chip.text }}
      </Badge>
      <slot name="action" />
      <RowMenu v-if="menu && menu.length" :items="menu" @select="(a) => emit('menu', a)" />
      <span
        data-part="live"
        class="inline-flex items-center gap-2 text-xs text-muted-foreground"
        :aria-busy="stale"
      >
        <span v-if="time" class="font-mono">Updated {{ time }} · </span>
        <Button
          v-if="updatedAt !== undefined"
          type="button"
          variant="ghost"
          size="xs"
          @click="emit('refresh')"
          >Refresh</Button
        >
        <Button
          as="a"
          variant="ghost"
          size="icon-xs"
          href="https://github.com/dnwandana/tether-agent/wiki/Dashboard#pages"
          target="_blank"
          rel="noreferrer"
          title="docs/wiki/Dashboard.md#pages"
          aria-label="Help for the pages: docs/wiki/Dashboard.md#pages"
          >?</Button
        >
      </span>
    </div>
    <p
      v-if="facts && facts.length"
      data-part="facts"
      class="font-mono text-sm text-muted-foreground"
    >
      <template v-for="(fact, i) in facts" :key="fact.label">
        <template v-if="i > 0"> · </template>
        <span data-fact
          >{{ fact.label }} <span :class="factClass(fact.tone)">{{ fact.value }}</span></span
        >
      </template>
    </p>
    <slot name="aside" />
    <Tabs v-if="tabs && tabs.length" v-model="tabModel" :tabs="tabs">
      <slot />
    </Tabs>
    <slot v-else />
    <slot name="after" />
  </div>
</template>
