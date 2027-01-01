import { describe, expect, it } from "vitest";

import {
  formatCompactCurrency,
  formatNanos,
  formatNanosCompact,
  formatShortDate,
  formatShortTime,
  isValidDateLabel,
  setLocale,
  setTimeZone,
} from "./format";

describe("isValidDateLabel", () => {
  it("accepts real calendar dates in YYYY-MM-DD", () => {
    expect(isValidDateLabel("2026-12-24")).toBe(true);
    expect(isValidDateLabel("2024-02-29")).toBe(true);
  });

  it("rejects malformed or impossible dates", () => {
    expect(isValidDateLabel("2026-2-3")).toBe(false);
    expect(isValidDateLabel("2026-02-30")).toBe(false);
    expect(isValidDateLabel("2025-02-29")).toBe(false);
    expect(isValidDateLabel("")).toBe(false);
  });
});

describe("formatShortDate / formatShortTime", () => {
  it("splits timestamps into compact date and time parts and restores defaults", () => {
    setLocale("zh-CN");
    setTimeZone("UTC");
    try {
      expect(formatShortDate("2026-12-22T10:00:00Z")).toBe("2026/12/22");
      expect(formatShortTime("2026-12-22T10:00:00Z")).toBe("10:00:00");
      expect(formatShortDate("")).toBe("—");
      expect(formatShortTime(null)).toBe("—");
      expect(formatShortDate("not-a-date")).toBe("—");
    } finally {
      setLocale("en");
      setTimeZone(undefined);
    }
  });
});

describe("formatCompactCurrency", () => {
  it("abbreviates currency amounts with known symbols", () => {
    expect(formatCompactCurrency(0, "CNY")).toBe("¥0");
    expect(formatCompactCurrency(2.5, "USD")).toBe("$2.5");
    expect(formatCompactCurrency(1234, "USD")).toBe("$1.2K");
    expect(formatCompactCurrency(-1234, "USD")).toBe("-$1.2K");
  });

  it("falls back to the ISO code for unknown currencies", () => {
    expect(formatCompactCurrency(1234, "XYZ")).toBe("1.2K XYZ");
    expect(formatCompactCurrency(1234, "")).toBe("1.2K");
  });
});

describe("formatNanos", () => {
  it("renders nanos strings with at most nine decimals and at least two", () => {
    expect(formatNanos("0", "USD")).toBe("$0.00");
    expect(formatNanos("2000", "CNY")).toBe("¥0.000002");
    expect(formatNanos("1000000000", "USD")).toBe("$1.00");
    expect(formatNanos("1500000000", "USD")).toBe("$1.50");
    expect(formatNanos("123456789", "USD")).toBe("$0.123456789");
  });

  it("prefixes known currencies and keeps the sign", () => {
    expect(formatNanos("7100000000", "CNY")).toBe("¥7.10");
    expect(formatNanos("1000000000", "cad")).toBe("C$1.00");
    expect(formatNanos("-20000000", "USD")).toBe("-$0.02");
  });

  it("falls back to the ISO code for unknown currencies", () => {
    expect(formatNanos("1000000000", "XYZ")).toBe("1.00 XYZ");
    expect(formatNanos("1000000000", "")).toBe("1.00");
  });
});

describe("formatNanosCompact", () => {
  it("rounds to at most four decimals with at least two and groups thousands", () => {
    expect(formatNanosCompact("2230681280", "CNY")).toBe("¥2.2307");
    expect(formatNanosCompact("1234567890", "USD")).toBe("$1.2346");
    expect(formatNanosCompact("1234567890000000", "USD")).toBe("$1,234,567.89");
    expect(formatNanosCompact("1500000000", "USD")).toBe("$1.50");
    expect(formatNanosCompact("0", "USD")).toBe("$0.00");
  });

  it("keeps precision for tiny non-zero amounts", () => {
    expect(formatNanosCompact("2000", "CNY")).toBe("¥0.000002");
    expect(formatNanosCompact("49999", "CNY")).toBe("¥0.000049999");
    expect(formatNanosCompact("50000", "CNY")).toBe("¥0.0001");
  });

  it("keeps the sign and unknown currency code", () => {
    expect(formatNanosCompact("-2000000000", "USD")).toBe("-$2.00");
    expect(formatNanosCompact("1000000000", "XYZ")).toBe("1.00 XYZ");
    expect(formatNanosCompact("1000000000", "")).toBe("1.00");
  });
});
