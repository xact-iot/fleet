import 'dart:async';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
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
  String _deviceId = '';
  bool _loading = true;
  @override
  void initState() {
    super.initState();
    _restore();
  }

  Future<void> _restore() async {
    try {
      _local = await LocalState.open();
      _deviceId = await _enrollments.deviceId();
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
      return EnrollmentScreen(
        onConnect: _connect,
        initialError: _error,
        deviceId: _deviceId,
      );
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
  final String deviceId;
  const EnrollmentScreen({
    super.key,
    required this.onConnect,
    this.initialError,
    this.deviceId = '',
  });
  @override
  State<EnrollmentScreen> createState() => _EnrollmentScreenState();
}

class _EnrollmentScreenState extends State<EnrollmentScreen> {
  final _form = GlobalKey<FormState>();
  final _server = TextEditingController(
    text: const String.fromEnvironment('SERVER_URL'),
  );
  late final _device = TextEditingController(text: widget.deviceId);
  final _token = TextEditingController(), _driver = TextEditingController();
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
                  'Give your device ID to your operator to enroll this phone, then enter the token they provide.',
                ),
              ),
              _field(_driver, 'Driver Name'),
              const SizedBox(height: 16),
              _field(_server, 'Server URL', keyboard: TextInputType.url),
              const SizedBox(height: 16),
              _field(
                _device,
                'Device ID',
                helper:
                    'Generated for this installation. Use an existing operator ID if supplied.',
                suffix: IconButton(
                  tooltip: 'Copy device ID',
                  onPressed: _busy
                      ? null
                      : () async {
                          await Clipboard.setData(
                            ClipboardData(text: _device.text.trim()),
                          );
                          if (context.mounted) {
                            ScaffoldMessenger.of(context).showSnackBar(
                              const SnackBar(content: Text('Device ID copied')),
                            );
                          }
                        },
                  icon: const Icon(Icons.copy),
                ),
              ),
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
    String? helper,
    Widget? suffix,
  }) => TextFormField(
    controller: c,
    enabled: !_busy,
    obscureText: secret,
    autocorrect: false,
    enableSuggestions: false,
    keyboardType: keyboard,
    decoration: InputDecoration(
      labelText: label,
      helperText: helper,
      helperMaxLines: 3,
      suffixIcon: suffix,
    ),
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
    text: widget.controller.local.pendingStart?['vehicle_id'] as String? ?? '',
  );
  late final _date = TextEditingController(
    text: widget.controller.bootstrap?['service_date'] as String? ?? '',
  );
  String? _route, _error, _suggestion, _dataset;
  bool _routeEdited = false, _dateEdited = false, _departureEdited = false;
  bool _ready = false, _gpsAvailable = false;
  late bool _followMode =
      widget.controller.local.pendingStart?['follow'] != null;
  bool _followFresh = false;
  String? _followSource;
  Map<String, dynamic>? _follow;
  Timer? _suggestTimer;
  List<Map<String, dynamic>> _departures = [];
  Map<String, dynamic>? _choice, _geometry;
  bool _loading = false;
  int _request = 0;

  @override
  void initState() {
    super.initState();
    _ready = widget.controller.bootstrap != null;
    _gpsAvailable = _hasFreshGps;
    widget.controller.addListener(_controllerChanged);
  }

  bool get _hasFreshGps {
    final p = widget.controller.position;
    return p != null &&
        p.accuracy <= 100 &&
        DateTime.now().difference(p.timestamp).abs() <=
            const Duration(minutes: 1);
  }

  void _controllerChanged() {
    if (!mounted) return;
    final becameReady = !_ready && widget.controller.bootstrap != null;
    final gotGps = !_gpsAvailable && _hasFreshGps;
    _ready = widget.controller.bootstrap != null;
    _gpsAvailable = _hasFreshGps;
    if ((becameReady || gotGps && !_followMode) &&
        !_departureEdited &&
        !widget.controller.busy &&
        _bus.text.trim().isNotEmpty &&
        widget.controller.local.pendingStart == null) {
      _queueSuggestion();
    }
  }

  void _queueSuggestion() {
    _suggestTimer?.cancel();
    ++_request; // Invalidate responses as soon as any field changes.
    setState(() {
      _choice = null;
      _geometry = null;
      _suggestion = null;
      _followFresh = false;
      _error = null;
      _loading = true;
    });
    _suggestTimer = Timer(const Duration(milliseconds: 400), () {
      _suggestTimer = null;
      unawaited(_infer());
    });
  }

  Future<void> _infer() async {
    final c = widget.controller;
    final bus = _bus.text.trim();
    if ((_followMode
            ? bus.isEmpty || bus.length > 256
            : !RegExp(r'^[A-Za-z0-9_-]{1,64}$').hasMatch(bus)) ||
        c.bootstrap == null) {
      if (_route != null && c.bootstrap != null) {
        await _load();
      } else if (mounted) {
        setState(() => _loading = false);
      }
      return;
    }
    final request = ++_request;
    setState(() => _loading = true);
    try {
      final result = _followMode
          ? await c.liveBus(bus, source: _followSource)
          : await c.suggestTrip(
              bus,
              route: _routeEdited ? _route : null,
              date: _dateEdited ? _date.text.trim() : null,
            );
      if (!mounted || request != _request) return;
      final suggested = result['choice'] as Map<String, dynamic>?;
      final trip = suggested?['trip'] as Map<String, dynamic>?;
      setState(() {
        _dataset = result['dataset_id'] as String;
        if (!_dateEdited) _date.text = result['service_date'] as String;
        if (!_routeEdited) {
          _route = (trip?['route_id'] ?? result['route_id']) as String?;
        }
        _suggestion = result['reason'] as String;
        if (_followMode) {
          _follow = result['follow'] as Map<String, dynamic>;
          _followFresh = result['fresh'] == true;
          if (!_followFresh) {
            _suggestion = 'Feed stale. Refresh the suggestion before starting.';
          }
        }
        _departures = [];
      });
      if (_followMode) c.showFollowPosition(result);
      if (_route == null) return;
      final rows = await c.departures(_route!, _date.text.trim());
      if (!mounted || request != _request) return;
      final available = rows
          .where(
            (r) =>
                (r['end_at'] as int) + 7200000 >
                DateTime.now().millisecondsSinceEpoch,
          )
          .toList();
      Map<String, dynamic>? selected;
      if (trip != null) {
        for (final row in available) {
          final ref = row['trip'] as Map<String, dynamic>;
          if (ref['trip_id'] == trip['trip_id'] &&
              ref['service_date'] == trip['service_date'] &&
              ref['start_time'] == trip['start_time']) {
            selected = row;
            break;
          }
        }
      }
      if (_followMode && selected == null && available.isNotEmpty) {
        final now = DateTime.now().millisecondsSinceEpoch;
        final eligible = available
            .where((row) => (row['departure_at'] as int) - 7200000 <= now)
            .toList();
        eligible.sort(
          (a, b) => ((a['departure_at'] as int) - now).abs().compareTo(
            ((b['departure_at'] as int) - now).abs(),
          ),
        );
        if (eligible.isNotEmpty) selected = eligible.first;
      }
      setState(() => _departures = available);
      if (selected != null) await _select(selected);
    } catch (e) {
      if (mounted && request == _request) {
        setState(() {
          _error = e.toString();
          _suggestion = _followMode
              ? 'Live bus unavailable. Check the bus ID and feed source, then retry.'
              : 'Suggestions unavailable. Choose a departure manually.';
          if (_followMode) _follow = null;
        });
        if (_route != null) await _load();
      }
    } finally {
      if (mounted && request == _request) setState(() => _loading = false);
    }
  }

  @override
  void dispose() {
    widget.controller.removeListener(_controllerChanged);
    _suggestTimer?.cancel();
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
      _dataset = widget.controller.bootstrap?['dataset_id'] as String?;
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
        _dataset ?? widget.controller.bootstrap!['dataset_id'] as String,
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
    final followSources =
        (c.bootstrap?['live_follow_sources'] as List?)
            ?.cast<Map<String, dynamic>>() ??
        [];
    if (!_dateEdited && _date.text.isEmpty && c.bootstrap != null) {
      _date.text = c.bootstrap!['service_date'] as String;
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
                if (c.local.pendingStart == null) await _infer();
              },
            ),
          if (c.bootstrap == null && c.error == null)
            const LinearProgressIndicator(),
          if (c.canFollow)
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              title: const Text('Follow live bus'),
              subtitle: const Text(
                'Demo: follow adapter positions instead of phone GPS.',
              ),
              value: _followMode,
              onChanged: locked
                  ? null
                  : (enabled) {
                      setState(() {
                        _followMode = enabled;
                        _follow = null;
                        _followFresh = false;
                        _routeEdited = false;
                        _dateEdited = false;
                        _departureEdited = false;
                      });
                      unawaited(c.setFollowPreview(enabled));
                      _queueSuggestion();
                    },
            ),
          if (_followMode && followSources.length > 1)
            Padding(
              padding: const EdgeInsets.only(bottom: 16),
              child: DropdownButtonFormField<String>(
                initialValue: _followSource,
                decoration: const InputDecoration(
                  labelText: 'Live feed source',
                ),
                items: followSources
                    .map(
                      (s) => DropdownMenuItem(
                        value: s['id'] as String,
                        child: Text(s['name'] as String),
                      ),
                    )
                    .toList(),
                onChanged: locked
                    ? null
                    : (source) {
                        _followSource = source;
                        _queueSuggestion();
                      },
              ),
            ),
          TextField(
            controller: _bus,
            enabled: !locked,
            decoration: InputDecoration(
              labelText: 'Bus ID',
              helperText: _followMode
                  ? 'Enter a live adapter bus ID or its unique display number.'
                  : 'Enter the bus you will drive on this trip.',
            ),
            onChanged: (_) {
              _departureEdited = false;
              _queueSuggestion();
            },
          ),
          const SizedBox(height: 16),
          DropdownButtonFormField<String>(
            key: ValueKey('route/$_route'),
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
                    _routeEdited = true;
                    _departureEdited = false;
                    _queueSuggestion();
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
                onPressed: locked
                    ? null
                    : () {
                        _dateEdited = true;
                        _departureEdited = false;
                        _queueSuggestion();
                      },
                icon: const Icon(Icons.refresh),
              ),
            ),
            onChanged: (_) {
              _dateEdited = true;
              _departureEdited = false;
              _queueSuggestion();
            },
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
            onChanged: locked || _loading
                ? null
                : (choice) {
                    _departureEdited = true;
                    _suggestTimer?.cancel();
                    _suggestTimer = null;
                    setState(() => _suggestion = null);
                    unawaited(_select(choice));
                  },
          ),
          TextButton.icon(
            onPressed: locked || _bus.text.trim().isEmpty
                ? null
                : () {
                    _routeEdited = false;
                    _dateEdited = false;
                    _departureEdited = false;
                    _queueSuggestion();
                  },
            icon: const Icon(Icons.auto_fix_high),
            label: const Text('Suggest trip again'),
          ),
          if (_suggestion != null)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: Text(
                '$_suggestion Review or adjust the fields, then tap Start trip.',
              ),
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
          if (!_followMode && c.gpsError != null)
            Notice(c.gpsError!, onRetry: c.retryGps),
          const SizedBox(height: 16),
          FilledButton.icon(
            onPressed:
                locked ||
                    _choice == null ||
                    _geometry == null ||
                    _loading ||
                    _followMode && (!_followFresh || _follow == null)
                ? null
                : () => c.start(
                    _followMode ? _follow!['vehicle_id'] as String : _bus.text,
                    _choice!,
                    _geometry!,
                    follow: _followMode ? _follow : null,
                  ),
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
            'Enter your bus ID while parked. Review the suggested trip or adjust any field, then tap Start trip. You can choose a different bus for each trip.',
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
  heading: c.position?.heading,
);

class TripScreen extends StatelessWidget {
  final DriverController controller;
  const TripScreen({super.key, required this.controller});
  Future<void> _end(BuildContext context) async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('End this trip?'),
        content: Text(
          controller.following
              ? 'Live following will stop. The adapter bus will keep running.'
              : 'Position reporting will stop.',
        ),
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
              if (!c.following)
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
            if (c.following)
              Container(
                width: double.infinity,
                padding: const EdgeInsets.symmetric(
                  horizontal: 16,
                  vertical: 10,
                ),
                color: const Color(0xffffedc9),
                child: Text(
                  c.followLabel,
                  style: const TextStyle(fontWeight: FontWeight.w600),
                ),
              ),
            if (c.ending)
              Notice(
                c.following
                    ? 'Live following stopped. Waiting for server confirmation.'
                    : 'Trip ended on this phone. Waiting for server confirmation (${c.local.outbox.length} reports pending).',
                onRetry: c.sync,
              )
            else if (c.gpsError != null)
              Notice(c.gpsError!, onRetry: c.retryGps)
            else if (!c.connected || c.error != null)
              Notice(
                c.following
                    ? 'Feed connection unavailable. Last bus position retained.'
                    : 'Connection unavailable · ${c.local.outbox.length} positions saved',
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
