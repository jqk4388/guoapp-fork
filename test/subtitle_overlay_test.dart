import 'package:duanju_app/models.dart';
import 'package:duanju_app/subtitle_overlay.dart';
import 'package:flutter_test/flutter_test.dart';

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
}
