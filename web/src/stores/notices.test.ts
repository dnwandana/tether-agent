import { describe, expect, it } from "vitest"
import { applyNoticeEvents, notices } from "./notices"

const texts = () => notices.list.map((n) => n.text)

describe("notices store", () => {
  it("takes the buffer from hello and adds each notice event", () => {
    applyNoticeEvents([
      { name: "hello", data: { notices: [{ text: "🔄 Back.", at: "2026-11-20T10:00:00Z" }] } },
    ])
    expect(notices.list.map((n) => n.text)).toEqual(["🔄 Back."])
    applyNoticeEvents([
      { name: "notice", data: { text: "⏰ Job done.", at: "2026-11-20T10:01:00Z" } },
    ])
    expect(notices.list.map((n) => n.text)).toEqual(["🔄 Back.", "⏰ Job done."])
  })

  it("keeps the last 20 notices", () => {
    applyNoticeEvents([{ name: "hello", data: { notices: [] } }])
    for (let i = 0; i < 25; i++)
      applyNoticeEvents([{ name: "notice", data: { text: "n" + i, at: "" } }])
    expect(notices.list).toHaveLength(20)
    expect(notices.list[0].text).toBe("n5")
  })

  const RUN3 = "⏳ Background delegation still runs · 3 min · 1 of 4 tasks done"
  const RUN4 = "⏳ Background delegation still runs · 4 min · 2 of 4 tasks done"
  const DONE = "✅ Background delegation done · 10 min · 4 of 4 tasks"

  it("replaces the notice with the same id on notice.update", () => {
    applyNoticeEvents([
      { name: "hello", data: { notices: [{ text: "🔄 Back.", at: "2026-12-15T10:00:00Z" }] } },
    ])
    applyNoticeEvents([
      { name: "notice.update", data: { id: "b1", text: RUN3, at: "2026-12-15T10:03:00Z" } },
    ])
    applyNoticeEvents([
      { name: "notice", data: { text: "⏰ Job done.", at: "2026-12-15T10:03:30Z" } },
    ])
    applyNoticeEvents([
      { name: "notice.update", data: { id: "b1", text: RUN4, at: "2026-12-15T10:04:00Z" } },
    ])
    expect(texts()).toEqual(["🔄 Back.", RUN4, "⏰ Job done."])
    applyNoticeEvents([
      { name: "notice.update", data: { id: "b1", text: DONE, at: "2026-12-15T10:10:00Z" } },
    ])
    expect(texts()).toEqual(["🔄 Back.", DONE, "⏰ Job done."])
  })

  it("gives each id its own entry, and a notice event with an id also replaces", () => {
    applyNoticeEvents([{ name: "hello", data: { notices: [] } }])
    applyNoticeEvents([{ name: "notice", data: { id: "b1", text: RUN3, at: "" } }])
    applyNoticeEvents([{ name: "notice.update", data: { id: "b2", text: RUN3, at: "" } }])
    applyNoticeEvents([{ name: "notice", data: { id: "b1", text: RUN4, at: "" } }])
    expect(notices.list.map((n) => [n.id, n.text])).toEqual([
      ["b1", RUN4],
      ["b2", RUN3],
    ])
  })

  it("appends each notice with no id, also with the same text", () => {
    applyNoticeEvents([{ name: "hello", data: { notices: [] } }])
    applyNoticeEvents([{ name: "notice", data: { text: "⏰ Job done.", at: "" } }])
    applyNoticeEvents([{ name: "notice", data: { id: "", text: "⏰ Job done.", at: "" } }])
    expect(texts()).toEqual(["⏰ Job done.", "⏰ Job done."])
  })

  it("keeps one entry for each id in the hello snapshot", () => {
    applyNoticeEvents([
      {
        name: "hello",
        data: {
          notices: [
            { id: "b1", text: RUN3, at: "" },
            { text: "🔄 Back.", at: "" },
            { id: "b1", text: RUN4, at: "" },
          ],
        },
      },
    ])
    expect(texts()).toEqual([RUN4, "🔄 Back."])
  })

  it("appends an id again after the buffer dropped it", () => {
    applyNoticeEvents([{ name: "hello", data: { notices: [] } }])
    applyNoticeEvents([{ name: "notice.update", data: { id: "b1", text: RUN3, at: "" } }])
    for (let i = 0; i < 25; i++)
      applyNoticeEvents([{ name: "notice", data: { text: "n" + i, at: "" } }])
    applyNoticeEvents([{ name: "notice.update", data: { id: "b1", text: RUN4, at: "" } }])
    expect(notices.list).toHaveLength(20)
    expect(notices.list[19].text).toBe(RUN4)
    expect(texts()).not.toContain(RUN3)
  })
})
