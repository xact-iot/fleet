import 'dart:async';
import 'package:flutter/foundation.dart';
import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:geolocator/geolocator.dart';

class DriverController extends ChangeNotifier {
  final FleetApi api;
  final Enrollment enrollment;
  final LocalState local;
  final FleetLocation location;
  late final TelemetryOutbox _outbox = TelemetryOutbox(api, local);
  Map<String, dynamic>? bootstrap, status;
  Position? position;
  String? error, gpsError;
  bool busy = false, connected = false, _syncing = false, _disposed = false;
  DateTime? _lastQueued, _lastObserved, _statusReceived;
  StreamSubscription<Position>? _gps;
  Timer? _timer;
  DriverController(
    this.api,
    this.enrollment,
    this.local, {
    FleetLocation? location,
  }) : location =
           location ??
           FleetLocation(
             notificationTitle: 'Public bus trip in progress',
             notificationText:
                 'Reporting bus position. Open the app to end the trip.',
             notificationIcon: const AndroidResource(
               name: 'ic_bus',
               defType: 'drawable',
             ),
           );
  bool get hasTrip => local.session != null;
  bool get ending => local.pendingEnd;
  bool get reporting =>
      hasTrip &&
      !ending &&
      local.session!['ended_at'] == null &&
      !['completed', 'assignment_ended', 'ended'].contains(status?['state']);
  String get adherence {
    if (ending) return 'Trip ended';
    if (!hasTrip) return 'Ready to start';
    if (status?['state'] == 'completed') return 'Trip complete';
    if (status?['state'] == 'assignment_ended') return 'Trip expired';
    if (status?['state'] == 'off_route') return 'Off route';
    final observed = DateTime.tryParse(status?['observed_at'] as String? ?? '');
    final freshFor = Duration(
      seconds: (bootstrap?['max_age_seconds'] as int?) ?? 90,
    );
    if (!connected ||
        observed == null ||
        _statusReceived == null ||
        DateTime.now().difference(_statusReceived!) > freshFor ||
        DateTime.now().difference(observed) > freshFor ||
        status?['delay_seconds'] == null) {
      return 'Schedule unavailable';
    }
    final seconds = status!['delay_seconds'] as int;
    final minutes = (seconds.abs() / 60).round();
    if (minutes == 0) return 'On time';
    return '$minutes min ${seconds > 0 ? 'late' : 'early'}';
  }

  Future<void> initialize() async {
    try {
      bootstrap = await api.request('GET', '/api/driver/bootstrap');
      final remote = bootstrap!['session'] as Map<String, dynamic>?;
      if (local.session == null && remote != null) {
        local.session = remote;
        await local.save();
      }
      connected = true;
      if (hasTrip && local.trip == null) {
        final a = local.session!['assignment'] as Map<String, dynamic>;
        local.trip = await tripGeometry(
          a['trip'] as Map<String, dynamic>,
          local.session!['dataset_id'] as String,
        );
        await local.save();
      }
      await sync();
    } catch (e) {
      error = e.toString();
      connected = false;
    }
    if (hasTrip && reporting) {
      await retryGps();
    } else if (!hasTrip) {
      await previewGps();
    }
    _timer = Timer.periodic(const Duration(seconds: 10), (_) {
      unawaited(sync());
    });
    _notify();
  }

  Future<void> previewGps() async {
    try {
      await _watchGps(false);
    } catch (e) {
      gpsError = e.toString();
      _notify();
    }
  }

  Future<void> retryGps() async {
    try {
      await _watchGps(reporting);
      gpsError = null;
    } catch (e) {
      gpsError = e.toString();
    }
    _notify();
  }

  Future<void> _watchGps(bool active) async {
    await _gps?.cancel();
    _gps = null;
    await location.ensurePermission();
    if (_disposed) return;
    _gps = location
        .positions(reporting: active)
        .listen(
          (p) {
            position = p;
            gpsError = null;
            _notify();
            if (active &&
                reporting &&
                (_lastQueued == null ||
                    DateTime.now().difference(_lastQueued!) >=
                        const Duration(seconds: 10))) {
              unawaited(sync());
            }
          },
          onError: (Object e) {
            gpsError = 'GPS unavailable: $e';
            _notify();
          },
        );
  }

  Future<Map<String, dynamic>> suggestTrip(
    String vehicleId, {
    String? route,
    String? date,
  }) {
    final p = position;
    return api.request(
      'GET',
      '/api/driver/suggestion',
      query: {
        'vehicle_id': vehicleId.trim(),
        'route_id': ?route,
        'date': ?date,
        if (p != null) ...{
          'lat': '${p.latitude}',
          'lon': '${p.longitude}',
          'accuracy': '${p.accuracy}',
          'observed_at': p.timestamp.toUtc().toIso8601String(),
        },
      },
    );
  }

