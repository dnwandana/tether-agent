<script setup lang="ts">
import { CircleDollarSignIcon } from "@lucide/vue"
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import type { DayRow, FlaggedRow } from "../../api/types.gen"
import { usd } from "../../lib/format"
import { dayLabel } from "../../lib/time"
import {
  bucketKeys,
  bucketOf,
  formatTick,
  grainFor,
  labelStep,
  niceMax,
} from "../../lib/usagechart"

const props = defineProps<{
  daily: DayRow[]
  range: string
  from: string
  to: string
  flagged: FlaggedRow[]
}>()

const table = ref(false)

// Returns "Nov 2026" for a month key and "Nov 19" for a day key.
function label(key: string): string {
  if (key.length === 7) {
    const [y, m] = key.split("-").map(Number)
    return new Date(Date.UTC(y, m - 1, 1)).toLocaleDateString("en-US", {
      month: "short",
      year: "numeric",
      timeZone: "UTC",
    })
  }
  return dayLabel(key)
}

// The first and the last day of the chart: the range of the answer, else the data.
const span = computed(() => {
  const days = props.daily.map((d) => d.day).sort()
  return {
    from: props.from || days[0] || "",
    to: props.to || days[days.length - 1] || "",
  }
})
const grain = computed(() => grainFor(props.range, span.value.from, span.value.to))

type Group = {
  total: number
  unpriced: boolean
  inTok: number
  outTok: number
  top: string
  topUsd: number
  parts: Map<string, { model: string; cls: string; usd: number }>
}

function empty(): Group {
  return {
    total: 0,
    unpriced: false,
    inTok: 0,
    outTok: 0,
    top: "",
    topUsd: -1,
    parts: new Map(),
  }
}

// The largest total of a bucket, before the bars are built.
const top = computed(() => {
  const sums = new Map<string, number>()
  for (const d of props.daily) {
    const k = bucketOf(d.day, grain.value)
    sums.set(k, (sums.get(k) ?? 0) + d.usd)
  }
  return niceMax(Math.max(0, ...sums.values()))
})

// The fill of each chart series. Series 1 uses the text color, because series 4 uses the green of success.
const SERIES: Record<string, string> = {
  s1: "bg-foreground",
  s2: "bg-info",
  s3: "bg-warning",
  s4: "bg-success",
  s5: "bg-destructive",
  s6: "bg-muted-foreground",
}

// Groups the daily rows by bar key, oldest first. An empty bucket stays in the list. The 5 largest models get s1 to s5. Each other
// model joins the series Other (s6).
const bars = computed(() => {
  const totals = new Map<string, number>()
  for (const d of props.daily) totals.set(d.model, (totals.get(d.model) ?? 0) + d.usd)
  const order = [...totals.entries()].sort((a, b) => b[1] - a[1]).map(([m]) => m)
  const series = (m: string) => {
    const i = order.indexOf(m)
    return i < 5 ? { name: m, cls: `s${i + 1}` } : { name: "Other", cls: "s6" }
  }
  const flaggedKeys = new Set(props.flagged.map((f) => bucketOf(f.at.slice(0, 10), grain.value)))
  const groups = new Map<string, Group>()
  for (const key of bucketKeys(span.value.from, span.value.to, grain.value))
    groups.set(key, empty())
  for (const d of props.daily) {
    const key = bucketOf(d.day, grain.value)
    const g = groups.get(key) ?? empty()
    g.total += d.usd
    g.unpriced = g.unpriced || d.unpriced
    g.inTok += d.in
    g.outTok += d.out
    if (d.usd > g.topUsd) {
      g.top = d.model
      g.topUsd = d.usd
    }
    const sr = series(d.model)
    const part = g.parts.get(sr.name) ?? { model: sr.name, cls: sr.cls, usd: 0 }
    part.usd += d.usd
    g.parts.set(sr.name, part)
    groups.set(key, g)
  }
  return [...groups.entries()]
    .sort((a, b) => a[0].localeCompare(b[0]))
    .map(([key, g]) => ({
      key,
      label: label(key),
      total: g.total,
      unpriced: g.unpriced,
      inTok: g.inTok,
      outTok: g.outTok,
      top: g.top,
      spike: flaggedKeys.has(key),
      parts: [...g.parts.values()].map((p) => ({
        model: p.model,
        cls: p.cls,
        usd: p.usd,
        pct: (p.usd / top.value) * 100,
      })),
    }))
})

