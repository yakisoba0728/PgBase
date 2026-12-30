// The signal-only form predates the options argument on single-record calls.
export function requestOptions(optionsOrSignal, signal) {
    if (optionsOrSignal && "aborted" in optionsOrSignal)
        return [undefined, optionsOrSignal];
    return [optionsOrSignal, signal];
}
export function withFields(path, query) {
    return query?.fields === undefined ? path : `${path}?fields=${encodeURIComponent(query.fields)}`;
}
export function withRecordOptions(path, options) {
    const params = new URLSearchParams();
    if (options?.expand !== undefined)
        params.set("expand", options.expand);
    if (options?.fields !== undefined)
        params.set("fields", options.fields);
    return params.size ? `${path}?${params}` : path;
}
