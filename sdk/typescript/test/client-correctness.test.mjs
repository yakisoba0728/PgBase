import assert from "node:assert/strict";
import { getEventListeners } from "node:events";
import { test } from "node:test";
import { AdminAPIError, MFAChallengeError, PgBaseAdminClient, PgBaseClient, PgBaseError } from "../dist/index.js";

test("low-level send preserves explicit content types and lets fetch encode non-string bodies", async () => {
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url, init) => {
    const request = new Request(url, init);
    return Response.json({ type: request.headers.get("Content-Type") });
  } });
  const contentType = async (body, headers) => (await client.send("/upload", { method: "POST", body, headers })).type;
  const bytes = new Uint8Array([0, 128, 255]);
  assert.equal(await contentType(bytes), null);
  assert.equal(await contentType(bytes, { "content-type": "application/octet-stream" }), "application/octet-stream");
  assert.equal(await contentType(new Blob([bytes], { type: "image/png" })), "image/png");
  assert.match(await contentType(new URLSearchParams({ name: "a b" })), /^application\/x-www-form-urlencoded\b/);
  assert.match(await contentType(new FormData()), /^multipart\/form-data; boundary=.+/);
  assert.equal(await contentType("a,b", { "Content-Type": "text/csv" }), "text/csv");
  assert.equal(await contentType("{}"), "application/json");
});

test("send passes JSON bytes through and requires an explicit JSON content type", async () => {
  const json = new TextEncoder().encode('{"title":"메모"}');
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url, init) => {
    const request = new Request(url, init);
    assert.deepEqual(new Uint8Array(await request.arrayBuffer()), json);
    return Response.json({ type: request.headers.get("Content-Type") });
  } });
  for (const body of [json, json.buffer]) {
    const send = (headers) => client.send("/upload", { method: "POST", body, headers });
    assert.equal((await send()).type, null);
    assert.equal((await send({ "Content-Type": "application/json" })).type, "application/json");
  }
});

test("low-level send preserves RequestInit cancellation with and without a request key", async () => {
  for (const requestKey of [undefined, null, "read"]) {
    const reason = new Error("caller cancelled");
    const client = new PgBaseClient("http://pgbase.test", { fetch: async (_url, init) => {
      init.signal?.throwIfAborted();
      return Response.json({ ok: true });
    } });
    await assert.rejects(client.send("/status", { signal: AbortSignal.abort(reason) }, { requestKey }), (error) => error === reason);
  }
});

test("either low-level cancellation signal remains effective through body reads", async () => {
  for (const cancelled of ["init", "options"]) {
    const init = new AbortController();
    const options = new AbortController();
    let entered;
    const started = new Promise((resolve) => { entered = resolve; });
    const reason = new Error(`${cancelled} cancelled`);
    let effective;
    let finish;
    const client = new PgBaseClient("http://pgbase.test", { fetch: async (_url, request) => {
      effective = request.signal;
      return new Response(new ReadableStream({ start(controller) {
        finish = () => { controller.enqueue(new TextEncoder().encode("{}")); controller.close(); };
        request.signal?.addEventListener("abort", () => controller.error(request.signal.reason), { once: true });
        entered();
      } }));
    } });
    const pending = client.send("/status", { signal: init.signal }, { signal: options.signal });
    const result = pending.catch((error) => error);
    await started;
    (cancelled === "init" ? init : options).abort(reason);
    const aborted = effective.aborted;
    if (!aborted) finish(); // A broken implementation must fail rather than hang.
    const outcome = await result;
    assert.equal(aborted, true);
    assert.equal(outcome, reason);
  }
});

test("two cancellation sources work without AbortSignal.any and release forwarding listeners", async () => {
  const descriptor = Object.getOwnPropertyDescriptor(AbortSignal, "any");
  Object.defineProperty(AbortSignal, "any", { configurable: true, value: undefined });
  try {
    for (const requestKey of [null, "combined"]) {
      for (const fail of [false, true]) {
        const sources = [new AbortController(), new AbortController()];
        const active = sources.map(({ signal }) => {
          const listeners = new Set();
          const add = signal.addEventListener.bind(signal);
          const remove = signal.removeEventListener.bind(signal);
          signal.addEventListener = (type, listener, options) => { if (type === "abort") listeners.add(listener); add(type, listener, options); };
          signal.removeEventListener = (type, listener, options) => { if (type === "abort") listeners.delete(listener); remove(type, listener, options); };
          return listeners;
        });
        const failure = new Error("transport failed");
        const client = new PgBaseClient("http://pgbase.test", { fetch: async () => {
          if (fail) throw failure;
          return Response.json({ ok: true });
        } });
        const pending = client.send("/status", { signal: sources[0].signal }, { signal: sources[1].signal, requestKey });
        if (fail) await assert.rejects(pending, (error) => error === failure);
        else assert.deepEqual(await pending, { ok: true });
        assert.deepEqual(active.map((listeners) => listeners.size), [0, 0]);
      }
    }
  } finally {
    if (descriptor) Object.defineProperty(AbortSignal, "any", descriptor);
    else delete AbortSignal.any;
  }
});

