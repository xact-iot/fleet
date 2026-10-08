import 'package:flutter/material.dart';
import 'package:fleet_mobile/fleet_mobile.dart';
import 'package:latlong2/latlong.dart';
import 'driver_controller.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(const BusDriverApp());
}

class BusDriverApp extends StatelessWidget {
  const BusDriverApp({super.key});
  @override
  Widget build(BuildContext context) => MaterialApp(
    title: 'Bus Driver',
    debugShowCheckedModeBanner: false,
    theme: ThemeData(
      colorScheme: ColorScheme.fromSeed(seedColor: const Color(0xff153c5c)),
      scaffoldBackgroundColor: const Color(0xfff5f7fa),
      useMaterial3: true,
      inputDecorationTheme: const InputDecorationTheme(
        border: OutlineInputBorder(),
      ),
      filledButtonTheme: FilledButtonThemeData(
        style: FilledButton.styleFrom(minimumSize: const Size.fromHeight(56)),
      ),
    ),
    home: const DriverHome(),
  );
}

class DriverHome extends StatefulWidget {
  const DriverHome({super.key});
  @override
  State<DriverHome> createState() => _DriverHomeState();
}

class _DriverHomeState extends State<DriverHome> {
  final _enrollments = EnrollmentStore();
  DriverController? _controller;
  LocalState? _local;
  String? _error;
  bool _loading = true;
  @override
  void initState() {
    super.initState();
    _restore();
  }

  Future<void> _restore() async {
    try {
      _local = await LocalState.open();
      final enrolled = await _enrollments.load();
      if (enrolled != null) await _connect(enrolled, persist: false);
    } catch (e) {
      _error = e.toString();
    }
    if (mounted) setState(() => _loading = false);
  }

  Future<void> _connect(Enrollment e, {bool persist = true}) async {
    final api = FleetApi(e.server, e.deviceId, e.token);
    if (persist) {
      try {
        await api.request('GET', '/api/driver/bootstrap');
        await _enrollments.save(e);
      } catch (_) {
        api.close();
        rethrow;
      }
    }
    final c = DriverController(api, e, _local!);
    _controller = c;
    if (mounted) setState(() {});
    await c.initialize();
  }

  Future<void> _signOut() async {
    final c = _controller!;
    if (c.hasTrip ||
        c.local.pendingStart != null ||
        c.local.outbox.isNotEmpty) {
      return;
    }
    await _enrollments.clear();
    c.dispose();
    if (mounted) setState(() => _controller = null);
  }

  @override
  void dispose() {
    _controller?.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    if (_loading) {
      return const Scaffold(body: Center(child: CircularProgressIndicator()));
    }
    if (_local == null) {
      return Scaffold(
        appBar: AppBar(title: const Text('Bus Driver')),
        body: Padding(
          padding: const EdgeInsets.all(24),
          child: Text(
            'Cannot read saved trip data. Restart the app to retry.\n$_error',
          ),
        ),
      );
    }
    final c = _controller;
    if (c == null) {
      return EnrollmentScreen(onConnect: _connect, initialError: _error);
    }
    return ListenableBuilder(
      listenable: c,
      builder: (context, _) => c.hasTrip
          ? TripScreen(controller: c)
          : PreparationScreen(
              key: ValueKey(c.bootstrap?['dataset_id']),
              controller: c,
              onSignOut: _signOut,
            ),
    );
  }
}

class EnrollmentScreen extends StatefulWidget {
  final Future<void> Function(Enrollment) onConnect;
  final String? initialError;
  const EnrollmentScreen({
    super.key,
    required this.onConnect,
    this.initialError,
  });
  @override
  State<EnrollmentScreen> createState() => _EnrollmentScreenState();
}

class _EnrollmentScreenState extends State<EnrollmentScreen> {
  final _form = GlobalKey<FormState>();
  final _server = TextEditingController(
    text: const String.fromEnvironment('SERVER_URL'),
  );
  final _device = TextEditingController(),
      _token = TextEditingController(),
      _driver = TextEditingController();
  bool _busy = false;
  String? _error;
  @override
  void dispose() {
    for (final c in [_server, _device, _token, _driver]) {
      c.dispose();
    }
    super.dispose();
  }

