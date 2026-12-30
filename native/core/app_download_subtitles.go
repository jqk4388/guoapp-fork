package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

const nativeSubtitleMaxBytes = 16 << 20

type nativeDownloadSubtitle struct {
	File     string `json:"file"`
	Label    string `json:"label,omitempty"`
	Language string `json:"language,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	Default  bool   `json:"default,omitempty"`
	Forced   bool   `json:"forced,omitempty"`
}

func (manager *nativeDownloads) downloadSubtitles(ctx context.Context, job nativeDownloadJob, media ProviderMedia) []nativeDownloadSubtitle {
	if len(media.Subtitles) == 0 || manager.engine == nil || manager.engine.downloader == nil {
		return nil
	}
	directory := manager.jobDirectory(job)
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil
	}
	saved := make([]nativeDownloadSubtitle, 0, len(media.Subtitles))
	used := map[string]bool{}
	for index, subtitle := range media.Subtitles {
		if ctx.Err() != nil {
			break
		}
		body, merged, err := manager.fetchSubtitleDocument(ctx, media, subtitle)
		if err != nil || len(body) == 0 {
			continue
		}
		extension := nativeSubtitleExtension(subtitle, body, merged)
		name := fmt.Sprintf("subtitle-%d%s", index, extension)
		if used[name] {
			continue
		}
		if err := nativeDownloadWrite(filepath.Join(directory, name), body); err != nil {
			continue
		}
		used[name] = true
		saved = append(saved, nativeDownloadSubtitle{
			File:     name,
			Label:    subtitle.Label,
			Language: subtitle.Language,
			MIMEType: nativeSubtitleMIME(extension),
			Default:  subtitle.Default,
			Forced:   subtitle.Forced,
		})
	}
	return saved
}

func (manager *nativeDownloads) fetchSubtitleDocument(ctx context.Context, media ProviderMedia, subtitle MediaSubtitle) ([]byte, bool, error) {
	address := strings.TrimSpace(subtitle.URL)
	if !IsProviderHTTPMediaURL(address) {
		return nil, false, errors.New("字幕地址无效")
	}
	downloader := manager.engine.downloader
	body, finalURL, err := downloader.fetchSubtitleResource(ctx, address, media, subtitle.Headers)
	if err != nil {
		return nil, false, err
	}
	text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
	if text == "" {
		return nil, false, errors.New("字幕内容为空")
	}
	if strings.HasPrefix(text, "#EXTM3U") {
		merged, err := downloader.mergeSubtitlePlaylist(ctx, text, finalURL, media, subtitle.Headers)
		if err != nil {
			return nil, false, err
		}
		return merged, true, nil
	}
	return []byte(text + "\n"), false, nil
}

func (downloader *Downloader) fetchSubtitleResource(ctx context.Context, address string, media ProviderMedia, headers map[string]string) ([]byte, string, error) {
	request, err := http.NewRequestWithContext(providerMediaContext(ctx, media.Credentials), http.MethodGet, address, nil)
	if err != nil {
		return nil, "", err
	}
	referer := media.Referer
	for name, value := range headers {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Host") {
			continue
		}
		if strings.EqualFold(name, "Referer") {
			referer = trimmed
		}
		request.Header.Set(name, trimmed)
	}
	if referer != "" {
		request.Header.Set("Referer", referer)
	}
	response, err := downloader.doMediaRequest(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		return nil, "", fmt.Errorf("字幕服务器返回 HTTP %d", response.StatusCode)
	}
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/html") || strings.Contains(contentType, "application/json") {
		return nil, "", errors.New("字幕地址返回的不是字幕文件")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, nativeSubtitleMaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) == 0 {
		return nil, "", errors.New("字幕内容为空")
	}
	if len(body) > nativeSubtitleMaxBytes {
		return nil, "", errors.New("字幕文件过大")
	}
	finalURL := address
	if response.Request != nil && response.Request.URL != nil {
		finalURL = response.Request.URL.String()
	}
	return body, finalURL, nil
}

func (downloader *Downloader) mergeSubtitlePlaylist(ctx context.Context, playlist, base string, media ProviderMedia, headers map[string]string) ([]byte, error) {
	baseURL, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	lines := []string{"WEBVTT"}
	for _, raw := range strings.Split(strings.ReplaceAll(playlist, "\r\n", "\n"), "\n") {
		reference := strings.TrimSpace(raw)
		if reference == "" || strings.HasPrefix(reference, "#") {
			continue
		}
		relative, err := url.Parse(reference)
		if err != nil {
			continue
		}
		address := baseURL.ResolveReference(relative).String()
		if baseURL.RawQuery != "" && !strings.Contains(address, "?") {
			address += "?" + baseURL.RawQuery
		}
		if !IsProviderHTTPMediaURL(address) {
			continue
		}
		chunk, _, err := downloader.fetchSubtitleResource(ctx, address, media, headers)
		if err != nil {
			continue
		}
		content := strings.TrimSpace(strings.TrimPrefix(string(chunk), "\ufeff"))
		content = strings.TrimSpace(strings.TrimPrefix(content, "WEBVTT"))
		if content != "" {
			lines = append(lines, content)
		}
	}
	if len(lines) == 1 {
		return nil, errors.New("字幕播放列表为空")
	}
	return []byte(strings.Join(lines, "\n\n") + "\n"), nil
}

func nativeSubtitleExtension(subtitle MediaSubtitle, body []byte, merged bool) string {
	if merged {
		return ".vtt"
	}
	lower := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff")))
	if strings.HasPrefix(lower, "webvtt") {
		return ".vtt"
	}
	if strings.HasPrefix(lower, "<tt") {
		return ".ttml"
	}
	mime, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(subtitle.MIMEType)), ";")
	switch mime {
	case "application/x-subrip", "application/x-subtitle", "text/srt":
		return ".srt"
	case "application/ttml+xml":
		return ".ttml"
	case "text/vtt", "text/webvtt":
		return ".vtt"
	}
	if parsed, err := url.Parse(subtitle.URL); err == nil {
		switch strings.ToLower(path.Ext(parsed.Path)) {
		case ".srt":
			return ".srt"
		case ".ttml":
			return ".ttml"
		}
	}
	return ".vtt"
}

func nativeSubtitleMIME(extension string) string {
	switch strings.ToLower(extension) {
	case ".srt":
		return "application/x-subrip"
	case ".ttml":
		return "application/ttml+xml"
	default:
		return "text/vtt"
	}
}

func nativeSubtitleTag(subtitle nativeDownloadSubtitle, index int) string {
	tag := strings.TrimSpace(subtitle.Language)
	if tag == "" {
		tag = strings.TrimSpace(subtitle.Label)
	}
	var builder strings.Builder
	for _, r := range tag {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.':
			builder.WriteRune(r)
		case unicode.IsSpace(r):
			builder.WriteRune('-')
		}
	}
	name := strings.Trim(builder.String(), "-._")
	if runes := []rune(name); len(runes) > 24 {
		name = string(runes[:24])
	}
	if name == "" {
		name = fmt.Sprintf("%d", index+1)
	}
	return name
}

func nativeLocalFileURL(filePath string) string {
	slashed := filepath.ToSlash(filePath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func (manager *nativeDownloads) moveSubtitlesLocked(record *nativeDownloadRecord, directory, target string) {
	if len(record.Subtitles) == 0 {
		return
	}
	folder := filepath.Dir(target)
	stem := strings.TrimSuffix(filepath.Base(target), filepath.Ext(target))
	taken := map[string]bool{strings.ToLower(filepath.Base(target)): true}
	moved := make([]nativeDownloadSubtitle, 0, len(record.Subtitles))
	for index, item := range record.Subtitles {
		source := filepath.Join(directory, filepath.Base(item.File))
		info, err := os.Stat(source)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
			continue
		}
		extension := strings.ToLower(filepath.Ext(item.File))
		tag := nativeSubtitleTag(item, index)
		name := stem + "." + tag + extension
		for attempt := 2; taken[strings.ToLower(name)]; attempt++ {
			name = fmt.Sprintf("%s.%s (%d)%s", stem, tag, attempt, extension)
		}
		destination := filepath.Join(folder, name)
		_ = os.Remove(destination)
		if err := os.Rename(source, destination); err != nil {
			continue
		}
		taken[strings.ToLower(name)] = true
		item.File = name
		item.MIMEType = nativeSubtitleMIME(extension)
		moved = append(moved, item)
	}
	record.Subtitles = moved
}
