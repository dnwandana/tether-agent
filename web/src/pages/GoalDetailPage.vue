<script setup lang="ts">
import { computed, ref, watch } from "vue"
import { ChevronLeftIcon } from "@lucide/vue"
import { useRoute, useRouter } from "vue-router"
import { api, ApiError } from "../api/client"
import type { GoalDetail } from "../api/types.gen"
import { useCommand } from "../lib/command"
import { useLiveData } from "../lib/live"
import { timeOrDash } from "../lib/format"
import { fullTime } from "../lib/time"
import { confirm, toast } from "../stores/ui"
import DetailLayout from "../components/DetailLayout.vue"
import StateBlock from "../components/StateBlock.vue"
import DataTable from "../components/DataTable.vue"
import SidePanel from "../components/SidePanel.vue"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Progress } from "@/components/ui/progress"
import { cn } from "@/lib/utils"
import type { Column } from "../lib/table"

const route = useRoute()
const router = useRouter()
const sid = computed(() => String(route.params.session))
const { run } = useCommand()
const d = ref<GoalDetail | null>(null)
const missing = ref(false)
const setText = ref("")
const gateFull = ref("")
const gateText = ref("")
const subText = ref("")
const tab = ref("contract")
const waitOpen = ref(false)
const pid = ref("")
const reason = ref("")

const SOURCES: Record<string, string> = { dashboard: "Dashboard", telegram: "Telegram", cli: "CLI" }
const label = computed(() => (d.value ? (SOURCES[d.value.row.source] ?? d.value.row.source) : ""))

const own = computed(() => !!d.value?.row.can_resume)
const remote = computed(() => !!d.value && d.value.row.can_stop && !d.value.row.can_resume)
const cli = computed(() => d.value?.row.source === "cli")

// Adds --session for a goal of another session, so the command acts on that goal.
function scoped(cmd: string): string {
  return remote.value ? `${cmd} --session ${sid.value}` : cmd
}

// Returns the time text, or a dash when there is no time.
const parked = computed(() => !!d.value && d.value.row.status === "active" && d.value.row.waiting)
const hasContract = computed(() => {
  const g = d.value
  return (
    !!g &&
    [g.outcome, g.verification, g.constraints, g.boundaries, g.stop_when].some((s) => s !== "")
  )
})
const contract = computed(() => {
  const g = d.value
  if (!g) return []
  return [
    ["Outcome", g.outcome],
    ["Verification", g.verification],
    ["Constraints", g.constraints],
    ["Boundaries", g.boundaries],
    ["Stop when", g.stop_when],
  ]
})
const pct = computed(() => {
  const r = d.value?.row
  return r && r.max_turns > 0 ? Math.min(100, Math.round((r.turns_used / r.max_turns) * 100)) : 0
})
const gateCols: Column[] = [
  { key: "command", label: "Command", type: "text" },
  { key: "timeout", label: "Timeout", type: "num" },
  { key: "retries", label: "Retries", type: "num" },
  { key: "exit", label: "Last exit", type: "num" },
  { key: "tail", label: "Output tail", type: "block" },
  { key: "actions", label: "", type: "act", width: "7rem" },
]
const gateRows = computed(() =>
  (d.value?.gates ?? []).map((g, i) => ({
    ...g,
    n: i + 1,
    timeout: `${g.timeout_seconds} s`,
    retries: `${g.attempts} / ${g.max_retries}`,
    exit: g.last_exit_code,
    tail: g.last_output_tail,
  })),
)

