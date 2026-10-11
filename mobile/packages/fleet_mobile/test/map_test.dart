import 'dart:math' as math;

import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:latlong2/latlong.dart';

void main() {
  testWidgets('bus arrow uses bearing and falls back to movement', (
    tester,
  ) async {
    Future<void> show(LatLng position, {double? heading}) => tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: FleetMap(
            path: const [LatLng(49.28, -123.12), LatLng(49.28, -123.119)],
            position: position,
            heading: heading,
          ),
        ),
      ),
    );

    void expectHeading(double degrees) {
      final arrow = find.byIcon(Icons.navigation);
      final rotation = tester.widget<Transform>(
        find.ancestor(of: arrow, matching: find.byType(Transform)).first,
      );
      final radians = degrees * math.pi / 180;
      expect(rotation.transform.entry(0, 0), closeTo(math.cos(radians), 0.001));
      expect(rotation.transform.entry(1, 0), closeTo(math.sin(radians), 0.001));
    }

    const origin = LatLng(49.28, -123.12);
    const east = LatLng(49.28, -123.119);
    await show(origin, heading: 270);
    expectHeading(270);
    await show(east);
    expectHeading(90);
    await show(east, heading: -1);
    expectHeading(90);
    await show(const LatLng(49.280001, -123.119));
    expectHeading(90);
    // Zero is a valid northward bearing, not an absent value.
    await show(east, heading: 0);
    expectHeading(0);
    await tester.pumpWidget(const SizedBox());
  });
}
