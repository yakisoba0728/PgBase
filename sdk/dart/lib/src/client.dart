import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import 'auth.dart';
import 'auth_scope.dart';
import 'errors.dart';
import 'exact_json.dart';
import 'files.dart';
import 'records.dart';
import 'realtime.dart';
import 'transport.dart';
import 'types.dart';

part 'auth_protocol.dart';

typedef OAuthUrlLauncher = FutureOr<void> Function(Uri url);

final class OAuthBrowserAdapter {
  const OAuthBrowserAdapter({
    required this.open,
    required this.waitForCallback,
    this.close,
  });
  final OAuthUrlLauncher open;
  final Future<Uri> Function(CancellationToken? cancellation) waitForCallback;
  final void Function()? close;
}

final class PgBaseClient {
  PgBaseClient(Uri baseUri, {http.Client? httpClient, AuthStore? auth})
    : transport = PgBaseTransport(baseUri, client: httpClient),
      auth = auth ?? AuthStore();

  final PgBaseTransport transport;
  final AuthStore auth;
  RealtimeService? _realtime;
  RealtimeService get realtime => _realtime ??= RealtimeService(this);
  final Map<String, CancellationToken> _requestControllers = {};
  bool _autoCancellation = true;
  Future<UserSession>? _pendingRefresh;
  Future<void>? _pendingLogout;
  int? _refreshGeneration;
  int? _refreshOrigin;

  void close() {
    unawaited(_realtime?.unsubscribe());
    transport.close();
  }

  /// Cancel older reads with the same URL or requests with an explicit key.
  /// Enabled by default; mutations require an explicit key to participate.
  PgBaseClient autoCancellation(bool enabled) {
    _autoCancellation = enabled;
    return this;
  }

  PgBaseClient cancelRequest(String requestKey) {
    _requestControllers.remove(requestKey)?.cancel();
    return this;
  }

  PgBaseClient cancelAllRequests() {
    for (final token in _requestControllers.values) {
      token.cancel();
    }
    _requestControllers.clear();
    return this;
  }

  AuthRealm realm(String name) => AuthRealm(this, name);
  /// [scope] `RecordScope.public` uses the anonymous routes without the bearer.
  Records records(
    String collection, {
    RecordScope scope = RecordScope.user,
  }) => Records(this, collection, scope: scope);
  Files files(String collection, String recordId) =>
      Files(this, collection, recordId);

  /// Constructs a pgBase filter expression with safe placeholder values.
  ///
  /// Placeholders use `{:name}`. Strings, dates (as UTC RFC 3339, for example
  /// `"2026-01-02T03:04:05.000Z"`), lists, and maps are quoted
  /// filter literals, while bool, num, and null remain literal values. A
  /// placeholder absent from [params] is left unchanged so server validation
  /// can report the incomplete expression.
  String filter(String expression, [Map<String, dynamic> params = const {}]) {
    if (params.isEmpty) return expression;

    String stringify(dynamic value) {
      if (value == null || value is num || value is bool) {
        return value.toString();
      }
      if (value is DateTime) {
        // RFC 3339 with the "T" separator: the server's timestamp filter
        // literals require it and reject the space-separated form.
        return jsonEncode(value.toUtc().toIso8601String());
      }
      if (value is String) return jsonEncode(value);

      final serialized = jsonEncode(value);
      if (serialized.startsWith('[') || serialized.startsWith('{')) {
        return jsonEncode(serialized);
      }
      return serialized;
    }

    return expression.replaceAllMapped(RegExp(r'\{:([\w.-]+)\}'), (match) {
      final key = match.group(1)!;
      return params.containsKey(key) ? stringify(params[key]) : match.group(0)!;
    });
  }

  /// Submits the compact operation form accepted by PgBase's batch endpoint.
  Future<JsonObject> batch(
    List<BatchOperation> operations, {
    String? fields,
    CancellationToken? cancellation,
    RecordScope scope = RecordScope.user,
  }) => submitBatch(
    this,
    operations,
    fields: fields,
    cancellation: cancellation,
    scope: scope,
  );

