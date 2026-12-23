import { readFileSync } from "node:fs"
import { join } from "node:path"
import { describe, expect, it } from "vitest"
import { render, screen } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import PageHeader from "./PageHeader.vue"
import { pageLabel, pageOf } from "../lib/pages"

const HELP = "Help for the pages: docs/wiki/Dashboard.md#pages"

describe("PageHeader", () => {
  it("draws the registry label as the one h1, with no router", () => {
    render(PageHeader, { props: { page: "jobs" } })
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1)
    expect(screen.getByRole("heading", { level: 1, name: pageLabel("jobs") })).toBeTruthy()
  })

  it("uses the title prop over the registry label", () => {
    render(PageHeader, { props: { page: "ops", title: "System operations" } })
    expect(screen.getByRole("heading", { level: 1 }).textContent?.trim()).toBe("System operations")
  })

  it("shows the registry description, or the desc prop", () => {
    const a = render(PageHeader, { props: { page: "jobs" } })
    expect(screen.getByText(pageOf("jobs")!.desc)).toBeTruthy()
    a.unmount()
    render(PageHeader, {
      props: { page: "jobs", desc: "Jobs that run on a schedule." },
    })
    expect(screen.getByText("Jobs that run on a schedule.")).toBeTruthy()
  })

  it("draws the action slot", () => {
    render(PageHeader, {
      props: { page: "jobs" },
      slots: { action: '<button type="button">New job</button>' },
    })
    expect(screen.getByRole("button", { name: "New job" })).toBeTruthy()
  })

  it("shows the time of the last load in mono and emits refresh", async () => {
    const r = render(PageHeader, {
      props: {
        page: "jobs",
        updatedAt: new Date(2026, 10, 23, 9, 5),
        stale: false,
      },
    })
    expect(screen.getByText(/Updated 09:05/).className).toContain("font-mono")
    const btn = screen.getByRole("button", { name: "Refresh" })
    expect(btn.querySelector("svg")).toBeNull()
    expect(btn.getAttribute("data-slot")).toBe("button")
    await userEvent.setup().click(btn)
    expect(r.emitted().refresh).toHaveLength(1)
  })

  it("shows Refresh with no time before the first load, and marks a load as busy", () => {
    const r = render(PageHeader, {
      props: { page: "jobs", updatedAt: null, stale: true },
    })
    expect(r.container.textContent).not.toContain("Updated")
    const btn = screen.getByRole("button", { name: "Refresh" })
    expect(btn.closest("[aria-busy]")!.getAttribute("aria-busy")).toBe("true")
  })

  it("shows no Refresh when the page gives no updatedAt", () => {
    render(PageHeader, { props: { page: "start" } })
    expect(screen.queryByRole("button", { name: "Refresh" })).toBeNull()
    expect(screen.getByRole("link", { name: HELP })).toBeTruthy()
  })

  it("links to the Pages help of the wiki in a new tab", () => {
    render(PageHeader, { props: { page: "jobs", updatedAt: null } })
    const a = screen.getByRole("link", { name: HELP })
    expect(a.textContent!.trim()).toBe("?")
    expect(a.getAttribute("href")).toBe(
      "https://github.com/dnwandana/tether-agent/wiki/Dashboard#pages",
    )
    expect(a.getAttribute("target")).toBe("_blank")
    expect(a.getAttribute("rel")).toBe("noreferrer")
    expect(a.getAttribute("title")).toBe("docs/wiki/Dashboard.md#pages")
    expect(a.getAttribute("data-slot")).toBe("button")
  })

  it("does not use the router", () => {
    const src = readFileSync(join(import.meta.dirname, "PageHeader.vue"), "utf8")
    expect(src).not.toMatch(/vue-router|RouterLink|useRoute/)
  })
})
