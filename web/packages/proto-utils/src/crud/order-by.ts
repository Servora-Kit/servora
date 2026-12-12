import {
  allowedFields,
  type FieldCollection,
  type FieldOf,
} from "./field-mask.js";

export type OrderDirection = "asc" | "desc";

export type OrderTerm<Field extends string> = Readonly<{
  field: Field;
  direction?: OrderDirection;
}>;

/** Serializes typed terms into canonical AIP-132 order_by text. */
export function buildOrderBy<const Fields extends FieldCollection>(
  fields: Fields,
  terms?: readonly OrderTerm<FieldOf<Fields>>[] | null,
): string | undefined {
  if (terms == null || terms.length === 0) return undefined;
  const allowed = allowedFields(fields);
  const seen = new Set<string>();
  return terms
    .map(({ field, direction = "asc" }) => {
      if (!allowed.has(field)) {
        throw new RangeError(`unknown order field: ${field}`);
      }
      if (seen.has(field)) {
        throw new RangeError(`duplicate order field: ${field}`);
      }
      seen.add(field);
      return direction === "desc" ? `${field} desc` : field;
    })
    .join(",");
}
