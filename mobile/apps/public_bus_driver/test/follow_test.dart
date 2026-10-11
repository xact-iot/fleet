import 'dart:convert';
import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:geolocator/geolocator.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';
import 'package:public_bus_driver/driver_controller.dart';
import 'package:public_bus_driver/main.dart';

class UnavailableGps extends FleetLocation {
  int permissionCalls = 0;
  @override
  Future<void> ensurePermission() async {
    permissionCalls++;
    throw StateError('No physical GPS available');
  }

  @override
  Stream<Position> positions({required bool reporting}) =>
      throw StateError('GPS must not be used in live follow');
}

const enrollment = Enrollment(
  'https://fleet.example',
  'phone1',
  'secret',
  'driver1',
);
final ref = {
  'trip_id': 'live-trip',
  'route_id': 'r',
  'service_date': '2026-10-10',
};
final follow = {'source_id': 'feed', 'vehicle_id': 'provider:123', 'trip': ref};
Map<String, dynamic> bootstrap({Map<String, dynamic>? session}) => {
  'dataset_id': 'dataset1',
  'source_id': 'phone',
  'service_date': '2026-10-11',
  'timezone': 'America/Vancouver',
  'routes': [
    {'id': 'r', 'name': 'Vancouver route'},
  ],
  'live_follow_enabled': true,
  'live_follow_sources': [
    {'id': 'feed', 'name': 'TransLink'},
  ],
  'session': session,
};
Map<String, dynamic> session() => {
  'id': 'follow-session',
  'dataset_id': 'dataset1',
  'reporter_id': 'phone1',
  'driver_id': 'driver1',
  'follow': follow,
  'started_at': DateTime.now().toUtc().toIso8601String(),
  'assignment': {
    'id': 'follow-session',
    'vehicle_id': 'provider:123',
    'trip': ref,
    'valid_from': DateTime.now().toUtc().toIso8601String(),
  },
};
Map<String, dynamic> status(
  DateTime observed, {
  String state = 'active',
  double lat = 49.28,
}) => {
  'state': state,
  'delay_seconds': state == 'active' ? 120 : null,
  'observed_at': observed.toUtc().toIso8601String(),
  'server_time': DateTime.now().toUtc().toIso8601String(),
  'max_age_seconds': 90,
  'position': {'lat': lat, 'lon': -123.12, 'speed_mps': 5, 'bearing_deg': 90},
};

