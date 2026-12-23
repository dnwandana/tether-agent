<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue"
import { useRoute, useRouter } from "vue-router"
import { ArrowDownIcon } from "@lucide/vue"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { api, ApiError } from "../api/client"
import type { SkillDetailView, TaskView } from "../api/types.gen"
import DataTable from "../components/DataTable.vue"
import DetailLayout from "../components/DetailLayout.vue"
import FileViewer from "../components/FileViewer.vue"
import ResultNote from "../components/ResultNote.vue"
import SidePanel from "../components/SidePanel.vue"
import StateBlock from "../components/StateBlock.vue"
import { friendlyError } from "../lib/errors"
import { useLiveData } from "../lib/live"
import { renderDocument } from "../lib/markdown"
import { useSkillAction, type SkillAction } from "../lib/skillaction"
import { TONE, chips, lastReadText, type Tone } from "../lib/skills"
import { taskEnded } from "../lib/task"
import type { Column } from "../lib/table"
import { timeOrDash } from "../lib/format"
import { fullTime } from "../lib/time"
import type { ResultNoteData } from "../lib/command"
import { confirm, isSecure, listLink, toast, ui } from "../stores/ui"

const LOST = "The gateway restarted. The result of the task is lost."

const route = useRoute()
const router = useRouter()
const view = ref<SkillDetailView | null>(null)
const note = ref<ResultNoteData | null>(null)
const forceOffer = ref<"update" | null>(null)
const manual = ref<{ findings: string } | null>(null)
const { start, verbs, verdictTone, busy } = useSkillAction({
  onDone: (verb, _name, _ok, t) => settle(t, actionOf(verb)),
})
// A new task clears the note and the offers of the task before it.
watch(
  () => busy.value?.id,
  (id) => {
    if (!id) return
    note.value = null
    forceOffer.value = null
    manual.value = null
  },
  { flush: "sync" },
)
const file = ref<{ path: string; line: number | null } | null>(null)

const name = computed(() => String(route.params.name))
const html = computed(() => renderDocument(view.value?.body ?? ""))
const hasLock = computed(
  () => !!view.value && (view.value.skill.source !== "" || view.value.installed_at !== ""),
)
// The curator never archives a hub, bundled, or external skill, so no Keep switch shows for it.
const canKeep = computed(
  () =>
    !!view.value &&
    view.value.skill.source === "" &&
    !view.value.skill.actions.includes("reset") &&
    view.value.skill.trust !== "external",
)
const scanned = computed(() => !!view.value && view.value.skill.trust !== "builtin")

const findingColumns: Column[] = [
  { key: "description", label: "Finding", type: "text" },
  { key: "category", label: "Category", type: "text", optional: true },
  { key: "pattern", label: "Pattern", type: "text" },
  { key: "where", label: "File", type: "text" },
  { key: "severity", label: "Severity", type: "badge" },
  { key: "match", label: "Match", type: "text", optional: true },
]
const findingRows = computed(() =>
  (view.value?.findings ?? []).map((x, i) => ({
    ...x,
    key: String(i),
    where: `${x.file}:${x.line}`,
  })),
)

function severityTone(s: string): Tone {
  return s === "high" || s === "critical" ? "bad" : "warn"
}

// Returns true when the route can open the file. Other paths are refused by the server.
function canOpen(path: string): boolean {
  return !!view.value && view.value.files.includes(path)
}

function openFile(path: string, line: number | null): void {
  file.value = { path, line }
}

// The severities from the worst to the least.
const SEVERITIES = ["critical", "high", "medium", "low"]
// The Files card shows this many files before "Show all".
const FILES_SHOWN = 8
const allFiles = ref(false)

function rank(sev: string): number {
  const i = SEVERITIES.indexOf(sev)
  return i < 0 ? SEVERITIES.length : i
}

// Returns the finding count and the worst severity of each file with findings.
const flags = computed<Map<string, { n: number; worst: string }>>(() => {
  const m = new Map<string, { n: number; worst: string }>()
  for (const x of view.value?.findings ?? []) {
    const cur = m.get(x.file)
    if (!cur) m.set(x.file, { n: 1, worst: x.severity })
    else {
      cur.n++
      if (rank(x.severity) < rank(cur.worst)) cur.worst = x.severity
    }
  }
  return m
})

