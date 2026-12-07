import { useRoute, useRouter, type LocationQuery } from "vue-router"
import { rememberListQuery } from "../stores/ui"

// Returns true when the two queries hold the same keys and values.
function sameQuery(a: Record<string, string>, b: LocationQuery): boolean {
  const ak = Object.keys(a)
  const bk = Object.keys(b)
  return ak.length === bk.length && ak.every((k) => a[k] === b[k])
}

// Keeps the filters of a list page in the route query. The sync writes the query only on the
// route of the name and only when it changes. A write during a navigation to another route
// cancels that navigation. The sync also keeps the query for the back link of the detail page.
export function useListRouteQuery(
  name: string,
  build: () => Record<string, string>,
): { sync: () => void } {
  const route = useRoute()
  const router = useRouter()
  function sync(): void {
    if (route.name !== name) return
    const q = build()
    rememberListQuery(name, q)
    if (sameQuery(q, route.query)) return
    void router.replace({ query: q })
  }
  return { sync }
}
