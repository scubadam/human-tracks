package io.github.scubadam.humantracks

import android.content.Context
import android.content.Intent
import android.graphics.Color as AndroidColor
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.text.format.DateUtils
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.Checkbox
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import androidx.core.app.NotificationManagerCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import io.github.scubadam.humantracks.engine.DetectionMode
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.SkipAction
import io.github.scubadam.humantracks.engine.ThemeMode
import io.github.scubadam.humantracks.engine.VerdictResult
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch

internal fun resolveUseDarkTheme(themeMode: ThemeMode, systemInDarkTheme: Boolean): Boolean {
    return when (themeMode) {
        ThemeMode.SYSTEM -> systemInDarkTheme
        ThemeMode.DARK -> true
        ThemeMode.LIGHT -> false
    }
}

private val BrandDarkColors = darkColorScheme(
    primary = Color(0xFF4ADE80),
    onPrimary = Color(0xFF052E16),
    secondary = Color(0xFF38BDF8),
    background = Color(0xFF0B1220),
    surface = Color(0xFF0F172A),
    surfaceVariant = Color(0xFF1E293B),
    onBackground = Color(0xFFE2E8F0),
    onSurface = Color(0xFFE2E8F0)
)

private val BrandLightColors = lightColorScheme(
    primary = Color(0xFF0F766E),
    onPrimary = Color.White,
    secondary = Color(0xFF0284C7),
    background = Color(0xFFF8FAFC),
    surface = Color.White,
    surfaceVariant = Color(0xFFE2E8F0),
    onBackground = Color(0xFF0F172A),
    onSurface = Color(0xFF0F172A)
)

@Composable
private fun HumanTracksTheme(
    themeMode: ThemeMode,
    darkTheme: Boolean,
    content: @Composable () -> Unit
) {
    val context = LocalContext.current
    val colorScheme = when {
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S -> {
            if (darkTheme) dynamicDarkColorScheme(context) else dynamicLightColorScheme(context)
        }
        darkTheme -> BrandDarkColors
        else -> BrandLightColors
    }
    MaterialTheme(colorScheme = colorScheme, content = content)
}

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        val container = AppContainer.get(this)
        setContent {
            val policy by container.policy.collectAsState()
            val darkTheme = resolveUseDarkTheme(policy.themeMode, isSystemInDarkTheme())
            LaunchedEffect(darkTheme) {
                enableEdgeToEdge(
                    statusBarStyle = if (darkTheme) {
                        SystemBarStyle.dark(AndroidColor.TRANSPARENT)
                    } else {
                        SystemBarStyle.light(AndroidColor.TRANSPARENT, AndroidColor.TRANSPARENT)
                    },
                    navigationBarStyle = if (darkTheme) {
                        SystemBarStyle.dark(AndroidColor.TRANSPARENT)
                    } else {
                        SystemBarStyle.light(AndroidColor.TRANSPARENT, AndroidColor.TRANSPARENT)
                    }
                )
            }
            HumanTracksTheme(themeMode = policy.themeMode, darkTheme = darkTheme) {
                Surface(modifier = Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
                    HumanTracksApp(container)
                }
            }
        }
    }
}

@Composable
private fun HumanTracksApp(container: AppContainer) {
    var tab by remember { mutableIntStateOf(0) }
    val policy by container.policy.collectAsState()
    val history by container.history.collectAsState()
    val feedStats by container.feedStats.collectAsState()
    val nowPlaying by container.nowPlaying.collectAsState()
    val verifiedHumansCount by container.verifiedHumansCount.collectAsState()

    Scaffold(
        bottomBar = {
            NavigationBar {
                NavigationBarItem(
                    selected = tab == 0,
                    onClick = { tab = 0 },
                    icon = {},
                    label = { Text("Dashboard") }
                )
                NavigationBarItem(
                    selected = tab == 1,
                    onClick = { tab = 1 },
                    icon = {},
                    label = { Text("Lists & Feeds") }
                )
                NavigationBarItem(
                    selected = tab == 2,
                    onClick = { tab = 2 },
                    icon = {},
                    label = { Text("Policy & Server") }
                )
            }
        }
    ) { innerPadding ->
        Column(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .padding(16.dp)
        ) {
            when (tab) {
                0 -> DashboardScreen(container, nowPlaying, policy, feedStats, history)
                1 -> ListsAndFeedsScreen(container, policy, feedStats, verifiedHumansCount)
                2 -> PolicyAndServerScreen(container, policy)
            }
        }
    }
}

