import { base } from '$app/paths';
import { browser } from '$app/environment';
import { markReachable, markUnreachable } from '$lib/stores/live';
import type {
	Queue,
	QueueInfo,
	QueueTimings,
	Task,
	TaskListResponse,
	TaskState,
	Worker,
	ServerInfo,
	RedisInfo,
	DailyStats,
	DatabaseInfo,
	SystemEnvInfo,
	SystemVersionInfo,
	VaultSummary,
	VaultDetail,
	MetricsResponse,
	QueueStatsResponse,
	QueueConfigDetail,
	DeploymentConfig,
	PlaygroundEnqueueResponse,
	AutoscaleStatus,
	AutoscaleProvider,
	AutoscaleInstanceLogs,
	AlertsOverview,
	AlertSettings,
	ControlRequest,
	ControlResult,
	TaskDetail,
	AllTasksResponse,
	ListableTaskState
} from './types';

const BASE_URL = `${base}/api`;

// Custom error class for auth errors
export class AuthError extends Error {
	constructor(message: string) {
		super(message);
		this.name = 'AuthError';
	}
}

async function fetchJson<T>(url: string, options?: RequestInit): Promise<T> {
	let response: Response;
	try {
		response = await fetch(url, {
			...options,
			credentials: 'include',
			headers: {
				'Content-Type': 'application/json',
				...options?.headers
			}
		});
	} catch (e) {
		markUnreachable(); // network error: the server is down or unreachable
		throw e;
	}
	// Any answer from runqy means it is reachable (a 503 "feature disabled" included);
	// 502/504 come from a proxy in front of a server that is down.
	if (response.status === 502 || response.status === 504) markUnreachable();
	else markReachable();

	// Handle 401 Unauthorized - redirect to login
	if (response.status === 401) {
		if (browser) {
			// Trigger a re-check of auth status which will redirect to login
			window.dispatchEvent(new CustomEvent('auth:unauthorized'));
		}
		throw new AuthError('Unauthorized');
	}

	if (!response.ok) {
		const errorText = await response.text();
		throw new Error(errorText || `HTTP ${response.status}`);
	}

	// Handle empty responses (for void returns like pause/resume/delete)
	const text = await response.text();
	if (!text) {
		return {} as T;
	}

	try {
		return JSON.parse(text);
	} catch {
		return {} as T;
	}
}

// Queue API
export async function getQueues(): Promise<{ queues: Queue[] }> {
	return fetchJson(`${BASE_URL}/queues`);
}

export async function getQueueInfo(qname: string): Promise<QueueInfo> {
	const data = await fetchJson<{ current: QueueInfo }>(`${BASE_URL}/queues/${encodeURIComponent(qname)}`);
	return data.current;
}

export async function pauseQueue(qname: string): Promise<void> {
	await fetchJson(`${BASE_URL}/queues/${encodeURIComponent(qname)}:pause`, {
		method: 'POST'
	});
}

export async function resumeQueue(qname: string): Promise<void> {
	await fetchJson(`${BASE_URL}/queues/${encodeURIComponent(qname)}:resume`, {
		method: 'POST'
	});
}

export async function deleteQueue(qname: string, force: boolean = true): Promise<void> {
	const params = force ? '?force=true' : '';
	await fetchJson(`${BASE_URL}/queues/${encodeURIComponent(qname)}${params}`, {
		method: 'DELETE'
	});
}

export async function restoreQueue(qname: string): Promise<void> {
	await fetchJson(`${BASE_URL}/queues/${encodeURIComponent(qname)}:restore`, {
		method: 'POST'
	});
}

// Task API
export async function getTasks(
	qname: string,
	state: TaskState,
	page: number = 1,
	pageSize: number = 20
): Promise<TaskListResponse> {
	// NB: the backend reads `size` (getPageOptions), not `page_size`.
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks?size=${pageSize}&page=${page}`
	);
}

// Fetch a single task directly (any state)
export async function getTask(qname: string, taskId: string): Promise<Task> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/tasks/${encodeURIComponent(taskId)}`
	);
}

export async function getTaskById(qname: string, taskId: string): Promise<Task> {
	// Try each state until we find the task
	const states: TaskState[] = ['active', 'pending', 'scheduled', 'retry', 'archived', 'completed'];
	for (const state of states) {
		try {
			const response = await getTasks(qname, state, 1, 100);
			const task = response.tasks?.find((t) => t.id === taskId);
			if (task) return task;
		} catch {
			// Continue to next state
		}
	}
	throw new Error('Task not found');
}

