import 'dart:io';

import 'package:path/path.dart' as path;
import 'package:path_provider/path_provider.dart';

import 'android_exo_player.dart';
import 'app_device.dart';
import 'app_language.dart';
import 'core_bridge.dart';

/// 解码后投屏的 Dart 侧入口。
///
/// Widevine L1 的内容密钥不出 TEE，native 侧无法导出明文流，DLNA 接收端也没有
/// 对应的 DRM 会话。这条链路在 Android 上用 ExoPlayer 解码（解密在 TEE 内完成），
/// 把解码画面交给 MediaCodec + MediaMuxer 重新编码成不含 DRM 的 MP4，再注册到
/// Go core 的回环服务投屏。
///
/// 由于 MediaMuxer 的 moov 写在文件末尾，必须整段导出完成后才能投屏；期间需要
/// 正常播放该集（1x 从头到尾），不能当作实时镜像投屏。
class DecodedCastExport {
  const DecodedCastExport._();

  static Future<File> fileFor(String dramaId, int index) async {
    final cache = await getApplicationCacheDirectory();
    final folder = Directory(path.join(cache.path, 'decoded-cast'));
    if (!await folder.exists()) await folder.create(recursive: true);
    final key = dramaId.hashCode.toUnsigned(32).toRadixString(16);
    return File(path.join(folder.path, 'decoded-$key-$index.mp4'));
  }

  /// 返回导出文件与是否成功接入音频轨。
  static Future<({File file, bool audio})> start(String dramaId, int index) async {
    if (!Platform.isAndroid) {
      throw AppFailure(tr('解码后投屏目前仅支持 Android'));
    }
    final file = await fileFor(dramaId, index);
    if (await file.exists()) await file.delete();
    // AudioPlaybackCapture 需要 MediaProjection 授权；拒绝时降级为纯视频导出。
    await AppDevice.requestAudioCapture();
    final result = await AndroidExoPlayer.startDecodedExport(file.path);
    if (result['ok'] != true) {
      throw AppFailure(tr('无法启动解码后导出，请先在本机播放该集'));
    }
    return (file: file, audio: result['audio'] == true);
  }

  /// 结束编码（若播放器仍在），并在文件就绪时注册到回环服务，返回投屏 token。
  static Future<String> register(
    AppRepository repository,
    String dramaId,
    int index,
  ) async {
    await AndroidExoPlayer.stopDecodedExport();
    final file = await fileFor(dramaId, index);
    if (!await file.exists() || await file.length() < 1024) return '';
    return repository.castRegisterDecodedExport(file.path);
  }

  static Future<bool> isReady(String dramaId, int index) async {
    final file = await fileFor(dramaId, index);
    return await file.exists() && await file.length() >= 1024;
  }
}
