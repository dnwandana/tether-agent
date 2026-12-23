<script lang="ts">
// The ids of the task results that the owner closed. A closed result does not come back.
const dismissed = new Set<string>()
</script>

<script setup lang="ts">
import { computed, ref, watch } from "vue"
import { useRoute, useRouter } from "vue-router"
import { api } from "../api/client"
import type { ArchivedSkillRow, CatalogRow, SkillRow, TaskView } from "../api/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import DataTable from "../components/DataTable.vue"
import ListSection from "../components/ListSection.vue"
import PageHeader from "../components/PageHeader.vue"
import ResultNote from "../components/ResultNote.vue"
import SidePanel from "../components/SidePanel.vue"
import StateBlock from "../components/StateBlock.vue"
import Tabs from "../components/Tabs.vue"
import { friendlyError } from "../lib/errors"
import { useLiveData, useLoad } from "../lib/live"
import { useRoutePage } from "../lib/routePage"
import { useSkillAction, type SkillAction } from "../lib/skillaction"
import { TONE, chips, type Tone } from "../lib/skills"
import { taskEnded } from "../lib/task"
import type { Column } from "../lib/table"
import { fullTime, shortTime } from "../lib/time"
import type { ResultNoteData } from "../lib/command"
import { confirm, isSecure, rememberListQuery, toast, ui } from "../stores/ui"

type Manual = { name: string; action: "install" | "update"; findings: string }

const LOST = "The gateway restarted. The result of the task is lost."

