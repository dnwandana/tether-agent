import { defineComponent, h, type Component } from "vue"
import { createRouter, createWebHistory, type RouteRecordRaw } from "vue-router"
import { prefs } from "./stores/ui"
import { onNewBuild } from "./lib/update"
import { PAGES, isPublic } from "./lib/pages"

declare module "vue-router" {
  interface RouteMeta {
    ownScroll?: boolean
  }
}

type RouteComponent = Component

// The page modules that exist in the pages folder. A route with no page file shows an empty page.
const pages = import.meta.glob<{ default: RouteComponent }>("./pages/*.vue")

const emptyPage = defineComponent({ render: () => h("div", { class: "page" }) })

// Returns the lazy page of the file, or an empty page when the file does not exist yet.
function page(file: string): () => Promise<RouteComponent> {
  const load = pages["./pages/" + file]
  if (!load) return () => Promise.resolve(emptyPage)
  return async () => (await load()).default
}

// Returns true when the browser has a stored session header.
function hasSession(): boolean {
  try {
    return !!localStorage.getItem("tether.session")
  } catch {
    return false
  }
}

const routes: RouteRecordRaw[] = [
  {
    path: "/",
    redirect: (to) => {
      if (to.hash.startsWith("#code=")) return { name: "signin", hash: to.hash }
      const last = prefs.lastRoute
      if (last && last !== "/" && !last.startsWith("/signin")) return last
      return { name: "chat" }
    },
  },
  ...PAGES.map((p) => ({
    name: p.name,
    path: p.path,
    component: page(p.file),
    meta: p.meta ?? {},
  })),
  { path: "/:rest(.*)*", redirect: () => ({ name: "chat", params: {} }) },
]

// The scrollTop of the .scroll box for each history entry, by history.state.position.
const positions = new Map<number, number>()
const POSITIONS_MAX = 50
// The scrollTop to restore after a back or a forward. The page restores it after its first load.
let pendingTop: number | null = null
// The history position of the page on screen.
let leftPosition: number | null = null

// Returns the page scroll box, or null on Chat.
function scrollBox(): HTMLElement | null {
  return document.querySelector<HTMLElement>(".scroll")
}

// Returns "auto" when the system asks for reduced motion, else "smooth".
function motion(): ScrollBehavior {
  return globalThis.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches ? "auto" : "smooth"
}

// Returns history.state.position, or null when the state has no position.
function historyPosition(): number | null {
  const p = (globalThis.history?.state as { position?: unknown } | null)?.position
  return typeof p === "number" ? p : null
}

export const router = createRouter({
  history: createWebHistory(),
  routes,
  // The router scrolls the .scroll box, not the window. It always returns false.
  // A change of only the query keeps the scroll position.
  // A hash like #card-<id> scrolls to the element with that id.
  scrollBehavior(to, from, saved) {
    if (to.hash) {
      let el: HTMLElement | null = null
      try {
        el = document.getElementById(decodeURIComponent(to.hash.slice(1)))
      } catch {
        el = null
      }
      if (el) {
        el.scrollIntoView({ behavior: motion(), block: "start" })
        el.classList.add("pulse")
        el.addEventListener("animationend", () => el.classList.remove("pulse"), { once: true })
      }
    } else if (saved) {
      const pos = historyPosition()
      pendingTop = pos === null ? null : (positions.get(pos) ?? null)
    } else {
      // A change of only the query, for example a page of a table, keeps the scroll position.
      // DataTable scrolls the top of the table into view on a page change.
      const box = scrollBox()
      if (box && to.path !== from.path) box.scrollTop = 0
      pendingTop = null
    }
    return false
  },
})

// Sets the scroll box to the position of a back or a forward, once. A page calls it after its
// first load ends, because a restore before the data renders is cut short.
export function restorePendingScroll(): void {
  const box = scrollBox()
  if (pendingTop !== null && box) box.scrollTop = pendingTop
  pendingTop = null
}

// Matches the chunk load errors of Chrome, Firefox, Safari, and the CSS preload of Vite.
const CHUNK_ERROR =
  /Failed to fetch dynamically imported module|error loading dynamically imported module|Importing a module script failed|Unable to preload CSS/i

function isChunkError(err: unknown): boolean {
  return err instanceof Error && CHUNK_ERROR.test(err.message)
}

router.beforeEach((to) => {
  const box = scrollBox()
  // On a back, history.state already holds the target entry, so use the entry that we left.
  if (box && leftPosition !== null) {
    // Delete first, so that the Map keeps the newest entry last.
    positions.delete(leftPosition)
    positions.set(leftPosition, box.scrollTop)
    // Keep the newest entries only.
    while (positions.size > POSITIONS_MAX) positions.delete(positions.keys().next().value as number)
  }
  if (!isPublic(to.name) && !hasSession()) return { name: "signin", hash: to.hash }
})

router.afterEach((to) => {
  leftPosition = historyPosition()
  // A sign-in code never goes into tether.route.
  if (!isPublic(to.name) && !to.hash.startsWith("#code=")) prefs.lastRoute = to.fullPath
})

// The chunk names of an old page do not exist after an upgrade. Show the update banner.
router.onError((err) => {
  if (isChunkError(err)) onNewBuild()
})