test("auto cancellation retains body reads, leaves mutations independent and respects the global switch", async () => {
  const calls = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (_url, init) => new Response(new ReadableStream({
    start(controller) {
      calls.push({ signal: init.signal, finish: () => { controller.enqueue(new TextEncoder().encode('{"id":"one"}')); controller.close(); } });
      init.signal?.addEventListener("abort", () => controller.error(new DOMException("aborted", "AbortError")), { once: true });
    },
  })) });
  const records = client.records("notes");
  const older = records.get("one", { requestKey: "editor" });
  const olderFailed = assert.rejects(older, { name: "AbortError" });
  await Promise.resolve();
  const newer = records.getJSON("one", { requestKey: "editor" });
  const newerFailed = assert.rejects(newer, { name: "AbortError" });
  await olderFailed;
  client.cancelRequest("editor"); // older cleanup must not remove the newer registration.
  await newerFailed;
  const create = records.create({}, "create-0001");
  const another = records.create({}, "create-0002");
  client.autoCancellation = false;
  const first = records.get("one");
  const second = records.get("one");
  for (const call of calls.slice(2)) { assert.equal(call.signal?.aborted ?? false, false); call.finish(); }
  await Promise.all([create, another, first, second]);
});

test("cancelAllRequests leaves work started by abort listeners registered", async () => {
  const signals = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: (_url, init) => new Promise((_resolve, reject) => {
    signals.push(init.signal);
    init.signal.addEventListener("abort", () => reject(init.signal.reason), { once: true });
  }) });
  const first = assert.rejects(client.send("/old"), { name: "AbortError" });
  let replacement;
  signals[0].addEventListener("abort", () => {
    replacement = assert.rejects(client.send("/replacement", {}, { requestKey: "latest" }), { name: "AbortError" });
  }, { once: true });
  client.cancelAllRequests();
  await first;
  assert.equal(signals[1].aborted, false);
  client.cancelRequest("latest");
  assert.equal(signals[1].aborted, true);
  await replacement;
});

test("a request started by an abort listener keeps ownership of the same request key", async () => {
  const signals = new Map();
  const client = new PgBaseClient("http://pgbase.test", { fetch: (url, { signal }) => new Promise((_resolve, reject) => {
    signals.set(url.pathname, signal);
    if (signal.aborted) reject(signal.reason);
    else signal.addEventListener("abort", () => reject(signal.reason), { once: true });
  }) });
  const start = (path) => assert.rejects(client.send(path, {}, { requestKey: "editor" }), { name: "AbortError" });
  const first = start("/first");
  let latest;
  signals.get("/first").addEventListener("abort", () => { latest = start("/latest"); }, { once: true });
  const middle = start("/middle");
  await first;
  assert.equal(signals.get("/middle").aborted, true);
  assert.equal(signals.get("/latest").aborted, false);
  client.cancelRequest("editor");
  assert.equal(signals.get("/latest").aborted, true);
  await Promise.all([middle, latest]);
});

test("mutations participate only with an explicit cancellation key", async () => {
  const client = new PgBaseClient("http://pgbase.test", { fetch: (_url, init) => new Promise((_resolve, reject) => {
    init.signal.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
  }) });
  const result = client.records("notes").createJSON('{}', "create-0001", { requestKey: "write" });
  const failed = assert.rejects(result, { name: "AbortError" });
  client.cancelRequest("write");
  await failed;
});

test("parsed record reads reject a response body interruption instead of succeeding without a record", async () => {
  for (const method of ["get", "list"]) {
    for (const failure of [new DOMException("aborted", "AbortError"), new TypeError("connection lost while reading")]) {
      const client = new PgBaseClient("http://pgbase.test", { fetch: async () => new Response(new ReadableStream({
        start(controller) {
          controller.enqueue(new TextEncoder().encode('{"id":'));
          controller.error(failure);
        },
      })) });
      const records = client.records("notes");
      await assert.rejects(method === "get" ? records.get("one") : records.list(), (error) => error === failure);
    }
  }
});

