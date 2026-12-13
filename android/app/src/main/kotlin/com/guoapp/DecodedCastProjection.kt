package com.guoapp

import android.media.projection.MediaProjection

/**
 * AudioPlaybackCapture 需要用户授权的 MediaProjection token。
 * MainActivity 负责弹授权、这里跨 MethodChannel 传递给解码后导出器。
 * token 每次导出后即消耗（导出器结束时 stop），下次导出要重新授权。
 */
object DecodedCastProjection {
    @Volatile
    private var projection: MediaProjection? = null

    fun available(): Boolean = projection != null

    fun set(value: MediaProjection?) {
        val previous = projection
        if (previous === value) return
        projection = value
        try {
            previous?.stop()
        } catch (_: Throwable) {
        }
    }

    fun take(): MediaProjection? {
        val value = projection
        projection = null
        return value
    }
}
