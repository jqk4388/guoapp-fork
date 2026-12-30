import 'package:flutter/foundation.dart';
import 'package:media_kit/media_kit.dart';

import 'android_exo_player.dart';
import 'app_language.dart';
import 'models.dart';

enum SubtitleChoiceKind { off, auto, embedded, external }

/// 一条可选择的字幕。id 在同一 PlaybackPlan 内稳定，用于高亮当前选择。
class SubtitleChoice {
  const SubtitleChoice._({
    required this.kind,
    required this.id,
    required this.label,
    this.embeddedIndex = -1,
    this.external,
  });

  factory SubtitleChoice.off() => SubtitleChoice._(
    kind: SubtitleChoiceKind.off,
    id: 'off',
    label: tr('关闭'),
  );

  factory SubtitleChoice.auto() => SubtitleChoice._(
    kind: SubtitleChoiceKind.auto,
    id: 'auto',
    label: tr('自动'),
  );

  factory SubtitleChoice.embedded(int index, SubtitleTrack track) =>
      SubtitleChoice._(
        kind: SubtitleChoiceKind.embedded,
        id: 'embedded:$index',
        label: _embeddedLabel(track, index),
        embeddedIndex: index,
      );

  factory SubtitleChoice.external(int index, PlaybackSubtitle subtitle) =>
      SubtitleChoice._(
        kind: SubtitleChoiceKind.external,
        id: 'external:$index',
        label: subtitle.label.isNotEmpty
            ? subtitle.label
            : (subtitle.language.isNotEmpty
                  ? subtitle.language
                  : tr('外挂字幕 {0}', [index + 1])),
        external: subtitle,
      );

  final SubtitleChoiceKind kind;
  final String id;
  final String label;
  final int embeddedIndex;
  final PlaybackSubtitle? external;

  static String _embeddedLabel(SubtitleTrack track, int index) {
    final label = track.title;
    if (label != null && label.isNotEmpty) {
      // ExoPlayer 会把字幕 URI 作为 label 上报用于匹配，UI 上还原成文件名。
      final parsed = Uri.tryParse(label);
      final scheme = parsed?.scheme ?? '';
      if (scheme != 'http' && scheme != 'https' && scheme != 'file') {
        return label;
      }
      final segments = parsed?.pathSegments;
      final name = segments != null && segments.isNotEmpty
          ? segments.last
          : null;
      if (name != null && name.isNotEmpty) return name;
    }
    if (track.language != null && track.language!.isNotEmpty) {
      return track.language!;
    }
    return tr('内嵌字幕 {0}', [index + 1]);
  }
}

/// 全平台字幕控制器。
/// - 内嵌轨来自 player.state.tracks.subtitle（HLS/DASH 清单自带）。
/// - 外挂轨来自 PlaybackPlan.subtitles（模块显式给出，URL 已由 core 换成回环代理）。
/// - 选择时统一走 media_kit 的 player.setSubtitleTrack：
///   mpv 用 sub-add 加载 URI，Android ExoPlayer 用 setSubtitle 选择文本轨。
class SubtitleController extends ChangeNotifier {
  List<PlaybackSubtitle> _external = const [];
  List<SubtitleTrack> _embedded = const [];
  String _selectedId = 'off';

  String get selectedId => _selectedId;
  bool get hasTracks => _external.isNotEmpty || _embedded.isNotEmpty;

  List<SubtitleChoice> get options => [
    SubtitleChoice.off(),
    if (_embedded.isNotEmpty) SubtitleChoice.auto(),
    for (var i = 0; i < _embedded.length; i++)
      SubtitleChoice.embedded(i, _embedded[i]),
    for (var i = 0; i < _external.length; i++)
      SubtitleChoice.external(i, _external[i]),
  ];

  /// 每次打开新剧集时调用：重置为「关闭」或模块标记的默认外挂字幕。
  void setPlan(PlaybackPlan plan) {
    _external = List.unmodifiable(plan.subtitles);
    _embedded = const [];
    final defaultIndex = _external.indexWhere((item) => item.isDefault);
    _selectedId = defaultIndex >= 0 ? 'external:$defaultIndex' : 'off';
    notifyListeners();
  }

  /// 播放器上报轨列表时调用；auto/no 是 media_kit 的伪轨，不当作可选字幕。
  void setEmbeddedTracks(List<SubtitleTrack> tracks) {
    _embedded = List.unmodifiable(
      tracks
          .where((track) => track.id != 'auto' && track.id != 'no')
          .toList(),
    );
    notifyListeners();
  }

  /// 把当前选择重新应用到播放器（引擎切换、重新 open 后调用）。
  Future<void> reapply(Player player) => select(_currentChoice(), player);

  Future<void> select(SubtitleChoice choice, Player player) async {
    _selectedId = choice.id;
    notifyListeners();
    switch (choice.kind) {
      case SubtitleChoiceKind.off:
        await player.setSubtitleTrack(SubtitleTrack.no());
      case SubtitleChoiceKind.auto:
        await player.setSubtitleTrack(SubtitleTrack.auto());
      case SubtitleChoiceKind.embedded:
        if (choice.embeddedIndex >= 0 &&
            choice.embeddedIndex < _embedded.length) {
          await player.setSubtitleTrack(_embedded[choice.embeddedIndex]);
        }
      case SubtitleChoiceKind.external:
        final subtitle = choice.external;
        if (subtitle == null || subtitle.effectiveUrl.isEmpty) return;
        if (player.platform is AndroidExoPlayer) {
          // ExoPlayer 侧把外挂字幕作为文本轨加载，cues 经 Dart 叠层显示。
          await player.setSubtitleTrack(
            SubtitleTrack.uri(
              subtitle.effectiveUrl,
              title: subtitle.label.isEmpty ? null : subtitle.label,
              language: subtitle.language.isEmpty ? null : subtitle.language,
            ),
          );
        } else {
          // mpv 引擎下外挂字幕统一由 Dart 叠层按用户样式绘制，
          // 不再交给 mpv 原生渲染，避免同一字幕被画两遍。
          await player.setSubtitleTrack(SubtitleTrack.no());
        }
    }
  }

  SubtitleChoice _currentChoice() => options.firstWhere(
    (option) => option.id == _selectedId,
    orElse: SubtitleChoice.off,
  );

  void disposeController() {
    _external = const [];
    _embedded = const [];
    super.dispose();
  }
}
