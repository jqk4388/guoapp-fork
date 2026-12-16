import 'package:duanju_app/models.dart';
import 'package:duanju_app/playback_preferences.dart';
import 'package:duanju_app/subtitle_overlay.dart';
import 'package:duanju_app/subtitle_style.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

Future<void> pumpOverlay(
  WidgetTester tester,
  SubtitleOverlayController controller, {
  Size? video,
}) async {
  await tester.pumpWidget(
    MaterialApp(
      home: Center(
        child: SizedBox.fromSize(
          size: const Size(400, 400),
          child: Stack(
            children: [
              SubtitleOverlay(
                controller: controller,
                video: video,
                fit: VideoFit.auto,
              ),
            ],
          ),
        ),
      ),
    ),
  );
}

/// 返回字幕文本框的 Positioned.bottom（外层 Positioned.fill 之后的那个）。
double anchoredBottom(WidgetTester tester) {
  final positions = tester
      .widgetList<Positioned>(
        find.descendant(
          of: find.byType(SubtitleOverlay),
          matching: find.byType(Positioned),
        ),
      )
      .toList();
  expect(positions.length, 2);
  return positions.last.bottom!;
}

void main() {
  test('native cues are shown while no external subtitle is active', () {
    final controller = SubtitleOverlayController();
    controller.setNativeText('  内嵌字幕  ');
    expect(controller.nativeText, '内嵌字幕');
    expect(controller.display, '内嵌字幕');
  });

  test('native cues are ignored while an external subtitle is active', () async {
    final controller = SubtitleOverlayController();
    // 用 file scheme 触发外挂字幕加载：既标记外轨激活，又不会真的走网络。
    await controller.load(
      const PlaybackSubtitle(url: 'file:///nonexistent.vtt'),
    );
    controller.setNativeText('预加载集的原生 cue');
    expect(controller.nativeText, isEmpty);
    expect(controller.display, isEmpty);
  });

  test('reset drops native text and external text from the previous episode', () async {
    final controller = SubtitleOverlayController();
    controller.setNativeText('上一集 cue');
    expect(controller.nativeText, isNotEmpty);

    controller.reset();
    expect(controller.nativeText, isEmpty);
    expect(controller.display, isEmpty);
  });

  test('stale in-flight load cannot overwrite a newer reset', () async {
    final controller = SubtitleOverlayController();
    final stale = controller.load(null);
    // reset 递增 generation，使进行中的加载结果被丢弃。
    controller.reset();
    await stale;
    expect(controller.display, isEmpty);
  });

  test('mpv sub-margin-y shares the 5% bottom inset', () {
    expect(subtitleBottomInset, .05);
    expect(const SubtitleStyle().mpvProperties['sub-margin-y'], '36');
    expect(const SubtitleStyle(bottom: .2).mpvProperties['sub-margin-y'], '180');
  });

  testWidgets('subtitle bottom rests at 95% of the real video frame', (
    tester,
  ) async {
    final controller = SubtitleOverlayController();
    controller.setNativeText('定位测试');
    // 400x400 屏幕里放 16:9 画面：auto 适配后画面为 400x225，上下各 87.5 黑边。
    // 字幕底边距画面底边应为 225 * 0.05 = 11.25，即距屏幕底边 98.75。
    await pumpOverlay(tester, controller, video: const Size(1600, 900));
    expect(anchoredBottom(tester), closeTo(98.75, .01));
  });

  testWidgets('style.bottom lifts the subtitle by a fraction of the frame', (
    tester,
  ) async {
    final controller = SubtitleOverlayController();
    controller.style = const SubtitleStyle(bottom: .2);
    controller.setNativeText('上移测试');
    await pumpOverlay(tester, controller, video: const Size(1600, 900));
    // 87.5 + 225 * (0.05 + 0.2) = 143.75
    expect(anchoredBottom(tester), closeTo(143.75, .01));
  });

  testWidgets('subtitle text never inherits the yellow double underline', (
    tester,
  ) async {
    final controller = SubtitleOverlayController();
    controller.setNativeText('样式测试');
    await pumpOverlay(tester, controller);
    final text = tester.widget<Text>(find.text('样式测试'));
    expect(text.style?.decoration, TextDecoration.none);
  });
}