export async function cancelTask(qname: string, taskId: string): Promise<void> {
	await fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/active_tasks/${encodeURIComponent(taskId)}:cancel`,
		{ method: 'POST' }
	);
}

export async function deleteTask(qname: string, taskId: string, state: TaskState): Promise<void> {
	await fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks/${encodeURIComponent(taskId)}`,
		{ method: 'DELETE' }
	);
}

export async function runTask(qname: string, taskId: string): Promise<void> {
	await fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/scheduled_tasks/${encodeURIComponent(taskId)}:run`,
		{ method: 'POST' }
	);
}

export async function archiveTask(qname: string, taskId: string, state: TaskState): Promise<void> {
	await fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks/${encodeURIComponent(taskId)}:archive`,
		{ method: 'POST' }
	);
}

export async function runAllScheduledTasks(qname: string): Promise<{ run_count: number }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/scheduled_tasks:run_all`,
		{ method: 'POST' }
	);
}

export async function archiveAllTasks(qname: string, state: TaskState): Promise<{ archived_count: number }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks:archive_all`,
		{ method: 'POST' }
	);
}

export async function deleteAllTasks(qname: string, state: TaskState): Promise<{ deleted_count: number }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks:delete_all`,
		{ method: 'DELETE' } // the routes are registered as DELETE (POST got a 405)
	);
}

export async function runAllRetryTasks(qname: string): Promise<{ run_count: number }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/retry_tasks:run_all`,
		{ method: 'POST' }
	);
}

export async function runAllArchivedTasks(qname: string): Promise<{ run_count: number }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/archived_tasks:run_all`,
		{ method: 'POST' }
	);
}

// Worker API
export async function getWorkers(): Promise<{ workers: Worker[] }> {
	return fetchJson(`${BASE_URL}/workers`);
}

export async function getWorkerLogs(workerId: string, n: number = 200): Promise<{ lines: string[]; count: number }> {
	return fetchJson(`${BASE_URL}/workers/${encodeURIComponent(workerId)}/logs?n=${n}`);
}

// Server API
export async function getServers(): Promise<{ servers: ServerInfo[] }> {
	return fetchJson(`${BASE_URL}/servers`);
}

// Redis API
export async function getRedisInfo(): Promise<RedisInfo> {
	return fetchJson(`${BASE_URL}/redis_info`);
}

// Database API
export async function getDatabaseInfo(): Promise<DatabaseInfo> {
	return fetchJson(`${BASE_URL}/database_info`);
}

// System environment variables (read-only, secrets masked)
export async function getSystemEnv(): Promise<SystemEnvInfo> {
	return fetchJson(`${BASE_URL}/system/env`);
}

// Build of the running runqy server
export async function getSystemVersion(): Promise<SystemVersionInfo> {
	return fetchJson(`${BASE_URL}/system/version`);
}

// Stats API
export async function getDailyStats(qname: string, days: number = 7): Promise<{ stats: DailyStats[] }> {
	return fetchJson(`${BASE_URL}/queue_stats?qname=${encodeURIComponent(qname)}&days=${days}`);
}

export async function getQueueStats(): Promise<QueueStatsResponse> {
	// Backend returns 90 days of stats for all queues (hardcoded)
	return fetchJson(`${BASE_URL}/queue_stats`);
}

// Metrics API (Prometheus data)
export interface MetricsOptions {
	duration?: number; // duration in seconds
	endTime?: number; // Unix timestamp
	queues?: string[]; // filter by queue names
}

export async function getMetrics(options: MetricsOptions = {}): Promise<MetricsResponse> {
	const params = new URLSearchParams();
	if (options.duration) {
		params.set('duration', options.duration.toString());
	}
	if (options.endTime) {
		params.set('endtime', options.endTime.toString());
	}
	if (options.queues && options.queues.length > 0) {
		params.set('queues', options.queues.join(','));
	}
	const queryString = params.toString();
	const url = queryString ? `${BASE_URL}/metrics?${queryString}` : `${BASE_URL}/metrics`;
	return fetchJson(url);
}

// Batch operations
export async function batchDeleteTasks(
	qname: string,
	taskIds: string[],
	state: TaskState
): Promise<{ deleted_count: number; failed: string[] }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks:batch_delete`,
		{
			method: 'POST',
			body: JSON.stringify({ task_ids: taskIds })
		}
	);
}

