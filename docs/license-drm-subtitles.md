# guoapp license-based DRM 与字幕流实现方案

状态：P0 数据契约 / P1 回环 license 代理 / P2 Android DRM + 全平台字幕 / P3 解密后下载 + 解码后投屏 已落地；iOS FairPlay 待定
适用版本：当前 `main`（应用 2.0.12+126，模块 API 1~2，AndroidX Media3 1.9.2）
触发场景：GagaOOLala 一类「登录成功但流被 DRM 保护」的正版站源

---

## 1. 目标与范围

### 1.1 目标

1. 让站源模块能把 **license-based DRM**（Widevine / PlayReady / FairPlay）配置传给应用，由系统播放器完成授权与解密。
2. 让模块与播放器能携带、发现、切换 **字幕轨**：
   - HLS / DASH 清单内嵌字幕轨；
   - 模块显式提供的外挂字幕（WebVTT / SRT / TTML）。
3. 保持现有明文流、固定密钥流（`hlsKey` / `cencKey` / `pesKey`）、本地文件、下载、投屏链路不回归。

### 1.2 范围调整（本轮实施）

- **DRM 只做 Android（Widevine / PlayReady），iOS / FairPlay 待定**，本轮不实现 `AVPlayerBridge.swift`。
- **字幕功能全平台接上**：Android / iOS / Windows / Linux / macOS 统一走 `SubtitleController`，mpv 侧用 `sub-file` + `sid`。
- **去掉「DRM 禁止下载/投屏」限制**，改为「解密后下载、解码后投屏」：
  - 优先路径：DRM 会话拿到内容密钥后，由 `nativeStreamServer` 产出**明文** `decryptedUrl`（`?decrypt=1`），下载器与投屏（LAN origin）直接复用现有明文链路，画质无损、无需重编码；
  - 兜底路径（P3 已落地）：Android 侧 `MediaCodec` 编码器 input Surface 接 ExoPlayer 解码输出 + `MediaMuxer` 重封装成明文 MP4，再由回环服务投屏（「解码后」）。
  - 硬限制仍存在但需明确告知：Widevine L1 设备的密钥不出 TEE，若拿不到内容密钥，则解密后下载 / 直接投屏不可用，只能播放或走「解码后投屏」；代码返回明确提示而不是静默禁止。
- 不做 DRM 破解 / L1 降级绕过；不使用第三方 CDM 破解工具。
- 桌面端（Windows / Linux / macOS）**不实现 DRM 播放**，但字幕全平台可用；桌面遇到 DRM 片源仍提示在 Android 端观看。

### 1.3 实际落地状态（本轮代码）

| 层 | 已完成 | 待定 / 限制 |
| --- | --- | --- |
| Go core | `MediaDRM` / `MediaSubtitle` / `jsDRM` / `jsSubtitle` / `ProviderMedia` / `nativePlan` 全链路字段；`host.mediaCapabilities()`；回环 license POST 代理（`drm-license.bin`）；`skd://` 放行；DRM 清单跳过 `FilterHLSAds`；字幕回环代理并把 WebVTT 播放列表展开成单个 VTT；`ContentKeys` → `decryptedUrl` | 未实现 HLS SAMPLE-AES 分片实时解密；DASH MPD 分片 URL 不经回环改写（依赖 CDN 自带 `hdnts` 签名） |
| Dart | `PlaybackDRM` / `PlaybackSubtitle` / `PlaybackPlan`；全平台 `SubtitleController`；播放设置面板「字幕」选项；`AndroidExoPlayer` 传 drm/subtitles、真实文本轨、`setSubtitleTrack`；mpv 侧 `SubtitleTrack.uri` 外挂字幕；DRM 时主动从 mpv 升级到 ExoPlayer 并锁定 fallback | 无 Dart 层字幕 overlay（由播放器原生渲染）；桌面 / iOS 不实现 DRM 播放 |
| Kotlin | Media3 `DrmConfiguration`（Widevine / PlayReady）、`SubtitleConfiguration`、文本轨上报、`setSubtitle` 轨选择；`DecodedCastExporter`（H.264 + AAC 双轨 MediaCodec 编码 + MediaMuxer 明文 MP4）、`DecodedCastProjection` 授权持有者、`startDecodedExport` / `stopDecodedExport` 命令 | FairPlay / iOS 待定；音频轨要求 Android 10+ 且用户授权 MediaProjection，未授权时降级为纯视频 |
| 模块 | `gagaoolala` 返回 `drm`（优先 DASH + Widevine）与 11 条 HLS 字幕轨 | 无明文 `ContentKeys`（L1 密钥不出 TEE），因此不产出 `decryptedUrl` |
| 下载 / 投屏 | `app_cast.go` 与 `nativeDecrypt` 支持 `cencKey` / `DRM.ContentKeys` 明文导出；`transferDecryptedMedia` 让下载器改拉 `?decrypt=1` 明文 MP4；`castRegisterDecodedExport` 注册解码后明文 MP4 并按 Range 提供给 DLNA；HLS 下载器与投屏入口都给出明确提示 | 解码后导出需整段录完（MediaMuxer 的 moov 在文件末尾），不能实时镜像投屏 |

**硬限制（必须如实告知）**：GagaOOLala 使用 Widevine L1 时内容密钥不出 TEE，模块拿不到 `ContentKeys`，`plan.DecryptedURL` 为空。此时**不能**走「解密后下载 / 解密后直接投屏」，只能本机播放或先在 Android 端「解码后投屏」；代码返回「该视频受 license-based DRM 保护且没有可导出的明文内容密钥」/「请在 Android 端开启『解码后投屏』」，而不是静默禁止。

验证命令（本机工具链）：

```bash
# Go core（dsh-toolchain 的 Go 1.27.4，go.mod 要求 >= 1.26.10）
cd native && go test ./core/ -run 'TestDRM|TestStream|TestCENC|TestCast|TestDecodedCastExport|TestDecryptedDownload' -count=1 -parallel 1
# Dart
dart analyze lib
# Android（会触发 Flutter 全量编译）
cd android && ./gradlew :app:compileReleaseKotlin --offline --no-daemon
```

> 注：本机 `go test ./core/...` 全量并行时会随机命中 Windows 临时目录 `rename ... Access is denied`（杀软 / 文件锁），与代码无关；用 `-parallel 1` 或单独重跑即通过。

---

## 2. 现状核查结论

### 2.1 GagaOOLala 实测事实