const route = useRoute()
const router = useRouter()
const { page, setPage } = useRoutePage("skills")
const rows = ref<SkillRow[]>([])
const archived = ref<ArchivedSkillRow[]>([])
const archivedPage = ref(1)
const catalogAsked = ref(false)
const {
  state: catalogState,
  error: catalogError,
  status: catalogStatus,
  data: catalogData,
  run: runCatalog,
} = useLoad(() => api<CatalogRow[]>("GET", "/api/skills/catalog"))
const catalogRetrying = ref(false)
// Runs the catalog load again from the Retry button and shows the loading state meanwhile.
async function retryCatalog(): Promise<void> {
  catalogRetrying.value = true
  try {
    await runCatalog()
  } finally {
    catalogRetrying.value = false
  }
}
const catalog = computed(() => catalogData.value ?? [])
const search = ref("")
const installedQuery = ref("")
const trust = ref<"all" | "trusted" | "community" | "local">("all")
const inst = ref<"all" | "yes" | "no">("all")
const note = ref<ResultNoteData | null>(null)
const noteId = ref("")
const forceOffer = ref<{ name: string; action: "install" | "update" } | null>(null)
const manual = ref<Manual | null>(null)
const { start, track, verbs, verdictTone, busy } = useSkillAction({
  onDone: (verb, name, _ok, t) => settle(t, name, verb === "" ? "check" : actionOf(verb), true),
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
let restored = false

const tab = computed(() => (route.query.tab === "catalog" ? "catalog" : "installed"))
const tabList = computed(() => [
  { id: "installed", label: `Installed (${rows.value.length})` },
  { id: "catalog", label: "Catalog" },
])
const tabModel = computed({
  get: () => tab.value,
  set: (v: string) => setTab(v === "catalog" ? "catalog" : "installed"),
})

const columns: Column[] = [
  { key: "name", label: "Skill", type: "wrap" },
  { key: "trust", label: "Trust", type: "badge" },
  { key: "source", label: "Source", type: "text", optional: true },
  { key: "env", label: "Env", type: "text", optional: true },
  { key: "last_read", label: "Last read", type: "date", optional: true },
  { key: "status", label: "Status", type: "block" },
  { key: "actions", label: "", type: "act", width: "16rem" },
]
const archivedColumns: Column[] = [
  { key: "name", label: "Skill", type: "text" },
  { key: "rel_dir", label: "Folder", type: "text" },
  { key: "archived_at", label: "Archived", type: "date" },
  { key: "actions", label: "", type: "act", width: "6rem" },
]
const catalogColumns: Column[] = [
  { key: "name", label: "Skill", type: "wrap" },
  { key: "url", label: "Source", type: "text" },
  { key: "checks", label: "Trust", type: "block" },
  { key: "actions", label: "", type: "act", width: "6rem" },
]

const shownRows = computed(() => {
  const q = installedQuery.value.trim().toLowerCase()
  if (!q) return rows.value
  return rows.value.filter(
    (r) => r.name.toLowerCase().includes(q) || r.description.toLowerCase().includes(q),
  )
})

const LOCAL_TRUST = ["builtin", "agent-created", "external"]
const filtered = computed(() => {
  const q = search.value.trim().toLowerCase()
  return catalog.value.filter((r) => {
    if (q && !r.name.toLowerCase().includes(q) && !r.description.toLowerCase().includes(q))
      return false
    if (trust.value === "local" && !LOCAL_TRUST.includes(r.source_trust)) return false
    if (
      (trust.value === "trusted" || trust.value === "community") &&
      r.source_trust !== trust.value
    )
      return false
    if (inst.value === "yes" && !r.installed) return false
    if (inst.value === "no" && r.installed) return false
    return true
  })
})
// A new filter or search text shows its first page.
watch([search, trust, inst, installedQuery], () => setPage(1))
// The back link of the skill detail returns to this query.
watch(
  () => route.query,
  (q) => {
    if (route.name === "skills") rememberListQuery("skills", q)
  },
  { immediate: true },
)

// Returns the tone of a trust label.
function trustTone(t: string): Tone {
  if (t === "trusted") return "ok"
  if (t === "community") return "warn"
  if (t === "agent-created") return "info"
  return "plain"
}

// Returns the trust label that the page shows. The loader cannot tell an agent write from a
// copy by hand, so "agent-created" shows as "local", like the catalog filter.
function trustLabel(t: string): string {
  return t === "agent-created" ? "local" : t
}

function canUpdate(r: SkillRow): boolean {
  return (
    r.actions.includes("update") && !r.pinned && (r.update || r.check.includes("update available"))
  )
}

async function loadRows(): Promise<void> {
  rows.value = await api<SkillRow[]>("GET", "/api/skills")
}

async function loadArchived(): Promise<void> {
  try {
    archived.value = await api<ArchivedSkillRow[]>("GET", "/api/skills/archived")
  } catch (e) {
    toast(friendlyError(e), "error")
  }
}

// Reads the installed list, then the catalog when it was read once. The first call also
// shows the newest skills task again. A failed installed list does not stop the other reads.
// Its error goes on after them, so that the page shows the error state.
async function load(): Promise<void> {
  let failed: { e: unknown } | null = null
  try {
    await loadRows()
  } catch (e) {
    failed = { e }
  }
  await loadArchived()
  if (catalogAsked.value || tab.value === "catalog") {
    catalogAsked.value = true
    await runCatalog()
  }
  if (!restored) {
    restored = true
    await restore()
  }
  if (failed) throw failed.e
}

function setTab(t: "installed" | "catalog"): void {
  void router.replace({ query: t === "catalog" ? { tab: "catalog" } : {} })
  if (t === "catalog" && !catalogAsked.value) {
    catalogAsked.value = true
    void runCatalog()
  }
}

// Returns true for the end of a task of the kind skills.
function isEnd(_name: string, data: unknown): boolean {
  const t = data as Partial<TaskView> | null
  return !!t && t.kind === "skills" && taskEnded(t.state ?? "")
}

// Returns the action that a past verb of the hook names.
function actionOf(verb: string): SkillAction | null {
  for (const [a, v] of Object.entries(verbs)) if (v[1] === verb) return a as SkillAction
  return null
}

// Shows the end of a task. A live end also toasts a done task.
function settle(t: TaskView, name: string, action: SkillAction | null, live: boolean): void {
  noteId.value = t.id
  const isCheck = action === "check" || (action === null && name === "")
  const title = isCheck ? "Check for updates" : `/${name}`
  const a: "install" | "update" =
    action === "install" || action === "update"
      ? action
      : rows.value.some((r) => r.name === name)
        ? "update"
        : "install"
  const doneText = isCheck
    ? "Checked the skill sources."
    : `${verbs[(action ?? a) as keyof typeof verbs][1]} /${name}. It loads in new sessions.`
  if (t.state === "lost") {
    note.value = { title, at: new Date(), text: LOST, kind: "error" }
  } else if (t.state === "done") {
    note.value = { title, at: new Date(), text: t.text || doneText, kind: "info" }
    if (live) toast(doneText, "ok")
    if (action === "restore") void refresh()
  } else if (t.code === "need_force") {
    note.value = { title, at: new Date(), text: t.text, kind: "warn" }
    forceOffer.value = { name, action: a }
  } else if (t.code === "need_override") {
    manual.value = { name, action: a, findings: t.text }
  } else if (action === "uninstall" && /(^|\n)Cancelled\.(\n|$)/.test(t.text)) {
    toast("Not removed.", "info")
  } else {
    note.value = { title, at: new Date(), text: t.text, kind: "error" }
  }
}

// Reads the newest skills task. A running task is followed. A finished task shows again.
async function restore(): Promise<void> {
  let list: TaskView[]
  try {
    list = await api<TaskView[]>("GET", "/api/tasks?kind=skills")
  } catch {
    return
  }
  const t = list[0]
  if (!t) return
  if (t.state === "running") {
    track(t.id, t.subject, "update")
    if (busy.value) busy.value.waiting = t.waiting
  } else if (!dismissed.has(t.id)) {
    settle(t, t.subject, null, false)
  }
}

function closeNote(): void {
  dismissed.add(noteId.value)
  note.value = null
}

async function installAnyway(): Promise<void> {
  const o = forceOffer.value
  if (!o) return
  const verb = o.action === "install" ? "Install" : "Update"
  const same = rows.value.find((r) => r.name === o.name && r.source !== "")
  const ok = await confirm({
    title: `${verb} /${o.name} anyway?`,
    body:
      "The skill guard rated it caution. A confirm card follows in Waiting." +
      (same ? ` It replaces the installed /${o.name} from ${same.source}.` : ""),
    confirmLabel: `${verb} anyway`,
    danger: true,
  })
  if (!ok) return
  await start(o.name, o.action, true)
}

async function check(): Promise<void> {
  let id = ""
  try {
    id = (await api<{ task_id: string }>("POST", "/api/skills/check")).task_id
  } catch (e) {
    toast(friendlyError(e), "error")
    return
  }
  toast("Checking the skill sources…", "info")
  track(id, "", "check")
}

// A dangerous skill does not install from the dashboard. The terminal command shows instead.
function install(r: CatalogRow): void {
  if (r.verdict === "dangerous") manual.value = { name: r.name, action: "install", findings: "" }
  else void start(r.name, "install")
}

function terminalCommand(m: Manual): string {
  return `tether skills ${m.action} ${m.name}`
}

async function copy(text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text)
    toast("Copied.")
  } catch (e) {
    toast(friendlyError(e), "error")
  }
}

