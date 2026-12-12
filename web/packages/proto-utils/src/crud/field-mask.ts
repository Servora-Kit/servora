export type FieldCollection =
  | readonly string[]
  | Readonly<Record<string, string>>;

export type FieldOf<Fields extends FieldCollection> =
  Fields extends readonly (infer Field extends string)[]
    ? Field
    : Fields extends Readonly<Record<string, infer Field extends string>>
      ? Field
      : never;

export type FieldKeyOf<Fields extends FieldCollection> =
  Fields extends readonly (infer Field extends string)[]
    ? Field
    : Fields extends Readonly<Record<infer Key extends string, string>>
      ? Key
      : never;

function fieldEntries(
  fields: FieldCollection,
): ReadonlyArray<readonly [string, string]> {
  return Array.isArray(fields)
    ? fields.map((field) => [field, field] as const)
    : Object.entries(fields as Readonly<Record<string, string>>);
}

export function allowedFields(fields: FieldCollection): ReadonlySet<string> {
  return new Set(fieldEntries(fields).map(([, path]) => path));
}

/**
 * Builds a comma-separated Proto FieldMask from fields present on values.
 * Presence is based on own keys, so an explicit `undefined` still selects a
 * field and can represent a Clear intent at the caller.
 */
export function makeUpdateMask<
  const Fields extends FieldCollection,
  Values extends Partial<Record<FieldKeyOf<Fields>, unknown>>,
>(fields: Fields, values: Values): string {
  const entries = fieldEntries(fields);
  const allowedKeys = new Set(entries.map(([key]) => key));
  const selected = new Set(Object.keys(values));
  const unknown = [...selected].filter((field) => !allowedKeys.has(field));
  if (unknown.length > 0) {
    throw new RangeError(`unknown update field: ${unknown.join(", ")}`);
  }
  return entries
    .filter(([key]) => selected.has(key))
    .map(([, path]) => path)
    .join(",");
}

export interface BuildUpdatePatchOptions<Key extends string> {
  /**
   * Fields where `""`, `null`, or `undefined` express an explicit Clear intent:
   * the field path is kept in `updateMask` when changed, while omitted from `body`
   * so backend CRUD ClearHelper clears the column to NULL/fallback.
   */
  clearableFields?: readonly Key[];
}

export type UpdatePatchBody<Values extends Record<string, unknown>> = {
  [K in keyof Values]?: Exclude<Values[K], null>;
};

export interface UpdatePatchResult<Values extends Record<string, unknown>> {
  body: UpdatePatchBody<Values>;
  updateMask: string;
  hasChanges: boolean;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    return false;
  }
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

function valuesEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (a instanceof Date && b instanceof Date) {
    return a.getTime() === b.getTime();
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return false;
    return a.every((item, index) => valuesEqual(item, b[index]));
  }
  if (isPlainObject(a) && isPlainObject(b)) {
    const keysA = Object.keys(a).filter((key) => a[key] !== undefined);
    const keysB = Object.keys(b).filter((key) => b[key] !== undefined);
    if (keysA.length !== keysB.length) return false;
    return keysA.every(
      (key) => Object.hasOwn(b, key) && valuesEqual(a[key], b[key]),
    );
  }
  return false;
}

function normalizePatchValue(value: unknown, clearable: boolean): unknown {
  if (clearable && (value === "" || value === null || value === undefined)) {
    return undefined;
  }
  return value;
}

/**
 * Diffs `current` against `initial` using generated `*UpdateFields` and returns
 * a minimal update payload + canonical `updateMask`.
 * Fields listed in `clearableFields` with empty/null values stay in `updateMask`
 * and are omitted from `body` to trigger backend `ClearHelper`.
 */
export function buildUpdatePatch<
  const Fields extends FieldCollection,
  Values extends Partial<Record<FieldKeyOf<Fields>, unknown>>,
>(
  fields: Fields,
  initial: Readonly<Partial<Record<FieldKeyOf<Fields>, unknown>>>,
  current: Readonly<Values>,
  options: BuildUpdatePatchOptions<FieldKeyOf<Fields>> = {},
): UpdatePatchResult<Values> {
  const entries = fieldEntries(fields);
  const allowedKeys = new Set(entries.map(([key]) => key));
  const clearableSet = new Set<string>(options.clearableFields ?? []);

  for (const key of Object.keys(current)) {
    if (!allowedKeys.has(key)) {
      throw new RangeError(`unknown update field: ${key}`);
    }
  }
  for (const key of clearableSet) {
    if (!allowedKeys.has(key)) {
      throw new RangeError(`unknown clearable field: ${key}`);
    }
  }

  const maskValues: Record<string, unknown> = {};
  const body: Record<string, unknown> = {};
  const initialRecord = initial as Record<string, unknown>;
  const currentRecord = current as Record<string, unknown>;

  for (const [key] of entries) {
    if (!Object.hasOwn(currentRecord, key)) continue;
    const clearable = clearableSet.has(key);
    const prev = normalizePatchValue(initialRecord[key], clearable);
    const next = normalizePatchValue(currentRecord[key], clearable);
    if (valuesEqual(prev, next)) continue;

    maskValues[key] = next;
    if (next !== undefined) {
      body[key] = next;
    }
  }

  const updateMask = makeUpdateMask(
    fields,
    maskValues as Partial<Record<FieldKeyOf<Fields>, unknown>>,
  );
  return {
    body: body as UpdatePatchBody<Values>,
    updateMask,
    hasChanges: updateMask.length > 0,
  };
}