@Composable
private fun DashboardScreen(
    container: AppContainer,
    nowPlaying: String,
    policy: PolicyConfig,
    feedStats: AppContainer.FeedStats,
    history: List<io.github.scubadam.humantracks.engine.HistoryEntry>
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val lifecycleOwner = LocalLifecycleOwner.current
    var enabled by remember {
        mutableStateOf(NotificationManagerCompat.getEnabledListenerPackages(context).contains(context.packageName))
    }
    var previewArtist by remember { mutableStateOf("") }
    var previewChecking by remember { mutableStateOf(false) }
    var previewResult by remember { mutableStateOf<VerdictResult?>(null) }

    DisposableEffect(lifecycleOwner, context) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                enabled = NotificationManagerCompat.getEnabledListenerPackages(context).contains(context.packageName)
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    val blockSources = feedStats.sources.filter { it.kind == FeedKind.AI_BLOCKLIST }
    val enabledBlockCount = blockSources.count { it.enabled }
    val humanCheckLabel = if (policy.musicBrainzEnabled && policy.mode != DetectionMode.BLOCKLIST_ONLY) {
        "MusicBrainz"
    } else {
        "Off"
    }

    LazyColumn(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        item {
            Text("human-tracks", style = MaterialTheme.typography.headlineSmall, fontWeight = FontWeight.Bold)
            Text(
                "Privacy-first AI music guard for official YouTube Music & Android Auto.",
                style = MaterialTheme.typography.bodySmall
            )
        }
        item {
            Card(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text(
                        if (enabled) "Media Session Access: Active" else "Media Session Access: Required",
                        fontWeight = FontWeight.SemiBold
                    )
                    Text(
                        "Only monitors active media sessions for your chosen music apps. Never reads chat or system notification text.",
                        style = MaterialTheme.typography.bodySmall
                    )
                    if (!enabled) {
                        Button(onClick = {
                            runCatching {
                                context.startActivity(Intent(Settings.ACTION_NOTIFICATION_LISTENER_SETTINGS))
                            }
                        }) {
                            Text("Grant Notification Access")
                        }
                    }
                }
            }
        }
        item {
            Card(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text("Now Playing", style = MaterialTheme.typography.labelMedium)
                    Text(nowPlaying, fontWeight = FontWeight.Medium)
                    Spacer(Modifier.height(4.dp))
                    Text(
                        "Mode: ${policy.mode.wireName} · Human check: $humanCheckLabel · AI lists: $enabledBlockCount/${blockSources.size}",
                        style = MaterialTheme.typography.bodySmall
                    )
                    Text(
                        "Local DB: ${feedStats.artists} AI artists · ${feedStats.channels} channels" +
                            if (feedStats.allowArtists > 0) " · ${feedStats.allowArtists} verified human" else "",
                        style = MaterialTheme.typography.bodySmall
                    )
                }
            }
        }
        item {
            Card(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("Test an Artist", style = MaterialTheme.typography.titleMedium)
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        OutlinedTextField(
                            value = previewArtist,
                            onValueChange = { previewArtist = it },
                            label = { Text("Artist name") },
                            singleLine = true,
                            modifier = Modifier.weight(1f)
                        )
                        Button(
                            enabled = previewArtist.isNotBlank() && !previewChecking,
                            onClick = {
                                previewChecking = true
                                scope.launch {
                                    previewResult = container.checkArtistPreview(previewArtist)
                                    previewChecking = false
                                }
                            }
                        ) {
                            Text(if (previewChecking) "..." else "Check")
                        }
                    }
                    previewResult?.let { res ->
                        Text(
                            "${res.verdict} (${res.matchedRule})" +
                                if (res.fromRemoteServer) " · via server" else "",
                            fontWeight = FontWeight.SemiBold,
                            color = if (res.verdict == "SKIP") {
                                MaterialTheme.colorScheme.error
                            } else {
                                MaterialTheme.colorScheme.primary
                            }
                        )
                        res.reasons.forEach { r ->
                            Text("• $r", style = MaterialTheme.typography.bodySmall)
                        }
                    }
                }
            }
        }
        item {
            Row(modifier = Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.SpaceBetween) {
                Text("Recent Activity", style = MaterialTheme.typography.titleMedium)
                OutlinedButton(onClick = { scope.launch(Dispatchers.IO) { container.clearHistory() } }) {
                    Text("Clear")
                }
            }
        }
        if (history.isEmpty()) {
            item { Text("No tracks checked yet.", style = MaterialTheme.typography.bodySmall) }
        } else {
            items(history) { item ->
                Card(modifier = Modifier.fillMaxWidth()) {
                    Column(modifier = Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text("${item.artist} — ${item.title}", fontWeight = FontWeight.SemiBold)
                        Text(
                            "${item.verdict} (${item.matchedRule})${if (item.skipped) " · skipped" else ""}",
                            style = MaterialTheme.typography.bodySmall
                        )
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            OutlinedButton(onClick = { container.addAllowArtist(item.artist) }) {
                                Text("Allow")
                            }
                            OutlinedButton(onClick = { container.addBlockArtist(item.artist) }) {
                                Text("Block")
                            }
                        }
                    }
                }
            }
        }
    }
}

