// One entry for each page and for each palette row that is not a route. The router, the rail, the tab bar, the palette, and the page headers read it.
import type { IconName } from "./icons"

export type PageName =
  | "chat"
  | "sessions"
  | "transcript"
  | "jobs"
  | "job"
  | "goals"
  | "goal"
  | "security"
  | "skills"
  | "skill"
  | "memory"
  | "usage"
  | "models"
  | "system"
  | "ops"
  | "access"
  | "start"
  | "signin"

export type PageGroup = "work" | "agent" | "host"

export interface PageEntry {
  name: PageName
  path: string
  file: string
  label: string
  desc: string
  icon: IconName | null
  group: PageGroup | null
  parent?: PageName
  tab?: boolean
  footer?: boolean
  public?: boolean
  meta?: { ownScroll?: boolean }
}

export interface ActionEntry {
  name: "waiting"
  label: string
  desc: string
  icon: IconName
  action: "tray"
}

const PAGE_LIST: PageEntry[] = [
  {
    name: "chat",
    path: "/chat",
    file: "ChatPage.vue",
    label: "Chat",
    desc: "Talk to the agent",
    icon: "chat",
    group: "work",
    tab: true,
    meta: { ownScroll: true },
  },
  {
    name: "sessions",
    path: "/sessions",
    file: "SessionsPage.vue",
    label: "Sessions",
    desc: "Past conversations",
    icon: "sessions",
    group: "work",
  },
  {
    name: "transcript",
    path: "/sessions/:id",
    file: "TranscriptPage.vue",
    label: "Transcript",
    desc: "The messages of one session",
    icon: null,
    group: null,
    parent: "sessions",
    meta: { ownScroll: true },
  },
  {
    name: "jobs",
    path: "/jobs",
    file: "JobsPage.vue",
    label: "Jobs",
    desc: "Scheduled and watch jobs",
    icon: "jobs",
    group: "work",
    tab: true,
  },
  {
    name: "job",
    path: "/jobs/:id",
    file: "JobDetailPage.vue",
    label: "Job",
    desc: "The runs and the settings of one job",
    icon: null,
    group: null,
    parent: "jobs",
  },
  {
    name: "goals",
    path: "/goals",
    file: "GoalsPage.vue",
    label: "Goals",
    desc: "Standing goals and their state",
    icon: "goals",
    group: "work",
  },
  {
    name: "goal",
    path: "/goals/:session",
    file: "GoalDetailPage.vue",
    label: "Goal",
    desc: "The contract and the gates of one goal",
    icon: null,
    group: null,
    parent: "goals",
  },
  {
    name: "security",
    path: "/security",
    file: "SecurityPage.vue",
    label: "Approvals and security",
    desc: "Modes, grants, and the decision log",
    icon: "security",
    group: "agent",
  },
  {
    name: "skills",
    path: "/skills",
    file: "SkillsPage.vue",
    label: "Skills",
    desc: "Installed skills and the catalog",
    icon: "skills",
    group: "agent",
  },
  {
    name: "skill",
    path: "/skills/:name",
    file: "SkillDetailPage.vue",
    label: "Skill",
    desc: "The files and the guard verdict of one skill",
    icon: null,
    group: null,
    parent: "skills",
  },
  {
    name: "memory",
    path: "/memory",
    file: "MemoryPage.vue",
    label: "Memory",
    desc: "Topics the agent remembers",
    icon: "memory",
    group: "agent",
  },
  {
    name: "usage",
    path: "/usage",
    file: "UsagePage.vue",
    label: "Usage",
    desc: "Tokens and cost over time",
    icon: "usage",
    group: "host",
  },
  {
    name: "models",
    path: "/models",
    file: "ModelsPage.vue",
    label: "Models",
    desc: "Provider entries and health",
    icon: "models",
    group: "agent",
  },
  {
    name: "system",
    path: "/system",
    file: "SystemPage.vue",
    label: "System",
    desc: "Doctor, servers, and runtime",
    icon: "system",
    group: "host",
  },
  {
    name: "ops",
    path: "/system/ops",
    file: "OpsPage.vue",
    label: "System operations",
    desc: "Backup, update, restart, log, and config",
    icon: "ops",
    group: "host",
  },
  {
    name: "access",
    path: "/access",
    file: "AccessPage.vue",
    label: "Access",
    desc: "Owners and pairing",
    icon: "access",
    group: "host",
  },
  {
    name: "start",
    path: "/start",
    file: "GettingStartedPage.vue",
    label: "Getting started",
    desc: "Setup steps",
    icon: "start",
    group: "host",
    footer: true,
  },
  {
    name: "signin",
    path: "/signin",
    file: "SignInPage.vue",
    label: "Sign in",
    desc: "Sign in to the dashboard",
    icon: null,
    group: null,
    public: true,
  },
]

export const PAGES: readonly PageEntry[] = Object.freeze(PAGE_LIST)

export const ACTIONS: readonly ActionEntry[] = Object.freeze([
  {
    name: "waiting",
    label: "Waiting for you",
    desc: "Cards that wait for your answer",
    icon: "waiting",
    action: "tray",
  },
])

export const GROUP_LABELS: Readonly<Record<PageGroup, string>> = Object.freeze({
  work: "Work",
  agent: "Agent",
  host: "Host",
})

export function pageOf(name: string): PageEntry | undefined {
  return PAGES.find((p) => p.name === name)
}

export function pageLabel(name: PageName): string {
  return pageOf(name)?.label ?? name
}

// Returns the list page of a child page, else the name itself.
export function navSection(name: string): PageName | undefined {
  const p = pageOf(name)
  return p ? (p.parent ?? p.name) : undefined
}

export function groupPages(group: PageGroup): PageEntry[] {
  return PAGES.filter((p) => p.group === group && !p.footer)
}

export function isPublic(name: string | symbol | null | undefined): boolean {
  return typeof name === "string" && pageOf(name)?.public === true
}
