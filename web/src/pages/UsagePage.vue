<script setup lang="ts">
import { CircleDollarSignIcon } from "@lucide/vue"
import { computed, ref } from "vue"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { TableCell, TableRow } from "@/components/ui/table"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { api } from "../api/client"
import type { CronUsageView, DailyView, UsageAll, UsageModelRow, UsageView } from "../api/types.gen"
import DataTable from "../components/DataTable.vue"
import DailyCostChart from "../components/usage/DailyCostChart.vue"
import ListSection from "../components/ListSection.vue"
import PageHeader from "../components/PageHeader.vue"
import StateBlock from "../components/StateBlock.vue"
import type { Column } from "../lib/table"
import { useLiveData } from "../lib/live"
import { millions, usd } from "../lib/format"
import { session } from "../stores/session"

type Range = "today" | "7d" | "30d" | "all" | "session"

const ranges: { id: Range; label: string }[] = [
  { id: "today", label: "Today" },
  { id: "7d", label: "7 days" },
  { id: "30d", label: "30 days" },
  { id: "all", label: "All" },
  { id: "session", label: "This session" },
]

const range = ref<Range>("30d")
const usage = ref<UsageView | null>(null)
const daily = ref<DailyView>({ range: "", from: "", to: "", days: [] })
const cron = ref<CronUsageView>({ range: "", jobs: [], flagged: [] })

let seq = 0

// Loads the usage, the daily view, and the cron view for the range that is on now.
async function load(): Promise<void> {
  const mine = ++seq
  try {
    const r = range.value
    const all = await api<UsageAll>("GET", `/api/usage?range=${r}`)
    // A newer request has won: drop the late answer.
    if (mine !== seq) return
    usage.value = all.usage
    daily.value = all.daily
    cron.value = all.cron
  } catch (e) {
    if (mine !== seq) return
    throw e
  }
}

const { stale, updatedAt, refresh, state, error, status: loadStatus, reset } = useLiveData(load)

function pick(r: Range): void {
  range.value = r
  // A running load of the old range must not write to the page.
  seq++
  reset()
  void refresh()
}

const rows = computed(() => usage.value?.rows ?? [])
const sum = (f: (r: UsageModelRow) => number) => rows.value.reduce((a, r) => a + f(r), 0)
const totalCalls = computed(() => sum((r) => r.calls))
const totalIn = computed(() => sum((r) => r.in))
const totalOut = computed(() => sum((r) => r.out))
const totalCached = computed(() => sum((r) => r.cached))
const unpricedCalls = computed(() =>
  rows.value.filter((r) => !r.priced).reduce((a, r) => a + r.calls, 0),
)
const hit = computed(() =>
  totalIn.value > 0 ? `${Math.round((totalCached.value / totalIn.value) * 100)}%` : "—",
)

const columns: Column[] = [
  { key: "model", label: "Model", type: "text" },
  { key: "provider", label: "Provider", type: "text" },
  { key: "calls", label: "Calls", type: "num" },
  { key: "in", label: "In", type: "num" },
  { key: "cached", label: "Cached", type: "num", optional: true },
  { key: "write", label: "Write", type: "num", optional: true },
  { key: "hit", label: "Hit", type: "num", optional: true },
  { key: "out", label: "Out", type: "num" },
  { key: "tok", label: "Tok/s", type: "num", optional: true },
  { key: "cost", label: "Cost", type: "num" },
]
const tableRows = computed(() =>
  rows.value.map((r) => ({
    key: r.model + "\u0000" + r.provider,
    model: r.model,
    provider: r.provider,
    calls: r.calls,
    in: millions(r.in),
    cached: millions(r.cached),
    write: millions(r.write),
    hit: r.hit_known ? `${r.hit_pct}%` : "—",
    out: millions(r.out),
    tok: r.tok_per_sec ? Math.round(r.tok_per_sec) : "—",
    cost: usd(r.usd, { unpriced: !r.priced }),
  })),
)

const cronColumns: Column[] = [
  { key: "name", label: "Job", type: "text" },
  { key: "cost", label: "Cost", type: "num" },
  { key: "flagged", label: "Flagged", type: "num" },
]
const cronRows = computed(() =>
  cron.value.jobs.map((j) => {
    const n = cron.value.flagged.filter((f) => f.job_id === j.job_id).length
    return {
      job_id: j.job_id,
      name: j.job_name,
      deleted: !j.job_name,
      cost: usd(j.usd, { unpriced: j.unpriced }),
      flagged: n,
    }
  }),
)
// The total of the cron table. It shows in the footer of each page and is not a job row.
const cronTotal = computed(() => {
  const jobs = cron.value.jobs
  const m = cron.value.flagged.length
  return {
    name: `Total · ${jobs.length} ${jobs.length === 1 ? "job" : "jobs"}`,
    cost: usd(
      jobs.reduce((a, j) => a + j.usd, 0),
      { unpriced: jobs.some((j) => j.unpriced) },
    ),
    flagged: m,
  }
})
</script>

