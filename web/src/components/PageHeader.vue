<script setup lang="ts">
import { Button } from "@/components/ui/button"
import { computed } from "vue"
import { pageLabel, pageOf, type PageName } from "../lib/pages"

const props = defineProps<{
  page: PageName
  title?: string
  desc?: string
  updatedAt?: Date | null
  stale?: boolean
}>()
const emit = defineEmits<{ refresh: [] }>()

const heading = computed(() => props.title ?? pageLabel(props.page))
const line = computed(() => props.desc ?? pageOf(props.page)?.desc ?? "")
const time = computed(() => {
  const d = props.updatedAt
  if (!(d instanceof Date)) return ""
  return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`
})
</script>

<template>
  <div data-slot="page-header" class="flex flex-col gap-1">
    <div class="flex flex-wrap items-center gap-2">
      <h1 class="text-xl font-semibold tracking-tight">{{ heading }}</h1>
      <slot name="action" />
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
    <p v-if="line" class="text-sm text-muted-foreground">{{ line }}</p>
  </div>
</template>