| 项 | 实测结果 |
| --- | --- |
| 登录 | `POST /sc/user/login` 表单 `email` / `passwd`，不带 `csrf`；成功后下发 `PHPSESSID` / `gli` / `glu` / `glt` |
| 播放接口 | `GET /api/v1.0/sc/videos/<id>/<slug>/play` 返回 `m3u8` / `dash` / `noccDash` / `drm` |
| HLS 加密 | 子播放列表：`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://expressplay_token",KEYFORMAT="com.apple.streamingkeydelivery"`（FairPlay） |
| DASH 加密 | `ContentProtection value="cenc"` + Widevine `edef8ba9-...` + PlayReady `9a04f079-...` 的 PSSH |
| 明文变体 | 探测 `142061062.m3u8`、`*.nocc.m3u8`、`*.clear.m3u8` 均 403，只有 `*.cc.m3u8` 200 且为 FairPlay |
| 字幕 | 主 HLS 有 11 条 `#EXT-X-MEDIA:TYPE=SUBTITLES`，含 `zh-Hans.m3u8`、`zh-Hant.m3u8`、`en.m3u8` 等；DASH MPD 无字幕 AdaptationSet |
| DRM 配置随 UA 变化 | 桌面 / Android UA → `drm.widevine` + `drm.playready`；iOS Safari UA → `drm.fairplay`：`certificateURL=https://img.gagaoolala.com/fairplay.cer`，`LA_URL=https://fp.service.expressplay.com/hms/fp/rights/?ExpressPlayToken=...` |
| 站点播放器 | Bitmovin Player 8；`js/react/video.js` 中 `yt(config, drm)`：有 `fairplay` 时配置证书与 `LA_URL`，否则配置 `widevine` / `playready`，并设置 `withCredentials:true`、`manifestWithCredentials:true` |

结论：**必须让模块知道当前平台能力，按 UA / 能力选 DRM 方案**，不能硬编码 Widevine。

### 2.2 guoapp 现有播放链路

```
main.js resolveMedia()
  -> host.prepareWebMedia(media, name)       [native/core/provider_web.go]
  -> JSON: jsMedia -> ProviderMedia          [native/core/module_script.go]
  -> nativePlaybackChoices / nativeOpenPlayback
       [native/core/app_playback_routes.go]
  -> nativePlan (JSON)                      [native/core/app_runtime.go]
  -> PlaybackPlan.fromJson                   [lib/models.dart]
  -> PlaybackSession / PlaybackHandle        [lib/playback_session.dart]
  -> AndroidExoPlayer 或 media_kit(mpv)     [lib/android_exo_player.dart, lib/ios_mpv_queue_player.dart]
  -> 原生播放器
```

关键现状：

- `ProviderMedia`（`native/core/provider_media.go`）只有 `HLSKey` / `CENCKey` / `PESKey` 这些**固定密钥**字段，没有 license server 字段。
- `jsMedia`（`native/core/module_script.go` 141 行）对应无 DRM 字段。
- `nativePlan`（`native/core/app_runtime.go` 123 行）只有 `url` / `decryptedUrl` / `headers` / `decryptionKey` / `quality` / `qualities` / `session` 等。
- `PlaybackPlan`（`lib/models.dart` 407 行）只有 `decryptionKey` 等。
- Android `AndroidExoPlayer`（`lib/android_exo_player.dart`）：
  - `open` 只传 `url` / `headers` / `startMs` / `play` / `tag`；
  - `tracks` 事件里字幕轨写死 `[SubtitleTrack.auto(), SubtitleTrack.no()]`；
  - `setSubtitleTrack` 是空实现。
- Android 原生 `ExoPlayerBridge.kt` 用 Media3 1.9.2，已依赖 `media3-exoplayer-hls` / `-dash`；`buildMediaItem` 只 `setUri` + `setMediaId`，没有 `DrmConfiguration` / `SubtitleConfiguration`。
- iOS 走 `media_kit` + `IOSMpvQueuePlayer`（mpv），**mpv 不能做 FairPlay**。
- `nativeStreamServer`（`native/core/app_stream.go`）会把 m3u8 里的相对 URI 改写成 `127.0.0.1` 回环地址并注入凭据；`nativeRewrite` 的 `rewrite()` 要求 `IsProviderHTTPMediaURL(address)` 为真，而 `IsProviderHTTPMediaURL` 只接受 `http/https`。因此 `skd://expressplay_token` 会被判为无效，报「播放列表中的附属地址无效」。
- `nativeServe` 目前只接受 GET / HEAD；license 请求是 POST，需要放开。
- `nativePlaybackChoices` 的 identity 只含 URL / Referer / 三个 key / Playlist，扩展后必须把 DRM 与字幕纳入去重键。

---

## 3. 总体架构

```
┌──────────────────────────── 模块层 (JS) ────────────────────────────┐
│ resolveMedia() 输出:                                                   │
│   { url, headers/credentials, drm: {...}, subtitles: [...],          │
│     variants: [...] }                                                 │
│   host.mediaCapabilities() -> { platform, drm: [...], subtitles: [...] }│
└───────────────────────────────┬──────────────────────────────────────┘
                                │ jsMedia / ProviderMedia
┌───────────────────────────────▼──────────────────────────────────────┐
│ Go core                                                               │
│  - MediaDRMConfig / MediaSubtitle / MediaLicense                      │
│  - nativePlan 扩增字段                                                 │
│  - nativeStreamServer: 媒体清单代理 + license 代理 + 字幕文件代理          │
│      http://127.0.0.1:<port>/<token>/<asset>                          │
│      POST /<token>/license -> 注入凭据后转发 LA_URL                       │
└───────────────────────────────┬──────────────────────────────────────┘
                                │ nativePlan JSON
┌───────────────────────────────▼──────────────────────────────────────┐
│ Dart                                                                 │
│  - PlaybackPlan.drm / .subtitles                                      │
│  - PlaybackHandle 按 drm.scheme 选择播放器                              │
│  - SubtitleController 合并「内嵌轨 + 外挂轨」并持久化选择                  │
│  - 播放器设置面板新增「字幕」                                              │
└───────────────┬───────────────────────────────┬───────────────────────┘
                │ Android                        │ iOS
┌───────────────▼──────────────┐  ┌──────────────▼─────────────────────┐
│ Media3 ExoPlayer              │  │ AVPlayer (新 iOS DRM 播放器)         │
│ MediaItem.DrmConfiguration    │  │ AVContentKeySession /              │
│ MediaItem.SubtitleConfiguration│  │ AVAssetResourceLoaderDelegate      │
│ TrackSelectionParameters      │  │ AVMediaSelectionGroup(legible)      │
└───────────────────────────────┘  └────────────────────────────────────┘
```

