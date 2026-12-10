package core

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// 真实 CDN 链路：PES_URL / PES_KEY 指定果洞私有加密的播放列表与数据密钥，
// 经本地回环代理取第一个分片，检查视频 PES 解密后是否以 Annex-B 起始码开头。
func TestPESRealCDNStream(t *testing.T) {
	url := os.Getenv("PES_URL")
	keyHex := os.Getenv("PES_KEY")
	if url == "" || keyHex == "" {
		t.Skip("PES_URL / PES_KEY 未设置")
	}
	key, err := hex.DecodeString(keyHex)
	if err != nil || len(key) != 16 {
		t.Fatalf("密钥无效: %v", err)
	}
	engine, err := newNativeEngine(os.TempDir(), os.TempDir()+"\\zzprobe-cache2", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	text, err := engine.downloader.FetchText(ctx, TextRequest{URL: url, Referer: "https://jellyhollow.com/", UserAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(text.Body, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#EXT-X-KEY:") {
			lines[i] = ""
		}
	}
	playlist := strings.Join(lines, "\n")
	stream, err := newNativeStreamServer(engine.downloader)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.server.Close()
	local, token := stream.nativeOpen("guodong", ProviderMedia{URL: url, Playlist: playlist, Referer: "https://jellyhollow.com/", PESKey: key})
	defer stream.nativeRelease(token)
	for _, rangeHeader := range []string{"", "bytes=0-"} {
		start := time.Now()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, local, nil)
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			t.Fatalf("playlist status %d: %.200s", resp.StatusCode, body)
		}
		var segment string
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") {
				segment = line
				break
			}
		}
		if segment == "" {
			t.Fatalf("播放列表里没有分片地址")
		}
		sreq, _ := http.NewRequestWithContext(ctx, http.MethodGet, segment, nil)
		if rangeHeader != "" {
			sreq.Header.Set("Range", rangeHeader)
		}
		sresp, err := http.DefaultClient.Do(sreq)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(sresp.Body)
		sresp.Body.Close()
		video, audio, bad := pesSummary(data)
		fmt.Printf("range %-10s -> playlist %d, segment %d %s len=%d content-range=%q video=%d audio=%d bad=%d %v\n", rangeHeader, resp.StatusCode, sresp.StatusCode, sresp.Proto, len(data), sresp.Header.Get("Content-Range"), video, audio, bad, time.Since(start).Round(time.Millisecond))
		if sresp.StatusCode != http.StatusOK && sresp.StatusCode != http.StatusPartialContent {
			t.Fatalf("segment status %d", sresp.StatusCode)
		}
		if video == 0 || bad > 0 {
			t.Fatalf("解密后的视频 PES 不正常 video=%d bad=%d", video, bad)
		}
	}
}

// pesSummary 统计解密后 TS 里视频/音频 PES 的起始是否正常（逐个 PES 检查）。
func pesSummary(data []byte) (video, audio, bad int) {
	if len(data)%188 != 0 {
		return 0, 0, 1
	}
	type pesState struct {
		body []byte
	}
	states := map[int]*pesState{}
	check := func(pid int, body []byte) {
		if len(body) < 14 || body[0] != 0 || body[1] != 0 || body[2] != 1 {
			return
		}
		head := body[9+int(body[8]):]
		if len(head) < 4 {
			return
		}
		switch pid {
		case 256:
			video++
			annexB := (head[0] == 0 && head[1] == 0 && head[2] == 1) || (len(head) > 3 && head[0] == 0 && head[1] == 0 && head[2] == 0 && head[3] == 1)
			if !annexB {
				bad++
				if bad <= 3 {
					fmt.Printf("  bad video PES head: % x\n", head[:8])
				}
			}
		case 257:
			audio++
			if head[0] != 0xff || head[1]&0xf0 != 0xf0 {
				bad++
				if bad <= 3 {
					fmt.Printf("  bad audio PES head: % x\n", head[:8])
				}
				return
			}
			// 不能只看 ADTS 同步头：旧 CBC 实现第一块也是 ff f1，但后续全是乱码。
			// 这里把每个音频 PES 的所有 ADTS 帧走完，才能发现块链错误。
			offset := 0
			frames := 0
			for offset+7 <= len(head) {
				if head[offset] != 0xff || head[offset+1]&0xf0 != 0xf0 {
					bad++
					break
				}
				length := int(head[offset+3]&3)<<11 | int(head[offset+4])<<3 | int(head[offset+5]>>5)
				if length < 7 || length > 8192 || offset+length > len(head) {
					bad++
					break
				}
				offset += length
				frames++
			}
			if frames == 0 {
				bad++
			}
			if bad > 0 && bad <= 3 || frames == 0 {
				fmt.Printf("  audio PES adts frames=%d consumed=%d/%d head=% x\n", frames, offset, len(head), head[:8])
			}
		}
	}
	for offset := 0; offset+188 <= len(data); offset += 188 {
		packet := data[offset : offset+188]
		if packet[0] != 0x47 {
			bad++
			return
		}
		pid := int(packet[1]&0x1f)<<8 | int(packet[2])
		if pid < 0x100 || pid == 0x1fff {
			continue
		}
		start := packet[1]&0x40 != 0
		afc := (packet[3] >> 4) & 3
		pos := 4
		if afc&2 != 0 {
			pos += 1 + int(packet[4])
		}
		if afc&1 == 0 {
			continue
		}
		state := states[pid]
		if start {
			if state != nil {
				check(pid, state.body)
			}
			state = &pesState{}
			states[pid] = state
		}
		if state != nil {
			state.body = append(state.body, packet[pos:]...)
		}
	}
	for pid, state := range states {
		if state != nil {
			check(pid, state.body)
		}
	}
	return video, audio, bad
}
