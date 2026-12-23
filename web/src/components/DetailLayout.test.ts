import { flushPromises } from "@vue/test-utils"
import { render, screen, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { describe, expect, it, vi } from "vitest"
import { createMemoryHistory, createRouter } from "vue-router"
import DetailLayout from "./DetailLayout.vue"
import { pageLabel } from "../lib/pages"
import { rememberListQuery } from "../stores/ui"

const TABS = [
  { id: "contract", label: "Contract" },
  { id: "subgoals", label: "Subgoals", count: 2 },
  { id: "times", label: "Times" },
]
const setup = () => userEvent.setup({ pointerEventsCheck: 0 })

async function mountLayout(path: string, props: Record<string, unknown>, slots = {}) {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { name: "goals", path: "/goals", component: { render: () => null } },
      {
        name: "goal",
        path: "/goals/:session",
        component: { render: () => null },
      },
    ],
  })
  router.push(path)
  await router.isReady()
  const onTab = vi.fn()
  const r = render(DetailLayout, {
    props: {
      parent: "goals",
      title: "Ship v1",
      "onUpdate:tab": onTab,
      ...props,
    },
    slots,
    global: { plugins: [router] },
  })
  await flushPromises()
  return { ...r, router, onTab }
}

describe("DetailLayout", () => {
  it("links the breadcrumb to the parent list with its last query", async () => {
    rememberListQuery("goals", { page: "2" })
    await mountLayout("/goals/s1", {})
    const nav = screen.getByRole("navigation", { name: "Breadcrumb" })
    const link = within(nav).getByRole("link", { name: pageLabel("goals") })
    expect(link.getAttribute("href")).toBe("/goals?page=2")
    expect(within(nav).getByText("Ship v1").getAttribute("aria-current")).toBe("page")
  })

  it("shows the title as the one h1", async () => {
    await mountLayout("/goals/s1", {})
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1)
    expect(screen.getByRole("heading", { level: 1, name: "Ship v1" })).toBeTruthy()
  })

  it("shows the chip with an icon and the facts line in mono", async () => {
    const { container } = await mountLayout("/goals/s1", {
      chip: { text: "Active", tone: "ok" },
      facts: [
        { label: "Turns", value: "3 / 10" },
        { label: "Spend", value: "$0.42", tone: "warn" },
      ],
    })
    const chip = container.querySelector<HTMLElement>('[data-part="chip"]')!
    expect(chip.textContent?.trim()).toBe("Active")
    expect(chip.dataset.tone).toBe("ok")
    expect(chip.className).toContain("text-success")
    expect(chip.querySelector("svg.lucide-circle-check")).not.toBeNull()
    const facts = container.querySelector<HTMLElement>('[data-part="facts"]')!
    expect(facts.className).toContain("font-mono")
    expect(facts.textContent).toContain("Turns 3 / 10")
    expect(facts.textContent).toContain(" · ")
    expect(within(facts).getByText("$0.42").className).toContain("text-warning")
  })

  it("shows the guard verdict and draft only with no tab change", async () => {
    const user = setup()
    const { container } = await mountLayout("/goals/s1?tab=contract", {
      tabs: TABS,
      tab: "contract",
      chip: { text: "Guard: dangerous", tone: "danger" },
      facts: [{ label: "Delivery", value: "draft only", tone: "warn" }],
    })
    const chip = container.querySelector<HTMLElement>('[data-part="chip"]')!
    expect(chip.className).toContain("text-destructive")
    expect(chip.querySelector("svg.lucide-circle-alert")).not.toBeNull()
    expect(screen.getByText("Guard: dangerous")).toBeTruthy()
    expect(screen.getByText("draft only").className).toContain("text-warning")
    expect(screen.getByRole("tab", { name: "Contract" }).getAttribute("aria-selected")).toBe("true")
    await user.click(screen.getByRole("tab", { name: "Times" }))
    await flushPromises()
    expect(screen.getByText("Guard: dangerous")).toBeTruthy()
    expect(screen.getByText("draft only")).toBeTruthy()
  })

  it("keeps the tab in the tab query", async () => {
    const user = setup()
    const { router, onTab, rerender } = await mountLayout("/goals/s1?tab=times", {
      tabs: TABS,
      tab: "contract",
    })
    expect(screen.getByRole("tab", { name: "Times" }).getAttribute("aria-selected")).toBe("true")
    expect(onTab).toHaveBeenCalledWith("times")
    await user.click(screen.getByRole("tab", { name: "Contract" }))
    await flushPromises()
    expect(router.currentRoute.value.query.tab).toBe("contract")
    expect(onTab).toHaveBeenLastCalledWith("contract")
    await rerender({ tab: "subgoals" })
    await flushPromises()
    expect(router.currentRoute.value.query.tab).toBe("subgoals")
  })

  it("selects the first tab for an unknown tab query", async () => {
    await mountLayout("/goals/s1?tab=nope", { tabs: TABS })
    expect(screen.getByRole("tab", { name: "Contract" }).getAttribute("aria-selected")).toBe("true")
  })

  it("changes an unknown tab query and an unknown model write to the tab that shows", async () => {
    const { router, onTab, rerender } = await mountLayout("/goals/s1?tab=nope", { tabs: TABS })
    expect(router.currentRoute.value.query.tab).toBe("contract")
    await rerender({ tab: "nope" })
    await flushPromises()
    expect(onTab).toHaveBeenLastCalledWith("contract")
    expect(router.currentRoute.value.query.tab).toBe("contract")
  })

  it("draws the aside slot outside the tabs, so a tab switch keeps an edit", async () => {
    const user = setup()
    await mountLayout(
      "/goals/s1?tab=contract",
      { tabs: TABS, tab: "contract" },
      {
        default: "<p>Panel text</p>",
        aside: '<input aria-label="New goal" />',
        after: "<p>After text</p>",
      },
    )
    const input = screen.getByRole("textbox", { name: "New goal" })
    expect(input.closest('[role="tabpanel"]')).toBeNull()
    expect(screen.getByText("Panel text").closest('[role="tabpanel"]')).not.toBeNull()
    expect(screen.getByText("After text").closest('[role="tabpanel"]')).toBeNull()
    await user.type(input, "draft text")
    await user.click(screen.getByRole("tab", { name: "Times" }))
    await flushPromises()
    expect((screen.getByRole("textbox", { name: "New goal" }) as HTMLInputElement).value).toBe(
      "draft text",
    )
  })

  it("draws the default slot with no tab list when tabs is empty", async () => {
    await mountLayout("/goals/s1", { tabs: [] }, { default: "<p>Messages</p>" })
    expect(screen.queryByRole("tablist")).toBeNull()
    expect(screen.getByText("Messages")).toBeTruthy()
  })

  it("draws the action slot and emits the act of a menu item", async () => {
    const user = setup()
    const { emitted } = await mountLayout(
      "/goals/s1",
      {
        menu: [
          { label: "Draft again", act: "draft" },
          { label: "Clear", act: "clear", danger: true },
        ],
      },
      { action: '<button type="button">Pause</button>' },
    )
    expect(screen.getByRole("button", { name: "Pause" })).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "More actions" }))
    await user.click(await screen.findByRole("menuitem", { name: "Clear" }))
    expect(emitted().menu).toEqual([["clear"]])
  })

  it("shows no menu when the page gives no menu items", async () => {
    await mountLayout("/goals/s1", {})
    expect(screen.queryByRole("button", { name: "More actions" })).toBeNull()
  })

  it("shows Updated and Refresh only when updatedAt is given", async () => {
    const user = setup()
    const a = await mountLayout("/goals/s1", {
      updatedAt: new Date(2026, 10, 23, 9, 5),
    })
    expect(screen.getByText(/Updated 09:05/).className).toContain("font-mono")
    await user.click(screen.getByRole("button", { name: "Refresh" }))
    expect(a.emitted().refresh).toHaveLength(1)
    a.unmount()
    await mountLayout("/goals/s1", {})
    expect(screen.queryByRole("button", { name: "Refresh" })).toBeNull()
    expect(
      screen.getByRole("link", {
        name: "Help for the pages: docs/wiki/Dashboard.md#pages",
      }),
    ).toBeTruthy()
  })
})