const { stale, updatedAt, refresh, state, error, status } = useLiveData(load, {
  events: ["task"],
  filter: isEnd,
})
</script>

<template>
  <div class="mx-auto flex w-full max-w-6xl flex-col gap-5 p-4 md:p-6">
    <PageHeader page="skills" :updated-at="updatedAt" :stale="stale" @refresh="refresh">
      <template #action>
        <Button variant="outline" :disabled="busy !== null" @click="check"
          >Check for updates</Button
        >
      </template>
    </PageHeader>
    <ResultNote :note="note" @close="closeNote" />
    <div v-if="forceOffer" class="flex items-center gap-2">
      <Button variant="outline" :disabled="busy !== null" @click="installAnyway">
        {{ forceOffer.action === "install" ? "Install anyway…" : "Update anyway…" }}
      </Button>
    </div>
    <div v-if="busy?.waiting" class="flex items-center gap-2">
      <span class="flex-1">Answer the card in Waiting.</span>
      <Button variant="outline" size="sm" @click="ui.trayOpen = true">Open Waiting</Button>
    </div>
    <Tabs :tabs="tabList" v-model="tabModel" />

    <template v-if="tab === 'installed'">
      <StateBlock v-if="state === 'loading'" state="loading" shape="list" />
      <StateBlock
        v-else-if="state === 'error'"
        state="error"
        :text="error"
        :status="status"
        action="Retry"
        @action="refresh"
      />
      <template v-else>
        <ListSection title="Installed" :count="rows.length">
          <template #empty>
            <StateBlock
              state="empty"
              text="No skills installed."
              action="Open the catalog"
              @action="setTab('catalog')"
            />
          </template>
          <Input
            v-model="installedQuery"
            type="search"
            placeholder="Search the installed skills"
            aria-label="Search the installed skills"
          />
          <StateBlock v-if="shownRows.length === 0" state="empty" text="No skill matches" />
          <DataTable
            v-else
            :columns="columns"
            :rows="shownRows"
            row-key="name"
            page-key="skills-installed"
            page-label="Installed skills"
            :page="page"
            @update:page="setPage"
          >
            <template #cell-name="{ row }">
              <!-- One box: a phone card puts the children of a cell in one row. -->
              <div class="min-w-0">
                <router-link
                  class="font-medium underline-offset-4 hover:underline"
                  :to="{ name: 'skill', params: { name: row.name } }"
                  >/{{ row.name }}</router-link
                >
                <div
                  class="line-clamp-2 whitespace-normal text-xs text-muted-foreground"
                  :title="row.description"
                >
                  {{ row.description }}
                </div>
              </div>
            </template>
            <template #cell-trust="{ row }">
              <Badge
                variant="outline"
                :class="TONE[trustTone(row.trust)]"
                :data-tone="trustTone(row.trust)"
                >{{ trustLabel(row.trust) }}</Badge
              >
            </template>
            <template #cell-source="{ row }"
              ><span class="font-mono text-xs">{{ row.source || "—" }}</span></template
            >
            <template #cell-env="{ row }">{{
              row.required_env.length ? row.required_env.join(", ") : "—"
            }}</template>
            <template #cell-last_read="{ row }"
              ><span :title="row.last_read ? fullTime(row.last_read) : undefined">{{
                row.last_read ? shortTime(row.last_read) : "—"
              }}</span></template
            >
            <template #cell-status="{ row }">
              <Badge
                v-if="busy && busy.name === row.name"
                variant="outline"
                :class="TONE.info"
                data-tone="info"
                >Running…</Badge
              >
              <template v-if="chips(row).length">
                <Badge
                  v-for="ch in chips(row)"
                  :key="ch.text"
                  variant="outline"
                  :class="TONE[ch.tone]"
                  :data-tone="ch.tone"
                  >{{ ch.text }}</Badge
                >
              </template>
              <span v-else-if="!(busy && busy.name === row.name)" class="text-muted-foreground"
                >—</span
              >
            </template>
            <template #cell-actions="{ row }">
              <Button
                v-if="canUpdate(row)"
                variant="outline"
                size="sm"
                :disabled="busy !== null"
                @click.stop="start(row.name, 'update')"
              >
                Update
              </Button>
              <Button
                v-if="row.actions.includes('reset')"
                variant="outline"
                size="sm"
                :disabled="busy !== null"
                @click.stop="start(row.name, 'reset')"
              >
                Reset
              </Button>
              <Button
                v-if="row.actions.includes('uninstall')"
                variant="destructive"
                size="sm"
                :disabled="busy !== null"
                @click.stop="start(row.name, 'uninstall')"
              >
                Uninstall
              </Button>
            </template>
          </DataTable>
        </ListSection>
        <ListSection
          title="Archived skills"
          :count="archived.length"
          empty-text="No archived skills"
        >
          <DataTable
            :columns="archivedColumns"
            :rows="archived"
            row-key="name"
            page-key="skills-archived"
            page-label="Archived skills"
            :page="archivedPage"
            @update:page="(p: number) => (archivedPage = p)"
          >
            <template #cell-name="{ row }"
              ><b>/{{ row.name }}</b></template
            >
            <template #cell-rel_dir="{ row }"
              ><span class="font-mono text-xs">{{ row.rel_dir }}</span></template
            >
            <template #cell-archived_at="{ row }"
              ><span :title="fullTime(row.archived_at)">{{
                shortTime(row.archived_at)
              }}</span></template
            >
            <template #cell-actions="{ row }">
              <Button
                variant="outline"
                size="sm"
                :disabled="busy !== null"
                @click.stop="start(row.name, 'restore')"
              >
                Restore
              </Button>
            </template>
          </DataTable>
        </ListSection>
      </template>
    </template>

    <template v-else>
      <StateBlock
        v-if="catalogState === 'loading' || catalogRetrying"
        state="loading"
        shape="list"
      />
      <StateBlock
        v-else-if="catalogState === 'error'"
        state="error"
        :text="catalogError"
        :status="catalogStatus"
        action="Retry"
        @action="retryCatalog"
      />
      <template v-else>
        <Input
          v-model="search"
          type="search"
          :placeholder="`Search ${catalog.length} skills`"
          :aria-label="`Search ${catalog.length} skills`"
        />
        <div class="flex flex-wrap gap-2">
          <NativeSelect v-model="trust" aria-label="Trust">
            <NativeSelectOption value="all">All</NativeSelectOption>
            <NativeSelectOption value="trusted">Trusted</NativeSelectOption>
            <NativeSelectOption value="community">Community</NativeSelectOption>
            <NativeSelectOption value="local">Local</NativeSelectOption>
          </NativeSelect>
          <NativeSelect v-model="inst" aria-label="Installed">
            <NativeSelectOption value="all">All</NativeSelectOption>
            <NativeSelectOption value="yes">Installed</NativeSelectOption>
            <NativeSelectOption value="no">Not installed</NativeSelectOption>
          </NativeSelect>
        </div>
        <StateBlock v-if="filtered.length === 0" state="empty" text="No skill matches" />
        <DataTable
          v-else
          :columns="catalogColumns"
          :rows="filtered"
          row-key="name"
          page-key="skills-catalog"
          page-label="Catalog"
          :page="page"
          @update:page="setPage"
        >
          <template #cell-name="{ row }">
            <!-- One box: a phone card puts the children of a cell in one row. -->
            <div class="min-w-0">
              <b>/{{ row.name }}</b>
              <div
                class="line-clamp-2 whitespace-normal text-xs text-muted-foreground"
                :title="row.description"
              >
                {{ row.description }}
              </div>
            </div>
          </template>
          <template #cell-url="{ row }"
            ><span class="font-mono text-xs">{{ row.url }}</span></template
          >
          <template #cell-checks="{ row }">
            <Badge
              v-if="row.verdict"
              variant="outline"
              :class="TONE[verdictTone(row.verdict)]"
              :data-tone="verdictTone(row.verdict)"
              >{{ row.verdict }}</Badge
            >
            <Badge
              v-if="row.source_trust"
              variant="outline"
              :class="TONE[trustTone(row.source_trust)]"
              :data-tone="trustTone(row.source_trust)"
              >{{ trustLabel(row.source_trust) }}</Badge
            >
            <span v-if="!row.verdict && !row.source_trust" class="text-muted-foreground">—</span>
          </template>
          <template #cell-actions="{ row }">
            <Badge v-if="row.installed" variant="secondary">installed</Badge>
            <Button v-else size="sm" :disabled="busy !== null" @click.stop="install(row)">
              Install
            </Button>
          </template>
        </DataTable>
      </template>
    </template>

    <SidePanel :open="manual !== null" title="Install from the terminal" @close="manual = null">
      <template v-if="manual">
        <p>
          The skill guard marked /{{ manual.name }} as dangerous. The dashboard does not
          {{ manual.action }} it.
        </p>
        <pre
          class="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap"
          >{{ terminalCommand(manual) }}</pre>
        <p>The terminal asks you to type the name of the skill.</p>
        <Button v-if="isSecure()" variant="outline" @click="copy(terminalCommand(manual))">
          Copy command
        </Button>
        <p v-else class="text-sm text-muted-foreground">Needs HTTPS or localhost</p>
        <pre
          v-if="manual.findings"
          class="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs whitespace-pre-wrap"
          >{{ manual.findings }}</pre>
      </template>
    </SidePanel>

    <p class="text-sm text-muted-foreground">
      Each skill is a /command in Chat. A new skill loads in new sessions. The agent itself can
      never install a skill.
    </p>
  </div>
</template>