test("record reads accept explicit cancellation keys and opt-out without putting keys in the URL", async () => {
  const calls = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: (url, init) => new Promise((resolve, reject) => {
    calls.push({ url: String(url), finish: () => resolve(Response.json({ id: "one", items: [] })) });
    init.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
  }) });
  const keyed = client.records("notes").get("one", { requestKey: "editor" });
  const rejected = assert.rejects(keyed, { name: "AbortError" });
  client.cancelRequest("editor");
  const first = client.records("notes").list({ requestKey: null });
  const second = client.records("notes").list({ requestKey: null });
  calls[1].finish();
  calls[2].finish();
  assert.equal(calls.some((call) => call.url.includes("requestKey")), false);
  await Promise.all([rejected, first, second]);
});

test("public and administrator clients retain transport failures while reading HTTP error bodies", async () => {
  for (const status of [200, 400]) {
    const failure = new TypeError("connection lost while reading");
    const fetch = async () => new Response(new ReadableStream({ start(controller) { controller.error(failure); } }), { status });
    const clients = [new PgBaseClient("http://pgbase.test", { fetch }), new PgBaseAdminClient("http://pgbase.test", { fetch })];
    for (const client of clients) {
      await assert.rejects(client instanceof PgBaseClient ? client.send("/status") : client.catalog(), (error) => error === failure);
    }
  }
});

test("a malformed success body rejects with a protocol error while 204 remains an empty success", async () => {
  const broken = new PgBaseClient("http://pgbase.test", { fetch: async () => new Response("not json") });
  await assert.rejects(broken.records("notes").get("one"), (error) => error instanceof PgBaseError && error.code === "invalid_response_body");
  const empty = new PgBaseClient("http://pgbase.test", { fetch: async () => new Response(null, { status: 204 }) });
  assert.equal(await empty.records("notes").remove("one", '"pgb1.current"'), undefined);
});

test("duplicate service reads cancel the older full request while different queries remain independent", async () => {
  const pending = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: (_url, init) => new Promise((resolve, reject) => {
    const request = { complete: () => resolve(Response.json({ items: [], id: "one" })), aborted: false };
    pending.push(request);
    init.signal?.addEventListener("abort", () => { request.aborted = true; reject(new DOMException("aborted", "AbortError")); }, { once: true });
  }) });
  const first = client.records("notes").list({ filter: "score > 1" });
  const firstFailed = assert.rejects(first, { name: "AbortError" });
  const other = client.records("notes").list({ filter: "score > 2" });
  const latest = client.records("notes").list({ filter: "score > 1" });
  assert.equal(pending[0].aborted, true);
  assert.equal(pending[1].aborted, false);
  pending[1].complete();
  pending[2].complete();
  await Promise.all([firstFailed, other, latest]);
});

test("record events respect prior cancellation and close their connection on iterator return", async () => {
  let calls = 0;
  let connectionSignal;
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (_url, init) => {
    calls += 1;
    connectionSignal = init.signal;
    return new Response(new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode('id: 1\nevent: record\ndata: {"eventId":"one"}\n\n'));
        init.signal.addEventListener("abort", () => controller.error(new DOMException("aborted", "AbortError")), { once: true });
      },
    }));
  } });
  const cancelled = client.records("notes").events({ signal: AbortSignal.abort() });
  assert.deepEqual(await cancelled.next(), { value: undefined, done: true });
  assert.equal(calls, 0);

  const signal = new AbortController().signal;
  let listeners = 0;
  const add = signal.addEventListener.bind(signal);
  const remove = signal.removeEventListener.bind(signal);
  signal.addEventListener = (...args) => { listeners += 1; add(...args); };
  signal.removeEventListener = (...args) => { listeners -= 1; remove(...args); };
  const events = client.records("notes").events({ signal });
  assert.equal((await events.next()).value.deliveryId, "1");
  assert.equal(connectionSignal.aborted, false);
  await events.return();
  assert.equal(connectionSignal.aborted, true);
  assert.equal(listeners, 0);
});

test("invalid record event cursors do not register auth listeners", async () => {
  const client = new PgBaseClient("http://pgbase.test");
  let subscriptions = 0;
  client.auth._onChange = () => { subscriptions += 1; return () => {}; };
  await assert.rejects(client.records("notes").events({ lastEventId: "invalid" }).next(), { code: "invalid_cursor" });
  assert.equal(subscriptions, 0);
});

