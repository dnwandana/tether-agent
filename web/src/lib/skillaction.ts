import { ref, type Ref } from "vue"
import { api } from "../api/client"
import type { TaskView } from "../api/types.gen"
import { confirm, toast } from "../stores/ui"
import { friendlyError } from "./errors"
import type { Tone } from "./skills"
import { useTask } from "./task"

export type SkillAction =
  "install" | "update" | "uninstall" | "reset" | "restore" | "keep" | "unkeep" | "check"
export type SkillRun = {
  id: string
  name: string
  action: SkillAction
  waiting: boolean
}

const verbs: Record<Exclude<SkillAction, "check">, [string, string]> = {
  install: ["Installing", "Installed"],
  update: ["Updating", "Updated"],
  uninstall: ["Uninstalling", "Uninstalled"],
  reset: ["Resetting", "Reset"],
  restore: ["Restoring", "Restored"],
  keep: ["Keeping", "Kept"],
  unkeep: ["Releasing", "Released"],
}

function verdictTone(v: string): Tone {
  if (v === "safe") return "ok"
  if (v === "dangerous") return "bad"
  return "warn"
}

// Posts and follows the skill tasks. onDone gets the past verb of the action, or "" for a check.
export function useSkillAction(opts: {
  onDone: (verb: string, name: string, ok: boolean, t: TaskView) => void
}): {
  start: (name: string, action: SkillAction, force?: boolean) => Promise<void>
  track: (id: string, name: string, action: SkillAction) => void
  verbs: Record<Exclude<SkillAction, "check">, [string, string]>
  verdictTone: (v: string) => Tone
  busy: Ref<SkillRun | null>
} {
  const task = useTask()
  const busy = ref<SkillRun | null>(null)

  function track(id: string, name: string, action: SkillAction): void {
    busy.value = { id, name, action, waiting: false }
    task.follow(id, {
      onProgress: (t) => {
        if (busy.value && busy.value.id === id) busy.value.waiting = t.waiting
      },
      onEnd: (t) => {
        busy.value = null
        const verb = action === "check" ? "" : (verbs[action]?.[1] ?? "")
        opts.onDone(verb, name, t.state === "done", t)
      },
    })
  }

  // Posts one skill action. Reset and uninstall ask a confirm first.
  async function start(name: string, action: SkillAction, force?: boolean): Promise<void> {
    if (action === "check") return
    if (action === "reset") {
      const ok = await confirm({
        title: `Reset /${name}?`,
        body: "The bundled version replaces your local changes.",
        confirmLabel: "Reset",
      })
      if (!ok) return
    }
    if (action === "uninstall") {
      const ok = await confirm({
        title: `Remove /${name}?`,
        body: "A confirm card follows in Waiting.",
        confirmLabel: "Remove",
        danger: true,
      })
      if (!ok) return
    }
    let id = ""
    try {
      const path = `/api/skills/${encodeURIComponent(name)}/${action}`
      const r = force
        ? await api<{ task_id: string }>("POST", path, { force: true })
        : await api<{ task_id: string }>("POST", path)
      id = r.task_id
    } catch (e) {
      toast(friendlyError(e), "error")
      return
    }
    toast(`${verbs[action][0]} /${name}…`, "info")
    track(id, name, action)
  }

  return { start, track, verbs, verdictTone, busy }
}
