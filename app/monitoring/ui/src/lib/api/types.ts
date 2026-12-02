// Queue types - matches actual API response
export interface Queue {
	queue: string;
	paused: boolean;
	size?: number;
	active: number;
	pending: number;
	scheduled: number;
	retry: number;
	archived: number;
	completed: number;
	processed?: number;
	failed?: number;
	latency_msec?: number;
	memory_usage: number;
}

export interface QueueInfo {
	queue: string;
	paused: boolean;
	size: number;
	groups: number;
	latency_msec: number;
	display_latency: string;
	memory_usage_bytes: number;
	active: number;
	pending: number;
	scheduled: number;
	retry: number;
	archived: number;
	completed: number;
}

// Task types
export interface Task {
	id: string;
	type: string;
	payload: string;
	queue: string;
	state: TaskState;
	max_retry: number;
	retried: number;
	error_message: string;
	last_failed_at: string;
	timeout_seconds: number;
	deadline: string;
	group: string;
	next_process_at: string;
	is_orphaned: boolean;
	retention_minutes: number;
	completed_at: string;
	result: string;
}

export type TaskState = 'active' | 'pending' | 'scheduled' | 'retry' | 'archived' | 'completed' | 'aggregating';

export interface TaskListResponse {
	tasks: Task[];
	stats: {
		total: number;
	};
}

// Worker types - matches actual API response
export interface Worker {
	worker_id: string;
	started_at: number;  // Unix timestamp
	last_beat: number;   // Unix timestamp
	concurrency: number;
	queues: string;      // JSON {"queue":priority}; legacy workers: "map[queue1:5 queue2:5]" (see parseWorkerQueues)
	status: string;
	is_stale: boolean;
	healthy?: boolean; // false: process down or degraded, the worker takes no task
	metrics?: WorkerMetrics;
	instance_id?: string;
	version?: string;
	control_actions?: string[]; // absent: worker predates the control channel
	held?: string[]; // parent queues not taking new tasks (drain, code update)
	last_command?: WorkerLastCommand;
}

export type ControlAction = 'drain' | 'resume' | 'code_update' | 'worker_update' | 'config_reload';

export interface WorkerLastCommand {
	id: string;
	action: ControlAction;
	state: 'running' | 'done' | 'failed';
	message?: string;
	at: number;
}

export interface ControlRequest {
	action: ControlAction;
	target?: string; // worker id or queue name; empty = all workers
	version?: string; // worker_update
	timeout?: string;
}

export interface ControlResult {
	id: string;
	action: ControlAction;
	channel: string;
	target: string;
	receivers: number;
}

export interface WorkerMetrics {
	cpu_percent: number;
	memory_used_bytes: number;
	memory_total_bytes: number;
	gpus?: GPUMetrics[];
	collected_at: number;
}

export interface GPUMetrics {
	index: number;
	name: string;
	utilization_percent: number;
	memory_used_mb: number;
	memory_total_mb: number;
	temperature_c: number;
}

export interface LogLine {
	ts: number;
	src: string; // "stderr" or "stdout"
	text: string;
	seq: number;
}

export interface ActiveWorker {
	task_id: string;
	task_type: string;
	task_payload: string;
	queue: string;
	started: string;
	deadline: string;
}

// Server types - matches actual API response
export interface ServerInfo {
	id: string;
	host: string;
	pid: number;
	concurrency: number;
	queues: Record<string, number>;
	strict_priority: boolean;
	status: string;
	started: string;
	active_workers: ActiveWorker[];
}

// Redis types
export interface RedisInfo {
	address: string;
	info: RedisInfoDetails;
	raw_info: string;
	cluster: RedisClusterInfo | null;
}

export interface RedisInfoDetails {
	version: string;
	uptime_in_days: string;
	connected_clients: string;
	used_memory_human: string;
	used_memory_peak_human: string;
	cluster_enabled: string;
}

export interface RedisClusterInfo {
	cluster_state: string;
	cluster_slots_assigned: string;
	cluster_slots_ok: string;
	cluster_known_nodes: string;
	cluster_size: string;
}

// Stats types
export interface DailyStats {
	date: string;
	processed: number;
	failed: number;
}

// Database types
export interface DatabaseInfo {
	type: string;
	connected: boolean;
	host?: string;
	database?: string;
	stats?: DatabaseStats;
}

