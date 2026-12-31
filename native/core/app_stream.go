package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const streamCopyBufferSize = 128 << 10

var streamCopyBufferPool = sync.Pool{
	New: func() any { return new([streamCopyBufferSize]byte) },
}

type streamWriterOnly struct{ io.Writer }
type streamReaderOnly struct{ io.Reader }

func getStreamCopyBuffer() *[streamCopyBufferSize]byte {
	return streamCopyBufferPool.Get().(*[streamCopyBufferSize]byte)
}

func putStreamCopyBuffer(buf *[streamCopyBufferSize]byte) {
	streamCopyBufferPool.Put(buf)
}

type nativeStreamAsset struct {
	vod           bool
	transform     string
	kind          string
	address       string
	localFile     string
	// localPlainFile 是 Android 端「解码后导出」产出的明文 MP4，
	// 由回环服务直接按 Range 提供，不经过上游请求，也不再做 CENC 解密。
	localPlainFile string
	data           []byte
	contentType    string
	total          int64
	etag           string
	modified       string
	rewritten      string
	rewrittenAds   bool
	rewrittenDone  bool
	// headers 是转发到上游时需要额外注入的请求头（字幕自定义头、DRM licenseHeaders）。
	headers map[string]string
}

type nativeStreamSession struct {
	video               videoSession
	segmentSamples      atomic.Uint32
	transform           MediaTransform
	origin              string
	credentials         *MediaCredentials
	source              string
	mu                  sync.Mutex
	assets              map[string]nativeStreamAsset
	referer             string
	key                 []byte
	ctx                 context.Context
	cancel              context.CancelFunc
	lastUsed            time.Time
	diagnosticID        string
	cencKey             []byte
	cencAuto            bool
	cencMu              sync.Mutex
	cenc                *cencLayout
	cencPrefix          []byte
	cencPrefixTotal     int64
	pesKey              []byte
	drm                 *MediaDRM
	drmLicenseAsset     string
	drmCertificateAsset string
	subtitleAssets      []string
	playlistProvided    bool
	// dashBase 是 DASH 清单上游目录地址；非空表示清单已注入回环 BaseURL，
	// 播放器随后按 {origin}/{token}/dash/<相对路径> 请求分片。
	dashBase string
	// decodedExport 非空表示该会话是「解码后投屏」使用的明文导出流。
	decodedExport string
}

type nativeStreamServer struct {
	videoCache *videoCache
	mu         sync.Mutex
	listenerMu sync.Mutex
	downloader *Downloader
	address    string
	sessions   map[string]*nativeStreamSession
	server     *http.Server
	lan        *http.Server
	lanPort    int
	lanListen  string
}

func (stream *nativeStreamServer) lanOrigin(device string) (string, error) {
	if _, _, err := net.SplitHostPort(device); err != nil {
		device = net.JoinHostPort(device, "80")
	}
	probe, err := net.Dial("udp4", device)
	if err != nil {
		return "", fmt.Errorf("无法确定本机在局域网中的地址：%w", err)
	}
	host := probe.LocalAddr().(*net.UDPAddr).IP.String()
	_ = probe.Close()
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.lan == nil {
		listener, err := net.Listen("tcp4", stream.lanListen)
		if err != nil {
			return "", fmt.Errorf("无法开启局域网投屏服务：%w", err)
		}
		stream.lan = &http.Server{Handler: http.HandlerFunc(stream.nativeServe), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
		stream.lanPort = listener.Addr().(*net.TCPAddr).Port
		go func(server *http.Server) { _ = server.Serve(listener) }(stream.lan)
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(stream.lanPort)), nil
}

func (stream *nativeStreamServer) lanClose() {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.lan != nil {
		_ = stream.lan.Close()
		stream.lan = nil
	}
}

func (session *nativeStreamSession) lanPlaylist(request *http.Request, body string) string {
	if origin := "http://" + request.Host; origin != session.origin {
		return strings.ReplaceAll(body, session.origin+"/", origin+"/")
	}
	return body
}

func (stream *nativeStreamServer) nativeRequest(request *http.Request) (*http.Response, error) {
	client := *stream.downloader.client
	client.Timeout = 0
	info, _ := request.Context().Value(nativeStreamDiagnosticKey{}).(nativeStreamDiagnostic)
	response, err := stream.downloader.doMediaRequestWithClient(request, &client)
	if err != nil {
		stream.nativeLogError(info, "upstream_error", request.URL.String(), err, "")
		return response, err
	}
	address := request.URL.String()
	if response.Request != nil && response.Request.URL != nil {
		address = response.Request.URL.String()
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		stream.nativeLog(info, "upstream_status", address, "", response.StatusCode, response.Header.Get("Content-Type"))
	}
	response.Body = &nativeDiagnosticBody{ReadCloser: response.Body, stream: stream, info: info, address: address}
	return response, nil
}

var nativePlaylistURI = regexp.MustCompile(`URI="([^"]+)"`)

func newNativeStreamServer(d *Downloader) (*nativeStreamServer, error) {
	stream := &nativeStreamServer{downloader: d, lanListen: ":0", sessions: map[string]*nativeStreamSession{}}
	if err := stream.startLoopback(); err != nil {
		return nil, err
	}
	return stream, nil
}

// startLoopback requires listenerMu once the stream has been published.
func (stream *nativeStreamServer) startLoopback() error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		recordStreamListener(stream.downloader, "listen_failed", 0, err)
		return errors.New("无法初始化本机播放器")
	}
	server := &http.Server{Handler: http.HandlerFunc(stream.nativeServe), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	previous := stream.server
	stream.server = server
	stream.address = "http://" + listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port
	recordStreamListener(stream.downloader, "listen_started", port, nil)
	go func() {
		recordStreamListener(stream.downloader, "listen_exited", port, server.Serve(listener))
	}()
	if previous != nil {
		_ = previous.Close()
	}
	return nil
}

