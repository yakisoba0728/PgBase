import { assertAuthGeneration } from "./auth-scope.js";
import type { PgBaseClient } from "./index.js";
import { PgBaseError, type FileInfo } from "./types.js";

export class Files {
  constructor(private readonly client: PgBaseClient, private readonly collection: string, private readonly recordID: string) {}

  list(field: string, signal?: AbortSignal): Promise<{ items: FileInfo[] }> {
    return this.client._request(this.fieldPath(field), {}, signal);
  }

  async upload(field: string, file: Blob, filename: string, signal?: AbortSignal): Promise<FileInfo> {
    const generation = this.client.auth.generation;
    try {
      const basename = uploadBasename(filename);
      if (basename === "") throw new PgBaseError(0, "invalid_file");
      const bytes = await uploadStep(signal, () => file.arrayBuffer());
      assertAuthGeneration(this.client.auth, generation);
      const digest = await uploadStep(signal, () => crypto.subtle.digest("SHA-256", bytes));
      assertAuthGeneration(this.client.auth, generation);
      if (signal?.aborted) throw uploadAbortReason(signal);
      const body = new FormData();
      body.append("file", file, basename);
      const result = await this.client._request<FileInfo>(this.fieldPath(field), {
        method: "POST",
        headers: {
          "X-PgBase-File-Size": String(file.size),
          "X-PgBase-File-SHA256": hex(new Uint8Array(digest)),
        },
        body,
      }, signal);
      assertAuthGeneration(this.client.auth, generation);
      return result;
    } catch (error) {
      assertAuthGeneration(this.client.auth, generation);
      throw error;
    }
  }

  delete(fileID: string, signal?: AbortSignal): Promise<void> {
    return this.client._request(this.filePath(fileID), { method: "DELETE" }, signal);
  }

  mintDownloadToken(fileID: string, variant = "original", signal?: AbortSignal): Promise<{ token: string }> {
    return this.client._request(`${this.filePath(fileID)}/token`, { method: "POST", body: JSON.stringify({ variant }) }, signal);
  }

  /**
   * Fetches a protected file's bytes with the current bearer and a token from
   * `mintDownloadToken`. Show it with `URL.createObjectURL(blob)`. Each call is
   * independent: identical downloads do not cancel each other.
   */
  download(fileID: string, token: string, variant = "original", signal?: AbortSignal): Promise<Blob> {
    const url = new URL(this.downloadURL(fileID, token, variant));
    return this.client._blob(`${url.pathname}${url.search}`, {}, signal, null);
  }

  /**
   * The download URL still needs the `Authorization` bearer: it works with
   * `fetch` but not as a plain `<img src>`, `<a href>` or `window.open`
   * target. Use `download` for those, or `FileInfo.publicUrl` for public files.
   */
  downloadURL(fileID: string, token: string, variant = "original"): string {
    const url = new URL(this.filePath(fileID), this.client.baseURL);
    url.searchParams.set("token", token);
    if (variant !== "original") url.searchParams.set("variant", variant);
    return url.toString();
  }

  private fieldPath(field: string): string {
    return `/api/v1/user/collections/${encodeURIComponent(this.collection)}/records/${encodeURIComponent(this.recordID)}/files/${encodeURIComponent(field)}`;
  }

  private filePath(fileID: string): string {
    return `/api/v1/user/files/${encodeURIComponent(fileID)}`;
  }
}

// Strip paths before FormData serialization. MIME parsers can treat a backslash
// before punctuation in a quoted filename as an escape.
export function uploadBasename(filename: string): string {
  return filename.slice(Math.max(filename.lastIndexOf("/"), filename.lastIndexOf("\\")) + 1);
}

// Neither Blob.arrayBuffer nor SubtleCrypto.digest accepts a signal. Stop waiting
// on cancellation and never start the next step when the pending work finishes.
async function uploadStep<T>(signal: AbortSignal | undefined, start: () => Promise<T>): Promise<T> {
  if (!signal) return start();
  if (signal.aborted) throw uploadAbortReason(signal);
  let abort!: () => void;
  try {
    return await new Promise<T>((resolve, reject) => {
      abort = () => reject(uploadAbortReason(signal));
      signal.addEventListener("abort", abort, { once: true });
      start().then(resolve, reject);
    });
  } finally { signal.removeEventListener("abort", abort); }
}

function uploadAbortReason(signal: AbortSignal): unknown {
  return signal.reason === undefined ? new DOMException("aborted", "AbortError") : signal.reason;
}

function hex(bytes: Uint8Array): string {
  return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}