export interface DatabaseStats {
	open_connections: number;
	in_use: number;
	idle: number;
}

export interface EnvVar {
	name: string;
	value: string;
}

export interface SystemEnvInfo {
	vars: EnvVar[];
}

export interface SystemVersionInfo {
	version: string;
	commit?: string;
	build_date?: string;
}

// Metrics types (Prometheus data)
export interface PrometheusResult {
	status: string;
	data: {
		resultType: string;
		result: PrometheusMetric[];
	};
}

export interface PrometheusMetric {
	metric: Record<string, string>;
	values: [number, string][]; // [timestamp, value]
}

export interface MetricsResponse {
	queue_size?: PrometheusResult;
	queue_latency_seconds?: PrometheusResult;
	queue_memory_usage_approx_bytes?: PrometheusResult;
	tasks_processed_per_second?: PrometheusResult;
	tasks_failed_per_second?: PrometheusResult;
	error_rate?: PrometheusResult;
	pending_tasks_by_queue?: PrometheusResult;
	retry_tasks_by_queue?: PrometheusResult;
	archived_tasks_by_queue?: PrometheusResult;
}

export interface QueueStatsResponse {
	stats: { [queueName: string]: DailyStats[] };
}

// API response wrappers
export interface ApiResponse<T> {
	data?: T;
	error?: string;
}

export interface PagedResponse<T> {
	items: T[];
	page_size: number;
	page: number;
}

// Vault types
export interface VaultSummary {
	name: string;
	description: string;
	entry_count: number;
}

export interface VaultEntryView {
	key: string;
	value: string; // Masked if is_secret is true
	is_secret: boolean;
	created_at: string;
	updated_at: string;
}

export interface VaultDetail {
	name: string;
	description: string;
	entries: VaultEntryView[];
	created_at: string;
	updated_at: string;
}

// Queue config types
export interface QueueConfigSummary {
	name: string;
	priority: number;
}

export interface QueueLimitsConfig {
	max_retry?: number;
	ttl_completed?: string;
	ttl_archived?: string;
	pending_timeout?: string;
	active_timeout?: string;
}

export interface DeploymentConfig {
	git_url: string;
	branch: string;
	code_path?: string;
	startup_cmd: string;
	mode?: string;
	startup_timeout_secs: number;
	redis_storage?: boolean;
	vaults?: string[];
	git_token?: string;
	limits?: QueueLimitsConfig;
	autoscale?: AutoscaleConfig;
	alerts?: QueueAlertsConfig;
}

// Autoscaling types
export type AutoscaleInstanceStatus =
	| 'provisioning'
	| 'running'
	| 'draining'
	| 'destroying'
	| 'terminated'
	| 'failed';

export interface AutoscaleInstance {
	instance_id: string;
	provider: string;
	queue: string;
	status: AutoscaleInstanceStatus | string;
	worker_id: string;
	protected: boolean;
	price_per_hour: number; // price actually rented when the provider reports it
	cost_accumulated: number;
	gpu?: string; // GPU model actually rented
	provider_instance_id?: string; // provider's own id (empty when renting failed)
	reason?: string; // why the instance was torn down
	error?: string; // provider error when the machine could not be rented
	created_at: string;
	last_job_at?: string;
	updated_at: string;
}

export interface AutoscalePause {
	queue: string; // parent queue
	kind: 'provision' | 'boot' | 'host' | string;
	failures: number;
	until: string;
	cause: string;
	suspended?: boolean; // max_boot_failures reached: stopped for a day unless resumed
}

export interface AutoscaleStatus {
	instances: AutoscaleInstance[];
	count: number;
	total_cost: number;
	pauses?: AutoscalePause[]; // provisioning on hold after repeated failures
}

export interface AutoscaleInstanceLogs {
	instance_id: string;
	logs: string;
	source: 'live' | 'saved';
	fetched_at?: string;
	error?: string; // why the capture failed (saved logs)
}

export interface AutoscaleProvider {
	name: string;
	provider_type: string;
	config: Record<string, unknown>;
	enabled: boolean;
	created_at: string;
	updated_at: string;
}

export type ScaleTriggerType = 'no_workers' | 'queue_depth' | 'latency' | 'estimated_wait' | 'schedule' | 'idle';

