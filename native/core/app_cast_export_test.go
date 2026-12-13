package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// P3：解码后投屏 —— Android 端产出的明文 MP4 由回环服务按 Range 提供。
func TestDecodedCastExportServesPlainMP4(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	cache := filepath.Join(root, "cache")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	content := []byte("plain-mp4-content-0123456789")
	file := filepath.Join(cache, "decoded.mp4")
	if err := os.WriteFile(file, content, 0600); err != nil {
		t.Fatal(err)
	}
	engine := &nativeEngine{
		downloader:     &Downloader{client: http.DefaultClient},
		directory:      data,
		cacheDirectory: cache,
	}
	ctx := context.Background()
	result, err := engine.castRegisterDecodedExport(ctx, nativeInput{File: file})
	if err != nil {
		t.Fatal(err)
	}
	info, ok := result.(map[string]string)
	if !ok || info["token"] == "" || info["url"] == "" {
		t.Fatalf("注册解码后导出失败：%+v", result)
	}
	stream, err := engine.streamServer()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.nativeRelease(info["token"])
	got, err := stream.decodedExportURL(info["token"])
	if err != nil || got != info["url"] {
		t.Fatalf("decodedExportURL=%q err=%v", got, err)
	}

	response, err := http.Get(info["url"])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("明文流异常 status=%d body=%q", response.StatusCode, body)
	}
	// DLNA 接收端会发 Range，必须支持 206 且返回正确字节。
	request, _ := http.NewRequest(http.MethodGet, info["url"], nil)
	request.Header.Set("Range", "bytes=5-9")
	rangeResponse, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	rangeBody, _ := io.ReadAll(rangeResponse.Body)
	_ = rangeResponse.Body.Close()
	if rangeResponse.StatusCode != http.StatusPartialContent || string(rangeBody) != string(content[5:10]) {
		t.Fatalf("Range 响应异常 status=%d body=%q", rangeResponse.StatusCode, rangeBody)
	}

	// 应用目录之外的文件不能借投屏接口暴露。
	outside := filepath.Join(root, "outside.mp4")
	if err := os.WriteFile(outside, content, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.castRegisterDecodedExport(ctx, nativeInput{File: outside}); err == nil {
		t.Fatal("应用目录外的文件不应被注册")
	}
}

// P3：解密后下载 —— 回环 token 地址不进入断点续传指纹，重试不会清空已下载文件。
func TestDecryptedDownloadIdentityIsStable(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("plain-mp4-payload"))
	}))
	defer upstream.Close()

	engine := &nativeEngine{downloader: &Downloader{client: upstream.Client()}}
	manager := &nativeDownloads{
		root:       t.TempDir(),
		engine:     engine,
		jobs:       map[string]*nativeDownloadRecord{},
		active:     map[string]context.CancelFunc{},
		converting: map[string]bool{},
	}
	job := nativeDownloadJob{ID: "job", Drama: LibraryDrama{ID: "src:drama", Source: "src"}, Index: 1}
	stable := "https://cdn.example.com/video.mp4"
	first, err := manager.transferMedia(context.Background(), job, ProviderMedia{
		URL: upstream.URL + "/token-a.mp4",
	}, stable)
	if err != nil {
		t.Fatal(err)
	}
	marker, err := os.ReadFile(filepath.Join(manager.jobDirectory(job), ".bundle"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.transferMedia(context.Background(), job, ProviderMedia{
		URL: upstream.URL + "/token-b.mp4",
	}, stable)
	if err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(filepath.Join(manager.jobDirectory(job), ".bundle"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(marker, again) {
		t.Fatalf("回环 token 变化不应改变下载指纹：%s -> %s", marker, again)
	}
	if first.file != "media.mp4" || second.file != "media.mp4" || first.key != "" || second.key != "" {
		t.Fatalf("明文导出应为不带密钥的单个 mp4：%+v %+v", first, second)
	}
	payload, err := os.ReadFile(filepath.Join(manager.jobDirectory(job), "media.mp4"))
	if err != nil || string(payload) != "plain-mp4-payload" {
		t.Fatalf("明文文件异常 data=%q err=%v", payload, err)
	}
}
