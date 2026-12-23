import { describe, expect, it } from "vitest"
import { elapsed, millions, seconds, timeOrDash, tokens, usd } from "./format"
import { shortTime } from "./time"

describe("timeOrDash", () => {
  it.each(["", null, undefined, "0001-01-01T00:00:00Z", "not a time"])("gives a dash for %s", (t) =>
    expect(timeOrDash(t)).toBe("—"),
  )
  it("gives the short time", () => {
    const t = "2026-11-19T08:05:00Z"
    expect(timeOrDash(t)).toBe(shortTime(t))
  })
})

describe("usd", () => {
  it.each([
    [0.0291, undefined, "$0.0291"],
    [0.0291, { unpriced: true }, "$0.0291+"],
    [0, undefined, "$0.0000"],
    [1.5, { digits: 2 }, "$1.50"],
    [1.5, { digits: 2, unpriced: true }, "$1.50+"],
  ])("%s %o gives %s", (n, o, want) => expect(usd(n, o)).toBe(want))
})

describe("tokens", () => {
  it.each([
    [512, "512"],
    [2300, "2.3k"],
    [52000, "52.0k"],
    [61400, "61.4k"],
    [1_250_000, "1.3M"],
  ])("%s gives %s", (n, want) => expect(tokens(n)).toBe(want))
})

describe("millions", () => {
  it.each([
    [31_200_000, "31.2M"],
    [30_500_000, "30.5M"],
    [1_050_000, "1.05M"],
    [1_100_000, "1.10M"],
    [1_200_000, "1.20M"],
    [0, "0.00M"],
  ])("%s gives %s", (n, want) => expect(millions(n)).toBe(want))
})

describe("seconds", () => {
  it.each([
    [4200, "4.2 s"],
    [0, "0.0 s"],
    [38000, "38.0 s"],
  ])("%s gives %s", (ms, want) => expect(seconds(ms)).toBe(want))
})

describe("elapsed", () => {
  it("gives seconds, minutes, and hours like obs.FormatElapsed", () => {
    expect(elapsed(48_000)).toBe("48s")
    expect(elapsed(160_000)).toBe("2m40s")
    expect(elapsed(250_000)).toBe("4m10s")
    expect(elapsed(3_720_000)).toBe("1h02m")
  })
})