test("empty record event streams exhaust the configured reconnect budget", async () => {
  for (const maxReconnects of [0, 2]) {
    let calls = 0;
    const client = new PgBaseClient("http://pgbase.test", { fetch: async () => {
      calls += 1;
      return new Response("");
    } });
    await assert.rejects(client.records("notes").events({ maxReconnects, reconnectDelayMs: 0 }).next(), { code: "realtime_stream_ended" });
    assert.equal(calls, maxReconnects + 1);
  }
});

test("record event streams that ran their normal lifetime keep the reconnect budget", async (t) => {
  let now = 1_000_000;
  t.mock.method(Date, "now", () => now);
  const controller = new AbortController();
  let calls = 0;
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => {
    calls += 1;
    if (calls > 6) controller.abort();
    return new Response(new ReadableStream({ pull(stream) { now += 30 * 60_000; stream.close(); } }, { highWaterMark: 0 }));
  } });
  const result = await client.records("notes").events({ maxReconnects: 1, reconnectDelayMs: 0, signal: controller.signal }).next();
  assert.equal(result.done, true);
  assert.equal(calls, 7);
});

test("record event cursor checkpoints renew the reconnect budget", async () => {
  const controller = new AbortController();
  let calls = 0;
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => {
    calls += 1;
    if (calls > 4) controller.abort();
    return new Response(`id: ${calls}\nevent: cursor\ndata: {}\n\n`);
  } });
  const result = await client.records("notes").events({ maxReconnects: 1, reconnectDelayMs: 0, signal: controller.signal }).next();
  assert.equal(result.done, true);
  assert.equal(calls, 5);
});

test("record event reconnect policies reject invalid values before connecting", async () => {
  let calls = 0;
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => { calls += 1; return new Response(""); } });
  for (const options of [
    ...[NaN, Infinity, -1, 0.5].map((maxReconnects) => ({ maxReconnects })),
    ...[NaN, Infinity, -1].map((reconnectDelayMs) => ({ reconnectDelayMs })),
  ]) {
    await assert.rejects(client.records("notes").events(options).next(), { code: "invalid_reconnect_options" });
  }
  assert.equal(calls, 0);
});

test("record event terminal HTTP errors do not reconnect", async () => {
  for (const [status, code] of [[400, "request_failed"], [401, "request_failed"], [403, "request_failed"], [410, "request_failed"], [500, "cursor_expired"]]) {
    let calls = 0;
    const client = new PgBaseClient("http://pgbase.test", { fetch: async () => {
      calls += 1;
      return Response.json({ error: { code } }, { status });
    } });
    await assert.rejects(client.records("notes").events({ maxReconnects: 3, reconnectDelayMs: 0 }).next(), { status, code });
    assert.equal(calls, 1);
  }
});

test("empty record IDs never request the collection list", async () => {
  const paths = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url) => {
    paths.push(new URL(url).pathname);
    return Response.json({ error: { code: "not_found" } }, { status: 404 });
  } });
  const records = client.records("notes");
  for (const read of [() => records.get(""), () => records.getJSON("")]) await assert.rejects(read(), { code: "not_found" });
  assert.deepEqual(paths, ["/api/v1/user/collections/notes/records/", "/api/v1/user/collections/notes/records/"]);
});

test("stale auth revocation responses preserve a newer saved session", async () => {
  const actions = [
    (client) => client.logout(),
    (client) => client.realm("members").logout(),
    (client) => client.changePassword("old", "new"),
    (client) => client.confirmEmailChange("confirmation"),
  ];
  for (const action of actions) {
    for (const status of [204, 500]) {
      for (const replace of [false, true]) {
        let finish;
        const client = new PgBaseClient("http://pgbase.test", { fetch: () => new Promise((resolve) => { finish = resolve; }) });
        client.auth.save("old", { id: "old" });
        const pending = action(client);
        const settled = replace ? assert.rejects(pending, { status: 403, code: "session_changed" })
          : status === 500 ? assert.rejects(pending, { status }) : pending;
        if (replace) client.auth.save("new", { id: "new" });
        finish(status === 204 ? new Response(null, { status }) : Response.json({ error: { code: "failed" } }, { status }));
        await settled;
        assert.equal(client.auth.token, replace ? "new" : null);
        assert.deepEqual(client.auth.record, replace ? { id: "new" } : null);
      }
    }
  }
});

