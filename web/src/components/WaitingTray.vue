<script lang="ts">
// The time when this page first saw each open card. Card has no creation time.
const firstSeen = new Map<string, number>()
</script>

<script setup lang="ts">
import { createReusableTemplate } from "@vueuse/core"
import {
  ChevronDownIcon,
  ChevronRightIcon,
  CircleHelpIcon,
  KeyRoundIcon,
  LockIcon,
  SendIcon,
  ShieldIcon,
} from "@lucide/vue"
import {
  type Component,
  computed,
  defineComponent,
  h,
  onBeforeUnmount,
  onMounted,
  reactive,
  ref,
  watch,
} from "vue"
import { useRouter } from "vue-router"
import type { Card, CardAnswer } from "../api/types.gen"
import { splitGlyph } from "../lib/glyphs"
import { isApprovalKind } from "../lib/cardkind"
import { guardOutside } from "../lib/layer"
import { answerCard, bulkAnswer, cards } from "../stores/cards"
import { confirm, toast, ui } from "../stores/ui"
import ApprovalCard from "./cards/ApprovalCard.vue"
import ClarifyCard from "./cards/ClarifyCard.vue"
import SecretCard from "./cards/SecretCard.vue"
import { Badge } from "./ui/badge"
import { Button } from "./ui/button"
import { Popover, PopoverAnchor, PopoverContent } from "./ui/popover"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "./ui/sheet"

const router = useRouter()

const now = ref(Date.now())
let timer: ReturnType<typeof setInterval> | null = null

// The 1 s timer runs only while the tray is open.
watch(
  () => ui.trayOpen,
  (open) => {
    if (timer) clearInterval(timer)
    timer = null
    if (open) {
      now.value = Date.now()
      timer = setInterval(() => (now.value = Date.now()), 1000)
    }
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  if (timer) clearInterval(timer)
})

function close(): void {
  ui.trayOpen = false
}

// True below 600 px. The tray is a bottom sheet then.
const phone = ref(false)
onMounted(() => {
  if (typeof window.matchMedia !== "function") return
  const mq = window.matchMedia("(max-width: 599px)")
  phone.value = mq.matches
  const onChange = (e: MediaQueryListEvent) => (phone.value = e.matches)
  mq.addEventListener("change", onChange)
  onBeforeUnmount(() => mq.removeEventListener("change", onChange))
})

// The status bar Waiting button. The popover anchors to it. It is read each time the tray opens.
const anchor = ref<HTMLElement | null>(null)
watch(
  () => ui.trayOpen,
  (open) => {
    if (open) anchor.value = document.querySelector<HTMLElement>("[data-waiting-anchor]")
  },
  { immediate: true },
)

const [DefineBody, ReuseBody] = createReusableTemplate()
function setOpen(v: boolean): void {
  ui.trayOpen = v
}

// Fills the first-seen map and drops the cards that are gone.
watch(
  () => cards.open.map((c) => c.id),
  (ids) => {
    for (const id of ids) if (!firstSeen.has(id)) firstSeen.set(id, Date.now())
    for (const id of firstSeen.keys()) if (!ids.includes(id)) firstSeen.delete(id)
  },
  { immediate: true },
)

const list = computed(() => cards.open)
const first = computed(() => list.value[0])
const rest = computed(() => list.value.slice(1))
const bulkable = computed(() => list.value.some((c) => isApprovalKind(c.kind)))

// Holds the ids of the rows that show their full card.
const opened = reactive(new Set<string>())

function toggle(id: string): void {
  if (opened.has(id)) opened.delete(id)
  else opened.add(id)
}

// True for a send card. Go starts its header with the send mark.
function isSend(c: Card): boolean {
  return splitGlyph(c.header).glyph?.key === "send"
}

function isSendWithFindings(c: Card): boolean {
  return isSend(c) && c.findings.length > 0
}

const humanOnlyCount = computed(() => list.value.filter(isHumanOnly).length)

// Tells whether a card is a human-only approval of a command or of a program pin.
function isHumanOnly(c: Card): boolean {
  return isApprovalKind(c.kind) && c.human_only
}

// Returns the row icon of the card kind.
function icon(c: Card): Component {
  if (isHumanOnly(c)) return LockIcon
  if (isSend(c)) return SendIcon
  if (c.kind === "approval" || c.kind === "script" || c.kind === "draft") return ShieldIcon
  if (c.kind === "clarify") return CircleHelpIcon
  return KeyRoundIcon
}

