import type { PgBaseClient } from "./index.js";
import { type FileInfo } from "./types.js";
export declare class Files {
    private readonly client;
    private readonly collection;
    private readonly recordID;
    constructor(client: PgBaseClient, collection: string, recordID: string);
    list(field: string, signal?: AbortSignal): Promise<{
        items: FileInfo[];
    }>;
    upload(field: string, file: Blob, filename: string, signal?: AbortSignal): Promise<FileInfo>;
    delete(fileID: string, signal?: AbortSignal): Promise<void>;
    mintDownloadToken(fileID: string, variant?: string, signal?: AbortSignal): Promise<{
        token: string;
    }>;
    /**
     * Fetches a protected file's bytes with the current bearer and a token from
     * `mintDownloadToken`. Show it with `URL.createObjectURL(blob)`. Each call is
     * independent: identical downloads do not cancel each other.
     */
    download(fileID: string, token: string, variant?: string, signal?: AbortSignal): Promise<Blob>;
    /**
     * The download URL still needs the `Authorization` bearer: it works with
     * `fetch` but not as a plain `<img src>`, `<a href>` or `window.open`
     * target. Use `download` for those, or `FileInfo.publicUrl` for public files.
     */
    downloadURL(fileID: string, token: string, variant?: string): string;
    private fieldPath;
    private filePath;
}
export declare function uploadBasename(filename: string): string;
