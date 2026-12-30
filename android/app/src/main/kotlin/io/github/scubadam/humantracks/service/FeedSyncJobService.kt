package io.github.scubadam.humantracks.service

import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.ComponentName
import android.content.Context
import android.util.Log
import io.github.scubadam.humantracks.AppContainer
import io.github.scubadam.humantracks.engine.PolicyConfig
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch

object FeedSyncScheduler {
    const val SYNC_JOB_ID = 2401
    const val SYNC_INTERVAL_MS = 24L * 60L * 60L * 1000L

    @Volatile
    internal var suppressScheduleForTest: Boolean = false

    fun syncSchedule(context: Context, policy: PolicyConfig) {
        if (suppressScheduleForTest) return
        val scheduler = runCatching { context.getSystemService(JobScheduler::class.java) }
            .onFailure { Log.w(TAG, "Unable to obtain JobScheduler", it) }
            .getOrNull() ?: return
        if (!policy.autoSyncEnabled) {
            runCatching { scheduler.cancel(SYNC_JOB_ID) }
                .onFailure { Log.w(TAG, "Failed to cancel 24h feed auto-sync job", it) }
            return
        }

        val desiredNetwork = if (policy.autoSyncWifiOnly) {
            JobInfo.NETWORK_TYPE_UNMETERED
        } else {
            JobInfo.NETWORK_TYPE_ANY
        }

        val existing = runCatching { scheduler.getPendingJob(SYNC_JOB_ID) }.getOrNull()
        if (existing != null &&
            existing.intervalMillis == SYNC_INTERVAL_MS &&
            existing.hasNetworkType(desiredNetwork)
        ) {
            return
        }

        val persistedOk = scheduleJob(context, scheduler, desiredNetwork, persisted = true)
        if (!persistedOk) {
            Log.w(TAG, "Retrying 24h feed auto-sync job without persistence")
            scheduleJob(context, scheduler, desiredNetwork, persisted = false)
        }
    }

    private fun scheduleJob(
        context: Context,
        scheduler: JobScheduler,
        desiredNetwork: Int,
        persisted: Boolean
    ): Boolean {
        return runCatching {
            val jobInfo = JobInfo.Builder(
                SYNC_JOB_ID,
                ComponentName(context, FeedSyncJobService::class.java)
            )
                .setPeriodic(SYNC_INTERVAL_MS)
                .setRequiredNetworkType(desiredNetwork)
                .setPersisted(persisted)
                .build()

            val result = scheduler.schedule(jobInfo)
            if (result != JobScheduler.RESULT_SUCCESS) {
                Log.w(TAG, "Failed to schedule 24h feed auto-sync job (persisted=$persisted, result=$result)")
                false
            } else {
                true
            }
        }.onFailure { err ->
            Log.w(TAG, "Exception scheduling 24h feed auto-sync job (persisted=$persisted)", err)
        }.getOrDefault(false)
    }

    @Suppress("DEPRECATION")
    private fun JobInfo.hasNetworkType(expected: Int): Boolean = networkType == expected

    private const val TAG = "FeedSyncScheduler"
}

class FeedSyncJobService : JobService() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var activeJob: Job? = null

    override fun onStartJob(params: JobParameters): Boolean =
        startBackgroundSync { needsReschedule -> jobFinished(params, needsReschedule) }

    internal fun startBackgroundSync(onFinished: (needsReschedule: Boolean) -> Unit): Boolean {
        val container = AppContainer.get(applicationContext)
        if (!container.policy.value.autoSyncEnabled) {
            onFinished(false)
            return false
        }

        activeJob?.cancel()
        activeJob = serviceScope.launch {
            var needsReschedule = false
            try {
                val status = container.syncFeeds()
                Log.i(TAG, "Background feed auto-sync finished: $status")
                needsReschedule = status.startsWith("Sync failed:")
            } catch (err: Exception) {
                Log.w(TAG, "Background feed auto-sync error", err)
                needsReschedule = true
            } finally {
                onFinished(needsReschedule)
            }
        }
        return true
    }

    override fun onStopJob(params: JobParameters): Boolean = stopBackgroundSync()

    internal fun stopBackgroundSync(): Boolean {
        activeJob?.cancel()
        activeJob = null
        return true
    }

    override fun onDestroy() {
        activeJob?.cancel()
        serviceScope.cancel()
        super.onDestroy()
    }

    companion object {
        private const val TAG = "FeedSyncJobService"
    }
}
