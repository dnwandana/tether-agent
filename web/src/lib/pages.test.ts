import { readFileSync } from "node:fs"
import { join } from "node:path"
import { describe, expect, it } from "vitest"
import {
  ACTIONS,
  GROUP_LABELS,
  PAGES,
  groupPages,
  isPublic,
  navSection,
  pageLabel,
  pageOf,
} from "./pages"

const EXPECTED = [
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

const names = (g: "work" | "agent" | "host") => groupPages(g).map((p) => p.name)

describe("page registry", () => {
  it("has one entry for each route, in the route order", () => {
    expect(PAGES).toEqual(EXPECTED)
  })

  it("has signin as the only public page", () => {
    expect(PAGES.filter((p) => p.public).map((p) => p.name)).toEqual(["signin"])
    expect(isPublic("signin")).toBe(true)
    for (const n of ["chat", "start", "nope", "", null, undefined, Symbol("signin")])
      expect(isPublic(n), String(n)).toBe(false)
  })

  it("gives ops no parent, and gives each child page its list page", () => {
    expect(pageOf("ops")?.parent).toBeUndefined()
    expect(navSection("ops")).toBe("ops")
    expect(navSection("transcript")).toBe("sessions")
    expect(navSection("job")).toBe("jobs")
    expect(navSection("goal")).toBe("goals")
    expect(navSection("skill")).toBe("skills")
    expect(navSection("chat")).toBe("chat")
    expect(navSection("nope")).toBeUndefined()
  })

  it("groups the rail pages as Work, Agent, and Host", () => {
    expect(GROUP_LABELS).toEqual({
      work: "Work",
      agent: "Agent",
      host: "Host",
    })
    expect(names("work")).toEqual(["chat", "sessions", "jobs", "goals"])
    expect(names("agent")).toEqual(["security", "skills", "memory", "models"])
    expect(names("host")).toEqual(["usage", "system", "ops", "access"])
    expect(PAGES.filter((p) => p.footer).map((p) => p.name)).toEqual(["start"])
  })

  it("gives each reader its entries", () => {
    expect(PAGES.filter((p) => p.tab).map((p) => p.name)).toEqual(["chat", "jobs"])
    const palette = PAGES.filter((p) => !p.parent && !p.public)
    expect(palette).toHaveLength(13)
    expect(palette.length + ACTIONS.length).toBe(14)
    for (const p of palette) expect(p.icon, p.name).toBe(p.name)
    for (const p of PAGES.filter((x) => x.parent || x.public)) {
      expect(p.icon, p.name).toBeNull()
      expect(p.group, p.name).toBeNull()
    }
  })

  it("has the Waiting action of the palette", () => {
    expect(ACTIONS).toEqual([
      {
        name: "waiting",
        label: "Waiting for you",
        desc: "Cards that wait for your answer",
        icon: "waiting",
        action: "tray",
      },
    ])
  })

  it("finds a page and its label", () => {
    expect(pageLabel("ops")).toBe("System operations")
    expect(pageLabel("security")).toBe("Approvals and security")
    expect(pageOf("job")?.path).toBe("/jobs/:id")
    expect(pageOf("nope")).toBeUndefined()
  })

  it("imports no router and no store", () => {
    const src = readFileSync(join(import.meta.dirname, "pages.ts"), "utf8")
    expect(src).not.toContain("vue-router")
    expect(src).not.toContain("stores/")
  })
})