const CHIP_TONE: Record<string, "ok" | "warn" | "danger" | "neutral"> = {
  active: "ok",
  parked: "warn",
  paused: "warn",
  done: "ok",
  cleared: "neutral",
}
// The chip shows "parked" for an active goal that waits, else the status.
const chip = computed<{ text: string; tone: "ok" | "warn" | "danger" | "neutral" } | undefined>(
  () => {
    const g = d.value
    if (!g) return undefined
    const text = parked.value ? "parked" : g.row.status
    return { text, tone: CHIP_TONE[text] ?? "neutral" }
  },
)
// The facts line. The "Waits on" fact is the alarm of a parked goal, so it shows outside the tabs.
const facts = computed<{ label: string; value: string; tone?: "warn" | "danger" }[]>(() => {
  const g = d.value
  if (!g) return []
  const list: { label: string; value: string; tone?: "warn" | "danger" }[] = [
    { label: "Turns", value: `${g.row.turns_used} / ${g.row.max_turns}` },
    {
      label: "Last verdict",
      value: (g.last_verdict || "—") + (g.last_reason ? ` · ${g.last_reason}` : ""),
    },
    { label: "Session", value: `${g.row.title} · ${label.value}` },
  ]
  if (parked.value) list.push({ label: "Waits on", value: g.row.wait_target, tone: "warn" })
  return list
})
const tabs = computed<{ id: string; label: string; count?: number }[]>(() => [
  { id: "contract", label: "Contract" },
  { id: "subgoals", label: "Subgoals", count: d.value?.subgoals.length ?? 0 },
  { id: "gates", label: "Gates", count: d.value?.gates.length ?? 0 },
  { id: "times", label: "Times" },
])
// The menu has the less used actions. Clear is last.
const menu = computed<{ label: string; act: string; danger?: boolean }[]>(() => {
  if (own.value) {
    const list: { label: string; act: string; danger?: boolean }[] = []
    if (parked.value) list.push({ label: "Unwait", act: "unwait" })
    list.push({ label: "Wait…", act: "wait" })
    list.push({ label: hasContract.value ? "Draft again" : "Draft", act: "draft" })
    list.push({ label: "Clear", act: "clear", danger: true })
    return list
  }
  if (remote.value) return [{ label: "Clear", act: "clear", danger: true }]
  return []
})

async function load(): Promise<void> {
  try {
    d.value = await api<GoalDetail>("GET", `/api/goals/${encodeURIComponent(sid.value)}`)
    missing.value = false
  } catch (e) {
    missing.value = e instanceof ApiError && e.status === 404
    // A 404 after a passed load means the goal is gone. Clear the old goal for the not-found state.
    if (missing.value) {
      d.value = null
      reset()
    }
    throw e
  }
}

const { stale, updatedAt, refresh, state, error, status, reset } = useLiveData(load, {
  events: ["goal.state"],
  filter: (_n, data) => (data as { session_id?: string }).session_id === sid.value,
})

async function command(text: string): Promise<void> {
  await run(text)
  await refresh()
}

async function pause(): Promise<void> {
  await command(scoped("/goal pause"))
}

async function resume(): Promise<void> {
  await command("/goal resume")
}

async function unwait(): Promise<void> {
  await command("/goal unwait")
}

async function clearGoal(): Promise<void> {
  const ok = await confirm({
    title: "Clear the goal?",
    body: "The goal stops, and its budget, gates, and subgoals are cleared.",
    confirmLabel: "Clear the goal",
    danger: true,
  })
  if (ok) await command(scoped("/goal clear"))
}

async function setGoal(): Promise<void> {
  const t = setText.value.trim()
  if (!t) return
  setText.value = ""
  // The "--" makes the text a goal, even when it starts with a verb like "pause".
  await command(`/goal -- ${t}`)
}

async function draft(): Promise<void> {
  if (d.value) await command(`/goal draft ${d.value.row.goal}`)
}

async function removeSubgoal(i: number): Promise<void> {
  if (!d.value) return
  await command(scoped(`/subgoal remove ${i + 1} ${d.value.subgoal_hashes[i]}`))
}

async function removeGate(i: number): Promise<void> {
  if (!d.value) return
  const ok = await confirm({
    title: "Remove this gate?",
    body: "The judge no longer runs this command.",
    confirmLabel: "Remove",
    danger: true,
    items: [d.value.gates[i].command],
  })
  if (ok) await command(scoped(`/goal gate remove ${i + 1} ${d.value.gate_hashes[i]}`))
}

async function clearSubgoals(): Promise<void> {
  const ok = await confirm({
    title: "Remove all subgoals?",
    body: "Each subgoal of this goal is removed.",
    confirmLabel: "Clear all",
    danger: true,
  })
  if (ok) await command(scoped("/subgoal clear"))
}

async function clearGates(): Promise<void> {
  const ok = await confirm({
    title: "Remove all gates?",
    body: "Each gate of this goal is removed.",
    confirmLabel: "Clear all",
    danger: true,
  })
  if (ok) await command(scoped("/goal gate clear"))
}

async function addGate(): Promise<void> {
  const c = gateText.value.trim()
  if (!c) return
  gateText.value = ""
  await command(`/goal gate add ${c}`)
}

async function addSubgoal(): Promise<void> {
  const t = subText.value.trim()
  if (!t) return
  subText.value = ""
  await command(`/subgoal ${t}`)
}

function onMenu(act: string): void {
  if (act === "unwait") void unwait()
  else if (act === "wait") waitOpen.value = true
  else if (act === "draft") void draft()
  else if (act === "clear") void clearGoal()
}