<template>
  <div class="mx-auto flex w-full max-w-6xl flex-col gap-5 p-4 md:p-6">
    <PageHeader page="usage" :updated-at="updatedAt" :stale="stale" @refresh="refresh">
      <template #action>
        <ToggleGroup
          type="single"
          variant="outline"
          aria-label="Range"
          :model-value="range"
          @update:model-value="(v) => v && pick(v as Range)"
        >
          <ToggleGroupItem v-for="r in ranges" :key="r.id" :value="r.id">
            {{ r.label }}
          </ToggleGroupItem>
        </ToggleGroup>
      </template>
    </PageHeader>

    <StateBlock v-if="state === 'loading'" state="loading" shape="cards" />
    <StateBlock
      v-else-if="state === 'error'"
      state="error"
      :text="error"
      :status="loadStatus"
      @action="refresh"
    />
    <StateBlock
      v-else-if="rows.length === 0"
      state="empty"
      text="No usage in this range."
      action="Show 30 days"
      @action="pick('30d')"
    />
    <template v-else>
      <div class="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <Card>
          <CardHeader>
            <CardDescription>Spend</CardDescription>
            <CardTitle class="font-mono text-2xl tabular-nums">{{
              usd(usage!.total_usd, { digits: 2, unpriced: usage!.unpriced })
            }}</CardTitle>
          </CardHeader>
          <CardContent v-if="unpricedCalls > 0" class="text-xs text-muted-foreground"
            >{{ unpricedCalls }} calls have no price</CardContent
          >
        </Card>
        <Card>
          <CardHeader>
            <CardDescription>Calls</CardDescription>
            <CardTitle class="text-2xl tabular-nums">{{ totalCalls }}</CardTitle>
          </CardHeader>
          <CardContent class="text-xs text-muted-foreground"
            >across {{ rows.length }} models</CardContent
          >
        </Card>
        <Card>
          <CardHeader>
            <CardDescription>Tokens in · out</CardDescription>
            <CardTitle class="font-mono text-2xl tabular-nums"
              >{{ millions(totalIn) }} · {{ millions(totalOut) }}</CardTitle
            >
          </CardHeader>
        </Card>
        <Card>
          <CardHeader>
            <CardDescription>Cache hit</CardDescription>
            <CardTitle class="text-2xl tabular-nums">{{ hit }}</CardTitle>
          </CardHeader>
          <CardContent class="text-xs text-muted-foreground"
            >{{ usage!.compactions }} compactions</CardContent
          >
        </Card>
      </div>

      <p v-if="range === 'session'" class="text-muted-foreground">
        This session: {{ session.title || "New session" }}
      </p>

      <DailyCostChart
        v-else
        :daily="daily.days"
        :range="range"
        :from="daily.from"
        :to="daily.to"
        :flagged="cron.flagged"
      />

      <ListSection title="Usage by model" :count="tableRows.length">
        <DataTable
          :columns="columns"
          :rows="tableRows"
          row-key="key"
          page-key="usage-models"
          page-label="Usage by model"
        >
          <template #cell-model="{ value }"
            ><span class="font-mono">{{ value }}</span></template
          >
        </DataTable>
      </ListSection>

      <template v-if="range !== 'session'">
        <section aria-label="Cron cost by job" class="flex flex-col gap-2">
          <ListSection
            title="Cron cost by job"
            :count="cronRows.length"
            empty-text="No cron cost in this range."
          >
            <DataTable
              :columns="cronColumns"
              :rows="cronRows"
              row-key="job_id"
              page-key="usage-cron"
              page-label="Cron cost by job"
            >
              <template #cell-name="{ row }">
                <span v-if="row.deleted" class="text-muted-foreground">Deleted job</span>
                <router-link v-else :to="{ name: 'job', params: { id: String(row.job_id) } }">{{
                  row.name
                }}</router-link>
              </template>
              <template #cell-flagged="{ value }"
                ><span v-if="Number(value) > 0" class="inline-flex items-center gap-1"
                  ><CircleDollarSignIcon class="size-3.5 text-warning" /><span class="sr-only">{{
                    "cost alert "
                  }}</span
                  >{{ value }}</span
                ><template v-else>—</template></template
              >
              <template v-if="cronRows.length" #footer>
                <TableRow>
                  <TableCell
                    ><b>{{ cronTotal.name }}</b></TableCell
                  >
                  <TableCell class="text-right tabular-nums">{{ cronTotal.cost }}</TableCell>
                  <TableCell class="text-right tabular-nums"
                    ><span
                      v-if="Number(cronTotal.flagged) > 0"
                      class="inline-flex items-center gap-1"
                      ><CircleDollarSignIcon class="size-3.5 text-warning" /><span
                        class="sr-only"
                        >{{ "cost alert " }}</span
                      >{{ cronTotal.flagged }}</span
                    ><template v-else>—</template></TableCell
                  >
                </TableRow>
              </template>
            </DataTable>
          </ListSection>
        </section>

        <Card v-if="cron.flagged.length > 0" role="region" aria-labelledby="usage-flagged">
          <CardHeader><CardTitle id="usage-flagged">Flagged runs</CardTitle></CardHeader>
          <CardContent class="flex flex-col gap-2">
            <div v-for="(f, i) in cron.flagged" :key="i" class="flex items-center gap-2">
              <router-link v-if="f.job_name" :to="{ name: 'job', params: { id: f.job_id } }">{{
                f.job_name
              }}</router-link>
              <span v-else class="text-muted-foreground">Deleted job</span>
              <span class="flex-1 text-muted-foreground"
                >{{ f.at.slice(0, 10) }} · {{ usd(f.usd) }} · median {{ usd(f.median) }}</span
              >
            </div>
          </CardContent>
        </Card>
      </template>
    </template>
  </div>
</template>
