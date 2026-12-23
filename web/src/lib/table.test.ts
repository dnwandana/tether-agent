import { describe, expect, it } from "vitest"
import { cellSlot, columnType, phonePlace, tableMinRem, type Column } from "./table"

const wide: Column[] = [
  { key: "name", label: "Name" },
  { key: "when", label: "When", type: "date" },
  { key: "state", label: "State", type: "badge" },
  { key: "n", label: "Uses", align: "right" },
  { key: "note", label: "Note", type: "wrap" },
  { key: "actions", label: "", width: "11rem" },
]
const withOpt: Column[] = [
  { key: "name", label: "Name" },
  { key: "started", label: "Started", type: "date", optional: true },
  { key: "n", label: "Messages", align: "right", optional: true },
  { key: "actions", label: "", width: "6rem" },
]

describe("columnType", () => {
  it("gives act to the actions key, also with align or type", () => {
    expect(columnType({ key: "actions", label: "", align: "right" })).toBe("act")
    expect(columnType({ key: "actions", label: "", type: "text" })).toBe("act")
  })

  it("gives num to align right with no type", () => {
    expect(columnType({ key: "n", label: "N", align: "right" })).toBe("num")
  })

  it("keeps the type when the column sets one", () => {
    expect(columnType({ key: "n", label: "N", align: "right", type: "date" })).toBe("date")
    expect(columnType({ key: "x", label: "X", type: "block" })).toBe("block")
  })

  it("gives text by default", () => {
    expect(columnType({ key: "x", label: "X" })).toBe("text")
  })
})

describe("tableMinRem", () => {
  it("adds the type widths, 10 rem for each free column, and the act width", () => {
    expect(tableMinRem(wide, true)).toBe(54)
  })

  it("leaves out the optional columns on request", () => {
    expect(tableMinRem(withOpt, true)).toBe(31)
    expect(tableMinRem(withOpt, false)).toBe(16)
  })

  it("uses the column width over the type width", () => {
    expect(tableMinRem([{ key: "n", label: "N", align: "right", width: "7.5rem" }], true)).toBe(7.5)
  })

  it("counts an act column with no width as 0", () => {
    expect(tableMinRem([{ key: "actions", label: "" }], true)).toBe(0)
  })
})

describe("cellSlot", () => {
  it("names the slot of a cell", () => {
    expect(cellSlot("name")).toBe("cell-name")
    expect(cellSlot("actions")).toBe("cell-actions")
  })
})

const places = (cols: Column[]) => cols.map((c, i) => phonePlace(c, i, cols))

describe("phonePlace", () => {
  it("gives the default places from the column types", () => {
    expect(places(wide)).toEqual(["title", "meta", "chip", "meta", "line", "end"])
  })

  it("makes only the first badge after the title the chip", () => {
    const cols: Column[] = [
      { key: "name", label: "Person", type: "wrap" },
      { key: "role", label: "Role", type: "badge" },
      { key: "state", label: "State", type: "badge" },
      { key: "since", label: "Since", type: "date" },
      { key: "actions", label: "", type: "act", width: "6.5rem" },
    ]
    expect(places(cols)).toEqual(["title", "chip", "meta", "meta", "end"])
  })

  it("makes the first column the title, also a badge or a wrap", () => {
    const cols: Column[] = [
      { key: "state", label: "State", type: "badge" },
      { key: "kind", label: "Kind", type: "badge" },
      { key: "note", label: "Note", type: "wrap" },
    ]
    expect(places(cols)).toEqual(["title", "chip", "line"])
  })

  it("gives line to a block column, as the pairing code of Access", () => {
    const cols: Column[] = [
      { key: "name", label: "Person", type: "wrap" },
      { key: "since", label: "Asked", type: "date" },
      { key: "expires", label: "Expires", type: "badge" },
      { key: "code", label: "Code", type: "block" },
    ]
    expect(places(cols)).toEqual(["title", "meta", "chip", "line"])
  })

  it("gives end to the actions key with no type", () => {
    const cols: Column[] = [
      { key: "name", label: "Name" },
      { key: "actions", label: "", width: "11rem" },
    ]
    expect(places(cols)).toEqual(["title", "end"])
  })

  it("keeps the optional columns in the row", () => {
    expect(places(withOpt)).toEqual(["title", "meta", "meta", "end"])
  })

  it("uses the phone field of a column over the default", () => {
    const cols: Column[] = [
      { key: "name", label: "Name", phone: "meta" },
      { key: "state", label: "State", type: "badge", phone: "hide" },
      { key: "kind", label: "Kind", type: "badge" },
      { key: "code", label: "Code", type: "block", phone: "under" },
      { key: "n", label: "Uses", align: "right", phone: "chip" },
    ]
    expect(places(cols)).toEqual(["meta", "hide", "meta", "under", "chip"])
  })

  it("returns no hide by default", () => {
    const types = ["text", "wrap", "block", "num", "date", "badge", "act"] as const
    const cols: Column[] = types.map((type, i) => ({ key: "k" + i, label: "K", type }))
    expect(places(cols)).not.toContain("hide")
  })
})
