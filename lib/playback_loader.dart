import 'app_language.dart';
import 'core_bridge.dart';
import 'models.dart';
import 'web_verify.dart';

class PlaybackLoader {
  PlaybackLoader(this.repository);

  static final _active = Expando<Object>();
  final AppRepository repository;
  Object? _request;
  bool _closed = false;

  /// 站源把播放地址写成 `browser://<短链>` 时，先在隐藏浏览器里走完验证，
  /// 再把落地地址塞回分集给站源模块取直链。
  Future<Episode> _verified(Episode episode) async {
    final raw = episode.raw;
    final videoUrl = raw['videoUrl'];
    if (videoUrl is! String ||
        !videoUrl.startsWith(WebVerify.marker) ||
        videoUrl.length <= WebVerify.marker.length) {
      return episode;
    }
    final resolved = await WebVerify.instance.resolve(
      videoUrl.substring(WebVerify.marker.length),
    );
    return Episode(
      Map<String, dynamic>.from(raw)
        ..['pageUrl'] = resolved
        ..['videoUrl'] = '',
      episode.number,
    );
  }

  Future<PlaybackPlan?> load(
    Drama drama,
    Episode episode, {
    int quality = 0,
    bool localOnly = false,
    bool online = false,
  }) {
    final raw = episode.raw;
    final videoUrl = raw['videoUrl'];
    final needsVerify =
        videoUrl is String &&
        videoUrl.startsWith(WebVerify.marker) &&
        videoUrl.length > WebVerify.marker.length;
    if (!needsVerify) {
      return _load(() {
        if (online) {
          return repository.resolveOnline(drama, episode, quality: quality);
        }
        if (localOnly) return _local(drama, episode);
        return repository.resolve(drama, episode, quality: quality);
      });
    }
    return _load(() async {
      final verified = await _verified(episode);
      if (online) {
        return repository.resolveOnline(drama, verified, quality: quality);
      }
      if (localOnly) return _local(drama, verified);
      return repository.resolve(drama, verified, quality: quality);
    });
  }

  Future<PlaybackPlan> _local(Drama drama, Episode episode) async {
    final plan = await repository.localPlayback(drama, episode);
    if (plan == null || !plan.local) {
      throw AppFailure(tr('本地视频不可用，请重新下载或选择在线播放。'), code: 'local_media');
    }
    return plan;
  }

  Future<PlaybackPlan?> fallback(PlaybackPlan current) =>
      _load(() => repository.fallback(current));

  Future<PlaybackPlan?> use(PlaybackPlan prepared) async {
    var claimed = false;
    try {
      return await _load(() async {
        claimed = true;
        return prepared;
      });
    } finally {
      if (!claimed) await repository.release(prepared.session);
    }
  }

  Future<PlaybackPlan?> _load(Future<PlaybackPlan> Function() resolve) async {
    if (_closed) {
      return null;
    }
    final replacing = _active[repository] != null;
    final request = Object();
    _active[repository] = _request = request;
    bool current() => identical(_active[repository], request);
    try {
      if (replacing) {
        await repository.cancelPlayback();
        if (!current()) return null;
      }
      final plan = await resolve();
      if (!current()) {
        await repository.release(plan.session);
        return null;
      }
      return plan;
    } catch (_) {
      if (!current()) return null;
      rethrow;
    } finally {
      if (current()) _active[repository] = null;
      if (identical(_request, request)) _request = null;
    }
  }

  Future<void> close() async {
    _closed = true;
    WebVerify.instance.cancel();
    if (_request == null || !identical(_active[repository], _request)) return;
    _active[repository] = _request = null;
    await repository.cancelPlayback();
  }
}