func (stream *nativeStreamServer) ensureLoopback(ctx context.Context) error {
	stream.listenerMu.Lock()
	defer stream.listenerMu.Unlock()
	// iOS can defunct a suspended app's listener without closing its descriptor.
	dialer := net.Dialer{Timeout: 500 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp4", strings.TrimPrefix(stream.address, "http://"))
	if conn != nil {
		_ = conn.Close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(stream.address, "http://"))
	port, _ := strconv.Atoi(portText)
	recordStreamListener(stream.downloader, "listen_probe_failed", port, err)
	return stream.startLoopback()
}

func recordStreamListener(d *Downloader, event string, port int, err error) {
	level := "info"
	message := fmt.Sprintf("port=%d", port)
	switch {
	case errors.Is(err, http.ErrServerClosed):
		message += " reason=server_closed"
	case err != nil:
		level = "warning"
		message += " reason=" + nativeStreamError(err)
		var errno syscall.Errno
		if errors.As(err, &errno) {
			message += fmt.Sprintf(" errno=%d", errno)
		}
	}
	d.recordDiagnostic(diagnosticEvent{
		Event: "stream." + event, Level: level, Host: "127.0.0.1", Message: message,
	})
}

func (stream *nativeStreamServer) nativeOpen(source string, media ProviderMedia) (string, string) {
	return stream.openEpisode(source, "", media)
}

func (stream *nativeStreamServer) openEpisode(source, episode string, media ProviderMedia) (string, string) {
	tokenBytes := make([]byte, 24)
	if _, err := rand.Read(tokenBytes); err != nil {
		panic(err)
	}
	token := hex.EncodeToString(tokenBytes)
	ctx, cancel := context.WithCancel(providerMediaContext(context.Background(), media.Credentials))
	stream.listenerMu.Lock()
	origin := stream.address
	stream.listenerMu.Unlock()
	cencKey := append([]byte(nil), media.CENCKey...)
	if len(cencKey) == 0 && media.DRM.HasClearKey() {
		// license-based DRM 带明文内容密钥时复用 CENC 明文导出链。
		// cencAuto 保持 false：普通播放仍是密文，只有 ?decrypt=1 才输出明文供下载/投屏。
		cencKey = append([]byte(nil), media.DRM.DefaultKey()...)
	}
	session := &nativeStreamSession{
		transform: media.MediaTransform, origin: origin, assets: map[string]nativeStreamAsset{},
		referer: media.Referer, key: media.HLSKey, cencKey: cencKey,
		pesKey: append([]byte(nil), media.PESKey...), drm: media.DRM, playlistProvided: media.Playlist != "",
		ctx: ctx, cancel: cancel, lastUsed: time.Now(), credentials: media.Credentials,
		source: source, diagnosticID: nativeStreamID(token),
	}
	session.video.init(stream, session, episode, media)
	stream.mu.Lock()
	for id, old := range stream.sessions {
		if time.Since(old.lastUsed) > 10*time.Minute {
			stream.nativeCancel(old, "idle_expired")
			delete(stream.sessions, id)
		}
	}
	if len(stream.sessions) >= 8 {
		oldest := ""
		for id, old := range stream.sessions {
			if oldest == "" || old.lastUsed.Before(stream.sessions[oldest].lastUsed) {
				oldest = id
			}
		}
		stream.nativeCancel(stream.sessions[oldest], "capacity_eviction")
		delete(stream.sessions, oldest)
	}
	stream.sessions[token] = session
	stream.mu.Unlock()
	entry := nativeStreamAsset{kind: "media", address: media.URL, contentType: "video/mp4"}
	lowerPath := ""
	if parsedURL, parseErr := url.Parse(media.URL); parseErr == nil {
		lowerPath = strings.ToLower(parsedURL.Path)
	}
	isHLS := media.MediaTransform != (MediaTransform{}) || media.Playlist != "" || strings.HasSuffix(lowerPath, ".m3u8")
	isDASH := strings.HasSuffix(lowerPath, ".mpd")
	if isHLS {
		entry.contentType = "application/vnd.apple.mpegurl"
	}
	if isDASH {
		entry.contentType = "application/dash+xml"
	}
	if media.Playlist != "" {
		entry.data = []byte(media.Playlist)
		entry.contentType = "application/vnd.apple.mpegurl"
		if strings.Contains(strings.TrimSpace(strings.TrimPrefix(media.Playlist, "\ufeff")), "<MPD") {
			entry.contentType = "application/dash+xml"
		}
	}
	if isHLS || isDASH || strings.Contains(entry.contentType, "mpegurl") || strings.Contains(entry.contentType, "dash+xml") {
		entry.kind = "entry_playlist"
		entry.transform = session.transform.Playlist
	}
	stream.registerDRMAssets(token, session, media.DRM)
	stream.registerSubtitleAssets(token, session, media.Subtitles)
	return stream.nativeAsset(token, session, entry), token
}

func (stream *nativeStreamServer) nativeCancel(session *nativeStreamSession, reason string) {
	if reason != "release" {
		stream.nativeLog(nativeStreamDiagnostic{session: session.diagnosticID, source: session.source}, "session_cancel", "", "reason="+reason, 0, "")
	}
	session.cancel()
	session.video.report(stream, session)
}

func (stream *nativeStreamServer) nativeRelease(token string) {
	stream.mu.Lock()
	if session := stream.sessions[token]; session != nil {
		stream.nativeCancel(session, "release")
		delete(stream.sessions, token)
	}
	stream.mu.Unlock()
}

func nativeAssetID(address, parsedPath, contentType string) string {
	digest := sha256.Sum256([]byte(address + "\x00" + contentType))
	extension := ".ts"
	if parsedPath == "" {
		if parsed, err := url.Parse(address); err == nil {
			parsedPath = parsed.Path
		}
	}
	switch candidate := strings.ToLower(path.Ext(parsedPath)); candidate {
	case ".m3u8", ".ts", ".m4s", ".mpd", ".mp4", ".aac", ".m4a", ".mp3", ".vtt", ".webvtt", ".key":
		extension = candidate
	}
	switch contentType {
	case "application/vnd.apple.mpegurl":
		extension = ".m3u8"
	case "application/dash+xml":
		extension = ".mpd"
	case "application/octet-stream":
		extension = ".key"
	case "video/mp4":
		extension = ".mp4"
	}
	return hex.EncodeToString(digest[:12]) + extension
}

func (stream *nativeStreamServer) nativeAsset(token string, session *nativeStreamSession, asset nativeStreamAsset) string {
	id := nativeAssetID(asset.address, "", asset.contentType)
	session.mu.Lock()
	if previous, found := session.assets[id]; !found || len(previous.data) == 0 || len(asset.data) > 0 {
		session.assets[id] = asset
	}
	session.mu.Unlock()
	return session.origin + "/" + token + "/" + id
}

func (stream *nativeStreamServer) nativeRewrite(token string, session *nativeStreamSession, body, base string) (string, error) {
	// DRM 清单里的 #EXT-X-KEY / skd:// 不能当广告段过滤，否则密钥标签会被误删。
	if stream.downloader.filterHLSAdsEnabled() && session.drm == nil {
		body = FilterHLSAds(body, base)
	}
	parsedBase, baseErr := url.Parse(base)
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	output := make([]string, 0, len(lines))
	type stagedAsset struct {
		id    string
		asset nativeStreamAsset
	}
	staged := make([]stagedAsset, 0, len(lines)/2)
	prefix := session.origin + "/" + token + "/"
	vod := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "#EXT-X-ENDLIST" {
			vod = true
			break
		}
	}
	nextPlaylist := false
	var transform hlsTransformState
	for _, line := range lines {
		text := strings.TrimSpace(line)
		if session.transform.Segment != "" {
			transform.observe(text)
		}
		rewrite := func(reference string, key bool, contentType string) string {
			if strings.HasPrefix(reference, "data:") {
				return reference
			}
			if baseErr != nil {
				return ""
			}
			relative, err := url.Parse(reference)
			if err != nil {
				return ""
			}
			resolved := parsedBase.ResolveReference(relative)
			address := resolved.String()
			if !IsProviderHTTPMediaURL(address) {
				// license-based DRM 的密钥 URI（skd://expressplay_token 等）不是媒体地址，
				// 原样交给播放器，由 DRM 会话经 license 代理取密钥。
				if key && session.drm != nil {
					return reference
				}
				return ""
			}
			kind := "segment"
			switch contentType {
			case "application/vnd.apple.mpegurl":
				kind = "child_playlist"
			case "application/octet-stream":
				kind = "key"
			case "video/mp4":
				kind = "map"
			}
			asset := nativeStreamAsset{kind: kind, address: address, contentType: contentType, vod: vod}
			if key && len(session.key) == 16 {
				asset.data = append([]byte{}, session.key...)
				asset.contentType = "application/octet-stream"
			}
			if kind == "child_playlist" {
				asset.transform = session.transform.Playlist
			} else if kind == "segment" && !strings.HasPrefix(text, "#") {
				asset.transform = transform.segmentRule(session.transform.Segment, reference)
			}
			identity := asset.contentType
			if asset.transform != "" && kind == "segment" {
				identity = asset.transform
			}
			id := nativeAssetID(asset.address, resolved.Path, identity)
			staged = append(staged, stagedAsset{id: id, asset: asset})
			return prefix + id
		}
		if text != "" && !strings.HasPrefix(text, "#") {
			contentType := ""
			if nextPlaylist {
				contentType = "application/vnd.apple.mpegurl"
			}
			line = rewrite(text, false, contentType)
			nextPlaylist = false
			if line == "" {
				return "", errors.New("播放列表中的媒体地址无效")
			}
		} else if strings.Contains(text, "URI=") {
			invalid := false
			line = nativePlaylistURI.ReplaceAllStringFunc(line, func(match string) string {
				reference := nativePlaylistURI.FindStringSubmatch(match)[1]
				key := strings.HasPrefix(text, "#EXT-X-KEY:") || strings.HasPrefix(text, "#EXT-X-SESSION-KEY:")
				contentType := ""
				switch {
				case key:
					contentType = "application/octet-stream"
				case strings.HasPrefix(text, "#EXT-X-MAP:"):
					contentType = "video/mp4"
				case strings.HasPrefix(text, "#EXT-X-MEDIA:"), strings.HasPrefix(text, "#EXT-X-I-FRAME-STREAM-INF:"), strings.HasPrefix(text, "#EXT-X-RENDITION-REPORT:"):
					contentType = "application/vnd.apple.mpegurl"
				}
				updated := rewrite(reference, key, contentType)
				if updated == "" {
					invalid = true
				}
				if updated != "" && strings.HasPrefix(text, "#EXT-X-MEDIA:") && strings.Contains(text, "TYPE=SUBTITLES") {
					// 记录清单内嵌字幕的回环地址，投屏时由 Dart 层把 host 换成局域网地址。
					session.mu.Lock()
					session.subtitleAssets = append(session.subtitleAssets, updated)
					session.mu.Unlock()
				}
				return "URI=\"" + updated + "\""
			})
			if invalid {
				return "", errors.New("播放列表中的附属地址无效")
			}
		}
		if strings.HasPrefix(text, "#EXT-X-STREAM-INF:") {
			nextPlaylist = true
		}
		output = append(output, line)
	}
	if len(staged) > 0 {
		session.mu.Lock()
		for _, item := range staged {
			if previous, found := session.assets[item.id]; !found || len(previous.data) == 0 || len(item.asset.data) > 0 {
				session.assets[item.id] = item.asset
			}
		}
		session.mu.Unlock()
	}
	return strings.Join(output, "\n"), nil
}

