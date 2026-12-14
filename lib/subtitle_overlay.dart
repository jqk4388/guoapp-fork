import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';

import 'models.dart';

/// 一条字幕（时间单位为秒）。
class SubtitleCue {
  const SubtitleCue(this.start, this.end, this.text);
  final double start;
  final double end;
  final String text;
}

final RegExp _clock = RegExp(r'(\d{1,3}):(\d{2}):(\d{2})[.,](\d{1,3})');
final RegExp _tag = RegExp(r'<[^>]*>');
final RegExp _indexLine = RegExp(r'^\d+$');

double? _clockSeconds(String value) {
  final match = _clock.firstMatch(value);
  if (match == null) return null;
  final fraction = int.parse(match.group(4)!.padRight(3, '0').substring(0, 3));
  return int.parse(match.group(1)!) * 3600 +
      int.parse(match.group(2)!) * 60 +
      int.parse(match.group(3)!) +
      fraction / 1000;
}

String _cleanText(String value) => value
    .replaceAll(_tag, '')
    .replaceAll('&nbsp;', ' ')
    .replaceAll('&amp;', '&')
    .replaceAll('&lt;', '<')
    .replaceAll('&gt;', '>')
    .replaceAll('&quot;', '"')
    .trim();

/// 解析 WebVTT / SRT 文本为按时间排序的字幕列表。
List<SubtitleCue> parseSubtitleCues(String body) {
  if (body.isEmpty) return const [];
  final cues = <SubtitleCue>[];
  double? start;
  double? end;
  final buffer = <String>[];
  void flush() {
    if (start != null && end != null && buffer.isNotEmpty) {
      final text = _cleanText(buffer.join('\n'));
      if (text.isNotEmpty) cues.add(SubtitleCue(start!, end!, text));
    }
    start = null;
    end = null;
    buffer.clear();
  }

  for (final raw
      in body.replaceAll('\r\n', '\n').replaceAll('\r', '\n').split('\n')) {
    final line = raw.trim();
    if (line.contains('-->')) {
      flush();
      final parts = line.split('-->');
      if (parts.length < 2) continue;
      final from = _clockSeconds(parts[0].trim());
      final to = _clockSeconds(parts[1].trim().split(RegExp(r'\s+')).first);
      if (from != null && to != null && to >= from) {
        start = from;
        end = to;
      }
      continue;
    }
    if (line.isEmpty) {
      flush();
      continue;
    }
    if (line == 'WEBVTT' ||
        line.startsWith('NOTE') ||
        line.startsWith('STYLE') ||
        line.startsWith('REGION') ||
        _indexLine.hasMatch(line)) {
      continue;
    }
    if (start != null) buffer.add(line);
  }
  flush();
  cues.sort((a, b) => a.start.compareTo(b.start));
  return cues;
}

Future<String> fetchSubtitleBody(PlaybackSubtitle subtitle) async {
  final uri = Uri.tryParse(subtitle.effectiveUrl);
  if (uri == null || uri.host.isEmpty) return '';
  final client = HttpClient()..connectionTimeout = const Duration(seconds: 10);
  try {
    final request = await client.getUrl(uri);
    subtitle.headers.forEach((name, value) {
      if (value.isNotEmpty) request.headers.set(name, value);
    });
    final response = await request.close().timeout(const Duration(seconds: 20));
    if (response.statusCode != HttpStatus.ok &&
        response.statusCode != HttpStatus.partialContent) {
      return '';
    }
    final body = await response
        .transform(const Utf8Decoder(allowMalformed: true))
        .join()
        .timeout(const Duration(seconds: 20));
    return body.length > 8 << 20 ? '' : body;
  } catch (_) {
    return '';
  } finally {
    client.close(force: true);
  }
}

