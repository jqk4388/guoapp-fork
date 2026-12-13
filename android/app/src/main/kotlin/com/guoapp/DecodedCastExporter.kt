package com.guoapp

import android.media.AudioAttributes
import android.media.AudioFormat
import android.media.AudioPlaybackCaptureConfiguration
import android.media.AudioRecord
import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.media.MediaMuxer
import android.media.projection.MediaProjection
import android.os.Build
import android.view.Surface
import java.io.File
import java.nio.ByteBuffer
import java.util.concurrent.atomic.AtomicBoolean

/**
 * 解码后投屏 / 解码后导出的 Android 实现。
 *
 * Widevine L1 的内容密钥留在 TEE 里，native 侧既拿不到明文内容密钥，也无法
 * 把 CENC 密文交给 DLNA 接收端。这里换一条可落地的路径：
 *
 *   ExoPlayer(MediaCodec + MediaCrypto，DRM 会话在 TEE 内解密并解码)
 *     -> 解码后的画面渲染到 MediaCodec 视频编码器的 input Surface（H.264）
 *     -> 播放的音频经 AudioPlaybackCapture 采集成 PCM，再编码为 AAC
 *     -> MediaMuxer 封装成含音视频轨、不含 DRM 的明文 MP4
 *
 * 产出的 MP4 由 Go core 的回环服务（castRegisterDecodedExport）按 Range 提供给
 * 投屏接收端，也可作为离线文件。moov 由 MediaMuxer 在 stop() 时写在文件末尾，
 * 因此必须等整段导出完成后才能投屏，不能边录边投。
 */
