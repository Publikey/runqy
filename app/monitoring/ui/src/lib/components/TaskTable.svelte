<script lang="ts">
	import type { Task, TaskState, TaskTimings } from '$lib/api/types';
	import { base } from '$app/paths';
	import { formatRelativeTime, formatSeconds, truncateId } from '$lib/utils/format';
	import { Search, Copy, X, Play, Archive, Trash2, Inbox, ChevronRight } from '@lucide/svelte';
	import { Badge, IconButton, EmptyState, Shimmer, KeyValue } from '$lib/components/ui';
	import JsonViewer from './JsonViewer.svelte';

	interface Props {
		tasks?: Task[];
		taskState: TaskState;
		loading?: boolean;
		selectedIds?: Set<string>;
		onselect?: (detail: { id: string; selected: boolean }) => void;
		onselectall?: (detail: { selected: boolean }) => void;
		onaction?: (detail: { action: string; taskId: string }) => void;
		/** Queue column linking to the queue page (cross-queue lists). */
		showQueue?: boolean;
		/** Row checkboxes for bulk actions. */
		selectable?: boolean;
	}

	let {
		tasks = [],
		taskState,
		loading = false,
		selectedIds = new Set(),
		onselect,
		onselectall,
		onaction,
		showQueue = false,
		selectable = true
	}: Props = $props();

	let expandedId = $state<string | null>(null);
	let searchQuery = $state('');

	let filteredTasks = $derived(tasks.filter((task) => {
		if (!searchQuery) return true;
		const query = searchQuery.toLowerCase();
		return (
			(task.id || '').toLowerCase().includes(query) ||
			(task.type || '').toLowerCase().includes(query) ||
			(task.payload || '').toLowerCase().includes(query)
		);
	}));

	let allSelected = $derived(filteredTasks.length > 0 && filteredTasks.every((t) => selectedIds.has(t.id)));
	let someSelected = $derived(filteredTasks.some((t) => selectedIds.has(t.id)));

	// Determine which actions are available based on taskState
	let canCancel = $derived(taskState === 'active');
	let canRun = $derived(taskState === 'scheduled' || taskState === 'retry' || taskState === 'archived');
	let canArchive = $derived(taskState === 'pending' || taskState === 'scheduled' || taskState === 'retry');
	let canDelete = $derived(taskState !== 'active');

	// Timings come with the cross-queue list only: the column shows when a task has some.
	const timingsOf = (task: Task): TaskTimings | undefined => (task as Task & { timings?: TaskTimings }).timings;
	let showTimings = $derived(tasks.some((t) => timingsOf(t)));

	/** Waited / ran / total, whichever the task has reached. */
	function timingParts(task: Task): { label: string; value: string }[] {
		const t = timingsOf(task);
		if (!t) return [];
		const parts: { label: string; value: string }[] = [];
		if (t.pending_seconds !== undefined) parts.push({ label: 'waited', value: formatSeconds(t.pending_seconds) });
		if (t.run_seconds !== undefined) parts.push({ label: 'ran', value: formatSeconds(t.run_seconds) });
		// The per-queue lists do not repeat the state on each task: the table's state is theirs.
		if (t.total_seconds !== undefined && (taskState === 'completed' || taskState === 'archived')) {
			parts.push({ label: 'total', value: formatSeconds(t.total_seconds) });
		}
		return parts;
	}

	// Columns: [checkbox], id, type, [queue], [timings], state-specific ones, actions.
	let colCount = $derived(
		3 +
			(selectable ? 1 : 0) +
			(showQueue ? 1 : 0) +
			(showTimings ? 1 : 0) +
			(taskState === 'retry' || taskState === 'archived' ? 1 : 0) +
			(taskState === 'scheduled' || taskState === 'retry' ? 1 : 0) +
			(taskState === 'completed' ? 1 : 0) +
			(taskState === 'archived' ? 1 : 0)
	);

	function toggleExpand(taskId: string) {
		expandedId = expandedId === taskId ? null : taskId;
	}

	function handleSelectAll(e: Event) {
		const checked = (e.target as HTMLInputElement).checked;
		onselectall?.({ selected: checked });
	}

	function handleSelect(taskId: string, e: Event) {
		const checked = (e.target as HTMLInputElement).checked;
		onselect?.({ id: taskId, selected: checked });
	}

	function handleAction(action: string, taskId: string) {
		onaction?.({ action, taskId });
	}

	async function copyTaskId(taskId: string) {
		try {
			await navigator.clipboard.writeText(taskId);
		} catch (err) {
			console.error('Failed to copy:', err);
		}
	}