func (stream *nativeStreamServer) nativeServe(writer http.ResponseWriter, request *http.Request) {
	// license-based DRM 的许可证挑战是 POST，需要放行；其余媒体请求仍只读。
	if request.Method != http.MethodGet && request.Method != http.MethodHead && request.Method != http.MethodPost {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parts := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
	if len(parts) < 2 {
		http.NotFound(writer, request)
		return
	}
	stream.mu.Lock()
	session := stream.sessions[parts[0]]
	if session != nil {
		session.lastUsed = time.Now()
	}
	stream.mu.Unlock()
	if session == nil {
		http.Error(writer, "播放已结束", http.StatusGone)
		return
	}
	session.mu.Lock()
	asset, found := session.assets[parts[1]]
	if !found {
		asset, found = session.dashPathAssetLocked(parts)
	}
	session.mu.Unlock()
	info := nativeStreamDiagnostic{session: session.diagnosticID, asset: asset.kind, source: session.source}
	if !found {
		stream.nativeLog(info, "asset_missing", "", "", 0, "")
		http.NotFound(writer, request)
		return
	}
	// 解码后投屏：文件已是明文 MP4，直接按 Range 提供给局域网接收端，
	// 不再走上游请求，也不再进入 CENC 解密分支。
	if asset.localPlainFile != "" {
		writer.Header().Set("Cache-Control", "no-store")
		stream.nativeServeLocalPlain(writer, request, asset.localPlainFile)
		return
	}
	ctx, cancel := context.WithCancel(providerMediaContext(withProxySource(request.Context(), session.source), session.credentials))
	defer cancel()
	ctx = context.WithValue(ctx, nativeStreamDiagnosticKey{}, info)
	stop := context.AfterFunc(session.ctx, cancel)
	defer stop()
	writer.Header().Set("Cache-Control", "no-store")
	if asset.kind == "license" {
		if request.Method == http.MethodPost {
			stream.nativeServeLicense(ctx, writer, request, session, asset, info)
			return
		}
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			writer.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	}
	if len(session.cencKey) > 0 && asset.kind == "media" && (session.cencAuto || request.URL.Query().Get("decrypt") == "1") {
		stream.nativeServeDecrypted(ctx, writer, request, session, asset)
		return
	}
	if len(asset.data) > 0 && asset.total > int64(len(asset.data)) {
		if stream.nativeServePrefix(ctx, writer, request, session, asset) {
			return
		}
		asset.data = nil
	}
	if len(asset.data) > 0 {
		if strings.Contains(asset.contentType, "dash+xml") {
			stream.nativeServeDashManifest(writer, request, session, parts[0], asset.address, asset.data)
		} else if strings.Contains(asset.contentType, "mpegurl") {
			filterAds := stream.downloader.filterHLSAdsEnabled()
			var body string
			var err error
			if asset.rewrittenDone && asset.rewrittenAds == filterAds {
				body = asset.rewritten
			} else {
				body, err = stream.nativeRewrite(parts[0], session, string(asset.data), asset.address)
				if err != nil {
					stream.nativeLog(info, "playlist_rewrite", asset.address, "kind="+nativePlaylistKind(string(asset.data))+" error="+nativeStreamError(err), 0, "")
					http.Error(writer, err.Error(), http.StatusBadGateway)
					return
				}
				session.mu.Lock()
				if cur, ok := session.assets[parts[1]]; ok && len(cur.data) == len(asset.data) {
					cur.rewritten = body
					cur.rewrittenAds = filterAds
					cur.rewrittenDone = true
					session.assets[parts[1]] = cur
				}
				session.mu.Unlock()
			}
			writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			if request.Method == http.MethodGet {
				_, _ = io.WriteString(writer, session.lanPlaylist(request, body))
			}
		} else {
			writer.Header().Set("Content-Type", asset.contentType)
			if asset.etag != "" {
				writer.Header().Set("ETag", asset.etag)
			}
			http.ServeContent(writer, request, parts[len(parts)-1], time.Time{}, bytes.NewReader(asset.data))
		}
		return
	}
	if asset.transform != "" {
		stream.serveTransformedHLS(ctx, writer, request, parts[0], session, asset, info)
		return
	}
	if asset.kind == "segment" && len(session.pesKey) == 16 {
		// 播放器对 TS 分片发出非 0 起点的 Range（seek / 探测 / 播放出错后自动恢复）时，
		// 直接转发只会拿到 CDN 的中段密文：PES 与 16 字节块边界都无法对齐，
		// 整段都是乱码。改为向 CDN 取整段分片，整体解密后再按请求 Range 返回明文。
		if request.Method == http.MethodGet && nativePESNeedsWholeSegment(request.Header.Get("Range")) {
			stream.nativeServePESWholeSegment(ctx, writer, request, session, asset, parts[1])
			return
		}
	} else if asset.kind == "segment" && session.playlistProvided {
		// 模块给了自定义播放列表却没带 pesKey：留一条诊断线索，但不拦截，
		// 避免误伤同样提供 playlist、却并非 PES 私有加密的其它片源。
		stream.nativeLog(info, "pes_key_absent", asset.address, "播放列表已提供但 pesKey 缺失", 0, asset.contentType)
	}
	upstream, err := http.NewRequestWithContext(ctx, request.Method, asset.address, nil)
	if err != nil {
		http.Error(writer, "媒体地址无效", http.StatusBadGateway)
		return
	}
	upstream.Header.Set("User-Agent", UserAgent)
	upstream.Header.Set("Referer", session.referer)
	for name, value := range asset.headers {
		if value != "" && !strings.EqualFold(name, "Content-Length") {
			upstream.Header.Set(name, value)
		}
	}
	for _, name := range []string{"Range", "If-Range"} {
		if value := request.Header.Get(name); value != "" {
			upstream.Header.Set(name, value)
		}
	}
	response, err := stream.videoRequest(session, asset, upstream)
	if err != nil {
		http.Error(writer, "读取媒体失败，请重试", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		err := stream.downloader.catalogResponseError(upstream, response, body)
		http.Error(writer, err.Error(), response.StatusCode)
		return
	}
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	finalURL := upstream.URL
	if response.Request != nil && response.Request.URL != nil {
		finalURL = response.Request.URL
	}
	contentIsMP4 := strings.Contains(contentType, "video/mp4")
	if contentIsMP4 && request.Header.Get("Range") != "" {
		for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
			if value := response.Header.Get(name); value != "" {
				writer.Header().Set(name, value)
			}
		}
		writer.WriteHeader(response.StatusCode)
		if request.Method == http.MethodGet {
			buf := getStreamCopyBuffer()
			defer putStreamCopyBuffer(buf)
			_, _ = io.CopyBuffer(streamWriterOnly{writer}, streamReaderOnly{response.Body}, buf[:])
		}
		return
	}
	playlist := strings.Contains(contentType, "mpegurl") ||
		(strings.HasSuffix(strings.ToLower(finalURL.Path), ".m3u8") && !contentIsMP4)
	manifest := strings.Contains(contentType, "dash+xml") || strings.HasSuffix(strings.ToLower(finalURL.Path), ".mpd")
	reader := bufio.NewReader(response.Body)
	if request.Method == http.MethodGet {
		peek, _ := reader.Peek(512)
		head := strings.TrimSpace(strings.TrimPrefix(string(peek), "\ufeff"))
		bodyIsPlaylist := strings.HasPrefix(head, "#EXTM3U")
		if bodyIsPlaylist {
			playlist = true
		} else if strings.Contains(head, "<MPD") {
			manifest = true
		} else if contentIsMP4 {
			playlist = false
		}
	}
	if playlist && request.Method == http.MethodHead {
		writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		writer.WriteHeader(http.StatusOK)
		return
	}
	if manifest && request.Method == http.MethodHead {
		writer.Header().Set("Content-Type", "application/dash+xml")
		writer.WriteHeader(http.StatusOK)
		return
	}
	if manifest && request.Method == http.MethodGet {
		body, err := io.ReadAll(io.LimitReader(reader, 4<<20+1))
		if err != nil || len(body) > 4<<20 {
			stream.nativeLogError(info, "manifest_read_failed", finalURL.String(), err, contentType)
			http.Error(writer, "播放清单过大或读取失败", http.StatusBadGateway)
			return
		}
		if !strings.Contains(strings.TrimPrefix(string(body), "\ufeff"), "<MPD") {
			stream.nativeLog(info, "manifest_invalid", finalURL.String(), "", 0, contentType)
			http.Error(writer, "播放清单无效", http.StatusBadGateway)
			return
		}
		stream.nativeServeDashManifest(writer, request, session, parts[0], finalURL.String(), body)
		return
	}
	if playlist && request.Method == http.MethodGet {
		body, err := readMediaBody(reader, response.ContentLength, 4<<20)
		if err != nil {
			stream.nativeLogError(info, "playlist_read_failed", finalURL.String(), err, contentType)
			http.Error(writer, "播放列表过大或读取失败", http.StatusBadGateway)
			return
		}
		text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
		if !strings.HasPrefix(text, "#EXTM3U") {
			stream.nativeLog(info, "playlist_invalid", finalURL.String(), "", 0, contentType)
			http.Error(writer, "播放列表无效", http.StatusBadGateway)
			return
		}
		if asset.kind == "subtitle" {
			// 站点的字幕轨是 WebVTT 播放列表（多个 .vtt 分片），而 Media3 / mpv 的
			// 外挂字幕只接受单个 VTT。这里把分片拉下来合并成一个明文 WebVTT。
			stream.nativeServeSubtitlePlaylist(ctx, writer, session, asset, text, finalURL)
			return
		}
		rewritten, err := stream.nativeRewrite(parts[0], session, text, finalURL.String())
		if err != nil {
			stream.nativeLog(info, "playlist_rewrite", finalURL.String(), "kind="+nativePlaylistKind(text)+" error="+nativeStreamError(err), 0, contentType)
			http.Error(writer, err.Error(), http.StatusBadGateway)
			return
		}
		writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(writer, session.lanPlaylist(request, rewritten))
		return
	}
	if request.Method == http.MethodGet && len(session.pesKey) == 16 && asset.kind == "segment" && nativeWholeBody(response) {
		// 阿里云私有加密分片：边下边解 PES 载荷，长度不变，所以 Content-Length 原样透传。
		body, err := newPESDecryptReader(reader, session.pesKey)
		if err != nil {
			http.Error(writer, "分片密钥无效", http.StatusBadGateway)
			return
		}
		for _, name := range []string{"Content-Type", "Content-Length", "Content-Range"} {
			if value := response.Header.Get(name); value != "" {
				writer.Header().Set(name, value)
			}
		}
		writer.WriteHeader(response.StatusCode)
		buf := getStreamCopyBuffer()
		defer putStreamCopyBuffer(buf)
		_, _ = io.CopyBuffer(streamWriterOnly{writer}, body, buf[:])
		return
	}
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		if value := response.Header.Get(name); value != "" {
			writer.Header().Set(name, value)
		}
	}
	writer.WriteHeader(response.StatusCode)
	if request.Method == http.MethodGet {
		buf := getStreamCopyBuffer()
		defer putStreamCopyBuffer(buf)
		_, _ = io.CopyBuffer(streamWriterOnly{writer}, streamReaderOnly{reader}, buf[:])
	}
}

