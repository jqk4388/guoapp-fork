import 'package:flutter/material.dart';

import '../../app_language.dart';
import '../../playback_preferences.dart';
import '../../subtitle_overlay.dart';
import '../../subtitle_style.dart';
import '../widgets/slider_tile.dart';
import 'settings_rows.dart';

String _percent(double value) => '${(value * 100).round()}%';

/// 按当前字幕样式渲染的 16:9 预览块，模拟视频画面里的字幕位置。
class SubtitleStylePreview extends StatelessWidget {
  const SubtitleStylePreview({super.key, required this.style});

  final SubtitleStyle style;

  @override
  Widget build(BuildContext context) {
    final radius = BorderRadius.circular(14);
    final height = 190.0;
    final alignment = switch (style.alignment) {
      SubtitleAlignment.left => Alignment.centerLeft,
      SubtitleAlignment.center => Alignment.center,
      SubtitleAlignment.right => Alignment.centerRight,
    };
    final side = (height * 16 / 9).clamp(120.0, 520.0) * style.margin;
    return ClipRRect(
      borderRadius: radius,
      child: Container(
        height: height,
        decoration: const BoxDecoration(
          gradient: LinearGradient(
            begin: Alignment.topLeft,
            end: Alignment.bottomRight,
            colors: [Color(0xFF2B3A55), Color(0xFF6B4F3A), Color(0xFF1E2A38)],
          ),
        ),
        child: Stack(
          children: [
            Positioned(
              left: 12 + side,
              right: 12 + side,
              bottom: height * (subtitleBottomInset + style.bottom),
              child: Align(
                alignment: alignment,
                child: subtitleText(
                  tr('这是字幕预览，样式会同步到播放画面'),
                  style: style,
                  baseSize: 17,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 10,
                    vertical: 6,
                  ),
                ),
              ),
            ),
            const Positioned(
              left: 12,
              top: 10,
              child: Text(
                '16:9',
                style: TextStyle(
                  color: Colors.white38,
                  fontSize: 11,
                  letterSpacing: 1.2,
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class SubtitleSettings extends StatelessWidget {
  const SubtitleSettings({
    super.key,
    required this.preferences,
    required this.save,
  });

  final PlaybackPreferences preferences;
  final ValueChanged<PlaybackPreferences> save;

  SubtitleStyle get _style => preferences.subtitleStyle;

  void _apply(SubtitleStyle next) =>
      save(preferences.copyWith(subtitleStyle: next));

  @override
  Widget build(BuildContext context) {
    final style = _style;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        SliderTile(
          title: tr('字号'),
          subtitle: tr('相对默认字号的比例'),
          value: style.scale,
          min: subtitleScaleMin,
          max: subtitleScaleMax,
          divisions: 14,
          label: _percent,
          onChanged: (value) => _apply(style.copyWith(scale: value)),
        ),
        ValueTile<SubtitleFont>(
          title: tr('字体'),
          value: style.font,
          options: {for (final font in SubtitleFont.values) font: font.label},
          onChanged: (font) => _apply(style.copyWith(font: font)),
        ),
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 4, 16, 10),
          child: Wrap(
            spacing: 8,
            runSpacing: 8,
            children: [
              for (final (index, color) in subtitleColors.indexed)
                ChoiceChip(
                  avatar: CircleAvatar(
                    backgroundColor: Color(color),
                    radius: 9,
                  ),
                  label: Text(subtitleColorLabels[index]),
                  selected: style.color == color,
                  showCheckmark: false,
                  shape: const StadiumBorder(),
                  onSelected: (_) => _apply(style.copyWith(color: color)),
                ),
            ],
          ),
        ),
        SwitchTile(
          title: tr('加粗'),
          subtitle: tr('加粗的字在亮背景上更清楚'),
          value: style.bold,
          onChanged: (value) => _apply(style.copyWith(bold: value)),
        ),
        SliderTile(
          title: tr('描边'),
          subtitle: tr('描边越粗字越突出'),
          value: style.outline,
          min: subtitleOutlineMin,
          max: subtitleOutlineMax,
          divisions: 12,
          label: (value) => value.round().toString(),
          onChanged: (value) => _apply(style.copyWith(outline: value)),
        ),
        SliderTile(
          title: tr('阴影'),
          subtitle: tr('阴影越浓字越清晰'),
          value: style.shadow,
          min: subtitleShadowMin,
          max: subtitleShadowMax,
          divisions: 12,
          label: (value) => value.round().toString(),
          onChanged: (value) => _apply(style.copyWith(shadow: value)),
        ),
        SliderTile(
          title: tr('背景'),
          subtitle: tr('字幕底色的深浅，0 为透明'),
          value: style.background,
          min: subtitleBackgroundMin,
          max: subtitleBackgroundMax,
          divisions: 9,
          label: _percent,
          onChanged: (value) => _apply(style.copyWith(background: value)),
        ),
      ],
    );
  }
}

class SubtitlePositionSettings extends StatelessWidget {
  const SubtitlePositionSettings({
    super.key,
    required this.preferences,
    required this.save,
  });

  final PlaybackPreferences preferences;
  final ValueChanged<PlaybackPreferences> save;

  SubtitleStyle get _style => preferences.subtitleStyle;

  void _apply(SubtitleStyle next) =>
      save(preferences.copyWith(subtitleStyle: next));

  @override
  Widget build(BuildContext context) {
    final style = _style;
    final labels = {
      SubtitleAlignment.left: tr('左对齐'),
      SubtitleAlignment.center: tr('居中'),
      SubtitleAlignment.right: tr('右对齐'),
    };
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        SliderTile(
          title: tr('距底部'),
          subtitle: tr('数值越大字幕越靠上'),
          value: style.bottom,
          min: subtitleBottomMin,
          max: subtitleBottomMax,
          divisions: 10,
          label: _percent,
          onChanged: (value) => _apply(style.copyWith(bottom: value)),
        ),
        ValueTile<SubtitleAlignment>(
          title: tr('水平对齐'),
          value: style.alignment,
          options: labels,
          onChanged: (value) => _apply(style.copyWith(alignment: value)),
        ),
        SliderTile(
          title: tr('左右边距'),
          subtitle: tr('字幕与画面两侧的最小距离'),
          value: style.margin,
          min: subtitleMarginMin,
          max: subtitleMarginMax,
          divisions: 6,
          label: _percent,
          onChanged: (value) => _apply(style.copyWith(margin: value)),
        ),
      ],
    );
  }
}