// Puts the files with findings first, so that "Show all" never hides a flagged file.
// Each group is in name order.
const files = computed<string[]>(() => {
  const all = view.value?.files ?? []
  const flagged = all.filter((p) => flags.value.has(p)).sort((a, b) => a.localeCompare(b))
  const rest = all.filter((p) => !flags.value.has(p)).sort((a, b) => a.localeCompare(b))
  return [...flagged, ...rest]
})

// Returns the count of each severity from the worst, for example "1 critical, 2 high".
const severityText = computed<string>(() => {
  const count = new Map<string, number>()
  for (const x of view.value?.findings ?? [])
    count.set(x.severity, (count.get(x.severity) ?? 0) + 1)
  const known = SEVERITIES.filter((s) => count.has(s))
  const other = [...count.keys()].filter((s) => !SEVERITIES.includes(s))
  return [...known, ...other].map((s) => `${count.get(s)} ${s}`).join(", ")
})

// Returns the text after "Used by:". null means that the server could not read the jobs.
const usedBy = computed<string>(() => {
  const jobs = view.value?.cron_jobs
  if (jobs == null) return "unknown"
  return jobs.length > 0 ? jobs.join(", ") : "no cron jobs"
})

type ChipTone = "ok" | "warn" | "danger" | "neutral"

const chip = computed<{ text: string; tone: ChipTone } | undefined>(() => {
  const v = view.value
  if (!v || !scanned.value || !v.skill.verdict) return undefined
  const t = verdictTone(v.skill.verdict)
  return { text: v.skill.verdict, tone: t === "bad" ? "danger" : t === "warn" ? "warn" : "ok" }
})

const facts = computed<{ label: string; value: string; tone?: "warn" | "danger" }[]>(() => {
  const v = view.value
  if (!v) return []
  const n = v.findings.length
  const m = v.unscanned.length
  const out: { label: string; value: string; tone?: "warn" | "danger" }[] = [
    { label: "Trust", value: v.skill.trust },
  ]
  if (scanned.value) {
    const f: { label: string; value: string; tone?: "warn" } = {
      label: "Guard",
      value: `${n} ${n === 1 ? "finding" : "findings"} · ${m} not scanned`,
    }
    if (n > 0) f.tone = "warn"
    out.push(f)
  }
  out.push({ label: "Run", value: "/" + v.skill.name })
  if (v.skill.required_env.length > 0)
    out.push({ label: "Needs", value: v.skill.required_env.join(", ") })
  out.push({ label: "Used by", value: usedBy.value })
  out.push({ label: "Last read", value: lastReadText(v.skill.last_read) })
  if (v.override) out.push({ label: "Override", value: "Owner override", tone: "warn" })
  const cs = chips(v.skill)
  if (cs.length > 0) {
    const c: { label: string; value: string; tone?: "warn" } = {
      label: "Check",
      value: cs.map((x) => x.text).join(", "),
    }
    if (cs.some((x) => x.tone === "warn")) c.tone = "warn"
    out.push(c)
  }
  if (busy.value !== null) out.push({ label: "Task", value: "Running…" })
  return out
})

const tabs = computed<{ id: string; label: string; count?: number }[]>(() => {
  const v = view.value
  if (!v) return []
  const out: { id: string; label: string; count?: number }[] = [{ id: "doc", label: "SKILL.md" }]
  if (scanned.value) out.push({ id: "scan", label: "Guard scan", count: v.findings.length })
  if (v.files.length > 0) out.push({ id: "files", label: "Files", count: v.files.length })
  out.push({ id: "source", label: "Source" })
  return out
})

const menu = computed<{ label: string; act: string; danger?: boolean }[] | undefined>(() => {
  const v = view.value
  if (!v || busy.value !== null) return undefined
  const out: { label: string; act: string; danger?: boolean }[] = []
  if (v.skill.actions.includes("reset")) out.push({ label: "Reset", act: "reset" })
  if (v.skill.actions.includes("uninstall"))
    out.push({ label: "Uninstall", act: "uninstall", danger: true })
  return out.length > 0 ? out : undefined
})

