package io.github.scubadam.humantracks.engine

import kotlinx.serialization.Serializable

@Serializable
enum class DetectionMode(val wireName: String) {
    CONSERVATIVE("conservative"),
    STRICT("strict"),
    BLOCKLIST_ONLY("blocklist_only")
}

@Serializable
enum class SkipAction(val wireName: String) {
    SKIP_ONLY("skip_only"),
    THUMBS_DOWN_AND_SKIP("thumbs_down_and_skip")
}

@Serializable
enum class CollabPolicy {
    ANY_BLOCKED,
    PRIMARY_ONLY
}

@Serializable
enum class ThemeMode(val wireName: String, val label: String) {
    SYSTEM("system", "System"),
    DARK("dark", "Dark"),
    LIGHT("light", "Light")
}

@Serializable
data class PolicyConfig(
    val mode: DetectionMode = DetectionMode.CONSERVATIVE,
    val skipAction: SkipAction = SkipAction.SKIP_ONLY,
    val themeMode: ThemeMode = ThemeMode.SYSTEM,
    val minFeedScore: Int = 6,
    val musicBrainzEnabled: Boolean = true,
    val protectKnownHumanHomonyms: Boolean = true,
    val skipOnAiDisclosure: Boolean = true,
    val collabPolicy: CollabPolicy = CollabPolicy.ANY_BLOCKED,
    val humanCutoffYear: Int = 2023,
    val disclosurePatterns: List<String> = listOf(
        "(?i)\\b(fully gen ai|ai[- ]generated|made with suno|made with udio|suno ai|udio ai)\\b"
    ),
    val monitoredPackages: Set<String> = setOf("com.google.android.apps.youtube.music"),
    val serverUrl: String = "",
    val serverApiToken: String = "",
    val keepHistory: Boolean = true,
    val maxHistoryEntries: Int = 250,
    val skipDedupSeconds: Int = 15,
    val maxConsecutiveSkips: Int = 5,
    val cooldownSeconds: Int = 60,
    val allowArtists: List<String> = emptyList(),
    val allowChannelIds: List<String> = emptyList(),
    val allowPatterns: List<String> = emptyList(),
    val blockArtists: List<String> = emptyList(),
    val blockChannelIds: List<String> = emptyList(),
    val blockPatterns: List<String> = emptyList(),
    val customFeedUrls: List<String> = emptyList(),
    val customAllowFeedUrls: List<String> = emptyList(),
    val disabledFeeds: Set<String> = emptySet(),
    val autoSyncEnabled: Boolean = true,
    val autoSyncWifiOnly: Boolean = true
)

@Serializable
data class TrackInput(
    val artist: String,
    val title: String = "",
    val album: String = "",
    val subtitle: String = "",
    val channelId: String = "",
    val source: String = "android",
    val deviceName: String = "Android"
)

@Serializable
data class VerdictResult(
    val artist: String,
    val title: String = "",
    val verdict: String, // "ALLOW" or "SKIP"
    val action: String,  // "none", "skip_only", "thumbs_down_and_skip"
    val matchedRule: String,
    val reasons: List<String> = emptyList(),
    val cached: Boolean = false,
    val fromRemoteServer: Boolean = false
)

@Serializable
data class HistoryEntry(
    val timestampMs: Long,
    val packageName: String,
    val artist: String,
    val title: String,
    val verdict: String,
    val matchedRule: String,
    val skipped: Boolean
)