  /// Submits the HTTP-shaped batch form. Each request is an object with the
  /// server's `method`, `url`, `body`, and optional `headers` fields.
  Future<JsonObject> batchRequests(
    List<JsonObject> requests, {
    String? fields,
    CancellationToken? cancellation,
    RecordScope scope = RecordScope.user,
  }) async {
    final response = await request(
      'POST',
      recordBatchPath(scope),
      body: JsonObject({'requests': JsonArray(requests)}),
      query: {if (fields != null) 'fields': fields},
      cancellation: cancellation,
    );
    if (response is! JsonObject)
      throw const PgBaseProtocolError('invalid_batch_response');
    return response;
  }

  /// Submits typed HTTP-shaped batch requests, including PUT upserts.
  Future<JsonObject> batchHttpRequests(
    List<BatchHttpRequest> requests, {
    String? fields,
    CancellationToken? cancellation,
    RecordScope scope = RecordScope.user,
  }) => batchRequests(
    requests.map((request) => request.value).toList(growable: false),
    fields: fields,
    cancellation: cancellation,
    scope: scope,
  );

  Future<UserSession> register(
    String email,
    String password, {
    String? fields,
    JsonObject? profile,
    CancellationToken? cancellation,
  }) => _authenticate(
    '/api/v1/auth/register',
    email,
    password,
    cancellation: cancellation,
    fields: fields,
    profile: profile,
  );
  Future<UserSession> login(
    String email,
    String password, {
    String? fields,
    CancellationToken? cancellation,
  }) => _authenticate(
    '/api/v1/auth/login',
    email,
    password,
    cancellation: cancellation,
    fields: fields,
    mfa: true,
  );
  Future<UserSession> session({
    String? fields,
    CancellationToken? cancellation,
  }) async => _decodeSession(
    await request(
      'GET',
      '/api/v1/auth/session',
      query: {if (fields != null) 'fields': fields},
      cancellation: cancellation,
    ),
  );

  Future<void> logout({CancellationToken? cancellation}) =>
      _logout('/api/v1/auth/logout', cancellation);

  Future<UserSession> _refresh(String path, CancellationToken? cancellation) {
    final queuedGeneration = auth.generation;
    final queuedOrigin = _refreshGeneration == queuedGeneration
        ? _refreshOrigin
        : queuedGeneration;
    final previous = _pendingRefresh;
    final logout = _pendingLogout;
    final operation = () async {
      if (logout != null) {
        try {
          await logout;
        } catch (_) {}
      }
      if (previous != null) {
        try {
          await previous;
        } catch (_) {}
      }
      // Queued rotations may replace this session's token, but explicit auth
      // changes must not let old work act on the replacement session.
      if (queuedGeneration != auth.generation &&
          (_refreshGeneration != auth.generation ||
              _refreshOrigin != queuedOrigin)) {
        throw const PgBaseError(403, 'session_changed');
      }
      if (auth.token == null)
        throw const PgBaseProtocolError('authentication_required');
      final generation = auth.generation;
      final scope = AuthScope(auth);
      return scope.run(() async {
        final session = _decodeRefreshSession(
          await request('POST', path, cancellation: cancellation),
        );
        scope.check();
        if (_refreshGeneration != generation) _refreshOrigin = generation;
        _refreshGeneration = generation + 1;
        await scope.adopt(session.token!, record: session.user);
        return session;
      });
    }();
    _pendingRefresh = operation;
    void clear() {
      if (identical(_pendingRefresh, operation)) _pendingRefresh = null;
    }

    operation.then<void>(
      (_) => clear(),
      onError: (Object _, StackTrace _) => clear(),
    );
    return operation;
  }

