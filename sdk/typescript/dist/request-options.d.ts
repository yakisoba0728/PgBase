import type { Query, RecordGetOptions } from "./types.js";
export type ProjectionOptions<Q, F extends string> = Omit<Q, "fields"> & {
    fields?: F;
};
type FieldNames<F extends string, Keys extends string = never> = F extends `${infer First},${infer Rest}` ? FieldNames<Rest, Keys | First> : Keys | F;
export type Projected<T, F extends string> = F extends "" | "*" ? T : string extends F ? Partial<T> : FieldNames<F> extends keyof T ? Pick<T, FieldNames<F>> : Partial<T>;
export declare function requestOptions<T extends RecordGetOptions = RecordGetOptions>(optionsOrSignal?: T | AbortSignal, signal?: AbortSignal): [T | undefined, AbortSignal | undefined];
export declare function withFields(path: string, query?: Pick<Query, "fields">): string;
export declare function withRecordOptions(path: string, options?: RecordGetOptions): string;
export {};