private fun openUrl(context: Context, url: String) {
    runCatching {
        context.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)))
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ListsAndFeedsScreen(
    container: AppContainer,
    policy: PolicyConfig,
    feedStats: AppContainer.FeedStats,
    verifiedHumansCount: Int
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var artistInput by remember { mutableStateOf("") }
    var customBlockUrl by remember { mutableStateOf("") }
    var customBlockMsg by remember { mutableStateOf("") }
    var customAllowUrl by remember { mutableStateOf("") }
    var customAllowMsg by remember { mutableStateOf("") }
    var syncMsg by remember(feedStats.lastStatus) { mutableStateOf(feedStats.lastStatus) }

    val blockSources = feedStats.sources.filter { it.kind == FeedKind.AI_BLOCKLIST }
    val allowSources = feedStats.sources.filter { it.kind == FeedKind.HUMAN_ALLOWLIST }

    LazyColumn(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        item {
            Card(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("Human Artist Verification & Verified Lists", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Column(modifier = Modifier.weight(1f).padding(end = 8.dp)) {
                            Text("MusicBrainz Open Music Encyclopedia", fontWeight = FontWeight.Medium)
                            Text(
                                "Verifies real pre-${policy.humanCutoffYear} discographies and Bandcamp / Discogs / Setlist.fm / Songkick / Bandsintown profiles (ignores AI-tagged entries)." +
                                    if (policy.mode == DetectionMode.BLOCKLIST_ONLY) " (Inactive while mode is blocklist_only.)" else "",
                                style = MaterialTheme.typography.bodySmall
                            )
                        }
                        Switch(
                            checked = policy.musicBrainzEnabled,
                            onCheckedChange = { container.updatePolicy(policy.copy(musicBrainzEnabled = it)) }
                        )
                    }
                    Text(
                        "Cached: $verifiedHumansCount verified human artists (pre-2023 & trusted profiles; short-circuits AI checks until cleared)",
                        style = MaterialTheme.typography.labelSmall
                    )
                    FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        TextButton(onClick = { openUrl(context, "https://musicbrainz.org") }) {
                            Text("Open musicbrainz.org ↗")
                        }
                        OutlinedButton(
                            enabled = verifiedHumansCount > 0,
                            onClick = { scope.launch(Dispatchers.IO) { container.clearVerifiedHumanCache() } }
                        ) {
                            Text("Clear Verified Cache")
                        }
                    }

                    HorizontalDivider()
                    Text("Custom Verified-Human Allowlist Feeds", style = MaterialTheme.typography.labelLarge)
                    if (allowSources.isEmpty()) {
                        Text(
                            "No verified-human feed URLs added yet. Add a JSON or line-delimited TXT list to always allow listed artists.",
                            style = MaterialTheme.typography.bodySmall
                        )
                    } else {
                        allowSources.forEach { src ->
                            FeedSourceRow(
                                source = src,
                                onToggle = { container.setFeedEnabled(src.id, it) },
                                onOpenSource = { openUrl(context, src.homepageUrl) },
                                onRemove = if (src.isCustom) {
                                    { container.removeCustomFeedUrl(src.url, FeedKind.HUMAN_ALLOWLIST) }
                                } else null
                            )
                        }
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        OutlinedTextField(
                            value = customAllowUrl,
                            onValueChange = { customAllowUrl = it },
                            label = { Text("Verified-human feed URL (JSON/TXT)") },
                            singleLine = true,
                            modifier = Modifier.weight(1f)
                        )
                        OutlinedButton(onClick = {
                            val err = container.addCustomFeedUrl(customAllowUrl, FeedKind.HUMAN_ALLOWLIST)
                            if (err == null) {
                                customAllowUrl = ""
                                customAllowMsg = "Added. Tap Sync Enabled Lists Now to fetch."
                            } else {
                                customAllowMsg = err
                            }
                        }) { Text("Add") }
                    }
                    if (customAllowMsg.isNotBlank()) {
                        Text(customAllowMsg, style = MaterialTheme.typography.bodySmall)
                    }
                }
            }
        }
        item {
            Card(modifier = Modifier.fillMaxWidth()) {
                Column(modifier = Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("Community AI Blocklists", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
                    val lastSyncText = if (feedStats.lastSyncedMs > 0L) {
                        "Last synced ${DateUtils.getRelativeTimeSpanString(feedStats.lastSyncedMs)}"
                    } else {
                        "Never synced yet"
                    }
                    Text(
                        "${feedStats.artists} active artists · ${feedStats.channels} active channels stored in local SQLite DB",
                        style = MaterialTheme.typography.bodySmall
                    )
                    Text(lastSyncText, style = MaterialTheme.typography.labelSmall)
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Column(modifier = Modifier.weight(1f).padding(end = 8.dp)) {
                            Text("Auto-sync every 24 hours", fontWeight = FontWeight.Medium)
                            Text("Refreshes enabled lists in the background via Android JobScheduler.", style = MaterialTheme.typography.bodySmall)
                        }
                        Switch(
                            checked = policy.autoSyncEnabled,
                            onCheckedChange = { container.updatePolicy(policy.copy(autoSyncEnabled = it)) }
                        )
                    }
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Column(modifier = Modifier.weight(1f).padding(end = 8.dp)) {
                            Text("Wi-Fi / unmetered networks only", fontWeight = FontWeight.Medium)
                            Text("Avoids mobile data usage during background syncs.", style = MaterialTheme.typography.bodySmall)
                        }
                        Switch(
                            checked = policy.autoSyncWifiOnly,
                            enabled = policy.autoSyncEnabled,
                            onCheckedChange = { container.updatePolicy(policy.copy(autoSyncWifiOnly = it)) }
                        )
                    }
                    Button(onClick = {
                        syncMsg = "Syncing..."
                        scope.launch { syncMsg = container.syncFeeds() }
                    }) {
                        Text("Sync Enabled Lists Now")
                    }
                    if (syncMsg.isNotBlank()) {
                        Text(syncMsg, style = MaterialTheme.typography.bodySmall)
                    }
                    blockSources.forEach { src ->
                        HorizontalDivider()
                        FeedSourceRow(
                            source = src,
                            onToggle = { container.setFeedEnabled(src.id, it) },
                            onOpenSource = { openUrl(context, src.homepageUrl) },
                            onRemove = if (src.isCustom) {
                                { container.removeCustomFeedUrl(src.url, FeedKind.AI_BLOCKLIST) }
                            } else null
                        )
                    }
                    HorizontalDivider()
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        OutlinedTextField(
                            value = customBlockUrl,
                            onValueChange = { customBlockUrl = it },
                            label = { Text("Custom AI blocklist URL (JSON/TXT)") },
                            singleLine = true,
                            modifier = Modifier.weight(1f)
                        )
                        OutlinedButton(onClick = {
                            val err = container.addCustomFeedUrl(customBlockUrl, FeedKind.AI_BLOCKLIST)
                            if (err == null) {
                                customBlockUrl = ""
                                customBlockMsg = "Added. Tap Sync Enabled Lists Now to fetch."
                            } else {
                                customBlockMsg = err
                            }
                        }) { Text("Add") }
                    }
                    if (customBlockMsg.isNotBlank()) {
                        Text(customBlockMsg, style = MaterialTheme.typography.bodySmall)
                    }
                }
            }
        }
        item {
            Text("Personal Manual Overrides", style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold)
            Spacer(Modifier.height(6.dp))
            OutlinedTextField(
                value = artistInput,
                onValueChange = { artistInput = it },
                label = { Text("Artist Name") },
                singleLine = true,
                modifier = Modifier.fillMaxWidth()
            )
            Spacer(Modifier.height(8.dp))
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Button(onClick = {
                    container.addAllowArtist(artistInput)
                    artistInput = ""
                }) { Text("Add to Allow") }
                OutlinedButton(onClick = {
                    container.addBlockArtist(artistInput)
                    artistInput = ""
                }) { Text("Add to Block") }
            }
        }
        item { Text("Allowlist", style = MaterialTheme.typography.titleSmall) }
        items(policy.allowArtists) { a ->
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text(a)
                OutlinedButton(onClick = { container.removeAllowArtist(a) }) { Text("Remove") }
            }
        }
        item { Text("Blocklist", style = MaterialTheme.typography.titleSmall) }
        items(policy.blockArtists) { b ->
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text(b)
                OutlinedButton(onClick = { container.removeBlockArtist(b) }) { Text("Remove") }
            }
        }
    }
}