// nativePESNeedsWholeSegment 判断播放器是否请求了「非 0 起点」的 Range。
// 这类请求无法从 PES / AES 块边界开始解密，需要取整段分片整体解密后再切片。
func nativePESNeedsWholeSegment(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if !strings.HasPrefix(strings.ToLower(value), "bytes=") {
		return false
	}
	spec := strings.TrimSpace(value[len("bytes="):])
	if strings.Contains(spec, ",") {
		return true
	}
	return !strings.HasPrefix(spec, "0-")
}

// nativeServePESWholeSegment 向 CDN 取完整分片、整体做 PES 解密，
// 再用 http.ServeContent 按播放器请求的 Range 返回明文。
func (stream *nativeStreamServer) nativeServePESWholeSegment(
	ctx context.Context,
	writer http.ResponseWriter,
	request *http.Request,
	session *nativeStreamSession,
	asset nativeStreamAsset,
	name string,
) {
	upstream, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.address, nil)
	if err != nil {
		http.Error(writer, "媒体地址无效", http.StatusBadGateway)
		return
	}
	upstream.Header.Set("User-Agent", UserAgent)
	upstream.Header.Set("Referer", session.referer)
	// 强制从 0 开始取整段，保证 TS 包、PES 与 AES 块边界对齐。
	upstream.Header.Set("Range", "bytes=0-")
	response, err := stream.nativeRequest(upstream)
	if err != nil {
		http.Error(writer, "读取媒体失败，请重试", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		http.Error(writer, "读取媒体失败", response.StatusCode)
		return
	}
	const maxSegment = 128 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxSegment+1))
	if err != nil || len(raw) > maxSegment {
		http.Error(writer, "分片过大或读取失败", http.StatusBadGateway)
		return
	}
	if response.StatusCode == http.StatusPartialContent {
		start, _, total, valid := nativeContentRange(response.Header.Get("Content-Range"))
		if !valid || start != 0 || total != int64(len(raw)) {
			http.Error(writer, "分片响应不完整", http.StatusBadGateway)
			return
		}
	}
	decrypted, err := newPESDecryptReader(bytes.NewReader(raw), session.pesKey)
	if err != nil {
		http.Error(writer, "分片密钥无效", http.StatusBadGateway)
		return
	}
	plain, err := io.ReadAll(decrypted)
	if err != nil || len(plain) != len(raw) {
		http.Error(writer, "分片解密失败", http.StatusBadGateway)
		return
	}
	contentType := response.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "video/mp2t"
	}
	writer.Header().Set("Content-Type", contentType)
	writer.Header().Set("Cache-Control", "no-store")
	// ServeContent 负责解析 Range / If-Range，返回 206 + 正确的 Content-Range。
	http.ServeContent(writer, request, name, time.Time{}, bytes.NewReader(plain))
}

