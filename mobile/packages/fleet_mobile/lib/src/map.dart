import 'dart:math' as math;
import 'package:flutter/material.dart';
import 'package:flutter_map/flutter_map.dart';
import 'package:latlong2/latlong.dart';

class FleetMap extends StatefulWidget {
  final List<LatLng> path;
  final List<LatLng> stops;
  final LatLng? position;

  /// Degrees clockwise from north; null when the location source has no course.
  final double? heading;
  final String userAgentPackageName, attribution;
  const FleetMap({
    super.key,
    required this.path,
    this.stops = const [],
    this.position,
    this.heading,
    this.userAgentPackageName = 'com.fleettracking.mobile',
    this.attribution = '© OpenStreetMap contributors',
  });
  @override
  State<FleetMap> createState() => _FleetMapState();
}

class _FleetMapState extends State<FleetMap> {
  final _map = MapController();
  bool _ready = false, _follow = true;
  double _heading = 0;
  LatLng? _directionOrigin;

  @override
  void initState() {
    super.initState();
    _updateHeading();
  }

  void _updateHeading() {
    final position = widget.position;
    if (position == null) return;
    final heading = widget.heading;
    if (heading != null && heading.isFinite && heading >= 0 && heading <= 360) {
      _heading = heading % 360;
      _directionOrigin = position;
    } else if (_directionOrigin != null &&
        const Distance()(_directionOrigin!, position) >= 3) {
      // Ignore small GPS jitter and retain the last course while stationary.
      _heading = const Distance().bearing(_directionOrigin!, position) % 360;
      _directionOrigin = position;
    } else {
      _directionOrigin ??= position;
    }
  }

  @override
  void didUpdateWidget(FleetMap oldWidget) {
    super.didUpdateWidget(oldWidget);
    _updateHeading();
    if (_ready &&
        _follow &&
        widget.position != null &&
        widget.position != oldWidget.position) {
      _map.move(widget.position!, _map.camera.zoom);
    }
  }

  @override
  void dispose() {
    _map.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => Stack(
    children: [
      FlutterMap(
        mapController: _map,
        options: MapOptions(
          initialCenter:
              widget.position ??
              (widget.path.isNotEmpty ? widget.path.first : const LatLng(0, 0)),
          initialZoom: 15,
          initialCameraFit: widget.position == null && widget.path.length >= 2
              ? CameraFit.bounds(
                  bounds: LatLngBounds.fromPoints(widget.path),
                  padding: const EdgeInsets.all(40),
                )
              : null,
          onMapReady: () => _ready = true,
          onPositionChanged: (_, hasGesture) {
            if (hasGesture && _follow) setState(() => _follow = false);
          },
        ),
        children: [
          TileLayer(
            urlTemplate: const String.fromEnvironment(
              'MAP_TILE_URL',
              defaultValue: 'https://tile.openstreetmap.org/{z}/{x}/{y}.png',
            ),
            userAgentPackageName: widget.userAgentPackageName,
          ),
          PolylineLayer(
            polylines: [
              Polyline(
                points: widget.path,
                color: const Color(0xff2563eb),
                strokeWidth: 5,
              ),
            ],
          ),
          MarkerLayer(
            markers: [
              for (final stop in widget.stops)
                Marker(
                  point: stop,
                  width: 14,
                  height: 14,
                  child: Container(
                    decoration: BoxDecoration(
                      color: Colors.white,
                      shape: BoxShape.circle,
                      border: Border.all(
                        color: const Color(0xff2563eb),
                        width: 3,
                      ),
                    ),
                  ),
                ),
              if (widget.position != null)
                Marker(
                  point: widget.position!,
                  width: 42,
                  height: 42,
                  rotate: false,
                  child: Transform.rotate(
                    angle: _heading * math.pi / 180,
                    child: const Icon(
                      Icons.navigation,
                      color: Color(0xff102f50),
                      size: 38,
                    ),
                  ),
                ),
            ],
          ),
        ],
      ),
      Positioned(
        right: 16,
        bottom: 38,
        child: FloatingActionButton.small(
          heroTag: null,
          tooltip: 'Follow bus position',
          onPressed: widget.position == null
              ? null
              : () {
                  setState(() => _follow = true);
                  _map.move(widget.position!, 16);
                },
          child: Icon(_follow ? Icons.my_location : Icons.location_searching),
        ),
      ),
      Positioned(
        left: 8,
        right: 8,
        bottom: 8,
        child: Align(
          alignment: Alignment.bottomRight,
          child: ColoredBox(
            color: Colors.white,
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 2),
              child: Text(
                widget.attribution,
                style: const TextStyle(fontSize: 10),
              ),
            ),
          ),
        ),
      ),
    ],
  );
}
