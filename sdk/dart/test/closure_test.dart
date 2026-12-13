import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:pgbase/pgbase.dart';
import 'package:test/test.dart';

final class Frames extends http.BaseClient {
  final body = StreamController<List<int>>();
  List<dynamic> remote = [];
  int active = 0, maximum = 0;
  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    if (request.method == 'POST') {
      active++;
      if (active > maximum) maximum = active;
      final topics =
          (jsonDecode(utf8.decode(await request.finalize().toBytes()))
                  as Map)['subscriptions']
              as List;
      await Future<void>.delayed(const Duration(milliseconds: 5));
      active--;
      if (topics.contains('invalid/topic/extra')) {
        return http.StreamedResponse(
          Stream.value(
            utf8.encode('{"error":{"code":"invalid_subscription"}}'),
          ),
          400,
        );
      }
      remote = topics;
      return http.StreamedResponse(const Stream.empty(), 204);
    }
    if (request is http.Abortable)
      request.abortTrigger?.then((_) => body.close());
    body.add(
      utf8.encode('event: PB_CONNECT\ndata: {"clientId":"session"}\n\n'),
    );
    return http.StreamedResponse(body.stream, 200);
  }
}

final class BufferingClient extends http.BaseClient {
  int sends = 0;

  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    sends++;
    await request.finalize().toBytes();
    return http.StreamedResponse(const Stream.empty(), 204);
  }
}

const _recordId = '01900000-0000-7000-8000-000000000001';

JsonObject _attachmentBatch(Iterable<String> names) => JsonObject({
  'requests': JsonArray([
    JsonObject({
      'method': const JsonString('POST'),
      'url': const JsonString('/api/v1/collections/batch_documents/records'),
      'headers': JsonObject({
        'Idempotency-Key': const JsonString('multipart-record-0001'),
      }),
      'body': JsonObject({
        'title': const JsonString('with file'),
        'attachment': JsonArray([
          for (final name in names) JsonObject({r'$file': JsonString(name)}),
        ]),
      }),
    }),
  ]),
});

final class PausedClient extends http.BaseClient {
  StreamSubscription<List<int>>? body;
  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    final done = Completer<void>();
    body = request.finalize().listen(
      (_) {},
      onDone: done.complete,
      onError: done.completeError,
    )..pause();
    await done.future;
    return http.StreamedResponse(const Stream.empty(), 204);
  }
}

