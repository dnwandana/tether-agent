import { beforeEach, describe, expect, it, vi } from "vitest"
import { ref } from "vue"

const m = vi.hoisted(() => ({ api: vi.fn() }))
vi.mock("../api/client", () => ({ api: m.api }))
vi.mock("./errors", () => ({ friendlyError: (e: unknown) => String(e) }))
import { markParts, useSessionSearch } from "./sessionsearch"

const hit = (n: number) => Array.from({ length: n }, (_, i) => ({ id: "s" + i }))

function make() {
  return useSessionSearch({
    search: ref("deploy"),
    source: ref("telegram"),
    kind: ref("chat"),
    archived: ref(false),
  })
}

beforeEach(() => m.api.mockReset())

describe("useSessionSearch", () => {
  it("asks with the six keys in order", async () => {
    m.api.mockResolvedValue([])
    await make().search()
    expect(m.api).toHaveBeenCalledWith(
      "GET",
      "/api/search?q=deploy&limit=20&offset=0&source=telegram&kind=chat&archived=0",
    )
  })

  it("sets more from the page size and appends on loadMore", async () => {
    const s = make()
    m.api.mockResolvedValueOnce(hit(20))
    await s.search()
    expect(s.more.value).toBe(true)
    m.api.mockResolvedValueOnce(hit(3))
    await s.loadMore()
    expect(m.api).toHaveBeenLastCalledWith("GET", expect.stringContaining("offset=20"))
    expect(s.hits.value).toHaveLength(23)
    expect(s.more.value).toBe(false)
  })

  it("asks loadMore with the count of the hits", async () => {
    const s = make()
    m.api.mockResolvedValueOnce(hit(3))
    await s.search()
    expect(s.more.value).toBe(false)
    m.api.mockResolvedValueOnce([])
    await s.loadMore()
    expect(m.api).toHaveBeenLastCalledWith("GET", expect.stringContaining("offset=3"))
  })

  it("sets the error and keeps the hits", async () => {
    const s = make()
    m.api.mockResolvedValueOnce(hit(2))
    await s.search()
    m.api.mockRejectedValueOnce("boom")
    await s.search()
    expect(s.error.value).toBe("Search failed: boom")
    expect(s.hits.value).toHaveLength(2)
  })

  it("makes an old ticket false and drops an old reply", async () => {
    const s = make()
    const first = s.ticket()
    s.ticket()
    expect(first()).toBe(false)
    let release!: (v: unknown[]) => void
    m.api.mockReturnValueOnce(new Promise<unknown[]>((r) => (release = r)))
    const slow = s.search()
    m.api.mockResolvedValueOnce(hit(1))
    await s.search()
    release(hit(5))
    await slow
    expect(s.hits.value).toHaveLength(1)
  })

  it("clears the state", async () => {
    const s = make()
    m.api.mockResolvedValueOnce(hit(20))
    await s.search()
    m.api.mockRejectedValueOnce("boom")
    await s.search()
    s.clear()
    expect(s.hits.value).toEqual([])
    expect(s.more.value).toBe(false)
    expect(s.error.value).toBe("")
  })
})

describe("markParts", () => {
  it("splits at the brackets", () => {
    expect(markParts("a [b] c")).toEqual([
      { text: "a ", mark: false },
      { text: "b", mark: true },
      { text: " c", mark: false },
    ])
    expect(markParts("[x")).toEqual([{ text: "x", mark: true }])
  })
})
