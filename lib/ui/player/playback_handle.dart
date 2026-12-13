import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:media_kit/media_kit.dart';
import 'package:media_kit_video/media_kit_video.dart';

import '../../android_exo_player.dart';
import '../../core_bridge.dart';
import '../../ios_mpv_queue_player.dart';
import '../../local_store.dart';
import '../../models.dart';
import '../../playback_preferences.dart';
import '../../playback_session.dart';

Player _mpvPlayer() {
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

Player _exoPlayer({required bool software, required bool lowMemory}) {
  final configuration = const PlayerConfiguration();
  return Player(
    configuration: configuration,
    platformPlayer: AndroidExoPlayer(
      configuration: configuration,
      software: software,
      lowMemory: lowMemory,
    ),
  );
}

class PlaybackHandle {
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
    final Player Function()? nativeUpgrade;
    if (useExoPlayer) {
      main = _exoPlayer(
        software: decoder == TelevisionDecoder.software,
        lowMemory: television,
      );
      standby = null;
      nativeUpgrade = null;
    } else {
      main = _mpv(decoder);
      standby = preopen && !Platform.isIOS ? _mpv(decoder) : null;
      // Android 上若用户选了 mpv，遇到 license-based DRM 片源时主动切到 ExoPlayer。
      // 电视端与 iOS 不参与本轮 DRM 支持。
      nativeUpgrade = Platform.isAndroid && !television
          ? () => _exoPlayer(
                software: decoder == TelevisionDecoder.software,
                lowMemory: television,
              )
          : null;
    }
    session = PlaybackSession(
      repository: repository,
      store: store,
      detail: detail,
      player: main,
      standby: standby,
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