  Future<void> _logout(String path, CancellationToken? cancellation) {
    final generation = auth.generation;
    final refresh = _pendingRefresh;
    final origin = _refreshGeneration == generation
        ? _refreshOrigin
        : generation;
    final operation = () async {
      if (refresh != null) {
        try {
          await refresh;
        } catch (_) {}
      }
      if (generation != auth.generation &&
          (_refreshGeneration != auth.generation || _refreshOrigin != origin))
        return;
      final current = auth.generation;
      try {
        await request('POST', path, cancellation: cancellation);
      } finally {
        if (current == auth.generation) await auth.clear();
      }
    }();
    _pendingLogout = operation;
    void clear() {
      if (identical(_pendingLogout, operation)) _pendingLogout = null;
    }

    operation.then<void>(
      (_) => clear(),
      onError: (Object _, StackTrace _) => clear(),
    );
    return operation;
  }

  Future<void> changePassword(
    String currentPassword,
    String newPassword, {
    CancellationToken? cancellation,
  }) => _clearAfter(
    '/api/v1/auth/change-password',
    JsonObject({
      'currentPassword': JsonString(currentPassword),
      'newPassword': JsonString(newPassword),
    }),
    cancellation,
  );
  Future<void> requestPasswordReset(
    String email, {
    CancellationToken? cancellation,
  }) => _voidPost('/api/v1/auth/request-password-reset', {
    'email': JsonString(email),
  }, cancellation);
  Future<void> confirmPasswordReset(
    String token,
    String newPassword, {
    CancellationToken? cancellation,
  }) => _voidPost('/api/v1/auth/confirm-password-reset', {
    'token': JsonString(token),
    'newPassword': JsonString(newPassword),
  }, cancellation);
  Future<void> requestVerification({CancellationToken? cancellation}) async =>
      request(
        'POST',
        '/api/v1/auth/request-verification',
        body: JsonObject({}),
        cancellation: cancellation,
      );
  Future<void> confirmVerification(
    String token, {
    CancellationToken? cancellation,
  }) => _voidPost('/api/v1/auth/confirm-verification', {
    'token': JsonString(token),
  }, cancellation);
  Future<void> requestEmailChange(
    String currentPassword,
    String newEmail, {
    CancellationToken? cancellation,
  }) => _voidPost('/api/v1/auth/request-email-change', {
    'currentPassword': JsonString(currentPassword),
    'newEmail': JsonString(newEmail),
  }, cancellation);
  Future<void> confirmEmailChange(
    String token, {
    CancellationToken? cancellation,
  }) => _clearAfter(
    '/api/v1/auth/confirm-email-change',
    JsonObject({'token': JsonString(token)}),
    cancellation,
  );

  Future<JsonObject> requestOtp(
    String email, {
    String? fields,
    CancellationToken? cancellation,
  }) async {
    final value = await request(
      'POST',
      '/api/v1/auth/otp/request',
      body: JsonObject({'email': JsonString(email)}),
      query: {if (fields != null) 'fields': fields},
      cancellation: cancellation,
    );
    if (value is! JsonObject)
      throw const PgBaseProtocolError('invalid_otp_response');
    return value;
  }

  Future<UserSession> completeOtp(
    String otpId,
    String code, {
    String? fields,
    CancellationToken? cancellation,
  }) => _completeSession(
    '/api/v1/auth/otp/complete',
    {'otpId': JsonString(otpId), 'code': JsonString(code)},
    cancellation,
    mfa: true,
    fields: fields,
  );
  Future<UserSession> completeMfa(
    String challengeToken,
    String code, {
    String? fields,
    CancellationToken? cancellation,
  }) => _completeSession(
    '/api/v1/auth/mfa/complete',
    {'challengeToken': JsonString(challengeToken), 'code': JsonString(code)},
    cancellation,
    fields: fields,
  );
  Future<JsonObject> beginTotpEnrollment(
    String currentPassword, {
    CancellationToken? cancellation,
  }) => _objectRequest(
    'POST',
    '/api/v1/auth/totp/enroll',
    JsonObject({'currentPassword': JsonString(currentPassword)}),
    cancellation,
  );

