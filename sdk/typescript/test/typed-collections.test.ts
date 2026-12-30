// Type-level tests for the generated Collections map. The imported file is the
// Go generator's golden output (internal/schematypes), so a generator change
// that stops compiling against this SDK fails here.
import type { PgBaseClient, RecordData, RecordModifiers, Records } from "../src/index.js";
import type { AuthRealms, CollectionName, Collections, NotesCreate, PostsCreate, PostsRecord, PostStatsRecord2 } from "../../../internal/schematypes/testdata/kitchen_sink.js";

type Equal<A, B> = (<X>() => X extends A ? 1 : 2) extends (<X>() => X extends B ? 1 : 2) ? true : false;
function assertType<T extends true>(): void {}

declare const typed: PgBaseClient<Collections>;
declare const plain: PgBaseClient;

const posts = typed.records("posts");
assertType<Equal<typeof posts, Records<PostsRecord, PostsCreate & RecordModifiers>>>();
assertType<Equal<CollectionName, "notes" | "post__stats" | "post_stats" | "posts" | "users">>();

// A typed client is still an ordinary client.
const widened: PgBaseClient = typed;
void widened;

// Names outside the map, and explicit record types, keep the untyped API.
const unknownCollection = typed.records("not_generated");
assertType<Equal<typeof unknownCollection, Records<RecordData>>>();
const explicit = typed.records<{ id: string; title: string }>("posts");
assertType<Equal<typeof explicit, Records<{ id: string; title: string }>>>();
const untyped = plain.records("posts");
assertType<Equal<typeof untyped, Records<RecordData>>>();
const legacy = plain.records<{ id: string; title: string }>("posts");
void legacy.create({ title: "unchanged" }, "legacy-create-0001");

export async function typedRecords(): Promise<void> {
  const post = await posts.get("id");
  const price: string = post.price;
  const editors: string[] = post.editors;
  const lon: number = post.place.lon;
  const status: "draft" | "published" | "it's $5" = post.status;
  const tags: Array<"news" | "tech"> | null = post.tags;
  const secret: string | null | undefined = post.secret;
  void [price, editors, lon, status, tags, secret];
  // @ts-expect-error numeric record values are exact decimal strings, not numbers.
  const wrongPrice: number = post.price;
  // @ts-expect-error a field that is not in the schema does not exist.
  void post.prize;
  // @ts-expect-error file fields are not part of the record body.
  void post.cover;
  void wrongPrice;

  await posts.create({ title: "Hello", price: "9.99", place: { lon: 1, lat: 2 }, author: "author-id" }, "typed-create-0001");
  await posts.create({ title: "Hi", price: "1", place: { lon: 0, lat: 0 }, author: "a", big_count: null, featured: null, published_at: null, "views+": 1 }, "typed-create-0002");
  // Non-required editor, geoPoint and multiple relation fields may
  // be omitted, but the server rejects null for them with 422.
  await posts.create({ title: "Hi", price: "1", place: { lon: 0, lat: 0 }, author: "a", body: "<p>x</p>", venue: { lon: 1, lat: 1 }, tags: ["news"], editors: [] }, "typed-create-0009");
  // @ts-expect-error editor input rejects null (type_mismatch).
  await posts.create({ title: "Hi", price: "1", place: { lon: 0, lat: 0 }, author: "a", body: null }, "typed-create-0010");
  // @ts-expect-error geoPoint input rejects null (type_mismatch).
  await posts.create({ title: "Hi", price: "1", place: { lon: 0, lat: 0 }, author: "a", venue: null }, "typed-create-0011");
  // Explicit null clears an optional multi-select, even when it has a default.
  await posts.create({ title: "Hi", price: "1", place: { lon: 0, lat: 0 }, author: "a", tags: null }, "typed-create-0012");
  // @ts-expect-error multiple relation input rejects null (relation_invalid_value).
  await posts.create({ title: "Hi", price: "1", place: { lon: 0, lat: 0 }, author: "a", editors: null }, "typed-create-0013");
  // @ts-expect-error price is required on create.
  await posts.create({ title: "Hello", place: { lon: 1, lat: 2 }, author: "author-id" }, "typed-create-0003");
  // @ts-expect-error bigint input is a decimal string.
  await posts.create({ title: "Hello", price: "1", place: { lon: 1, lat: 2 }, author: "a", big_count: 5 }, "typed-create-0004");
  // @ts-expect-error autodate fields are set by the server.
  await posts.create({ title: "Hello", price: "1", place: { lon: 1, lat: 2 }, author: "a", touched: "2026-01-01T00:00:00Z" }, "typed-create-0005");
  // @ts-expect-error a UUID-ID collection does not accept an explicit ID.
  await posts.create({ id: "x", title: "Hello", price: "1", place: { lon: 1, lat: 2 }, author: "a" }, "typed-create-0006");
  const textID: NotesCreate = { id: "CaseSensitive01", text: "an exact text ID" };
  await typed.records("notes").create(textID, "typed-create-0007");
  await posts.update("id", { price: "10.00" }, "\"etag\"");
  const visibleAuthor: string | null = post.author;
  void visibleAuthor;
  await posts.updateWithETag("id", { author: "author", external_id: null, "views+": 1 }, "\"etag\"");
  // @ts-expect-error a required relation can be hidden on read but cannot be cleared.
  await posts.update("id", { author: null }, "\"etag\"");
  // @ts-expect-error the ETag variant has the same write contract.
  await posts.updateWithETag("id", { author: null }, "\"etag\"");
  // @ts-expect-error generated fields cannot be updated.
  await posts.update("id", { touched: "2026-01-01T00:00:00Z" }, "\"etag\"");
  // @ts-expect-error a text identity can be set on create only.
  await typed.records("notes").update("id", { id: "new-id" }, "\"etag\"");
  const part = { blob: new Blob(["file"], { type: "text/plain" }), filename: "cover.txt" };
  await typed.batchMultipart<PostsRecord>([
    { method: "PATCH", url: "/api/v1/user/collections/posts/records/id", body: { title: "new", cover: { $file: "cover" } } },
  ], { cover: part });
  // @ts-expect-error JSON requests cannot reference multipart file parts.
  await typed.batchRequests<PostsRecord>([{ method: "PATCH", url: "/posts/id", body: { cover: { $file: "cover" } } }]);

  const stats = typed.records("post_stats");
  assertType<Equal<typeof stats, Records<PostStatsRecord2, never>>>();
  const page = await stats.list();
  const total: string | null | undefined = page.items[0]?.total;
  void total;
  // @ts-expect-error a view has no create input.
  await stats.create({}, "typed-create-0008");
  // @ts-expect-error a view cannot be updated either.
  await stats.update("id", {}, "\"etag\"");

  const profile = await typed.realm("members").profile<AuthRealms["members"]["profile"]>();
  const displayName: string = profile.display_name;
  const karma: number | undefined = profile.karma;
  void [displayName, karma];
  // @ts-expect-error password profile attributes are never returned.
  void profile.pin;
}