</script>

<div>
	<!-- Search -->
	<div class="flex items-center gap-3 px-4 md:px-5 py-3 border-b border-line-subtle">
		<div class="relative flex-1 min-w-0">
			<Search
				size={16}
				strokeWidth={1.75}
				class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-fg-subtle"
			/>
			<input
				type="text"
				bind:value={searchQuery}
				placeholder="Search by ID, type, or payload..."
				aria-label="Search tasks"
				class="input pl-9 w-full"
			/>
		</div>
		<span class="shrink-0 text-ui text-fg-subtle tabular-nums">
			{filteredTasks.length} task{filteredTasks.length !== 1 ? 's' : ''}
		</span>
	</div>

	<!-- Table -->
	<div class="table-container">
		<table class="rq-table rq-table-fluid">
			<thead>
				<tr>
					{#if selectable}
						<th class="w-10">
							<input
								type="checkbox"
								class="checkbox"
								aria-label="Select all tasks"
								checked={allSelected}
								indeterminate={someSelected && !allSelected}
								onchange={handleSelectAll}
							/>
						</th>
					{/if}
					<th>Task ID</th>
					<th class="hidden md:table-cell">Type</th>
					{#if showQueue}
						<th class="hidden md:table-cell">Queue</th>
					{/if}
					{#if showTimings}
						<th class="hidden sm:table-cell">Timing</th>
					{/if}
					{#if taskState === 'retry' || taskState === 'archived'}
						<th class="text-right">Retries</th>
					{/if}
					{#if taskState === 'scheduled' || taskState === 'retry'}
						<th>Next Run</th>
					{/if}
					{#if taskState === 'completed'}
						<th>Completed</th>
					{/if}
					{#if taskState === 'archived'}
						<th>Last Error</th>
					{/if}
					<th class="w-24 text-right"><span class="sr-only">Actions</span></th>
				</tr>
			</thead>
			<tbody>
				{#if loading}
					{#each Array(5) as _, i (i)}
						<tr>
							<td colspan={colCount}>
								<Shimmer class="h-4 w-full" />
							</td>
						</tr>
					{/each}
				{:else if filteredTasks.length === 0}
					<tr>
						<td colspan={colCount} class="p-0">
							<EmptyState
								icon={Inbox}
								title={searchQuery ? 'No tasks match your search' : 'No tasks in this state'}
								compact
							/>
						</td>
					</tr>
				{:else}
					{#each filteredTasks as task, i (task.id || `_idx_${i}`)}
						<tr class="task-row">
							{#if selectable}
								<td>
									<input
										type="checkbox"
										class="checkbox"
										aria-label="Select task {task.id}"
										checked={selectedIds.has(task.id)}
										onchange={(e) => handleSelect(task.id, e)}
									/>
								</td>
							{/if}
							<td>
								<div class="flex items-center gap-1">
									<button
										type="button"
										class="rq-btn rq-btn-icon rq-btn-sm rq-btn-v-ghost"
										onclick={() => toggleExpand(task.id)}
										aria-label={expandedId === task.id ? 'Hide details' : 'Show details'}
										aria-expanded={expandedId === task.id}
									>
										<ChevronRight
											size={14}
											strokeWidth={1.75}
											class="transition-transform duration-150 {expandedId === task.id ? 'rotate-90' : ''}"
										/>
									</button>
									<a
										href="{base}/tasks/{encodeURIComponent(task.id)}"
										class="font-mono text-ui text-primary-400 hover:text-primary-300 transition-colors"
										title="Open task {task.id}"
									>
										{truncateId(task.id, 16)}
									</a>
									<span class="hidden md:inline-flex">
										<IconButton icon={Copy} label="Copy ID" onclick={() => copyTaskId(task.id)} />
									</span>
								</div>
								<!-- Mobile: queue (or type) under the id instead of their own columns. -->
								<div class="md:hidden pl-8 text-xs text-fg-subtle truncate max-w-[14rem]">
									{showQueue ? task.queue : task.type}
								</div>
							</td>
							<td class="hidden md:table-cell">
								<Badge tone="outline" class="font-mono">{task.type}</Badge>
							</td>
							{#if showQueue}
								<td class="hidden md:table-cell">
									<a
										href="{base}/queues/{encodeURIComponent(task.queue)}"
										class="text-fg-muted hover:text-fg transition-colors"
									>
										{task.queue}
									</a>
								</td>
							{/if}
							{#if showTimings}
								<td class="hidden sm:table-cell text-fg-muted tabular-nums whitespace-nowrap">
									{#each timingParts(task) as part, i (part.label)}
										{#if i > 0}<span class="mx-1.5 text-fg-faint">·</span>{/if}<span class="text-fg-subtle">{part.label}</span> {part.value}
									{:else}
										-
									{/each}
								</td>
							{/if}
							{#if taskState === 'retry' || taskState === 'archived'}
								<td class="text-right tabular-nums text-fg-muted">
									{task.retried}/{task.max_retry}
								</td>
							{/if}
							{#if taskState === 'scheduled' || taskState === 'retry'}
								<td class="text-fg-muted">
									{formatRelativeTime(task.next_process_at)}
								</td>
							{/if}
							{#if taskState === 'completed'}
								<td class="text-fg-muted">
									{task.completed_at ? formatRelativeTime(task.completed_at) : '-'}
								</td>
							{/if}
							{#if taskState === 'archived'}
								<td class="text-error-300 max-w-[200px] truncate" title={task.error_message}>
									{task.error_message || '-'}
								</td>
							{/if}
							<td>
								<div class="flex items-center justify-end gap-1">
									{#if canCancel}
										<IconButton icon={X} label="Cancel" onclick={() => handleAction('cancel', task.id)} />
									{/if}
									{#if canRun}
										<IconButton
											icon={Play}
											label="Run now"
											variant="secondary"
											onclick={() => handleAction('run', task.id)}
										/>
									{/if}
									{#if canArchive}
										<IconButton
											icon={Archive}
											label="Archive"
											danger
											onclick={() => handleAction('archive', task.id)}
										/>
									{/if}
									{#if canDelete}
										<IconButton
											icon={Trash2}
											label="Delete"
											danger
											onclick={() => handleAction('delete', task.id)}
										/>
									{/if}
								</div>
							</td>
						</tr>
						{#if expandedId === task.id}
							<tr class="bg-raised">
								<td colspan={colCount} class="p-4">
									<!-- The table can scroll horizontally (min-width); keep the expanded
									     detail pinned to the visible viewport so it reads without scrolling. -->
									<div class="sticky left-0 max-w-[calc(100vw-3rem)] md:max-w-full space-y-4">
										<div>
											<h3 class="text-xs font-medium text-fg-subtle mb-2">Payload</h3>
											<JsonViewer data={task.payload} collapsed={false} maxHeight="240px" />
										</div>
										{#if task.result}
											<div>
												<h3 class="text-xs font-medium text-fg-subtle mb-2">Result</h3>
												<JsonViewer data={task.result} collapsed={false} maxHeight="240px" />
											</div>
										{/if}
										{#if task.error_message}
											<div>
												<h3 class="text-xs font-medium text-fg-subtle mb-2">Last Error</h3>
												<pre
													class="m-0 rounded-md border border-error-500/30 bg-error-500/10 text-error-200 text-ui p-3 whitespace-pre-wrap break-words">{task.error_message}</pre>
											</div>
										{/if}
										<KeyValue
											columns={3}
											items={[
												{ label: 'Timeout', value: `${task.timeout_seconds}s`, mono: true },
												{ label: 'Max Retry', value: task.max_retry, mono: true },
												{ label: 'Retried', value: task.retried, mono: true },
												...(task.group ? [{ label: 'Group', value: task.group, mono: true }] : [])
											]}
										/>
									</div>
								</td>
							</tr>
						{/if}
					{/each}
				{/if}
			</tbody>
		</table>
	</div>
</div>
