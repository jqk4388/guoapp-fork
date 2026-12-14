package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const drmTestPlaylist = `#EXTM3U
#EXT-X-VERSION:6
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="简体中文",LANGUAGE="zh-Hans",URI="zh-Hans.m3u8"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://expressplay_token",KEYFORMAT="com.apple.streamingkeydelivery",IV=0x849C2FD59EBF2A20DD62D398453E9C61
#EXTINF:4.0,
segment-1.ts
#EXT-X-ENDLIST`

const drmTestSubtitlePlaylist = `#EXTM3U
#EXT-X-TARGETDURATION:4
#EXTINF:4.0,
sub-1.vtt
#EXT-X-ENDLIST`

func TestDRMLicenseProxyAndDRMPlaylist(t *testing.T) {
	var licenseBody []byte
	var licenseHeader string
	var subtitleHeader string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/license"):
			licenseBody, _ = io.ReadAll(r.Body)
			licenseHeader = r.Header.Get("X-License-Token")
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("license-response"))
		case r.URL.Path == "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, drmTestPlaylist)
		case r.URL.Path == "/zh-Hans.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, drmTestSubtitlePlaylist)
		case r.URL.Path == "/sub.vtt":
			subtitleHeader = r.Header.Get("X-Subtitle-Token")
			w.Header().Set("Content-Type", "text/vtt")
			_, _ = io.WriteString(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n简体字幕\n")
		case r.URL.Path == "/segment-1.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte("encrypted-segment"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	engine := &nativeEngine{downloader: &Downloader{client: upstream.Client()}}
	choice := nativePlaybackChoices(ProviderMedia{
		URL: upstream.URL + "/master.m3u8",
		DRM: &MediaDRM{
			Scheme:         DRMSchemeWidevine,
			LicenseURL:     upstream.URL + "/license?ExpressPlayToken=SECRET_TOKEN",
			LicenseHeaders: map[string]string{"X-License-Token": "license-abc"},
		},
		Subtitles: []MediaSubtitle{{
			URL:      upstream.URL + "/sub.vtt",
			Label:    "简体中文",
			Language: "zh-Hans",
			MIMEType: "text/vtt",
			Headers:  map[string]string{"X-Subtitle-Token": "subtitle-xyz"},
		}},
	}, 0)
	plan, err := engine.nativeOpenPlayback(context.Background(), choice)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.nativeReleasePlayback(plan.Session)

	if plan.DRM == nil {
		t.Fatal("plan 缺少 drm 配置")
	}
	if !strings.HasPrefix(plan.DRM.LicenseURL, "http://127.0.0.1:") {
		t.Fatalf("licenseUrl 应改为回环代理，实际 %q", plan.DRM.LicenseURL)
	}
	if plan.Player != "exoplayer" {
		t.Fatalf("DRM 播放应强制 exoplayer，实际 %q", plan.Player)
	}
	if len(plan.Subtitles) != 1 || !strings.HasPrefix(plan.Subtitles[0].URL, "http://127.0.0.1:") {
		t.Fatalf("外挂字幕应改为回环代理，实际 %+v", plan.Subtitles)
	}

	// 1. 许可证挑战经回环代理转发，body 与自定义头都到达上游。
	challenge := []byte{0x08, 0x01, 0x12, 0x0a, 'c', 'h', 'a', 'l', 'l', 'e', 'n', 'g', 'e'}
	response, err := http.Post(plan.DRM.LicenseURL, "application/octet-stream", bytes.NewReader(challenge))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "license-response" {
		t.Fatalf("许可证响应异常 status=%d body=%q", response.StatusCode, body)
	}
	if !bytes.Equal(licenseBody, challenge) {
		t.Fatalf("许可证挑战未透传，上游收到 %x", licenseBody)
	}
	if licenseHeader != "license-abc" {
		t.Fatalf("licenseHeaders 未注入，上游收到 %q", licenseHeader)
	}

	// 2. DRM 清单的 skd:// 密钥 URI 必须原样保留，且不能被广告过滤误删。
	playlistResp, err := http.Get(plan.URL)
	if err != nil {
		t.Fatal(err)
	}
	playlistBody, _ := io.ReadAll(playlistResp.Body)
	_ = playlistResp.Body.Close()
	if playlistResp.StatusCode != http.StatusOK {
		t.Fatalf("DRM 清单改写失败 status=%d", playlistResp.StatusCode)
	}
	if !strings.Contains(string(playlistBody), `URI="skd://expressplay_token"`) {
		t.Fatalf("skd:// 密钥 URI 被改写或删除：\n%s", playlistBody)
	}
	if !strings.Contains(string(playlistBody), "#EXT-X-MEDIA:TYPE=SUBTITLES") {
		t.Fatalf("字幕轨被广告过滤删除：\n%s", playlistBody)
	}

	// 3. 外挂字幕经回环代理转发，自定义头到达上游。
	subtitleResp, err := http.Get(plan.Subtitles[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	subtitleBody, _ := io.ReadAll(subtitleResp.Body)
	_ = subtitleResp.Body.Close()
	if subtitleResp.StatusCode != http.StatusOK || !strings.Contains(string(subtitleBody), "WEBVTT") {
		t.Fatalf("字幕代理失败 status=%d body=%q", subtitleResp.StatusCode, subtitleBody)
	}
	if subtitleHeader != "subtitle-xyz" {
		t.Fatalf("字幕自定义头未注入，上游收到 %q", subtitleHeader)
	}
}

func TestDRMClearKeyProducesDecryptedURL(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("cenc-mp4"))
	}))
	defer upstream.Close()

	key := []byte("0123456789abcdef")
	engine := &nativeEngine{downloader: &Downloader{client: upstream.Client()}}
	choice := nativePlaybackChoices(ProviderMedia{
		URL: upstream.URL + "/video.mp4",
		DRM: &MediaDRM{
			Scheme:      DRMSchemeWidevine,
			LicenseURL:  upstream.URL + "/license",
			ContentKeys: map[string][]byte{"00112233445566778899aabbccddeeff": key},
		},
	}, 0)
	plan, err := engine.nativeOpenPlayback(context.Background(), choice)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.nativeReleasePlayback(plan.Session)

	if plan.DecryptedURL != plan.URL+"?decrypt=1" {
		t.Fatalf("明文内容密钥应产出 decryptedUrl，实际 %q", plan.DecryptedURL)
	}
	if plan.Key != "30313233343536373839616263646566" {
		t.Fatalf("明文内容密钥未写入 decryptionKey，实际 %q", plan.Key)
	}
	if plan.DRM == nil || !plan.DRM.HasClearKey {
		t.Fatal("hasClearKey 应为 true")
	}
}

