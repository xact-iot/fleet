import 'package:flutter/foundation.dart';
import 'package:geolocator/geolocator.dart';

class FleetLocation {
  final String notificationTitle, notificationText;
  final AndroidResource notificationIcon;
  FleetLocation({
    this.notificationTitle = 'Fleet trip in progress',
    this.notificationText = 'Reporting position. Open the app to end the trip.',
    this.notificationIcon = const AndroidResource(
      name: 'ic_launcher',
      defType: 'mipmap',
    ),
  });
  Future<void> ensurePermission() async {
    if (!await Geolocator.isLocationServiceEnabled()) {
      throw StateError('Turn on location services, then retry.');
    }
    var permission = await Geolocator.checkPermission();
    if (permission == LocationPermission.denied) {
      permission = await Geolocator.requestPermission();
    }
    if (permission == LocationPermission.deniedForever) {
      throw StateError(
        'Allow location access in Android app settings, then retry.',
      );
    }
    if (permission == LocationPermission.denied) {
      throw StateError('Location permission is required for a trip.');
    }
  }

  Stream<Position> positions({required bool reporting}) {
    final LocationSettings settings =
        defaultTargetPlatform == TargetPlatform.android
        ? AndroidSettings(
            accuracy: LocationAccuracy.high,
            distanceFilter: 0,
            intervalDuration: const Duration(seconds: 5),
            foregroundNotificationConfig: reporting
                ? ForegroundNotificationConfig(
                    notificationTitle: notificationTitle,
                    notificationText: notificationText,
                    notificationIcon: notificationIcon,
                    enableWakeLock: true,
                    setOngoing: true,
                  )
                : null,
          )
        : const LocationSettings(
            accuracy: LocationAccuracy.high,
            distanceFilter: 0,
          );
    return Geolocator.getPositionStream(locationSettings: settings);
  }
}
