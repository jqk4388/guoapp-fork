import 'app_language.dart';

enum SubtitleAlignment { left, center, right }

enum SubtitleFont {
  system(null, '默认'),
  sans('sans-serif', '黑体'),
  light('sans-serif-light', '细体'),
  condensed('sans-serif-condensed', '窄体'),
  serif('serif', '衬线'),
  mono('monospace', '等宽');

  const SubtitleFont(this.family, this._label);

  final String? family;
  final String _label;
  String get label => tr(_label);

  static SubtitleFont of(String? family) => values.firstWhere(
    (font) => font.family == family,
    orElse: () => system,
  );
}

const subtitleColors = [
  0xFFFFFFFF,
  0xFFFFE066,
  0xFF66E0FF,
  0xFFFF8FB8,
  0xFF8CF08C,
  0xFFFFAB40,
  0xFFB388FF,
];

List<String> get subtitleColorLabels => [
  tr('白色'),
  tr('黄色'),
  tr('青色'),
  tr('粉色'),
  tr('绿色'),
  tr('橙色'),
  tr('紫色'),
];

const subtitleScaleMin = .6;
const subtitleScaleMax = 2.0;

const subtitleOutlineMin = 0.0;
const subtitleOutlineMax = 6.0;

const subtitleShadowMin = 0.0;
const subtitleShadowMax = 12.0;

const subtitleBackgroundMin = 0.0;
const subtitleBackgroundMax = .9;

const subtitleBottomMin = 0.0;
const subtitleBottomMax = .5;

/// 字幕底边与画面底边之间的最小留白，占画面高度的比例。
/// style.bottom = 0 时字幕底边正好落在画面 95% 处；所有形态（手机 / 平板 /
/// 电视 / 小窗）与设置页预览、mpv 属性都以此为基准，避免固定像素避让在不同
/// 画面高度上把字幕推到画面中部。
const subtitleBottomInset = .05;

const subtitleMarginMin = 0.0;
const subtitleMarginMax = .3;

class SubtitleStyle {
  const SubtitleStyle({
    this.scale = 1,
    this.font = SubtitleFont.system,
    this.color = 0xFFFFFFFF,
    this.bold = true,
    this.outline = 0,
    this.shadow = 3,
    this.background = .62,
    this.bottom = 0,
    this.margin = 0,
    this.alignment = SubtitleAlignment.center,
  });

  final double scale;
  final SubtitleFont font;
  final int color;
  final bool bold;
  final double outline;
  final double shadow;
  final double background;
  final double bottom;
  final double margin;
  final SubtitleAlignment alignment;

  bool get isDefault => this == const SubtitleStyle();

  SubtitleStyle copyWith({
    double? scale,
    SubtitleFont? font,
    int? color,
    bool? bold,
    double? outline,
    double? shadow,
    double? background,
    double? bottom,
    double? margin,
    SubtitleAlignment? alignment,
  }) => SubtitleStyle(
    scale: scale ?? this.scale,
    font: font ?? this.font,
    color: color ?? this.color,
    bold: bold ?? this.bold,
    outline: outline ?? this.outline,
    shadow: shadow ?? this.shadow,
    background: background ?? this.background,
    bottom: bottom ?? this.bottom,
    margin: margin ?? this.margin,
    alignment: alignment ?? this.alignment,
  );

  Map<String, dynamic> toJson() => {
    if (scale != 1) 'scale': scale,
    if (font != SubtitleFont.system) 'font': font.name,
    if (color != 0xFFFFFFFF) 'color': color,
    if (!bold) 'bold': false,
    if (outline != 0) 'outline': outline,
    if (shadow != 3) 'shadow': shadow,
    if (background != .62) 'background': background,
    if (bottom != 0) 'bottom': bottom,
    if (margin != 0) 'margin': margin,
    if (alignment != SubtitleAlignment.center) 'alignment': alignment.name,
  };

  factory SubtitleStyle.fromJson(Object? value) {
    if (value is! Map) return const SubtitleStyle();
    double number(String key, double fallback) =>
        (value[key] as num? ?? fallback).toDouble();
    return SubtitleStyle(
      scale: number('scale', 1).clamp(subtitleScaleMin, subtitleScaleMax),
      font: SubtitleFont.of(switch (value['font']) {
        final String name => SubtitleFont.values.asNameMap()[name]?.family,
        _ => null,
      }),
      color: subtitleColors.contains(value['color'])
          ? value['color'] as int
          : 0xFFFFFFFF,
      bold: value['bold'] as bool? ?? true,
      outline: number('outline', 0).clamp(
        subtitleOutlineMin,
        subtitleOutlineMax,
      ),
      shadow: number('shadow', 3).clamp(subtitleShadowMin, subtitleShadowMax),
      background: number('background', .62).clamp(
        subtitleBackgroundMin,
        subtitleBackgroundMax,
      ),
      bottom: number('bottom', 0).clamp(subtitleBottomMin, subtitleBottomMax),
      margin: number('margin', 0).clamp(subtitleMarginMin, subtitleMarginMax),
      alignment:
          SubtitleAlignment.values.asNameMap()[value['alignment']] ??
          SubtitleAlignment.center,
    );
  }

  String get label => [
    '${(scale * 100).round()}%',
    font.label,
    subtitleColorLabels[subtitleColors.indexOf(color)],
    if (bottom > 0) tr('上移 {0}%', [(bottom * 100).round()]),
  ].join(' · ');

  String get mpvColor =>
      '#${color.toRadixString(16).padLeft(8, '0').toUpperCase()}';

  Map<String, String> get mpvProperties => {
    'sub-font-size': '${(55 * scale).round()}',
    'sub-font': font.family ?? 'sans-serif',
    'sub-bold': bold ? 'yes' : 'no',
    'sub-color': mpvColor,
    'sub-border-size': '${outline.round()}',
    'sub-border-color': '#FF000000',
    'sub-shadow-offset': '${shadow.round()}',
    'sub-shadow-color': shadow > 0 ? '#FF000000' : '#00000000',
    'sub-back-color': background <= 0
        ? '#00000000'
        : '#${(background * 255).round().toRadixString(16).padLeft(2, '0').toUpperCase()}000000',
    'sub-margin-y': '${(720 * (bottom + subtitleBottomInset)).round()}',
    'sub-margin-x': '${(720 * margin).round() + 25}',
    'sub-align-x': alignment.name,
    'sub-use-margins': 'yes',
  };
}