internal class DecodedCastExporter(
    private val output: File,
    width: Int,
    height: Int,
    frameRate: Int,
    bitRate: Int,
) {
    private val videoCodec: MediaCodec = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_VIDEO_AVC)
    private val muxer: MediaMuxer
    private val stopped = AtomicBoolean(false)
    private val muxerLock = Any()
    private var expectedTracks = 1
    private var readyTracks = 0
    private var muxerStarted = false
    private var videoTrack = -1
    private var audioTrack = -1
    private var audioCodec: MediaCodec? = null
    private var audioRecord: AudioRecord? = null
    private var audioProjection: MediaProjection? = null
    private val videoWriter: Thread
    private var audioWriter: Thread? = null

    @Volatile
    private var failure: Throwable? = null
    val surface: Surface

    init {
        val safeWidth = (width.coerceIn(320, 1920) / 2) * 2
        val safeHeight = (height.coerceIn(180, 1920) / 2) * 2
        val videoFormat = MediaFormat.createVideoFormat(MediaFormat.MIMETYPE_VIDEO_AVC, safeWidth, safeHeight)
        videoFormat.setInteger(
            MediaFormat.KEY_COLOR_FORMAT,
            MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface,
        )
        videoFormat.setInteger(MediaFormat.KEY_BIT_RATE, bitRate.coerceIn(500_000, 12_000_000))
        videoFormat.setInteger(MediaFormat.KEY_FRAME_RATE, frameRate.coerceIn(15, 60))
        videoFormat.setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1)
        videoCodec.configure(videoFormat, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
        surface = videoCodec.createInputSurface()
        videoCodec.start()
        output.parentFile?.mkdirs()
        muxer = MediaMuxer(output.absolutePath, MediaMuxer.OutputFormat.MUXER_OUTPUT_MPEG_4)

        // 音频轨需要 Android 10+ 的 AudioPlaybackCapture 与用户授权的 MediaProjection。
        // 未授权 / 初始化失败时降级为纯视频导出，不阻断解码后投屏。
        var audioSampleRate = 0
        var audioBufferSize = 0
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val projection = DecodedCastProjection.take()
            if (projection != null) {
                try {
                    val setup = setupAudio(projection)
                    audioSampleRate = setup.first
                    audioBufferSize = setup.second
                    expectedTracks = 2
                } catch (error: Throwable) {
                    failure = error
                    try {
                        audioRecord?.release()
                        audioCodec?.release()
                        audioProjection?.stop()
                    } catch (_: Throwable) {
                    }
                    audioRecord = null
                    audioCodec = null
                    audioProjection = null
                    expectedTracks = 1
                }
            }
        }

        videoWriter = Thread({ drainVideo() }, "decoded-cast-video")
        videoWriter.start()
        if (audioCodec != null && audioRecord != null) {
            val codec = audioCodec!!
            val recorder = audioRecord!!
            audioWriter = Thread(
                { drainAudio(recorder, codec, audioBufferSize, audioSampleRate) },
                "decoded-cast-audio",
            ).also { it.start() }
        }
    }

    /** 返回 (采样率, PCM 缓冲区大小)。 */
    private fun setupAudio(projection: MediaProjection): Pair<Int, Int> {
        val sampleRate = 44100
        val channelMask = AudioFormat.CHANNEL_IN_STEREO
        val encoding = AudioFormat.ENCODING_PCM_16BIT
        val bufferSize = maxOf(AudioRecord.getMinBufferSize(sampleRate, channelMask, encoding), 16384)
        val capture = AudioPlaybackCaptureConfiguration.Builder(projection)
            .addMatchingUsage(AudioAttributes.USAGE_MEDIA)
            .build()
        val inputFormat = AudioFormat.Builder()
            .setEncoding(encoding)
            .setSampleRate(sampleRate)
            .setChannelMask(channelMask)
            .build()
        val recorder = AudioRecord.Builder()
            .setAudioPlaybackCaptureConfig(capture)
            .setAudioFormat(inputFormat)
            .setBufferSizeInBytes(bufferSize)
            .build()
        if (recorder.state != AudioRecord.STATE_INITIALIZED) {
            recorder.release()
            error("AudioRecord 初始化失败")
        }
        val codec = MediaCodec.createEncoderByType(MediaFormat.MIMETYPE_AUDIO_AAC)
        val outputFormat = MediaFormat.createAudioFormat(MediaFormat.MIMETYPE_AUDIO_AAC, sampleRate, 2)
        outputFormat.setInteger(MediaFormat.KEY_BIT_RATE, 128_000)
        outputFormat.setInteger(MediaFormat.KEY_AAC_PROFILE, MediaCodecInfo.CodecProfileLevel.AACObjectLC)
        codec.configure(outputFormat, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
        codec.start()
        audioCodec = codec
        audioRecord = recorder
        audioProjection = projection
        recorder.startRecording()
        return sampleRate to bufferSize
    }

    /** MediaMuxer 要求 start() 前把所有轨道 addTrack 完。 */
    private fun addTrack(format: MediaFormat): Int {
        synchronized(muxerLock) {
            val index = muxer.addTrack(format)
            readyTracks++
            if (!muxerStarted && readyTracks >= expectedTracks) {
                muxer.start()
                muxerStarted = true
            }
            return index
        }
    }

    private fun writeSample(track: Int, buffer: ByteBuffer, info: MediaCodec.BufferInfo) {
        synchronized(muxerLock) {
            if (!muxerStarted || track < 0 || info.size <= 0) return
            buffer.position(info.offset)
            buffer.limit(info.offset + info.size)
            muxer.writeSampleData(track, buffer, info)
        }
    }

    private fun drainVideo() {
        val info = MediaCodec.BufferInfo()
        try {
            // 依赖 BUFFER_FLAG_END_OF_STREAM 退出：stop() 会先 signalEndOfInputStream，
            // 若这里用 stopped 做循环条件，最后一帧编码输出会被丢掉。
            while (true) {
                val index = videoCodec.dequeueOutputBuffer(info, 10_000L)
                if (index == MediaCodec.INFO_TRY_AGAIN_LATER) continue
                if (index == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                    if (videoTrack < 0) videoTrack = addTrack(videoCodec.outputFormat)
                    continue
                }
                if (index < 0) continue
                val buffer = videoCodec.getOutputBuffer(index)
                if (buffer != null) {
                    if (info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG != 0) info.size = 0
                    if (info.size > 0) writeSample(videoTrack, buffer, info)
                }
                videoCodec.releaseOutputBuffer(index, false)
                if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) break
            }
        } catch (error: Throwable) {
            failure = error
        }
    }

    private fun drainAudioOutput(codec: MediaCodec, info: MediaCodec.BufferInfo): Boolean {
        while (true) {
            val index = codec.dequeueOutputBuffer(info, 0L)
            if (index == MediaCodec.INFO_TRY_AGAIN_LATER) return false
            if (index == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                if (audioTrack < 0) audioTrack = addTrack(codec.outputFormat)
                continue
            }
            if (index < 0) return false
            val buffer = codec.getOutputBuffer(index)
            if (buffer != null) {
                if (info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG != 0) info.size = 0
                if (info.size > 0) writeSample(audioTrack, buffer, info)
            }
            codec.releaseOutputBuffer(index, false)
            if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) return true
        }
    }

    private fun drainAudio(recorder: AudioRecord, codec: MediaCodec, bufferSize: Int, sampleRate: Int) {
        val info = MediaCodec.BufferInfo()
        val pcm = ByteArray(bufferSize)
        var totalBytes = 0L
        var eos = false
        try {
            while (!eos) {
                if (!stopped.get()) {
                    val read = recorder.read(pcm, 0, pcm.size)
                    if (read > 0) {
                        var queued = false
                        while (!queued && !eos) {
                            val index = codec.dequeueInputBuffer(10_000L)
                            if (index >= 0) {
                                codec.getInputBuffer(index)?.let { input ->
                                    input.clear()
                                    input.put(pcm, 0, read)
                                    val ptsUs = totalBytes * 1_000_000L / (sampleRate.toLong() * 4)
                                    codec.queueInputBuffer(index, 0, read, ptsUs, 0)
                                    totalBytes += read
                                }
                                queued = true
                            }
                            if (drainAudioOutput(codec, info)) eos = true
                        }
                    } else if (read < 0) {
                        break
                    }
                } else {
                    val index = codec.dequeueInputBuffer(10_000L)
                    val ptsUs = totalBytes * 1_000_000L / (sampleRate.toLong() * 4)
                    if (index >= 0) {
                        codec.queueInputBuffer(
                            index, 0, 0, ptsUs, MediaCodec.BUFFER_FLAG_END_OF_STREAM
                        )
                    }
                    if (drainAudioOutput(codec, info)) eos = true
                    break
                }
                if (drainAudioOutput(codec, info)) eos = true
            }
            if (!eos) {
                for (i in 0 until 200) {
                    if (drainAudioOutput(codec, info)) break
                    Thread.sleep(10L)
                }
            }
        } catch (error: Throwable) {
            failure = error
        }
    }

    /** 结束编码并等待写出完整 MP4；返回是否成功。 */
    fun stop(): Boolean {
        if (!stopped.compareAndSet(false, true)) return output.isFile && output.length() > 0
        return try {
            try {
                audioRecord?.stop()
            } catch (_: Throwable) {
            }
            videoCodec.signalEndOfInputStream()
            videoWriter.join(10_000L)
            audioWriter?.join(10_000L)
            synchronized(muxerLock) {
                if (muxerStarted) muxer.stop()
            }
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
                videoCodec.stop()
                videoCodec.release()
            } catch (_: Throwable) {
            }
            try {
                audioCodec?.stop()
                audioCodec?.release()
            } catch (_: Throwable) {
            }
            try {
                audioRecord?.release()
            } catch (_: Throwable) {
            }
            try {
                audioProjection?.stop()
            } catch (_: Throwable) {
            }
            surface.release()
        }
    }

    fun error(): String? = failure?.message
    fun hasAudioTrack(): Boolean = audioCodec != null
}
