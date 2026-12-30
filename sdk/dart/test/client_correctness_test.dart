import 'dart:async';
import 'dart:convert';

import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:pgbase/pgbase.dart';
import 'package:test/test.dart';

void main() {
  test(
    'default and named auth endpoints share request and session handling',
    () async {
      final calls = <http.Request>[];
      final client = PgBaseClient(
        Uri.parse('http://pgbase.test'),
        httpClient: MockClient((request) async {
          calls.add(request);
          if (request.url.path.endsWith('/otp/request')) {
            return http.Response('{"otpId":"one"}', 200);
          }
          return http.Response(
            '{"token":"session-${calls.length}","expiresAt":"later",'
            '"user":{"id":"one","email":"a@example.test","createdAt":"then"}}',
            200,
          );
        }),
      );
      addTearDown(client.close);
      const email = 'a@example.test';
      final realm = client.realm('members');
      await client.requestOtp(email, fields: 'otpId');
      await client.completeOtp('one', '123456');
      expect(client.auth.token, 'session-2');
      await realm.requestOtp(email, fields: 'otpId');
      await realm.completeOtp('one', '123456');
      expect(client.auth.token, 'session-4');
      expect(calls.map((call) => call.url.path), [
        '/api/v1/auth/otp/request',
        '/api/v1/auth/otp/complete',
        '/api/v1/auth/members/otp/request',
        '/api/v1/auth/members/otp/complete',
      ]);
      for (final i in [0, 1]) {
        expect(calls[i].method, 'POST');
        expect(calls[i + 2].body, calls[i].body);
        expect(calls[i + 2].url.query, calls[i].url.query);
        expect(calls[i + 2].headers['authorization'], 'Bearer session-2');
      }
      expect(calls.first.url.queryParameters['fields'], 'otpId');
    },
  );

  test('page decoders reject malformed items, counts and cursors consistently', () async {
    for (final (body, numbered) in [
      ('{"items":[{},1]}', false),
      ('{"items":[],"nextCursor":1}', false),
      ('{"items":[],"totalItems":1.5}', false),
      (
        '{"items":[false],"page":1,"perPage":30,"totalItems":1,"totalPages":1}',
        true,
      ),
      (
        '{"items":[],"page":1,"perPage":30,"totalItems":0,"totalPages":0.5}',
        true,
      ),
    ]) {
      final client = PgBaseClient(
        Uri.parse('http://pgbase.test'),
        httpClient: MockClient((_) async => http.Response(body, 200)),
      );
      addTearDown(client.close);
      final records = client.records('notes');
      await expectLater(
        numbered ? records.getList() : records.list(),
        throwsA(
          isA<PgBaseProtocolError>().having(
            (error) => error.code,
            'code',
            numbered ? 'invalid_pocketbase_record_page' : 'invalid_record_page',
          ),
        ),
      );
    }
  });

  test('committed mutations expose ID-only response metadata', () async {
    final calls = <String>[];
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: MockClient((request) async {
        final method = request.method;
        calls.add(method);
        return http.Response(
          method == 'GET'
              ? '{"id":"committed","title":"saved"}'
              : '{"id":"committed"}',
          method == 'POST' ? 201 : 200,
          headers: {
            'ETag': '"pgb1.committed"',
            if (method != 'GET') 'PgBase-Enrichment': 'failed',
          },
        );
      }),
    );
    addTearDown(client.close);
    final records = client.records('notes');
    final input = JsonObject({'title': const JsonString('saved')});
    final created = await records.createWithEtag(input, 'create-partial-01');
    final updated = await records.updateWithEtag(
      'committed',
      input,
      created.etag!,
    );
    for (final result in [created, updated]) {
      expect(result.enrichmentFailed, isTrue);
      expect(result.etag, '"pgb1.committed"');
      expect((result.record['id'] as JsonString).value, 'committed');
      expect(result.record['title'], isNull);
    }
    expect((await records.getWithEtag('committed')).enrichmentFailed, isFalse);
    expect((await records.create(input, 'create-partial-02'))['title'], isNull);
    expect(calls, ['POST', 'PATCH', 'GET', 'POST']);
  });

  test('malformed JSON strings and UTF-8 use the stable protocol error', () {
    for (final bytes in [
      utf8.encode(r'{"value":"\q"}'),
      [0xff],
    ]) {
      expect(
        () => decodeExactJson(bytes),
        throwsA(
          isA<PgBaseProtocolError>().having(
            (error) => error.code,
            'code',
            'invalid_json',
          ),
        ),
      );
    }
  });

  test('MFA challenges preserve the server request ID', () async {
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: MockClient(
        (_) async => http.Response(
          '{"error":{"code":"mfa_required","requestId":"mfa-request",'
          '"details":{"challengeToken":["challenge"],"expiresAt":["later"]}}}',
          403,
        ),
      ),
    );
    await expectLater(
      client.login('member@example.test', 'password'),
      throwsA(
        isA<MfaChallengeError>().having(
          (error) => error.requestId,
          'requestId',
          'mfa-request',
        ),
      ),
    );
  });

  test('old auth-clearing responses preserve a newer login', () async {
    final operations = <Future<void> Function(PgBaseClient)>[
      (client) => client.logout(),
      (client) => client.realm('members').logout(),
      (client) => client.changePassword('old', 'replacement'),
      (client) => client.confirmEmailChange('confirmation'),
    ];
    for (final operation in operations) {
      for (final changed in [false, true]) {
        final transport = ControlledClient();
        final client = PgBaseClient(
          Uri.parse('http://pgbase.test'),
          httpClient: transport,
          auth: AuthStore(initialToken: 'old-login'),
        );
        final pending = operation(client);
        final settled = changed
            ? expectLater(
                pending,
                throwsA(
                  isA<PgBaseError>()
                      .having((error) => error.status, 'status', 403)
                      .having((error) => error.code, 'code', 'session_changed'),
                ),
              )
            : pending;
        if (changed) await client.auth.save('new-login');
        transport.calls.single.complete();
        await settled;
        expect(client.auth.token, changed ? 'new-login' : isNull);
      }
    }
  });

  test('public record scope uses the anonymous routes without the bearer', () async {
    final requests = <http.Request>[];
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: MockClient((request) async {
        requests.add(request);
        final body = request.url.path.endsWith('/batch')
            ? '{"results":[]}'
            : request.method == 'GET' && request.url.path.endsWith('/records')
            ? '{"items":[]}'
            : '{"id":"p1"}';
        return http.Response(
          body,
          200,
          headers: const {
            'content-type': 'application/json',
            'etag': '"pgb1.e"',
          },
        );
      }),
      auth: AuthStore(initialToken: 'user-token'),
    );
    final posts = client.records('posts', scope: RecordScope.public);
    await posts.list();
    await posts.get('p1', expand: 'author');
    await posts.create(JsonObject({}), 'idempotency-key-0001');
    await client.batch(const [], scope: RecordScope.public);
    await client.batchMultipart(
      JsonObject({'requests': JsonArray(const [])}),
      {
        'cover': UploadSource(
          open: () => Stream.value(utf8.encode('x')),
          length: 1,
          filename: 'cover.png',
        ),
      },
      scope: RecordScope.public,
    );
    expect(requests.map((request) => '${request.method} ${request.url.path}'), [
      'GET /api/v1/public/collections/posts/records',
      'GET /api/v1/public/collections/posts/records/p1',
      'POST /api/v1/public/collections/posts/records',
      'POST /api/v1/public/collections/batch',
      'POST /api/v1/public/collections/batch',
    ]);
    for (final request in requests) {
      expect(request.headers.containsKey('authorization'), isFalse);
    }
    final multipart = requests.last.body;
    expect(
      multipart.indexOf('name="requests"'),
      lessThan(multipart.indexOf('name="cover"')),
    );

    requests.clear();
    await client.records('posts').list();
    await client.batch(const []);
    expect(requests.map((request) => request.url.path), [
      '/api/v1/user/collections/posts/records',
      '/api/v1/user/collections/batch',
    ]);
    for (final request in requests) {
      expect(request.headers['authorization'], 'Bearer user-token');
    }
    await expectLater(
      posts.events().toList(),
      throwsA(
        isA<PgBaseProtocolError>().having(
          (error) => error.code,
          'code',
          'unsupported_record_scope',
        ),
      ),
    );
  });

  test('OAuth unlink, avatar and job run history reach their routes', () async {
    final requests = <http.Request>[];
    Future<http.Response> handler(http.Request request) async {
      requests.add(request);
      if (request.url.path == '/api/v1/auth/avatar') {
        return http.Response.bytes(
          [137, 80, 78, 71],
          200,
          headers: const {'content-type': 'image/png'},
        );
      }
      if (request.url.path.endsWith('/runs')) {
        return http.Response(
          '{"items":[],"retention":{"maximumRuns":100,"maximumAgeSeconds":60}}',
          200,
          headers: const {'content-type': 'application/json'},
        );
      }
      return http.Response('', 204);
    }

    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: MockClient(handler),
      auth: AuthStore(initialToken: 'user-token'),
    );
    await client.oauthUnlink('google/workspace');
    expect(await client.avatar(), [137, 80, 78, 71]);
    final admin = PgBaseAdminClient(
      Uri.parse('http://pgbase.test'),
      httpClient: MockClient(handler),
    );
    final page = await admin.jobRuns('job-1', cursor: 'next', limit: 5);
    expect(page['retention'], isA<JsonObject>());
    expect(requests.map((request) => '${request.method} ${request.url}'), [
      'DELETE http://pgbase.test/api/v1/auth/oauth/providers/google%2Fworkspace',
      'GET http://pgbase.test/api/v1/auth/avatar',
      'GET http://pgbase.test/api/admin/jobs/job-1/runs?limit=5&cursor=next',
    ]);
    expect(requests[0].headers['authorization'], 'Bearer user-token');
    expect(requests[1].headers['authorization'], 'Bearer user-token');
  });

  test('single-record reads send expand with the projection', () async {
    final urls = <Uri>[];
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: MockClient((request) async {
        urls.add(request.url);
        return http.Response(
          '{"id":"note-1"}',
          200,
          headers: const {'content-type': 'application/json', 'etag': '"e"'},
        );
      }),
    );
    final notes = client.records('notes');
    await notes.get('note-1', fields: 'id,title', expand: 'author');
    await notes.getWithEtag('note-1', expand: 'author,tags');
    await notes.get('note-1');
    expect(urls[0].queryParameters, {'expand': 'author', 'fields': 'id,title'});
    expect(urls[1].queryParameters, {'expand': 'author,tags'});
    expect(urls[2].queryParameters, isEmpty);
  });

  test('rejected password and email changes keep the local session', () async {
    final operations = <Future<void> Function(PgBaseClient)>[
      (client) => client.changePassword('wrong', 'replacement'),
      (client) => client.confirmEmailChange('expired'),
    ];
    for (final operation in operations) {
      for (final status in [400, 401, 403, 409, 429, 503]) {
        final client = PgBaseClient(
          Uri.parse('http://pgbase.test'),
          httpClient: MockClient(
            (_) async => http.Response(
              '{"error":{"code":"rejected"}}',
              status,
              headers: const {'content-type': 'application/json'},
            ),
          ),
          auth: AuthStore(initialToken: 'kept'),
        );
        await expectLater(
          operation(client),
          throwsA(
            isA<PgBaseError>().having((error) => error.status, 'status', status),
          ),
        );
        // A 5xx leaves the outcome unknown, so the session is dropped.
        expect(client.auth.token, status >= 500 ? isNull : 'kept');
      }
    }
  });

  test(
    'record reads cancel duplicates through body consumption, including query',
    () async {
      final transport = ControlledClient();
      final client = PgBaseClient(
        Uri.parse('http://pgbase.test'),
        httpClient: transport,
      );
      final first = client
          .records('notes')
          .list(const Query(filter: 'score > 1'));
      final failed = expectLater(first, throwsA(isA<PgBaseCancellation>()));
      final other = client
          .records('notes')
          .list(const Query(filter: 'score > 2'));
      final latest = client
          .records('notes')
          .list(const Query(filter: 'score > 1'));
      await Future<void>.delayed(Duration.zero);
      expect(transport.calls[0].aborted, isTrue);
      expect(transport.calls[1].aborted, isFalse);
      transport.calls[1].complete();
      transport.calls[2].complete();
      await Future.wait([failed, other, latest]);
    },
  );

  test('record reads support an explicit key and individual opt-out', () async {
    final transport = ControlledClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: transport,
    );
    final keyed = client.records('notes').get('one', requestKey: 'editor');
    final failed = expectLater(keyed, throwsA(isA<PgBaseCancellation>()));
    client.cancelRequest('editor');
    final first = client.records('notes').list(const Query(autoCancel: false));
    final second = client.records('notes').list(const Query(autoCancel: false));
    await Future<void>.delayed(Duration.zero);
    expect(transport.calls[1].aborted, isFalse);
    transport.calls[1].complete();
    transport.calls[2].complete();
    expect(
      transport.calls.any(
        (call) => call.request.url.query.contains('requestKey'),
      ),
      isFalse,
    );
    await Future.wait([failed, first, second]);
  });

  test('JSON and record requests share cancellation keys', () async {
    final transport = ControlledClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: transport,
    );
    addTearDown(client.close);
    final first = client.request('GET', '/info', requestKey: 'editor');
    final cancelled = expectLater(first, throwsA(isA<PgBaseCancellation>()));
    final second = client.records('notes').get('one', requestKey: 'editor');
    final alsoCancelled = expectLater(
      second,
      throwsA(isA<PgBaseCancellation>()),
    );
    await cancelled;
    expect(transport.calls.last.aborted, isFalse);
    client.cancelRequest('editor');
    await alsoCancelled;
    expect(transport.calls.every((call) => call.aborted), isTrue);
  });

  test('reentrant cancellation keeps the newest request', () async {
    final transport = ControlledClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: transport,
    );
    addTearDown(client.close);
    Future<void> start(String path) => expectLater(
      client.request('GET', path, requestKey: 'editor'),
      throwsA(isA<PgBaseCancellation>()),
    );
    final first = start('/first');
    await Future<void>.delayed(Duration.zero);
    final body = transport.calls.single.body;
    expect(body.hasListener, isTrue);
    late final Future<void> latest;
    body.onCancel = () {
      latest = start('/latest');
    };
    final middle = start('/middle');
    await first;
    expect(transport.calls.map((call) => call.request.url.path), [
      '/first',
      '/latest',
    ]);
    expect(transport.calls.last.aborted, isFalse);
    client.cancelRequest('editor');
    await Future.wait([middle, latest]);
    expect(transport.calls.last.aborted, isTrue);
  });

  test('writes and globally disabled reads are independent', () async {
    final transport = ControlledClient();
    final client = PgBaseClient(
      Uri.parse('http://pgbase.test'),
      httpClient: transport,
    );
    final one = client
        .records('notes')
        .create(JsonObject({}), 'create-note-0001');
    final two = client
        .records('notes')
        .create(JsonObject({}), 'create-note-0002');
    client.autoCancellation(false);
    final three = client.records('notes').get('one');
    final four = client.records('notes').get('one');
    await Future<void>.delayed(Duration.zero);
    expect(transport.calls.every((call) => !call.aborted), isTrue);
    for (final call in transport.calls) {
      call.complete();
    }
    await Future.wait([one, two, three, four]);
  });

  test('response body network and abort failures remain errors', () async {
    for (final failure in [
      http.ClientException('lost'),
      http.RequestAbortedException(),
    ]) {
      final transport = ControlledClient();
      final client = PgBaseClient(
        Uri.parse('http://pgbase.test'),
        httpClient: transport,
      );
      final result = client.records('notes').get('one');
      final failed = expectLater(
        result,
        throwsA(
          failure is http.RequestAbortedException
              ? isA<PgBaseCancellation>()
              : isA<PgBaseNetworkError>(),
        ),
      );
      transport.calls.single.fail(failure);
      await failed;
    }
  });
}

final class ControlledClient extends http.BaseClient {
  final calls = <PendingRequest>[];
  @override
  Future<http.StreamedResponse> send(http.BaseRequest request) async {
    final call = PendingRequest(request);
    calls.add(call);
    if (request is http.AbortableRequest) {
      request.abortTrigger?.then((_) {
        call.aborted = true;
        call.fail(http.RequestAbortedException());
      });
    }
    return http.StreamedResponse(call.body.stream, 200);
  }
}

final class PendingRequest {
  PendingRequest(this.request);
  final http.BaseRequest request;
  final body = StreamController<List<int>>();
  bool aborted = false;
  void complete() {
    body.add(utf8.encode('{"id":"one","items":[]}'));
    body.close();
  }

  void fail(Object error) {
    if (!body.isClosed) {
      body.addError(error);
      body.close();
    }
  }
}