// Returns the word of the row icon for a screen reader.
function kindWord(c: Card): string {
  if (isHumanOnly(c)) return "human-only approval"
  if (isSend(c)) return "send"
  if (c.kind === "approval" || c.kind === "script" || c.kind === "draft") return "approval"
  if (c.kind === "clarify") return "question"
  if (c.kind === "signin") return "sign-in"
  if (c.kind === "pin") return "program secret"
  return "secret"
}

function label(c: Card): string {
  return splitGlyph(c.header).rest
}

function detail(c: Card): string {
  if (c.kind === "signin") return `${c.device} · ${c.ip} · check code ${c.code}`
  if (c.kind === "secret") return c.secret_name
  return c.command || c.summary
}

// Returns "now", "N min", or "N h" for the time since the page first saw the card.
function age(c: Card): string {
  const s = Math.max(0, Math.floor((now.value - (firstSeen.get(c.id) ?? now.value)) / 1000))
  if (s < 60) return "now"
  if (s < 3600) return `${Math.floor(s / 60)} min`
  return `${Math.floor(s / 3600)} h`
}

// Returns the CardAnswer for a button answer.
function plain(choice: string): CardAnswer {
  return { answer: choice, choices: [], text: "", value: "" }
}

function fail(e: unknown): void {
  toast(e instanceof Error ? e.message : String(e), "error")
}

// Holds the ids of the sign-in cards whose answer is sent. A second tap must not send a second post.
const busy = reactive(new Set<string>())

async function answer(c: Card, a: string): Promise<void> {
  if (busy.has(c.id)) return
  busy.add(c.id)
  try {
    await answerCard(c.id, plain(a))
  } catch (e) {
    fail(e)
  } finally {
    busy.delete(c.id)
  }
}

// Renders a card in full. The full card and an opened row use this one renderer.
const TrayCard = defineComponent({
  props: { card: { type: Object as () => Card, required: true } },
  setup(p) {
    return () => {
      const c = p.card
      const id = "tray-card-" + c.id
      if (isApprovalKind(c.kind)) return h(ApprovalCard, { card: c, id })
      if (c.kind === "clarify") return h(ClarifyCard, { card: c, id })
      if (c.kind === "secret") return h(SecretCard, { card: c, id })
      return h("div", { class: "flex flex-col gap-2 py-2", id }, [
        h("b", label(c)),
        h("span", { class: "truncate" }, detail(c)),
        h("div", { class: "flex flex-wrap gap-2" }, [
          h(
            Button,
            {
              type: "button",
              variant: "secondary",
              size: "sm",
              class: "max-tab:min-h-11",
              disabled: busy.has(c.id),
              onClick: () => answer(c, "deny"),
            },
            () => "Deny",
          ),
        ]),
        h("div", { class: "flex flex-wrap gap-2" }, [
          h(
            Button,
            {
              type: "button",
              variant: "default",
              size: "sm",
              class: "max-tab:min-h-11",
              disabled: busy.has(c.id),
              onClick: () => answer(c, "allow"),
            },
            () => "Allow",
          ),
        ]),
      ])
    }
  },
})

function plural(n: number, one: string, many: string): string {
  return n === 1 ? `1 ${one}` : `${n} ${many}`
}

// Denies each open approval and pin card that is not human-only.
async function denyAll(): Promise<void> {
  const ids = list.value.filter((c) => isApprovalKind(c.kind) && !c.human_only).map((c) => c.id)
  if (ids.length === 0) {
    toast("No approval can be denied with “Deny all”. Human-only actions need their own answer.")
    return
  }
  try {
    const n = await bulkAnswer(ids, "deny")
    toast(`Denied ${plural(n, "approval", "approvals")}. Questions stay open.`)
  } catch (e) {
    fail(e)
  }
}

// Approves the shown approval cards once, after a confirm that lists each command as text.
async function approveAll(): Promise<void> {
  const shown = list.value.filter(
    (c) => c.kind === "approval" && !c.human_only && !c.tap_only && !isSendWithFindings(c),
  )
  const sends = list.value.filter((c) => c.kind === "approval" && isSendWithFindings(c)).length
  const taps = list.value.filter((c) => isApprovalKind(c.kind) && c.tap_only).length
  const tapLine =
    taps === 0
      ? ""
      : taps === 1
        ? "1 request still waits for a tap on its card."
        : `${taps} requests still wait for a tap on their cards.`
  if (shown.length === 0) {
    toast(
      "No approval can be answered with “Approve all”. Human-only actions need their own answer." +
        (tapLine ? " " + tapLine : ""),
    )
    return
  }
  const ids = shown.map((c) => c.id)
  let sendLine = ""
  if (sends === 1) sendLine = "\n1 send with findings stays open. Answer it on its card."
  else if (sends > 1)
    sendLine = `\n${sends} sends with findings stay open. Answer them on their cards.`
  if (tapLine) sendLine += "\n" + tapLine
  const ok = await confirm({
    title: `Approve ${plural(ids.length, "command", "commands")} once?`,
    body: "Each answer is “once”. Human-only actions stay open." + sendLine,
    items: shown.map((c) => c.command || c.summary),
    confirmLabel: "Approve all once",
    focus: "cancel",
  })
  if (!ok) return
  try {
    const n = await bulkAnswer(ids, "once")
    toast(`Approved ${plural(n, "command", "commands")} once.`, "ok")
  } catch (e) {
    fail(e)
  }
}