export async function batchArchiveTasks(
	qname: string,
	taskIds: string[],
	state: TaskState
): Promise<{ archived_count: number; failed: string[] }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/${state}_tasks:batch_archive`,
		{
			method: 'POST',
			body: JSON.stringify({ task_ids: taskIds })
		}
	);
}

export async function batchRunTasks(
	qname: string,
	taskIds: string[]
): Promise<{ run_count: number; failed: string[] }> {
	return fetchJson(
		`${BASE_URL}/queues/${encodeURIComponent(qname)}/scheduled_tasks:batch_run`,
		{
			method: 'POST',
			body: JSON.stringify({ task_ids: taskIds })
		}
	);
}

// Vault API
export async function getVaults(): Promise<{ vaults: VaultSummary[]; count: number }> {
	return fetchJson(`${BASE_URL}/vaults`);
}

export async function getVault(name: string): Promise<VaultDetail> {
	return fetchJson(`${BASE_URL}/vaults/${encodeURIComponent(name)}`);
}

export async function createVault(
	name: string,
	description?: string
): Promise<{ message: string; vault: { name: string; description: string } }> {
	return fetchJson(`${BASE_URL}/vaults`, {
		method: 'POST',
		body: JSON.stringify({ name, description: description || '' })
	});
}

export async function deleteVault(name: string): Promise<{ message: string }> {
	return fetchJson(`${BASE_URL}/vaults/${encodeURIComponent(name)}`, {
		method: 'DELETE'
	});
}

export async function setVaultEntry(
	vaultName: string,
	key: string,
	value: string,
	isSecret: boolean = true
): Promise<{ message: string }> {
	return fetchJson(`${BASE_URL}/vaults/${encodeURIComponent(vaultName)}/entries`, {
		method: 'POST',
		body: JSON.stringify({ key, value, is_secret: isSecret })
	});
}

export async function deleteVaultEntry(
	vaultName: string,
	key: string
): Promise<{ message: string }> {
	return fetchJson(
		`${BASE_URL}/vaults/${encodeURIComponent(vaultName)}/entries/${encodeURIComponent(key)}`,
		{ method: 'DELETE' }
	);
}

// Queue Config API
export async function getQueueConfigs(): Promise<{ queues: QueueConfigDetail[]; count: number }> {
	return fetchJson(`${BASE_URL}/queue_configs`);
}

export async function getQueueConfig(name: string): Promise<QueueConfigDetail> {
	return fetchJson(`${BASE_URL}/queue_configs/${encodeURIComponent(name)}`);
}

export async function createQueueConfig(
	name: string,
	priority: number,
	deployment?: DeploymentConfig,
	force?: boolean
): Promise<{ message: string; queue: QueueConfigDetail }> {
	const params = force ? '?force=true' : '';
	return fetchJson(`${BASE_URL}/queue_configs${params}`, {
		method: 'POST',
		body: JSON.stringify({ name, priority, deployment })
	});
}

export async function updateQueueConfig(
	name: string,
	priority: number,
	deployment?: DeploymentConfig
): Promise<{ message: string; queue: QueueConfigDetail }> {
	return fetchJson(`${BASE_URL}/queue_configs/${encodeURIComponent(name)}`, {
		method: 'PUT',
		body: JSON.stringify({ priority, deployment })
	});
}

export async function deleteQueueConfig(name: string): Promise<{ message: string }> {
	return fetchJson(`${BASE_URL}/queue_configs/${encodeURIComponent(name)}`, {
		method: 'DELETE'
	});
}

export async function restoreQueueConfig(name: string): Promise<{ message: string }> {
	return fetchJson(`${BASE_URL}/queue_configs/${encodeURIComponent(name)}:restore`, {
		method: 'POST'
	});
}

// Autoscale API
export async function getAutoscaleStatus(): Promise<AutoscaleStatus> {
	return fetchJson(`${BASE_URL}/autoscale/status`);
}

export async function protectInstance(id: string): Promise<void> {
	await fetchJson(`${BASE_URL}/autoscale/instances/${encodeURIComponent(id)}/protect`, {
		method: 'POST'
	});
}

export async function unprotectInstance(id: string): Promise<void> {
	await fetchJson(`${BASE_URL}/autoscale/instances/${encodeURIComponent(id)}/unprotect`, {
		method: 'POST'
	});
}

export async function resumeAutoscaleQueue(queue: string): Promise<void> {
	await fetchJson(`${BASE_URL}/autoscale/queues/${encodeURIComponent(queue)}/resume`, {
		method: 'POST'
	});
}

export async function getAutoscaleInstanceLogs(id: string): Promise<AutoscaleInstanceLogs> {
	return fetchJson(`${BASE_URL}/autoscale/instances/${encodeURIComponent(id)}/logs`);
}

export async function getAutoscaleProviderTypes(): Promise<{ types: string[] }> {
	return fetchJson(`${BASE_URL}/autoscale/provider-types`);
}

export async function getAutoscaleProviders(): Promise<{ providers: AutoscaleProvider[]; count: number }> {
	return fetchJson(`${BASE_URL}/autoscale/providers`);
}

export async function getAutoscaleProvider(name: string): Promise<AutoscaleProvider> {
	return fetchJson(`${BASE_URL}/autoscale/providers/${encodeURIComponent(name)}`);
}

export async function createAutoscaleProvider(body: {
	name: string;
	provider_type: string;
	config: Record<string, unknown>;
	enabled?: boolean;
}): Promise<AutoscaleProvider> {
	return fetchJson(`${BASE_URL}/autoscale/providers`, {
		method: 'POST',
		body: JSON.stringify(body)
	});
}

export async function updateAutoscaleProvider(
	name: string,
	body: {
		provider_type: string;
		config: Record<string, unknown>;
		enabled: boolean;
	}
): Promise<AutoscaleProvider> {
	return fetchJson(`${BASE_URL}/autoscale/providers/${encodeURIComponent(name)}`, {
		method: 'PUT',
		body: JSON.stringify(body)
	});
}

export async function deleteAutoscaleProvider(name: string): Promise<void> {
	await fetchJson(`${BASE_URL}/autoscale/providers/${encodeURIComponent(name)}`, {
		method: 'DELETE'
	});
}

// Playground API
export async function playgroundEnqueue(
	queue: string,
	payload: unknown,
	count: number = 1,
	timeout: number = 0
): Promise<PlaygroundEnqueueResponse> {
	return fetchJson(`${BASE_URL}/playground/enqueue`, {
		method: 'POST',
		body: JSON.stringify({ queue, payload, count, timeout })
	});
}

// Alerting API
export async function getAlertsOverview(history: number = 50): Promise<AlertsOverview> {
	return fetchJson(`${BASE_URL}/alerts?history=${history}`);
}

export async function getAlertSettings(): Promise<{ settings: AlertSettings }> {
	return fetchJson(`${BASE_URL}/alerts/settings`);
}

export async function saveAlertSettings(settings: AlertSettings): Promise<{ message: string; settings: AlertSettings }> {
	return fetchJson(`${BASE_URL}/alerts/settings`, { method: 'PUT', body: JSON.stringify(settings) });
}

// Sends a test email with the given (possibly unsaved) settings, or the saved ones.
export async function sendTestAlert(settings?: AlertSettings): Promise<{ message: string }> {
	return fetchJson(`${BASE_URL}/alerts/test`, {
		method: 'POST',
		body: settings ? JSON.stringify(settings) : undefined
	});
}

// Worker control channel: fire-and-forget command; the outcome shows in the worker's
// last_command once its next heartbeat lands.
export async function sendControl(req: ControlRequest): Promise<ControlResult> {
	return fetchJson(`${BASE_URL}/control`, { method: 'POST', body: JSON.stringify(req) });
}

// Cross-queue task lookup: resolves the task's queue on the server (reverse lookup, then a
// scan of the queues). Throws TaskNotFoundError on 404 (deleted or expired after its TTL).
export class TaskNotFoundError extends Error {
	constructor(id: string) {
		super(`Task ${id} not found`);
		this.name = 'TaskNotFoundError';
	}
}

// Recent wait / run times, estimated wait of a new task and accuracy of the estimates,
// per sub-queue. `queue` limits it to a parent queue or one sub-queue.
export async function getQueueTimings(queue?: string): Promise<QueueTimings[]> {
	const qs = queue ? `?queue=${encodeURIComponent(queue)}` : '';
	const data = await fetchJson<{ queues: QueueTimings[] }>(`${BASE_URL}/queue_timings${qs}`);
	return data.queues ?? [];
}

export async function getTaskAnyQueue(taskId: string): Promise<TaskDetail> {
	try {
		return await fetchJson<TaskDetail>(`${BASE_URL}/tasks/${encodeURIComponent(taskId)}`);
	} catch (e) {
		if (e instanceof Error && e.message.includes('task not found')) throw new TaskNotFoundError(taskId);
		throw e;
	}
}

// Tasks of one state across all queues (or one exact queue), merged and paginated server-side.
export async function listAllTasks(opts: {
	state: ListableTaskState;
	queue?: string;
	page?: number;
	size?: number;
}): Promise<AllTasksResponse> {
	const params = new URLSearchParams({
		state: opts.state,
		page: String(opts.page ?? 1),
		size: String(opts.size ?? 20)
	});
	if (opts.queue) params.set('queue', opts.queue);
	return fetchJson(`${BASE_URL}/tasks?${params}`);
}
