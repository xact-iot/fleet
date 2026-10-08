import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:geolocator/geolocator.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:public_bus_driver/driver_controller.dart';
import 'package:public_bus_driver/main.dart';

class FakeLocation extends FleetLocation {
  bool active = false;
  @override
  Future<void> ensurePermission() async {}
  @override
  Stream<Position> positions({required bool reporting}) {
    active = reporting;
    return const Stream.empty();
  }
}

class StreamingLocation extends FakeLocation {
  final Stream<Position> stream;
  StreamingLocation(this.stream);
  @override
  Stream<Position> positions({required bool reporting}) {
    active = reporting;
    return stream;
  }
}

final ref = {'trip_id': 'trip1', 'route_id': 'r', 'service_date': '2026-10-08'};
Map<String, dynamic> session() => {
  'id': 'session1',
  'dataset_id': 'dataset1',
  'reporter_id': 'phone1',
  'driver_id': 'driver1',
  'started_at': DateTime.now().toUtc().toIso8601String(),
  'assignment': {
    'id': 'assignment1',
    'trip': ref,
    'vehicle_id': 'bus1',
    'valid_from': DateTime.now()
        .subtract(const Duration(minutes: 1))
        .toUtc()
        .toIso8601String(),
  },
};
Map<String, dynamic> bootstrap() => {
  'dataset_id': 'dataset1',
  'vehicle_id': 'bus1',
  'source_id': 'phone',
  'service_date': '2026-10-08',
  'routes': <Object>[],
  'session': null,
};
const enrollment = Enrollment(
  'https://fleet.example',
  'phone1',
  'secret',
  'driver1',
);
void main() {
  test(
    'lost start response retries same request ID and restores server session',
    () async {
      final local = LocalState.memory();
      var offline = true;
      final requests = <String>[];
      final gps = FakeLocation();
      final c = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            if (r.url.path.endsWith('/start')) {
              requests.add(r.body);
              if (offline) throw const SocketException('lost response');
              return http.Response(jsonEncode(session()), 200);
            }
            return http.Response(
              jsonEncode({'state': 'awaiting_position', 'delay_seconds': null}),
              200,
            );
          }),
        ),
        enrollment,
        local,
        location: gps,
      );
      c.bootstrap = bootstrap();
      await c.start('bus1', {'trip': ref}, {'path': [], 'stops': []});
      expect(local.pendingStart, isNotNull);
      expect(c.hasTrip, isFalse);
      offline = false;
      await c.sync();
      expect(c.hasTrip, isTrue);
      expect(local.pendingStart, isNull);
      expect(gps.active, isTrue);
      expect(requests[0], requests[1]);
      c.dispose();
    },
  );
  test(
    'offline end stops reporting immediately and retries after recovery',
    () async {
      final local = LocalState.memory()
        ..session = session()
        ..trip = {'path': [], 'stops': []};
      var offline = true;
      var ends = 0;
      final c = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            if (r.url.path.endsWith('/end')) {
              ends++;
              if (offline) throw const SocketException('offline');
              return http.Response('{}', 200);
            }
            return http.Response(jsonEncode(bootstrap()), 200);
          }),
        ),
        enrollment,
        local,
        location: FakeLocation(),
      );
      c.bootstrap = bootstrap();
      await c.end();
      expect(c.ending, isTrue);
      expect(c.reporting, isFalse);
      expect(c.hasTrip, isTrue);
      offline = false;
      await c.sync();
      expect(ends, 2);
      expect(c.hasTrip, isFalse);
      expect(local.pendingEnd, isFalse);
      c.dispose();
    },
  );
  test(
    'restart resumes active trip and uses signed schedule feedback',
    () async {
      final local = LocalState.memory();
      final s = session();
      final gps = FakeLocation();
      final c = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            if (r.url.path.endsWith('/bootstrap')) {
              return http.Response(
                jsonEncode({...bootstrap(), 'session': s}),
                200,
              );
            }
            if (r.url.path.endsWith('/trip')) {
              return http.Response('{"path":[],"stops":[]}', 200);
            }
            return http.Response(
              jsonEncode({
                'state': 'active',
                'delay_seconds': -120,
                'observed_at': DateTime.now().toUtc().toIso8601String(),
              }),
              200,
            );
          }),
        ),
        enrollment,
        local,
        location: gps,
      );
      await c.initialize();
      expect(c.hasTrip, isTrue);
      expect(gps.active, isTrue);
      expect(c.adherence, '2 min early');
      c.connected = false;
      expect(c.adherence, 'Schedule unavailable');
      c.dispose();
    },
  );
  test(
    'GPS stream sends an assigned observation and stops after end',
    () async {
      final positions = StreamController<Position>.broadcast();
      final gps = StreamingLocation(positions.stream);
      final local = LocalState.memory()
        ..session = session()
        ..trip = {'path': [], 'stops': []};
      final received = Completer<Map<String, dynamic>>();
      final c = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            if (r.url.path == '/api/telemetry') {
              received.complete(jsonDecode(r.body) as Map<String, dynamic>);
              return http.Response('{"ok":true}', 200);
            }
            if (r.url.path.endsWith('/bootstrap')) {
              return http.Response(jsonEncode(bootstrap()), 200);
            }
            if (r.url.path.endsWith('/end')) return http.Response('{}', 200);
            return http.Response(
              jsonEncode({
                'state': 'active',
                'delay_seconds': 60,
                'observed_at': DateTime.now().toUtc().toIso8601String(),
              }),
              200,
            );
          }),
        ),
        enrollment,
        local,
        location: gps,
      );
      await c.initialize();
      final at = DateTime.now();
      positions.add(
        Position(
          latitude: 15.3,
          longitude: -61.4,
          timestamp: at,
          accuracy: 5,
          altitude: 0,
          altitudeAccuracy: 0,
          heading: 90,
          headingAccuracy: 5,
          speed: 4,
          speedAccuracy: 1,
        ),
      );
      final batch = await received.future.timeout(const Duration(seconds: 2));
      final event = (batch['events'] as List).single as Map<String, dynamic>;
      expect(event['observed_at'], at.toUtc().toIso8601String());
      expect(event['source_id'], 'phone');
      expect(event['position']['vehicle_id'], 'bus1');
      expect(event['position']['assignment_id'], 'assignment1');
      await Future<void>.delayed(Duration.zero);
      await c.end();
      expect(c.reporting, isFalse);
      c.dispose();
      await positions.close();
    },
  );

  testWidgets('trip menu confirms end; compact screen has no overflow', (
    tester,
  ) async {
    tester.view.physicalSize = const Size(360, 640);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);
    final local = LocalState.memory()..session = session();
    final c = DriverController(
      FleetApi(
        enrollment.server,
        enrollment.deviceId,
        enrollment.token,
        client: MockClient((_) async => http.Response('{}', 200)),
      ),
      enrollment,
      local,
      location: FakeLocation(),
    );
    await tester.pumpWidget(MaterialApp(home: TripScreen(controller: c)));
    expect(find.text('Schedule unavailable'), findsOneWidget);
    await tester.tap(find.byIcon(Icons.menu));
    await tester.pumpAndSettle();
    await tester.tap(find.text('End trip'));
    await tester.pumpAndSettle();
    expect(find.text('End this trip?'), findsOneWidget);
    await tester.tap(find.text('Keep driving'));
    await tester.pumpAndSettle();
    expect(c.hasTrip, isTrue);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
    c.dispose();
  });
}
