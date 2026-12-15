import assert from "node:assert/strict";
import { createServer, type RequestListener } from "node:http";
import { test } from "node:test";
import {
  classifyApiError,
  createHttpClient,
  createTransport,
  type SSEConnectionState,
} from "@servora/proto-utils/client";
import { ApiError } from "@servora/proto-utils/errors";

async function serve(handler: RequestListener) {
  const server = createServer(handler);
  const { promise, resolve, reject } = Promise.withResolvers<string>();
  server.once("error", reject);
  server.listen(0, "127.0.0.1", () => {
    const address = server.address();
    if (!address || typeof address === "string")
      return reject(new Error("监听地址不可用"));
    resolve(`http://127.0.0.1:${address.port}`);
  });
  return {
    baseURL: await promise,
    close() {
      server.closeAllConnections();
      server.close();
    },
  };
}

async function withBrowserGlobals<T>(
  origin: string,
  fn: () => Promise<T>,
): Promise<T> {
  const g = globalThis as Record<string, unknown>;
  const prevWindow = g.window;
  const prevDocument = g.document;
  const prevLocation = g.location;

  const target = new EventTarget();
  g.location = new URL(origin);
  g.document = { visibilityState: "visible", addEventListener() {}, removeEventListener() {} };
  g.window = {
    location: g.location,
    setTimeout: globalThis.setTimeout.bind(globalThis),
    clearTimeout: globalThis.clearTimeout.bind(globalThis),
    addEventListener: target.addEventListener.bind(target),
    removeEventListener: target.removeEventListener.bind(target),
  };

  try {
    return await fn();
  } finally {
    if (prevWindow === undefined) delete g.window;
    else g.window = prevWindow;
    if (prevDocument === undefined) delete g.document;
    else g.document = prevDocument;
    if (prevLocation === undefined) delete g.location;
    else g.location = prevLocation;
  }
}

test("SSE 流中途 event: error 4xx 转为结构化 ApiError 并不重连，503 自动退避重连", async () => {
  let fatalCalls = 0;
  let transientCalls = 0;
  const server = await serve((req, res) => {
    res.writeHead(200, { "Content-Type": "text/event-stream" });
    if (req.url === "/fatal") {
      fatalCalls++;
      res.write("retry: 10\n");
      res.write(
        'event: error\ndata: {"code":404,"reason":"SERVICE_ERROR_REASON_NOT_FOUND","message":"服务已删除"}\n\n',
      );
      res.end();
      return;
    }
    transientCalls++;
    res.write("retry: 15\n");
    if (transientCalls === 1) {
      res.write(
        'event: error\ndata: {"code":503,"reason":"SERVICE_ERROR_REASON_LOG_UNAVAILABLE","message":"存储抖动"}\n\n',
      );
      res.end();
      return;
    }
    res.write('data: {"message":"recovered"}\n\n');
    res.end();
  });

  try {
    await withBrowserGlobals(server.baseURL, async () => {
      const client = createHttpClient({
        service: "cloudrun",
        baseURL: server.baseURL,
      });

      // 1. 404 mid-stream error terminates immediately with structured ApiError
      const fatalErr = await new Promise<Error>((resolve) => {
        const transport = createTransport(client);
        const stream = transport.serverStream<{ message: string }>("/fatal", {
          service: "RevisionService",
          method: "WatchRevisionLogs",
        });
        stream.onError(resolve);
      });
      assert.ok(fatalErr instanceof ApiError);
      const classified = classifyApiError(fatalErr);
      assert.equal(classified.httpStatus, 404);
      assert.equal(classified.reason, "SERVICE_ERROR_REASON_NOT_FOUND");
      assert.equal(fatalCalls, 1);

      // 2. 503 mid-stream error notifies disconnected -> connected and recovers
      const states: SSEConnectionState[] = [];
      const items: Array<{ message: string }> = [];
      await new Promise<void>((resolve, reject) => {
        const transport = createTransport(client, {
          sse: {
            onStateChange: (state) => {
              states.push(state);
              if (state === "complete") resolve();
            },
          },
        });
        const stream = transport.serverStream<{ message: string }>(
          "/transient",
          {
            service: "RevisionService",
            method: "WatchRevisionLogs",
          },
        );
        stream.onEvent((item) => items.push(item));
        stream.onError(reject);
      });
      assert.equal(transientCalls, 2);
      assert.deepEqual(items, [{ message: "recovered" }]);
      assert.deepEqual(states, [
        "connected",
        "disconnected",
        "connected",
        "complete",
      ]);
    });
  } finally {
    server.close();
  }
});

test("SSE reconnectOnClose 默认为 false 正常完成有限流，开启后在意外 EOF 时自动重连且支持 AbortSignal 停止", async () => {
  let finiteCalls = 0;
  let followCalls = 0;
  const server = await serve((req, res) => {
    res.writeHead(200, { "Content-Type": "text/event-stream" });
    res.write("retry: 15\n");
    if (req.url === "/finite") {
      finiteCalls++;
      res.write('data: {"done":true}\n\n');
      res.end();
      return;
    }
    followCalls++;
    res.write(`data: {"seq":${followCalls}}\n\n`);
    res.end();
  });

  try {
    await withBrowserGlobals(server.baseURL, async () => {
      const client = createHttpClient({
        service: "cloudrun",
        baseURL: server.baseURL,
      });

      // 1. Default finite stream (LRO / previous=true) completes cleanly on EOF without reconnecting
      const finiteStates: SSEConnectionState[] = [];
      const finiteEvents: Array<{ done: boolean }> = [];
      await new Promise<void>((resolve, reject) => {
        const stream = createTransport(client, {
          sse: {
            onStateChange: (s) => {
              finiteStates.push(s);
              if (s === "complete") resolve();
            },
          },
        }).serverStream<{ done: boolean }>("/finite", {
          service: "OperationService",
          method: "WatchOperation",
        });
        stream.onEvent((e) => finiteEvents.push(e));
        stream.onError(reject);
      });
      assert.equal(finiteCalls, 1);
      assert.deepEqual(finiteEvents, [{ done: true }]);
      assert.deepEqual(finiteStates, ["connected", "complete"]);

      // 2. reconnectOnClose: true reconnects across server EOF until caller aborts
      const controller = new AbortController();
      const followStates: SSEConnectionState[] = [];
      const seqs: number[] = [];
      const abortErr = await new Promise<Error>((resolve) => {
        const stream = createTransport(client, {
          signal: controller.signal,
          sse: {
            reconnectOnClose: true,
            onStateChange: (s) => followStates.push(s),
          },
        }).serverStream<{ seq: number }>("/follow", {
          service: "RevisionService",
          method: "WatchRevisionLogs",
        });
        stream.onEvent((e) => {
          seqs.push(e.seq);
          if (seqs.length === 2) controller.abort();
        });
        stream.onError(resolve);
      });
      assert.equal(classifyApiError(abortErr).kind, "cancelled");
      assert.deepEqual(seqs, [1, 2]);
      assert.deepEqual(followStates, [
        "connected",
        "disconnected",
        "connected",
      ]);
    });
  } finally {
    server.close();
  }
});
