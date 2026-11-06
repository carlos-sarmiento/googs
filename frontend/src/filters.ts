import { productLabels, effectLabels } from "./permissions";
import type {
  EnumItem,
  PowerSearchConfig,
  PowerSearchFilter,
  PowerSearchOperator,
} from "@astryxdesign/core/PowerSearch";

const stringOps: PowerSearchOperator[] = [
  { key: "is", label: "is", value: { type: "string" } },
  { key: "not", label: "is not", value: { type: "string" } },
  { key: "contains", label: "contains", value: { type: "string" } },
  { key: "prefix", label: "starts with", value: { type: "string" } },
];
const setOps = (values: ReadonlyArray<EnumItem>): PowerSearchOperator[] => [
  { key: "is", label: "is", value: { type: "enum", values } },
  { key: "not", label: "is not", value: { type: "enum", values } },
  { key: "in", label: "is any of", value: { type: "enum_list", values } },
  { key: "out", label: "is none of", value: { type: "enum_list", values } },
];
export function decodeFilters(
  raw: string | null,
): ReadonlyArray<PowerSearchFilter> {
  try {
    if ((raw?.length || 0) > 16000) return [];
    const v: unknown = JSON.parse(raw || "[]");
    if (!Array.isArray(v) || v.length > 30) return [];
    return v.filter((f) => {
      if (
        !f ||
        !["name", "text", "status", "product", "effect", "access"].includes(
          f.field,
        ) ||
        !f.value ||
        f.isReadOnly
      )
        return false;
      const value = f.value;
      if (f.field === "name" || f.field === "text")
        return (
          ["is", "not", "contains", "prefix"].includes(f.operator) &&
          value.type === "string" &&
          typeof value.value === "string" &&
          value.value.length <= 512
        );
      if (["is", "not"].includes(f.operator))
        return (
          value.type === "enum" &&
          typeof value.value === "string" &&
          value.value.length <= 128
        );
      return (
        ["in", "out"].includes(f.operator) &&
        value.type === "enum_list" &&
        Array.isArray(value.value) &&
        value.value.length <= 100 &&
        value.value.every(
          (x: unknown) => typeof x === "string" && x.length <= 128,
        )
      );
    });
  } catch {
    return [];
  }
}
function search(
  name: string,
  fields: { key: string; label: string; values?: string[] }[],
) {
  const config: PowerSearchConfig = {
    name,
    contentSearchFieldKey: fields[0].key,
    fields: fields.map((f) => ({
      key: f.key,
      label: f.label,
      defaultOperator: f.values ? "is" : "contains",
      operators: f.values
        ? setOps(
            f.values.map((value) => ({
              value,
              label:
                (f.key === "product"
                  ? productLabels[value]
                  : f.key === "effect"
                    ? effectLabels[value]
                    : undefined) || value,
            })),
          )
        : stringOps,
    })),
  };
  return {
    config,
    applyFilters: <T extends object>(
      filters: ReadonlyArray<PowerSearchFilter>,
      rows: ReadonlyArray<T>,
    ): T[] =>
      rows.filter((row) =>
        filters.every((f) => {
          if (!fields.some((field) => field.key === f.field)) return true;
          const raw = String((row as Record<string, unknown>)[f.field] ?? "");
          const v = f.value;
          if (v.type === "string") {
            const a = raw.toLocaleLowerCase(),
              b = v.value.toLocaleLowerCase();
            return f.operator === "is"
              ? a === b
              : f.operator === "not"
                ? a !== b
                : f.operator === "prefix"
                  ? a.startsWith(b)
                  : a.includes(b);
          }
          if (v.type === "enum")
            return f.operator === "not" ? raw !== v.value : raw === v.value;
          if (v.type === "enum_list")
            return f.operator === "out"
              ? !v.value.includes(raw)
              : v.value.includes(raw);
          return true;
        }),
      ),
  };
}
export const tokenSearch = search("tokens", [
  { key: "name", label: "Name" },
  { key: "status", label: "Status", values: ["active", "revoked"] },
]);
export const actionSearch = (products: string[]) =>
  search("actions", [
    { key: "text", label: "Action" },
    { key: "access", label: "Access", values: ["allowed", "blocked"] },
    { key: "product", label: "Product", values: products },
    {
      key: "effect",
      label: "Effect",
      values: [
        "read",
        "write",
        "render",
        "send",
        "destructive",
        "admin",
        "dynamic",
      ],
    },
  ]);
