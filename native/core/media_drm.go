package core

import (
	"errors"
	"fmt"
	"strings"
)

// license-based DRM 方案标识。iOS/FairPlay 本轮只保留数据契约，不实现播放器。
const (
	DRMSchemeWidevine  = "widevine"
	DRMSchemePlayReady = "playready"
	DRMSchemeFairPlay  = "fairplay"
	DRMSchemeClearKey  = "clearkey"
)

const (
	DRMRequestArrayBuffer = "arraybuffer"
	DRMRequestSPC         = "spc"
	DRMRequestJSON        = "json"
)

// MediaDRM 描述一个 license-based DRM 会话。
// ContentKeys 是可选的明文内容密钥（KID -> 16 字节密钥）：有密钥时 core 会产出
// 明文 decryptedUrl 供下载与投屏使用；没有密钥时仅能播放，不能导出明文。
type MediaDRM struct {
	Scheme                 string
	LicenseURL             string
	LicenseProxyURL        string
	CertificateURL         string
	CertificateProxyURL    string
	ContentID              string
	LicenseHeaders         map[string]string
	RequestMode            string
	MultiSession           bool
	ForceDefaultLicenseURI bool
	SessionID              string
	ContentKeys            map[string][]byte
}

// MediaSubtitle 是模块显式提供的外挂字幕；清单内嵌字幕不需要走这个结构。
type MediaSubtitle struct {
	URL      string
	Label    string
	Language string
	MIMEType string
	Default  bool
	Forced   bool
	Headers  map[string]string
	ProxyURL string
}

func NormalizeKID(raw string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""))
}

func (drm *MediaDRM) Validate() error {
	if drm == nil {
		return nil
	}
	switch drm.Scheme {
	case DRMSchemeWidevine, DRMSchemePlayReady, DRMSchemeFairPlay, DRMSchemeClearKey:
	default:
		return fmt.Errorf("不支持的 DRM 方案 %q", drm.Scheme)
	}
	if strings.TrimSpace(drm.LicenseURL) == "" {
		return errors.New("DRM 缺少 licenseUrl")
	}
	if drm.RequestMode == "" {
		drm.RequestMode = DRMRequestArrayBuffer
	}
	if drm.Scheme == DRMSchemeFairPlay {
		drm.RequestMode = DRMRequestSPC
	}
	for kid, key := range drm.ContentKeys {
		if len(key) != 16 {
			return fmt.Errorf("DRM 内容密钥 %s 长度应为 16 字节，实际 %d", kid, len(key))
		}
	}
	return nil
}

// DefaultKey 返回可用于 CENC 解密的默认内容密钥。
func (drm *MediaDRM) DefaultKey() []byte {
	if drm == nil || len(drm.ContentKeys) == 0 {
		return nil
	}
	for _, kid := range sortedDRMKeys(drm.ContentKeys) {
		return drm.ContentKeys[kid]
	}
	return nil
}

func (drm *MediaDRM) KeyForKID(kid string) []byte {
	if drm == nil {
		return nil
	}
	if key, ok := drm.ContentKeys[NormalizeKID(kid)]; ok {
		return key
	}
	return drm.DefaultKey()
}

func (drm *MediaDRM) HasClearKey() bool {
	return drm != nil && len(drm.DefaultKey()) == 16
}

func sortedDRMKeys(keys map[string][]byte) []string {
	out := make([]string, 0, len(keys))
	for kid := range keys {
		out = append(out, kid)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (subtitle *MediaSubtitle) Validate() error {
	if subtitle == nil {
		return nil
	}
	if strings.TrimSpace(subtitle.URL) == "" {
		return errors.New("字幕缺少 url")
	}
	if subtitle.MIMEType == "" {
		subtitle.MIMEType = "text/vtt"
	}
	switch subtitle.MIMEType {
	case "text/vtt", "application/x-subrip", "application/ttml+xml", "text/plain":
	default:
		return fmt.Errorf("不支持的字幕格式 %q", subtitle.MIMEType)
	}
	return nil
}

func IsDRMScheme(scheme string) bool {
	switch scheme {
	case DRMSchemeWidevine, DRMSchemePlayReady, DRMSchemeFairPlay, DRMSchemeClearKey:
		return true
	default:
		return false
	}
}

// nativeDRM / nativeSubtitle 是 nativePlan 的 JSON 形状，供 Dart 层消费。
type nativeDRM struct {
	Scheme          string            `json:"scheme"`
	LicenseURL      string            `json:"licenseUrl"`
	CertificateURL  string            `json:"certificateUrl,omitempty"`
	ContentID       string            `json:"contentId,omitempty"`
	LicenseHeaders  map[string]string `json:"licenseHeaders,omitempty"`
	RequestMode     string            `json:"requestMode,omitempty"`
	MultiSession    bool              `json:"multiSession,omitempty"`
	ClearContentKey string            `json:"clearContentKey,omitempty"`
	HasClearKey     bool              `json:"hasClearKey"`
}

type nativeSubtitle struct {
	URL      string            `json:"url"`
	Label    string            `json:"label,omitempty"`
	Language string            `json:"language,omitempty"`
	MIMEType string            `json:"mimeType"`
	Default  bool              `json:"default,omitempty"`
	Forced   bool              `json:"forced,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	ProxyURL string            `json:"proxyUrl,omitempty"`
}

func nativeDRMOf(drm *MediaDRM) *nativeDRM {
	if drm == nil {
		return nil
	}
	key := drm.DefaultKey()
	return &nativeDRM{
		Scheme:          drm.Scheme,
		LicenseURL:      drm.licenseURLForPlayer(),
		CertificateURL:  drm.certificateURLForPlayer(),
		ContentID:       drm.ContentID,
		LicenseHeaders:  drm.LicenseHeaders,
		RequestMode:     drm.RequestMode,
		MultiSession:    drm.MultiSession,
		ClearContentKey: fmt.Sprintf("%x", key),
		HasClearKey:     len(key) == 16,
	}
}

func (drm *MediaDRM) licenseURLForPlayer() string {
	if drm.LicenseProxyURL != "" {
		return drm.LicenseProxyURL
	}
	return drm.LicenseURL
}

func (drm *MediaDRM) certificateURLForPlayer() string {
	if drm.CertificateProxyURL != "" {
		return drm.CertificateProxyURL
	}
	return drm.CertificateURL
}

func nativeSubtitlesOf(list []MediaSubtitle) []nativeSubtitle {
	if len(list) == 0 {
		return nil
	}
	out := make([]nativeSubtitle, 0, len(list))
	for _, item := range list {
		out = append(out, nativeSubtitle{
			URL:      item.ProxyURL,
			Label:    item.Label,
			Language: item.Language,
			MIMEType: item.MIMEType,
			Default:  item.Default,
			Forced:   item.Forced,
			Headers:  item.Headers,
			ProxyURL: item.ProxyURL,
		})
		if out[len(out)-1].URL == "" {
			out[len(out)-1].URL = item.URL
		}
	}
	return out
}
