import { describe, expect, it } from "vitest";
import { actionRows, changePermission, tokenPermissions } from "./permissions";
import { actionSearch, decodeFilters } from "./filters";
import type { Action, Token } from "./api";
const actions: Action[] = [
  {
    name: "gmail_send",
    product: "gmail",
    effect: "send",
    description: "Send email",
  },
  {
    name: "gmail_get_message",
    product: "gmail",
    effect: "read",
    description: "Read message content",
  },
  {
    name: "gmail_draft_create",
    product: "gmail",
    effect: "write",
    description: "Create a draft",
  },
  {
    name: "gmail_trash",
    product: "gmail",
    effect: "destructive",
    description: "Move to trash",
  },
];
describe("account and tool permissions", () => {
  it("changes exactly one pair while preserving access on other accounts and tools", () => {
    const initial = [
      { account: "personal", action: "gmail_send" },
      { account: "work", action: "gmail_get_message" },
    ];
    const next = changePermission(
      initial,
      { account: "personal", action: "gmail_get_message" },
      true,
    );
    expect(next).toHaveLength(3);
    expect(changePermission(next, initial[1], false)).toEqual([
      initial[0],
      next[2],
    ]);
    expect(changePermission(next, next[2], true)).toHaveLength(3);
    expect(initial).toHaveLength(2);
  });
  it("expands legacy tokens without changing existing access and honors authoritative pairs", () => {
    const legacy = {
      accounts: ["personal", "work"],
      actions: ["gmail_get_message", "gmail_send"],
    } as Token;
    expect(tokenPermissions(legacy)).toHaveLength(4);
    expect(
      tokenPermissions({
        ...legacy,
        permissions: [{ account: "personal", action: "gmail_get_message" }],
      }),
    ).toHaveLength(1);
    expect(tokenPermissions({ ...legacy, permissions: [] })).toEqual([]);
  });
  it("orders by risk and searches human names, descriptions and technical identifiers", () => {
    const rows = actionRows(actions, []);
    expect(rows.map((a) => a.effect)).toEqual([
      "read",
      "write",
      "send",
      "destructive",
    ]);
    const search = actionSearch(["gmail"]);
    for (const phrase of [
      "Read a message",
      "message content",
      "gmail_get_message",
    ]) {
      const filters = decodeFilters(
        JSON.stringify([
          {
            field: "text",
            operator: "contains",
            value: { type: "string", value: phrase },
          },
        ]),
      );
      expect(search.applyFilters(filters, rows).map((a) => a.name)).toEqual([
        "gmail_get_message",
      ]);
    }
  });
});
