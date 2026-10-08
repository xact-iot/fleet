import 'dart:convert';
import 'package:http/http.dart' as http;

class ApiException implements Exception {
  final int status;
  final String message;
  ApiException(this.status, this.message);
  @override
  String toString() => message;
}

class FleetApi {
  final Uri base;
  final String deviceId;
  final String token;
  final http.Client _client;
  FleetApi(String url, this.deviceId, this.token, {http.Client? client})
    : base = validateServer(url),
      _client = client ?? http.Client();

  static Uri validateServer(String value) {
    final uri = Uri.parse(value.trim());
    const allowHttp = bool.fromEnvironment('ALLOW_HTTP', defaultValue: false);
    final local = [
      'localhost',
      '127.0.0.1',
      '10.0.2.2',
      '::1',
    ].contains(uri.host);
    if ((!uri.isScheme('https') &&
            !(allowHttp && local && uri.isScheme('http'))) ||
        uri.host.isEmpty ||
        uri.userInfo.isNotEmpty ||
        uri.hasQuery ||
        uri.hasFragment) {
      throw const FormatException('Enter an HTTPS server URL.');
    }
    return uri;
  }

  Future<Map<String, dynamic>> request(
    String method,
    String path, {
    Map<String, String>? query,
    Object? body,
  }) async {
    final prefix = base.path.replaceFirst(RegExp(r'/$'), '');
    final uri = base.replace(path: '$prefix$path', queryParameters: query);
    final request = http.Request(method, uri)..followRedirects = false;
    request.headers.addAll({
      'Authorization': 'Bearer $token',
      'X-Device-ID': deviceId,
      'Content-Type': 'application/json',
      'Accept': 'application/json',
    });
    if (body != null) request.body = jsonEncode(body);
    final response = await _client
        .send(request)
        .then(http.Response.fromStream)
        .timeout(const Duration(seconds: 15));
    if (response.statusCode < 200 || response.statusCode >= 300) {
      throw ApiException(
        response.statusCode,
        response.statusCode == 401
            ? 'Device enrollment rejected. Check the device ID and token.'
            : response.body.trim().isEmpty
            ? 'Server error ${response.statusCode}.'
            : response.body.trim(),
      );
    }
    return jsonDecode(response.body) as Map<String, dynamic>;
  }

  void close() => _client.close();
}
