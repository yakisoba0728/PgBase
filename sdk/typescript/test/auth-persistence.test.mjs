import assert from "node:assert/strict";
import { test } from "node:test";
import * as sdk from "../dist/index.js";

test("opt-in browser auth storage restores the token and record together and clears both", () => {
  const entries = new Map();
  const storage = { getItem: (key) => entries.get(key) ?? null, setItem: (key, value) => entries.set(key, value), removeItem: (key) => entries.delete(key) };
  const first = new sdk.AuthStore(sdk.browserAuthStorage(storage));
  first.save("opaque-session", { id: "CaseSensitive01", email: "member@example.test", verified: true });
  const restored = new sdk.AuthStore(sdk.browserAuthStorage(storage));
  assert.equal(restored.token, "opaque-session");
  assert.deepEqual(restored.record, { id: "CaseSensitive01", email: "member@example.test", verified: true });
  assert.equal(restored.isValid, true);
  restored.clear();
  const cleared = new sdk.AuthStore(sdk.browserAuthStorage(storage));
  assert.equal(cleared.token, null);
  assert.equal(cleared.record, null);
});

test("legacy TokenStorage and browserTokenStorage still persist only the opaque token", () => {
  let value = "legacy-token";
  const storage = { get: () => value, set: (token) => { value = token; }, clear: () => { value = null; } };
  const auth = new sdk.AuthStore(storage);
  assert.equal(auth.token, "legacy-token");
  auth.save("replacement-token", { id: "one" });
  assert.equal(value, "replacement-token");
  assert.equal(new sdk.AuthStore(storage).record, null);
  const browser = { getItem: () => value, setItem: (_key, token) => { value = token; }, removeItem: () => { value = null; } };
  new sdk.AuthStore(sdk.browserTokenStorage(browser)).save("browser-token", { id: "two" });
  assert.equal(value, "browser-token");
  auth.clear();
  assert.equal(value, null);
});

test("state storage snapshots restored data and ignores corrupt browser state", () => {
  const state = { token: "session", record: { id: "one", metadata: { visible: true } } };
  const auth = new sdk.AuthStore({ read: () => state, write: () => {}, clear: () => {} });
  state.record.metadata.visible = false;
  assert.equal(auth.record.metadata.visible, true);
  for (const value of ['not-json', '{"token":123,"record":null}', '{"token":"session","record":[]}']) {
    const storage = { getItem: () => value, setItem: () => {}, removeItem: () => {} };
    const restored = new sdk.AuthStore(sdk.browserAuthStorage(storage));
    assert.equal(restored.token, null);
    assert.equal(restored.record, null);
  }
});

test("storage failures still notify active auth consumers while propagating persistence errors", () => {
  const failure = new Error("storage unavailable");
  for (const storage of [
    { get: () => "old", set() { throw failure; }, clear() { throw failure; } },
    { read: () => ({ token: "old", record: null }), write() { throw failure; }, clear() { throw failure; } },
  ]) {
    const auth = new sdk.AuthStore(storage);
    const generations = [];
    auth._onChange((generation) => generations.push(generation));
    assert.throws(() => auth.save("new"), (error) => error === failure);
    assert.equal(auth.token, "new");
    assert.throws(() => auth.clear(), (error) => error === failure);
    assert.equal(auth.token, null);
    assert.deepEqual(generations, [1, 2]);
  }
});

function sharedStorage() {
  const entries = new Map();
  return { getItem: (key) => entries.get(key) ?? null, setItem: (key, value) => entries.set(key, value), removeItem: (key) => entries.delete(key) };
}
function storageEvent(storageArea, key) {
  return Object.assign(new Event("storage"), { storageArea, key });
}

