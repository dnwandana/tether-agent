<script setup lang="ts">
import { computed } from "vue"
import type { CostView } from "../../api/types.gen"
import { MessageFooter } from "@/components/ui/message"
import { duration } from "../../lib/time"
import { tokens, usd } from "../../lib/format"

const props = defineProps<{ cost: CostView }>()

const model = computed(() =>
  props.cost.answered_by
    ? `${props.cost.model} · answered by ${props.cost.answered_by}`
    : props.cost.model,
)
const money = computed(() => usd(props.cost.usd, { unpriced: props.cost.unpriced }))
</script>

<template>
  <MessageFooter class="flex-wrap gap-x-3 gap-y-1 font-mono">
    <span>{{ model }}</span>
    <span>{{ cost.calls }} calls</span>
    <span>{{ tokens(cost.in) }} in ({{ tokens(cost.cached) }} cached)</span>
    <span>{{ tokens(cost.out) }} out</span>
    <span>{{ money }}</span>
    <span>{{ duration(cost.seconds) }}</span>
  </MessageFooter>
</template>
