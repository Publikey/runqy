import type { NoEstimateReason } from '$lib/api/types';
import { formatSeconds } from '$lib/utils/format';

/** Why a wait could not be estimated. */
export const noEstimateText: Record<NoEstimateReason, string> = {
	queue_paused: 'the queue is paused',
	no_workers: 'no live worker serves this queue',
	no_duration_data: 'no run time recorded yet for this queue',
	starved: 'higher-priority queues take all the capacity'
};

/** "~40s" or "~40s (25s – 1m 10s)" when the bracket says more than the estimate. */
export function estimateWithRange(wait: number, low: number | null | undefined, high: number | null | undefined): string {
	const mid = `~${formatSeconds(wait)}`;
	if (low === null || low === undefined || high === null || high === undefined) return mid;
	const lo = formatSeconds(low);
	const hi = formatSeconds(high);
	return lo === hi ? mid : `${mid} (${lo} – ${hi})`;
}