---

## 4. 数据契约设计

### 4.1 模块输出：`jsMedia` 新增字段

`native/core/module_script.go` 的 `jsMedia` 增加：

```go
type jsDRM struct {
    Scheme         string            `json:"scheme"`         // widevine|playready|fairplay
    LicenseURL     string            `json:"licenseUrl"`
    CertificateURL string            `json:"certificateUrl"` // fairplay
    ContentID      string            `json:"contentId"`      // 可选，覆盖 skd:// 的 hostname
    LicenseHeaders map[string]string `json:"licenseHeaders"`
    RequestMode    string            `json:"requestMode"`    // arraybuffer|spc|json
    MultiSession   bool              `json:"multiSession"`
    ForceDefaultLicenseURI bool     `json:"forceDefaultLicenseUri"`
    Proxy          string            `json:"proxy"`          // loopback(默认)|direct
}

type jsSubtitle struct {
    URL      string            `json:"url"`
    Label    string            `json:"label"`
    Language string            `json:"language"` // BCP-47
    MIMEType string            `json:"mimeType"` // text/vtt|application/x-subrip|application/ttml+xml
    Default  bool              `json:"default"`
    Forced   bool              `json:"forced"`
    Headers  map[string]string `json:"headers"`
}

// jsMedia 追加
DRM       *jsDRM       `json:"drm"`
Subtitles []jsSubtitle `json:"subtitles"`
```

约定：

- `drm` 与 `hlsKey` / `cencKey` 互斥；同时出现时 core 直接报错，避免走错解密路径。
- `licenseUrl` 里的临时 token 不落盘、不写日志（诊断里打掩码）。
- `subtitles[].url` 可以是 http(s) 绝对地址，也可以是清单里相对地址；core 负责 `host.resolveUrl` / 回环代理。
- 模块用 `host.mediaCapabilities()` 判断当前平台，示例见 §8。

### 4.2 Go core 结构体

新增 `native/core/media_drm.go`：

```go
type MediaDRM struct {
    Scheme               string
    LicenseURL           string
    LicenseProxyURL      string // 回环地址，交给播放器
    CertificateURL       string
    CertificateProxyURL string
    ContentID            string
    LicenseHeaders       map[string]string
    RequestMode          string
    MultiSession         bool
    ForceDefaultLicenseURI bool
    SessionID            string
}

type MediaSubtitle struct {
    URL, Label, Language, MIMEType string
    Default, Forced                bool
    Headers                        map[string]string
    ProxyURL                       string
}
```

`ProviderMedia` 追加：

```go
DRM       *MediaDRM
Subtitles []MediaSubtitle
```

`providerMedia()` / `moduleMedia()` 双向转换补齐这些字段；`nativePlaybackChoices` 的 identity 增加 DRM scheme + license URL + 字幕 URL 列表。

### 4.3 `nativePlan` 与 Dart `PlaybackPlan`

`native/core/app_runtime.go`：

```go
type nativePlan struct {
    // ...existing...
    DRM       *nativeDRM       `json:"drm,omitempty"`
    Subtitles []nativeSubtitle `json:"subtitles,omitempty"`
    Player    string            `json:"player,omitempty"` // exoplayer|avplayer|mpv
}
```

`lib/models.dart`：

```dart
class PlaybackDRM {
  final String scheme;
  final String licenseUrl;
  final String certificateUrl;
  final String contentId;
  final Map<String, String> licenseHeaders;
  final String requestMode;
  final bool multiSession;
  bool get requiresNativePlayer => scheme.isNotEmpty;
}

class PlaybackSubtitle {
  final String url;
  final String label;
  final String language;
  final String mimeType;
  final bool isDefault;
  final bool forced;
  final Map<String, String> headers;
}

class PlaybackPlan {
  // ...existing...
  final PlaybackDRM? drm;
  final List<PlaybackSubtitle> subtitles;
  final String player;
  bool get requiresDRM => drm != null;
  bool get canDownload => !requiresDRM;
  bool get canCast => !requiresDRM;
}
```

### 4.4 新增 host API：`host.mediaCapabilities()`

在 `native/core/module_script.go` 的 host 表里增加（`api >= 2` 模块可用，`api 1` 模块调用返回 undefined 不影响）：

```go
"mediaCapabilities": func() map[string]any {
    return p.host.MediaCapabilities()
},
```

`Host` 接口增加 `MediaCapabilities() map[string]any`，`Downloader` 实现（编译期通过 build tag / 平台文件注入）：

```json
{
  "platform": "android",
  "drm": ["widevine", "playready"],
  "subtitleMimeTypes": ["text/vtt", "application/x-subrip", "application/ttml+xml"],
  "inlineSubtitleTracks": true,
  "licenseProxy": true
}
```

iOS 时 `drm: ["fairplay"]`。桌面 `drm: []`。

### 4.5 回环 license 代理

在 `nativeStreamServer.nativeOpen` 里为每个 session 注册一个 `license` asset：

```
http://127.0.0.1:<port>/<token>/license
```

`native/core/app_stream.go` 需要改：

1. `nativeServe` 允许 `POST` 仅作用于 `kind == "license"` 的 asset；其余仍 GET / HEAD。
2. 新增 `nativeServeLicense(ctx, writer, request, session, asset)`：
   - 读取请求体（限制 1 MiB）；
   - 用 `providerMediaContext(ctx, session.credentials)` 调用 `doMediaRequest` 转发到 `MediaDRM.LicenseURL`；
   - 合并 `MediaDRM.LicenseHeaders` 与播放器传来 headers（播放器 headers 优先，但禁止覆盖 `Host`）；
   - 原样返回 status / Content-Type / body，不改写、不缓存；
   - `nativeLog` 只记录 `license` / status / 耗时，不记录 URL query 与 body。
3. `nativeRewrite`：
   - 对 `#EXT-X-KEY` / `#EXT-X-SESSION-KEY` 的 `URI` 若不是 http(s)（如 `skd://`、`data:`），**原样保留**，不调 `rewrite()`；
   - DRM 播放列表跳过 `FilterHLSAds`（广告过滤可能删掉 `#EXT-X-KEY` 附近行）；
   - `#EXT-X-MEDIA:TYPE=SUBTITLES` 的 URI 继续走回环代理，contentType 设为 `application/vnd.apple.mpegurl`（现有逻辑已经这样做）。
4. `nativeStreamSession` 增加 `drm *MediaDRM`，`nativeOpen` 时用 `media.DRM` 填充。

---

## 5. 播放器改造

### 5.1 Android：Media3 ExoPlayer（Widevine / PlayReady）

