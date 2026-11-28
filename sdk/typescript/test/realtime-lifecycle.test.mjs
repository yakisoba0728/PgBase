import assert from "node:assert/strict";
import { test } from "node:test";
import { PgBaseClient } from "../dist/index.js";

function fixture({ holdFirstAbort = false } = {}) {
  const connections = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (_url, init) => {
    if (init.method === "POST") return new Response(null, { status: 204 });
    return new Response(new ReadableStream({ start(controller) {
      const connection = {
        authorization: init.headers.get("Authorization"),
        close() { try { controller.close(); } catch {} },
        write(frame) { controller.enqueue(new TextEncoder().encode(frame)); },
      };
      connections.push(connection);
      if (!holdFirstAbort || connections.length > 1) init.signal.addEventListener("abort", () => connection.close(), { once: true });
      connection.write('event: PB_CONNECT\ndata: {"clientId":"session"}\n\n');
    } }));
  } });
  client.auth.save("account-A");
  return { client, connections };
}

test("a subscription waiting for an old connection cannot adopt another identity", async () => {
  const { client, connections } = fixture({ holdFirstAbort: true });
  try {
    await client.realtime.subscribe("notes/*", () => {});
    await client.realtime.unsubscribe();
    const pending = client.realtime.subscribe("notes/second", () => {});
    const rejected = assert.rejects(pending, { code: "realtime_unsubscribed" });
    client.auth.save("account-B");
    connections[0].close();
    await rejected;
    assert.equal(connections.length, 1, "obsolete subscriptions must not issue a new-account request");
  } finally {
    await client.realtime.unsubscribe();
    for (const connection of connections) connection.close();
  }
});

test("an old subscription disposer cannot stop a replacement session's listener", async () => {
  const { client, connections } = fixture();
  const received = [];
  const listener = (event) => received.push(event.record.id);
  try {
    const oldDispose = await client.realtime.subscribe("notes/*", listener);
    client.auth.save("account-B");
    await client.realtime.subscribe("notes/*", listener);
    await oldDispose();
    assert.equal(client.realtime.status.state, "connected");
    assert.equal(connections[1].authorization, "Bearer account-B");
    connections[1].write('event: notes/*\ndata: {"action":"create","record":{"id":"B-record"}}\n\n');
    await new Promise((resolve) => setImmediate(resolve));
    assert.deepEqual(received, ["B-record"]);
  } finally { await client.realtime.unsubscribe(); }
});

for (const application of [false, true]) {
  test(`an old ${application ? "application" : "collection"} listener rejection cannot enter a replacement session's status`, async () => {
    const { client, connections } = fixture();
    const statuses = [];
    const stopObserving = client.realtime.onStatus((status) => statuses.push(status));
    let rejectOld;
    let begin;
    const started = new Promise((resolve) => { begin = resolve; });
    const oldResult = new Promise((_resolve, reject) => { rejectOld = reject; });
    const listener = () => { begin(); return oldResult; };
    const subscribe = (callback) => application
      ? client.realtime.subscribeApplication("private", callback)
      : client.realtime.subscribe("notes/*", callback);
    try {
      await subscribe(listener);
      connections[0].write(application
        ? 'event: @app/cHJpdmF0ZQ\ndata: {"value":"account-A"}\n\n'
        : 'event: notes/*\ndata: {"action":"create","record":{"id":"A-record"}}\n\n');
      await started;
      client.auth.save("account-B");
      await subscribe(() => {});
      const observed = statuses.length;
      rejectOld(new Error("account-A private listener failure"));
      await new Promise((resolve) => setImmediate(resolve));
      assert.equal(client.realtime.status.state, "connected");
      assert.equal(client.realtime.status.error, undefined);
      assert.equal(statuses.length, observed, "obsolete callbacks must not notify replacement observers");
    } finally { stopObserving(); await client.realtime.unsubscribe(); }
  });
}

test("the replay cursor is kept for a token refresh and dropped for another principal", async () => {
  const lastEventIds = [];
  const connections = [];
  const client = new PgBaseClient("http://pgbase.test", { fetch: async (_url, init) => {
    if (init.method === "POST") return new Response(null, { status: 204 });
    lastEventIds.push(init.headers.get("Last-Event-ID"));
    return new Response(new ReadableStream({ start(controller) {
      const write = (frame) => controller.enqueue(new TextEncoder().encode(frame));
      connections.push({ write });
      init.signal.addEventListener("abort", () => { try { controller.close(); } catch {} }, { once: true });
      write('event: PB_CONNECT\ndata: {"clientId":"session"}\n\n');
    } }));
  } });
  const tick = () => new Promise((resolve) => setTimeout(resolve, 0));
  const receive = async (id) => {
    connections.at(-1).write(`id: ${id}\nevent: notes/*\ndata: {"action":"create","record":{"id":"r"}}\n\n`);
    for (let i = 0; i < 20 && client.realtime.status.lastEventId !== String(id); i++) await tick();
    assert.equal(client.realtime.status.lastEventId, String(id));
  };
  try {
    client.auth.save("token-A1", { id: "A" });
    await client.realtime.subscribe("notes/*", () => {});
    await receive(5);
    // Refreshing the same user's token keeps the checkpoint.
    client.auth.save("token-A2", { id: "A" });
    await client.realtime.subscribe("notes/*", () => {});
    await receive(6);
    // Another user starts without it.
    client.auth.save("token-B", { id: "B" });
    await client.realtime.subscribe("notes/*", () => {});
    await receive(7);
    // So does a guest, even when the stream stopped before the logout.
    await client.realtime.unsubscribe();
    client.auth.clear();
    await client.realtime.subscribe("notes/*", () => {});
    await receive(8);
    // An unchanged guest keeps its own checkpoint across resubscribe.
    await client.realtime.unsubscribe();
    await client.realtime.subscribe("notes/*", () => {});
    // A token without a user record identifies itself.
    client.auth.save("token-C");
    await client.realtime.subscribe("notes/*", () => {});
    await receive(9);
    client.auth.save("token-D");
    await client.realtime.subscribe("notes/*", () => {});
    assert.deepEqual(lastEventIds, [null, "5", null, null, "8", null, null]);
  } finally { await client.realtime.unsubscribe(); }
});
