package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// nativeServeLocalPlain 把「解码后导出」的明文 MP4 直接提供给局域网接收端。
// http.ServeContent 自带 Range / HEAD / Content-Length 处理，DLNA 设备可以边下边播。
func (stream *nativeStreamServer) nativeServeLocalPlain(writer http.ResponseWriter, request *http.Request, filePath string) {
	file, err := os.Open(filePath)
	if err != nil {
		http.Error(writer, "解码后导出文件不可用", http.StatusGone)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(writer, "解码后导出文件无效", http.StatusGone)
		return
	}
	writer.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(writer, request, path.Base(filePath), info.ModTime(), file)
}

// nativeOpenDecodedExport 注册 Android 端 MediaCodec + MediaMuxer 产出的明文 MP4，
// 返回回环地址与会话 token。token 同时也是投屏会话的释放句柄。
func (stream *nativeStreamServer) nativeOpenDecodedExport(filePath string) (string, string) {
	tokenBytes := make([]byte, 24)
	if _, err := rand.Read(tokenBytes); err != nil {
		panic(err)
	}
	token := hex.EncodeToString(tokenBytes)
	ctx, cancel := context.WithCancel(context.Background())
	stream.listenerMu.Lock()
	origin := stream.address
	stream.listenerMu.Unlock()
	session := &nativeStreamSession{
		origin: origin, assets: map[string]nativeStreamAsset{},
		ctx: ctx, cancel: cancel, lastUsed: time.Now(),
		diagnosticID: nativeStreamID(token),
	}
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
	entry := nativeStreamAsset{kind: "media", address: filePath, localPlainFile: filePath, contentType: "video/mp4"}
	local := stream.nativeAsset(token, session, entry)
	stream.mu.Lock()
	session.decodedExport = local
	stream.mu.Unlock()
	return local, token
}

func (stream *nativeStreamServer) decodedExportURL(token string) (string, error) {
	stream.mu.Lock()
	session := stream.sessions[token]
	stream.mu.Unlock()
	if session == nil || session.decodedExport == "" {
		return "", errors.New("解码后导出已失效，请重新开启解码后投屏")
	}
	return session.decodedExport, nil
}

// castRegisterDecodedExport 供 Dart 层在 Android 端完成解码后导出时注册明文文件。
// 只允许应用自身数据/缓存目录内的普通文件，避免借投屏接口读取任意路径。
func (engine *nativeEngine) castRegisterDecodedExport(ctx context.Context, input nativeInput) (any, error) {
	filePath := filepath.Clean(strings.TrimSpace(input.File))
	if filePath == "" || filePath == "." || !filepath.IsAbs(filePath) {
		return nil, errors.New("解码后导出文件路径无效")
	}
	allowed := false
	for _, root := range []string{filepath.Clean(engine.directory), filepath.Clean(engine.cacheDirectory)} {
		if root != "" && strings.HasPrefix(filePath, root+string(os.PathSeparator)) {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, errors.New("解码后导出文件不在应用目录内")
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, errors.New("解码后导出文件尚未就绪")
	}
	stream, err := engine.streamServer()
	if err != nil {
		return nil, err
	}
	if err := stream.ensureLoopback(ctx); err != nil {
		return nil, err
	}
	local, token := stream.nativeOpenDecodedExport(filePath)
	return map[string]string{"url": local, "token": token}, nil
}