test("HTTP errors keep the server request ID", async () => {
  const responses = [
    () => Response.json({ error: { code: "conflict", message: "Conflict", requestId: "envelope-id" } }, { status: 409, headers: { "X-Request-ID": "header-id" } }),
    () => new Response("upstream failure", { status: 502, headers: { "X-Request-ID": "header-id" } }),
    () => Response.json({ error: { code: "failed" } }, { status: 500 }),
  ];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => responses.shift()() });
  await assert.rejects(client.records("notes").list(), (error) => error instanceof PgBaseError && error.code === "conflict" && error.requestId === "envelope-id");
  await assert.rejects(client.records("notes").list(), (error) => error instanceof PgBaseError && error.code === "request_failed" && error.requestId === "header-id");
  await assert.rejects(client.records("notes").list(), (error) => error instanceof PgBaseError && error.requestId === undefined);

  const streams = new PgBaseClient("http://pgbase.test", { fetch: async () => Response.json({ error: { code: "denied", requestId: "stream-id" } }, { status: 403 }) });
  await assert.rejects(streams.records("notes").events().next(), (error) => error instanceof PgBaseError && error.requestId === "stream-id");

  const admin = new PgBaseAdminClient("http://pgbase.test", { fetch: async () => Response.json({ error: { code: "invalid_request", requestId: "admin-id" } }, { status: 400 }) });
  await assert.rejects(admin.resume(), (error) => error instanceof AdminAPIError && error.requestId === "admin-id");
});

test("MFA challenges keep the response metadata", async () => {
  const challenge = () => Response.json({ error: { code: "mfa_required", requestId: "mfa-id", details: { challengeToken: ["challenge"], expiresAt: ["later"] } } }, { status: 401, headers: { ETag: '"pgb1.mfa"', "Retry-After": "3" } });
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => challenge() });
  for (const login of [() => client.login("a@example.test", "secret"), () => client.realm("members").login("a@example.test", "secret"), () => client.completeOTP("otp", "123456"), () => client.realm("members").completeOTP("otp", "123456")]) {
    await assert.rejects(login(), (error) => error instanceof MFAChallengeError &&
      error.challenge.challengeToken === "challenge" && error.requestId === "mfa-id" && error.etag === '"pgb1.mfa"' && error.retryAfter === "3");
  }
});

test("public record scope uses the anonymous routes without the bearer", async () => {
  const calls = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url, init) => {
    calls.push({ method: init.method ?? "GET", url: new URL(url), authorization: init.headers.get("Authorization"), body: init.body });
    if (init.method === "DELETE") return new Response(null, { status: 204 });
    if (new URL(url).pathname.endsWith("/batch")) return Response.json({ results: [] });
    return Response.json(new URL(url).pathname.endsWith("/records") && !init.method ? { items: [] } : { id: "p1" }, { headers: { ETag: '"pgb1.e"' } });
  } });
  client.auth.save("user-token", { id: "user" });
  const posts = client.records("posts", { scope: "public" });
  assert.equal(posts.scope, "public");
  await posts.list({ filter: "published = true" });
  await posts.get("p1", { expand: "author" });
  await posts.create({ title: "hello" }, "idempotency-key-0001");
  await posts.update("p1", { title: "again" }, '"pgb1.e"');
  await posts.remove("p1", '"pgb1.e"');
  await client.batch([], { scope: "public" });
  await client.batchRequests([], { scope: "public", fields: "id" });
  await client.batchMultipart(
    [{ method: "POST", url: "/api/v1/collections/posts/records", body: { cover: { $file: "cover" } } }],
    { cover: { blob: new Blob(["x"], { type: "text/plain" }), filename: "cover.txt" } },
    { scope: "public" },
  );
  assert.deepEqual(calls.map(({ method, url }) => `${method} ${url.pathname}`), [
    "GET /api/v1/public/collections/posts/records",
    "GET /api/v1/public/collections/posts/records/p1",
    "POST /api/v1/public/collections/posts/records",
    "PATCH /api/v1/public/collections/posts/records/p1",
    "DELETE /api/v1/public/collections/posts/records/p1",
    "POST /api/v1/public/collections/batch",
    "POST /api/v1/public/collections/batch",
    "POST /api/v1/public/collections/batch",
  ]);
  assert.deepEqual(calls.map(({ authorization }) => authorization), Array(8).fill(null));
  assert.deepEqual([...calls.at(-1).body.keys()], ["requests", "cover"]);
  assert.equal(calls[1].url.searchParams.get("expand"), "author");

  // The default scope and an explicit user scope keep the user routes and bearer.
  calls.length = 0;
  await client.records("posts").list();
  await client.records("posts", { scope: "user" }).get("p1");
  await client.batch([]);
  await client.batchMultipart([], {}, new AbortController().signal);
  assert.deepEqual(calls.map(({ url }) => url.pathname), ["/api/v1/user/collections/posts/records", "/api/v1/user/collections/posts/records/p1", "/api/v1/user/collections/batch", "/api/v1/user/collections/batch"]);
  assert.deepEqual(calls.map(({ authorization }) => authorization), Array(4).fill("Bearer user-token"));

  await assert.rejects(posts.events().next(), { code: "unsupported_record_scope" });
  assert.throws(() => client.records("posts", { scope: "service" }), { code: "invalid_record_scope" });
});

