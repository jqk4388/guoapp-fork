import 'dart:async';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:media_kit/media_kit.dart';
import 'package:media_kit_video/media_kit_video.dart';
import 'package:path/path.dart' as path;

import '../../android_exo_player.dart';
import '../../core_bridge.dart';
import '../../ios_mpv_queue_player.dart';
import '../../local_store.dart';
import '../../models.dart';
import '../../playback_preferences.dart';
import '../../playback_session.dart';

bool _mediaKitInitialized = false;

String? _bundledLinuxLibmpv() {
  final libDir = path.join(path.dirname(Platform.resolvedExecutable), 'lib');
  for (final name in const ['libmpv.so', 'libmpv.so.2', 'libmpv.so.1']) {
    final candidate = path.join(libDir, name);
    if (File(candidate).existsSync()) return candidate;
  }
  return null;
}

void ensureMediaKitInitialized() {
  if (_mediaKitInitialized) return;
  _mediaKitInitialized = true;
  MediaKit.ensureInitialized(
    libmpv: Platform.isLinux ? _bundledLinuxLibmpv() : null,
  );
}

Player _mpvPlayer() {
  ensureMediaKitInitialized();
  final configuration = PlayerConfiguration(
    bufferSize: 32 * 1024 * 1024,
    logLevel: Platform.isIOS && !kReleaseMode
        ? MPVLogLevel.v
        : MPVLogLevel.error,
  );
  return Player(
    configuration: configuration,
    platformPlayer: Platform.isIOS
        ? IOSMpvQueuePlayer(configuration: configuration)
        : null,
  );
}

Player _exoPlayer({
  required bool software,
  required bool lowMemory,
  bool secure = false,
}) {
  final configuration = const PlayerConfiguration();
  return Player(
    configuration: configuration,
    platformPlayer: AndroidExoPlayer(
      configuration: configuration,
      software: secure ? false : software,
      lowMemory: lowMemory,
      secure: secure,
    ),
  );
}

class PlaybackHandle {
  static bool _usesExoPlayer(PlaybackPreferences preferences) =>
      Platform.isAndroid &&
      preferences.androidEngine == AndroidPlayerEngine.exoplayer;

  static void warmUp(PlaybackPreferences preferences) {
    if (_usesExoPlayer(preferences)) unawaited(AndroidExoPlayer.warmUp());
  }

  PlaybackHandle({
    required AppRepository repository,
    required LocalStore store,
    required DramaDetail detail,
    required int index,
    double position = 0,
    bool autoplay = true,
    bool preopen = true,
    bool television = false,
  }) {
    final preferences = store.playbackPreferences;
    final decoder = preferences.televisionDecoder;
    final useExoPlayer =
        Platform.isAndroid &&
        !television &&
        preferences.androidEngine == AndroidPlayerEngine.exoplayer;
    final Player main;
    final Player? standby;
    final Player Function(bool secure)? nativeUpgrade;
    if (useExoPlayer) {
      main = _exoPlayer(
        software: decoder == TelevisionDecoder.software,
        lowMemory: television,
      );
      standby = null;
      // Widevine L1 需要在创建 SurfaceView 之前就确定 secure，遇到 DRM 片源
      // 换成 secure 版 ExoPlayer 重新打开。
      nativeUpgrade = (secure) => _exoPlayer(
            software: decoder == TelevisionDecoder.software,
            lowMemory: television,
            secure: secure,
          );
    } else {
      main = _mpv(decoder);
      standby = preopen && !Platform.isIOS ? _mpv(decoder) : null;
      // Android 上若用户选了 mpv，遇到 license-based DRM 片源时主动切到 ExoPlayer。
      // 电视端与 iOS 不参与本轮 DRM 支持。
      nativeUpgrade = Platform.isAndroid && !television
          ? (secure) => _exoPlayer(
                software: decoder == TelevisionDecoder.software,
                lowMemory: television,
                secure: secure,
              )
          : null;
    }
    session = PlaybackSession(
      repository: repository,
      store: store,
      detail: detail,
      player: main,
      standby: standby,
      hasVideoTexture: (player) => _videos[player]?.id.value != null,
      nativeFallback: useExoPlayer ? () => _mpv(decoder) : null,
      nativeUpgrade: nativeUpgrade,
      index: index,
      position: position,
      autoplay: autoplay,
    );
  }

  PlaybackHandle.forSession(this.session);

  late final PlaybackSession session;
  final _videos = <Player, VideoController>{};

  VideoController? video(Player player) => _videos[player];

  Player _mpv(TelevisionDecoder decoder) {
    final player = _mpvPlayer();
    final configuration =
        Platform.isAndroid && decoder == TelevisionDecoder.hardwareDirect
        ? const VideoControllerConfiguration(
            vo: 'mediacodec_embed',
            hwdec: 'mediacodec',
          )
        : VideoControllerConfiguration(
            enableHardwareAcceleration:
                !Platform.isIOS ||
                decoder == TelevisionDecoder.optimized ||
                decoder == TelevisionDecoder.hardwareDirect,
          );
    _videos[player] = VideoController(player, configuration: configuration);
    return player;
  }

  void dispose() => session.dispose();
}