void main() {
  for (final realmLogout in [false, true]) {
    test(
      'logout waits for replacement and sends it: realm=$realmLogout',
      () async {
        final response = Completer<http.Response>();
        String? logoutToken;
        final client = PgBaseClient(
          Uri.parse('http://pgbase.test'),
          auth: AuthStore(initialToken: 'old'),
          httpClient: MockClient((request) async {
            if (request.url.path.endsWith('/refresh')) return response.future;
            logoutToken = request.headers['authorization'];
            return http.Response('', 204);
          }),
        );
        final refresh = client.realm('members').refresh();
        final logout = realmLogout
            ? client.realm('members').logout()
            : client.logout();
        expect(logoutToken, isNull);
        response.complete(
          http.Response(
            '{"token":"replacement","expiresAt":"later","user":{"id":"one","email":"a@example.test","createdAt":"then"}}',
            200,
          ),
        );
        await Future.wait([refresh, logout]);
        expect(logoutToken, 'Bearer replacement');
        expect(client.auth.token, isNull);
        await client.auth.close();
      },
    );
    test(
      'new explicit login survives pending refresh/logout: realm=$realmLogout',
      () async {
        final response = Completer<http.Response>();
        var logouts = 0;
        final client = PgBaseClient(
          Uri.parse('http://pgbase.test'),
          auth: AuthStore(initialToken: 'old'),
          httpClient: MockClient((request) async {
            if (request.url.path.endsWith('/refresh')) return response.future;
            logouts++;
            return http.Response('', 204);
          }),
        );
        final refresh = client.realm('members').refresh();
        final rejected = expectLater(
          refresh,
          throwsA(
            isA<PgBaseError>()
                .having((error) => error.status, 'status', 403)
                .having((error) => error.code, 'code', 'session_changed'),
          ),
        );
        final logout = realmLogout
            ? client.realm('members').logout()
            : client.logout();
        await client.auth.save('explicit-new-login');
        response.complete(
          http.Response(
            '{"token":"replacement","expiresAt":"later","user":{"id":"one","email":"a@example.test","createdAt":"then"}}',
            200,
          ),
        );
        await Future.wait([rejected, logout]);
        expect(logouts, 0);
        expect(client.auth.token, 'explicit-new-login');
        await client.auth.close();
      },
    );
  }
  test('unsupported projections reject locally without token rotation and verification sends JSON', () async {
    final calls = <http.Request>[];
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      auth: AuthStore(initialToken: 'old'),
      httpClient: MockClient((request) async {
        calls.add(request);
        return http.Response('', 204);
      }),
    );
    await expectLater(
      client.realm('members').refresh(fields: 'user.id'),
      throwsA(isA<PgBaseProtocolError>()),
    );
    await expectLater(
      client.records('notes').events(fields: 'id,title').first,
      throwsA(isA<PgBaseProtocolError>()),
    );
    expect(calls, isEmpty);
    expect(client.auth.token, 'old');
    await client.requestVerification();
    expect(calls.single.body, '{}');
    expect(calls.single.headers['content-type'], contains('application/json'));
    await client.auth.close();
  });
  test('malformed optional auth fields use stable protocol errors', () async {
    for (final key in [
      'token',
      'emailVisibility',
      'authCollection',
      'authCollectionId',
      'impersonatingAdministratorId',
    ]) {
      final data = <String, Object?>{
        'token': 'replacement',
        'expiresAt': 'later',
        'user': <String, Object?>{
          'id': 'one',
          'email': 'a@example.test',
          'createdAt': 'then',
        },
      };
      if ([
        'emailVisibility',
        'authCollection',
        'authCollectionId',
      ].contains(key)) {
        (data['user']! as Map<String, Object?>)[key] = [];
      } else {
        data[key] = [];
      }
      final client = PgBaseClient(
        Uri.parse('http://pgbase.test'),
        auth: AuthStore(initialToken: 'old'),
        httpClient: MockClient(
          (_) async => http.Response(jsonEncode(data), 200),
        ),
      );
      await expectLater(
        client.realm('members').refresh(),
        throwsA(isA<PgBaseProtocolError>()),
      );
      expect(client.auth.token, 'old');
      await client.auth.close();
    }
  });

  test('shared sync serializes and rejected subscriptions roll back', () async {
    final transport = Frames();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: transport,
    );
    try {
      await client.realtime.subscribe('notes/*', (_) {});
      final invalid = client.realtime.subscribe('invalid/topic/extra', (_) {});
      await Future.wait([
        expectLater(invalid, throwsA(isA<PgBaseError>())),
        client.realtime.subscribe('notes/one', (_) {}),
        client.realtime.subscribe('notes/two', (_) {}),
      ]);
      expect(transport.maximum, 1);
      expect(transport.remote, ['notes/*', 'notes/one', 'notes/two']);
    } finally {
      await client.realtime.unsubscribe();
      await client.auth.close();
      client.close();
    }
  });
  test('raw upload reports refused connection promptly', () async {
    final transport = PgBaseTransport(Uri.parse('http://127.0.0.1:1'));
    try {
      await expectLater(
        transport
            .upload(
              'POST',
              '/upload',
              source: UploadSource(
                open: () => Stream.value([1]),
                length: 1,
                filename: 'x',
              ),
              contentType: 'application/gzip',
            )
            .timeout(const Duration(seconds: 2)),
        throwsA(isA<PgBaseNetworkError>()),
      );
    } finally {
      transport.close();
    }
  });
  test('raw upload respects downstream pause', () async {
    var produced = 0;
    Stream<List<int>> source() async* {
      for (var i = 0; i < 100; i++) {
        produced++;
        yield [1];
      }
    }

    final client = PausedClient();
    final transport = PgBaseTransport(
      Uri.parse('http://pgbase.test'),
      client: client,
    );
    final sending = transport.upload(
      'POST',
      '/upload',
      source: UploadSource(open: source, length: 100, filename: 'x'),
      contentType: 'application/gzip',
    );
    await Future<void>.delayed(const Duration(milliseconds: 20));
    expect(produced, lessThanOrEqualTo(1));
    client.body!.resume();
    await sending;
    expect(produced, 100);
  });
  test('multipart sends only the filename for local paths', () async {
    final bodies = <String>[];
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      auth: AuthStore(initialToken: 'user-token'),
      httpClient: MockClient((request) async {
        expect(request.headers['authorization'], 'Bearer user-token');
        expect(request.url.path, '/api/v1/user/collections/batch');
        bodies.add(utf8.decode(request.bodyBytes));
        return http.Response(
          '{"results":[{"status":201,"body":{"id":"$_recordId"}}]}',
          200,
          headers: const {'content-type': 'application/json'},
        );
      }),
    );
    addTearDown(client.close);
    UploadSource file(String name) => UploadSource(
      open: () => Stream.value([65]),
      length: 1,
      filename: name,
      contentType: 'text/plain',
    );

    final files = {
      'cover': file(r'C:\fakepath\cover note.txt'),
      'notes': file(r'\\server\share\docs/노트.txt'),
      'report': file('/tmp/report.txt'),
      'plain': file('plain.txt'),
    };
    final batch = _attachmentBatch(files.keys);
    await client.batchMultipart(batch, files);
    final body = bodies.single;
    expect(body, contains('name="requests"'));
    expect(body, contains(utf8.decode(encodeExactJson(batch))));
    expect(
      body.indexOf('name="requests"'),
      lessThan(body.indexOf('name="cover"')),
    );
    expect(
      'content-type: text/plain'.allMatches(body.toLowerCase()),
      hasLength(4),
    );
    expect(body, contains('name="cover"; filename="cover note.txt"'));
    expect(body, contains('name="notes"; filename="노트.txt"'));
    expect(body, contains('name="report"; filename="report.txt"'));
    expect(body, contains('name="plain"; filename="plain.txt"'));
  });

  test('invalid filenames fail before hashing or opening any part', () async {
    final httpClient = BufferingClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: httpClient,
    );
    addTearDown(client.close);
    UploadSource file(String name) => UploadSource(
      open: () => fail('unexpected file read'),
      length: 1,
      filename: name,
      contentType: 'text/plain',
    );
    final invalid = throwsA(
      isA<PgBaseProtocolError>().having(
        (error) => error.code,
        'code',
        'invalid_file_input',
      ),
    );
    for (final name in ['', 'C:\\folder\\', '/tmp/', r'\\server\share/']) {
      await expectLater(
        client.files('notes', _recordId).upload('attachment', file(name)),
        invalid,
      );
      final files = {'first': file('valid.txt'), 'second': file(name)};
      await expectLater(
        client.batchMultipart(_attachmentBatch(files.keys), files),
        invalid,
      );
    }
    expect(httpClient.sends, 0);
  });

  test('cancelled and closed uploads never open the hash source', () async {
    final httpClient = BufferingClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: httpClient,
    );
    addTearDown(client.close);
    final files = client.files('notes', _recordId);
    final source = UploadSource(
      open: () => fail('unexpected file read'),
      length: 1,
      filename: 'notes.txt',
      contentType: 'text/plain',
    );
    final cancelled = CancellationToken()..cancel();
    await expectLater(
      files.upload('attachment', source, cancellation: cancelled),
      throwsA(isA<PgBaseCancellation>()),
    );
    client.close();
    await expectLater(
      files.upload('attachment', source),
      throwsA(isA<PgBaseCancellation>()),
    );
    expect(httpClient.sends, 0);
  });

  test('a synchronous open failure reaches the multipart caller', () async {
    final httpClient = BufferingClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: httpClient,
    );
    addTearDown(client.close);
    final error = StateError('cannot open file');
    final source = UploadSource(
      open: () => throw error,
      length: 1,
      filename: 'notes.txt',
      contentType: 'text/plain',
    );
    await expectLater(
      client.files('notes', _recordId).upload('attachment', source),
      throwsA(same(error)),
    );
    expect(httpClient.sends, 0);
    final files = {'notes': source};
    await expectLater(
      client.batchMultipart(_attachmentBatch(files.keys), files),
      throwsA(same(error)),
    );
    expect(httpClient.sends, 1);
  });

  for (final phase in ['hash', 'upload', 'batch']) {
    for (final close in [false, true]) {
      final action = close ? 'close' : 'external cancellation';
      test('$action stops a stalled multipart $phase read', () async {
        final started = Completer<void>();
        final cleanup = Completer<void>();
        var stops = 0;
        final source = StreamController<List<int>>(
          onListen: started.complete,
          onCancel: () {
            stops++;
            return cleanup.future;
          },
        );
        final cancellation = CancellationToken();
        final httpClient = BufferingClient();
        final client = PgBaseClient(
          Uri.parse('http://pgbase.test'),
          httpClient: httpClient,
          auth: AuthStore(initialToken: 'user-token'),
        );
        addTearDown(client.close);
        var opens = 0;
        final stalledRead = phase == 'hash' ? 1 : 2;
        final file = UploadSource(
          open: () =>
              ++opens == stalledRead ? source.stream : Stream.value([65]),
          length: 1,
          filename: r'C:\fakepath\notes.txt',
          contentType: 'text/plain',
        );
        final files = {'first': file, 'second': file, 'third': file};
        final sending = phase == 'batch'
            ? client.batchMultipart(
                _attachmentBatch(files.keys),
                files,
                cancellation: cancellation,
              )
            : client
                  .files('notes', _recordId)
                  .upload('attachment', file, cancellation: cancellation);
        final result = expectLater(
          sending,
          throwsA(isA<PgBaseCancellation>()),
        );
        await started.future.timeout(const Duration(seconds: 2));
        try {
          expect(opens, stalledRead);
          if (close) {
            client.close();
            expect(cancellation.isCancelled, isFalse);
          } else {
            cancellation.cancel();
          }
          await result.timeout(const Duration(seconds: 2));
          client.close();
          cancellation.cancel();
          expect(httpClient.sends, phase == 'hash' ? 0 : 1);
          expect(opens, stalledRead);
          expect(stops, 1);
          expect(source.hasListener, isFalse);
        } finally {
          cleanup.complete();
          await source.close();
        }
      });
    }
  }

  test('raw upload cancels during browser style prebuffering', () async {
    final source = StreamController<List<int>>();
    final cancellation = CancellationToken();
    final transport = PgBaseTransport(
      Uri.parse('http://pgbase.test'),
      client: BufferingClient(),
    );
    final sending = transport.upload(
      'POST',
      '/upload',
      source: UploadSource(open: () => source.stream, length: 1, filename: 'x'),
      contentType: 'application/gzip',
      cancellation: cancellation,
    );
    final result = expectLater(sending, throwsA(isA<PgBaseCancellation>()));
    await Future<void>.delayed(Duration.zero);
    cancellation.cancel();
    await result.timeout(const Duration(seconds: 2));
    expect(source.hasListener, isFalse);
    await source.close();
  });
}