test("OAuth unlink, avatar and job run history reach their routes", async () => {
  const calls = [];
  const fetch = async (url, init) => {
    calls.push({ method: init.method ?? "GET", url: String(url), authorization: init.headers.get("Authorization") });
    if (String(url).endsWith("/avatar")) return new Response(new Uint8Array([137, 80, 78, 71]), { headers: { "Content-Type": "image/png" } });
    if (String(url).includes("/runs")) return Response.json({ items: [{ id: 7, status: "succeeded", attempt: 1, startedAt: "now" }], retention: { maximumRuns: 100, maximumAgeSeconds: 60 } });
    return new Response(null, { status: 204 });
  };
  const client = new PgBaseClient("http://pgbase.test", { fetch });
  client.auth.save("user-token", { id: "user" });
  const realm = client.realm("users");
  await realm.oauthUnlink("google/workspace");
  const avatar = await realm.avatar();
  assert.equal(avatar.type, "image/png");
  assert.deepEqual([...new Uint8Array(await avatar.arrayBuffer())], [137, 80, 78, 71]);
  const admin = new PgBaseAdminClient("http://pgbase.test", { fetch });
  const page = await admin.jobRuns("job/1", { cursor: "next", limit: 5 });
  assert.equal(page.items[0].status, "succeeded");
  await admin.jobRuns("job-2");
  assert.deepEqual(calls.map(({ method, url }) => `${method} ${url}`), [
    "DELETE http://pgbase.test/api/v1/auth/oauth/providers/google%2Fworkspace",
    "GET http://pgbase.test/api/v1/auth/avatar",
    "GET http://pgbase.test/api/admin/jobs/job%2F1/runs?limit=5&cursor=next",
    "GET http://pgbase.test/api/admin/jobs/job-2/runs",
  ]);
  assert.equal(calls[0].authorization, "Bearer user-token");
  assert.equal(calls[1].authorization, "Bearer user-token");
});

test("a pre-cancelled file upload never reads the blob", async () => {
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => assert.fail("unexpected upload") });
  const file = new Blob(["data"], { type: "text/plain" });
  file.arrayBuffer = () => assert.fail("unexpected file read");
  const reason = new Error("cancelled before reading");
  await assert.rejects(client.files("notes", "one").upload("attachment", file, "data.txt", AbortSignal.abort(reason)),
    (error) => error === reason);
});

for (const step of ["blob read", "digest"]) {
  test(`cancelling a file upload does not wait for a pending ${step}`, async (t) => {
    let entered, release, calls = 0;
    const started = new Promise((resolve) => { entered = resolve; });
    const hold = () => new Promise((resolve) => { release = resolve; entered(); });
    const client = new PgBaseClient("http://pgbase.test", { fetch: async () => {
      calls++;
      return Response.json({ id: "unexpected" });
    } });
    const controller = new AbortController();
    const file = new Blob(["data"], { type: "text/plain" });
    if (step === "blob read") file.arrayBuffer = hold;
    const digest = t.mock.method(crypto.subtle, "digest", step === "digest" ? hold : async () => new ArrayBuffer(32));
    const pending = client.files("notes", "one").upload("attachment", file, "data.txt", controller.signal);
    await Promise.race([started, pending]);
    const reason = new Error(`cancelled during ${step}`);
    controller.abort(reason);
    const outcome = await Promise.race([pending.catch((error) => error), new Promise((resolve) => setImmediate(resolve))]);
    release(new ArrayBuffer(step === "blob read" ? 4 : 32));
    assert.equal(outcome, reason);
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(digest.mock.callCount(), step === "digest" ? 1 : 0);
    assert.equal(calls, 0);
    assert.equal(getEventListeners(controller.signal, "abort").length, 0);
  });
}

