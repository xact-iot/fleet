import 'dart:convert';
import 'dart:io';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:path_provider/path_provider.dart';
import 'package:uuid/uuid.dart';

class Enrollment {
  final String server, deviceId, token, driverId;
  const Enrollment(this.server, this.deviceId, this.token, this.driverId);
  Map<String, dynamic> toJson() => {
    'server': server,
    'device_id': deviceId,
    'token': token,
    'driver_id': driverId,
  };
  factory Enrollment.fromJson(Map<String, dynamic> j) => Enrollment(
    j['server'] as String,
    j['device_id'] as String,
    j['token'] as String,
    j['driver_id'] as String,
  );
}

class EnrollmentStore {
  final FlutterSecureStorage _secure = const FlutterSecureStorage();
  Future<String>? _deviceId;

  /// Identifies this installation without phone/SIM permissions. Keep it when
  /// signing out; clearing app data or reinstalling requires a new enrollment.
  Future<String> deviceId() => _deviceId ??= _loadDeviceId();

  Future<String> _loadDeviceId() async {
    final saved = await _secure.read(key: 'installation_device_id');
    if (saved != null && saved.isNotEmpty) return saved;
    final enrolled = await load();
    final id = enrolled?.deviceId ?? const Uuid().v4();
    await _secure.write(key: 'installation_device_id', value: id);
    return id;
  }

  Future<Enrollment?> load() async {
    final raw = await _secure.read(key: 'enrollment');
    return raw == null
        ? null
        : Enrollment.fromJson(jsonDecode(raw) as Map<String, dynamic>);
  }

  Future<void> save(Enrollment enrollment) =>
      _secure.write(key: 'enrollment', value: jsonEncode(enrollment.toJson()));
  Future<void> clear() => _secure.delete(key: 'enrollment');
}

/// One atomic snapshot contains both the session and outbox. Writes are
/// serialized to prevent a slow earlier write replacing a newer position.
class LocalState {
  final File? file;
  Map<String, dynamic>? session, pendingStart, trip;
  bool pendingEnd = false;
  int dropped = 0;
  final List<Map<String, dynamic>> outbox = [];
  Future<void> _writes = Future.value();
  LocalState.memory() : file = null;
  LocalState._(this.file);
  static Future<LocalState> open({Directory? directory}) async {
    final dir = directory ?? await getApplicationSupportDirectory();
    final state = LocalState._(File('${dir.path}/driver-state.json'));
    if (await state.file!.exists()) {
      final j =
          jsonDecode(await state.file!.readAsString()) as Map<String, dynamic>;
      state.session = j['session'] as Map<String, dynamic>?;
      state.pendingStart = j['pending_start'] as Map<String, dynamic>?;
      state.trip = j['trip'] as Map<String, dynamic>?;
      state.pendingEnd = j['pending_end'] == true;
      state.dropped = (j['dropped'] as int?) ?? 0;
      state.outbox.addAll((j['outbox'] as List).cast<Map<String, dynamic>>());
    }
    return state;
  }

  Future<void> save() {
    final snapshot = jsonEncode({
      'session': session,
      'pending_start': pendingStart,
      'trip': trip,
      'pending_end': pendingEnd,
      'dropped': dropped,
      'outbox': outbox,
    });
    final next = _writes.catchError((Object _) {}).then((_) async {
      if (file == null) return;
      final temp = File('${file!.path}.tmp');
      await temp.writeAsString(snapshot, flush: true);
      await temp.rename(file!.path);
    });
    _writes = next;
    return next;
  }
}