文件：

- `android/app/build.gradle.kts`：现有 media3 1.9.2 + `exoplayer-hls` + `exoplayer-dash` 已足够；DRM 由 `DefaultMediaSourceFactory` 依据 `MediaItem.DrmConfiguration` 创建 `DefaultDrmSessionManager`，无需新增依赖。
- `lib/android_exo_player.dart`：`open` / `setNextItem` 增加 `drm` 与 `subtitles` 参数；`tracks` 事件从原生接收真实文本轨列表；实现 `setSubtitleTrack`。
- `android/app/src/main/kotlin/com/guoapp/ExoPlayerBridge.kt`：

```kotlin
private fun buildMediaItem(
    url: String,
    tag: String?,
    drm: Map<String, Any?>?,
    subtitles: List<Map<String, Any?>>,
): MediaItem {
    val builder = MediaItem.Builder().setUri(if (url.startsWith("/"))
        Uri.fromFile(File(url)) else Uri.parse(url))
    if (!tag.isNullOrEmpty()) builder.setMediaId(tag)

    if (drm != null) {
        val scheme = drm["scheme"] as String
        val uuid = when (scheme) {
            "widevine"  -> C.WIDEVINE_UUID
            "playready" -> C.PLAYREADY_UUID
            else -> null
        }
        if (uuid != null) {
            val drmBuilder = MediaItem.DrmConfiguration.Builder(uuid)
                .setLicenseUri(drm["licenseUrl"] as String)
            (drm["licenseHeaders"] as? Map<String, String>)?.let {
                drmBuilder.setLicenseRequestHeaders(it)
            }
            if (drm["multiSession"] == true) drmBuilder.setMultiSession(true)
            builder.setDrmConfiguration(drmBuilder.build())
        }
    }

    if (subtitles.isNotEmpty()) {
        builder.setSubtitleConfigurations(subtitles.map { s ->
            MediaItem.SubtitleConfiguration.Builder(Uri.parse(s["url"] as String))
                .setMimeType(s["mimeType"] as String)
                .setLanguage(s["language"] as String?)
                .setSelectionFlags(if (s["default"] == true)
                    C.SELECTION_FLAG_DEFAULT else 0)
                .build()
        })
    }
    return builder.build()
}
```

注意：

- `applyHeaders(headers)` 已把 Cookie / UA 注入 `httpFactory`；但 **license 请求不走 `DefaultHttpDataSource`**，所以 Widevine 的 license 必须指向 §4.5 的回环代理地址，由 Go 注入凭据。
- `onTracksChanged` 目前只统计音/视频轨；扩展为解析 `Tracks.Group` 中 `C.TRACK_TYPE_TEXT`，把 `{id, label, language, mime}` 通过 `tracks` 事件发给 Dart。
- 用 `player.trackSelectionParameters = ...buildUpon().setPreferredTextLanguage(...)` 实现字幕切换；`setSubtitleTrack` 不再是空实现。

### 5.2 iOS：FairPlay（本轮待定，仅保留设计）

mpv 无法做 FairPlay，需要新增一个原生播放器通道。**本轮不实现**，以下为后续设计：

- 新文件 `ios/Runner/AVPlayerBridge.swift`，在 `AppDelegate.didInitializeImplicitFlutterEngine` 里注册 `MethodChannel("duanju/avplayer")` 与 `AVPlayerPlatformViewFactory`。
- 新 Dart 封装 `lib/ios_av_player.dart`，实现 `PlatformPlayer` / `NativePlayer` 接口（对齐 `AndroidExoPlayer` 的事件协议：`state` / `tracks` / `progress` / `error` / `completed`），并接入 `VideoController` 所需的画面输出（AVPlayerLayer 走 platform view）。

FairPlay 授权流程（`skd://`）：

1. `AVURLAsset(url: manifestURL)`，设置 `asset.resourceLoader.setDelegate(FairPlayLicenseDelegate, queue: ...)`。
2. delegate 收到 `skd://expressplay_token` 请求：
   - 取 `contentId` = `skd://` 的 host（站点 JS 也是 `prepareContentId: hostname`），或模块 `drm.contentId` 覆盖；
   - 从 `certificateUrl` 取 FPS 证书（可走回环代理）；
   - `loadingRequest.streamingContentKeyRequestData(forApp: certificate, contentIdentifier: contentId)` 生成 SPC；
   - POST SPC 到 `plan.drm.licenseUrl`（回环代理），`Content-Type: application/octet-stream`；
   - `loadingRequest.dataRequest?.respond(with: ckc)`，`loadingRequest.finishLoading()`。
3. 也可用 `AVContentKeySession` 统一处理，但 `AVAssetResourceLoaderDelegate` 与现有 HLS 链路改动最小。

字幕：

- 内嵌 HLS 字幕：用 `playerItem.asset.mediaSelectionGroup(forMediaCharacteristic: .legible)` 列出 `AVMediaSelectionOption`，`select(option, in: group)` 切换，通过 `tracks` 事件上报给 Dart。
- 外挂字幕：AVPlayer 对 HLS 外挂 VTT 支持不统一，统一走 §6 的 Dart 层字幕渲染器（与弹幕 overlay 叠加），避免引入 `AVMutableComposition` 破坏 FairPlay asset。

### 5.3 播放器选择

`lib/ui/player/playback_handle.dart` 增加：

```dart
if (Platform.isAndroid && planDrmScheme.isNotEmpty) {
  main = _exoPlayer(...);           // 强制 ExoPlayer，DRM 时禁止回退 mpv
  nativeFallback = null;
} else {
  // 现有逻辑不变；iOS / 桌面 DRM 暂不支持
}
```

`PlaybackSession` 在拿到 `PlaybackPlan` 后把 `plan.drm` / `plan.subtitles` 交给 platform player；`_fallbackEngine('open_exception')` 遇到 `plan.requiresDRM` 时不再回退 mpv，而是直接报「当前平台不支持该 DRM 方案」。

桌面端 / iOS：`plan.requiresDRM && !Platform.isAndroid` → 明确提示「该片源使用 DRM 保护，请在 Android 端观看」，不要静默尝试 mpv 后报解码错误。

### 5.4 解密后下载与解码后投屏（本轮目标）

去掉原 §6.4 的禁用逻辑，改为：

