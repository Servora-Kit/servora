import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import {
  advancePager,
  applyCursorPage,
  applyPager,
  buildFilter,
  buildOrderBy,
  buildUpdatePatch,
  createCursorPagination,
  currentCursorToken,
  enumFilterValue,
  type FilterOperator,
  type FilterValue,
  filterContains,
  filterPrefix,
  filterSuffix,
  firstPage,
  hasNextCursorPage,
  hasPrevCursorPage,
  makeUpdateMask,
  nextCursorPage,
  parseTotalSize,
  prevCursorPage,
  ResourceNameError,
  rawFilterValue,
  resetCursorPagination,
} from "@servora/proto-utils/crud";
import { UserName, UserResourceType } from "./fixtures/example.crud.ts";

interface ResourceNameVectors {
  valid: Array<{ name: string; tenant: string; user: string }>;
  invalidNames: string[];
  invalidParts: Array<{ tenant: string; user: string }>;
}

interface StringMatchVectors {
  field: "display_name";
  valid: Array<{
    name: string;
    operator: FilterOperator;
    builder: {
      kind: "exact" | "prefix" | "suffix" | "contains" | "raw";
      value: string;
    };
    wireFilter: string;
  }>;
}

const nameVectors = JSON.parse(
  await readFile(
    new URL("../../../../crud/testdata/resource_names.json", import.meta.url),
    "utf8",
  ),
) as ResourceNameVectors;

const stringMatchVectors = JSON.parse(
  await readFile(
    new URL("../../../../crud/testdata/string_matches.json", import.meta.url),
    "utf8",
  ),
) as StringMatchVectors;

const fields = {
  DisplayName: "display_name",
  TenantPlan: "tenant_plan",
  CreateTime: "create_time",
} as const;

test("makeUpdateMask preserves generated field order and explicit clears", () => {
  const values = { tenant_plan: undefined, display_name: "Ada" };
  assert.equal(
    makeUpdateMask(["display_name", "tenant_plan"] as const, values),
    "display_name,tenant_plan",
  );
  assert.throws(
    () =>
      makeUpdateMask(
        ["display_name"] as const,
        { unknown: true } as unknown as { display_name?: unknown },
      ),
    /unknown update field/,
  );
});

test("makeUpdateMask maps generated TypeScript keys to Proto paths", () => {
  const updateFields = {
    displayName: "display_name",
    nickname: "nickname",
  } as const;
  assert.equal(
    makeUpdateMask(updateFields, { nickname: undefined, displayName: "Ada" }),
    "display_name,nickname",
  );
});

test("buildFilter renders typed groups and rejects invalid values", () => {
  assert.equal(
    buildFilter(fields, {
      and: [
        { field: "display_name", operator: "=", value: 'A "quoted" name' },
        {
          field: "tenant_plan",
          operator: "=",
          value: rawFilterValue("ENTERPRISE"),
        },
      ],
    }),
    '(display_name = "A \\"quoted\\" name" AND tenant_plan = ENTERPRISE)',
  );
  assert.throws(
    () =>
      buildFilter(fields, {
        field: "create_time",
        operator: "=",
        value: Number.NaN,
      }),
    /must be finite/,
  );
});

test("buildFilter rejects unknown operators at runtime", () => {
  assert.throws(
    () =>
      buildFilter(fields, {
        field: "display_name",
        operator: "~=" as FilterOperator,
        value: "foo",
      }),
    RangeError,
  );
});

test("buildFilter matches shared string-match conformance vectors", () => {
  const builders: Record<
    StringMatchVectors["valid"][number]["builder"]["kind"],
    (value: string) => FilterValue
  > = {
    exact: (value) => value,
    prefix: filterPrefix,
    suffix: filterSuffix,
    contains: filterContains,
    raw: rawFilterValue,
  };
  for (const vector of stringMatchVectors.valid) {
    const value = builders[vector.builder.kind](vector.builder.value);
    assert.equal(
      buildFilter(fields, {
        field: stringMatchVectors.field,
        operator: vector.operator,
        value,
      }),
      vector.wireFilter,
      vector.name,
    );
  }
});

test("typed wildcard helpers are immutable and reject non-equality operators", () => {
  for (const helper of [filterPrefix, filterSuffix, filterContains]) {
    const value = helper("foo");
    assert.ok(Object.isFrozen(value));
    assert.throws(() => {
      Object.assign(value, { value: "changed" });
    }, TypeError);
    for (const operator of ["<", "<=", ">", ">=", ":"] as const) {
      assert.throws(
        () =>
          buildFilter(fields, {
            field: "display_name",
            operator,
            value,
          }),
        RangeError,
      );
    }
  }
});

test("buildFilter validates fields while preserving raw filter values", () => {
  assert.throws(
    () =>
      buildFilter(fields, {
        field: "unknown" as "display_name",
        operator: "=",
        value: filterContains("foo"),
      }),
    /unknown filter field/,
  );
  assert.equal(
    buildFilter(fields, {
      field: "display_name",
      operator: "=",
      value: rawFilterValue('"foo*"'),
    }),
    'display_name = "foo*"',
  );
});

test("buildOrderBy emits canonical terms and rejects duplicates", () => {
  assert.equal(
    buildOrderBy(fields, [
      { field: "create_time", direction: "desc" },
      { field: "display_name" },
    ]),
    "create_time desc,display_name",
  );
  assert.throws(
    () =>
      buildOrderBy(fields, [
        { field: "create_time" },
        { field: "create_time" },
      ]),
    /duplicate order field/,
  );
});