// Keeps the selected tab in the tab query, as the Security and Skills pages do.
const tab = computed<string>({
  get: () => {
    const q = String(route.query.tab ?? "")
    return tabs.value.some((t) => t.id === q) ? q : "doc"
  },
  set: (v) => {
    if (v !== String(route.query.tab ?? ""))
      void router.replace({ query: { ...route.query, tab: v } })
  },
})

// Starts the task of the menu item of DetailLayout.
function onMenu(act: string): void {
  if (act === "reset" || act === "uninstall") void start(name.value, act as SkillAction)
}

// The findings table renders only in the scan tab, so the tab changes before the scroll.
async function scrollToFindings(): Promise<void> {
  await router.replace({ query: { ...route.query, tab: "scan" } })
  await nextTick()
  document.getElementById("skill-findings")?.scrollIntoView({ block: "start" })
}

async function load(): Promise<void> {
  try {
    view.value = await api<SkillDetailView>("GET", `/api/skills/${encodeURIComponent(name.value)}`)
  } catch (e) {
    // A 404 means the skill is gone, so the error state shows also after a passed load.
    if (e instanceof ApiError && e.status === 404) reset()
    throw e
  }
}

// Returns true for the end of a task of the kind skills.
function isEnd(_name: string, data: unknown): boolean {
  const t = data as Partial<TaskView> | null
  return !!t && t.kind === "skills" && taskEnded(t.state ?? "")
}

// Returns the action that a past verb of the hook names.
function actionOf(verb: string): SkillAction {
  for (const [a, v] of Object.entries(verbs)) if (v[1] === verb) return a as SkillAction
  return "update"
}

// Shows the end of a task. The rules have a fixed order.
function settle(t: TaskView, action: SkillAction): void {
  const title = `/${name.value}`
  if (t.state === "lost") {
    note.value = { title, at: new Date(), text: LOST, kind: "error" }
  } else if (t.state === "done") {
    if (action === "uninstall") {
      void router.push(listLink("skills"))
      return
    }
    if (action === "keep") toast(`Kept /${name.value}. The curator never archives it.`, "ok")
    else if (action === "unkeep") toast(`/${name.value} is not kept now.`, "ok")
    else
      toast(
        `${verbs[action as keyof typeof verbs][1]} /${name.value}. It loads in new sessions.`,
        "ok",
      )
    void refresh()
  } else if (t.code === "need_force") {
    note.value = { title, at: new Date(), text: t.text, kind: "warn" }
    forceOffer.value = "update"
  } else if (t.code === "need_override") {
    manual.value = { findings: t.text }
  } else if (action === "uninstall" && /(^|\n)Cancelled\.(\n|$)/.test(t.text)) {
    toast("Not removed.", "info")
  } else {
    note.value = { title, at: new Date(), text: t.text, kind: "error" }
  }
}

async function updateAnyway(): Promise<void> {
  const ok = await confirm({
    title: `Update /${name.value} anyway?`,
    body: "The skill guard rated it caution. A confirm card follows in Waiting.",
    confirmLabel: "Update anyway",
    danger: true,
  })
  if (!ok) return
  await start(name.value, "update", true)
}

async function copy(text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    toast("Copied.")
  } catch (e) {
    toast(friendlyError(e), "error")
  }
}

const { stale, updatedAt, refresh, state, error, status, reset } = useLiveData(load, {
  events: ["task"],
  filter: isEnd,
})
</script>