1. **已实现**：`MediaDRM.ContentKeys`（KID → 16 字节内容密钥）可用时，`nativeOpen` 把它并入 `session.cencKey`（`cencAuto` 保持 false，普通播放仍是密文），`nativeOpenPlayback` 产出 `plan.DecryptedURL = plan.URL + "?decrypt=1"`。`nativeServeDecrypted` 复用现有 CENC 明文导出链。
2. **已实现（投屏）**：`app_cast.go` 的条件从 `len(media.CENCKey) > 0` 扩展为 `len(media.CENCKey) > 0 || media.DRM.HasClearKey()`；`nativeDecrypt` 会从 `DRM.DefaultKey()` 取密钥并置 `cencAuto = true`，`lanOrigin()` 把回环地址暴露到局域网，接收端拉到的是明文流。
3. **已实现（提示，非静默禁止）**：`app_download_hls.go` 遇到 `skd://` / `SAMPLE-AES` / 非 identity `KEYFORMAT` 时，返回「该视频受 license-based DRM 保护且没有可导出的明文内容密钥，暂不能离线下载；请在线播放或投屏」。
4. **P3 已落地（解密后下载）**：`nativeDownloads.transfer()` 在 `option` 带 `cencKey` 或 `DRM.ContentKeys` 时改走 `transferDecryptedMedia()`：`nativeOpen` → `nativeDecrypt` → `<loopback>/<token>/<asset>.mp4?decrypt=1`，再把它当普通单文件 MP4 交给原下载器；清掉 `Playlist` / 密钥 / `DRM` / `Subtitles` 字段，保证落盘文件是明文且 `record.Key` 为空。断点续传指纹改用**原始上游地址**（`identityURL`），回环 token 变化不会误清空已下载文件。
5. **P3 已落地（解码后投屏，含音视频）**：L1 无明文密钥时 `castPlay` 返回「请在 Android 端开启『解码后投屏』」；Android 端 `DecodedCastExporter` 用 `MediaCodec.createInputSurface()` 接 ExoPlayer 解码输出，H.264 重编码后由 `MediaMuxer` 写入缓存目录明文 MP4。音频走 `AudioPlaybackCaptureConfiguration`（`USAGE_MEDIA`）+ `AudioRecord` 采 PCM，经 AAC `MediaCodec` 编码后写入同一 `MediaMuxer` 音轨；授权由 `requestAudioCapture` 弹 `MediaProjectionManager.createScreenCaptureIntent()`，token 存于 `DecodedCastProjection`，`RECORD_AUDIO` 权限与 SDK 29+ 为前提，未授权时降级纯视频。两个 drain 线程共用 `muxerLock`，`addTrack` 计数到 `expectedTracks` 后才 `muxer.start()`，音视频 PTS 都基于 monotonic clock。Dart 侧 `DecodedCastExport` 负责授权、启动/结束录制并通过 `castRegisterDecodedExport` 注册到回环服务；`nativeServeLocalPlain` 用 `http.ServeContent` 支持 Range，`castPlay(command=play, token=...)` 直接把该明文流交给 DLNA 接收端。注册接口限定应用数据/缓存目录内的普通文件。
6. **密钥来源**：当前只有模块 `drm.contentKeys` 一条路径；Android `MediaDrm` L3 回传 / clearkey license 属于后续阶段。L1 拿不到密钥时只影响「解密后」链路，播放不受影响。

### 5.5 分辨率切换（v2.0.13）

GagaOOLala 的 HLS 主清单有 5 条 `#EXT-X-STREAM-INF`（1080/720/480/360/240），DASH MPD 有 5 个一一对应的 video `Representation`。但 DRM 场景下模块必须走 DASH CENC（HLS 是 FairPlay `SAMPLE-AES`，Android Widevine 解不了），因此**不能**把 HLS 子清单当作独立播放线路来切清晰度。

数据契约：

- `jsMedia.qualities` / `ProviderMedia.Qualities` / `nativePlan.qualities`：模块从主清单声明的档位（高度，降序去重，`normalizeQualities()` 限 1..4320）。`nativePlaybackChoices()` 把它们并入 `choice.qualities` 供 UI 展示，但**不**作为独立 route；只有真的带不同地址的 `variants` 才会进 `variantQualities` 并按 `quality` 过滤 `choice.media`（否则会把 `choice.media` 过滤空）。
- `AndroidExoPlayer.qualityStream`：Kotlin `onTracksChanged` 收集 `Tracks.Group` 里非 `image/` 视频轨的 `format.height` / `format.bitrate`，以 `videoQualities` 事件上报降序去重高度，`PlaybackSession` 合并进 `qualities` getter。

切换路径：

- Android 且档位来自播放器上报时，`PlaybackSession.setQuality()` 调 `AndroidExoPlayer.setVideoQuality(height)` → `ExoPlayerBridge.selectVideoQuality()` 用 `TrackSelectionOverride(group, trackIndex)` 锁定对应高度的视频轨；`height = 0` 时 `clearOverridesOfType(C.TRACK_TYPE_VIDEO)` 恢复自动。**不重新 open 地址**，DRM license 会话与播放进度都不中断。
- 站源给出不同地址的 `variants` 时，仍走原来的 `setQuality` → 保存偏好 → `play(index, position:)`，由 core 按 `quality` 过滤线路。
- 模块 0.1.4 在解析字幕时复用同一次主清单请求，额外产出 `qualities` 与（仅无 DRM 时）`variants`；URL 继承主清单 `hdnts` 签名。

---

## 6. 字幕流方案

### 6.1 三层来源合并

| 来源 | 发现方式 | 渲染方 |
| --- | --- | --- |
| HLS / DASH 内嵌字幕 | `#EXT-X-MEDIA:TYPE=SUBTITLES` / MPD text `AdaptationSet`；回环代理后由播放器上报 `tracks` 事件 | 播放器文本轨 + Android `onCues` → Dart `SubtitleOverlay` |
| 模块外挂字幕 | `jsMedia.subtitles[]` → `nativePlan.subtitles` → `PlaybackPlan.subtitles` | Android: `SubtitleConfiguration` + Dart 自取 VTT/SRT；iOS / 桌面: mpv `sub-add` + Dart 自取 VTT/SRT，统一由 `SubtitleOverlay` 显示 |

### 6.2 Dart 字幕控制器

新增 `lib/subtitle_controller.dart`：

```dart
class SubtitleController extends ChangeNotifier {
  List<SubtitleTrackOption> get options;   // 关闭 / 内嵌轨 / 外挂轨
  String? get selectedId;
  Future<void> select(String? id);         // 持久化到 LocalStore.playbackPreferences
  List<Cue> cuesFor(Duration position);    // 外挂 VTT/SRT 解析后的当前行
}
```