/// 字幕画面渲染控制器。
/// - 外挂字幕：自己取回 VTT/SRT 并按播放位置显示，全平台一致，切换立即生效。
/// - 播放器原生字幕轨（Android ExoPlayer 的 onCues）：作为内嵌轨的兜底文本。
class SubtitleOverlayController extends ChangeNotifier {
  List<SubtitleCue> _cues = const [];
  String _text = '';
  String _nativeText = '';
  double _position = 0;
  int _generation = 0;
  bool _loading = false;

  String get text => _text;
  String get nativeText => _nativeText;
  String get display => _text.isNotEmpty ? _text : _nativeText;
  bool get loading => _loading;

  Future<void> load(PlaybackSubtitle? subtitle) async {
    final generation = ++_generation;
    _cues = const [];
    _text = '';
    if (subtitle == null || subtitle.effectiveUrl.isEmpty) {
      _loading = false;
      notifyListeners();
      return;
    }
    _loading = true;
    notifyListeners();
    final body = await fetchSubtitleBody(subtitle);
    if (generation != _generation) return;
    _cues = parseSubtitleCues(body);
    _loading = false;
    _update();
    notifyListeners();
  }

  void setNativeText(String value) {
    final next = value.trim();
    if (next == _nativeText) return;
    _nativeText = next;
    notifyListeners();
  }

  void updatePosition(double seconds) {
    _position = seconds;
    _update();
  }

  void clearNativeText() => setNativeText('');

  void _update() {
    var next = '';
    if (_cues.isNotEmpty) {
      var low = 0;
      var high = _cues.length - 1;
      while (low <= high) {
        final middle = (low + high) >> 1;
        final cue = _cues[middle];
        if (_position < cue.start) {
          high = middle - 1;
        } else if (_position > cue.end) {
          low = middle + 1;
        } else {
          next = cue.text;
          break;
        }
      }
    }
    if (next == _text) return;
    _text = next;
    notifyListeners();
  }
}

/// 画面字幕叠层。
///
/// 播放器把视频画在原生 Surface / Texture 上，mpv 的字幕轨和 ExoPlayer 的
/// 文本轨都不会自动出现在 Flutter 控件层；这里统一用 Flutter 文本渲染，
/// 因此外挂字幕切换能立即生效，内嵌轨文本也能由 onCues 兜底显示。
/// 必须放在视频控件之上、控制栏之下的 Stack 中。
class SubtitleOverlay extends StatelessWidget {
  const SubtitleOverlay({
    super.key,
    required this.controller,
    this.bottom = 76,
    this.television = false,
  });

  final SubtitleOverlayController controller;

  /// 距离底部的距离，避开各形态播放器的进度条与控制栏。
  final double bottom;
  final bool television;

  @override
  Widget build(BuildContext context) => Positioned(
    left: television ? 64 : 20,
    right: television ? 64 : 20,
    bottom: bottom,
    child: IgnorePointer(
      child: ListenableBuilder(
        listenable: controller,
        builder: (context, _) {
          final text = controller.display;
          if (text.isEmpty) return const SizedBox.shrink();
          final shortest = MediaQuery.sizeOf(context).shortestSide;
          final size = television
              ? (shortest * 0.026).clamp(22.0, 34.0)
              : (shortest * 0.034).clamp(14.0, 24.0);
          return Center(
            child: Container(
              constraints: BoxConstraints(
                maxWidth: television ? 1100 : 720,
              ),
              padding: EdgeInsets.symmetric(
                horizontal: television ? 18 : 12,
                vertical: television ? 10 : 7,
              ),
              decoration: BoxDecoration(
                color: Colors.black.withValues(alpha: .62),
                borderRadius: BorderRadius.circular(8),
              ),
              child: Text(
                text,
                textAlign: TextAlign.center,
                style: TextStyle(
                  color: Colors.white,
                  fontSize: size,
                  fontWeight: FontWeight.w600,
                  height: 1.35,
                  shadows: const [
                    Shadow(color: Colors.black, blurRadius: 3),
                  ],
                ),
              ),
            ),
          );
        },
      ),
    ),
  );
}