  /// Confirms enrollment and returns the server-authored recovery codes.
  ///
  /// [fields] predates the native confirmation contract and is ignored. It is
  /// retained temporarily for source compatibility; confirmation does not
  /// support response projection.
  Future<JsonObject> confirmTotpEnrollment(
    String code, {
    @Deprecated('TOTP confirmation does not support response projection.')
    String? fields,
    CancellationToken? cancellation,
  }) => _objectRequest(
    'POST',
    '/api/v1/auth/totp/confirm',
    JsonObject({'code': JsonString(code)}),
    cancellation,
  );
  Future<void> disableTOTP(
    String currentPassword,
    String code, {
    CancellationToken? cancellation,
  }) async => request(
    'POST',
    '/api/v1/auth/totp/disable',
    body: JsonObject({
      'currentPassword': JsonString(currentPassword),
      'code': JsonString(code),
    }),
    cancellation: cancellation,
  );

  /// [requireCodeVerifier] makes completion demand the returned `codeVerifier`.
  Future<JsonObject> oauthStart(
    String provider,
    String redirectUri, {
    bool requireCodeVerifier = false,
    CancellationToken? cancellation,
  }) => _objectRequest(
    'POST',
    '/api/v1/auth/oauth/start',
    JsonObject({
      'provider': JsonString(provider),
      'redirectUri': JsonString(redirectUri),
      // Servers before the opt-in reject unknown keys, so send it only when set.
      if (requireCodeVerifier) 'requireCodeVerifier': const JsonBool(true),
    }),
    cancellation,
  );

  /// Starts OAuth and lets the host open a browser popup, redirect, or deep link.
  Future<JsonObject> oauthStartAndOpen(
    String provider,
    String redirectUri,
    OAuthUrlLauncher open, {
    bool requireCodeVerifier = false,
    CancellationToken? cancellation,
  }) => _oauthStartAndOpen(
    () => oauthStart(
      provider,
      redirectUri,
      requireCodeVerifier: requireCodeVerifier,
      cancellation: cancellation,
    ),
    open,
  );

  /// Runs OAuth start, launch, callback validation, and completion in one
  /// cancellable operation. The adapter owns platform popup/deep-link I/O.
  Future<UserSession> oauthWithBrowser(
    String provider,
    String redirectUri,
    OAuthBrowserAdapter adapter, {
    CancellationToken? cancellation,
    JsonObject? profile,
    String? fields,
  }) => _oauthWithBrowser(
    () => oauthStart(
      provider,
      redirectUri,
      requireCodeVerifier: true,
      cancellation: cancellation,
    ),
    redirectUri,
    adapter,
    cancellation,
    (state, code, codeVerifier) => oauthComplete(
      provider,
      state,
      code,
      codeVerifier: codeVerifier,
      cancellation: cancellation,
      profile: profile,
      fields: fields,
    ),
  );

  Future<JsonObject> oauthLink(
    String currentPassword,
    String provider,
    String redirectUri, {
    bool requireCodeVerifier = false,
    CancellationToken? cancellation,
  }) => _objectRequest(
    'POST',
    '/api/v1/auth/oauth/link',
    JsonObject({
      'currentPassword': JsonString(currentPassword),
      'provider': JsonString(provider),
      'redirectUri': JsonString(redirectUri),
      if (requireCodeVerifier) 'requireCodeVerifier': const JsonBool(true),
    }),
    cancellation,
  );

  /// Removes the signed-in user's link to an OAuth provider.
  Future<void> oauthUnlink(
    String provider, {
    CancellationToken? cancellation,
  }) async => request(
    'DELETE',
    '/api/v1/auth/oauth/providers/${Uri.encodeComponent(provider)}',
    cancellation: cancellation,
  );

  /// The signed-in user's stored OAuth avatar bytes.
  Future<Uint8List> avatar({CancellationToken? cancellation}) async {
    final response = await AuthScope(auth).run(
      () => transport.download(
        '/api/v1/auth/avatar',
        headers: headersFor(null),
        cancellation: cancellation,
      ),
    );
    if (response.status < 200 || response.status >= 300)
      throw pgBaseError(response);
    return response.bytes;
  }

