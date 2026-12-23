<script setup lang="ts">
import { computed } from "vue"
import { CircleAlertIcon, ListIcon } from "@lucide/vue"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { ICONS, type IconName } from "../lib/icons"

const props = defineProps<{
  state: "loading" | "empty" | "error"
  title?: string
  text?: string
  hint?: string
  action?: string
  shape?: "list" | "cards"
  icon?: IconName
  status?: number | null
}>()
const emptyIcon = computed(() => (props.icon ? ICONS[props.icon] : ListIcon))
const emit = defineEmits<{ action: [] }>()
</script>

<template>
  <div v-if="state === 'loading'" role="status" aria-busy="true" aria-label="Loading">
    <div v-if="shape === 'cards'" class="grid gap-4 tab:grid-cols-3">
      <div v-for="n in 3" :key="n" data-slot="skeleton-card" class="rounded-xl border p-4">
        <Skeleton class="h-4 w-1/3 bg-muted" />
        <Skeleton class="mt-3 h-6 w-1/2 bg-muted" />
        <Skeleton class="mt-3 h-2 w-full bg-muted" />
      </div>
    </div>
    <template v-else>
      <div v-for="n in 5" :key="n" data-slot="skeleton-row" class="flex items-center gap-3 py-2">
        <Skeleton class="size-6 bg-muted" />
        <Skeleton class="h-4 flex-1 bg-muted" />
        <Skeleton class="h-4 w-[15%] bg-muted" />
        <Skeleton class="h-4 w-[10%] bg-muted" />
      </div>
    </template>
  </div>
  <Empty v-else-if="state === 'empty'">
    <EmptyHeader>
      <EmptyMedia variant="icon"><component :is="emptyIcon" /></EmptyMedia>
      <EmptyTitle>{{ title ?? text }}</EmptyTitle>
      <EmptyDescription v-if="title && text">{{ text }}</EmptyDescription>
      <EmptyDescription v-if="hint" data-hint>{{ hint }}</EmptyDescription>
    </EmptyHeader>
    <EmptyContent v-if="action">
      <Button variant="secondary" @click="emit('action')">{{ action }}</Button>
    </EmptyContent>
  </Empty>
  <Alert v-else variant="destructive">
    <CircleAlertIcon />
    <AlertTitle>{{ title ?? "Could not load" }}</AlertTitle>
    <AlertDescription>
      <span data-cause>{{ text }}</span>
      <span v-if="status && status > 0 && text !== `HTTP ${status}`" data-status class="font-mono"
        >HTTP {{ status }}</span
      >
      <span v-if="hint" data-hint>{{ hint }}</span>
      <Button variant="secondary" size="sm" @click="emit('action')">
        {{ action ?? "Retry" }}
      </Button>
    </AlertDescription>
  </Alert>
</template>
