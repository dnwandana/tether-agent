import { reactive } from "vue"
import type { Notice, Snapshot } from "../api/types.gen"

type Batch = { name: string; data: unknown }[]

// NOTICE_MAX is the size of the notice buffer of the server.
const NOTICE_MAX = 20

// notices holds the messages that came with no live turn: the boot notice, goal notices,
// cron deliveries, and the replies of resumed turns. It also holds the status line of each
// background delegation, which a later event with the same id replaces. The newest is last.
export const notices = reactive({ list: [] as Notice[] })

// upsertNotice replaces the item that has the same non-empty id, in the same place.
// Else it appends the notice and keeps the last NOTICE_MAX items.
function upsertNotice(list: Notice[], n: Notice): Notice[] {
  if (n.id) {
    const i = list.findIndex((x) => x.id === n.id)
    if (i >= 0) return list.map((x, j) => (j === i ? n : x))
  }
  return [...list, n].slice(-NOTICE_MAX)
}

export function applyNoticeEvents(batch: Batch): void {
  for (const e of batch) {
    switch (e.name) {
      case "hello":
        notices.list = ((e.data as Snapshot).notices ?? []).reduce(upsertNotice, [] as Notice[])
        break
      case "notice":
      case "notice.update":
        notices.list = upsertNotice(notices.list, e.data as Notice)
        break
    }
  }
}