  /// [codeVerifier] is the value returned by start/link; it must match when sent.
  Future<UserSession> oauthComplete(
    String provider,
    String state,
    String code, {
    String? codeVerifier,
    String? fields,
    JsonObject? profile,
    CancellationToken? cancellation,
  }) => _completeSession(
    '/api/v1/auth/oauth/complete',
    {
      'provider': JsonString(provider),
      'state': JsonString(state),
      'code': JsonString(code),
      if (codeVerifier != null) 'codeVerifier': JsonString(codeVerifier),
      if (profile != null) 'fields': profile,
    },
    cancellation,
    fields: fields,
  );

  /// Parses a browser redirect or mobile deep link then completes OAuth.
  Future<UserSession> oauthCompleteFromUri(
    String provider,
    Uri callback, {
    String? codeVerifier,
    String? fields,
    JsonObject? profile,
    CancellationToken? cancellation,
  }) {
    final error = callback.queryParameters['error'];
    if (error != null) {
      throw OAuthCallbackError(
        error,
        callback.queryParameters['error_description'],
      );
    }
    final state = callback.queryParameters['state'];
    final code = callback.queryParameters['code'];
    if (state == null || state.isEmpty || code == null || code.isEmpty) {
      throw const OAuthCallbackError(
        'invalid_callback',
        'The OAuth callback is missing state or code.',
      );
    }
    return oauthComplete(
      provider,
      state,
      code,
      codeVerifier: codeVerifier,
      fields: fields,
      profile: profile,
      cancellation: cancellation,
    );
  }