func TestDRMSubtitlePlaylistIsFlattenedToSingleVTT(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/video.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nsegment.ts\n#EXT-X-ENDLIST")
		case "/zh-Hans.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nsub-1.vtt\n#EXTINF:4,\nsub-2.vtt\n#EXT-X-ENDLIST")
		case "/sub-1.vtt":
			_, _ = io.WriteString(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\n第一句\n")
		case "/sub-2.vtt":
			_, _ = io.WriteString(w, "WEBVTT\n\n00:00:05.000 --> 00:00:06.000\n第二句\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	engine := &nativeEngine{downloader: &Downloader{client: upstream.Client()}}
	choice := nativePlaybackChoices(ProviderMedia{
		URL: upstream.URL + "/video.m3u8",
		Subtitles: []MediaSubtitle{{
			URL:      upstream.URL + "/zh-Hans.m3u8",
			Label:    "简体中文",
			Language: "zh-Hans",
			MIMEType: "text/vtt",
		}},
	}, 0)
	plan, err := engine.nativeOpenPlayback(context.Background(), choice)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.nativeReleasePlayback(plan.Session)
	if len(plan.Subtitles) != 1 {
		t.Fatalf("expected one subtitle, got %d", len(plan.Subtitles))
	}

	response, err := http.Get(plan.Subtitles[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	text := string(body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("subtitle proxy status=%d body=%q", response.StatusCode, text)
	}
	if strings.Count(text, "WEBVTT") != 1 {
		t.Fatalf("合并后应只有一个 WEBVTT 头，实际 %d：\n%s", strings.Count(text, "WEBVTT"), text)
	}
	if !strings.Contains(text, "第一句") || !strings.Contains(text, "第二句") {
		t.Fatalf("字幕分片未全部合并：\n%s", text)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/vtt") {
		t.Fatalf("字幕 Content-Type 应为 text/vtt，实际 %q", response.Header.Get("Content-Type"))
	}
}

func TestDASHManifestSegmentsProxyThroughLoopback(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/videos/e8/movie.mpd":
			w.Header().Set("Content-Type", "application/dash+xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?><MPD type="static"><Period id="p"><AdaptationSet mimeType="video/mp4"><SegmentTemplate media="video/dash/segment_$Number$.m4s" initialization="video/dash/init.mp4"/></AdaptationSet></Period></MPD>`)
		case "/videos/e8/video/dash/init.mp4":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = io.WriteString(w, "init")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	engine := &nativeEngine{downloader: &Downloader{client: upstream.Client()}}
	choice := nativePlaybackChoices(ProviderMedia{
		URL: upstream.URL + "/videos/e8/movie.mpd",
		DRM: &MediaDRM{Scheme: DRMSchemeWidevine, LicenseURL: upstream.URL + "/license"},
	}, 0)
	plan, err := engine.nativeOpenPlayback(context.Background(), choice)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.nativeReleasePlayback(plan.Session)
	if !strings.HasSuffix(plan.URL, ".mpd") {
		t.Fatalf("DASH 清单回环地址应以 .mpd 结尾，实际 %q", plan.URL)
	}
	response, err := http.Get(plan.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	text := string(body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manifest status=%d body=%q", response.StatusCode, text)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "application/dash+xml") {
		t.Fatalf("清单 Content-Type 应为 application/dash+xml，实际 %q", response.Header.Get("Content-Type"))
	}
	split := strings.LastIndex(plan.URL, "/")
	wantBase := "<BaseURL>" + plan.URL[:split] + "/" + nativeDASHPathPrefix + "/</BaseURL><Period"
	if !strings.Contains(text, wantBase) {
		t.Fatalf("清单应注入回环 BaseURL %q，实际 %s", wantBase, text)
	}
	segment, err := http.Get(plan.URL[:split] + "/" + nativeDASHPathPrefix + "/video/dash/init.mp4")
	if err != nil {
		t.Fatal(err)
	}
	segmentBody, _ := io.ReadAll(segment.Body)
	_ = segment.Body.Close()
	if segment.StatusCode != http.StatusOK || string(segmentBody) != "init" {
		t.Fatalf("分片应经回环转发到上游，status=%d body=%q", segment.StatusCode, string(segmentBody))
	}
	if !strings.HasPrefix(segment.Header.Get("Content-Type"), "video/mp4") {
		t.Fatalf("分片 Content-Type 应为 video/mp4，实际 %q", segment.Header.Get("Content-Type"))
	}
}

func TestDRMSchemeValidation(t *testing.T) {
	if err := (&MediaDRM{Scheme: "unknown", LicenseURL: "https://example.com/license"}).Validate(); err == nil {
		t.Fatal("未知 DRM 方案应被拒绝")
	}
	if err := (&MediaDRM{Scheme: DRMSchemeWidevine}).Validate(); err == nil {
		t.Fatal("缺少 licenseUrl 应被拒绝")
	}
	if err := (&MediaDRM{Scheme: DRMSchemeWidevine, LicenseURL: "https://example.com/license", ContentKeys: map[string][]byte{"kid": []byte("short")}}).Validate(); err == nil {
		t.Fatal("非 16 字节内容密钥应被拒绝")
	}
	if err := (&MediaSubtitle{URL: "https://example.com/a.vtt", MIMEType: "application/pdf"}).Validate(); err == nil {
		t.Fatal("不支持的字幕格式应被拒绝")
	}
}
