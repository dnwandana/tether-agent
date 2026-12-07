import { onBeforeUnmount } from "vue"
import type { TaskView } from "../api/types.gen"
import { followTask } from "./live"

// Returns true for the states that end a task. "lost" comes only from followTask.
export function taskEnded(state: string): boolean {
  return state === "done" || state === "error" || state === "lost"
}

// Follows tasks by the task event. Each open follow stops when the component unmounts.
export function useTask(): {
  follow(id: string, h: { onProgress?: (t: TaskView) => void; onEnd: (t: TaskView) => void }): void
} {
  const stops = new Set<() => void>()
  let gone = false
  onBeforeUnmount(() => {
    gone = true
    stops.forEach((f) => f())
    stops.clear()
  })
  function follow(
    id: string,
    h: { onProgress?: (t: TaskView) => void; onEnd: (t: TaskView) => void },
  ): void {
    let stop: (() => void) | null = null
    let ended = false
    stop = followTask(id, (t) => {
      if (ended || gone) return
      if (!taskEnded(t.state ?? "")) {
        h.onProgress?.(t)
        return
      }
      ended = true
      if (stop) {
        stop()
        stops.delete(stop)
      }
      h.onEnd(t)
    })
    // A follow that starts after unmount, or that ends inside followTask, stops at once.
    if (ended || gone) stop()
    else stops.add(stop)
  }
  return { follow }
}