<template>
  <div class="mx-auto flex w-full max-w-6xl flex-col gap-5 p-4 md:p-6">
    <StateBlock v-if="state === 'loading'" state="loading" shape="cards" />
    <StateBlock
      v-else-if="state === 'error'"
      state="error"
      :text="error"
      :status="status"
      action="Retry"
      @action="refresh"
    />
    <template v-else-if="view">
      <DetailLayout
        v-model:tab="tab"
        parent="skills"
        :title="'/' + view.skill.name"
        :chip="chip"
        :facts="facts"
        :tabs="tabs"
        :menu="menu"
        :updated-at="updatedAt"
        :stale="stale"
        @refresh="refresh"
        @menu="onMenu"
      >
        <template #action>
          <Button
            v-if="view.skill.actions.includes('update') && !view.skill.pinned"
            variant="outline"
            :disabled="busy !== null"
            @click="start(name, 'update')"
          >
            Update
          </Button>
        </template>
        <template #aside>
          <p class="text-muted-foreground">{{ view.skill.description }}</p>
          <div v-if="canKeep" class="flex items-center gap-2">
            <Switch
              id="keep-skill"
              :model-value="view.skill.kept"
              :disabled="busy !== null"
              @update:model-value="(v: boolean) => start(name, v ? 'keep' : 'unkeep')"
            />
            <Label for="keep-skill">Keep this skill</Label>
          </div>
          <ResultNote :note="note" @close="note = null" />
          <div v-if="forceOffer" class="flex items-center gap-2">
            <Button variant="outline" :disabled="busy !== null" @click="updateAnyway"
              >Update anyway…</Button
            >
          </div>
          <div v-if="busy?.waiting" class="flex items-center gap-2">
            <span class="flex-1">Answer the card in Waiting.</span>
            <Button variant="outline" size="sm" @click="ui.trayOpen = true">Open Waiting</Button>
          </div>
          <Button
            v-if="scanned && view.findings.length > 0"
            variant="link"
            class="h-auto self-start p-0"
            @click="scrollToFindings"
            >See the findings<ArrowDownIcon
          /></Button>
        </template>

        <div v-if="tab === 'doc'">
          <div class="typeset max-w-[72ch]" v-html="html" />
          <p v-if="view.body_cut" class="mt-4 text-sm text-muted-foreground">
            The text is cut at 256 KiB. Open SKILL.md in Files to read it all.
          </p>
        </div>

        <div v-else-if="tab === 'scan'" class="flex flex-col gap-3 text-sm">
          <p v-if="severityText" class="text-muted-foreground">{{ severityText }}</p>
          <p v-if="view.unscanned.length" class="break-all text-muted-foreground">
            Not scanned: {{ view.unscanned.join(", ") }}
          </p>
          <section
            v-if="view.findings.length > 0"
            id="skill-findings"
            aria-labelledby="skill-findings-title"
            class="flex scroll-mt-4 flex-col gap-3"
          >
            <h2 id="skill-findings-title" class="text-lg font-semibold">
              Guard findings · {{ view.findings.length }}
            </h2>
            <DataTable
              :columns="findingColumns"
              :rows="findingRows"
              row-key="key"
              page-key="skill-findings"
              page-label="Guard findings"
            >
              <template #cell-pattern="{ row }"
                ><span class="font-mono text-xs">{{ row.pattern }}</span></template
              >
              <template #cell-where="{ row }">
                <Button
                  v-if="canOpen(row.file)"
                  variant="link"
                  class="h-auto p-0 font-mono"
                  @click="openFile(row.file, row.line)"
                >
                  {{ row.file }}:{{ row.line }}
                </Button>
                <span v-else class="font-mono text-xs">{{ row.file }}:{{ row.line }}</span>
              </template>
              <template #cell-severity="{ row }"
                ><Badge
                  variant="outline"
                  :class="TONE[severityTone(row.severity)]"
                  :data-tone="severityTone(row.severity)"
                  >{{ row.severity }}</Badge
                ></template
              >
              <template #cell-match="{ row }"
                ><code class="font-mono text-xs">{{ row.match }}</code></template
              >
            </DataTable>
          </section>
          <StateBlock v-else state="empty" text="No findings." />
        </div>

        <div v-else-if="tab === 'files'" class="flex flex-col gap-1 text-sm">
          <div
            v-for="p in files.slice(0, FILES_SHOWN)"
            :key="p"
            class="flex min-w-0 items-center gap-2"
          >
            <Button
              variant="link"
              class="h-auto min-w-0 shrink justify-start p-0 font-mono"
              :title="p"
              @click="openFile(p, null)"
              ><span class="truncate">{{ p }}</span></Button
            >
            <Badge
              v-if="flags.get(p)"
              variant="outline"
              :class="TONE[severityTone(flags.get(p)!.worst)]"
              :data-tone="severityTone(flags.get(p)!.worst)"
              :title="`${flags.get(p)!.n} ${flags.get(p)!.n === 1 ? 'finding' : 'findings'}`"
              >{{ flags.get(p)!.n }}</Badge
            >
          </div>
          <Collapsible v-if="files.length > FILES_SHOWN" v-model:open="allFiles">
            <CollapsibleContent class="flex flex-col gap-1">
              <div
                v-for="p in files.slice(FILES_SHOWN)"
                :key="p"
                class="flex min-w-0 items-center gap-2"
              >
                <Button
                  variant="link"
                  class="h-auto min-w-0 shrink justify-start p-0 font-mono"
                  :title="p"
                  @click="openFile(p, null)"
                  ><span class="truncate">{{ p }}</span></Button
                >
                <Badge
                  v-if="flags.get(p)"
                  variant="outline"
                  :class="TONE[severityTone(flags.get(p)!.worst)]"
                  :data-tone="severityTone(flags.get(p)!.worst)"
                  :title="`${flags.get(p)!.n} ${flags.get(p)!.n === 1 ? 'finding' : 'findings'}`"
                  >{{ flags.get(p)!.n }}</Badge
                >
              </div>
            </CollapsibleContent>
            <CollapsibleTrigger as-child>
              <Button v-if="!allFiles" variant="link" class="h-auto self-start p-0"
                >Show all {{ files.length }}</Button
              >
            </CollapsibleTrigger>
          </Collapsible>
        </div>

        <div v-else-if="tab === 'source'">
          <dl v-if="hasLock" class="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1 text-sm">
            <dt class="text-muted-foreground">Source</dt>
            <dd class="min-w-0 truncate font-mono" :title="view.skill.source">
              {{ view.skill.source || "—" }}
            </dd>
            <dt class="text-muted-foreground">Ref</dt>
            <dd class="min-w-0 truncate font-mono" :title="view.ref">{{ view.ref || "—" }}</dd>
            <dt class="text-muted-foreground">Commit</dt>
            <dd class="min-w-0 truncate font-mono" :title="view.skill.commit">
              {{ view.skill.commit || "—" }}
            </dd>
            <dt class="text-muted-foreground">Installed</dt>
            <dd data-test="installed-at">
              <span class="whitespace-nowrap" :title="fullTime(view.installed_at)">{{
                timeOrDash(view.installed_at)
              }}</span>
            </dd>
            <dt class="text-muted-foreground">Updated</dt>
            <dd data-test="updated-at">
              <span class="whitespace-nowrap" :title="fullTime(view.updated_at)">{{
                timeOrDash(view.updated_at)
              }}</span>
            </dd>
            <dt class="text-muted-foreground">Content hash</dt>
            <dd class="min-w-0 truncate font-mono" :title="view.content_hash">
              {{ view.content_hash || "—" }}
            </dd>
          </dl>
          <p v-else class="text-sm text-muted-foreground">Not installed from a source.</p>
        </div>
      </DetailLayout>

      <SidePanel :open="file !== null" :title="file?.path ?? ''" @close="file = null">
        <FileViewer v-if="file" :skill="view.skill.name" :path="file.path" :line="file.line" />
      </SidePanel>
      <SidePanel :open="manual !== null" title="Update from the terminal" @close="manual = null">
        <template v-if="manual">
          <pre
            class="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap"
          >
tether skills update {{ view.skill.name }}</pre>
          <p>The terminal asks you to type the name of the skill.</p>
          <Button
            v-if="isSecure()"
            variant="outline"
            @click="copy(`tether skills update ${view.skill.name}`)"
          >
            Copy command
          </Button>
          <p v-else class="text-sm text-muted-foreground">Needs HTTPS or localhost</p>
          <pre
            v-if="manual.findings"
            class="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap"
            >{{ manual.findings }}</pre>
        </template>
      </SidePanel>
    </template>
  </div>
</template>