test("file upload releases preparation listeners before handing the signal to fetch", async () => {
  const controller = new AbortController();
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url, init) => {
    assert.equal(init.signal, controller.signal);
    assert.equal(getEventListeners(init.signal, "abort").length, 0);
    assert.equal(url.pathname, "/api/v1/user/collections/notes/records/CaseSensitive01/files/attachment");
    assert.equal(init.body.get("file").name, "표지 1.txt");
    assert.equal(init.body.get("file").type, "text/plain");
    assert.equal(init.headers.get("X-PgBase-File-Size"), "3");
    assert.equal(init.headers.get("X-PgBase-File-SHA256"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
    return Response.json({ id: "file" });
  } });
  client.auth.save("user-token", { id: "user" });
  const file = new Blob(["abc"], { type: "text/plain" });
  const uploaded = await client.files("notes", "CaseSensitive01").upload("attachment", file, "표지 1.txt", controller.signal);
  assert.equal(uploaded.id, "file");
});

test("single and batch uploads put only the client filename in FormData", async () => {
  const parts = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url, init) => {
    const batch = url.pathname.endsWith("/batch");
    parts.push(init.body.get(batch ? "document" : "file"));
    return Response.json(batch ? { results: [] } : { id: "file" });
  } });
  client.auth.save("user-token", { id: "user" });
  const blob = new Blob(["abc"], { type: "text/plain" });
  const requests = [{ method: "POST", url: "/api/v1/collections/notes/records", body: { attachment: { $file: "document" } } }];
  for (const [filename, expected] of [
    ["C:\\fakepath\\(final).txt", "(final).txt"],
    ["\\\\server\\share\\한글 보고서.txt", "한글 보고서.txt"],
    ["C:\\자료/하위\\원본.txt", "원본.txt"],
    ["C:\\자료/검토본.txt", "검토본.txt"],
    ["/tmp/공유 파일.txt", "공유 파일.txt"],
    ["표 50% +.txt", "표 50% +.txt"],
  ]) {
    parts.length = 0;
    await client.files("notes", "CaseSensitive01").upload("attachment", blob, filename);
    await client.batchMultipart(requests, { document: { blob, filename } });
    assert.deepEqual(parts.map((part) => part.name), [expected, expected]);
    assert.deepEqual(parts.map((part) => part.type), ["text/plain", "text/plain"]);
  }
});

test("empty upload basenames fail before reading the blob or sending a request", async () => {
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => assert.fail("unexpected upload") });
  const blob = new Blob(["abc"], { type: "text/plain" });
  blob.arrayBuffer = () => assert.fail("unexpected file read");
  const requests = [{ method: "POST", url: "/api/v1/collections/notes/records", body: { attachment: { $file: "document" } } }];
  for (const filename of ["", "C:\\folder\\", "/folder/"]) {
    await assert.rejects(client.files("notes", "CaseSensitive01").upload("attachment", blob, filename),
      { status: 0, code: "invalid_file" });
    assert.throws(() => client.batchMultipart(requests, { document: { blob, filename } }),
      { status: 0, code: "invalid_batch_file" });
  }
});

test("file downloads send the bearer and return the bytes", async () => {
  const calls = [];
  let busy = false;
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url, init) => {
    calls.push({ url: new URL(url), headers: init.headers });
    if (busy) return Response.json({ error: { code: "file_busy", requestId: "busy" } }, { status: 503, headers: { "Retry-After": "2" } });
    return new Response(new Uint8Array([1, 2, 255]), { headers: { "Content-Type": "image/png" } });
  } });
  client.auth.save("user-token", { id: "user" });
  const files = client.files("notes", "note-1");
  const original = await files.download("file/1", "download-token");
  assert.equal(original.type, "image/png");
  assert.deepEqual([...new Uint8Array(await original.arrayBuffer())], [1, 2, 255]);
  assert.equal(calls[0].url.pathname, "/api/v1/user/files/file%2F1");
  assert.equal(calls[0].url.searchParams.get("token"), "download-token");
  assert.equal(calls[0].url.searchParams.has("variant"), false);
  assert.equal(calls[0].headers.get("Authorization"), "Bearer user-token");
  // Identical concurrent downloads stay independent.
  const both = await Promise.all([files.download("file/1", "t", "thumb"), files.download("file/1", "t", "thumb")]);
  assert.equal(both.length, 2);
  assert.equal(calls[1].url.searchParams.get("variant"), "thumb");
  busy = true;
  await assert.rejects(files.download("file/1", "t"), (error) => error instanceof PgBaseError && error.status === 503 && error.code === "file_busy" && error.retryAfter === "2" && error.requestId === "busy");

  let release;
  const held = new PgBaseClient("http://pgbase.test", { fetch: () => new Promise((resolve) => { release = () => resolve(new Response(new Uint8Array([1]))); }) });
  held.auth.save("old", { id: "old" });
  const pending = held.files("notes", "note-1").download("file", "t");
  held.auth.save("new", { id: "new" });
  release();
  await assert.rejects(pending, { status: 403, code: "session_changed" });
});

