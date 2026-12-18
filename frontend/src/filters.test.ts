import { describe, expect, it } from "vitest";
import { decodeFilters, tokenSearch } from "./filters";
import { relativeTime } from "./api";
describe("saved search state", () => {
  it("rejects malformed and excessive URL state", () => {
    for (const raw of [
      null,
      "{",
      "{}",
      "[null]",
      '[{"field":2}]',
      JSON.stringify(
        Array.from({ length: 31 }, () => ({
          field: "name",
          operator: "eq",
          value: { type: "string", value: "x" },
        })),
      ),
    ])
      expect(decodeFilters(raw)).toEqual([]);
  });
  it("preserves an empty search and all records", () => {
    const rows = [
      { name: "Inventory", status: "active" },
      { name: "Scheduler", status: "revoked" },
    ];
    expect(tokenSearch.applyFilters(decodeFilters("[]"), rows)).toEqual(rows);
  });
  it("shows never for unused tokens", () =>
    expect(relativeTime(null)).toBe("Never"));
});

describe("permission catalog filtering", () => {
  const rows = [
    { name: "Inventory", status: "active" },
    { name: "Scheduler", status: "revoked" },
  ];
  it("round trips and applies free text plus a status condition", () => {
    const filters = decodeFilters(
      JSON.stringify([
        {
          field: "name",
          operator: "contains",
          value: { type: "string", value: "INV" },
        },
        {
          field: "status",
          operator: "not",
          value: { type: "enum", value: "revoked" },
        },
      ]),
    );
    expect(filters).toHaveLength(2);
    expect(tokenSearch.applyFilters(filters, rows)).toEqual([rows[0]]);
  });
  it("supports set exclusion and ignores corrupt value payloads", () => {
    expect(
      tokenSearch.applyFilters(
        decodeFilters(
          JSON.stringify([
            {
              field: "status",
              operator: "out",
              value: { type: "enum_list", value: ["revoked"] },
            },
          ]),
        ),
        rows,
      ),
    ).toEqual([rows[0]]);
    expect(
      decodeFilters(
        '[{"field":"name","operator":"contains","value":{"type":"string","value":42}}]',
      ),
    ).toEqual([]);
  });
});
