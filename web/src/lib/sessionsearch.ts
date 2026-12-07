import { ref, type Ref } from "vue"
import { api } from "../api/client"
import type { SearchHitView } from "../api/types.gen"
import { friendlyError } from "./errors"

// The filters of the sessions page that the search query reads.
export type SessionFilters = {
  search: Ref<string>
  source: Ref<string>
  kind: Ref<string>
  archived: Ref<boolean>
}

const PAGE = 20

// Splits a search snippet into text parts. A part between "[" and "]" is a match.
export function markParts(s: string): { text: string; mark: boolean }[] {
  const out: { text: string; mark: boolean }[] = []
  let cur = ""
  let open = false
  const flush = (): void => {
    if (cur !== "") out.push({ text: cur, mark: open })
    cur = ""
  }
  for (const ch of s) {
    if (ch === "[" && !open) {
      flush()
      open = true
    } else if (ch === "]" && open) {
      flush()
      open = false
    } else cur += ch
  }
  flush()
  return out
}

// Holds the full-text search hits of the sessions page. The ticket counter also serves the
// list load of the page: a reply that is older than the newest request is dropped.
export function useSessionSearch(f: SessionFilters) {
  const hits = ref<SearchHitView[]>([])
  const more = ref(false)
  const error = ref("")
  let seq = 0

  // Starts a request. The returned check is true while that request is the newest.
  function ticket(): () => boolean {
    const my = ++seq
    return () => my === seq
  }

  // Builds the search query with the six keys in a fixed order.
  function path(off: number): string {
    const q = new URLSearchParams({
      q: f.search.value.trim(),
      limit: String(PAGE),
      offset: String(off),
      source: f.source.value,
      kind: f.kind.value,
      archived: f.archived.value ? "1" : "0",
    })
    return "/api/search?" + q.toString()
  }

  async function fetchPage(off: number, append: boolean): Promise<void> {
    const current = ticket()
    try {
      const res = (await api<SearchHitView[]>("GET", path(off))) ?? []
      if (!current()) return
      hits.value = append ? [...hits.value, ...res] : res
      more.value = res.length === PAGE
      error.value = ""
    } catch (e) {
      if (!current()) return
      error.value = "Search failed: " + friendlyError(e)
    }
  }

  return {
    hits,
    more,
    error,
    ticket,
    search: () => fetchPage(0, false),
    loadMore: () => fetchPage(hits.value.length, true),
    clear(): void {
      hits.value = []
      more.value = false
      error.value = ""
    },
  }
}