- VTT / SRT 解析在 Dart 层做（两者格式简单，不需要 ffmpeg），按 `player.state.position` 驱动 overlay；样式复用 `danmaku_controller.dart` 的描边 / 阴影 / 字号比例设置。
- 内嵌轨选择通过 platform player 的 `setSubtitleTrack` / `select(option, in: group)`。
- 语言偏好沿用 `store.language`，优先匹配 `zh-Hans` / `zh-Hant`，再回退 `en`。

### 6.3 UI

`lib/ui/player/playback_sheets.dart` 的 `PlaybackSettingsList` 增加「字幕」行，展示 `SubtitleController.options`，与画质 / 线路 / 弹幕同层级；`landscape_player_page.dart` / `portrait_player_page.dart` 复用同一 sheet。外挂字幕 overlay 挂到 `player_surface.dart` 的画面层（在弹幕之下、画面之上）。

**本轮实际实现与上面设计稿的差异**：`SubtitleController` 采用「统一走 `player.setSubtitleTrack`」选择轨道，但**轨道选择不等于画面渲染**：

- 内嵌轨：来自 `player.state.tracks.subtitle`（ExoPlayer `onTracksChanged` 上报 `textTracks`，mpv 自身上报），排除 `auto` / `no` 伪轨。
- 外挂轨：`PlaybackPlan.subtitles` 的 URL 已由 Go 回环代理换成 `127.0.0.1`，选择时用 `SubtitleTrack.uri(url, title:, language:)`，mpv 直接 `sub-add`，ExoPlayer 侧按「label == URI」反查文本轨索引（`setSubtitle` 命令）；轨列表晚到时由 `AndroidExoPlayer._pendingSubtitleUri` 在 `tracks` 事件里补应用。
- GagaOOLala 的字幕轨是 HLS WebVTT 播放列表（`.m3u8`），不是单个 `.vtt`：Go 的 `nativeServeSubtitlePlaylist` 会把分片下载合并成一个明文 WebVTT 再交给播放器。

**v2.0.13 修正（画面字幕）**：视频画在原生 Surface / Texture 上，Flutter 控件树叠在它上面；ExoPlayer 的文本轨不会自动渲染到该 Surface，mpv 的字幕也不进入 Flutter 层。结果就是「只有设置列表、切换没有任何反应」。修正如下：

- 新增 `lib/subtitle_overlay.dart`：`SubtitleCue` / `parseSubtitleCues()`（WebVTT 与 SRT 通用，处理时间轴、序号、HTML 标签与实体）、`fetchSubtitleBody()`（带回环字幕 headers 取文本）、`SubtitleOverlayController`（按 `player.stream.position` 二分查找当前 cue，输出 `display`）。
- `PlaybackSession` 持有 `subtitleOverlay`，`_applySubtitleOverlay()` 在 `setPlan` / `selectSubtitle` 时立即加载当前外挂轨；`stream.position` 驱动 `updatePosition()`。
- `ExoPlayerBridge.kt` 实现 `onCues(CueGroup)`，把 `cue.text` 以 `cues` 事件发到 `AndroidExoPlayer.cueStream`，`PlaybackSession` 写入 `subtitleOverlay.setNativeText()` 作为内嵌轨兜底文本。外挂文本优先于原生 cues，避免重复显示。
- `SubtitleOverlay` Widget 挂在四个视频 Stack（`player_surface.dart`、`landscape_player_page.dart`、`portrait_player_page.dart`、`television_player_page.dart`）的弹幕之上、控制栏之下，半透明黑底 + 白色描边文字，电视模式字号放大。
- 字幕按钮补齐：`PlaybackSettingsList` 保留字幕项；新增共用 `SubtitleSheet` / `showSubtitleSheet()`；桌面/平板 `_Popup.subtitle`、横屏 `_Panel.subtitle`、竖屏 header 图标、电视 `_Menu.subtitle`（含焦点节点 `_subtitle` 与 `_row` / `_enabled` 接入）。

### 6.4 下载与投屏（改为「解密后」）

- **不再禁用**。`PlaybackPlan.canDownload` / `canCast` 恒为 true，改为 `canExportClear`：`plan.decryptedUrl.isNotEmpty || !plan.requiresDRM`。
- 下载与投屏统一使用 `plan.decryptedOrRawUrl`：DRM 流必须已产出明文 `decryptedUrl`，否则报「该设备无法导出明文内容密钥，无法下载/投屏」。
- `lib/download_export.dart`、`lib/ui/player/cast_page.dart` 去掉 `plan.drm` 的提前拒绝；`native/core/app_cast.go` 使用 `lanOrigin()` 把明文回环地址改写成局域网地址（现有机制）。
- 字幕随下载一起落盘外挂 VTT/SRT；投屏时字幕由接收端播放器或本机 Dart overlay 显示。

---

## 7. 分文件改动清单

| 文件 | 改动 |
| --- | --- |
| `native/core/media_drm.go`（新） | `MediaDRM` / `MediaSubtitle` 定义、scheme 常量、校验 `drm` 与固定密钥互斥 |
| `native/core/provider_media.go` | `ProviderMedia` 增 `DRM` / `Subtitles` |
| `native/core/module_script.go` | `jsDRM` / `jsSubtitle` / `jsMedia` 字段；`providerMedia()` / `moduleMedia()` 转换；`host.mediaCapabilities()` |
| `native/core/module_host.go` / `provider_host.go` | `Host.MediaCapabilities()` 及 `Downloader` 实现 |
| `native/core/app_playback_routes.go` | identity 纳入 DRM / 字幕；`nativeOpenPlayback` 填 `plan.DRM` / `plan.Subtitles` / `plan.Player`；DRM 时禁用 mpv fallback |
| `native/core/app_runtime.go` | `nativePlan` 增字段；`NativeRequest` 增加 `license` / `subtitle` action（或统一走 stream server） |
| `native/core/provider_web.go` | `prepareWebProviderMedia` 不改写 DRM 清单；`finishProviderMedia` 保留 DRM / 字幕字段 |
| `native/core/app_stream.go` | `nativeStreamSession.drm`；`license` asset；POST 转发；`nativeRewrite` 放行 `skd://`；DRM 清单跳过广告过滤；字幕 URI 代理 |
| `native/core/app_stream_diagnostics.go` | license URL / body 掩码，禁止记录 ExpressPlayToken |
| `native/core/app_download_hls.go` / `app_downloads.go` / `app_cast.go` | 不因 DRM 拒绝；改用 `decryptedUrl` 明文导出，投屏走 `lanOrigin()` |
| `lib/models.dart` | `PlaybackDRM` / `PlaybackSubtitle` / `PlaybackPlan` 新字段与 getter |
| `lib/core_bridge.dart` | 无结构改动（JSON 透传），补充 `plan.drm` 日志掩码 |
| `lib/playback_loader.dart` / `playback_session.dart` | 把 drm / subtitles 注入 platform player；DRM 时禁用 `_fallbackEngine` 到 mpv |
| `lib/ui/player/playback_handle.dart` | 按 DRM scheme 选择 ExoPlayer / iOSAVPlayer / 报错 |
| `lib/android_exo_player.dart` | `open` 传 drm/subtitles；真实 `tracks.subtitle`；实现 `setSubtitleTrack` |
| `lib/ios_av_player.dart` / `ios/Runner/AVPlayerBridge.swift`（待定） | iOS FairPlay，本轮不实现 |
| `lib/subtitle_controller.dart`（新） | 字幕轨合并、外挂 VTT/SRT 解析、选择持久化，**全平台** |
| `lib/ios_mpv_queue_player.dart` / `playback_session.dart` | mpv 侧 `sub-file` + `sid`，桌面 / iOS 字幕 |
| `lib/ui/player/playback_sheets.dart` / `player_surface.dart` | 字幕选择 UI 与外挂字幕 overlay |
| `android/app/src/main/kotlin/com/guoapp/ExoPlayerBridge.kt` | `DrmConfiguration` / `SubtitleConfiguration` / 文本轨上报 / setLicenseRequestHeaders |
| `DEVELOPMENT.md` | 补充 `resolveMedia` 的 `drm` / `subtitles` 契约与 `host.mediaCapabilities()` |
| `native/module_example/jsexample` | 增加 DRM + 字幕示例输出，供 `moduletool` 回归 |