export interface ScaleTrigger {
	trigger: ScaleTriggerType;
	threshold?: number;
	cron?: string;
	workers?: number;
	duration?: string; // schedule scale_up: how long to hold the target
	timeout?: string;
	max_latency?: string; // latency: oldest pending job age that triggers a scale-up
	max_wait?: string; // estimated_wait: estimated wait of a new task that triggers a scale-up
	sub_queues?: string[]; // no_workers / queue_depth / latency / estimated_wait / idle: only watch these sub-queues (short names)
}

export interface AutoscaleInstanceSpec {
	gpu?: string;
	image?: string;
	disk_gb?: number;
	max_price_per_hour?: number;
	min_ram_gb?: number; // system RAM
	min_vcpu?: number;
	min_download_mbps?: number; // advertised download speed (Vast.ai), overrides the provider's
}

export interface AutoscaleConfig {
	enabled: boolean;
	provider: string;
	min_workers: number;
	max_workers: number;
	poll_interval: string;
	boot_timeout?: string;
	max_boot_failures?: number; // instances in a row that never became ready before provisioning is suspended (default 5)
	scale_up: ScaleTrigger[];
	scale_down: ScaleTrigger[];
	instance: AutoscaleInstanceSpec;
}

export interface FieldSchema {
	name: string;
	type: string[];
	required?: boolean;
	default?: unknown;
	description?: string;
}

export interface QueueConfigDetail {
	name: string;
	priority: number;
	deployment?: DeploymentConfig;
	input?: FieldSchema[];
	output?: FieldSchema[];
	created_at: number;
	updated_at: number;
}

// Playground types
export interface PlaygroundEnqueueResponse {
	tasks: { id: string; queue: string }[];
	count: number;
}

// ---- Alerting ----

export type AlertRuleType = 'no_workers' | 'latency' | 'estimated_wait' | 'pending' | 'worker_unhealthy' | 'autoscale_failure';

export interface AlertRule {
	type: AlertRuleType;
	for?: string; // condition must hold this long before firing
	resolve_after?: string; // condition must stay clear this long before resolving (default 5m)
	max_latency?: string; // latency
	max_wait?: string; // estimated_wait
	threshold?: number; // pending
	when_idle?: boolean; // no_workers: also fire when nothing is pending
	disabled?: boolean; // queue override: turn this rule type off
	sub_queues?: string[]; // queue override, no_workers / latency / pending: only watch these sub-queues (short names)
}

export interface QueueAlertsConfig {
	disabled?: boolean; // mute every alert for this queue
	rules?: AlertRule[];
}

export interface AlertSettings {
	enabled: boolean;
	provider: 'smtp' | 'sendgrid';
	from: string;
	recipients: string[];
	smtp?: {
		host: string;
		port?: number;
		username?: string;
		password?: string; // literal (masked when read), vault://vault/key, or empty for RUNQY_SMTP_PASSWORD
		tls?: 'starttls' | 'tls' | 'none' | '';
	};
	sendgrid?: {
		api_key?: string; // literal (masked when read), vault://vault/key, or empty for RUNQY_SENDGRID_API_KEY
	};
	rules?: AlertRule[];
	repeat_interval?: string;
	send_resolved?: boolean;
}

export interface ActiveAlert {
	queue: string;
	rule: AlertRuleType;
	firing: boolean;
	since: string;
	fired_at?: string;
	message: string;
}

export interface AlertHistoryEntry {
	time: string;
	queue: string;
	rule: AlertRuleType;
	status: 'firing' | 'resolved' | 'repeat' | 'event';
	message: string;
}

export interface AlertsOverview {
	enabled: boolean;
	active: ActiveAlert[];
	history: AlertHistoryEntry[];
	status: {
		last_eval?: string;
		last_sent?: string;
		last_error?: string;
		last_error_at?: string;
	};
}

// ---- Cross-queue tasks (Tasks page, live task page) ----

/** Task states listable across queues (GET /api/tasks). */
export type ListableTaskState = 'active' | 'pending' | 'scheduled' | 'retry' | 'archived' | 'completed';

/**
 * When a task went through each step and how long it spent there. Timestamps are RFC3339,
 * durations seconds; a value nobody recorded is absent. While the task is not finished,
 * the duration of its current step and the total are measured up to the request.
 */