test("browser auth storage adopts a session another tab saved", async () => {
  const storage = sharedStorage();
  const tabA = new EventTarget();
  const tabB = new EventTarget();
  const a = new sdk.AuthStore(sdk.browserAuthStorage(storage, undefined, tabA));
  a.save("T1", { id: "user" });
  let release;
  const b = new sdk.AuthStore(sdk.browserAuthStorage(storage, undefined, tabB));
  const client = new sdk.PgBaseClient("http://pgbase.test", { auth: b, fetch: () => new Promise((resolve) => { release = () => resolve(Response.json({ items: [] })); }) });
  const generations = [];
  b._onChange((generation) => generations.push(generation));
  const pending = client.records("notes").list();
  // Tab A rotates the single-use token; the browser tells tab B.
  a.save("T2", { id: "user", email: "rotated@example.test" });
  tabB.dispatchEvent(storageEvent(storage, "pgbase.user.auth"));
  assert.equal(b.token, "T2");
  assert.deepEqual(b.record, { id: "user", email: "rotated@example.test" });
  assert.deepEqual(generations, [1]);
  release();
  await assert.rejects(pending, { status: 403, code: "session_changed" });
  // Repeated or unrelated events change nothing.
  tabB.dispatchEvent(storageEvent(storage, "pgbase.user.auth"));
  tabB.dispatchEvent(storageEvent(storage, "other.key"));
  tabB.dispatchEvent(storageEvent(sharedStorage(), "pgbase.user.auth"));
  assert.deepEqual(generations, [1]);
  // A logout in tab A signs tab B out too.
  a.clear();
  tabB.dispatchEvent(storageEvent(storage, null));
  assert.equal(b.token, null);
  assert.deepEqual(generations, [1, 2]);
  b.dispose();
  a.save("T3", { id: "user" });
  tabB.dispatchEvent(storageEvent(storage, "pgbase.user.auth"));
  assert.equal(b.token, null);
});

test("a stale tab's logout does not remove a newer session another tab stored", () => {
  for (const [make, key] of [[sdk.browserAuthStorage, "pgbase.user.auth"], [sdk.browserTokenStorage, "pgbase.user.token"]]) {
    const storage = sharedStorage();
    const a = new sdk.AuthStore(make(storage, undefined, new EventTarget()));
    a.save("T1", { id: "user" });
    const b = new sdk.AuthStore(make(storage, undefined, new EventTarget()));
    a.save("T2", { id: "user" });
    // Tab B has not seen the storage event yet when it signs out.
    b.clear();
    assert.equal(b.token, null);
    assert.notEqual(storage.getItem(key), null, `${key} keeps tab A's session`);
    assert.equal(new sdk.AuthStore(make(storage, undefined, new EventTarget())).token, "T2");
    // Its own session is still removed.
    a.clear();
    assert.equal(storage.getItem(key), null);
  }
});

test("logout removes a stored session this tab replaced without writing it", () => {
  for (const [make, key] of [[sdk.browserAuthStorage, "pgbase.user.auth"], [sdk.browserTokenStorage, "pgbase.user.token"]]) {
    const storage = sharedStorage();
    const auth = new sdk.AuthStore(make(storage, undefined, new EventTarget()));
    auth.save("T_old", { id: "A" });
    // A cookie-loaded session never reaches storage.
    const source = new sdk.AuthStore();
    source.save("T_new", { id: "B" });
    auth.loadFromCookie(source.exportToCookie());
    assert.equal(auth.token, "T_new");
    auth.clear();
    assert.equal(storage.getItem(key), null, `${key} drops the replaced session`);
    assert.equal(new sdk.AuthStore(make(storage, undefined, new EventTarget())).token, null);
  }
});

test("logout removes the stored session a failed write left behind", () => {
  for (const [make, key] of [[sdk.browserAuthStorage, "pgbase.user.auth"], [sdk.browserTokenStorage, "pgbase.user.token"]]) {
    const base = sharedStorage();
    const failure = new Error("quota exceeded");
    let failing = false;
    const storage = { ...base, setItem: (k, v) => { if (failing) throw failure; base.setItem(k, v); } };
    const auth = new sdk.AuthStore(make(storage, undefined, new EventTarget()));
    auth.save("T1", { id: "user" });
    failing = true;
    assert.throws(() => auth.save("T2", { id: "user" }), (error) => error === failure);
    failing = false;
    assert.notEqual(storage.getItem(key), null);
    auth.clear();
    assert.equal(storage.getItem(key), null, `${key} drops the stale session`);
    assert.equal(new sdk.AuthStore(make(storage, undefined, new EventTarget())).token, null);
  }
});

test("browser token storage adopts another tab's token and ignores events outside a browser", () => {
  const storage = sharedStorage();
  const events = new EventTarget();
  const a = new sdk.AuthStore(sdk.browserTokenStorage(storage, undefined, new EventTarget()));
  const b = new sdk.AuthStore(sdk.browserTokenStorage(storage, undefined, events));
  a.save("T1");
  events.dispatchEvent(storageEvent(storage, "pgbase.user.token"));
  assert.equal(b.token, "T1");
  // Node has no window: the default event source is a no-op.
  const headless = new sdk.AuthStore(sdk.browserAuthStorage(storage));
  headless.dispose();
});
