package io.github.scubadam.humantracks.data

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import android.util.Log
import io.github.scubadam.humantracks.engine.ArtistNormalizer
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.FeedLookup
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.VerdictCacheStore
import io.github.scubadam.humantracks.engine.VerdictResult
import io.github.scubadam.humantracks.engine.VerifiedHumanRecord
import io.github.scubadam.humantracks.engine.VerifiedHumanStore
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json

class HumanTracksDatabase(
    context: Context,
    dbName: String = DEFAULT_DB_NAME
) : SQLiteOpenHelper(context, dbName, null, DB_VERSION) {

    data class SourceMeta(
        val feedId: String,
        val kind: FeedKind,
        val artistCount: Int,
        val channelCount: Int,
        val lastSyncMs: Long
    )

    private val json = Json { ignoreUnknownKeys = true; encodeDefaults = true }
    private val writeLock = Any()

    init {
        setWriteAheadLoggingEnabled(true)
    }

    override fun onConfigure(db: SQLiteDatabase) {
        super.onConfigure(db)
        if (!db.isReadOnly) {
            runCatching {
                db.enableWriteAheadLogging()
            }.onFailure {
                Log.w(TAG, "Unable to enable WAL mode", it)
            }
        }
        runCatching {
            db.rawQuery("PRAGMA synchronous = NORMAL", null).use { it.moveToFirst() }
        }.onFailure {
            Log.w(TAG, "Unable to set PRAGMA synchronous=NORMAL", it)
        }
        runCatching {
            db.rawQuery("PRAGMA cache_size = -2000", null).use { it.moveToFirst() }
        }.onFailure {
            Log.w(TAG, "Unable to set PRAGMA cache_size", it)
        }
        runCatching {
            db.rawQuery("PRAGMA busy_timeout = 5000", null).use { it.moveToFirst() }
        }.onFailure {
            Log.w(TAG, "Unable to set PRAGMA busy_timeout", it)
        }
    }

    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS feed_sources (
                feed_id TEXT PRIMARY KEY,
                kind TEXT NOT NULL,
                artist_count INTEGER NOT NULL,
                channel_count INTEGER NOT NULL,
                last_sync_ms INTEGER NOT NULL
            )
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS feed_entries (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                feed_id TEXT NOT NULL,
                kind TEXT NOT NULL,
                artist_key TEXT NOT NULL,
                channel_key TEXT NOT NULL,
                handle_key TEXT NOT NULL,
                name TEXT NOT NULL,
                channel_id TEXT NOT NULL,
                handle TEXT NOT NULL,
                score INTEGER NOT NULL
            )
            """.trimIndent()
        )
        db.execSQL("CREATE INDEX IF NOT EXISTS idx_feed_entries_feed ON feed_entries(feed_id)")
        db.execSQL(
            """
            CREATE INDEX IF NOT EXISTS idx_feed_entries_artist
            ON feed_entries(kind, artist_key, score DESC, id DESC)
            WHERE artist_key != ''
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE INDEX IF NOT EXISTS idx_feed_entries_channel
            ON feed_entries(kind, channel_key, score DESC, id DESC)
            WHERE channel_key != ''
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE INDEX IF NOT EXISTS idx_feed_entries_handle
            ON feed_entries(kind, handle_key, score DESC, id DESC)
            WHERE handle_key != ''
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS verdict_cache (
                namespace TEXT NOT NULL,
                cache_key TEXT NOT NULL,
                verdict_json TEXT NOT NULL,
                cached_at_ms INTEGER NOT NULL,
                PRIMARY KEY (namespace, cache_key)
            )
            """.trimIndent()
        )
        db.execSQL("CREATE INDEX IF NOT EXISTS idx_verdict_cache_ts ON verdict_cache(cached_at_ms)")
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS history (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                timestamp_ms INTEGER NOT NULL,
                package_name TEXT NOT NULL,
                artist TEXT NOT NULL,
                title TEXT NOT NULL,
                verdict TEXT NOT NULL,
                matched_rule TEXT NOT NULL,
                skipped INTEGER NOT NULL
            )
            """.trimIndent()
        )
        db.execSQL(
            """
            CREATE TABLE IF NOT EXISTS verified_humans (
                artist_key TEXT PRIMARY KEY,
                artist_name TEXT NOT NULL,
                mbid TEXT NOT NULL,
                earliest_year INTEGER NOT NULL,
                has_human_links INTEGER NOT NULL,
                source TEXT NOT NULL,
                reason TEXT NOT NULL,
                verified_at_ms INTEGER NOT NULL
            )
            """.trimIndent()
        )
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        onCreate(db)
        if (oldVersion < 3) {
            db.execSQL(
                "DELETE FROM verified_humans WHERE source = 'musicbrainz' AND (earliest_year = 0 OR earliest_year >= 2023)"
            )
            db.execSQL("DELETE FROM verdict_cache")
        }
    }

    fun replaceFeed(feedId: String, kind: FeedKind, entries: List<FeedEntry>, syncedAtMs: Long) = synchronized(writeLock) {
        val db = writableDatabase
        val artists = HashSet<String>()
        val channels = HashSet<String>()

        db.beginTransactionNonExclusive()
        try {
            db.execSQL("DELETE FROM feed_entries WHERE feed_id = ?", arrayOf(feedId))
            val stmt = db.compileStatement(
                """
                INSERT INTO feed_entries
                    (feed_id, kind, artist_key, channel_key, handle_key, name, channel_id, handle, score)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
                """.trimIndent()
            )
            try {
                for (e in entries) {
                    val ak = ArtistNormalizer.artistKey(e.name)
                    val ck = ArtistNormalizer.channelKey(e.channelId)
                    val hk = ArtistNormalizer.channelKey(e.handle)
                    if (ak.isEmpty() && ck.isEmpty() && hk.isEmpty()) continue
                    if (ak.isNotEmpty()) artists.add(ak)
                    if (ck.isNotEmpty()) channels.add(ck)
                    if (hk.isNotEmpty()) channels.add(hk)

                    stmt.clearBindings()
                    stmt.bindString(1, feedId)
                    stmt.bindString(2, kind.name)
                    stmt.bindString(3, ak)
                    stmt.bindString(4, ck)
                    stmt.bindString(5, hk)
                    stmt.bindString(6, e.name)
                    stmt.bindString(7, e.channelId)
                    stmt.bindString(8, e.handle)
                    stmt.bindLong(9, e.score.toLong())
                    stmt.executeInsert()
                }
            } finally {
                stmt.close()
            }

            db.execSQL(
                """
                INSERT OR REPLACE INTO feed_sources (feed_id, kind, artist_count, channel_count, last_sync_ms)
                VALUES (?, ?, ?, ?, ?)
                """.trimIndent(),
                arrayOf<Any>(feedId, kind.name, artists.size, channels.size, syncedAtMs)
            )
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
    }

    fun deleteFeed(feedId: String) = synchronized(writeLock) {
        val db = writableDatabase
        db.beginTransactionNonExclusive()
        try {
            db.execSQL("DELETE FROM feed_entries WHERE feed_id = ?", arrayOf(feedId))
            db.execSQL("DELETE FROM feed_sources WHERE feed_id = ?", arrayOf(feedId))
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
    }

    fun clearAllFeeds() = synchronized(writeLock) {
        val db = writableDatabase
        db.beginTransactionNonExclusive()
        try {
            db.execSQL("DELETE FROM feed_entries")
            db.execSQL("DELETE FROM feed_sources")
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
    }

    fun loadFeedSourceMeta(): Map<String, SourceMeta> {
        val db = readableDatabase
        val out = LinkedHashMap<String, SourceMeta>()
        db.rawQuery(
            "SELECT feed_id, kind, artist_count, channel_count, last_sync_ms FROM feed_sources",
            null
        ).use { cur ->
            while (cur.moveToNext()) {
                val id = cur.getString(0)
                val kind = runCatching { FeedKind.valueOf(cur.getString(1)) }.getOrDefault(FeedKind.AI_BLOCKLIST)
                out[id] = SourceMeta(
                    feedId = id,
                    kind = kind,
                    artistCount = cur.getInt(2),
                    channelCount = cur.getInt(3),
                    lastSyncMs = cur.getLong(4)
                )
            }
        }
        return out
    }

    fun lookupArtist(
        kind: FeedKind,
        artist: String,
        minScore: Int,
        disabledFeeds: Set<String>
    ): FeedEntry? {
        val key = ArtistNormalizer.artistKey(artist)
        if (key.isEmpty()) return null
        val db = readableDatabase
        db.rawQuery(
            LOOKUP_ARTIST_SQL,
            arrayOf(kind.name, key, minScore.toString())
        ).use { cur ->
            while (cur.moveToNext()) {
                val feedId = cur.getString(0)
                if (feedId in disabledFeeds) continue
                return FeedEntry(
                    feed = feedId,
                    name = cur.getString(1),
                    channelId = cur.getString(2),
                    handle = cur.getString(3),
                    score = cur.getInt(4)
                )
            }
        }
        return null
    }

    fun lookupChannel(
        kind: FeedKind,
        channelIdOrHandle: String,
        minScore: Int,
        disabledFeeds: Set<String>
    ): FeedEntry? {
        val key = ArtistNormalizer.channelKey(channelIdOrHandle)
        if (key.isEmpty()) return null
        val db = readableDatabase
        val scoreArg = minScore.toString()
        db.rawQuery(
            LOOKUP_CHANNEL_SQL,
            arrayOf(kind.name, key, scoreArg, kind.name, key, scoreArg)
        ).use { cur ->
            while (cur.moveToNext()) {
                val feedId = cur.getString(0)
                if (feedId in disabledFeeds) continue
                return FeedEntry(
                    feed = feedId,
                    name = cur.getString(1),
                    channelId = cur.getString(2),
                    handle = cur.getString(3),
                    score = cur.getInt(4)
                )
            }
        }
        return null
    }

    fun activeTotals(kind: FeedKind, disabledFeeds: Set<String>): Pair<Int, Int> {
        val db = readableDatabase
        val notInClause = if (disabledFeeds.isNotEmpty()) {
            " AND feed_id NOT IN (${disabledFeeds.joinToString(",") { "?" }})"
        } else {
            ""
        }
        val baseArgs = buildList {
            add(kind.name)
            addAll(disabledFeeds)
        }
        val artistSql = "SELECT COUNT(DISTINCT artist_key) FROM feed_entries WHERE kind = ?$notInClause AND artist_key != ''"
        val artists = db.rawQuery(artistSql, baseArgs.toTypedArray()).use { cur ->
            if (cur.moveToFirst()) cur.getInt(0) else 0
        }

        val chanArgs = ArrayList<String>(baseArgs.size * 2).apply {
            addAll(baseArgs)
            addAll(baseArgs)
        }
        val channelSql = """
            SELECT COUNT(*) FROM (
                SELECT channel_key AS k FROM feed_entries WHERE kind = ?$notInClause AND channel_key != ''
                UNION
                SELECT handle_key AS k FROM feed_entries WHERE kind = ?$notInClause AND handle_key != ''
            )
        """.trimIndent()
        val channels = db.rawQuery(channelSql, chanArgs.toTypedArray()).use { cur ->
            if (cur.moveToFirst()) cur.getInt(0) else 0
        }
        return artists to channels
    }

    fun asFeedLookup(kind: FeedKind, disabledFeedsProvider: () -> Set<String>): FeedLookup {
        return object : FeedLookup {
            override fun lookupArtist(artist: String, minScore: Int): FeedEntry? {
                return this@HumanTracksDatabase.lookupArtist(kind, artist, minScore, disabledFeedsProvider())
            }

            override fun lookupChannel(channelIdOrHandle: String, minScore: Int): FeedEntry? {
                return this@HumanTracksDatabase.lookupChannel(kind, channelIdOrHandle, minScore, disabledFeedsProvider())
            }
        }
    }

    fun asVerdictCacheStore(): VerdictCacheStore {
        return object : VerdictCacheStore {
            override fun get(namespace: String, key: String, nowMs: Long, ttlMs: Long): VerdictResult? {
                if (key.isEmpty()) return null
                val db = readableDatabase
                db.rawQuery(
                    "SELECT verdict_json, cached_at_ms FROM verdict_cache WHERE namespace = ? AND cache_key = ?",
                    arrayOf(namespace, key)
                ).use { cur ->
                    if (!cur.moveToFirst()) return null
                    val cachedAt = cur.getLong(1)
                    if (nowMs - cachedAt > ttlMs) return null
                    return runCatching { json.decodeFromString<VerdictResult>(cur.getString(0)) }.getOrNull()
                }
            }

            override fun put(namespace: String, key: String, result: VerdictResult, nowMs: Long, ttlMs: Long) {
                if (key.isEmpty()) return
                synchronized(writeLock) {
                    val db = writableDatabase
                    val cutoff = nowMs - ttlMs
                    val payload = json.encodeToString(result)
                    db.beginTransactionNonExclusive()
                    try {
                        db.execSQL("DELETE FROM verdict_cache WHERE cached_at_ms < ?", arrayOf(cutoff))
                        db.execSQL(
                            """
                            INSERT OR REPLACE INTO verdict_cache (namespace, cache_key, verdict_json, cached_at_ms)
                            VALUES (?, ?, ?, ?)
                            """.trimIndent(),
                            arrayOf<Any>(namespace, key, payload, nowMs)
                        )
                        db.setTransactionSuccessful()
                    } finally {
                        db.endTransaction()
                    }
                }
            }

            override fun clear() {
                synchronized(writeLock) {
                    writableDatabase.execSQL("DELETE FROM verdict_cache")
                }
            }
        }
    }

    fun asVerifiedHumanStore(): VerifiedHumanStore {
        return object : VerifiedHumanStore {
            override fun get(artistKey: String): VerifiedHumanRecord? {
                if (artistKey.isEmpty()) return null
                readableDatabase.rawQuery(
                    """
                    SELECT artist_key, artist_name, mbid, earliest_year, has_human_links, source, reason, verified_at_ms
                    FROM verified_humans
                    WHERE artist_key = ?
                    """.trimIndent(),
                    arrayOf(artistKey)
                ).use { cur ->
                    if (!cur.moveToFirst()) return null
                    return VerifiedHumanRecord(
                        artistKey = cur.getString(0),
                        artistName = cur.getString(1),
                        mbid = cur.getString(2),
                        earliestYear = cur.getInt(3),
                        hasHumanLinks = cur.getInt(4) != 0,
                        source = cur.getString(5),
                        reason = cur.getString(6),
                        verifiedAtMs = cur.getLong(7)
                    )
                }
            }

            override fun put(record: VerifiedHumanRecord) {
                if (record.artistKey.isEmpty()) return
                synchronized(writeLock) {
                    writableDatabase.execSQL(
                        """
                        INSERT OR REPLACE INTO verified_humans
                            (artist_key, artist_name, mbid, earliest_year, has_human_links, source, reason, verified_at_ms)
                        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
                        """.trimIndent(),
                        arrayOf<Any>(
                            record.artistKey,
                            record.artistName,
                            record.mbid,
                            record.earliestYear,
                            if (record.hasHumanLinks) 1 else 0,
                            record.source,
                            record.reason,
                            record.verifiedAtMs
                        )
                    )
                }
            }

            override fun count(): Int {
                return readableDatabase.rawQuery("SELECT COUNT(*) FROM verified_humans", null).use { cur ->
                    if (cur.moveToFirst()) cur.getInt(0) else 0
                }
            }

            override fun clear() {
                synchronized(writeLock) {
                    writableDatabase.execSQL("DELETE FROM verified_humans")
                }
            }
        }
    }

    fun appendHistory(entry: HistoryEntry, maxEntries: Int) = synchronized(writeLock) {
        if (maxEntries <= 0) return@synchronized
        val db = writableDatabase
        db.beginTransactionNonExclusive()
        try {
            db.execSQL(
                """
                INSERT INTO history (timestamp_ms, package_name, artist, title, verdict, matched_rule, skipped)
                VALUES (?, ?, ?, ?, ?, ?, ?)
                """.trimIndent(),
                arrayOf<Any>(
                    entry.timestampMs,
                    entry.packageName,
                    entry.artist,
                    entry.title,
                    entry.verdict,
                    entry.matchedRule,
                    if (entry.skipped) 1 else 0
                )
            )
            db.execSQL(
                "DELETE FROM history WHERE id NOT IN (SELECT id FROM history ORDER BY id DESC LIMIT ?)",
                arrayOf(maxEntries)
            )
            db.setTransactionSuccessful()
        } finally {
            db.endTransaction()
        }
    }

    fun loadHistory(limit: Int = 250): List<HistoryEntry> {
        val db = readableDatabase
        val out = ArrayList<HistoryEntry>()
        val sql = if (limit > 0) {
            "SELECT timestamp_ms, package_name, artist, title, verdict, matched_rule, skipped FROM history ORDER BY id DESC LIMIT ?"
        } else {
            "SELECT timestamp_ms, package_name, artist, title, verdict, matched_rule, skipped FROM history ORDER BY id DESC"
        }
        val args = if (limit > 0) arrayOf(limit.toString()) else null
        db.rawQuery(sql, args).use { cur ->
            while (cur.moveToNext()) {
                out.add(
                    HistoryEntry(
                        timestampMs = cur.getLong(0),
                        packageName = cur.getString(1),
                        artist = cur.getString(2),
                        title = cur.getString(3),
                        verdict = cur.getString(4),
                        matchedRule = cur.getString(5),
                        skipped = cur.getInt(6) != 0
                    )
                )
            }
        }
        return out
    }

    fun clearHistory() = synchronized(writeLock) {
        writableDatabase.execSQL("DELETE FROM history")
    }

    companion object {
        private const val TAG = "HumanTracksDB"
        const val DEFAULT_DB_NAME = "human_tracks.db"
        const val DB_VERSION = 3

        internal const val LOOKUP_ARTIST_SQL = """
            SELECT feed_id, name, channel_id, handle, score
            FROM feed_entries
            WHERE kind = ? AND artist_key = ? AND artist_key != '' AND score >= ?
            ORDER BY score DESC, id DESC
        """

        internal const val LOOKUP_CHANNEL_SQL = """
            SELECT feed_id, name, channel_id, handle, score
            FROM (
                SELECT * FROM (
                    SELECT id, feed_id, name, channel_id, handle, score
                    FROM feed_entries
                    WHERE kind = ? AND channel_key = ? AND channel_key != '' AND score >= ?
                    ORDER BY score DESC, id DESC
                )
                UNION ALL
                SELECT * FROM (
                    SELECT id, feed_id, name, channel_id, handle, score
                    FROM feed_entries
                    WHERE kind = ? AND handle_key = ? AND handle_key != '' AND score >= ?
                    ORDER BY score DESC, id DESC
                )
            )
            ORDER BY score DESC, id DESC
        """
    }
}
