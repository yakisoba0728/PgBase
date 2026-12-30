import type { Query, RecordGetOptions } from "./types.js";

// Simple field lists preserve the selected keys and their original optionality.
// Dynamic lists, nested paths and modifiers cannot promise a complete record.
export type ProjectionOptions<Q, F extends string> = Omit<Q, "fields"> & { fields?: F };
type FieldNames<F extends string, Keys extends string = never> =
  F extends `${infer First},${infer Rest}` ? FieldNames<Rest, Keys | First> : Keys | F;
export type Projected<T, F extends string> =
  F extends "" | "*" ? T :
  string extends F ? Partial<T> :
  FieldNames<F> extends keyof T ? Pick<T, FieldNames<F>> : Partial<T>;

// The signal-only form predates the options argument on single-record calls.
export function requestOptions<T extends RecordGetOptions = RecordGetOptions>(
  optionsOrSignal?: T | AbortSignal,
  signal?: AbortSignal,
): [T | undefined, AbortSignal | undefined] {
  if (optionsOrSignal && "aborted" in optionsOrSignal) return [undefined, optionsOrSignal];
  return [optionsOrSignal as T | undefined, signal];
}

export function withFields(path: string, query?: Pick<Query, "fields">): string {
  return query?.fields === undefined ? path : `${path}?fields=${encodeURIComponent(query.fields)}`;
}

export function withRecordOptions(path: string, options?: RecordGetOptions): string {
  const params = new URLSearchParams();
  if (options?.expand !== undefined) params.set("expand", options.expand);
  if (options?.fields !== undefined) params.set("fields", options.fields);
  return params.size ? `${path}?${params}` : path;
}
