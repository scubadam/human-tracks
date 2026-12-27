package io.github.scubadam.humantracks.engine

class SkipGuard(private val nowMs: () -> Long = { System.currentTimeMillis() }) {
    private data class DeviceState(
        var lastTrackKey: String = "",
        var lastSkipMs: Long = 0L,
        val skipTimestamps: MutableList<Long> = mutableListOf(),
        var cooldownUntilMs: Long = 0L
    )

    private val states = HashMap<String, DeviceState>()

    @Synchronized
    fun allowSkip(
        deviceId: String,
        trackKey: String,
        dedupSeconds: Int = 15,
        maxConsecutive: Int = 5,
        cooldownSeconds: Int = 60
    ): Pair<Boolean, String> {
        val now = nowMs()
        val st = states.getOrPut(deviceId.ifBlank { "default" }) { DeviceState() }

        if (now < st.cooldownUntilMs) {
            return false to "cooldown_active"
        }
        if (trackKey.isNotEmpty() && st.lastTrackKey == trackKey && (now - st.lastSkipMs) < dedupSeconds * 1000L) {
            return false to "duplicate_track_dedup"
        }

        val cutoff = now - 60_000L
        st.skipTimestamps.removeAll { it <= cutoff }
        if (st.skipTimestamps.size >= maxConsecutive) {
            st.cooldownUntilMs = now + cooldownSeconds * 1000L
            st.skipTimestamps.clear()
            return false to "circuit_breaker_triggered"
        }

        st.lastTrackKey = trackKey
        st.lastSkipMs = now
        st.skipTimestamps.add(now)
        return true to "ok"
    }
}
