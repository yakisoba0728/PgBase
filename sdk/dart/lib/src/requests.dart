part of 'client.dart';

/// JSON and record requests share the same cancellation registry. Keep
/// the key until the response body has been consumed, even on failure.
final class _JsonRequests {
  _JsonRequests(this._client);

  final PgBaseClient _client;
  final Map<String, CancellationToken> _controllers = {};
  bool autoCancellation = true;

  void cancel(String key) => _controllers.remove(key)?.cancel();

  void cancelAll() {
    final active = _controllers.values.toList(growable: false);
    _controllers.clear();
    for (final token in active) {
      token.cancel();
    }
  }

  Future<T> send<T>(
    String method,
    String path,
    T Function(PgBaseResponse) decode, {
    JsonValue? body,
    Map<String, String>? headers,
    Map<String, String>? query,
    CancellationToken? cancellation,
    String? requestKey,
    required bool autoCancel,
  }) async {
    final scope = AuthScope(_client.auth);
    final effective = _requestCancellation(
      method,
      path,
      query,
      requestKey,
      cancellation,
      autoCancel,
    );
    try {
      final response = await scope.run(
        () => _client.transport.json(
          method,
          path,
          headers: _client._headersForPath(path, headers),
          body: body,
          query: query,
          cancellation: effective.token,
        ),
      );
      scope.check();
      if (response.status < 200 || response.status >= 300) {
        throw pgBaseError(response);
      }
      return decode(response);
    } finally {
      effective.dispose();
    }
  }

  _RequestCancellation _requestCancellation(
    String method,
    String path,
    Map<String, String>? query,
    String? key,
    CancellationToken? external,
    bool autoCancel,
  ) {
    final verb = method.toUpperCase();
    final read = verb == 'GET' || verb == 'HEAD';
    if (!autoCancellation || !autoCancel || (key == null && !read)) {
      return _RequestCancellation(external, () {});
    }
    final requestKey = key == null || key.isEmpty
        ? '$verb ${_client.transport.uri(path, query)}'
        : key;
    // Cancelling a response stream can synchronously start a newer request.
    final previous = _controllers[requestKey];
    final token = CancellationToken();
    _controllers[requestKey] = token;
    previous?.cancel();
    final detach = external?.onCancel(token.cancel);
    return _RequestCancellation(token, () {
      detach?.call();
      if (identical(_controllers[requestKey], token)) {
        _controllers.remove(requestKey);
      }
    });
  }
}

final class _RequestCancellation {
  const _RequestCancellation(this.token, this.dispose);
  final CancellationToken? token;
  final void Function() dispose;
}

JsonValue _decodeSuccess(PgBaseResponse response) {
  if (response.status == 204 || response.bytes.isEmpty) return const JsonNull();
  try {
    return decodeExactJson(response.bytes);
  } on PgBaseProtocolError {
    throw const PgBaseProtocolError('invalid_success_json');
  }
}

RecordResult<JsonObject> _decodeRecord(PgBaseResponse response) {
  final decoded = decodeExactJson(response.bytes);
  if (decoded is! JsonObject) {
    throw const PgBaseProtocolError('invalid_record_response');
  }
  return RecordResult(
    record: decoded,
    etag: response.etag,
    enrichmentFailed: response.headers['pgbase-enrichment'] == 'failed',
  );
}

PgBaseError pgBaseError(PgBaseResponse response) {
  try {
    final body = decodeExactJson(response.bytes);
    final envelope = body is JsonObject ? body['error'] : null;
    if (envelope is JsonObject) {
      final codeValue = envelope['code'];
      final code = codeValue is JsonString ? codeValue.value : 'request_failed';
      final requestIdValue = envelope['requestId'];
      final requestId = requestIdValue is JsonString
          ? requestIdValue.value
          : null;
      final detailsValue = envelope['details'];
      final details = <String, List<String>>{};
      if (detailsValue is JsonObject) {
        for (final entry in detailsValue.values.entries) {
          final list = entry.value;
          if (list is JsonArray &&
              list.values.every((item) => item is JsonString))
            details[entry.key] = list.values
                .cast<JsonString>()
                .map((item) => item.value)
                .toList(growable: false);
        }
      }
      return PgBaseError(
        response.status,
        code,
        details: details,
        etag: response.etag,
        requestId: requestId,
        retryAfter: response.headers['retry-after'],
      );
    }
  } on PgBaseProtocolError {
    // Fall through to a stable transport error.
  }
  return PgBaseError(
    response.status,
    'request_failed',
    etag: response.etag,
    retryAfter: response.headers['retry-after'],
  );
}
