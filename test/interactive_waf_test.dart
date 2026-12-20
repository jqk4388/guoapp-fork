import 'dart:convert';

import 'package:duanju_app/core_bridge.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const marker = InteractiveWafChallenge.marker;
  const userAgent = 'Mozilla/5.0 Edge/143';

  test('parses the Xinpianchang interactive WAF challenge', () {
    final failure = AppFailure(
      marker +
          jsonEncode({
            'url': 'https://www.xinpianchang.com/a13907746',
            'userAgent': userAgent,
          }),
    );
    final challenge = InteractiveWafChallenge.tryParse(failure);
    expect(challenge, isNotNull);
    expect(challenge!.url, 'https://www.xinpianchang.com/a13907746');
    expect(challenge.userAgent, userAgent);
  });

  test('ignores ordinary errors and untrusted challenge targets', () {
    final cases = <String>[
      '新片场 详情页未包含作品数据',
      marker,
      marker + '{',
      marker +
          jsonEncode({
            'url': 'https://example.com/a13907746',
            'userAgent': userAgent,
          }),
      marker +
          jsonEncode({
            'url': 'http://www.xinpianchang.com/a13907746',
            'userAgent': userAgent,
          }),
      marker +
          jsonEncode({
            'url': 'https://www.xinpianchang.com/search',
            'userAgent': userAgent,
          }),
      marker +
          jsonEncode({
            'url': 'https://www.xinpianchang.com/a13907746',
            'userAgent': '',
          }),
    ];
    for (final message in cases) {
      expect(
        InteractiveWafChallenge.tryParse(AppFailure(message)),
        isNull,
        reason: message,
      );
    }
  });
}
