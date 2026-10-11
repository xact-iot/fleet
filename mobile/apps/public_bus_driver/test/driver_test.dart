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
  Map<String, dynamic> departure(String id, String route, String date) => {
    'trip': {'trip_id': id, 'route_id': route, 'service_date': date},
    'departure': id == 'trip1' ? '10:00:00' : '10:30:00',
    'destination': id == 'trip1' ? 'Town' : 'Village',
    'departure_at': DateTime.now().millisecondsSinceEpoch,
    'end_at': DateTime.now()
        .add(const Duration(hours: 1))
        .millisecondsSinceEpoch,
  };

  testWidgets('bus entry fills editable fields and requires Start trip', (
    tester,
  ) async {
    var starts = 0;
    final suggestionQueries = <Map<String, String>>[];
    final positions = StreamController<Position>.broadcast();
    final local = LocalState.memory();
    final controller = DriverController(
      FleetApi(
        enrollment.server,
        enrollment.deviceId,
        enrollment.token,
        client: MockClient((r) async {
          if (r.url.path.endsWith('/suggestion')) {
            suggestionQueries.add(r.url.queryParameters);
            final route = r.url.queryParameters['route_id'] ?? 'r';
            final date = r.url.queryParameters['date'] ?? '2026-10-07';
            return http.Response(
              jsonEncode({
                'dataset_id': 'dataset1',
                'service_date': date,
                'choice': departure(
                  route == 'r' ? 'trip1' : 'trip2',
                  route,
                  date,
                ),
                'reason': 'Filled from the current bus assignment.',
              }),
              200,
            );
          }
          if (r.url.path.endsWith('/departures')) {
            final route = r.url.queryParameters['route_id']!;
            final date = r.url.queryParameters['date']!;
            return http.Response(
              jsonEncode({
                'rows': [
                  departure('trip1', route, date),
                  departure('trip2', route, date),
                ],
                'total': 2,
              }),
              200,
            );
          }
          if (r.url.path.endsWith('/trip')) {
            return http.Response(
              '{"dataset_id":"dataset1","path":[[15.3,-61.4],[15.31,-61.39]],"stops":[]}',
              200,
            );
          }
          if (r.url.path.endsWith('/start')) {
            starts++;
            final body = jsonDecode(r.body) as Map<String, dynamic>;
            expect(body['vehicle_id'], 'bus42');
            expect(body['trip']['route_id'], 'other');
            expect(body['trip']['service_date'], '2026-10-09');
            return http.Response(jsonEncode(session()), 200);
          }
          return http.Response('{"state":"awaiting_position"}', 200);
        }),
      ),
      enrollment,
      local,
      location: StreamingLocation(positions.stream),
    );
    controller.bootstrap = {
      ...bootstrap(),
      'routes': [
        {'id': 'r', 'name': 'Route 1'},
        {'id': 'other', 'name': 'Route 2'},
      ],
    };
    await tester.pumpWidget(
      MaterialApp(
        home: PreparationScreen(controller: controller, onSignOut: () async {}),
      ),
    );
    await tester.enterText(find.widgetWithText(TextField, 'Bus ID'), 'bus42');
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pumpAndSettle();
    expect(suggestionQueries.single['vehicle_id'], 'bus42');
    await tester.ensureVisible(find.byType(DropdownButtonFormField<String>));
    expect(
      tester
          .widget<DropdownButtonFormField<String>>(
            find.byType(DropdownButtonFormField<String>),
          )
          .initialValue,
      'r',
    );
    expect(find.text('Route 1'), findsOneWidget);
    final dateField = find.widgetWithText(
      TextField,
      'Service date (YYYY-MM-DD)',
    );
    expect(tester.widget<TextField>(dateField).controller!.text, '2026-10-07');
    expect(starts, 0);
    expect(local.pendingStart, isNull);
    expect(controller.hasTrip, isFalse);

    await tester.tap(find.text('Route 1'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Route 2').last);
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pumpAndSettle();
    expect(suggestionQueries.last['route_id'], 'other');
    await tester.enterText(dateField, '2026-10-09');
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pumpAndSettle();
    expect(suggestionQueries.last['date'], '2026-10-09');
    expect(find.text('Route 2'), findsOneWidget);
    expect(tester.widget<TextField>(dateField).controller!.text, '2026-10-09');
    // All fields remain editable; selecting a departure is also explicit.
    final dropdown = find.byType(DropdownButtonFormField<Map<String, dynamic>>);
    await tester.ensureVisible(dropdown);
    await tester.tap(dropdown);
    await tester.pumpAndSettle();
    await tester.tap(find.text('10:00:00 · Town').last);
    await tester.pumpAndSettle();
    final requestsBeforeGps = suggestionQueries.length;
    await controller.previewGps();
    positions.add(
      Position(
        latitude: 15.3,
        longitude: -61.4,
        timestamp: DateTime.now(),
        accuracy: 5,
        altitude: 0,
        altitudeAccuracy: 0,
        heading: 0,
        headingAccuracy: 0,
        speed: 0,
        speedAccuracy: 0,
      ),
    );
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pumpAndSettle();
    expect(suggestionQueries.length, requestsBeforeGps);
    expect(find.text('10:00:00 · Town'), findsOneWidget);
    expect(starts, 0);
    final start = find.widgetWithText(FilledButton, 'Start trip');
    await tester.ensureVisible(start);
    await tester.tap(start);
    await tester.pumpAndSettle();
    expect(starts, 1);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
    controller.dispose();
    await positions.close();
  });

  testWidgets('late suggestions cannot overwrite route edits or a newer bus', (
    tester,
  ) async {
    final pending = <Completer<http.Response>>[];
    final queries = <Map<String, String>>[];
    final controller = DriverController(
      FleetApi(
        enrollment.server,
        enrollment.deviceId,
        enrollment.token,
        client: MockClient((r) async {
          if (r.url.path.endsWith('/suggestion')) {
            queries.add(r.url.queryParameters);
            final response = Completer<http.Response>();
            pending.add(response);
            return response.future;
          }
          if (r.url.path.endsWith('/departures')) {
            return http.Response(
              jsonEncode({
                'rows': [departure('trip2', 'other', '2026-10-08')],
                'total': 1,
              }),
              200,
            );
          }
          return http.Response(
            '{"path":[[15.3,-61.4],[15.31,-61.39]],"stops":[]}',
            200,
          );
        }),
      ),
      enrollment,
      LocalState.memory(),
      location: FakeLocation(),
    );
    controller.bootstrap = {
      ...bootstrap(),
      'routes': [
        {'id': 'r', 'name': 'Route 1'},
        {'id': 'other', 'name': 'Route 2'},
      ],
    };
    await tester.pumpWidget(
      MaterialApp(
        home: PreparationScreen(controller: controller, onSignOut: () async {}),
      ),
    );
    final bus = find.widgetWithText(TextField, 'Bus ID');
    await tester.enterText(bus, 'old-bus');
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pump();
    expect(pending.length, 1);
    await tester.tap(find.byType(DropdownButtonFormField<String>));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Route 2').last);
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pump();
    await tester.enterText(bus, 'new-bus');
    await tester.pump(const Duration(milliseconds: 500));
    await tester.pump();
    expect(queries.last['vehicle_id'], 'new-bus');
    expect(queries.last['route_id'], 'other');
    http.Response result(String route) => http.Response(
      jsonEncode({
        'dataset_id': 'dataset1',
        'service_date': '2026-10-08',
        'choice': departure(
          route == 'r' ? 'trip1' : 'trip2',
          route,
          '2026-10-08',
        ),
        'reason': 'Timetable suggestion.',
      }),
      200,
    );
    pending.last.complete(result('other'));
    await tester.pumpAndSettle();
    for (final old in pending.take(pending.length - 1)) {
      old.complete(result('r'));
    }
    await tester.pumpAndSettle();
    expect(find.text('Route 2'), findsOneWidget);
    expect(find.text('Route 1'), findsNothing);
    expect(tester.widget<TextField>(bus).controller!.text, 'new-bus');
    expect(controller.hasTrip, isFalse);
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
    controller.dispose();
  });

  testWidgets('trip preparation asks for a bus without an enrollment default', (
    tester,
  ) async {
    final controller = DriverController(
      FleetApi(enrollment.server, enrollment.deviceId, enrollment.token),
      enrollment,
      LocalState.memory(),
      location: FakeLocation(),
    );
    // A cached response from an older backend must not allocate a bus either.
    controller.bootstrap = {...bootstrap(), 'vehicle_id': 'old-enrolled-bus'};
    await tester.pumpWidget(
      MaterialApp(
        home: PreparationScreen(controller: controller, onSignOut: () async {}),
      ),
    );
    final bus = find.widgetWithText(TextField, 'Bus ID');
    expect(tester.widget<TextField>(bus).controller!.text, isEmpty);
    await tester.enterText(bus, 'different-bus');
    expect(tester.widget<TextField>(bus).controller!.text, 'different-bus');
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox());
    controller.dispose();
  });

  test(
    'one enrollment selects different buses on successive trip starts',
    () async {
      final starts = <Map<String, dynamic>>[];
      final local = LocalState.memory();
      final controller = DriverController(
        FleetApi(
          enrollment.server,
          enrollment.deviceId,
          enrollment.token,
          client: MockClient((request) async {
            if (request.url.path.endsWith('/start')) {
              final body = jsonDecode(request.body) as Map<String, dynamic>;
              starts.add(body);
              return http.Response(
                jsonEncode({
                  ...session(),
                  'id': body['request_id'],
                  'assignment': {
                    ...session()['assignment'] as Map<String, dynamic>,
                    'id': body['request_id'],
                    'vehicle_id': body['vehicle_id'],
                  },
                }),
                200,
              );
            }
            if (request.url.path.endsWith('/bootstrap')) {
              return http.Response(jsonEncode(bootstrap()), 200);
            }
            return http.Response('{"state":"awaiting_position"}', 200);
          }),
        ),
        enrollment,
        local,
        location: FakeLocation(),
      );
      controller.bootstrap = bootstrap();
      await controller.start(
        ' first-bus ',
        {'trip': ref},
        {'path': [], 'stops': []},
      );
      expect(local.session!['assignment']['vehicle_id'], 'first-bus');
      await controller.end();
      expect(controller.hasTrip, isFalse);
      await controller.start(
        'second-bus',
        {'trip': ref},
        {'path': [], 'stops': []},
      );
      expect(local.session!['assignment']['vehicle_id'], 'second-bus');
      expect(starts.map((request) => request['vehicle_id']).toList(), [
        'first-bus',
        'second-bus',
      ]);
      expect(starts.first['request_id'], isNot(starts.last['request_id']));
      expect(controller.enrollment.deviceId, enrollment.deviceId);
      controller.dispose();
    },
  );

  test('invalid bus IDs are rejected before creating a pending trip', () async {
    var requests = 0;
    final local = LocalState.memory();
    final controller = DriverController(
      FleetApi(
        enrollment.server,
        enrollment.deviceId,
        enrollment.token,
        client: MockClient((_) async {
          requests++;
          return http.Response('{}', 200);
        }),
      ),
      enrollment,
      local,
      location: FakeLocation(),
    );
    controller.bootstrap = bootstrap();
    await controller.start('bad bus', {'trip': ref}, {'path': [], 'stops': []});
    expect(requests, 0);
    expect(local.pendingStart, isNull);
    expect(controller.hasTrip, isFalse);
    expect(controller.error, contains('valid bus ID'));
    controller.dispose();
  });

  testWidgets(
    'enrollment preserves identity and handles rejection with keyboard open',
    (tester) async {
      tester.view.physicalSize = const Size(360, 640);
      tester.view.devicePixelRatio = 1;
      tester.view.viewInsets = const FakeViewPadding(bottom: 280);
      addTearDown(tester.view.reset);
      Enrollment? submitted;
      await tester.pumpWidget(
        MaterialApp(
          home: EnrollmentScreen(
            deviceId: 'generated-phone-id',
            onConnect: (value) async {
              submitted = value;
              throw ApiException(401, 'Device enrollment rejected.');
            },
          ),
        ),
      );
      for (final entry in {
        'Driver Name': 'James Smith',
        'Server URL': 'https://fleet.example',
        'Enrollment token': 'invalid-token',
      }.entries) {
        final field = find.widgetWithText(TextFormField, entry.key);
        await tester.scrollUntilVisible(
          field,
          100,
          scrollable: find.byType(Scrollable).first,
        );
        await tester.enterText(field, entry.value);
        await tester.pumpAndSettle();
      }
      await tester.scrollUntilVisible(
        find.byType(FilledButton),
        100,
        scrollable: find.byType(Scrollable).first,
      );
      await tester.pumpAndSettle();
      await tester.tap(find.byType(FilledButton));
      await tester.pumpAndSettle();
      expect(submitted?.driverId, 'James Smith');
      expect(submitted?.deviceId, 'generated-phone-id');
      expect(find.text('Device enrollment rejected.'), findsOneWidget);
      expect(tester.takeException(), isNull);
    },
  );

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
