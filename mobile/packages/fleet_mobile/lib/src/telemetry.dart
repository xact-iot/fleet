import 'package:uuid/uuid.dart';
import 'api.dart';
import 'storage.dart';

String newRequestId() => const Uuid().v4();

class TelemetryOutbox {
  final FleetApi api;
  final LocalState state;
  bool _flushing = false;
  TelemetryOutbox(this.api, this.state);

  Future<void> enqueue({
    required String sourceId,
    required String vehicleId,
    required String assignmentId,
    required DateTime observedAt,
    required double lat,
    required double lon,
    double? accuracy,
    double? speed,
    double? bearing,
  }) async {
    final id = newRequestId();
    final event = <String, dynamic>{
      'schema_version': 1,
      'event_id': id,
      'source_id': sourceId,
      'producer_epoch': assignmentId,
      'sequence_no': observedAt.millisecondsSinceEpoch,
      'type': 'vehicle_observation',
      'observed_at': observedAt.toUtc().toIso8601String(),
      'position': {
        'vehicle_id': vehicleId,
        'assignment_id': assignmentId,
        'lat': lat,
        'lon': lon,
        if (accuracy != null && accuracy.isFinite && accuracy >= 0)
          'accuracy_m': accuracy,
        if (speed != null && speed.isFinite && speed >= 0 && speed <= 60)
          'speed_mps': speed,
        if (bearing != null &&
            bearing.isFinite &&
            bearing >= 0 &&
            bearing <= 360)
          'bearing_deg': bearing,
      },
    };
    state.outbox.add({
      'version': 1,
      'batch_id': id,
      'events': [event],
    });
    if (state.outbox.length > 8640) {
      state.outbox.removeAt(0);
      state.dropped++;
    }
    await state.save();
  }

  /// Retry exactly the saved payload. Remove only acknowledged or permanently
  /// invalid reports. Authentication and network failures retain the outbox.
  Future<void> flush({DateTime? now, int limit = 50}) async {
    if (_flushing) return;
    _flushing = true;
    try {
      for (var n = 0; n < limit && state.outbox.isNotEmpty; n++) {
        final batch = state.outbox.first;
        final event = (batch['events'] as List).first as Map<String, dynamic>;
        final at = DateTime.parse(event['observed_at'] as String);
        if ((now ?? DateTime.now()).difference(at) >
            const Duration(hours: 24)) {
          state.outbox.removeAt(0);
          state.dropped++;
          await state.save();
          continue;
        }
        try {
          final reply = await api.request(
            'POST',
            '/api/telemetry',
            body: batch,
          );
          if (reply['ok'] != true) {
            throw ApiException(503, 'Position acknowledgement unavailable.');
          }
        } on ApiException catch (e) {
          if (e.status != 400 && e.status != 403) rethrow;
          state.dropped++;
        }
        state.outbox.removeAt(0);
        await state.save();
      }
    } finally {
      _flushing = false;
    }
  }
}
