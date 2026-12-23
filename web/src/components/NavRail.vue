<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from "vue"
import { useRoute } from "vue-router"
import { ICONS } from "@/lib/icons"
import { GROUP_LABELS, PAGES, groupPages, navSection, type PageGroup } from "@/lib/pages"
import { cn } from "@/lib/utils"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Separator } from "@/components/ui/separator"
import { Kbd } from "@/components/ui/kbd"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { cards } from "../stores/cards"
import BrandMark from "./BrandMark.vue"

const GROUPS: PageGroup[] = ["work", "agent", "host"]
const FOOTER = PAGES.filter((p) => p.footer)

const route = useRoute()
const section = computed(() => navSection(String(route.name ?? "")))

// On a tablet the name is hidden text, so the name uses sr-only there.
const media = globalThis.matchMedia?.("(max-width: 1023px)")
const tablet = ref(media?.matches ?? false)
function onMedia(e: MediaQueryListEvent): void {
  tablet.value = e.matches
}
onMounted(() => media?.addEventListener("change", onMedia))
onBeforeUnmount(() => media?.removeEventListener("change", onMedia))

// Sends Ctrl+K to document, so App.vue opens the palette.
function openPalette(): void {
  document.dispatchEvent(new KeyboardEvent("keydown", { key: "k", ctrlKey: true, bubbles: true }))
}
</script>

<template>
  <TooltipProvider :delay-duration="0">
    <nav
      class="bg-card text-card-foreground flex h-full w-full flex-col gap-1 p-2"
      aria-label="Pages"
    >
      <div class="flex items-center gap-2 px-2 py-2">
        <BrandMark />
        <span class="font-semibold tracking-tight max-lg:hidden">Tether</span>
      </div>
      <Tooltip :disabled="!tablet">
        <TooltipTrigger as-child>
          <Button variant="outline" class="justify-start gap-2" @click="openPalette">
            <component :is="ICONS.search" />
            <span :class="tablet ? 'sr-only' : 'grow text-left'">Search</span>
            <Kbd class="max-lg:hidden">Ctrl K</Kbd>
          </Button>
        </TooltipTrigger>
        <TooltipContent side="right">Search (Ctrl K)</TooltipContent>
      </Tooltip>
      <template v-for="(g, i) in GROUPS" :key="g">
        <Separator v-if="tablet && i > 0" />
        <h2
          :id="'rail-' + g"
          :class="
            tablet
              ? 'sr-only'
              : 'text-muted-foreground px-3 pt-3 pb-1 text-xs font-medium uppercase'
          "
        >
          {{ GROUP_LABELS[g] }}
        </h2>
        <ul :aria-labelledby="'rail-' + g" class="flex flex-col gap-1">
          <li v-for="p in groupPages(g)" :key="p.name">
            <Tooltip :disabled="!tablet">
              <TooltipTrigger as-child>
                <RouterLink
                  :to="{ name: p.name }"
                  :class="
                    cn(
                      'hover:bg-accent hover:text-accent-foreground flex items-center gap-2 rounded-md px-3 py-2 text-sm',
                      section === p.name && 'bg-accent text-accent-foreground',
                    )
                  "
                  :aria-current="section === p.name ? 'page' : undefined"
                >
                  <component :is="ICONS[p.icon!]" />
                  <span :class="tablet ? 'sr-only' : 'truncate'">{{ p.label }}</span>
                  <Badge v-if="p.name === 'security' && cards.open.length" variant="destructive">{{
                    cards.open.length
                  }}</Badge>
                </RouterLink>
              </TooltipTrigger>
              <TooltipContent side="right">{{ p.label }}</TooltipContent>
            </Tooltip>
          </li>
        </ul>
      </template>
      <div class="mt-auto"></div>
      <template v-for="f in FOOTER" :key="f.name">
        <Tooltip :disabled="!tablet">
          <TooltipTrigger as-child>
            <RouterLink
              :to="{ name: f.name }"
              :class="
                cn(
                  'hover:bg-accent hover:text-accent-foreground flex items-center gap-2 rounded-md px-3 py-2 text-sm',
                  section === f.name && 'bg-accent text-accent-foreground',
                )
              "
              :aria-current="section === f.name ? 'page' : undefined"
            >
              <component :is="ICONS[f.icon!]" />
              <span :class="tablet ? 'sr-only' : 'truncate'">{{ f.label }}</span>
              <Badge v-if="f.name === 'security' && cards.open.length" variant="destructive">{{
                cards.open.length
              }}</Badge>
            </RouterLink>
          </TooltipTrigger>
          <TooltipContent side="right">{{ f.label }}</TooltipContent>
        </Tooltip>
      </template>
    </nav>
  </TooltipProvider>
</template>