const chartCard = ref<HTMLElement | null>(null)
const sbarsEl = ref<HTMLElement | null>(null)
const width = ref(600)
const chartHeight = ref(170)
const ticks = computed(() => {
  const t = top.value
  return (chartHeight.value < 160 ? [t, 0] : [t, t / 2, 0]).map(formatTick)
})
const step = computed(() => labelStep(bars.value.length, width.value))

// The label width in px that labelStep reserves.
const LABEL_PX = 56
// The first and the last label grow inward by their full width, so a middle label keeps room
// for one and a half labels from each end. The count is in bars.
const endGap = computed(() => {
  const pitch = width.value / Math.max(1, bars.value.length)
  return Math.max(step.value, Math.ceil((1.5 * LABEL_PX) / pitch - 0.5))
})

// Returns true when the bar at index i gets a date label.
function showLabel(i: number): boolean {
  const n = bars.value.length
  if (i === 0 || i === n - 1) return true
  return i % step.value === 0 && i >= endGap.value && n - 1 - i >= endGap.value
}

let observer: ResizeObserver | null = null
function stopObserver(): void {
  observer?.disconnect()
  observer = null
}
watch(chartCard, (el) => {
  stopObserver()
  if (!el || typeof ResizeObserver === "undefined") return
  observer = new ResizeObserver((entries) => {
    // The labels share the bar area, which is narrower than the card by the padding and
    // the tick column. Use the card width only when the bar area has no width.
    const box = sbarsEl.value
    const pad = box ? parseFloat(getComputedStyle(box).paddingLeft) || 0 : 0
    const area = box ? box.clientWidth - pad : 0
    const w = area > 0 ? area : (entries[entries.length - 1]?.contentRect.width ?? 0)
    if (w > 0) width.value = w
    const h = sbarsEl.value?.clientHeight ?? 0
    if (h > 0) chartHeight.value = h
  })
  observer.observe(el)
})

const tipIndex = ref(-1)
const tipLeft = ref(8)
const tipEl = ref<HTMLElement | null>(null)

// Opens the tooltip of bar i. It never closes the tooltip.
function openTip(i: number, bar: HTMLElement): void {
  tipIndex.value = i
  const card = chartCard.value
  if (!card) return
  const tipW = tipEl.value?.offsetWidth || 200
  const c = card.getBoundingClientRect()
  const r = bar.getBoundingClientRect()
  const left = r.left - c.left + r.width / 2 - tipW / 2
  tipLeft.value = Math.max(8, Math.min(left, c.width - tipW - 8))
}

// Keeps the tooltip on the bar under a finger that moves over the bars.
function follow(e: PointerEvent): void {
  if (tipIndex.value < 0) return
  const bar = document.elementFromPoint?.(e.clientX, e.clientY)?.closest<HTMLElement>("[data-i]")
  if (bar?.dataset.i !== undefined) openTip(Number(bar.dataset.i), bar)
}

function onKey(e: KeyboardEvent): void {
  if (e.key === "Escape") tipIndex.value = -1
}
function onDown(e: Event): void {
  if (!chartCard.value?.contains(e.target as Node)) tipIndex.value = -1
}
onMounted(() => {
  document.addEventListener("keydown", onKey)
  document.addEventListener("pointerdown", onDown)
})
onBeforeUnmount(() => {
  document.removeEventListener("keydown", onKey)
  document.removeEventListener("pointerdown", onDown)
  stopObserver()
})

const legend = computed(() => {
  const seen = new Map<string, string>()
  for (const b of bars.value)
    for (const p of b.parts) if (!seen.has(p.model)) seen.set(p.model, p.cls)
  return [...seen.entries()]
    .map(([model, cls]) => ({ model, cls }))
    .sort((a, b) => a.cls.localeCompare(b.cls))
})
</script>