  Future<List<Map<String, dynamic>>> departures(
    String route,
    String date,
  ) async {
    final rows = <Map<String, dynamic>>[];
    var offset = 0;
    while (true) {
      final page = await api.request(
        'GET',
        '/api/driver/departures',
        query: {'route_id': route, 'date': date, 'offset': '$offset'},
      );
      final items = (page['rows'] as List).cast<Map<String, dynamic>>();
      rows.addAll(items);
      offset += items.length;
      if (offset >= (page['total'] as int) || items.isEmpty) return rows;
    }
  }

  Future<Map<String, dynamic>> tripGeometry(
    Map<String, dynamic> trip,
    String dataset,
  ) => api.request(
    'GET',
    '/api/driver/trip',
    query: {
      'dataset_id': dataset,
      'trip_id': trip['trip_id'] as String,
      'date': trip['service_date'] as String,
      'start_time': (trip['start_time'] as String?) ?? '',
    },
  );

  Future<void> start(
    String vehicleId,
    Map<String, dynamic> choice,
    Map<String, dynamic> geometry,
  ) async {
    if (busy || hasTrip) return;
    final bus = vehicleId.trim();
    if (!RegExp(r'^[A-Za-z0-9_-]{1,64}$').hasMatch(bus)) {
      error =
          'Enter a valid bus ID using letters, digits, underscores or hyphens.';
      _notify();
      return;
    }
    busy = true;
    error = null;
    _notify();
    try {
      await location.ensurePermission();
      local.pendingStart ??= {
        'request_id': newRequestId(),
        'driver_id': enrollment.driverId,
        'vehicle_id': bus,
        'dataset_id': geometry['dataset_id'] ?? bootstrap!['dataset_id'],
        'trip': choice['trip'],
      };
      local.trip = geometry;
      await local
          .save(); // Persist request identity before attempting the network.
      await _resolveStart();
      if (reporting) await _watchGps(true);
      await sync();
    } catch (e) {
      error = e.toString();
    } finally {
      busy = false;
      _notify();
    }
  }

  Future<void> _resolveStart() async {
    try {
      final session = await api.request(
        'POST',
        '/api/driver/start',
        body: local.pendingStart,
      );
      local.session = session;
      local.pendingStart = null;
      if (session['ended_at'] != null) {
        local.session = null;
        local.trip = null;
      }
      await local.save();
    } on ApiException catch (e) {
      // Definitive validation failures allow another departure to be selected.
      if ([400, 403, 409].contains(e.status)) {
        local.pendingStart = null;
        await local.save();
      }
      rethrow;
    }
  }

  Future<void> end() async {
    if (busy || !hasTrip) return;
    busy = true;
    _notify();
    try {
      local.pendingEnd = true;
      await local.save();
      await _gps?.cancel();
      _gps = null;
      await sync();
    } catch (e) {
      error = e.toString();
    } finally {
      busy = false;
      _notify();
    }
  }

  Future<void> sync() async {
    if (_syncing || _disposed) return;
    _syncing = true;
    try {
      if (local.pendingStart != null) {
        await _resolveStart();
        if (reporting) await _watchGps(true);
      }
      if (reporting && position != null) {
        final p = position!;
        final now = DateTime.now();
        final assignment = local.session!['assignment'] as Map<String, dynamic>;
        final since = DateTime.parse(assignment['valid_from'] as String);
        if ((_lastQueued == null ||
                now.difference(_lastQueued!) >= const Duration(seconds: 10)) &&
            (_lastObserved == null || p.timestamp.isAfter(_lastObserved!)) &&
            !p.timestamp.isBefore(since) &&
            now.difference(p.timestamp) < const Duration(seconds: 30)) {
          await _outbox.enqueue(
            sourceId: bootstrap?['source_id'] as String? ?? 'mobile',
            vehicleId: assignment['vehicle_id'] as String,
            assignmentId: assignment['id'] as String,
            observedAt: p.timestamp,
            lat: p.latitude,
            lon: p.longitude,
            accuracy: p.accuracy,
            speed: p.speed,
            bearing: p.heading,
          );
          _lastQueued = now;
          _lastObserved = p.timestamp;
        }
      }
      await _outbox.flush();
      if (hasTrip && ending && local.outbox.isEmpty) {
        await api.request(
          'POST',
          '/api/driver/session/${local.session!['id']}/end',
        );
        local.session = null;
        local.trip = null;
        local.pendingEnd = false;
        status = null;
        await local.save();
        bootstrap = await api.request('GET', '/api/driver/bootstrap');
        await previewGps();
      } else if (hasTrip) {
        status = await api.request(
          'GET',
          '/api/driver/session/${local.session!['id']}',
        );
        _statusReceived = DateTime.now();
        if (!reporting && _gps != null) {
          await _gps!.cancel();
          _gps = null;
        }
      } else {
        bootstrap = await api.request('GET', '/api/driver/bootstrap');
      }
      connected = true;
      error = null;
    } catch (e) {
      connected = false;
      error = e.toString();
    } finally {
      _syncing = false;
      _notify();
    }
  }

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _timer?.cancel();
    unawaited(_gps?.cancel());
    api.close();
    super.dispose();
  }
}
