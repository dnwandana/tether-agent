// The width rule of a column. DataTable gives each type a width in the fixed table layout.
export type ColumnType = "text" | "wrap" | "block" | "num" | "date" | "badge" | "act"

// The place of a column in a phone list row.
// title: the row title. chip: the status chip at the right. meta: one mono meta line, cut with an
// ellipsis. line: a second line under the title, wrapped. under: the cell draws whole under the
// row. end: the act cell at the end of the row. hide: not in the phone row.
export type PhonePlace = "title" | "chip" | "meta" | "line" | "under" | "end" | "hide"

// One column of a DataTable. width is a CSS length in rem, for example "11rem".
export interface Column {
  key: string
  label: string
  width?: string
  align?: "left" | "right"
  type?: ColumnType
  optional?: boolean
  phone?: PhonePlace
}

// Returns the width rule of a column. The actions key is always act.
export function columnType(c: Column): ColumnType {
  if (c.key === "actions") return "act"
  if (c.type) return c.type
  return c.align === "right" ? "num" : "text"
}

// Returns the place of the column c in a phone list row. The phone field of the column wins.
// i is the index of c in cols.
export function phonePlace(c: Column, i: number, cols: Column[]): PhonePlace {
  if (c.phone) return c.phone
  if (i === 0) return "title"
  const type = columnType(c)
  if (type === "act") return "end"
  if (type === "badge" && i === cols.findIndex((x, j) => j > 0 && columnType(x) === "badge")) {
    return "chip"
  }
  if (type === "block" || type === "wrap") return "line"
  return "meta"
}

const TYPE_REM: Record<ColumnType, number> = {
  text: 10,
  wrap: 10,
  block: 10,
  num: 6,
  date: 9,
  badge: 8,
  act: 0,
}

// Returns the minimum width of a table in rem: the fixed widths plus 10 rem for each text, wrap,
// and block column. withOptional false leaves out the optional columns.
export function tableMinRem(cols: Column[], withOptional: boolean): number {
  let sum = 0
  for (const c of cols) {
    if (c.optional && !withOptional) continue
    const w = c.width ? parseFloat(c.width) : NaN
    sum += Number.isNaN(w) ? TYPE_REM[columnType(c)] : w
  }
  return sum
}

// Returns the slot name of the cells of the column key.
export function cellSlot(key: string): `cell-${string}` {
  return `cell-${key}`
}
