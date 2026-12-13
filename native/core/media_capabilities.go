package core

import "runtime"

// MediaCapabilities 告诉站源模块当前平台支持哪些 DRM 与字幕能力。
// iOS/FairPlay 本轮待定，返回 drmPending=true 且 drm 为空，模块应据此不输出 FairPlay 配置。
func (d *Downloader) MediaCapabilities() map[string]any {
	caps := map[string]any{
		"platform":             runtime.GOOS,
		"drm":                  []string{},
		"drmPending":           false,
		"subtitleMimeTypes":    []string{"text/vtt", "application/x-subrip", "application/ttml+xml"},
		"inlineSubtitleTracks": true,
		"licenseProxy":         true,
		"clearExport":          true,
	}
	switch runtime.GOOS {
	case "android":
		caps["drm"] = []string{DRMSchemeWidevine, DRMSchemePlayReady}
		caps["drmScheme"] = DRMSchemeWidevine
	case "ios":
		caps["drmPending"] = true
		caps["drmScheme"] = ""
	default:
		caps["drmScheme"] = ""
	}
	return caps
}