<template>
  <Card :ref="(c) => (chartCard = (c as any)?.$el ?? null)" class="relative">
    <CardHeader class="flex flex-row flex-wrap items-center gap-3">
      <CardTitle>Spend per day</CardTitle>
      <span
        v-for="l in legend"
        :key="l.model"
        data-legend
        class="inline-flex items-center gap-1.5 text-xs text-muted-foreground"
        ><i :data-series="l.cls" :class="cn('size-2.5 rounded-sm', SERIES[l.cls])" />{{
          l.model
        }}</span
      >
      <Button variant="ghost" size="sm" @click="table = !table">
        {{ table ? "View as chart" : "View as table" }}
      </Button>
    </CardHeader>
    <CardContent>
      <Table v-if="table">
        <TableCaption class="sr-only">Spend per day</TableCaption>
        <TableHeader>
          <TableRow>
            <TableHead>Day</TableHead>
            <TableHead>Total</TableHead>
            <TableHead>Tokens in · out</TableHead>
            <TableHead>Top model</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          <TableRow v-for="b in bars" :key="b.key">
            <TableCell>{{ b.label }}</TableCell>
            <TableCell>{{ usd(b.total, { digits: 2 }) }}</TableCell>
            <TableCell>{{ b.inTok }} · {{ b.outTok }}</TableCell>
            <TableCell>{{ b.top }}</TableCell>
          </TableRow>
        </TableBody>
      </Table>
      <template v-else>
        <div
          ref="sbarsEl"
          data-chart="bars"
          class="relative flex h-[170px] items-end gap-1 pl-11 max-tab:gap-0.5 max-tab:pl-8.5"
          @pointermove="follow"
        >
          <div
            data-axis="y"
            class="absolute inset-y-0 left-0 flex w-10 flex-col justify-between text-right font-mono text-[11px] text-muted-foreground max-tab:w-7.5"
          >
            <span v-for="t in ticks" :key="t">{{ t }}</span>
          </div>
          <button
            v-for="(b, i) in bars"
            :key="b.key"
            type="button"
            class="relative flex h-full min-w-1 flex-1 flex-col-reverse rounded-none p-0 hover:brightness-110 focus-visible:outline-2 focus-visible:outline-ring"
            :data-i="i"
            :aria-label="`${b.label}: ${usd(b.total, { digits: 2 })}`"
            @pointerenter="openTip(i, $event.currentTarget as HTMLElement)"
            @click="openTip(i, $event.currentTarget as HTMLElement)"
          >
            <CircleDollarSignIcon
              v-if="b.spike"
              data-spike
              class="absolute -top-[18px] left-1/2 size-3.5 -translate-x-1/2 text-warning"
            />
            <i
              v-for="p in b.parts"
              :key="p.model"
              :data-series="p.cls"
              :class="cn('block w-full last:rounded-t-[3px]', SERIES[p.cls])"
              :style="{ height: `${p.pct}%` }"
            />
          </button>
        </div>
        <div
          data-axis="x"
          class="flex gap-1 pl-11 font-mono text-xs text-muted-foreground max-tab:gap-0.5 max-tab:pl-8.5"
        >
          <span
            v-for="(b, i) in bars"
            :key="b.key"
            class="flex min-w-1 flex-1 justify-center whitespace-nowrap first:justify-start last:justify-end"
            >{{ showLabel(i) ? b.label : "" }}</span
          >
        </div>
      </template>
    </CardContent>
    <div
      v-if="tipIndex >= 0 && bars[tipIndex]"
      ref="tipEl"
      role="tooltip"
      class="absolute top-12 z-10 min-w-40 rounded-md border bg-popover px-2.5 py-2 text-popover-foreground shadow-md"
      :style="{ left: tipLeft + 'px' }"
    >
      <b>{{ bars[tipIndex].label }}</b>
      <div v-for="p in bars[tipIndex].parts" :key="p.model" class="text-xs">
        {{ p.model }} {{ usd(p.usd) }}
      </div>
      <div class="text-xs">
        <b>Total {{ usd(bars[tipIndex].total, { unpriced: bars[tipIndex].unpriced }) }}</b>
      </div>
    </div>
  </Card>
</template>