  Future<void> _submit() async {
    if (!_form.currentState!.validate()) return;
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await widget.onConnect(
        Enrollment(
          _server.text.trim(),
          _device.text.trim(),
          _token.text.trim(),
          _driver.text.trim(),
        ),
      );
    } catch (e) {
      if (mounted) setState(() => _error = e.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('Bus Driver')),
    body: Center(
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 480),
        child: Form(
          key: _form,
          child: ListView(
            padding: const EdgeInsets.all(24),
            shrinkWrap: true,
            children: [
              const Text(
                'Identify yourself',
                style: TextStyle(fontSize: 28, fontWeight: FontWeight.bold),
              ),
              const Padding(
                padding: EdgeInsets.symmetric(vertical: 16),
                child: Text(
                  'Use the device ID and enrollment token provided by your operator.',
                ),
              ),
              _field(_driver, 'Driver ID'),
              const SizedBox(height: 16),
              _field(_server, 'Server URL', keyboard: TextInputType.url),
              const SizedBox(height: 16),
              _field(_device, 'Device ID'),
              const SizedBox(height: 16),
              _field(_token, 'Enrollment token', secret: true),
              const SizedBox(height: 16),
              if (_error ?? widget.initialError case final String e)
                Padding(
                  padding: const EdgeInsets.only(bottom: 16),
                  child: Text(e, style: const TextStyle(color: Colors.red)),
                ),
              FilledButton(
                onPressed: _busy ? null : _submit,
                child: Text(_busy ? 'Connecting…' : 'Continue'),
              ),
            ],
          ),
        ),
      ),
    ),
  );
  Widget _field(
    TextEditingController c,
    String label, {
    bool secret = false,
    TextInputType? keyboard,
  }) => TextFormField(
    controller: c,
    enabled: !_busy,
    obscureText: secret,
    autocorrect: false,
    enableSuggestions: false,
    keyboardType: keyboard,
    decoration: InputDecoration(labelText: label),
    validator: (v) =>
        v == null || v.trim().isEmpty ? '$label is required' : null,
  );
}

class PreparationScreen extends StatefulWidget {
  final DriverController controller;
  final Future<void> Function() onSignOut;
  const PreparationScreen({
    super.key,
    required this.controller,
    required this.onSignOut,
  });
  @override
  State<PreparationScreen> createState() => _PreparationScreenState();
}

class _PreparationScreenState extends State<PreparationScreen> {
  late final _bus = TextEditingController(
    text: widget.controller.bootstrap?['vehicle_id'] as String? ?? '',
  );
  late final _date = TextEditingController(
    text: widget.controller.bootstrap?['service_date'] as String? ?? '',
  );
  String? _route, _error;
  List<Map<String, dynamic>> _departures = [];
  Map<String, dynamic>? _choice, _geometry;
  bool _loading = false;
  int _request = 0;
  @override
  void dispose() {
    _bus.dispose();
    _date.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    if (_route == null) return;
    final request = ++_request;
    setState(() {
      _loading = true;
      _choice = null;
      _geometry = null;
      _error = null;
      _departures = [];
    });
    try {
      final rows = await widget.controller.departures(
        _route!,
        _date.text.trim(),
      );
      if (!mounted || request != _request) return;
      // Show the server's explicit GTFS time, including departures after 24:00.
      setState(
        () => _departures = rows
            .where(
              (r) =>
                  (r['end_at'] as int) + 7200000 >
                  DateTime.now().millisecondsSinceEpoch,
            )
            .toList(),
      );
    } catch (e) {
      if (mounted && request == _request) setState(() => _error = e.toString());
    } finally {
      if (mounted && request == _request) setState(() => _loading = false);
    }
  }