### 7.1 本轮实际改动文件

已落地（可直接对照代码）：

- **新增**：`native/core/media_drm.go`、`native/core/media_capabilities.go`、`native/core/media_drm_test.go`、`lib/subtitle_controller.dart`
- **P3 新增**：`native/core/app_download_drm.go`、`native/core/app_cast_export.go`、`native/core/app_cast_export_test.go`、`lib/decoded_cast_export.dart`、`android/app/src/main/kotlin/com/guoapp/DecodedCastExporter.kt`、`android/app/src/main/kotlin/com/guoapp/DecodedCastProjection.kt`
- **音频轨补充**：`android/app/src/main/kotlin/com/guoapp/MainActivity.kt`（`requestAudioCapture` 授权流程）、`android/app/src/main/AndroidManifest.xml`（`RECORD_AUDIO`）、`lib/app_device.dart`（授权入口）
- **Go core**：`provider_media.go`、`module_script.go`、`provider_host.go`、`app_runtime.go`、`app_playback_routes.go`、`app_stream.go`、`app_stream_cenc.go`、`app_cast.go`、`app_downloads.go`、`app_download_transfer.go`、`app_download_hls.go`
- **Dart**：`models.dart`、`android_exo_player.dart`、`ios_mpv_queue_player.dart`、`playback_session.dart`、`core_bridge.dart`、`download_export.dart`、`ui/player/cast_page.dart`、`ui/player/playback_handle.dart`、`ui/player/playback_sheets.dart`
- **Kotlin**：`android/app/src/main/kotlin/com/guoapp/ExoPlayerBridge.kt`
- **字幕画面渲染（v2.0.13 新增）**：`lib/subtitle_overlay.dart`；`lib/playback_session.dart`（overlay 控制器、position 驱动、cueStream 绑定、字幕按钮状态）；`lib/ui/player/playback_sheets.dart`（`SubtitleSheet` / `showSubtitleSheet`）；`lib/ui/player/player_surface.dart`、`landscape_player_page.dart`、`portrait_player_page.dart`、`television_player_page.dart`（overlay + 字幕按钮/弹层/菜单）；`lib/android_exo_player.dart`（`cueStream`、`qualityStream`、`setVideoQuality`）；`android/.../ExoPlayerBridge.kt`（`onCues`、`videoQualities` 上报、`selectVideoQuality`）。
- **分辨率（v2.0.13 新增）**：`native/core/provider_media.go`、`native/core/module_script.go`、`native/core/app_playback_routes.go`（`Qualities` 契约）；`guoapp-modules/gagaoolala/main.js`（v0.1.4）。
- **模块**：`guoapp-modules/gagaoolala/main.js`（v0.1.3 → v0.1.4）
- **文档**：`docs/license-drm-subtitles.md`、`DEVELOPMENT.md`

设计稿中提到但**本轮未改动**的文件及原因：

- `app_stream_diagnostics.go`：现有 `nativeStreamTarget` 只取 URL path、不取 query，`ExpressPlayToken` 天然不落诊断日志，无需新增掩码。
- `provider_web.go`：`prepareWebProviderMedia` / `finishProviderMedia` 直接返回 `media`，已保留全部 `ProviderMedia` 字段。
- `player_surface.dart`：P0~P3 阶段字幕由播放器原生渲染，未改；v2.0.13 已补上 `SubtitleOverlay` 与 `_Popup.subtitle`（见 §6.3）。`core_bridge.dart` 的改动只涉及 P3 投屏 token 与解码导出注册命令，与字幕渲染无关。
- `ios_av_player.dart` / `AVPlayerBridge.swift` / `native/module_example/jsexample`：iOS FairPlay 与示例模块按范围待定。

---

## 8. GagaOOLala 模块适配示例

> 下面是**设计稿示意代码**（含按平台切 UA 的设想）。本轮实际实现见 `guoapp-modules/gagaoolala/main.js` 的 `drmConfig()` / `subtitleTracks()` / `playUrl()`：模块固定使用 Android UA，站点据此返回 Widevine + PlayReady，视频优先走 `data.dash`，字幕从 `data.m3u8` 主清单解析。iOS FairPlay 待定，因此没有按平台切 UA。

模块 `main.js` 的 `playUrl()` 改为（示意）：

