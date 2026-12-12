export type Pager = Readonly<{
  pageToken?: string;
  exhausted: boolean;
}>;

export const firstPage: Pager = Object.freeze({ exhausted: false });

/** Returns the state for the response's next page without mutating prior state. */
export function advancePager(nextPageToken?: string | null): Pager {
  return nextPageToken
    ? Object.freeze({ pageToken: nextPageToken, exhausted: false })
    : Object.freeze({ exhausted: true });
}

/** Applies the current token to a cloned request object. */
export function applyPager<Request extends Readonly<Record<string, unknown>>>(
  pager: Pager,
  request: Request,
): Request & { pageToken?: string } {
  const next = { ...request } as Request & { pageToken?: string };
  if (pager.pageToken === undefined) {
    delete next.pageToken;
  } else {
    next.pageToken = pager.pageToken;
  }
  return next;
}

export type CursorPaginationState = Readonly<{
  currentPageIndex: number;
  cursorStack: readonly string[];
  nextPageToken: string;
  pageSize: number;
  totalSize: number;
}>;

export interface CursorPageResponse {
  itemCount: number;
  nextPageToken?: string | null;
  totalSize?: string | number | bigint | null;
}

export interface ApplyCursorPageResult {
  fallbackToPreviousPage: boolean;
  state: CursorPaginationState;
}

/** Parses an AIP int64 total_size (string/number/bigint) into a safe non-negative integer. */
export function parseTotalSize(
  totalSize?: string | number | bigint | null,
): number {
  if (typeof totalSize === "bigint") {
    return totalSize >= 0n ? Number(totalSize) : 0;
  }
  if (typeof totalSize === "number") {
    return Number.isFinite(totalSize) && totalSize >= 0
      ? Math.trunc(totalSize)
      : 0;
  }
  if (typeof totalSize === "string") {
    const parsed = Number.parseInt(totalSize, 10);
    return Number.isFinite(parsed) && parsed >= 0 ? parsed : 0;
  }
  return 0;
}

function normalizePageSize(pageSize: number): number {
  return Number.isFinite(pageSize) && pageSize >= 1 ? Math.trunc(pageSize) : 20;
}

/** Creates an immutable initial state for bidirectional cursor pagination. */
export function createCursorPagination(pageSize = 20): CursorPaginationState {
  return Object.freeze({
    currentPageIndex: 0,
    cursorStack: Object.freeze([""]),
    nextPageToken: "",
    pageSize: normalizePageSize(pageSize),
    totalSize: 0,
  });
}

/** Returns the current page's cursor token, or `undefined` on the first page. */
export function currentCursorToken(
  state: CursorPaginationState,
): string | undefined {
  const token = state.cursorStack[state.currentPageIndex];
  return token && token.length > 0 ? token : undefined;
}

export function hasPrevCursorPage(state: CursorPaginationState): boolean {
  return state.currentPageIndex > 0;
}

export function hasNextCursorPage(state: CursorPaginationState): boolean {
  return state.nextPageToken.length > 0;
}

/**
 * Applies a List RPC response to cursor pagination state.
 * When `itemCount === 0` on a page past the first (e.g. after deleting the last row),
 * rolls back to the previous page and sets `fallbackToPreviousPage = true`.
 */
export function applyCursorPage(
  state: CursorPaginationState,
  response: CursorPageResponse,
): ApplyCursorPageResult {
  const safeTotal = parseTotalSize(response.totalSize);
  if (response.itemCount === 0 && state.currentPageIndex > 0) {
    const prevIndex = state.currentPageIndex - 1;
    return {
      fallbackToPreviousPage: true,
      state: Object.freeze({
        ...state,
        currentPageIndex: prevIndex,
        cursorStack: Object.freeze(state.cursorStack.slice(0, prevIndex + 1)),
        nextPageToken: "",
        totalSize: safeTotal,
      }),
    };
  }
  return {
    fallbackToPreviousPage: false,
    state: Object.freeze({
      ...state,
      nextPageToken: response.nextPageToken ?? "",
      totalSize: safeTotal,
    }),
  };
}

/** Advances to the next cursor page, or returns `null` when no next page exists. */
export function nextCursorPage(
  state: CursorPaginationState,
): CursorPaginationState | null {
  if (!state.nextPageToken) return null;
  const nextIndex = state.currentPageIndex + 1;
  const nextStack = [
    ...state.cursorStack.slice(0, nextIndex),
    state.nextPageToken,
  ];
  return Object.freeze({
    ...state,
    currentPageIndex: nextIndex,
    cursorStack: Object.freeze(nextStack),
    nextPageToken: "",
  });
}

/** Steps back to the previous cursor page, or returns `null` on the first page. */
export function prevCursorPage(
  state: CursorPaginationState,
): CursorPaginationState | null {
  if (state.currentPageIndex <= 0) return null;
  return Object.freeze({
    ...state,
    currentPageIndex: state.currentPageIndex - 1,
    nextPageToken: "",
  });
}

/** Resets cursor pagination to page 0, optionally changing `pageSize`. */
export function resetCursorPagination(
  state: CursorPaginationState,
  pageSize?: number,
): CursorPaginationState {
  return createCursorPagination(pageSize ?? state.pageSize);
}