test("pager helpers clone requests and terminate on an empty token", () => {
  const request = Object.freeze({ parent: "tenants/acme" });
  assert.deepEqual(applyPager(firstPage, request), request);
  assert.deepEqual(applyPager(advancePager("next"), request), {
    parent: "tenants/acme",
    pageToken: "next",
  });
  assert.deepEqual(advancePager(""), { exhausted: true });
  assert.deepEqual(request, { parent: "tenants/acme" });
});

test("generated UserName matches the shared Go/TypeScript vectors", () => {
  assert.equal(UserResourceType, "example.servora.dev/User");
  for (const vector of nameVectors.valid) {
    const parts = { tenant: vector.tenant, user: vector.user };
    assert.deepEqual(UserName.parse(vector.name), parts);
    assert.equal(UserName.format(parts), vector.name);
    assert.equal(
      UserName.containsWildcard(parts),
      vector.tenant === "-" || vector.user === "-",
    );
  }
  for (const name of nameVectors.invalidNames) {
    assert.throws(() => UserName.parse(name), ResourceNameError);
    assert.equal(UserName.tryParse(name), null);
  }
  for (const parts of nameVectors.invalidParts) {
    assert.throws(() => UserName.format(parts), ResourceNameError);
  }
});

test("buildUpdatePatch diffs fields and omits clearable empty values from body", () => {
  const updateFields = {
    title: "title",
    summary: "summary",
    coverUri: "cover_uri",
    tags: "tags",
    socialLinks: "social_links",
  } as const;

  const initial = {
    title: "Original",
    summary: "Keep me?",
    coverUri: "",
    tags: ["tags/a", "tags/b"],
    socialLinks: [{ label: "GitHub", uri: "https://github.com/a" }],
  };

  const unchanged = buildUpdatePatch(
    updateFields,
    initial,
    {
      title: "Original",
      summary: "Keep me?",
      coverUri: null,
      tags: ["tags/a", "tags/b"],
      socialLinks: [{ label: "GitHub", uri: "https://github.com/a" }],
    },
    { clearableFields: ["summary", "coverUri"] },
  );
  assert.equal(unchanged.hasChanges, false);
  assert.equal(unchanged.updateMask, "");
  assert.deepEqual(unchanged.body, {});

  const changed = buildUpdatePatch(
    updateFields,
    initial,
    {
      title: "Updated",
      summary: "",
      coverUri: "",
      tags: ["tags/a", "tags/c"],
      socialLinks: [{ label: "GitHub", uri: "https://github.com/a" }],
    },
    { clearableFields: ["summary", "coverUri"] },
  );
  assert.equal(changed.hasChanges, true);
  assert.equal(changed.updateMask, "title,summary,tags");
  assert.deepEqual(changed.body, {
    title: "Updated",
    tags: ["tags/a", "tags/c"],
  });
  assert.equal(Object.hasOwn(changed.body, "summary"), false);

  assert.throws(
    () =>
      buildUpdatePatch(
        updateFields,
        initial,
        { title: "x" },
        { clearableFields: ["unknown" as "title"] },
      ),
    /unknown clearable field/,
  );
});

test("enumFilterValue builds typed raw filter tokens", () => {
  type DemoStatus = "DEMO_STATUS_DRAFT" | "DEMO_STATUS_PUBLISHED";
  const status: DemoStatus = "DEMO_STATUS_PUBLISHED";
  assert.equal(
    buildFilter(fields, {
      field: "tenant_plan",
      operator: "=",
      value: enumFilterValue<DemoStatus>(status),
    }),
    "tenant_plan = DEMO_STATUS_PUBLISHED",
  );
});

test("cursor pagination supports forward/back navigation and empty-page fallback", () => {
  assert.equal(parseTotalSize("42"), 42);
  assert.equal(parseTotalSize(12.9), 12);
  assert.equal(parseTotalSize(7n), 7);
  assert.equal(parseTotalSize("-5"), 0);
  assert.equal(parseTotalSize(undefined), 0);

  let state = createCursorPagination(10);
  assert.equal(currentCursorToken(state), undefined);
  assert.equal(hasPrevCursorPage(state), false);
  assert.equal(hasNextCursorPage(state), false);
  assert.equal(prevCursorPage(state), null);
  assert.equal(nextCursorPage(state), null);

  let applied = applyCursorPage(state, {
    itemCount: 10,
    nextPageToken: "tok-page-2",
    totalSize: "25",
  });
  assert.equal(applied.fallbackToPreviousPage, false);
  state = applied.state;
  assert.equal(state.totalSize, 25);
  assert.equal(hasNextCursorPage(state), true);

  const page2 = nextCursorPage(state);
  assert.ok(page2);
  state = page2;
  assert.equal(state.currentPageIndex, 1);
  assert.equal(currentCursorToken(state), "tok-page-2");
  assert.equal(hasPrevCursorPage(state), true);

  // Deleting last item on page 2 triggers rollback to page 1.
  applied = applyCursorPage(state, {
    itemCount: 0,
    nextPageToken: "",
    totalSize: "10",
  });
  assert.equal(applied.fallbackToPreviousPage, true);
  state = applied.state;
  assert.equal(state.currentPageIndex, 0);
  assert.equal(currentCursorToken(state), undefined);
  assert.deepEqual(state.cursorStack, [""]);

  // Reset restores clean first page with preserved or overridden pageSize.
  const reset = resetCursorPagination(state, 50);
  assert.equal(reset.pageSize, 50);
  assert.equal(reset.totalSize, 0);
  assert.equal(reset.currentPageIndex, 0);
});