```js
function playUrl(task) {
  const parsed = chapterKey(task);
  const current = session();
  const caps = host.mediaCapabilities ? host.mediaCapabilities() : null;
  const platform = caps && caps.platform ? caps.platform : "android";
  const ios = platform === "ios";
  const ua = ios ? iosUserAgent : userAgent;

  const result = apiRequest(
    "/v1.0/" + language + "/videos/" + encodeURIComponent(parsed.id) +
      "/" + encodeURIComponent(parsed.slug) + "/play",
    { cookie: current.cookie, userAgent: ua }
  );
  const data = requireSuccess(result);
  const address = absoluteUrl(data.m3u8) || absoluteUrl(data.dash);

  const drm = data.drm || {};
  const media = {
    url: address,
    referer: origin + "/",
    credentials: {
      cookie: current.cookie, origin, referer: origin + "/", userAgent: ua,
    },
  };

  if (ios && drm.fairplay) {
    media.drm = {
      scheme: "fairplay",
      licenseUrl: drm.fairplay.LA_URL,
      certificateUrl: drm.fairplay.certificateURL,
      contentId: "expressplay_token",
      licenseHeaders: { "Content-Type": "application/octet-stream" },
      requestMode: "spc",
      proxy: "loopback",
    };
  } else if (drm.widevine) {
    media.drm = {
      scheme: "widevine",
      licenseUrl: drm.widevine.LA_URL,
      licenseHeaders: { "Content-Type": "application/octet-stream" },
      requestMode: "arraybuffer",
      proxy: "loopback",
    };
  }

  // 主 HLS 已内嵌字幕；如需显式声明可补充：
  // media.subtitles = [{ url: ..., label: "简体中文", language: "zh-Hans",
  //                     mimeType: "text/vtt", default: true }];
  return host.prepareWebMedia(media, siteName);
}
```

要点：

- 用 `host.mediaCapabilities()` 而非自己解析 UA，避免模块写死平台。
- iOS 用 `m3u8` + FairPlay；Android 优先 `dash` + Widevine（也可 `m3u8` + Widevine，但 GagaOOLala 的 HLS 是 FairPlay）。
- `licenseUrl` 交给 core 后会被改写成回环代理地址，模块不需要自己处理凭据注入。
- 播放接口返回的 `hdnts` / ExpressPlayToken 会过期：模块应把 `credentials.expiresMs` 设为 `hdnts` 的 `exp`，播放器在 `plan.expiresAt` 到期前重新 `resolveMedia`。

---

## 9. 分阶段实施

| 阶段 | 内容 | 验收 |
| --- | --- | --- |
| P0 数据通路 | Go core 结构体、jsMedia 转换、nativePlan、PlaybackPlan、DEVELOPMENT.md | `go test ./native/core/...`；`moduletool` 输出含 drm/subtitles 的 jsMedia 不丢字段 |
| P1 回环代理 | license POST 代理、skd:// 放行、字幕清单代理、诊断掩码 | 用 curl 打 `127.0.0.1` 回环地址：m3u8 中 `skd://` 原样；POST license 返回与直连 ExpressPlay 一致 |
| P2 Android + 全平台字幕 | Media3 DrmConfiguration + 字幕配置 + 文本轨上报 + `SubtitleController` 全平台（含 mpv `sub-file`/`sid`） | GagaOOLala Android 播放成功；Android/iOS/桌面字幕面板可切换 zh-Hans/en/关闭 |
| P3 解密导出（已落地） | DRM 内容密钥 → `decryptedUrl` → 下载 / LAN 投屏；L1 无密钥时 Android `MediaCodec` + `MediaMuxer` 解码后导出 | `TestDecryptedDownloadIdentityIsStable`、`TestDecodedCastExportServesPlainMP4`；L1 无密钥时给出明确提示 |
| P4 收尾 | iOS FairPlay 待定、桌面 DRM 提示、模块示例、回归测试与 CHANGELOG | 明文站源、固定密钥站源、本地文件、下载、投屏无回归 |

---

## 10. 风险与开放问题

1. **iOS 工程量大**：新增 AVPlayer 播放器要复刻 `state` / `tracks` / `progress` / `error` / `completed` 事件协议、画中画、后台播放、无缝续播（`setNextItem`）、倍速、音轨选择。建议 P3 单独立项，先做最小可播版本。
2. **Media3 DRM 能力差异**：`setLicenseRequestHeaders` 等 API 以 1.9.2 实际签名为准；若某方法不可用，用 `HttpMediaDrmCallback` + 自定义 `DrmSessionManager` 兜底。
3. **L1 / L3 与清晰度**：Widevine L1 设备才能播高码率；L3 设备可能被降到 480p。播放器应把 `DrmSessionManager` 的 `ERROR_DRM_*` 映射成用户可读提示，而不是「解码失败」。
4. **license token 有效期**：ExpressPlayToken 与 `hdnts` 都会在几十分钟到数小时后失效；需要在 `expiresAt` 到期前重新解析，并处理播放中 license 续期（`setForceDefaultLicenseUri` / `multiSession` 视站点而定）。
5. **凭据注入边界**：license 请求必须走回环代理；若模块指定 `proxy:"direct"`，core 应拒绝或明确警告（会泄露 Cookie 给第三方 license 域）。
6. **广告过滤**：`FilterHLSAds` 与 DRM 清单不兼容，必须按 `session.drm != nil` 跳过。
7. **诊断日志**：现有 `nativeLog` 会记录 address；license asset 必须记录为固定字符串 `license`，不能带 query。
8. **字幕编码**：SRT 可能是 GBK；`MediaSubtitle` 需增加可选 `encoding`，Dart 解析器按 `utf8` / `gbk` 解码（可复用 `content_translation.dart` 的编码处理经验）。
9. **投屏 / 下载**：属于硬限制，方案选择明确禁用而非尝试实现离线 DRM。

---

## 11. 验收基线（GagaOOLala）

以下为本次实测得到的样例，实施完成后用它做端到端验收：

- 分集：`tamed-2026-e01`，episode id `9568`，slug `tamed-2026-e01`
- 播放接口：`GET /api/v1.0/sc/videos/9568/tamed-2026-e01/play`
- HLS 主清单：`.../142061062.cc.m3u8?hdnts=...`，含 11 条字幕 `#EXT-X-MEDIA`
- HLS 子清单：`#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://expressplay_token",...`
- DASH：`.../142061062.cc.mpd?hdnts=...`，`value="cenc"`
- Android UA DRM：`drm.widevine.LA_URL = https://wv.service.expressplay.com/hms/wv/rights/?ExpressPlayToken=...`
- iOS UA DRM：`drm.fairplay.certificateURL = https://img.gagaoolala.com/fairplay.cer`，`LA_URL = https://fp.service.expressplay.com/hms/fp/rights/?ExpressPlayToken=...`
- 当前失败表现：ffmpeg `Unable to open key file skd://expressplay_token`；guoapp 回环代理报「播放列表中的附属地址无效」

实施完成后期望：Android 走 DASH + Widevine、iOS 走 HLS + FairPlay，字幕面板可选简体中文 / 繁体中文 / English / 关闭，下载与投屏入口对该片源置灰并给出原因。