function openCard(c: Card): void {
  close()
  void router.push({ name: "chat", hash: "#card-" + c.id })
}
</script>

<template>
  <DefineBody>
    <div class="flex min-h-0 flex-1 flex-col gap-2 p-4">
      <div class="flex flex-wrap items-center gap-2">
        <b v-if="!phone">Waiting for you</b>
        <Badge :variant="list.length > 0 ? 'destructive' : 'secondary'">{{ list.length }}</Badge>
        <span class="grow" />
        <template v-if="bulkable">
          <Button
            type="button"
            variant="secondary"
            size="sm"
            class="max-tab:min-h-11"
            data-act="deny-all"
            @click="denyAll"
          >
            Deny all
          </Button>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            class="max-tab:min-h-11"
            data-act="approve-all"
            @click="approveAll"
          >
            Approve all once…
          </Button>
        </template>
      </div>
      <p v-if="humanOnlyCount > 0" class="text-muted-foreground text-xs">
        {{ humanOnlyCount }} human-only
        {{ humanOnlyCount === 1 ? "approval stays" : "approvals stay" }} open.
      </p>
      <div data-slot="tray-body" class="min-h-0 flex-1 overflow-y-auto">
        <div v-if="first" class="flex flex-col gap-2 pb-2">
          <TrayCard :card="first" />
          <div class="flex flex-wrap gap-2">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              class="max-tab:min-h-11"
              data-act="open"
              @click="openCard(first)"
            >
              Open
            </Button>
          </div>
        </div>
        <ul v-if="rest.length > 0" class="flex flex-col">
          <li
            v-for="c in rest"
            :key="c.id"
            class="flex min-w-0 flex-wrap items-center gap-2 border-t py-1.5"
          >
            <span data-slot="row-icon" class="flex shrink-0 items-center">
              <component :is="icon(c)" class="size-4" /><span class="sr-only">{{
                kindWord(c)
              }}</span>
            </span>
            <span class="grow truncate">{{ detail(c) || label(c) }}</span>
            <span class="text-muted-foreground text-xs">{{ age(c) }}</span>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              class="max-tab:min-h-11"
              :aria-expanded="opened.has(c.id)"
              @click="toggle(c.id)"
            >
              <template v-if="opened.has(c.id)"><ChevronDownIcon />Hide</template>
              <template v-else><ChevronRightIcon />Show</template>
            </Button>
            <TrayCard v-if="opened.has(c.id)" :card="c" class="w-full" />
          </li>
        </ul>
        <p v-if="list.length === 0" class="text-muted-foreground text-sm">
          Nothing waits. A card shows up here when a dashboard turn asks you something, or when a
          new device asks to sign in.
        </p>
      </div>
    </div>
  </DefineBody>

  <Sheet v-if="phone" :open="ui.trayOpen" @update:open="setOpen">
    <SheetContent
      side="bottom"
      class="max-h-[85dvh] pb-[env(safe-area-inset-bottom)]"
      aria-label="Waiting for you"
      :aria-describedby="undefined"
      @pointer-down-outside="guardOutside"
      @interact-outside="guardOutside"
    >
      <SheetHeader class="pb-0">
        <SheetTitle>Waiting for you</SheetTitle>
      </SheetHeader>
      <ReuseBody />
    </SheetContent>
  </Sheet>
  <Popover v-else :open="ui.trayOpen" modal @update:open="setOpen">
    <PopoverAnchor :reference="anchor ?? undefined" />
    <PopoverContent
      align="end"
      class="flex max-h-[80dvh] w-[28rem] flex-col p-0"
      aria-label="Waiting for you"
      @pointer-down-outside="guardOutside"
      @interact-outside="guardOutside"
    >
      <ReuseBody />
    </PopoverContent>
  </Popover>
</template>