// registerDRMAssets 把 license / certificate 地址注册成回环代理资源。
// 播放器的 DRM 会话只访问 127.0.0.1，由代理注入请求头并转发到真实 license server；
// 这样原生播放器拿不到站点 Cookie，ExpressPlayToken 也只留在 core 侧。
func (stream *nativeStreamServer) registerDRMAssets(token string, session *nativeStreamSession, drm *MediaDRM) {
	if drm == nil {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if drm.LicenseURL != "" {
		id := "drm-license.bin"
		session.assets[id] = nativeStreamAsset{
			kind: "license", address: drm.LicenseURL, contentType: "application/octet-stream",
			headers: drm.LicenseHeaders,
		}
		session.drmLicenseAsset = session.origin + "/" + token + "/" + id
	}
	if drm.CertificateURL != "" {
		id := "drm-certificate.cer"
		session.assets[id] = nativeStreamAsset{
			kind: "certificate", address: drm.CertificateURL, contentType: "application/octet-stream",
			headers: drm.LicenseHeaders,
		}
		session.drmCertificateAsset = session.origin + "/" + token + "/" + id
	}
}

// registerSubtitleAssets 为模块显式给出的外挂字幕生成回环地址并写回 ProxyURL。
// subtitles 是切片，元素赋值会反映到调用方，随后由 nativeSubtitlesOf 生成 nativePlan。
func (stream *nativeStreamServer) registerSubtitleAssets(token string, session *nativeStreamSession, subtitles []MediaSubtitle) {
	for i := range subtitles {
		subtitle := &subtitles[i]
		if strings.TrimSpace(subtitle.URL) == "" || !IsProviderHTTPMediaURL(subtitle.URL) {
			continue
		}
		contentType := subtitle.MIMEType
		if contentType == "" {
			contentType = "text/vtt"
		}
		extension := ".vtt"
		switch contentType {
		case "application/x-subrip":
			extension = ".srt"
		case "application/ttml+xml":
			extension = ".ttml"
		case "text/plain":
			extension = ".txt"
		}
		id := fmt.Sprintf("subtitle-%d%s", i, extension)
		asset := nativeStreamAsset{
			kind: "subtitle", address: subtitle.URL, contentType: contentType,
			headers: subtitle.Headers,
		}
		proxy := session.origin + "/" + token + "/" + id
		session.mu.Lock()
		session.assets[id] = asset
		session.subtitleAssets = append(session.subtitleAssets, proxy)
		session.mu.Unlock()
		subtitle.ProxyURL = proxy
	}
}

func (stream *nativeStreamServer) sessionFor(token string) *nativeStreamSession {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.sessions[token]
}

// drmLicenseURL / drmCertificateURL 返回交给播放器的回环代理地址。
// 会话已释放时退回模块给出的原始地址，避免播放器拿到空 URL。
func (stream *nativeStreamServer) drmLicenseURL(token string, drm *MediaDRM) string {
	if drm == nil {
		return ""
	}
	if session := stream.sessionFor(token); session != nil {
		session.mu.Lock()
		defer session.mu.Unlock()
		if session.drmLicenseAsset != "" {
			return session.drmLicenseAsset
		}
	}
	return drm.licenseURLForPlayer()
}

func (stream *nativeStreamServer) drmCertificateURL(token string, drm *MediaDRM) string {
	if drm == nil {
		return ""
	}
	if session := stream.sessionFor(token); session != nil {
		session.mu.Lock()
		defer session.mu.Unlock()
		if session.drmCertificateAsset != "" {
			return session.drmCertificateAsset
		}
	}
	return drm.certificateURLForPlayer()
}

const nativeDASHPathPrefix = "dash"

var nativeDASHBaseURLPattern = regexp.MustCompile(`(?is)<BaseURL\b[^>]*>.*?</BaseURL>`)

// dashPathAssetLocked 把播放器按清单 BaseURL 请求的 {token}/dash/<相对路径>
// 还原成上游分片地址。调用方需持有 session.mu。
func (session *nativeStreamSession) dashPathAssetLocked(parts []string) (nativeStreamAsset, bool) {
	if len(parts) < 3 || parts[1] != nativeDASHPathPrefix || session.dashBase == "" {
		return nativeStreamAsset{}, false
	}
	base, err := url.Parse(session.dashBase)
	if err != nil {
		return nativeStreamAsset{}, false
	}
	relative, err := url.Parse(strings.Join(parts[2:], "/"))
	if err != nil {
		return nativeStreamAsset{}, false
	}
	contentType := "video/mp4"
	switch strings.ToLower(path.Ext(relative.Path)) {
	case ".m4a", ".aac":
		contentType = "audio/mp4"
	case ".vtt", ".webvtt":
		contentType = "text/vtt"
	}
	return nativeStreamAsset{kind: "segment", address: base.ResolveReference(relative).String(), contentType: contentType}, true
}

// nativeServeDashManifest 在 DASH 清单第一个 Period 之前注入回环 BaseURL，
// 让 SegmentTemplate / Initialization 的相对地址经由本机代理转发；
// 上游清单目录记入 session.dashBase，供分片请求还原。
func (stream *nativeStreamServer) nativeServeDashManifest(writer http.ResponseWriter, request *http.Request, session *nativeStreamSession, token, address string, body []byte) {
	text := strings.TrimPrefix(string(body), "\ufeff")
	if index := strings.Index(text, "<Period"); index >= 0 {
		head := nativeDASHBaseURLPattern.ReplaceAllString(text[:index], "")
		prefix := session.origin
		if host := request.Host; host != "" {
			prefix = "http://" + host
		}
		text = head + "<BaseURL>" + prefix + "/" + token + "/" + nativeDASHPathPrefix + "/</BaseURL>" + text[index:]
	}
	if index := strings.LastIndex(address, "/"); index > 0 {
		session.mu.Lock()
		session.dashBase = address[:index+1]
		session.mu.Unlock()
	}
	writer.Header().Set("Content-Type", "application/dash+xml")
	if request.Method == http.MethodGet {
		_, _ = io.WriteString(writer, text)
	}
}

// nativeServeLicense 转发 DRM 许可证挑战（二进制 POST body），注入模块给出的
// licenseHeaders 与站点凭据，并把响应原样回给播放器。
// 日志只记录状态码与内容类型：ExpressPlayToken 在 query 里，
// nativeStreamTarget 只取 path，不会把 token 写进诊断。
func (stream *nativeStreamServer) nativeServeLicense(
	ctx context.Context,
	writer http.ResponseWriter,
	request *http.Request,
	session *nativeStreamSession,
	asset nativeStreamAsset,
	info nativeStreamDiagnostic,
) {
	const maxLicenseBody = 2 << 20
	body, err := io.ReadAll(io.LimitReader(request.Body, maxLicenseBody+1))
	if err != nil || len(body) > maxLicenseBody {
		http.Error(writer, "DRM 许可证请求过大", http.StatusBadRequest)
		return
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, asset.address, bytes.NewReader(body))
	if err != nil {
		http.Error(writer, "DRM 许可证地址无效", http.StatusBadGateway)
		return
	}
	contentType := request.Header.Get("Content-Type")
	if contentType == "" {
		if session.drm != nil && session.drm.RequestMode == DRMRequestJSON {
			contentType = "application/json"
		} else {
			contentType = "application/octet-stream"
		}
	}
	upstream.Header.Set("Content-Type", contentType)
	upstream.Header.Set("User-Agent", UserAgent)
	upstream.Header.Set("Referer", session.referer)
	for name, value := range asset.headers {
		if value != "" && !strings.EqualFold(name, "Content-Length") {
			upstream.Header.Set(name, value)
		}
	}
	for _, name := range []string{"Authorization", "X-Requested-With"} {
		if value := request.Header.Get(name); value != "" {
			upstream.Header.Set(name, value)
		}
	}
	response, err := stream.nativeRequest(upstream)
	if err != nil {
		stream.nativeLogError(info, "drm_license_error", "", err, "")
		http.Error(writer, "DRM 许可证服务不可用，请重试", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	stream.nativeLog(info, "drm_license", "", "", response.StatusCode, response.Header.Get("Content-Type"))
	for _, name := range []string{"Content-Type", "Content-Length", "Cache-Control"} {
		if value := response.Header.Get(name); value != "" {
			writer.Header().Set(name, value)
		}
	}
	writer.WriteHeader(response.StatusCode)
	buf := getStreamCopyBuffer()
	defer putStreamCopyBuffer(buf)
	_, _ = io.CopyBuffer(streamWriterOnly{writer}, streamReaderOnly{response.Body}, buf[:])
}

// nativeServeSubtitlePlaylist 把 HLS 的 WebVTT 字幕播放列表（多个 .vtt 分片）
// 展开合并成一个明文 WebVTT，供 Media3 / mpv 作为外挂字幕加载。
// 分片时间戳按站点原样保留（GagaOOLala 的字幕分片使用全局时间轴）。
func (stream *nativeStreamServer) nativeServeSubtitlePlaylist(
	ctx context.Context,
	writer http.ResponseWriter,
	session *nativeStreamSession,
	asset nativeStreamAsset,
	playlist string,
	base *url.URL,
) {
	var lines []string
	headerWritten := false
	for _, raw := range strings.Split(strings.ReplaceAll(playlist, "\r\n", "\n"), "\n") {
		reference := strings.TrimSpace(raw)
		if reference == "" || strings.HasPrefix(reference, "#") {
			continue
		}
		relative, err := url.Parse(reference)
		if err != nil {
			continue
		}
		address := base.ResolveReference(relative).String()
		// 字幕播放列表带 CDN 签名时，相对分片没有 query，继承同一签名。
		if base.RawQuery != "" && !strings.Contains(address, "?") {
			address += "?" + base.RawQuery
		}
		if !IsProviderHTTPMediaURL(address) {
			continue
		}
		upstream, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			continue
		}
		upstream.Header.Set("User-Agent", UserAgent)
		upstream.Header.Set("Referer", session.referer)
		for name, value := range asset.headers {
			if value != "" && !strings.EqualFold(name, "Content-Length") {
				upstream.Header.Set(name, value)
			}
		}
		response, err := stream.nativeRequest(upstream)
		if err != nil {
			continue
		}
		chunk, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		_ = response.Body.Close()
		if readErr != nil {
			continue
		}
		content := strings.TrimSpace(strings.TrimPrefix(string(chunk), "\ufeff"))
		content = strings.TrimSpace(strings.TrimPrefix(content, "WEBVTT"))
		if !headerWritten {
			lines = append(lines, "WEBVTT")
			headerWritten = true
		}
		if content != "" {
			lines = append(lines, content)
		}
	}
	if len(lines) == 0 {
		http.Error(writer, "字幕播放列表为空", http.StatusBadGateway)
		return
	}
	writer.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(writer, strings.Join(lines, "\n\n")+"\n")
}
