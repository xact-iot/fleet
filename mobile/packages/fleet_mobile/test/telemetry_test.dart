import 'dart:convert';
import 'dart:io';
import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

void main() {
  test(
    'offline retry sends identical batch with assigned vehicle and auth',
    () async {
      final state = LocalState.memory();
      final bodies = <String>[];
      var fail = true;
      final api = FleetApi(
        'https://fleet.example',
        'phone1',
        'secret',
        client: MockClient((req) async {
          expect(req.headers['Authorization'], 'Bearer secret');
          expect(req.headers['X-Device-ID'], 'phone1');
          bodies.add(req.body);
          if (fail) throw const SocketException('offline');
          return http.Response('{"ok":true}', 200);
        }),
      );
      final outbox = TelemetryOutbox(api, state);
      final at = DateTime.now().toUtc();
      await outbox.enqueue(
        sourceId: 'phone',
        vehicleId: 'bus1',
        assignmentId: 'trip1',
        observedAt: at,
        lat: 15.3,
        lon: -61.4,
        speed: -1,
        bearing: -1,
        accuracy: 5,
      );
      await expectLater(outbox.flush(), throwsA(isA<SocketException>()));
      expect(state.outbox.length, 1);
      fail = false;
      await outbox.flush();
      expect(state.outbox, isEmpty);
      expect(bodies[0], bodies[1]);
      final payload = jsonDecode(bodies[0]) as Map<String, dynamic>;
      final p = payload['events'][0]['position'] as Map<String, dynamic>;
      expect(p['vehicle_id'], 'bus1');
      expect(p['assignment_id'], 'trip1');
      expect(p.containsKey('speed_mps'), isFalse);
      expect(p.containsKey('bearing_deg'), isFalse);
    },
  );
  test(
    'authentication failure retains positions; expired and rejected reports are counted',
    () async {
      final state = LocalState.memory();
      var code = 401;
      final api = FleetApi(
        'https://fleet.example',
        'phone1',
        'secret',
        client: MockClient((_) async => http.Response('rejected', code)),
      );
      final outbox = TelemetryOutbox(api, state);
      final now = DateTime.now();
      Future<void> add(DateTime at) => outbox.enqueue(
        sourceId: 'phone',
        vehicleId: 'bus1',
        assignmentId: 'trip1',
        observedAt: at,
        lat: 0,
        lon: 0,
      );
      await add(now.subtract(const Duration(hours: 25)));
      await add(now);
      await expectLater(outbox.flush(now: now), throwsA(isA<ApiException>()));
      expect(state.outbox.length, 1);
      expect(state.dropped, 1);
      code = 403;
      await outbox.flush(now: now);
      expect(state.outbox, isEmpty);
      expect(state.dropped, 2);
    },
  );
  test(
    'saved session and pending end survive restart with latest serialized outbox',
    () async {
      final dir = await Directory.systemTemp.createTemp('fleet-mobile-test');
      addTearDown(() => dir.delete(recursive: true));
      final state = await LocalState.open(directory: dir);
      state.session = {'id': 'trip1'};
      final first = state.save();
      state.pendingEnd = true;
      state.outbox.add({'batch_id': 'position1', 'events': []});
      final second = state.save();
      await Future.wait([first, second]);
      final restored = await LocalState.open(directory: dir);
      expect(restored.session!['id'], 'trip1');
      expect(restored.pendingEnd, isTrue);
      expect(restored.outbox.single['batch_id'], 'position1');
    },
  );
  test(
    'server validation rejects credentials, cleartext, and redirects',
    () async {
      for (final url in [
        'http://fleet.example',
        'https://user:secret@fleet.example',
        'ftp://fleet.example',
        'https://fleet.example?token=x',
      ]) {
        expect(() => FleetApi.validateServer(url), throwsFormatException);
      }
      expect(FleetApi.validateServer('https://fleet.example/bus').path, '/bus');
      final api = FleetApi(
        'https://fleet.example',
        'phone',
        'secret',
        client: MockClient((req) async {
          expect(req.followRedirects, isFalse);
          return http.Response(
            '',
            302,
            headers: {'location': 'https://other.example'},
          );
        }),
      );
      await expectLater(
        api.request('GET', '/api/driver/bootstrap'),
        throwsA(isA<ApiException>()),
      );
    },
  );
}