void main() {
  test(
    'pending follow start retries after restart without physical GPS',
    () async {
      final gps = UnavailableGps();
      var unavailable = true;
      final starts = <String>[];
      final local = LocalState.memory()
        ..pendingStart = {
          'request_id': 'persisted-follow-start',
          'driver_id': enrollment.driverId,
          'dataset_id': 'dataset1',
          'vehicle_id': 'provider:123',
          'trip': ref,
          'follow': follow,
        }
        ..trip = {'path': [], 'stops': []};
      final controller = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            if (r.url.path.endsWith('/bootstrap')) {
              return http.Response(jsonEncode(bootstrap()), 200);
            }
            if (r.url.path.endsWith('/start')) {
              starts.add(r.body);
              if (unavailable) {
                return http.Response('temporarily unavailable', 503);
              }
              return http.Response(jsonEncode(session()), 200);
            }
            return http.Response(
              jsonEncode(status(DateTime.now().toUtc())),
              200,
            );
          }),
        ),
        enrollment,
        local,
        location: gps,
      );
      await controller.initialize();
      expect(controller.hasTrip, isFalse);
      expect(local.pendingStart, isNotNull);
      expect(gps.permissionCalls, 0);
      unavailable = false;
      await controller.sync();
      expect(controller.following, isTrue);
      expect(local.pendingStart, isNull);
      expect(gps.permissionCalls, 0);
      expect(starts.length, 2);
      expect(starts[1], starts[0]);
      controller.dispose();
    },
  );

  test(
    'live follow preserves feed timestamps, skips GPS and telemetry, and ends separately',
    () async {
      final gps = UnavailableGps();
      final requests = <String>[];
      var observed = DateTime.now().subtract(const Duration(seconds: 20));
      var state = 'active';
      var lat = 49.28;
      final controller = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            requests.add(r.url.path);
            if (r.url.path.endsWith('/start')) {
              final body = jsonDecode(r.body) as Map<String, dynamic>;
              expect(body['follow'], follow);
              return http.Response(jsonEncode(session()), 200);
            }
            if (r.url.path.endsWith('/end')) return http.Response('{}', 200);
            if (r.url.path.endsWith('/bootstrap')) {
              return http.Response(jsonEncode(bootstrap()), 200);
            }
            return http.Response(
              jsonEncode(status(observed, state: state, lat: lat)),
              200,
            );
          }),
        ),
        enrollment,
        LocalState.memory(),
        location: gps,
      );
      controller.bootstrap = bootstrap();
      await controller.setFollowPreview(true);
      await controller.start(
        'provider:123',
        {'trip': ref},
        {'dataset_id': 'dataset1', 'path': [], 'stops': []},
        follow: follow,
      );
      expect(controller.following, isTrue);
      expect(gps.permissionCalls, 0);
      expect(controller.position!.latitude, 49.28);
      expect(controller.position!.timestamp, observed.toUtc());
      expect(controller.adherence, '2 min late');
      await controller.sync();
      expect(
        controller.position!.timestamp,
        observed.toUtc(),
      ); // Polling does not refresh the observation.
      observed = observed.add(const Duration(seconds: 10));
      lat = 49.285;
      await controller.sync();
      expect(controller.position!.latitude, lat);
      expect(controller.position!.timestamp, observed.toUtc());
      state = 'stale';
      await controller.sync();
      expect(controller.adherence, 'Feed stale');
      state = 'trip_changed';
      await controller.sync();
      expect(controller.adherence, 'Bus started another trip');
      controller.connected = false;
      expect(controller.adherence, 'Feed unavailable');
      expect(controller.local.outbox, isEmpty);
      expect(requests, isNot(contains('/api/telemetry')));
      await controller.end();
      expect(requests, contains('/api/driver/session/follow-session/end'));
      expect(controller.hasTrip, isFalse);
      controller.dispose();
    },
  );

  test(
    'restart restores a follow session without requesting physical GPS',
    () async {
      final gps = UnavailableGps();
      final remote = session();
      final observed = DateTime.now().subtract(const Duration(seconds: 10));
      final requests = <String>[];
      final controller = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((r) async {
            requests.add(r.url.path);
            if (r.url.path.endsWith('/bootstrap')) {
              return http.Response(jsonEncode(bootstrap(session: remote)), 200);
            }
            if (r.url.path.endsWith('/trip')) {
              return http.Response('{"path":[],"stops":[]}', 200);
            }
            return http.Response(jsonEncode(status(observed)), 200);
          }),
        ),
        enrollment,
        LocalState.memory(),
        location: gps,
      );
      await controller.initialize();
      expect(controller.following, isTrue);
      expect(controller.position!.timestamp, observed.toUtc());
      expect(gps.permissionCalls, 0);
      expect(requests, isNot(contains('/api/telemetry')));
      controller.dispose();
    },
  );

  testWidgets('live bus autofills the editable form and starts only on a tap', (
    tester,
  ) async {
    var starts = 0;
    final gps = UnavailableGps();
    final observed = DateTime.now().subtract(const Duration(seconds: 10));
    final choice = {
      'trip': ref,
      'departure': '25:10:00',
      'destination': 'Vancouver',
      'departure_at': DateTime.now()
          .subtract(const Duration(minutes: 20))
          .millisecondsSinceEpoch,
      'end_at': DateTime.now()
          .add(const Duration(hours: 1))
          .millisecondsSinceEpoch,
    };
    final controller = DriverController(
      FleetApi(
        enrollment.server,
        enrollment.deviceId,
        enrollment.token,
        client: MockClient((r) async {
          if (r.url.path.endsWith('/live-bus')) {
            expect(r.url.queryParameters['vehicle_id'], 'B123');
            return http.Response(
              jsonEncode({
                ...status(observed),
                'dataset_id': 'dataset1',
                'service_date': ref['service_date'],
                'route_id': 'r',
                'choice': choice,
                'follow': follow,
                'fresh': true,
                'reason': 'Filled from the live adapter trip.',
              }),
              200,
            );
          }
          if (r.url.path.endsWith('/departures')) {
            return http.Response(
              jsonEncode({
                'rows': [choice],
                'total': 1,
              }),
              200,
            );
          }
          if (r.url.path.endsWith('/trip')) {
            return http.Response(
              '{"dataset_id":"dataset1","path":[[49.28,-123.12],[49.29,-123.11]],"stops":[]}',
              200,
            );
          }
          if (r.url.path.endsWith('/start')) {
            starts++;
            final body = jsonDecode(r.body) as Map<String, dynamic>;
            expect(body['vehicle_id'], 'provider:123');
            expect(body['follow'], follow);
            expect(body['trip'], ref);
            return http.Response(jsonEncode(session()), 200);
          }
          return http.Response(jsonEncode(status(observed)), 200);
        }),
      ),
      enrollment,
      LocalState.memory(),
      location: gps,
    );
    controller.bootstrap = bootstrap();
    await tester.pumpWidget(
      MaterialApp(
        home: PreparationScreen(controller: controller, onSignOut: () async {}),
      ),
    );
    await tester.tap(find.byType(SwitchListTile));
    await tester.pump();
    await tester.enterText(find.widgetWithText(TextField, 'Bus ID'), 'B123');
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pumpAndSettle();
    final date = find.widgetWithText(TextField, 'Service date (YYYY-MM-DD)');
    await tester.ensureVisible(date);
    expect(tester.widget<TextField>(date).controller!.text, '2026-10-10');
    expect(tester.widget<TextField>(date).enabled, isTrue);
    expect(controller.position!.latitude, 49.28);
    expect(starts, 0);
    final start = find.widgetWithText(FilledButton, 'Start trip');
    await tester.scrollUntilVisible(
      start,
      150,
      scrollable: find.byType(Scrollable).first,
    );
    await tester.ensureVisible(start);
    await tester.tap(start);
    await tester.pumpAndSettle();
    expect(starts, 1);
    expect(gps.permissionCalls, 0);
    await tester.pumpWidget(
      MaterialApp(home: TripScreen(controller: controller)),
    );
    await tester.pumpAndSettle();
    expect(find.text('Demo · Following feed bus provider:123'), findsOneWidget);
    expect(find.text('2 min late'), findsOneWidget);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
    controller.dispose();
  });
}
