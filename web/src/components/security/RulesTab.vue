<script setup lang="ts">
import { computed } from "vue"
import { LockIcon } from "@lucide/vue"
import type { SecurityFixed } from "../../api/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import DataTable from "../DataTable.vue"
import { GLYPH_TONE_CLASS } from "../../lib/glyphs"
import type { Column } from "../../lib/table"
import { cn } from "@/lib/utils"

const props = defineProps<{
  fixed: SecurityFixed
  processMode: string
  chatMode: string
  cronMode: string
}>()

const PROCESS: [string, string][] = [
  ["manual", "In a guarded chat, the gate asks you about each dangerous command."],
  [
    "smart",
    "In a guarded chat, a model call judges the risk. A low-risk command runs with no question. Other commands ask you.",
  ],
  [
    "off",
    "In a guarded chat, dangerous commands run with no question. The hardline list, the sudo guard, and the human-only rules still apply.",
  ],
]
const CHAT = computed<[string, string][]>(() => [
  ["guarded", "A chat with no stored mode asks as the Process mode says."],
  [
    "auto",
    props.processMode === "off"
      ? "The CLI, the dashboard, and a Telegram private chat of an owner with no stored mode run commands with no question and no check, because approvals.mode is off. Hardline and human-only rules still apply. A group or topic with no stored mode is guarded."
      : "The CLI, the dashboard, and a Telegram private chat of an owner with no stored mode run commands with no question. A check model reads a command that is hard to undo or that changes a skill or the memory, and blocks it when you did not ask for it. After outside content in the turn, it also reads each inline script, and a shell write to a skill or to the memory asks you. A change of the config, the database, the secrets, or a program start still asks. A group or topic with no stored mode is guarded.",
  ],
])
const CRON: [string, string][] = [
  ["deny", "A cron run refuses a dangerous command with no question."],
  ["approve", "A cron run lets a dangerous command run."],
]

const mcpRows = computed(() => {
  const out: { key: string; server: string; tool: string; class: string }[] = []
  for (const [server, classes] of Object.entries(props.fixed.mcp_classes ?? {}))
    for (const [cls, n] of Object.entries(classes))
      out.push({
        key: server + ":" + cls,
        server,
        tool: n === 1 ? "1 tool" : `${n} tools`,
        class: cls,
      })
  return out as Record<string, unknown>[]
})
const mcpCols: Column[] = [
  { key: "server", label: "Server", type: "text" },
  { key: "tool", label: "Tools", type: "text" },
  { key: "class", label: "Class", type: "badge" },
]
</script>

<template>
  <div class="flex flex-col gap-4">
    <Card>
      <CardHeader>
        <CardTitle>Process mode</CardTitle>
        <CardDescription>Set in <code>approvals.mode</code>.</CardDescription>
      </CardHeader>
      <CardContent>
        <ul class="flex flex-col gap-1 text-sm">
          <li v-for="[k, text] in PROCESS" :key="k">
            <code class="font-mono">{{ k }}</code>
            {{ " " }}<Badge v-if="k === processMode" variant="secondary">now</Badge> {{ " "
            }}{{ text }}
          </li>
        </ul>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>Chat mode</CardTitle>
        <CardDescription>Set in <code>approvals.chat_mode</code>.</CardDescription>
      </CardHeader>
      <CardContent>
        <ul class="flex flex-col gap-1 text-sm">
          <li v-for="[k, text] in CHAT" :key="k">
            <code class="font-mono">{{ k }}</code>
            {{ " " }}<Badge v-if="k === chatMode" variant="secondary">now</Badge> {{ " "
            }}{{ text }}
          </li>
        </ul>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>Cron mode</CardTitle>
        <CardDescription>Set in <code>approvals.cron_mode</code>.</CardDescription>
      </CardHeader>
      <CardContent>
        <ul class="flex flex-col gap-1 text-sm">
          <li v-for="[k, text] in CRON" :key="k">
            <code class="font-mono">{{ k }}</code>
            {{ " " }}<Badge v-if="k === cronMode" variant="secondary">now</Badge> {{ " "
            }}{{ text }}
          </li>
        </ul>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>Protected paths</CardTitle>
      </CardHeader>
      <CardContent>
        <Collapsible v-if="fixed.protected_paths.length">
          <CollapsibleTrigger as-child>
            <Button variant="ghost" size="sm">
              {{ fixed.protected_paths.length }}
              {{ fixed.protected_paths.length === 1 ? "path" : "paths" }}
            </Button>
          </CollapsibleTrigger>
          <CollapsibleContent>
            <pre class="rounded-md bg-muted p-2 font-mono text-xs break-all whitespace-pre-wrap">{{
              fixed.protected_paths.join("\n")
            }}</pre>
          </CollapsibleContent>
        </Collapsible>
        <p v-else class="text-sm text-muted-foreground">None.</p>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>Human-only rules</CardTitle>
      </CardHeader>
      <CardContent>
        <ul v-if="fixed.human_only.length" class="flex flex-col gap-1 text-sm">
          <li v-for="r in fixed.human_only" :key="r" class="flex items-center gap-2">
            <LockIcon :class="cn('size-4 shrink-0', GLYPH_TONE_CLASS.warn)" />{{ r }}
          </li>
        </ul>
        <p v-else class="text-sm text-muted-foreground">None.</p>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>MCP classes</CardTitle>
      </CardHeader>
      <CardContent>
        <DataTable
          v-if="mcpRows.length"
          :columns="mcpCols"
          :rows="mcpRows"
          row-key="key"
          page-key="rules-mcp"
          page-label="MCP classes"
        />
        <p v-else class="text-sm text-muted-foreground">None.</p>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>ACP presets</CardTitle>
      </CardHeader>
      <CardContent>
        <ul v-if="fixed.acp_presets.length" class="flex flex-col gap-1 text-sm">
          <li v-for="p in fixed.acp_presets" :key="p">{{ p }}</li>
        </ul>
        <p v-else class="text-sm text-muted-foreground">None.</p>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>ACP work folders</CardTitle>
      </CardHeader>
      <CardContent>
        <pre
          v-if="fixed.acp_workdirs.length"
          class="rounded-md bg-muted p-2 font-mono text-xs break-all whitespace-pre-wrap"
          >{{ fixed.acp_workdirs.join("\n") }}</pre>
        <p v-else class="text-sm text-muted-foreground">None.</p>
      </CardContent>
    </Card>
    <Card>
      <CardHeader>
        <CardTitle>Toolsets</CardTitle>
      </CardHeader>
      <CardContent>
        <ul v-if="Object.keys(fixed.toolsets).length" class="flex flex-col gap-1 text-sm">
          <li v-for="(sets, ch) in fixed.toolsets" :key="ch">
            <b>{{ ch }}</b
            >: {{ sets.join(", ") }}
          </li>
        </ul>
        <p v-else class="text-sm text-muted-foreground">None.</p>
      </CardContent>
    </Card>
  </div>
</template>
