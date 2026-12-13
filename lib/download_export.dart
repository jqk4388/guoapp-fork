import 'dart:math';

import 'package:path/path.dart' as path;

import 'app_device.dart';
import 'app_language.dart';
import 'core_bridge.dart';
import 'download_collections.dart';
import 'download_merge.dart';
import 'models.dart';

String exportFileName(String title, int number, int episodes) {
  final width = max(2, '${max(number, episodes)}'.length);
  return tr('{0} 第{1}集.mp4', [
    safeFileName(title),
    '$number'.padLeft(width, '0'),
  ]);
}

Future<void> exportDownload(
  AppRepository repository,
  DownloadJob job, {
  required bool delete,
}) async {
  final plan = await repository.localPlayback(job.drama, job.episode);
  if (plan == null ||
      !plan.local ||
      path.extension(plan.url).toLowerCase() != '.mp4') {
    throw AppFailure(tr('第 {0} 集还没有处理成 mp4，暂时不能导出', [job.episode.number]));
  }
  // 去掉「DRM 一律禁止导出」的笼统限制：只有仍带密钥的本地密文文件才拦下，
  // 解密后下载产出的明文 mp4（decryptionKey 为空）可以正常导出。
  if (plan.decryptionKey.isNotEmpty) {
    throw AppFailure(
      tr('第 {0} 集仍是加密文件，请先解密后再导出', [job.episode.number]),
    );
  }
  await AppDevice.exportVideo(
    plan.url,
    safeFileName(job.drama.title),
    exportFileName(job.drama.title, job.episode.number, job.drama.episodes),
  );
  if (!delete) return;
  final result = await controlDownloadJobs(repository, 'remove', [job.id]);
  if (result.failures.isNotEmpty) {
    throw AppFailure(
      tr('已导出，但 App 内副本未能删除：{0}', [result.failures.values.first]),
    );
  }
}
