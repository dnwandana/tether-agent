import { beforeEach, describe, expect, it, vi } from "vitest"

const m = vi.hoisted(() => ({
  route: { name: "sessions", query: {} as Record<string, string> },
  replace: vi.fn(),
  remember: vi.fn(),
}))
vi.mock("vue-router", () => ({
  useRoute: () => m.route,
  useRouter: () => ({ replace: m.replace }),
}))
vi.mock("../stores/ui", () => ({ rememberListQuery: m.remember }))
import { useListRouteQuery } from "./routequery"

const build = () => ({ q: "a", page: "2" })

beforeEach(() => {
  m.route = { name: "sessions", query: {} }
  m.replace.mockReset()
  m.remember.mockReset()
})

describe("useListRouteQuery", () => {
  it("remembers and replaces a changed query", () => {
    useListRouteQuery("sessions", build).sync()
    expect(m.remember).toHaveBeenCalledWith("sessions", { q: "a", page: "2" })
    expect(m.replace).toHaveBeenCalledWith({ query: { q: "a", page: "2" } })
  })

  it("remembers but does not replace the same query", () => {
    m.route.query = { q: "a", page: "2" }
    useListRouteQuery("sessions", build).sync()
    expect(m.remember).toHaveBeenCalled()
    expect(m.replace).not.toHaveBeenCalled()
  })

  it("does nothing on another route", () => {
    m.route.name = "jobs"
    useListRouteQuery("sessions", build).sync()
    expect(m.remember).not.toHaveBeenCalled()
    expect(m.replace).not.toHaveBeenCalled()
  })
})
