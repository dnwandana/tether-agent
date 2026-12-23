import { render, screen, within } from "@testing-library/vue"
import userEvent from "@testing-library/user-event"
import { afterEach, describe, expect, it, vi } from "vitest"
import DataTable from "./DataTable.vue"
import { flushPromises } from "@vue/test-utils"
import { toRaw } from "vue"

const h = vi.hoisted(() => ({ width: 0 }))
vi.mock("@vueuse/core", async (importOriginal) => {
  const { ref } = await import("vue")
  const mod = await importOriginal<typeof import("@vueuse/core")>()
  return {
    ...mod,
    useElementSize: () => ({ width: ref(h.width), height: ref(0), stop: () => {} }),
  }
})

const columns = [
  { key: "name", label: "Job" },
  { key: "next", label: "Next run" },
  { key: "cost", label: "Cost", align: "right" as const },
  { key: "actions", label: "" },
]
const rows = [
  { id: "j1", name: "nightly-backup", next: "02:00", cost: "$0.0120" },
  { id: "j2", name: "gh-digest", next: "07:00", cost: "$0.0031" },
]
// The body rows, without the header row.
const bodyRows = () => within(screen.getAllByRole("rowgroup")[1]).getAllByRole("row")
const cellsOf = (row: HTMLElement) => within(row).getAllByRole("cell")
const text = (el: HTMLElement) => el.textContent?.trim() ?? ""

afterEach(() => {
  vi.unstubAllGlobals()
  h.width = 0
})

