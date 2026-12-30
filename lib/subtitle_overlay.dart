import 'dart:convert';
import 'dart:io';
import 'dart:math' as math;

import 'package:flutter/material.dart';

import 'models.dart';
import 'playback_preferences.dart';
import 'subtitle_style.dart';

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
  if (uri == null) return '';
  if (uri.scheme == 'file') return _readLocalSubtitle(uri);
  if (uri.host.isEmpty) return '';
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

Future<String> _readLocalSubtitle(Uri uri) async {
  try {
    final file = File.fromUri(uri);
    if (!await file.exists()) return '';
    if (await file.length() > 8 << 20) return '';
    final bytes = await file.readAsBytes();
    return const Utf8Decoder(allowMalformed: true).convert(bytes);
  } catch (_) {
    return '';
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
  bool _externalActive = false;
  SubtitleStyle _style = const SubtitleStyle();

  String get text => _text;
  String get nativeText => _nativeText;
  String get display => _text.isNotEmpty ? _text : _nativeText;
  bool get loading => _loading;
  SubtitleStyle get style => _style;

  set style(SubtitleStyle value) {
    if (value == _style) return;
    _style = value;
    notifyListeners();
  }

  /// 切集时调用：立即丢弃上一集的字幕文本与在途加载，避免旧 cue 与新集叠加。
  void reset() {
    _generation++;
    _cues = const [];
    _text = '';
    _nativeText = '';
    _loading = false;
    _externalActive = false;
    notifyListeners();
  }

  Future<void> load(PlaybackSubtitle? subtitle) async {
    final generation = ++_generation;
    _cues = const [];
    _text = '';
    final current = subtitle;
    _externalActive = current != null && current.effectiveUrl.isNotEmpty;
    if (current == null || current.effectiveUrl.isEmpty) {
      _loading = false;
      notifyListeners();
      return;
    }
    _loading = true;
    notifyListeners();
    final body = await fetchSubtitleBody(current);
    if (generation != _generation) return;
    _cues = parseSubtitleCues(body);
    _loading = false;
    _update();
    notifyListeners();
  }

  void setNativeText(String value) {
    // 外挂字幕由本控制器自行渲染；忽略原生轨 cue，避免切换到外挂轨时
    // 上一集/预加载集的原生 cue 与外挂文本叠加。
    if (_externalActive) return;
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

double subtitleBaseSize(BuildContext context, {required bool television}) {
  final shortest = MediaQuery.sizeOf(context).shortestSide;
  return television
      ? (shortest * 0.026).clamp(22.0, 34.0)
      : (shortest * 0.034).clamp(14.0, 24.0);
}

/// 按字幕样式绘制一段文字：描边铺底、填充在上，播放叠层与设置预览共用。
Widget subtitleText(
  String text, {
  required SubtitleStyle style,
  required double baseSize,
  double maxWidth = double.infinity,
  EdgeInsetsGeometry padding = EdgeInsets.zero,
}) {
  final textStyle = TextStyle(
    color: Color(style.color),
    fontSize: baseSize * style.scale,
    fontFamily: style.font.family,
    fontWeight: style.bold ? FontWeight.w600 : FontWeight.w400,
    height: 1.35,
    // 画中画 / 小窗视图可能没有 Material 祖先，此时 Text 会继承 Flutter 的
    // _errorTextStyle（黄色双下划线）；显式关掉装饰，保证任意叠层下样式一致。
    decoration: TextDecoration.none,
    shadows: [
      if (style.shadow > 0)
        Shadow(
          color: Colors.black.withValues(alpha: .9),
          blurRadius: style.shadow * 1.5,
          offset: Offset(0, style.shadow / 4),
        ),
    ],
  );
  final fill = Text(text, textAlign: TextAlign.center, style: textStyle);
  final content = style.outline <= 0
      ? fill
      : Stack(
          alignment: Alignment.center,
          children: [
            Text(
              text,
              textAlign: TextAlign.center,
              style: textStyle.copyWith(
                foreground: Paint()
                  ..style = PaintingStyle.stroke
                  ..strokeWidth = style.outline
                  ..color = Colors.black,
              ),
            ),
            fill,
          ],
        );
  return Container(
    constraints: BoxConstraints(maxWidth: maxWidth),
    padding: padding,
    decoration: style.background <= 0
        ? null
        : BoxDecoration(
            color: Colors.black.withValues(alpha: style.background),
            borderRadius: BorderRadius.circular(8),
          ),
    child: content,
  );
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
    this.television = false,
    this.video,
    this.fit = VideoFit.auto,
  });

  final SubtitleOverlayController controller;

  final bool television;

  /// 视频原始尺寸与填充方式。字幕相对「实际画面矩形」定位，而不是整块屏幕，
  /// 否则同一设置在不同宽高比的手机 / 平板 / 电视上会落在画面的不同高度。
  final Size? video;
  final VideoFit fit;

  @override
  Widget build(BuildContext context) {
    return Positioned.fill(
      child: IgnorePointer(
        child: LayoutBuilder(
          builder: (context, constraints) {
            final box = constraints.biggest;
            if (!box.isFinite || box.isEmpty) return const SizedBox.shrink();
            final shown = (video == null ? VideoFit.auto : fit).size(
              box,
              video ?? const Size(9, 16),
              MediaQuery.devicePixelRatioOf(context),
            );
            final width = math.min(box.width, shown.width);
            final height = math.min(box.height, shown.height);
            // 画面在 Stack 中居中，四周留黑边；字幕贴着画面底边而非屏幕底边。
            final videoLeft = (box.width - width) / 2;
            final videoTop = (box.height - height) / 2;
            final style = controller.style;
            final side = math.max(
              television ? 64.0 : 20.0,
              width * style.margin,
            );
            final alignment = switch (style.alignment) {
              SubtitleAlignment.left => Alignment.centerLeft,
              SubtitleAlignment.center => Alignment.center,
              SubtitleAlignment.right => Alignment.centerRight,
            };
            // style.bottom 是相对画面高度的「上移」比例，与设置页预览一致；
            // 基准留白同样按画面高度取，使 bottom = 0 时字幕底边落在画面 95% 处。
            final lift = height * style.bottom;
            final clearance = height * subtitleBottomInset;
            return Stack(
              children: [
                Positioned(
                  left: videoLeft + side,
                  right: box.width - videoLeft - width + side,
                  bottom: videoTop + clearance + lift,
                  child: ListenableBuilder(
                    listenable: controller,
                    builder: (context, _) {
                      final text = controller.display;
                      if (text.isEmpty) return const SizedBox.shrink();
                      return Align(
                        alignment: alignment,
                        child: subtitleText(
                          text,
                          style: style,
                          baseSize: subtitleBaseSize(
                            context,
                            television: television,
                          ),
                          maxWidth: math.min(
                            television ? 1100.0 : 720.0,
                            width,
                          ),
                          padding: EdgeInsets.symmetric(
                            horizontal: television ? 18 : 12,
                            vertical: television ? 10 : 7,
                          ),
                        ),
                      );
                    },
                  ),
                ),
              ],
            );
          },
        ),
      ),
    );
  }
}
