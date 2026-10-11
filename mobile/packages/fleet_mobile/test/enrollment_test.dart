import 'dart:convert';
import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  setUp(() => FlutterSecureStorage.setMockInitialValues({}));

  test('installation ID survives restart and sign-out', () async {
    final first = EnrollmentStore();
    final ids = await Future.wait([first.deviceId(), first.deviceId()]);
    expect(
      ids[0],
      matches(
        RegExp(
          r'^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$',
        ),
      ),
    );
    expect(ids[0], ids[1]);
    await first.save(
      Enrollment('https://fleet.example', ids[0], 'token', 'James'),
    );
    await first.clear();
    expect(await EnrollmentStore().load(), isNull);
    expect(await EnrollmentStore().deviceId(), ids[0]);
  });

  test('upgrade retains an existing operator-assigned ID', () async {
    const enrolled = Enrollment(
      'https://fleet.example',
      'phone_james',
      'token',
      'James',
    );
    FlutterSecureStorage.setMockInitialValues({
      'enrollment': jsonEncode(enrolled.toJson()),
    });
    expect(await EnrollmentStore().deviceId(), 'phone_james');
  });
}