describe("DataTable", () => {
  it("renders the headers, the cells, and the card labels", () => {
    render(DataTable, { props: { columns, rows, rowKey: "id", pageKey: "t", pageLabel: "Rows" } })
    expect(screen.getAllByRole("columnheader").map(text)).toEqual(["Job", "Next run", "Cost", ""])
    const cells = cellsOf(bodyRows()[0])
    expect(cells.map(text)).toEqual(["nightly-backup", "02:00", "$0.0120", ""])
    expect(cells[0].hasAttribute("data-first")).toBe(true)
    expect(cells[0].getAttribute("data-l")).toBe("")
    expect(cells[1].getAttribute("data-l")).toBe("Next run")
    expect(cells[2].className).toContain("text-right")
    expect(screen.getAllByRole("columnheader")[2].className).toContain("text-right")
    expect(cells[3].hasAttribute("data-act-col")).toBe(true)
    expect(cells[3].getAttribute("data-l")).toBe("")
    expect(screen.getByRole("table").closest("[data-layout]")?.getAttribute("data-layout")).toBe(
      "table",
    )
  })

  it("uses the cell slot", () => {
    render(DataTable, {
      props: { columns, rows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
      slots: {
        "cell-name":
          '<template #cell-name="{ row, value }"><b>{{ value }} ({{ row.id }})</b></template>',
      },
    })
    expect(screen.getByText("nightly-backup (j1)").tagName).toBe("B")
  })

  it("prints nothing when a cell slot renders only comments", () => {
    render(DataTable, {
      props: {
        columns: [
          { key: "name", label: "Skill" },
          { key: "tags", label: "Tags" },
          { key: "n", label: "Uses", align: "right" as const },
        ],
        rows: [{ id: "k1", name: "deploy", tags: [], n: 7 }],
        rowKey: "id",
      },
      slots: {
        "cell-tags": '<template #cell-tags><button v-if="false">Add</button></template>',
        "cell-n": '<template #cell-n><button v-if="false">Reset</button></template>',
      },
    })
    expect(cellsOf(bodyRows()[0]).map(text)).toEqual(["deploy", "", ""])
  })

  it("prints only a string or a number when the column has no slot", () => {
    render(DataTable, {
      props: {
        columns: [
          { key: "s", label: "S" },
          { key: "zero", label: "Zero" },
          { key: "list", label: "List" },
          { key: "obj", label: "Obj" },
          { key: "none", label: "None" },
          { key: "missing", label: "Missing" },
        ],
        rows: [{ id: "r1", s: "text", zero: 0, list: ["a", "b"], obj: { a: 1 }, none: null }],
        rowKey: "id",
      },
    })
    expect(cellsOf(bodyRows()[0]).map(text)).toEqual(["text", "0", "", "", "", ""])
  })

  it("emits row-click with the row", async () => {
    const user = userEvent.setup()
    const { emitted } = render(DataTable, {
      props: { columns, rows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    await user.click(screen.getByText("gh-digest"))
    expect(emitted()["row-click"]).toEqual([[rows[1]]])
  })

  it("shows No rows to show. in a StateBlock with no rows", () => {
    render(DataTable, {
      props: { columns, rows: [], rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    const empty = screen.getByText("No rows to show.")
    expect(empty.closest('[data-slot="empty"]')).not.toBeNull()
    expect(screen.queryByRole("table")).toBeNull()
    expect(screen.queryByText("Nothing to show.")).toBeNull()
  })

  it("shows the emptyText of the page", () => {
    render(DataTable, {
      props: {
        columns,
        rows: [],
        rowKey: "id",
        pageKey: "t",
        pageLabel: "Rows",
        emptyText: "No jobs match the filter.",
      },
    })
    expect(
      screen.getByText("No jobs match the filter.").closest('[data-slot="empty"]'),
    ).not.toBeNull()
    expect(screen.queryByText("No rows to show.")).toBeNull()
  })

  it("shows the StateBlock in place of the list below cardsBelow", () => {
    stubCards()
    render(DataTable, {
      props: { columns, rows: [], rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(screen.getByText("No rows to show.").closest('[data-slot="empty"]')).not.toBeNull()
    expect(screen.queryByRole("list", { name: "Rows" })).toBeNull()
  })

  it("draws no footer with no rows", () => {
    render(DataTable, {
      props: { columns, rows: [], rowKey: "id", pageKey: "t", pageLabel: "Rows" },
      slots: { footer: '<tr><td colspan="4">Total · 0 jobs</td></tr>' },
    })
    expect(screen.queryByText("Total · 0 jobs")).toBeNull()
  })
})

// Gives n rows with the names "Row 1" to "Row n".
const many = (n: number) =>
  Array.from({ length: n }, (_, i) => ({
    id: "r" + (i + 1),
    name: "Row " + (i + 1),
    next: "",
    cost: "",
  }))
const firstName = () => text(cellsOf(bodyRows()[0])[0])
const sizeSelect = () => screen.getByLabelText("Rows per page") as HTMLSelectElement

describe("DataTable paging", () => {
  it("shows no pager with 10 rows or fewer", () => {
    render(DataTable, {
      props: { columns, rows: many(10), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(bodyRows()).toHaveLength(10)
    expect(screen.queryByRole("navigation")).toBeNull()
  })

  it("slices the rows in the browser", async () => {
    const user = userEvent.setup()
    const { emitted } = render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(bodyRows()).toHaveLength(20)
    expect(screen.getByText("1–20 of 25")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    expect(bodyRows()).toHaveLength(5)
    expect(firstName()).toBe("Row 21")
    expect(screen.getByText("21–25 of 25")).toBeTruthy()
    expect(emitted()["update:page"]).toEqual([[2]])
  })

  it("names the nav from pageLabel", () => {
    render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Jobs" },
    })
    expect(screen.getByRole("navigation", { name: "Jobs pages" })).toBeTruthy()
    expect(screen.queryByRole("navigation", { name: "Rows pages" })).toBeNull()
  })

  it("gives the cell slot the row object of rows", () => {
    const seen: unknown[] = []
    render(DataTable, {
      props: { columns, rows, rowKey: "id", pageKey: "t", pageLabel: "Jobs" },
      slots: { "cell-name": (p: { row: unknown }) => (seen.push(p.row), "x") },
    })
    // The test renderer passes the props through reactive(), so the slot gets a proxy of the row.
    expect(toRaw(seen[0])).toBe(rows[0])
    expect(toRaw(seen[1])).toBe(rows[1])
  })

  it("reads and writes the stored size of its pageKey", async () => {
    const user = userEvent.setup()
    localStorage.setItem("tether.rows.t", "10")
    const { emitted } = render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(bodyRows()).toHaveLength(10)
    expect(screen.getByText("1–10 of 25")).toBeTruthy()
    await user.selectOptions(sizeSelect(), "50")
    expect(localStorage.getItem("tether.rows.t")).toBe("50")
    expect(emitted()["update:size"]).toEqual([[50]])
    expect(bodyRows()).toHaveLength(25)
  })

  it("does not read the size of another pageKey", () => {
    localStorage.setItem("tether.rows.t", "10")
    render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "u", pageLabel: "Rows" },
    })
    expect(bodyRows()).toHaveLength(20)
  })

  it("goes to page 1 on a size change", async () => {
    const user = userEvent.setup()
    const { emitted } = render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    await user.selectOptions(sizeSelect(), "10")
    expect(screen.getByText("1–10 of 25")).toBeTruthy()
    expect(firstName()).toBe("Row 1")
    expect(emitted()["update:page"]).toEqual([[2], [1]])
  })

  it("follows v-model:page in browser mode", async () => {
    const user = userEvent.setup()
    const { emitted, rerender } = render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", page: 2, pageLabel: "Rows" },
    })
    expect(firstName()).toBe("Row 21")
    await user.click(screen.getByRole("button", { name: "Page 1" }))
    expect(emitted()["update:page"]).toEqual([[1]])
    expect(firstName()).toBe("Row 21")
    await rerender({ page: 1 })
    expect(firstName()).toBe("Row 1")
  })

  it("shows the server rows as they are, with the total of the parent", async () => {
    const user = userEvent.setup()
    const { emitted } = render(DataTable, {
      props: {
        columns,
        rows: many(20),
        rowKey: "id",
        pageKey: "s",
        total: 412,
        page: 2,
        size: 20,
        pageLabel: "Rows",
      },
    })
    expect(bodyRows()).toHaveLength(20)
    expect(firstName()).toBe("Row 1")
    expect(screen.getByText("21–40 of 412")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    expect(emitted()["update:page"]).toEqual([[3]])
    await user.selectOptions(sizeSelect(), "50")
    expect(emitted()["update:size"]).toEqual([[50]])
    expect(emitted()["update:page"]).toEqual([[3], [1]])
    expect(localStorage.getItem("tether.rows.s")).toBeNull()
  })

  it("disables the pager while a server page loads", () => {
    render(DataTable, {
      props: {
        columns,
        rows: many(20),
        rowKey: "id",
        pageKey: "s",
        total: 412,
        page: 2,
        size: 20,
        loading: true,
        pageLabel: "Rows",
      },
    })
    expect(screen.getByRole("button", { name: "Next Page" }).hasAttribute("disabled")).toBe(true)
    expect(sizeSelect().disabled).toBe(true)
  })

  it("moves to the last page when the browser rows shrink", async () => {
    const user = userEvent.setup()
    const { emitted, rerender } = render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    await rerender({ rows: many(22) })
    expect(screen.getByText("21–22 of 22")).toBeTruthy()
    await rerender({ rows: many(15) })
    expect(screen.getByText("1–15 of 15")).toBeTruthy()
    expect(bodyRows()).toHaveLength(15)
    expect(emitted()["update:page"]).toEqual([[2], [1]])
  })

  it("moves a page beyond the end to the last page at mount", async () => {
    const { emitted } = render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", page: 99, pageLabel: "Rows" },
    })
    await flushPromises()
    expect(emitted()["update:page"]).toEqual([[2]])
  })

  it("keeps the page at mount while the rows are not loaded", async () => {
    const { emitted } = render(DataTable, {
      props: { columns, rows: [], rowKey: "id", pageKey: "t", page: 3, pageLabel: "Rows" },
    })
    await flushPromises()
    expect(emitted()["update:page"]).toBeUndefined()
  })

  it("renders the footer slot on each page and does not count it", async () => {
    const user = userEvent.setup()
    render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
      slots: { footer: '<tr><td colspan="4">Total · 3 jobs</td></tr>' },
    })
    expect(screen.getByText("Total · 3 jobs").closest("tfoot")).not.toBeNull()
    expect(screen.getByText("1–20 of 25")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    expect(screen.getByText("Total · 3 jobs").closest("tfoot")).not.toBeNull()
    expect(screen.getByText("21–25 of 25")).toBeTruthy()
  })

  it("scrolls the table top into view when it is above the view", async () => {
    const user = userEvent.setup()
    render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    const wrap = screen.getByRole("table").closest<HTMLElement>('[data-slot="data-table"]')!
    wrap.scrollIntoView = vi.fn()
    wrap.getBoundingClientRect = () => ({ top: -200 }) as DOMRect
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    expect(wrap.scrollIntoView).toHaveBeenCalledWith({ block: "start" })
  })

  it("does not scroll when the table top is in view", async () => {
    const user = userEvent.setup()
    render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    const wrap = screen.getByRole("table").closest<HTMLElement>('[data-slot="data-table"]')!
    wrap.scrollIntoView = vi.fn()
    wrap.getBoundingClientRect = () => ({ top: 40 }) as DOMRect
    await user.click(screen.getByRole("button", { name: "Next Page" }))
    expect(wrap.scrollIntoView).not.toHaveBeenCalled()
  })
})

const typed = [
  { key: "name", label: "Name" },
  { key: "when", label: "When", type: "date" as const },
  { key: "state", label: "State", type: "badge" as const },
  { key: "n", label: "Uses", align: "right" as const },
  { key: "note", label: "Note", type: "wrap" as const },
  { key: "tags", label: "Tags", type: "block" as const },
  { key: "actions", label: "", align: "right" as const, width: "11rem" },
]
const typedRows = [
  { id: "a", name: "nightly-backup", when: "", state: "", n: 3, note: "", tags: "" },
]
const optCols = [
  { key: "name", label: "Name" },
  { key: "started", label: "Started", type: "date" as const, optional: true },
  { key: "msgs", label: "Messages", align: "right" as const, optional: true },
  { key: "actions", label: "", width: "6rem" },
]
const optRows = [{ id: "a", name: "s1", started: "", msgs: 4 }]
const colWidths = () =>
  Array.from(screen.getByRole("table").querySelectorAll("col")).map((c) => c.style.width)
const minWidth = () =>
  screen.getByRole("table").parentElement!.style.getPropertyValue("--table-min")
const headers = () => screen.getAllByRole("columnheader").map(text)
// Gives a matchMedia that matches each query, so DataTable shows cards.
function stubCards() {
  vi.stubGlobal("matchMedia", (q: string) => ({
    matches: true,
    media: q,
    addEventListener: () => {},
    removeEventListener: () => {},
  }))
}

describe("DataTable columns", () => {
  it("writes a col width for each type and the act width", () => {
    render(DataTable, {
      props: { columns: typed, rows: typedRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(colWidths()).toEqual(["", "9rem", "8rem", "6rem", "", "", "11rem"])
    expect(screen.getByRole("table").className).toContain("table-fixed")
  })

  it("sets the minimum width of the table", () => {
    render(DataTable, {
      props: { columns: typed, rows: typedRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(minWidth()).toBe("64rem")
    expect(screen.getByRole("table").className).toContain("min-w-(--table-min)")
  })

  it("gives each cell the classes of its type", () => {
    render(DataTable, {
      props: { columns: typed, rows: typedRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    const [name, , , n, note, tags, act] = cellsOf(bodyRows()[0])
    expect(name.className).toContain("overflow-hidden")
    expect(name.className).toContain("text-ellipsis")
    expect(name.getAttribute("title")).toBe("nightly-backup")
    expect(n.className).toContain("tabular-nums")
    expect(note.className).toContain("whitespace-normal")
    expect(note.className).toContain("overflow-hidden")
    expect(tags.className).toContain("whitespace-normal")
    expect(tags.className).not.toContain("overflow-hidden")
    expect(act.className).toContain("text-right")
    expect(act.className).not.toContain("tabular-nums")
    expect(act.className).not.toContain("overflow-hidden")
  })

  it("puts the act cell content in an inline-flex box", () => {
    render(DataTable, {
      props: { columns: typed, rows: typedRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
      slots: { "cell-actions": "<template #cell-actions><button>Run</button></template>" },
    })
    const box = screen.getByRole("button", { name: "Run" }).parentElement!
    expect(box.className).toContain("inline-flex")
    expect(box.className).toContain("justify-end")
  })

  it("has no table and no colgroup in the phone layout", () => {
    stubCards()
    render(DataTable, {
      props: {
        columns: typed,
        rows: typedRows,
        rowKey: "id",
        pageKey: "t",
        cardsBelow: 1024,
        pageLabel: "Rows",
      },
    })
    expect(document.querySelector("colgroup")).toBeNull()
    expect(screen.queryByRole("table")).toBeNull()
  })

  it("is a container and shows the optional columns when the table fits", () => {
    h.width = 500
    render(DataTable, {
      props: { columns: optCols, rows: optRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    const wrap = screen.getByRole("table").closest('[data-slot="data-table"]')!
    expect(wrap.className).toContain("@container")
    expect(headers()).toEqual(["Name", "Started", "Messages", ""])
    expect(minWidth()).toBe("31rem")
  })

  it("hides the optional columns while the wrapper is narrower than the full table", () => {
    h.width = 400
    render(DataTable, {
      props: { columns: optCols, rows: optRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(headers()).toEqual(["Name", ""])
    expect(colWidths()).toEqual(["", "6rem"])
    expect(cellsOf(bodyRows()[0])).toHaveLength(2)
    expect(minWidth()).toBe("16rem")
  })

  it("shows the optional columns before the first measure", () => {
    h.width = 0
    render(DataTable, {
      props: { columns: optCols, rows: optRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(headers()).toEqual(["Name", "Started", "Messages", ""])
  })

  it("shows the optional columns in the phone layout", () => {
    stubCards()
    h.width = 400
    render(DataTable, {
      props: { columns: optCols, rows: optRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    expect(place(items()[0], "meta")[0].textContent).toContain("4")
    expect(within(place(items()[0], "meta")[0]).getByText("Messages:")).toBeTruthy()
  })
})

// The list items of the phone layout. The list has the name of pageLabel.
const items = (label = "Rows") =>
  within(screen.getByRole("list", { name: label })).getAllByRole("listitem")
// The elements of one place in a list item.
const place = (item: HTMLElement, p: string) =>
  Array.from(item.querySelectorAll<HTMLElement>(`[data-place="${p}"]`))

const phoneCols = [
  { key: "name", label: "Name" },
  { key: "when", label: "When", type: "date" as const },
  { key: "state", label: "State", type: "badge" as const },
  { key: "n", label: "Uses", align: "right" as const },
  { key: "note", label: "Note", type: "wrap" as const },
  { key: "tags", label: "Tags", type: "block" as const },
  { key: "kind", label: "Kind", type: "badge" as const },
  { key: "actions", label: "" },
]
const phoneRows = [
  {
    id: "a",
    name: "nightly-backup",
    when: "02:00",
    state: "ok",
    n: 3,
    note: "Keeps 7 days.",
    tags: "backup",
    kind: "cron",
  },
]

describe("DataTable phone rows", () => {
  it("draws a list below cardsBelow", () => {
    const asked: string[] = []
    vi.stubGlobal("matchMedia", (q: string) => {
      asked.push(q)
      return { matches: true, media: q, addEventListener: () => {}, removeEventListener: () => {} }
    })
    render(DataTable, {
      props: { columns, rows, rowKey: "id", pageKey: "t", cardsBelow: 1024, pageLabel: "Rows" },
    })
    expect(asked).toContain("(max-width: 1023px)")
    expect(screen.queryByRole("table")).toBeNull()
    expect(document.querySelector('[data-layout="rows"]')).not.toBeNull()
    expect(items()).toHaveLength(2)
    expect(items()[0].className).toContain("min-h-11")
  })

  it("puts each column in the place of its type", () => {
    stubCards()
    render(DataTable, {
      props: { columns: phoneCols, rows: phoneRows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
      slots: {
        "cell-actions": "<template #cell-actions><button>Run</button></template>",
      },
    })
    const [item] = items()
    expect(place(item, "title").map(text)).toEqual(["nightly-backup"])
    expect(place(item, "chip").map(text)).toEqual(["ok"])
    const [meta] = place(item, "meta")
    expect(meta.className).toContain("font-mono")
    expect(meta.className).toContain("truncate")
    expect(meta.textContent).toContain("02:00")
    expect(meta.textContent).toContain("3")
    expect(meta.textContent).toContain("cron")
    expect(within(meta).getByText("When:").className).toContain("sr-only")
    expect(place(item, "line").map(text)).toEqual(["Keeps 7 days.", "backup"])
    expect(within(place(item, "end")[0]).getByRole("button", { name: "Run" })).toBeTruthy()
  })

  it("leaves out an empty slot cell and keeps a space between meta items", () => {
    stubCards()
    render(DataTable, {
      props: {
        columns: [
          { key: "name", label: "Name" },
          { key: "when", label: "When", phone: "meta" as const },
          { key: "err", label: "Error", phone: "meta" as const },
          { key: "where", label: "Where", phone: "meta" as const },
        ],
        rows: [{ id: "a", name: "nightly-backup", when: "02:00", err: "", where: "cron" }],
        rowKey: "id",
        pageKey: "t",
        pageLabel: "Rows",
      },
      slots: {
        "cell-err": '<template #cell-err="{ row }"><b v-if="row.err">{{ row.err }}</b></template>',
      },
    })
    const [meta] = place(items()[0], "meta")
    expect(meta.textContent).not.toContain("Error:")
    expect(meta.textContent?.replace(/\s+/g, " ")).toBe("When: 02:00 · Where: cron")
  })

  it("draws the parts in place order, so a screen reader reads them in screen order", () => {
    stubCards()
    render(DataTable, {
      props: {
        columns: [
          { key: "name", label: "Name" },
          { key: "code", label: "Code", phone: "under" as const },
          { key: "note", label: "Note", type: "wrap" as const },
          { key: "when", label: "When", phone: "meta" as const },
          { key: "state", label: "State", type: "badge" as const },
        ],
        rows: [{ id: "a", name: "n", code: "c", note: "x", when: "02:00", state: "ok" }],
        rowKey: "id",
        pageKey: "t",
        pageLabel: "Rows",
      },
    })
    const order = [...items()[0]!.querySelectorAll("[data-place]")].map((e) =>
      e.getAttribute("data-place"),
    )
    expect(order).toEqual(["title", "chip", "line", "meta", "under"])
  })

  it("follows the phone field of a column", () => {
    stubCards()
    render(DataTable, {
      props: {
        columns: [
          { key: "name", label: "Name" },
          { key: "note", label: "Note", type: "wrap" as const, phone: "meta" as const },
          { key: "when", label: "When", type: "date" as const, phone: "hide" as const },
        ],
        rows: [{ id: "a", name: "nightly-backup", note: "Keeps 7 days.", when: "02:00" }],
        rowKey: "id",
        pageKey: "t",
        pageLabel: "Rows",
      },
    })
    const [item] = items()
    expect(place(item, "meta")[0].textContent).toContain("Keeps 7 days.")
    expect(place(item, "line")).toHaveLength(0)
    expect(item.textContent).not.toContain("02:00")
  })

  it("draws a cell with a form control or 2 buttons whole under the row", () => {
    stubCards()
    render(DataTable, {
      props: {
        columns: [
          { key: "name", label: "Name" },
          { key: "code", label: "Code", type: "block" as const },
          { key: "actions", label: "" },
        ],
        rows: [{ id: "p1", name: "Mira K.", code: "" }],
        rowKey: "id",
        pageKey: "t",
        pageLabel: "Rows",
      },
      slots: {
        "cell-code":
          '<template #cell-code><input aria-label="Code of Mira K." /><button>Approve</button><button>Deny</button></template>',
        "cell-actions": "<template #cell-actions><button>Remove</button></template>",
      },
    })
    const code = screen
      .getByRole("textbox", { name: "Code of Mira K." })
      .closest<HTMLElement>("[data-place]")!
    expect(code.contains(screen.getByRole("button", { name: "Approve" }))).toBe(true)
    expect(code.contains(screen.getByRole("button", { name: "Deny" }))).toBe(true)
    expect(code.className).toMatch(/has-\[[^\s]*input[^\s]*\]:order-last/)
    expect(code.className).toMatch(/has-\[[^\s]*button~button[^\s]*\]:basis-full/)
    const end = screen.getByRole("button", { name: "Remove" }).closest<HTMLElement>("[data-place]")!
    expect(end.getAttribute("data-place")).toBe("end")
  })

  it("emits row-click from a list item", async () => {
    stubCards()
    const user = userEvent.setup()
    const { emitted } = render(DataTable, {
      props: { columns, rows, rowKey: "id", pageKey: "t", pageLabel: "Rows" },
    })
    await user.click(screen.getByText("gh-digest"))
    expect(emitted()["row-click"]).toEqual([[rows[1]]])
  })

  it("keeps the pager and the footer below the list", () => {
    stubCards()
    render(DataTable, {
      props: { columns, rows: many(25), rowKey: "id", pageKey: "t", pageLabel: "Rows" },
      slots: { footer: '<tr><td colspan="4">Total · 3 jobs</td></tr>' },
    })
    expect(items()).toHaveLength(20)
    expect(screen.getByText("1–20 of 25")).toBeTruthy()
    expect(screen.getByText("Total · 3 jobs").closest("tfoot")).not.toBeNull()
  })
})