@Composable
private fun FeedSourceRow(
    source: AppContainer.FeedSourceStat,
    onToggle: (Boolean) -> Unit,
    onOpenSource: () -> Unit,
    onRemove: (() -> Unit)?
) {
    Column(modifier = Modifier.fillMaxWidth().padding(vertical = 4.dp), verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.SpaceBetween,
            verticalAlignment = Alignment.CenterVertically
        ) {
            Column(modifier = Modifier.weight(1f).padding(end = 8.dp)) {
                Text(source.title, fontWeight = FontWeight.Medium)
                Text(source.description, style = MaterialTheme.typography.bodySmall)
                Text(
                    if (source.synced) {
                        "${source.artistCount} artists · ${source.channelCount} channels" +
                            if (!source.enabled) " (disabled)" else ""
                    } else {
                        if (source.enabled) "Not synced yet — tap Sync" else "Disabled"
                    },
                    style = MaterialTheme.typography.labelSmall
                )
            }
            Switch(checked = source.enabled, onCheckedChange = onToggle)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(4.dp)) {
            TextButton(onClick = onOpenSource) { Text("Source ↗") }
            if (onRemove != null) {
                TextButton(onClick = onRemove) { Text("Remove") }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun PolicyAndServerScreen(container: AppContainer, policy: PolicyConfig) {
    val scope = rememberCoroutineScope()
    var serverUrl by remember(policy.serverUrl) { mutableStateOf(policy.serverUrl) }
    var serverToken by remember(policy.serverApiToken) { mutableStateOf(policy.serverApiToken) }
    var testResult by remember { mutableStateOf("") }

    val knownApps = listOf(
        "com.google.android.apps.youtube.music" to "YouTube Music",
        "com.spotify.music" to "Spotify",
        "com.aspiro.tidal" to "Tidal",
        "deezer.android.app" to "Deezer",
        "com.apple.android.music" to "Apple Music"
    )

    LazyColumn(verticalArrangement = Arrangement.spacedBy(12.dp)) {
        item {
            Text("App Theme", style = MaterialTheme.typography.titleMedium)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                ThemeMode.entries.forEach { t ->
                    val selected = policy.themeMode == t
                    if (selected) {
                        Button(onClick = {}) { Text(t.label) }
                    } else {
                        OutlinedButton(onClick = { container.updatePolicy(policy.copy(themeMode = t)) }) {
                            Text(t.label)
                        }
                    }
                }
            }
        }
        item {
            Text("Detection Mode", style = MaterialTheme.typography.titleMedium)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                DetectionMode.entries.forEach { m ->
                    val selected = policy.mode == m
                    if (selected) {
                        Button(onClick = {}) { Text(m.wireName) }
                    } else {
                        OutlinedButton(onClick = { container.updatePolicy(policy.copy(mode = m)) }) {
                            Text(m.wireName)
                        }
                    }
                }
            }
        }
        item {
            Text("Skip Action", style = MaterialTheme.typography.titleMedium)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                SkipAction.entries.forEach { a ->
                    val selected = policy.skipAction == a
                    if (selected) {
                        Button(onClick = {}) { Text(a.wireName) }
                    } else {
                        OutlinedButton(onClick = { container.updatePolicy(policy.copy(skipAction = a)) }) {
                            Text(a.wireName)
                        }
                    }
                }
            }
        }
        item {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text("Protect pre-2023 human homonyms")
                Switch(
                    checked = policy.protectKnownHumanHomonyms,
                    onCheckedChange = { container.updatePolicy(policy.copy(protectKnownHumanHomonyms = it)) }
                )
            }
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text("Skip explicit AI disclosure tags")
                Switch(
                    checked = policy.skipOnAiDisclosure,
                    onCheckedChange = { container.updatePolicy(policy.copy(skipOnAiDisclosure = it)) }
                )
            }
        }
        item {
            Text("Monitored Music Apps", style = MaterialTheme.typography.titleMedium)
            knownApps.forEach { (pkg, label) ->
                val checked = policy.monitoredPackages.contains(pkg)
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(
                        checked = checked,
                        onCheckedChange = { on ->
                            val next = policy.monitoredPackages.toMutableSet()
                            if (on) next.add(pkg) else next.remove(pkg)
                            container.updatePolicy(policy.copy(monitoredPackages = next))
                        }
                    )
                    Text(label)
                }
            }
        }
        item {
            Text("Optional Self-Hosted Server", style = MaterialTheme.typography.titleMedium)
            Text(
                "Leave blank to run 100% standalone on-device. When set, falls back on-device automatically while away from home.",
                style = MaterialTheme.typography.bodySmall
            )
            OutlinedTextField(
                value = serverUrl,
                onValueChange = { serverUrl = it },
                label = { Text("Server URL (e.g. http://192.0.2.10:8080)") },
                modifier = Modifier.fillMaxWidth()
            )
            Spacer(Modifier.height(6.dp))
            OutlinedTextField(
                value = serverToken,
                onValueChange = { serverToken = it },
                label = { Text("Optional Bearer Token") },
                visualTransformation = PasswordVisualTransformation(),
                modifier = Modifier.fillMaxWidth()
            )
            if (serverUrl.trim().startsWith("http://", ignoreCase = true) && serverToken.isNotBlank()) {
                Text(
                    "Warning: sending a bearer token over http:// exposes it on the local network; prefer https:// outside trusted LANs.",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error
                )
            }
            Spacer(Modifier.height(8.dp))
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Button(onClick = {
                    container.updatePolicy(policy.copy(serverUrl = serverUrl.trim(), serverApiToken = serverToken.trim()))
                    testResult = "Saved"
                }) { Text("Save") }
                OutlinedButton(onClick = {
                    testResult = "Testing..."
                    scope.launch { testResult = container.testServerConnection(serverUrl, serverToken) }
                }) { Text("Test Connection") }
            }
            if (testResult.isNotBlank()) {
                Text(testResult, style = MaterialTheme.typography.bodySmall)
            }
        }
    }
}