  Future<JsonValue> request(
    String method,
    String path, {
    JsonValue? body,
    Map<String, String>? headers,
    Map<String, String>? query,
    CancellationToken? cancellation,
    String? requestKey,
    bool autoCancel = true,
  }) async {
    final scope = AuthScope(auth);
    final effectiveCancellation = _requestCancellation(
      method,
      path,
      query,
      requestKey,
      cancellation,
      autoCancel,
    );
    try {
      final response = await scope.run(
        () => transport.json(
          method,
          path,
          headers: _headersForPath(path, headers),
          body: body,
          query: query,
          cancellation: effectiveCancellation.token,
        ),
      );
      if (response.status < 200 || response.status >= 300)
        throw pgBaseError(response);
      if (response.status == 204 || response.bytes.isEmpty)
        return const JsonNull();
      try {
        return decodeExactJson(response.bytes);
      } on PgBaseProtocolError {
        throw const PgBaseProtocolError('invalid_success_json');
      }
    } finally {
      effectiveCancellation.dispose();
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
    final read =
        method.toUpperCase() == 'GET' || method.toUpperCase() == 'HEAD';
    if (!_autoCancellation || !autoCancel || (key == null && !read)) {
      return _RequestCancellation(external, () {});
    }
    final requestKey = key == null || key.isEmpty
        ? '${method.toUpperCase()} ${transport.uri(path, query)}'
        : key;
    cancelRequest(requestKey);
    final token = CancellationToken();
    _requestControllers[requestKey] = token;
    final detach = external?.onCancel(token.cancel);
    return _RequestCancellation(token, () {
      detach?.call();
      if (identical(_requestControllers[requestKey], token)) {
        _requestControllers.remove(requestKey);
      }
    });
  }

  Future<RecordResult<JsonObject>> recordRequest(
    String method,
    String path, {
    JsonValue? body,
    Map<String, String>? headers,
    Map<String, String>? query,
    CancellationToken? cancellation,
    String? requestKey,
    bool autoCancel = true,
  }) async {
    final scope = AuthScope(auth);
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
        () => transport.json(
          method,
          path,
          headers: _headersForPath(path, headers),
          body: body,
          query: query,
          cancellation: effective.token,
        ),
      );
      if (response.status < 200 || response.status >= 300)
        throw pgBaseError(response);
      final decoded = decodeExactJson(response.bytes);
      if (decoded is! JsonObject)
        throw const PgBaseProtocolError('invalid_record_response');
      return RecordResult(
        record: decoded,
        etag: response.etag,
        enrichmentFailed: response.headers['pgbase-enrichment'] == 'failed',
      );
    } finally {
      effective.dispose();
    }
  }

  /// The `requests` part is sent before the file parts, as anonymous batches
  /// require.
  Future<JsonObject> batchMultipart(
    JsonObject requests,
    Map<String, UploadSource> files, {
    CancellationToken? cancellation,
    RecordScope scope = RecordScope.user,
  }) async {
    if (files.keys.any((key) => key.isEmpty || key == 'requests'))
      throw const PgBaseProtocolError('invalid_batch_file');
    final path = recordBatchPath(scope);
    final response = await AuthScope(auth).run(
      () => transport.multipart(
        'POST',
        path,
        fields: {'requests': utf8.decode(encodeExactJson(requests))},
        files: files,
        headers: _headersForPath(path, null),
        cancellation: cancellation,
      ),
    );
    if (response.status < 200 || response.status >= 300)
      throw pgBaseError(response);
    final decoded = decodeExactJson(response.bytes);
    if (decoded is! JsonObject)
      throw const PgBaseProtocolError('invalid_batch_response');
    return decoded;
  }

  Map<String, String> headersFor(Map<String, String>? extra) => {
    if (auth.token != null) 'authorization': 'Bearer ${auth.token}',
    ...?extra,
  };

  /// Anonymous routes refuse any authorization header.
  Map<String, String> _headersForPath(
    String path,
    Map<String, String>? extra,
  ) => path.startsWith('/api/v1/public/')
      ? <String, String>{...?extra}
      : headersFor(extra);

  Future<UserSession> _authenticate(
    String path,
    String email,
    String password, {
    CancellationToken? cancellation,
    bool mfa = false,
    String? fields,
    JsonObject? profile,
  }) => _completeSession(
    path,
    {
      'email': JsonString(email),
      'password': JsonString(password),
      if (profile != null) 'fields': profile,
    },
    cancellation,
    mfa: mfa,
    fields: fields,
  );

  Future<UserSession> _completeSession(
    String path,
    Map<String, JsonValue> body,
    CancellationToken? cancellation, {
    bool mfa = false,
    String? fields,
  }) {
    final scope = AuthScope(auth);
    return scope.run(() async {
      try {
        final session = _decodeSession(
          await request(
            'POST',
            path,
            body: JsonObject(body),
            query: {if (fields != null) 'fields': fields},
            cancellation: cancellation,
          ),
        );
        scope.check();
        if (session.token != null)
          await scope.adopt(session.token!, record: session.user);
        return session;
      } on PgBaseError catch (error) {
        if (mfa && error.code == 'mfa_required') {
          final token = error.details['challengeToken']?.firstOrNull;
          final expiresAt = error.details['expiresAt']?.firstOrNull;
          if (token != null && expiresAt != null)
            throw MfaChallengeError(
              error.status,
              error.code,
              MfaChallenge(token: token, expiresAt: expiresAt),
              details: error.details,
              etag: error.etag,
              requestId: error.requestId,
              retryAfter: error.retryAfter,
            );
        }
        rethrow;
      }
    });
  }

  Future<void> _voidPost(
    String path,
    Map<String, JsonValue> body,
    CancellationToken? cancellation,
  ) async =>
      request('POST', path, body: JsonObject(body), cancellation: cancellation);
  Future<void> _clearAfter(
    String path,
    JsonObject body,
    CancellationToken? cancellation,
  ) async {
    // The server revokes sessions only when the change commits. A definite
    // 4xx rejection keeps the local session; success, a 5xx or a transport
    // failure (where the change may have committed) clears it.
    final generation = auth.generation;
    try {
      await request('POST', path, body: body, cancellation: cancellation);
    } on PgBaseError catch (error) {
      if ((error.status < 400 || error.status >= 500) &&
          generation == auth.generation)
        await auth.clear();
      rethrow;
    } catch (_) {
      if (generation == auth.generation) await auth.clear();
      rethrow;
    }
    if (generation == auth.generation) await auth.clear();
  }

  Future<JsonObject> _objectRequest(
    String method,
    String path,
    JsonObject body,
    CancellationToken? cancellation,
  ) async {
    final result = await request(
      method,
      path,
      body: body,
      cancellation: cancellation,
    );
    if (result is! JsonObject)
      throw const PgBaseProtocolError('invalid_object_response');
    return result;
  }
}
