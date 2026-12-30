import { assertAuthGeneration } from "./auth-scope.js";
import { PgBaseError } from "./types.js";
export class Files {
    client;
    collection;
    recordID;
    constructor(client, collection, recordID) {
        this.client = client;
        this.collection = collection;
        this.recordID = recordID;
    }
    list(field, signal) {
        return this.client._request(this.fieldPath(field), {}, signal);
    }
    async upload(field, file, filename, signal) {
        const generation = this.client.auth.generation;
        try {
            const basename = uploadBasename(filename);
            if (basename === "")
                throw new PgBaseError(0, "invalid_file");
            const bytes = await uploadStep(signal, () => file.arrayBuffer());
            assertAuthGeneration(this.client.auth, generation);
            const digest = await uploadStep(signal, () => crypto.subtle.digest("SHA-256", bytes));
            assertAuthGeneration(this.client.auth, generation);
            if (signal?.aborted)
                throw uploadAbortReason(signal);
            const body = new FormData();
            body.append("file", file, basename);
            const result = await this.client._request(this.fieldPath(field), {
                method: "POST",
                headers: {
                    "X-PgBase-File-Size": String(file.size),
                    "X-PgBase-File-SHA256": hex(new Uint8Array(digest)),
                },
                body,
            }, signal);
            assertAuthGeneration(this.client.auth, generation);
            return result;
        }
        catch (error) {
            assertAuthGeneration(this.client.auth, generation);
            throw error;
        }
    }
    delete(fileID, signal) {
        return this.client._request(this.filePath(fileID), { method: "DELETE" }, signal);
    }
    mintDownloadToken(fileID, variant = "original", signal) {
        return this.client._request(`${this.filePath(fileID)}/token`, { method: "POST", body: JSON.stringify({ variant }) }, signal);
    }
    /**
     * Fetches a protected file's bytes with the current bearer and a token from
     * `mintDownloadToken`. Show it with `URL.createObjectURL(blob)`. Each call is
     * independent: identical downloads do not cancel each other.
     */
    download(fileID, token, variant = "original", signal) {
        const url = new URL(this.downloadURL(fileID, token, variant));
        return this.client._blob(`${url.pathname}${url.search}`, {}, signal, null);
    }
    /**
     * The download URL still needs the `Authorization` bearer: it works with
     * `fetch` but not as a plain `<img src>`, `<a href>` or `window.open`
     * target. Use `download` for those, or `FileInfo.publicUrl` for public files.
     */
    downloadURL(fileID, token, variant = "original") {
        const url = new URL(this.filePath(fileID), this.client.baseURL);
        url.searchParams.set("token", token);
        if (variant !== "original")
            url.searchParams.set("variant", variant);
        return url.toString();
    }
    fieldPath(field) {
        return `/api/v1/user/collections/${encodeURIComponent(this.collection)}/records/${encodeURIComponent(this.recordID)}/files/${encodeURIComponent(field)}`;
    }
    filePath(fileID) {
        return `/api/v1/user/files/${encodeURIComponent(fileID)}`;
    }
}
// Strip paths before FormData serialization. MIME parsers can treat a backslash
// before punctuation in a quoted filename as an escape.
export function uploadBasename(filename) {
    return filename.slice(Math.max(filename.lastIndexOf("/"), filename.lastIndexOf("\\")) + 1);
}
// Neither Blob.arrayBuffer nor SubtleCrypto.digest accepts a signal. Stop waiting
// on cancellation and never start the next step when the pending work finishes.
async function uploadStep(signal, start) {
    if (!signal)
        return start();
    if (signal.aborted)
        throw uploadAbortReason(signal);
    let abort;
    try {
        return await new Promise((resolve, reject) => {
            abort = () => reject(uploadAbortReason(signal));
            signal.addEventListener("abort", abort, { once: true });
            start().then(resolve, reject);
        });
    }
    finally {
        signal.removeEventListener("abort", abort);
    }
}
function uploadAbortReason(signal) {
    return signal.reason === undefined ? new DOMException("aborted", "AbortError") : signal.reason;
}
function hex(bytes) {
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
}
