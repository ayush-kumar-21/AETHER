import 'dart:convert';

import 'package:aether_ui/backend.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('an event carrying audio decodes without throwing', () {
    final List<int> wavBytes = <int>[82, 73, 70, 70]; // "RIFF"
    final String line = jsonEncode(<String, dynamic>{
      'event': 'response',
      'text': 'hello',
      'audio': base64Encode(wavBytes),
      'audio_format': 'wav',
    });
    final AetherEvent event = jsonDecode(line) as Map<String, dynamic>;
    expect(event.audioBytes, isNotNull);
    expect(event.audioBytes!.length, wavBytes.length);
  });

  test('an event with no audio field decodes with audioBytes null', () {
    final String line = jsonEncode(<String, dynamic>{'event': 'response', 'text': 'hello'});
    final AetherEvent event = jsonDecode(line) as Map<String, dynamic>;
    expect(event.audioBytes, isNull);
  });
}
