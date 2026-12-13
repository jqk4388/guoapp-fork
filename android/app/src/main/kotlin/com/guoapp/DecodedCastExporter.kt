package com.guoapp

import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.media.MediaMuxer
import android.view.Surface
import java.io.File
import java.util.concurrent.atomic.AtomicBoolean

/**
 * 解码后投屏 / 解码后导出的 Android 实现。
 *
 * Widevine L1 的内容密钥留在 TEE 里，native 侧既拿不到明文内容密钥，也无法
 * 把 CENC 密文交给 DLNA 接收端。这里换一条可落地的路径：
 *
 *   ExoPlayer(MediaCodec + MediaCrypto，DRM 会话在 TEE 内解密并解码)
 *     -> 解码后的画面渲染到 MediaCodec 编码器的 input Surface
 *     -> H.264 重新编码
 *     -> MediaMuxer 封装成不含 DRM 的明文 MP4
 *
 * 产出的 MP4 由 Go core 的回环服务（castRegisterDecodedExport）按 Range 提供给
 * 投屏接收端，也可作为离线文件。moov 由 MediaMuxer 在 stop() 时写在文件末尾，
 * 因此必须等整段导出完成后才能投屏，不能边录边投。
 *
 * 限制：当前只导出视频轨。ExoPlayer 的音频由 AudioTrack 直接输出，未接入
 * AudioPlaybackCapture（Android 10+ 且需要 MediaProjection 授权），后续再补音轨。
 */
internal class DecodedCastExporter(
    private val output: File,
    width: Int,
    height: Int,
    frameRate: Int,
    bitRate: Int,
) {
    private val codec: MediaCodec = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_VIDEO_AVC)
    private val muxer: MediaMuxer
    private val stopped = AtomicBoolean(false)
    private val writer: Thread
    private var trackIndex = -1
    private var started = false
    private var failure: Throwable? = null
    val surface: Surface

    init {
        val safeWidth = (width.coerceIn(320, 1920) / 2) * 2
        val safeHeight = (height.coerceIn(180, 1920) / 2) * 2
        val format = MediaFormat.createVideoFormat(MediaFormat.MIMETYPE_VIDEO_AVC, safeWidth, safeHeight)
        format.setInteger(
            MediaFormat.KEY_COLOR_FORMAT,
            MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface,
        )
        format.setInteger(MediaFormat.KEY_BIT_RATE, bitRate.coerceIn(500_000, 12_000_000))
        format.setInteger(MediaFormat.KEY_FRAME_RATE, frameRate.coerceIn(15, 60))
        format.setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1)
        codec.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
        surface = codec.createInputSurface()
        codec.start()
        output.parentFile?.mkdirs()
        muxer = MediaMuxer(output.absolutePath, MediaMuxer.OutputFormat.MUXER_OUTPUT_MPEG_4)
        writer = Thread({ drain() }, "decoded-cast-export")
        writer.start()
    }

    private fun drain() {
        val info = MediaCodec.BufferInfo()
        try {
            // 依赖 BUFFER_FLAG_END_OF_STREAM 退出：stop() 会先 signalEndOfInputStream，
            // 若这里用 stopped 做循环条件，最后一帧编码输出会被丢掉。
            while (true) {
                val index = codec.dequeueOutputBuffer(info, 10_000L)
                if (index == MediaCodec.INFO_TRY_AGAIN_LATER) continue
                if (index == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                    if (trackIndex < 0) {
                        trackIndex = muxer.addTrack(codec.outputFormat)
                        muxer.start()
                        started = true
                    }
                    continue
                }
                if (index < 0) continue
                val buffer = codec.getOutputBuffer(index)
                if (buffer != null) {
                    if (info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG != 0) {
                        info.size = 0
                    }
                    if (info.size > 0 && trackIndex >= 0) {
                        buffer.position(info.offset)
                        buffer.limit(info.offset + info.size)
                        muxer.writeSampleData(trackIndex, buffer, info)
                    }
                }
                codec.releaseOutputBuffer(index, false)
                if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) break
            }
        } catch (error: Throwable) {
            failure = error
        }
    }

    /** 结束编码并等待写出完整 MP4；返回是否成功。 */
    fun stop(): Boolean {
        if (!stopped.compareAndSet(false, true)) return output.isFile && output.length() > 0
        return try {
            codec.signalEndOfInputStream()
            writer.join(10_000L)
            if (started) muxer.stop()
            failure == null && output.isFile && output.length() > 0
        } catch (error: Throwable) {
            failure = error
            false
        } finally {
            try {
                muxer.release()
            } catch (_: Throwable) {
            }
            try {
                codec.stop()
                codec.release()
            } catch (_: Throwable) {
            }
            surface.release()
        }
    }

    fun error(): String? = failure?.message
}