function closeWait(): void {
  waitOpen.value = false
  pid.value = ""
  reason.value = ""
}

async function wait(): Promise<void> {
  const p = pid.value.trim()
  if (!/^\d+$/.test(p)) {
    toast("Enter the PID as digits.", "warn")
    return
  }
  const r = reason.value.trim()
  closeWait()
  await command(r ? `/goal wait ${p} ${r}` : `/goal wait ${p}`)
}

// The page stays mounted for a short time after the user leaves it. Load only on the goal route.
watch(
  () => route.params.session,
  () => {
    if (route.name !== "goal") return
    // Drop the old goal, so scoped() never mixes the new session with the old goal.
    d.value = null
    missing.value = false
    reset()
    void refresh()
  },
)
</script>

<template>
  <div class="mx-auto flex w-full max-w-6xl flex-col gap-5 p-4 md:p-6">
    <template v-if="!d || state === 'loading' || missing || state === 'error'">
      <RouterLink
        class="inline-flex items-center gap-1 text-sm text-muted-foreground hover:text-foreground"
        :to="{ name: 'goals' }"
        ><ChevronLeftIcon class="size-4" />Goals</RouterLink
      >
      <StateBlock v-if="state === 'loading'" state="loading" shape="cards" />
      <StateBlock
        v-else-if="missing"
        state="empty"
        :text="error"
        action="Back to Goals"
        @action="router.push({ name: 'goals' })"
      />
      <StateBlock
        v-else
        state="error"
        :text="error"
        :status="status"
        action="Retry"
        @action="refresh"
      />
    </template>
    <div v-else :aria-busy="stale || undefined">
      <DetailLayout
        v-model:tab="tab"
        parent="goals"
        :title="d.row.goal"
        :chip="chip"
        :facts="facts"
        :tabs="tabs"
        :menu="menu.length ? menu : undefined"
        :updated-at="updatedAt"
        :stale="stale"
        @refresh="refresh"
        @menu="onMenu"
      >
        <template #action>
          <template v-if="own">
            <Button v-if="d.row.status === 'paused'" variant="secondary" @click="resume">
              Resume (new budget)
            </Button>
            <Button v-else-if="d.row.status === 'active'" variant="secondary" @click="pause">
              Pause
            </Button>
          </template>
          <template v-else-if="remote">
            <Button v-if="d.row.status === 'active'" variant="secondary" @click="pause">
              Pause
            </Button>
          </template>
          <Badge v-else variant="outline">read-only</Badge>
        </template>
        <template #aside>
          <Progress :model-value="pct" aria-label="Turns used" />
          <div v-if="own" class="flex gap-2">
            <Input
              v-model="setText"
              aria-label="New goal"
              placeholder="A new goal text"
              @keydown.enter="setGoal"
            />
            <Button variant="secondary" size="sm" @click="setGoal">Set</Button>
          </div>
          <Alert v-if="remote">
            <AlertDescription>To resume, set, or wait, send /goal in that chat.</AlertDescription>
          </Alert>
          <Alert v-else-if="cli">
            <AlertDescription>This goal runs in tether chat. Change it there.</AlertDescription>
          </Alert>
        </template>
        <div v-if="tab === 'contract'">
          <dl v-if="hasContract" class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-sm">
            <template v-for="[k, v] in contract" :key="k">
              <dt class="text-muted-foreground">{{ k }}</dt>
              <dd>{{ v }}</dd>
            </template>
          </dl>
          <StateBlock v-else state="empty" text="No contract." />
        </div>
        <div v-else-if="tab === 'subgoals'" class="flex flex-col gap-2">
          <div v-if="(own || remote) && d.subgoals.length > 0" class="flex justify-end">
            <Button variant="ghost" size="sm" @click="clearSubgoals">Clear all</Button>
          </div>
          <div v-for="(s, i) in d.subgoals" :key="i" class="flex items-center gap-2">
            <span class="text-muted-foreground">{{ i + 1 }}</span>
            <span class="flex-1">{{ s }}</span>
            <Button v-if="own || remote" variant="ghost" size="sm" @click="removeSubgoal(i)">
              Remove
            </Button>
          </div>
          <div v-if="own" class="flex gap-2">
            <Input v-model="subText" placeholder="Add a subgoal" @keydown.enter="addSubgoal" />
            <Button variant="secondary" size="sm" @click="addSubgoal">Add</Button>
          </div>
        </div>
        <div v-else-if="tab === 'gates'" class="flex flex-col gap-3">
          <div class="flex flex-wrap items-baseline gap-2">
            <span class="text-sm text-muted-foreground"
              >Commands that must pass before the judge can say “done”.</span
            >
            <Button
              v-if="(own || remote) && d.gates.length > 0"
              variant="ghost"
              size="sm"
              @click="clearGates"
            >
              Clear all
            </Button>
          </div>
          <DataTable
            :columns="gateCols"
            :rows="gateRows"
            row-key="n"
            page-key="goal-gates"
            page-label="Gates"
          >
            <template #cell-command="{ row }"
              ><code class="block truncate font-mono text-sm" :title="String(row.command)">{{
                row.command
              }}</code></template
            >
            <template #cell-exit="{ row }">
              <span :class="cn(row.exit !== null && row.exit !== 0 && 'text-destructive')">{{
                row.exit === null ? "—" : row.exit
              }}</span>
            </template>
            <template #cell-tail="{ row }">
              <span class="font-mono whitespace-pre-wrap">{{
                String(row.tail ?? "")
                  .split("\n")
                  .slice(-2)
                  .join("\n")
              }}</span>
              <Button
                v-if="String(row.tail ?? '').split('\n').length > 2"
                variant="ghost"
                size="sm"
                @click="gateFull = String(row.tail ?? '')"
              >
                Show all
              </Button>
            </template>
            <template #cell-actions="{ row }">
              <Button
                v-if="own || remote"
                variant="ghost"
                size="sm"
                @click="removeGate(Number(row.n) - 1)"
              >
                Remove
              </Button>
            </template>
          </DataTable>
          <div v-if="own" class="flex gap-2">
            <Input
              v-model="gateText"
              class="font-mono"
              placeholder="Add a gate, for example: go vet ./..."
              @keydown.enter="addGate"
            />
            <Button variant="secondary" size="sm" @click="addGate">Add gate</Button>
          </div>
        </div>
        <dl v-else-if="tab === 'times'" class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-sm">
          <dt class="text-muted-foreground">Last turn</dt>
          <dd>
            <span class="whitespace-nowrap" :title="fullTime(d.row.last_turn_at)">{{
              timeOrDash(d.row.last_turn_at)
            }}</span>
          </dd>
          <dt class="text-muted-foreground">Changed</dt>
          <dd>
            <span class="whitespace-nowrap" :title="fullTime(d.row.updated_at)">{{
              timeOrDash(d.row.updated_at)
            }}</span>
          </dd>
          <template v-if="parked">
            <dt class="text-muted-foreground">Waits on</dt>
            <dd>{{ d.row.wait_target }}</dd>
            <dt class="text-muted-foreground">Reason</dt>
            <dd>{{ d.waiting_reason || "—" }}</dd>
            <dt class="text-muted-foreground">Since</dt>
            <dd>
              <span class="whitespace-nowrap" :title="fullTime(d.waiting_since)">{{
                timeOrDash(d.waiting_since)
              }}</span>
            </dd>
            <dt class="text-muted-foreground">Ends at the latest</dt>
            <dd>
              <span class="whitespace-nowrap" :title="fullTime(d.waiting_until)">{{
                timeOrDash(d.waiting_until)
              }}</span>
            </dd>
          </template>
        </dl>
        <template #after>
          <p class="text-xs text-muted-foreground">
            Parse failures {{ d.parse_failures }} · transport failures {{ d.transport_failures }} ·
            turn failures {{ d.turn_failures }}
          </p>
        </template>
      </DetailLayout>
      <SidePanel :open="gateFull !== ''" title="Gate output" @close="gateFull = ''">
        <pre class="overflow-auto whitespace-pre-wrap rounded-md bg-muted p-3 font-mono text-sm">{{
          gateFull
        }}</pre>
      </SidePanel>
      <SidePanel
        :open="waitOpen"
        title="Wait on a background process"
        :dirty="pid !== '' || reason !== ''"
        @close="closeWait"
      >
        <p class="text-sm text-muted-foreground">
          The goal parks until the process ends, at most 30 minutes.
        </p>
        <FieldGroup>
          <Field>
            <FieldLabel for="goal-wait-pid">PID</FieldLabel>
            <Input
              id="goal-wait-pid"
              v-model="pid"
              data-field="pid"
              inputmode="numeric"
              @input="pid = pid.replace(/\D/g, '')"
            />
          </Field>
          <Field>
            <FieldLabel for="goal-wait-reason">Reason</FieldLabel>
            <Input id="goal-wait-reason" v-model="reason" data-field="reason" />
          </Field>
        </FieldGroup>
        <Button @click="wait">Wait</Button>
      </SidePanel>
    </div>
  </div>
</template>