  Future<void> _select(Map<String, dynamic>? choice) async {
    if (choice == null) return;
    final request = ++_request;
    setState(() {
      _choice = choice;
      _geometry = null;
      _loading = true;
      _error = null;
    });
    try {
      final geometry = await widget.controller.tripGeometry(
        choice['trip'] as Map<String, dynamic>,
        widget.controller.bootstrap!['dataset_id'] as String,
      );
      if (mounted && request == _request) setState(() => _geometry = geometry);
    } catch (e) {
      if (mounted && request == _request) setState(() => _error = e.toString());
    } finally {
      if (mounted && request == _request) setState(() => _loading = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = widget.controller;
    final locked = c.busy || c.local.pendingStart != null;
    final routes =
        (c.bootstrap?['routes'] as List?)?.cast<Map<String, dynamic>>() ?? [];
    if (_date.text.isEmpty && c.bootstrap != null) {
      _date.text = c.bootstrap!['service_date'] as String;
    }
    if (_bus.text.isEmpty && c.bootstrap != null) {
      _bus.text = c.bootstrap!['vehicle_id'] as String;
    }
    return Scaffold(
      appBar: AppBar(
        title: const Text('Prepare trip'),
        actions: [
          IconButton(
            tooltip: 'Change driver or device',
            onPressed: locked || c.local.outbox.isNotEmpty
                ? null
                : widget.onSignOut,
            icon: const Icon(Icons.logout),
          ),
        ],
      ),
      body: ListView(
        padding: const EdgeInsets.all(20),
        children: [
          Text(
            'Driver ${c.enrollment.driverId}',
            style: Theme.of(context).textTheme.titleMedium,
          ),
          const SizedBox(height: 20),
          if (_error ?? c.error case final String e)
            Notice(
              e,
              onRetry: () async {
                await c.sync();
                if (c.local.pendingStart == null) await _load();
              },
            ),
          if (c.bootstrap == null && c.error == null)
            const LinearProgressIndicator(),
          TextField(
            controller: _bus,
            enabled: !locked,
            decoration: const InputDecoration(labelText: 'Bus ID'),
          ),
          const SizedBox(height: 16),
          DropdownButtonFormField<String>(
            initialValue: _route,
            isExpanded: true,
            decoration: const InputDecoration(labelText: 'Route'),
            items: routes
                .map(
                  (r) => DropdownMenuItem(
                    value: r['id'] as String,
                    child: Text(
                      r['name'] as String,
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                )
                .toList(),
            onChanged: locked
                ? null
                : (v) {
                    _route = v;
                    _load();
                  },
          ),
          const SizedBox(height: 16),
          TextField(
            controller: _date,
            enabled: !locked,
            keyboardType: TextInputType.datetime,
            decoration: InputDecoration(
              labelText: 'Service date (YYYY-MM-DD)',
              suffixIcon: IconButton(
                tooltip: 'Load departures',
                onPressed: locked ? null : _load,
                icon: const Icon(Icons.refresh),
              ),
            ),
            onSubmitted: (_) => _load(),
          ),
          const SizedBox(height: 16),
          DropdownButtonFormField<Map<String, dynamic>>(
            key: ValueKey('$_route/${_date.text}/${_departures.hashCode}'),
            initialValue: _choice,
            isExpanded: true,
            decoration: const InputDecoration(
              labelText: 'Scheduled start time',
            ),
            items: _departures
                .map(
                  (r) => DropdownMenuItem(
                    value: r,
                    child: Text(
                      '${r['departure']} · ${r['destination']}',
                      overflow: TextOverflow.ellipsis,
                    ),
                  ),
                )
                .toList(),
            onChanged: locked || _loading ? null : _select,
          ),
          if (_loading)
            const Padding(
              padding: EdgeInsets.all(12),
              child: LinearProgressIndicator(),
            ),
          if (!_loading && _route != null && _departures.isEmpty)
            const Padding(
              padding: EdgeInsets.all(12),
              child: Text('No departures for this route and service date.'),
            ),
          if (_geometry != null)
            Padding(
              padding: const EdgeInsets.symmetric(vertical: 16),
              child: SizedBox(
                height: 260,
                child: ClipRRect(
                  borderRadius: BorderRadius.circular(16),
                  child: buildMap(_geometry!, c),
                ),
              ),
            ),
          if (c.gpsError != null) Notice(c.gpsError!, onRetry: c.retryGps),
          const SizedBox(height: 16),
          FilledButton.icon(
            onPressed:
                locked || _choice == null || _geometry == null || _loading
                ? null
                : () => c.start(_bus.text, _choice!, _geometry!),
            icon: const Icon(Icons.play_arrow),
            label: Text(
              c.local.pendingStart != null
                  ? 'Confirming trip start…'
                  : c.busy
                  ? 'Starting…'
                  : 'Start trip',
            ),
          ),
          if (c.local.pendingStart != null)
            TextButton(
              onPressed: c.sync,
              child: const Text('Retry trip start'),
            ),
          const SizedBox(height: 12),
          const Text(
            'Choose a departure while parked. Bus ID must match this device’s enrollment.',
          ),
        ],
      ),
    );
  }
}

Widget buildMap(Map<String, dynamic> geometry, DriverController c) => FleetMap(
  userAgentPackageName: 'com.fleettracking.public_bus_driver',
  attribution: const String.fromEnvironment(
    'MAP_ATTRIBUTION',
    defaultValue: '© OpenStreetMap contributors',
  ),
  path: ((geometry['path'] as List?) ?? [])
      .map((p) => LatLng((p[0] as num).toDouble(), (p[1] as num).toDouble()))
      .toList(),
  stops: ((geometry['stops'] as List?) ?? [])
      .map(
        (s) =>
            LatLng((s['lat'] as num).toDouble(), (s['lon'] as num).toDouble()),
      )
      .toList(),
  position: c.position == null
      ? null
      : LatLng(c.position!.latitude, c.position!.longitude),
);

class TripScreen extends StatelessWidget {
  final DriverController controller;
  const TripScreen({super.key, required this.controller});
  Future<void> _end(BuildContext context) async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('End this trip?'),
        content: const Text('Position reporting will stop.'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('Keep driving'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: const Text('End trip'),
          ),
        ],
      ),
    );
    if (confirmed == true) await controller.end();
  }

  @override
  Widget build(BuildContext context) {
    final c = controller;
    final geometry = c.local.trip;
    return PopScope(
      canPop: false,
      child: Scaffold(
        appBar: AppBar(
          leading: PopupMenuButton<String>(
            tooltip: 'Trip menu',
            icon: const Icon(Icons.menu),
            onSelected: (v) {
              if (v == 'end') _end(context);
              if (v == 'gps') c.retryGps();
              if (v == 'retry') c.sync();
            },
            itemBuilder: (_) => [
              const PopupMenuItem(
                value: 'retry',
                child: Text('Retry connection'),
              ),
              const PopupMenuItem(value: 'gps', child: Text('Retry GPS')),
              PopupMenuItem(
                value: 'end',
                enabled: !c.busy && !c.ending,
                child: const Text('End trip'),
              ),
            ],
          ),
          title: SizedBox(
            width: double.infinity,
            child: FittedBox(
              fit: BoxFit.scaleDown,
              alignment: Alignment.centerRight,
              child: Text(
                c.adherence,
                style: const TextStyle(
                  fontSize: 32,
                  fontWeight: FontWeight.w700,
                ),
              ),
            ),
          ),
          centerTitle: false,
        ),
        body: Column(
          children: [
            if (c.ending)
              Notice(
                'Trip ended on this phone. Waiting for server confirmation (${c.local.outbox.length} reports pending).',
                onRetry: c.sync,
              )
            else if (c.gpsError != null)
              Notice(c.gpsError!, onRetry: c.retryGps)
            else if (!c.connected || c.error != null)
              Notice(
                'Connection unavailable · ${c.local.outbox.length} positions saved',
                onRetry: c.sync,
              ),
            Expanded(
              child: geometry == null
                  ? const Center(
                      child: Text(
                        'Route unavailable. Retry connection from the menu.',
                      ),
                    )
                  : buildMap(geometry, c),
            ),
            SafeArea(
              top: false,
              child: Padding(
                padding: const EdgeInsets.symmetric(
                  horizontal: 16,
                  vertical: 12,
                ),
                child: Row(
                  children: [
                    Expanded(
                      child: Text(
                        '${geometry?['route_name'] ?? ''} · ${geometry?['destination'] ?? ''}',
                        maxLines: 2,
                      ),
                    ),
                    const SizedBox(width: 12),
                    Text(
                      'Bus ${(c.local.session!['assignment'] as Map)['vehicle_id']}',
                    ),
                  ],
                ),
              ),
            ),
            if (c.local.dropped > 0)
              Padding(
                padding: const EdgeInsets.all(8),
                child: Text(
                  '${c.local.dropped} expired or rejected position reports discarded.',
                ),
              ),
          ],
        ),
      ),
    );
  }
}

class Notice extends StatelessWidget {
  final String text;
  final Future<void> Function() onRetry;
  const Notice(this.text, {super.key, required this.onRetry});
  @override
  Widget build(BuildContext context) => Material(
    color: const Color(0xffffedc9),
    child: Padding(
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
      child: Row(
        children: [
          Expanded(child: Text(text)),
          TextButton(onPressed: onRetry, child: const Text('Retry')),
        ],
      ),
    ),
  );
}
