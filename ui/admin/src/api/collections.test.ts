import { expectTypeOf, it } from "vitest";
import type { UpdateCollectionChange } from "./collections";

it("distinguishes replacing all fields, renaming a collection and changing a view", () => {
  type Update = { operation: "update"; name: string };
  expectTypeOf<Update>().not.toExtend<UpdateCollectionChange>();
  expectTypeOf<Update & { fields: [] }>().toExtend<UpdateCollectionChange>();
  expectTypeOf<Update & { collectionId: string }>().toExtend<UpdateCollectionChange>();
  expectTypeOf<Update & { viewQuery: string }>().toExtend<UpdateCollectionChange>();
  expectTypeOf<Update & { viewQuery: string; fields: [] }>().not.toExtend<UpdateCollectionChange>();
  expectTypeOf<Update & { viewQuery: string; indexes: [] }>().not.toExtend<UpdateCollectionChange>();
});
