import { render, screen } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import ListSection from "./ListSection.vue"

// Gives a matchMedia that answers the phone query with phone.
function stubWidth(phone: boolean) {
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: phone && q === "(max-width: 599px)",
    media: q,
    addEventListener: () => {},
    removeEventListener: () => {},
  }))
}
const body = () => document.querySelector<HTMLElement>('[data-slot="list-section-body"]')
const table = { default: "<p>Mira K. table</p>" }

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("ListSection", () => {
  it("shows the title, the count, and the table at 600 px and up", () => {
    stubWidth(false)
    render(ListSection, {
      props: { title: "Pending", count: 2 },
      slots: table,
    })
    expect(screen.getByRole("heading", { level: 2, name: "Pending 2" })).toBeTruthy()
    expect(screen.getByText("2").className).toContain("font-mono")
    expect(screen.getByText("Mira K. table")).toBeTruthy()
    expect(screen.queryByRole("button")).toBeNull()
  })

  it("closes and opens below 600 px", async () => {
    stubWidth(true)
    const user = userEvent.setup()
    render(ListSection, {
      props: { title: "Pending", count: 2 },
      slots: table,
    })
    const toggle = screen.getByRole("button", { name: "Pending 2" })
    expect(toggle.getAttribute("aria-expanded")).toBe("true")
    expect(toggle.getAttribute("aria-controls")).toBe(body()!.id)
    await user.click(toggle)
    expect(toggle.getAttribute("aria-expanded")).toBe("false")
    expect(body()!.style.display).toBe("none")
    await user.click(toggle)
    expect(toggle.getAttribute("aria-expanded")).toBe("true")
    expect(body()!.style.display).toBe("")
  })

  it("shows the count 0 and the empty text in one line", () => {
    stubWidth(true)
    render(ListSection, {
      props: { title: "Revoked", count: 0, emptyText: "No revoked users." },
      slots: table,
    })
    expect(screen.getByRole("heading", { level: 2, name: "Revoked 0" })).toBeTruthy()
    expect(screen.getByText("No revoked users.")).toBeTruthy()
    expect(screen.queryByText("Mira K. table")).toBeNull()
    expect(screen.queryByRole("button")).toBeNull()
  })

  it("shows No rows to show. when the page gives no empty text", () => {
    stubWidth(false)
    render(ListSection, {
      props: { title: "Approved", count: 0 },
      slots: table,
    })
    expect(screen.getByText("No rows to show.")).toBeTruthy()
  })

  it("shows the empty slot in place of the empty text", () => {
    stubWidth(false)
    render(ListSection, {
      props: { title: "Pending", count: 0, emptyText: "No requests." },
      slots: { ...table, empty: "<button>How to pair</button>" },
    })
    expect(screen.getByRole("button", { name: "How to pair" })).toBeTruthy()
    expect(screen.queryByText("No requests.")).toBeNull()
  })

  it("opens a closed section when its count goes from 0 to more", async () => {
    stubWidth(true)
    const user = userEvent.setup()
    const { rerender } = render(ListSection, {
      props: { title: "Pending", count: 1 },
      slots: table,
    })
    await user.click(screen.getByRole("button", { name: "Pending 1" }))
    expect(screen.getByRole("button", { name: "Pending 1" }).getAttribute("aria-expanded")).toBe(
      "false",
    )
    await rerender({ count: 0 })
    await rerender({ count: 1 })
    const toggle = screen.getByRole("button", { name: "Pending 1" })
    expect(toggle.getAttribute("aria-expanded")).toBe("true")
    expect(body()!.style.display).toBe("")
  })
})
