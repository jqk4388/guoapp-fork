package core

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 用真实加密分片走一遍 nativeOpen -> 播放列表重写 -> nativeServe 的完整链路。
func TestNativeStreamServesPESDecryptedSegments(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(os.Getenv("TEMP"), "gdseg", "seg1.ts"))
	if err != nil {
		t.Skip("没有真实分片样本：", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			return
		}
		http.ServeContent(w, r, "seg.ts", time.Time{}, bytes.NewReader(data))
	}))
	defer upstream.Close()

	key, _ := hex.DecodeString("7e240533874b57576246231bc78548ea")
	playlist := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:18\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:18,\n" + upstream.URL + "/seg.ts\n#EXT-X-ENDLIST\n"
	stream, err := newNativeStreamServer(&Downloader{client: upstream.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.server.Close()
	local, token := stream.nativeOpen("guodong", ProviderMedia{URL: upstream.URL + "/list.m3u8", Playlist: playlist, Referer: "https://jellyhollow.com/", PESKey: key})
	defer stream.nativeRelease(token)

	response, err := http.Get(local)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("播放列表状态 %d", response.StatusCode)
	}
	t.Logf("播放列表：\n%s", body)
	var segment string
	for _, line := range strings.Split(string(body), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			segment = line
		}
	}
	if segment == "" {
		t.Fatalf("播放列表里没有分片：%s", body)
	}
	for _, headers := range []map[string]string{{}, {"Range": "bytes=0-"}} {
		request, _ := http.NewRequest(http.MethodGet, segment, nil)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		served, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		servedBody, _ := io.ReadAll(served.Body)
		_ = served.Body.Close()
		if served.StatusCode != http.StatusOK && served.StatusCode != http.StatusPartialContent {
			t.Fatalf("分片状态 %d", served.StatusCode)
		}
		if len(servedBody) != len(data) {
			t.Fatalf("分片长度 %d，应为 %d", len(servedBody), len(data))
		}
		if served.ContentLength != int64(len(data)) {
			t.Fatalf("Content-Length %d", served.ContentLength)
		}
		if !pesStartsWithAnnexB(servedBody) {
			t.Fatal("分片没有解密")
		}
	}
	request, _ := http.NewRequest(http.MethodGet, segment, nil)
	request.Header.Set("Range", "bytes=1000-")
	served, _ := http.DefaultClient.Do(request)
	servedBody, _ := io.ReadAll(served.Body)
	_ = served.Body.Close()
	if len(servedBody) != len(data)-1000 {
		t.Fatalf("中段 Range 长度 %d", len(servedBody))
	}
}

func pesStartsWithAnnexB(packet []byte) bool {
	for offset := 0; offset+188 <= len(packet); offset += 188 {
		if packet[offset] != 0x47 || packet[offset+1]&0x40 == 0 {
			continue
		}
		payload := offset + 4
		if packet[offset+3]&0x20 != 0 {
			payload += 1 + int(packet[offset+4])
		}
		if packet[offset+3]&0x10 == 0 || payload+9 > offset+188 {
			continue
		}
		if packet[payload] != 0 || packet[payload+1] != 0 || packet[payload+2] != 1 {
			continue
		}
		start := payload + 9 + int(packet[payload+8])
		return bytes.HasPrefix(packet[start:], []byte{0, 0, 0, 1})
	}
	return false
}
