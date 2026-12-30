package io.github.scubadam.humantracks.engine

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import java.util.concurrent.TimeUnit

@Serializable
private data class RemoteCheckRequest(
    val artist: String,
    val title: String,
    val album: String,
    val subtitle: String,
    val channel_id: String,
    val source: String,
    val device_name: String
)

@Serializable
private data class RemoteCheckResponse(
    val artist: String = "",
    val title: String = "",
    val verdict: String = "",
    val action: String = "none",
    val matched_rule: String = "",
    val reasons: List<String> = emptyList(),
    val cached: Boolean = false
)

interface RemoteVerdictSource {
    suspend fun check(serverUrl: String, apiToken: String, input: TrackInput): VerdictResult?
}

class RemoteServerClient(
    private val client: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(1500, TimeUnit.MILLISECONDS)
        .readTimeout(1500, TimeUnit.MILLISECONDS)
        .build()
) : RemoteVerdictSource {
    private val json = Json { ignoreUnknownKeys = true }
    private val jsonMediaType = "application/json; charset=utf-8".toMediaType()

    override suspend fun check(serverUrl: String, apiToken: String, input: TrackInput): VerdictResult? =
        withContext(Dispatchers.IO) {
            val base = serverUrl.trim().trimEnd('/')
            if (base.isEmpty()) return@withContext null

            val bodyJson = json.encodeToString(
                RemoteCheckRequest.serializer(),
                RemoteCheckRequest(
                    artist = input.artist,
                    title = input.title,
                    album = input.album,
                    subtitle = input.subtitle,
                    channel_id = input.channelId,
                    source = input.source,
                    device_name = input.deviceName
                )
            )
            val builder = Request.Builder()
                .url("$base/api/v1/check")
                .post(bodyJson.toRequestBody(jsonMediaType))
                .header("User-Agent", "HumanTracks-Android/0.4.2-rc.1")
            if (apiToken.isNotBlank()) {
                builder.header("Authorization", "Bearer ${apiToken.trim()}")
            }

            runCatching {
                client.newCall(builder.build()).execute().use { resp ->
                    if (!resp.isSuccessful) return@withContext null
                    val source = resp.body?.source() ?: return@withContext null
                    source.request(MAX_BODY_BYTES + 1)
                    if (source.buffer.size > MAX_BODY_BYTES) return@withContext null
                    val raw = source.buffer.readUtf8()
                    val decoded = json.decodeFromString(RemoteCheckResponse.serializer(), raw)
                    if (decoded.verdict != "ALLOW" && decoded.verdict != "SKIP") return@withContext null
                    VerdictResult(
                        artist = decoded.artist.ifBlank { input.artist },
                        title = decoded.title.ifBlank { input.title },
                        verdict = decoded.verdict,
                        action = decoded.action,
                        matchedRule = decoded.matched_rule,
                        reasons = decoded.reasons,
                        cached = decoded.cached,
                        fromRemoteServer = true
                    )
                }
            }.getOrNull()
        }

    companion object {
        private const val MAX_BODY_BYTES = 512L * 1024L
    }
}