export async function projectedRecords(fields: string, options: { fields?: string }) {
  const page = await posts.list({ fields: "id" });
  assertType<Equal<typeof page.items[number], Pick<PostsRecord, "id">>>();
  // @ts-expect-error Only id was requested.
  page.items[0].title.toUpperCase();
  const numbered = await posts.getList(1, 30, { fields: "title,price" });
  assertType<Equal<typeof numbered.items[number], Pick<PostsRecord, "title" | "price">>>();
  const record = await posts.get("id", { fields: "title" });
  assertType<Equal<typeof record, Pick<PostsRecord, "title">>>();
  const result = await posts.getWithETag("id", { fields: "id" });
  // @ts-expect-error ETag metadata does not add other record fields.
  void result.record.title;
  const dynamic = await posts.get("id", { fields });
  assertType<Equal<typeof dynamic, Partial<PostsRecord>>>();
  const optional = await posts.list(options);
  assertType<Equal<typeof optional.items[number], Partial<PostsRecord>>>();
  const full = await posts.list({ limit: 10 });
  assertType<Equal<typeof full.items[number], PostsRecord>>();
  const created = await posts.create({ title: "a", price: "1", place: { lon: 0, lat: 0 }, author: "a" }, "projected-create-01", { fields: "id" });
  // @ts-expect-error A projected create returns only id.
  void created.title;
  const updated = await posts.updateWithETag("id", { title: "b" }, '"etag"', { fields: "title" });
  if (!updated.enrichmentFailed) {
    // @ts-expect-error The projected update omits price.
    void updated.record.price;
  }
  const batch = await typed.batch<PostsRecord>([], { fields: "id" });
  assertType<Equal<typeof batch.results[number]["record"], Partial<PostsRecord> | undefined>>();
  const requests = await typed.batchRequests<PostsRecord>([], { fields: "id" });
  assertType<Equal<typeof requests.results[number]["body"], Partial<PostsRecord> | undefined>>();
  for await (const item of typed.iterate<PostsRecord>("posts", { fields: "id" })) {
    // @ts-expect-error Iteration cannot assume a full response.
    item.title.toUpperCase();
  }
}
