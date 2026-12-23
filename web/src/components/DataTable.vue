<script setup lang="ts" generic="T extends object">
import { useElementSize } from "@vueuse/core"
import { computed, onBeforeUnmount, onMounted, ref, useSlots, watch } from "vue"
import StateBlock from "@/components/StateBlock.vue"
import TablePager from "@/components/TablePager.vue"
import {
  Table,
  TableBody,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import type { PageSize } from "@/lib/pager"
import { clampPage, readSize, writeSize } from "@/lib/pager"
import type { Column } from "@/lib/table"
import type { PhonePlace } from "@/lib/table"
import { cellSlot, columnType, phonePlace, tableMinRem } from "@/lib/table"
import { cn } from "@/lib/utils"

const props = withDefaults(
  defineProps<{
    columns: Column[]
    rows: T[]
    rowKey: keyof T & string
    cardsBelow?: number
    pageKey: string
    pageLabel: string
    total?: number
    page?: number
    size?: PageSize
    loading?: boolean
    emptyText?: string
  }>(),
  { cardsBelow: 600, emptyText: "No rows to show." },
)
const emit = defineEmits<{
  "row-click": [row: T]
  "update:page": [page: number]
  "update:size": [size: PageSize]
}>()
defineSlots<
  {
    footer(): unknown
  } & {
    [K in `cell-${string}`]?: (props: { row: T; value: unknown }) => unknown
  }
>()

const slots = useSlots()
const server = computed(() => props.total !== undefined)
const ownPage = ref(1)
const ownSize = ref<PageSize>(readSize(props.pageKey))
const curPage = computed(() => props.page ?? ownPage.value)
const curSize = computed(() => props.size ?? ownSize.value)
const count = computed(() => props.total ?? props.rows.length)
const shown = computed(() =>
  server.value
    ? props.rows
    : props.rows.slice((curPage.value - 1) * curSize.value, curPage.value * curSize.value),
)
const wrap = ref<HTMLElement | null>(null)

// Sets the page and tells the parent. The clamp uses it with no scroll.
function movePage(p: number): void {
  ownPage.value = p
  emit("update:page", p)
}

// Scrolls the top of the table into view, only when the top is above the visible part of the
// nearest .scroll box (or above the viewport when there is no box).
function scrollTop(): void {
  const el = wrap.value
  if (!el) return
  const box = el.closest(".scroll")
  const top = box ? box.getBoundingClientRect().top : 0
  if (el.getBoundingClientRect().top < top) el.scrollIntoView({ block: "start" })
}

// Handles a page change of the pager.
function onPage(p: number): void {
  movePage(p)
  scrollTop()
}

// Handles a size change of the pager. It keeps the size only when the size prop is not set.
function onSize(n: PageSize): void {
  if (props.size === undefined) {
    ownSize.value = n
    writeSize(props.pageKey, n)
  }
  emit("update:size", n)
  movePage(1)
}

// Moves to the last page when the browser rows shrink, for example after a Remove or a live
// reload. At mount it also moves a page from the URL that is beyond the end, but not before
// the rows are loaded. The parent clamps in server mode.
watch(
  () => props.rows.length,
  (n, old) => {
    if (server.value) return
    if (old === undefined && n === 0) return
    const p = clampPage(curPage.value, n, curSize.value)
    if (p !== curPage.value) movePage(p)
  },
  { immediate: true },
)

let mql: MediaQueryList | null = null

// Returns the media query list, or null when matchMedia does not exist.
function query(cardsBelow: number): MediaQueryList | null {
  const mm = (globalThis as { matchMedia?: (q: string) => MediaQueryList }).matchMedia
  if (typeof mm !== "function") return null
  return mm.call(globalThis, `(max-width: ${cardsBelow - 1}px)`)
}

// Returns true when the viewport is narrower than cardsBelow px.
function narrow(cardsBelow: number): boolean {
  return query(cardsBelow)?.matches ?? false
}

const phone = ref(narrow(props.cardsBelow))

function onChange(e: MediaQueryListEvent) {
  phone.value = e.matches
}

onMounted(() => {
  mql = query(props.cardsBelow)
  mql?.addEventListener?.("change", onChange)
})
onBeforeUnmount(() => {
  mql?.removeEventListener?.("change", onChange)
  mql = null
})

const { width } = useElementSize(wrap)

// Returns the size of 1 rem in px.
function remPx(): number {
  return parseFloat(getComputedStyle(document.documentElement).fontSize) || 16
}

// Optional columns show in the phone layout, before the first measure, and while the full table fits.
const withOptional = computed(
  () =>
    phone.value || width.value === 0 || width.value >= tableMinRem(props.columns, true) * remPx(),
)
const minRem = computed(() => tableMinRem(props.columns, withOptional.value))

const cols = computed(() =>
  props.columns
    .map((c, at) => ({ c, at }))
    .filter(({ c }) => withOptional.value || !c.optional)
    .map(({ c, at }, i) => {
      const type = columnType(c)
      const fixed = type === "num" || type === "date" || type === "badge"
      return {
        ...c,
        type,
        place: phonePlace(c, at, props.columns),
        first: i === 0,
        num: type === "num",
        act: type === "act",
        colWidth: c.width ?? (fixed ? `${tableMinRem([c], true)}rem` : undefined),
        label2: i === 0 || type === "act" ? "" : c.label,
      }
    }),
)

// The phone list parts above the meta line, in place order, so a screen reader reads them in the
// order of the screen. The flex order classes put each part in place.
const PLACE_RANK: Record<string, number> = { title: 1, chip: 2, end: 3, line: 4 }
const partCols = computed(() =>
  cols.value
    .filter((c) => c.place in PLACE_RANK)
    .sort((a, b) => PLACE_RANK[a.place]! - PLACE_RANK[b.place]!),
)
const metaCols = computed(() => cols.value.filter((c) => c.place === "meta"))
const underCols = computed(() => cols.value.filter((c) => c.place === "under"))

const PART_CLASS: Record<string, string> = {
  title: "order-1 min-w-0 flex-1 font-medium",
  chip: "order-2 shrink-0",
  end: "order-3 shrink-0",
  line: "order-4 basis-full",
  under: "order-6 basis-full",
}
// A form control or 2 buttons in a cell moves the cell under the row. The page slot keeps its
// markup, and CSS moves the cell.
const WHOLE =
  "has-[:is(input,select,textarea,[role=group],[role=switch],[role=checkbox],button~button)]:order-last has-[:is(input,select,textarea,[role=group],[role=switch],[role=checkbox],button~button)]:basis-full"

// Returns the classes of a part of a phone list row.
function partClass(place: PhonePlace): string {
  const base = PART_CLASS[place] ?? ""
  return place === "under" ? base : cn(base, WHOLE)
}

// Returns the meta cells of a row that show. A cell with no slot and an empty value is left out.
function metaOf(row: T) {
  return metaCols.value.filter((c) => {
    const v = cell(row, c.key)
    // A slot can draw a value that is not a field of the row, or a value that is not text.
    if (slotOf(c.key)) return !(c.key in row) || (v !== null && v !== undefined && v !== "")
    return plain(v) !== ""
  })
}

// Returns the slot of a cell, or undefined.
function slotOf(key: string): unknown {
  return slots[cellSlot(key)]
}

// Returns the value of a cell. This is the only cast of the file: a column key is not always a
// field of the row.
function cell(row: T, key: string): unknown {
  return (row as Record<string, unknown>)[key]
}

// Returns the text of a cell with no slot. Only a string or a number is a readable value.
function plain(v: unknown): string {
  return typeof v === "string" || typeof v === "number" ? String(v) : ""
}
</script>

<template>
  <div ref="wrap" data-slot="data-table" class="@container flex flex-col gap-2">
    <StateBlock v-if="shown.length === 0" state="empty" :text="emptyText" />
    <Table
      v-else-if="!phone"
      data-layout="table"
      class="table-fixed min-w-(--table-min)"
      :style="{ '--table-min': `${minRem}rem` }"
    >
      <colgroup>
        <col
          v-for="c in cols"
          :key="c.key"
          :style="c.colWidth ? { width: c.colWidth } : undefined"
        />
      </colgroup>
      <TableHeader>
        <TableRow>
          <TableHead
            v-for="c in cols"
            :key="c.key"
            :class="cn(c.num && 'text-right tabular-nums', c.act && 'text-right')"
          >
            {{ c.label }}
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        <TableRow
          v-for="row in shown"
          :key="String(row[props.rowKey])"
          @click="emit('row-click', row)"
        >
          <TableCell
            v-for="c in cols"
            :key="c.key"
            :data-l="c.label2"
            :data-first="c.first ? '' : undefined"
            :data-act-col="c.act ? '' : undefined"
            :title="
              !$slots[cellSlot(c.key)] && c.type === 'text'
                ? plain(cell(row, c.key)) || undefined
                : undefined
            "
            :class="
              cn(
                c.num && 'text-right tabular-nums',
                c.type === 'text' && 'overflow-hidden text-ellipsis',
                c.type === 'wrap' && 'overflow-hidden whitespace-normal',
                c.type === 'block' && 'whitespace-normal',
                c.act && 'text-right',
              )
            "
          >
            <div v-if="c.act" class="inline-flex items-center justify-end gap-2">
              <slot
                v-if="$slots[cellSlot(c.key)]"
                :name="cellSlot(c.key)"
                :row="row"
                :value="cell(row, c.key)"
              />
              <template v-else>{{ plain(cell(row, c.key)) }}</template>
            </div>
            <slot
              v-else-if="$slots[cellSlot(c.key)]"
              :name="cellSlot(c.key)"
              :row="row"
              :value="cell(row, c.key)"
            />
            <template v-else>{{ plain(cell(row, c.key)) }}</template>
          </TableCell>
        </TableRow>
      </TableBody>
      <TableFooter v-if="$slots.footer"><slot name="footer" /></TableFooter>
    </Table>
    <template v-else>
      <ul data-layout="rows" :aria-label="pageLabel" class="flex flex-col">
        <li
          v-for="row in shown"
          :key="String(row[props.rowKey])"
          class="flex min-h-11 flex-wrap items-center gap-x-2 gap-y-1 border-b py-2"
          @click="emit('row-click', row)"
        >
          <div
            v-for="c in partCols"
            :key="c.key"
            :data-place="c.place"
            :class="
              cn(
                partClass(c.place),
                c.place === 'line' && 'whitespace-normal wrap-anywhere',
                c.num && 'tabular-nums',
              )
            "
          >
            <div v-if="c.place === 'end'" class="inline-flex items-center justify-end gap-2">
              <slot
                v-if="$slots[cellSlot(c.key)]"
                :name="cellSlot(c.key)"
                :row="row"
                :value="cell(row, c.key)"
              />
              <template v-else>{{ plain(cell(row, c.key)) }}</template>
            </div>
            <slot
              v-else-if="$slots[cellSlot(c.key)]"
              :name="cellSlot(c.key)"
              :row="row"
              :value="cell(row, c.key)"
            />
            <template v-else>{{ plain(cell(row, c.key)) }}</template>
          </div>
          <p
            v-if="metaOf(row).length > 0"
            data-place="meta"
            class="order-5 basis-full truncate font-mono text-xs text-muted-foreground"
          >
            <template v-for="(c, n) in metaOf(row)" :key="c.key">
              <template v-if="n > 0"><span aria-hidden="true"> ·</span>{{ " " }}</template>
              <span>
                <span class="sr-only">{{ c.label }}: </span>
                <slot
                  v-if="$slots[cellSlot(c.key)]"
                  :name="cellSlot(c.key)"
                  :row="row"
                  :value="cell(row, c.key)"
                />
                <template v-else>{{ plain(cell(row, c.key)) }}</template>
              </span>
            </template>
          </p>
          <div
            v-for="c in underCols"
            :key="c.key"
            data-place="under"
            :class="cn(partClass('under'), c.num && 'tabular-nums')"
          >
            <slot
              v-if="$slots[cellSlot(c.key)]"
              :name="cellSlot(c.key)"
              :row="row"
              :value="cell(row, c.key)"
            />
            <template v-else>{{ plain(cell(row, c.key)) }}</template>
          </div>
        </li>
      </ul>
      <Table v-if="$slots.footer">
        <TableFooter><slot name="footer" /></TableFooter>
      </Table>
    </template>
    <TablePager
      :page="curPage"
      :size="curSize"
      :total="count"
      :label="pageLabel"
      :loading="loading"
      @update:page="onPage"
      @update:size="onSize"
    />
  </div>
</template>
