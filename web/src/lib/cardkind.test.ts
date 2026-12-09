import { describe, expect, it } from "vitest"
import { isApprovalKind } from "./cardkind"

describe("isApprovalKind", () => {
  it("is true for a command, a pin, and the two job cards", () => {
    for (const k of ["approval", "pin", "script", "draft"]) expect(isApprovalKind(k)).toBe(true)
    for (const k of ["clarify", "secret", "signin", ""]) expect(isApprovalKind(k)).toBe(false)
  })
})
