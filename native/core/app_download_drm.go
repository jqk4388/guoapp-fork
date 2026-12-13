package core

import (
	"context"
	"errors"
	"strings"
)

// transferDecryptedMedia 实现「解密 DRM 之后下载」。
//
// license-based DRM 只要站源交出明文内容密钥（MediaDRM.ContentKeys，或传统的
// ProviderMedia.CENCKey），就复用回环代理已有的 CENC 明文导出链：
//   nativeOpen -> nativeDecrypt -> <loopback>/<token>/<asset>.mp4?decrypt=1
//
// 之后把 decryptedUrl 当成普通单文件 MP4 交给原有下载器，得到的是不含
// DRM / 密钥标签的明文文件，可离线播放、导出与投屏。
//
// L1 Widevine 的内容密钥不出 TEE，拿不到 ContentKeys 时 HasClearKey() 为 false，
// 不会进入本函数，由 HLS 下载器给出「请在线播放或投屏」的明确提示。
func (manager *nativeDownloads) transferDecryptedMedia(ctx context.Context, job nativeDownloadJob, media ProviderMedia) (nativeDownloadResult, error) {
	if manager.engine == nil {
		return nativeDownloadResult{}, errors.New("下载服务未初始化，请重启应用后重试")
	}
	stream, err := manager.engine.streamServer()
	if err != nil {
		return nativeDownloadResult{}, err
	}
	if err := stream.ensureLoopback(ctx); err != nil {
		return nativeDownloadResult{}, err
	}
	source := SourceFromDramaID(job.Drama.ID)
	local, token := stream.nativeOpen(source, media)
	defer stream.nativeRelease(token)
	if err := stream.nativeDecrypt(ctx, token, media); err != nil {
		return nativeDownloadResult{}, err
	}
	plainURL := local
	if !strings.Contains(plainURL, "?") {
		plainURL += "?decrypt=1"
	}
	// 明文链路已是单个 MP4：清掉加密相关字段，避免下载器再按密文清单/密钥处理，
	// 同时保证 nativeDownloadResult.key 为空（本地文件不再需要二次解密）。
	plain := media
	plain.URL = plainURL
	plain.Playlist = ""
	plain.HLSKey, plain.CENCKey, plain.PESKey = nil, nil, nil
	plain.DRM, plain.Subtitles, plain.Variants = nil, nil, nil
	return manager.transferMedia(ctx, job, plain, media.URL)
}