export interface TaskTimings {
	enqueued_at?: string;
	/** Differs from started_at only after a retry. */
	first_started_at?: string;
	started_at?: string;
	finished_at?: string;
	/** Waiting for a worker, all attempts together. */
	pending_seconds?: number;
	/** Running, all attempts together. */
	run_seconds?: number;
	last_run_seconds?: number;
	/** enqueued_at to finished_at (or to now). */
	total_seconds?: number;
	/** Wait the server estimated when the task was enqueued. */
	estimated_wait_seconds?: number;
	/** Worker that ran the latest attempt (or is running it). */
	worker?: string;
	/** Attempts that ended, oldest first (first 20; single task only). */
	attempts?: TaskAttempt[];
	attempts_count?: number;
	/** Set on a task cancelled before it ran (it is archived): who cancelled it, and when. */
	cancelled_by?: 'client' | 'admin';
	cancelled_at?: string;
}

export interface TaskAttempt {
	started_at?: string;
	run_seconds: number;
	worker?: string;
	outcome: 'completed' | 'retry' | 'failed' | 'pending_timeout' | 'lease_expired' | string;
	error?: string;
}

export type NoEstimateReason = 'queue_paused' | 'no_workers' | 'no_duration_data' | 'starved';

/** Recent samples of a duration, seconds. */
export interface TimingDist {
	samples: number;
	mean_seconds: number;
	p50_seconds: number;
	p95_seconds: number;
}

/** GET /api/queue_timings: what one sub-queue's recent tasks went through. */
export interface QueueTimings {
	queue: string;
	wait?: TimingDist;
	run?: TimingDist;
	/** Estimated minus actual waits of tasks estimated at enqueue. */
	estimate_accuracy?: {
		samples: number;
		mean_error_seconds: number;
		mean_abs_error_seconds: number;
		median_abs_error_seconds: number;
	};
	arrivals_per_minute: number;
	/** Estimated wait of a task enqueued now. */
	estimated_wait_seconds: number | null;
	estimated_wait_low_seconds: number | null;
	estimated_wait_high_seconds: number | null;
	estimated_wait_reason?: NoEstimateReason;
	assumption?: 'scale_up';
}

/**
 * Where a pending task stands. Only `position` and `queue_pending` are exact; the
 * `estimated_*` fields are null when the server cannot estimate (see `reason`).
 */
export interface QueuePosition {
	/** Exact position in the task's sub-queue (1 = next one). */
	position: number;
	queue_pending: number;
	/** Estimated tasks picked before this one, counting the other queues its workers serve. */
	estimated_tasks_ahead: number | null;
	estimated_wait_seconds: number | null;
	/** Bracket: median run times and no new task / 90th percentile run times. */
	estimated_wait_low_seconds: number | null;
	estimated_wait_high_seconds: number | null;
	estimated_run_seconds: number | null;
	estimated_total_seconds: number | null;
	estimated_start_at: string | null;
	estimated_completion_at: string | null;
	workers: number;
	slots: number;
	/** No worker yet: the estimate counts on the machine the autoscaler is bringing up. */
	assumption?: 'scale_up';
	reason?: NoEstimateReason;
}

/** A task as returned by GET /api/tasks and GET /api/tasks/{id}: the per-queue task detail plus its queue. */
export interface TaskDetail extends Task {
	/** RFC3339; set while pending when the task hash records it. */
	pending_since?: string;
	/** Seconds the task has left to be retained (completed only, from the retention). */
	ttl_seconds?: number;
	/** Remaining lifetime of the task hash in Redis, seconds (absent: no expiry). */
	key_ttl_seconds?: number;
	/** Lifecycle limits stamped on the task at enqueue, seconds. */
	limits?: Partial<Record<'ttl_completed' | 'ttl_archived' | 'pending_timeout' | 'active_timeout', number>>;
	/** Only when the task is active and its worker reports it (asynq-native servers). */
	worker?: { id: string; started: string; deadline?: string };
	timings?: TaskTimings;
	/** Only on GET /api/tasks/{id}, while the task is pending. */
	queue_position?: QueuePosition;
}

export interface AllTasksResponse {
	tasks: TaskDetail[];
	/** Number of tasks in this state over the queues (from queue stats). */
	total: number;
	page: number;
	size: number;
}