test("rejected password and email changes keep the local session", async () => {
  const actions = [
    (client) => client.changePassword("wrong", "new"),
    (client) => client.confirmEmailChange("expired"),
  ];
  for (const action of actions) {
    for (const status of [400, 401, 403, 409, 429]) {
      const client = new PgBaseClient("http://pgbase.test", { fetch: async () => Response.json({ error: { code: "rejected" } }, { status }) });
      client.auth.save("kept", { id: "user" });
      await assert.rejects(action(client), { status, code: "rejected" });
      assert.equal(client.auth.token, "kept");
      assert.deepEqual(client.auth.record, { id: "user" });
    }
    for (const failure of [() => Response.json({ error: { code: "failed" } }, { status: 503 }), () => { throw new TypeError("network"); }]) {
      const client = new PgBaseClient("http://pgbase.test", { fetch: async () => failure() });
      client.auth.save("uncertain", { id: "user" });
      await assert.rejects(action(client));
      assert.equal(client.auth.token, null);
    }
  }
  for (const status of [400, 401]) {
    const client = new PgBaseClient("http://pgbase.test", { fetch: async () => Response.json({ error: { code: "rejected" } }, { status }) });
    client.auth.save("stale", { id: "user" });
    await assert.rejects(client.logout(), { status });
    assert.equal(client.auth.token, null);
  }
});

test("OAuth cancelled while opening never starts the callback adapter", async () => {
  const controller = new AbortController();
  let callbacks = 0;
  let closed = false;
  const client = new PgBaseClient("http://pgbase.test", { fetch: async () => Response.json({ authorizationUrl: "https://provider.test/auth?state=expected", expiresAt: "later" }) });
  await assert.rejects(client.realm("members").oauthWithBrowser("provider", "https://app.test/callback", {
    open() { controller.abort(); },
    waitForCallback() { callbacks += 1; return Promise.reject(new Error("adapter aborted")); },
    close() { closed = true; },
  }, controller.signal), { name: "AbortError" });
  assert.equal(callbacks, 0);
  assert.equal(closed, true);
});

test("OAuth removes cancellation listeners after a callback completes", async () => {
  const controller = new AbortController();
  const signal = controller.signal;
  let listeners = 0;
  const add = signal.addEventListener.bind(signal);
  const remove = signal.removeEventListener.bind(signal);
  signal.addEventListener = (...args) => { listeners += 1; add(...args); };
  signal.removeEventListener = (...args) => { listeners -= 1; remove(...args); };
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (url) => Response.json(new URL(url).pathname.endsWith("/start")
    ? { authorizationUrl: "https://provider.test/auth?state=expected", expiresAt: "later" }
    : { token: "session", user: { id: "one" } }) });
  await client.realm("members").oauthWithBrowser("provider", "https://app.test/callback", {
    open() {}, waitForCallback: async () => "https://app.test/callback?state=expected&code=code",
  }, signal);
  assert.equal(listeners, 0);
});


test("public requests validate the origin before fetch and retain Retry-After", async () => {
  let calls = 0;
  const client = new PgBaseClient("https://pgbase.test", { fetch: async () => {
    calls++;
    return Response.json({ error: { code: "rate_limited" } }, { status: 429, headers: { "Retry-After": "7" } });
  } });
  await assert.rejects(client.send("https://unrelated.test/status"), { code: "invalid_path" });
  assert.equal(calls, 0);
  await assert.rejects(client.send("/status"), { code: "rate_limited", retryAfter: "7" });
  assert.equal(calls, 1);
});
