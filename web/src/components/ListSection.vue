<script setup lang="ts">
import { computed, onBeforeUnmount, ref, useId, watch } from "vue"
import { ChevronDown } from "@lucide/vue"

const props = withDefaults(defineProps<{ title: string; count: number; emptyText?: string }>(), {
  emptyText: "No rows to show.",
})
defineSlots<{ default(): unknown; empty?(): unknown }>()

const bodyId = useId()
const open = ref(true)
const phone = ref(false)

// The phone query is the same as the one in DataTable.
const mq = globalThis.matchMedia?.("(max-width: 599px)")
const onChange = (e: { matches: boolean }) => {
  phone.value = e.matches
}
if (mq) {
  phone.value = mq.matches
  mq.addEventListener("change", onChange)
}
onBeforeUnmount(() => mq?.removeEventListener("change", onChange))

// A new row opens a section that the owner closed.
watch(
  () => props.count,
  (n, old) => {
    if (old === 0 && n > 0) open.value = true
  },
)

const shown = computed(() => !phone.value || open.value)
</script>

<template>
  <section data-slot="list-section" class="grid gap-2">
    <h2 v-if="count > 0 && phone" class="text-sm font-semibold">
      <button
        type="button"
        class="flex min-h-11 w-full items-center gap-2 text-left"
        :aria-expanded="open"
        :aria-controls="bodyId"
        @click="open = !open"
      >
        <span>{{ title }}</span
        >{{ " " }}<span class="font-mono tabular-nums text-muted-foreground">{{ count }}</span>
        <ChevronDown
          class="ml-auto size-4 transition-transform"
          :class="open ? '' : '-rotate-90'"
          aria-hidden="true"
        />
      </button>
    </h2>
    <template v-else-if="count > 0">
      <h2 class="flex items-baseline gap-2 text-sm font-semibold">
        <span>{{ title }}</span
        >{{ " " }}<span class="font-mono tabular-nums text-muted-foreground">{{ count }}</span>
      </h2>
    </template>
    <div v-else :class="$slots.empty ? 'flex flex-col gap-2' : 'flex items-baseline gap-2'">
      <h2 class="flex items-baseline gap-2 text-sm font-semibold">
        <span>{{ title }}</span
        >{{ " " }}<span class="font-mono tabular-nums text-muted-foreground">{{ count }}</span>
      </h2>
      <slot name="empty">
        <p class="text-sm text-muted-foreground">{{ emptyText }}</p>
      </slot>
    </div>
    <div v-if="count > 0" :id="bodyId" v-show="shown" data-slot="list-section-body">
      <slot />
    </div>
  </section>
</template>
