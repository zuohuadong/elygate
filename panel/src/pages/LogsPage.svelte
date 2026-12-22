<script lang="ts">
	import { getAppName } from '../lib/branding';
	import { onMount } from 'svelte';
	import { withBasePath } from '../lib/base-path';
	import { useTranslation } from '@svadmin/core/i18n';
	import { displayError, prettyJson } from '../lib/forms';
	import { confirmAction } from '../lib/confirm.svelte';
	import { getListPayload, getTotal, isJsonRecord, requestJson, type JsonRecord } from '../lib/api';
	import { formatPagination } from '../lib/display-format';
	import { clampLogPage, costRecalculationConflict, formatLogCost, isCostRecalculationActive, isMissingCostRecalculation, logPageCount, waitForCostRecalculation, type CostRecalculationStatus } from '../lib/log-management';

	interface Props { resourceName: string; }
	interface LogStats { total_requests?: number; success_rate?: number; average_latency?: number; total_tokens?: number; total_cost?: number; }

	let { resourceName: _resourceName }: Props = $props();
	const i18n = useTranslation();
	let logs = $state.raw<JsonRecord[]>([]);
	let filterData = $state.raw<JsonRecord>({});
	let configuredProviders = $state.raw<string[]>([]);
	let stats = $state.raw<LogStats>({});
	let selectedLog = $state.raw<JsonRecord | null>(null);
	let selectedIds = $state.raw<string[]>([]);
	let isDetailLoading = $state(false);
	let isLoading = $state(true);
	let isMutating = $state(false);
	let isRecalculating = $state(false);
	let activeRecalculationJobID = $state('');
	let error = $state('');
	let notice = $state('');
	let query = $state('');
	let provider = $state('');
	let model = $state('');
	let status = $state('');
	let period = $state('24h');
	let page = $state(1);
	let pageSize = $state('50');
	let total = $state(0);
	let liveConnected = $state(false);
	let websocket: WebSocket | null = null;
	let reconnectTimer: number | null = null;
	let reloadTimer: number | null = null;
	let recalculationAbortController: AbortController | null = null;
	const lifecycleAbortController = new AbortController();
	const RECALCULATION_JOB_KEY = 'elygate.cost-recalculation-job-id';
	let stopped = false;

	const totalPages = $derived(logPageCount(total, Number(pageSize)));
	const hasNext = $derived(page < totalPages);
	const providers = $derived([...new Set([...stringList(filterData.providers), ...configuredProviders])].sort((left, right) => left.localeCompare(right)));
	const models = $derived(stringList(filterData.models));
	const selectedVideoSources = $derived(selectedLog ? videoSources(selectedLog) : []);
	const selectedTranscription = $derived(selectedLog && isJsonRecord(selectedLog.transcription_output) ? selectedLog.transcription_output : null);
	const selectedOcrInput = $derived(selectedLog && isJsonRecord(selectedLog.ocr_input) ? selectedLog.ocr_input : null);
	const selectedOcrOutput = $derived(selectedLog && isJsonRecord(selectedLog.ocr_output) ? selectedLog.ocr_output : null);
	const selectedOcrPages = $derived(selectedOcrOutput && Array.isArray(selectedOcrOutput.pages) ? selectedOcrOutput.pages.filter(isJsonRecord) : []);

	function stringList(value: unknown): string[] {
		return Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : [];
	}

	function value(record: JsonRecord, key: string): string {
		const candidate = record[key];
		return candidate === null || candidate === undefined ? '—' : String(candidate);
	}

	function statusLabel(value: string): string {
		const labels: Record<string, string> = {
			success: i18n.t('elygate.success'),
			error: i18n.t('elygate.error'),
			cancelled: i18n.t('elygate.cancelled'),
			processing: i18n.t('elygate.processing'),
		};
		return labels[value] ?? value;
	}

	function filterParams(): URLSearchParams {
		const params = new URLSearchParams({ period });
		if (query.trim()) params.set('content_search', query.trim());
		if (provider) params.set('providers', provider);
		if (model) params.set('models', model);
		if (status) params.set('status', status);
		return params;
	}

	function endpoint(): string {
		const params = filterParams();
		params.set('limit', pageSize);
		params.set('offset', String((page - 1) * Number(pageSize)));
		params.set('sort_by', 'timestamp');
		params.set('order', 'desc');
		return `/api/logs?${params.toString()}`;
	}

	function statsEndpoint(): string {
		return `/api/logs/stats?${filterParams().toString()}`;
	}

	async function load(): Promise<void> {
		isLoading = true;
		error = '';
		try {
			const [payload, statsPayload] = await Promise.all([
				requestJson<unknown>(endpoint()),
				requestJson<LogStats>(statsEndpoint()).catch(() => ({})),
			]);
			const nextLogs = getListPayload(payload);
			let nextTotal: number;
			if (isJsonRecord(payload)) {
				nextTotal = isJsonRecord(payload.pagination) ? getTotal(payload.pagination, nextLogs.length) : getTotal(payload, nextLogs.length);
			} else {
				nextTotal = nextLogs.length;
			}
			const validPage = clampLogPage(page, nextTotal, Number(pageSize));
			if (validPage !== page) {
				page = validPage;
				await load();
				return;
			}
			logs = nextLogs;
			stats = isJsonRecord(statsPayload) ? statsPayload as LogStats : {};
			total = nextTotal;
			selectedIds = selectedIds.filter((id) => logs.some((log) => String(log.id) === id));
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.loadFailed'));
		} finally {
			isLoading = false;
		}
	}

	async function loadFilters(): Promise<void> {
		try {
			const [filterPayload, providerPayload] = await Promise.all([
				requestJson<JsonRecord>('/api/logs/filterdata?dimensions=models,providers'),
				requestJson<unknown>('/api/providers'),
			]);
			filterData = filterPayload;
			configuredProviders = getListPayload(providerPayload)
				.map((provider) => String(provider.name ?? provider.provider ?? ''))
				.filter((name) => name !== '');
		} catch {
			filterData = {};
			configuredProviders = [];
		}
	}

	async function openDetail(record: JsonRecord): Promise<void> {
		selectedLog = record;
		isDetailLoading = true;
		try {
			selectedLog = await requestJson<JsonRecord>(`/api/logs/${encodeURIComponent(String(record.id))}`);
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.loadFailed'));
		} finally {
			isDetailLoading = false;
		}
	}

	async function startOrResumeCostRecalculation(): Promise<CostRecalculationStatus> {
		const signal = lifecycleAbortController.signal;
		try {
			return await requestJson<CostRecalculationStatus>('/api/logs/recalculate-cost', {
				method: 'POST',
				body: JSON.stringify({ filters: { period } }),
				signal,
			});
		} catch (cause) {
			const activeJob = costRecalculationConflict(cause);
			if (activeJob) return activeJob;
			throw cause;
		}
	}

	async function applyCostRecalculationResult(status: CostRecalculationStatus, controller: AbortController): Promise<void> {
		if (recalculationAbortController !== controller) return;
		await load();
		if (recalculationAbortController !== controller) return;
		if (status.status === 'completed') {
			notice = i18n.t('elygate.costRecalculationCompleted')
				.replace('{processed}', String(status.processed ?? 0))
				.replace('{updated}', String(status.updated ?? 0))
				.replace('{skipped}', String(status.skipped ?? 0));
			return;
		}
		if (status.status === 'cancelled') {
			notice = i18n.t('elygate.costRecalculationCancelled');
			return;
		}
		throw new Error(status.last_error || status.message || i18n.t('elygate.costRecalculationFailed'));
	}

	async function monitorCostRecalculation(job: CostRecalculationStatus): Promise<void> {
		if (stopped) return;
		if (!job.id) throw new Error(i18n.t('elygate.operationFailed'));
		recalculationAbortController?.abort();
		const controller = new AbortController();
		recalculationAbortController = controller;
		activeRecalculationJobID = job.id;
		sessionStorage.setItem(RECALCULATION_JOB_KEY, job.id);
		isRecalculating = true;
		notice = i18n.t('elygate.costRecalculationStarted');
		let terminalStatusObserved = false;
		try {
			const finalStatus = await waitForCostRecalculation(
				job.id,
				async (jobID) => requestJson<CostRecalculationStatus>(
					`/api/logs/recalculate-cost/status?id=${encodeURIComponent(jobID)}`,
					{ signal: controller.signal },
				),
				{ signal: controller.signal },
			);
			terminalStatusObserved = true;
			await applyCostRecalculationResult(finalStatus, controller);
		} catch (cause) {
			if (isMissingCostRecalculation(cause) && sessionStorage.getItem(RECALCULATION_JOB_KEY) === job.id) {
				sessionStorage.removeItem(RECALCULATION_JOB_KEY);
			}
			if (recalculationAbortController === controller && !(cause instanceof DOMException && cause.name === 'AbortError')) {
				error = displayError(cause, i18n.t('elygate.operationFailed'));
			}
		} finally {
			if (recalculationAbortController === controller) {
				if (terminalStatusObserved) sessionStorage.removeItem(RECALCULATION_JOB_KEY);
				recalculationAbortController = null;
				activeRecalculationJobID = '';
				isRecalculating = false;
			}
		}
	}

	async function recalculateCosts(): Promise<void> {
		if (!(await confirmAction({ message: i18n.t('elygate.confirmAction'), variant: 'warning' }))) return;
		error = ''; notice = '';
		try { await monitorCostRecalculation(await startOrResumeCostRecalculation()); }
		catch (cause) {
			if (!stopped && !(cause instanceof DOMException && cause.name === 'AbortError')) {
				error = displayError(cause, i18n.t('elygate.operationFailed'));
			}
		}
	}

	async function cancelCostRecalculation(): Promise<void> {
		if (!activeRecalculationJobID) return;
		try {
			await requestJson<CostRecalculationStatus>(`/api/logs/recalculate-cost/cancel?id=${encodeURIComponent(activeRecalculationJobID)}`, { method: 'POST' });
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		}
	}

	async function resumeCostRecalculation(): Promise<void> {
		const jobID = sessionStorage.getItem(RECALCULATION_JOB_KEY);
		if (!jobID) return;
		let job: CostRecalculationStatus;
		try {
			job = await requestJson<CostRecalculationStatus>(`/api/logs/recalculate-cost/status?id=${encodeURIComponent(jobID)}`, { signal: lifecycleAbortController.signal });
		} catch (cause) {
			if (isMissingCostRecalculation(cause) && sessionStorage.getItem(RECALCULATION_JOB_KEY) === jobID) {
				sessionStorage.removeItem(RECALCULATION_JOB_KEY);
			}
			if (!stopped && !(cause instanceof DOMException && cause.name === 'AbortError')) {
				error = displayError(cause, i18n.t('elygate.operationFailed'));
			}
			return;
		}
		if (stopped || !isCostRecalculationActive(job)) {
			sessionStorage.removeItem(RECALCULATION_JOB_KEY);
			return;
		}
		await monitorCostRecalculation(job);
	}

	async function clearLogs(): Promise<void> {
		if (selectedIds.length === 0 || !(await confirmAction({ message: i18n.t('elygate.confirmClearLogs'), variant: 'danger' }))) return;
		isMutating = true;
		error = '';
		try {
			await requestJson('/api/logs', { method: 'DELETE', body: JSON.stringify({ ids: selectedIds }) });
			selectedIds = [];
			notice = i18n.t('elygate.logsCleared');
			await load();
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			isMutating = false;
		}
	}

	function toggleSelected(id: string, checked: boolean): void {
		selectedIds = checked ? [...new Set([...selectedIds, id])] : selectedIds.filter((item) => item !== id);
	}

	function scheduleReload(): void {
		if (reloadTimer !== null) window.clearTimeout(reloadTimer);
		reloadTimer = window.setTimeout(() => {
			page = 1;
			void load();
		}, 350);
	}

	async function connectWebSocket(): Promise<void> {
		if (stopped) return;
		try {
			const ticketResponse = await requestJson<{ ticket?: string }>('/api/session/ws-ticket', { method: 'POST' });
			const url = new URL(withBasePath('/ws'), window.location.href);
			url.protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
			if (ticketResponse.ticket) url.searchParams.set('ticket', ticketResponse.ticket);
			websocket = new WebSocket(url);
			websocket.onopen = () => {
				liveConnected = true;
			};
			websocket.onmessage = (event) => {
				try {
					const message = JSON.parse(String(event.data)) as JsonRecord;
					if (message.type === 'store_update' && Array.isArray(message.tags) && message.tags.includes('Logs')) scheduleReload();
				} catch {
					// 忽略非 JSON 心跳帧。
				}
			};
			websocket.onclose = () => {
				liveConnected = false;
				if (!stopped) reconnectTimer = window.setTimeout(() => void connectWebSocket(), 2_000);
			};
			websocket.onerror = () => websocket?.close();
		} catch {
			liveConnected = false;
			if (!stopped) reconnectTimer = window.setTimeout(() => void connectWebSocket(), 4_000);
		}
	}

	function submitFilters(event: SubmitEvent): void {
		event.preventDefault();
		applyFilters();
	}

	function messageCount(record: JsonRecord): number | undefined {
		const value = record.input_history ?? record.responses_input_history;
		return Array.isArray(value) ? value.length : undefined;
	}

	function applyFilters(): void {
		page = 1;
		void load();
	}

	function movePage(next: number): void {
		page = Math.max(1, next);
		void load();
	}

	function formatted(value: unknown): string {
		if (typeof value === 'string') {
			try { return prettyJson(JSON.parse(value), value); } catch { return value; }
		}
		return prettyJson(value, '—');
	}

	function imageSources(record: JsonRecord): string[] {
		const output = isJsonRecord(record.image_generation_output) ? record.image_generation_output : {};
		const items = Array.isArray(output.data) ? output.data : [];
		return items.flatMap((item) => {
			if (!isJsonRecord(item)) return [];
			if (typeof item.url === 'string') return [item.url];
			if (typeof item.b64_json === 'string') return [`data:image/png;base64,${item.b64_json}`];
			return [];
		});
	}

	function audioSource(record: JsonRecord): string {
		const output = isJsonRecord(record.speech_output) ? record.speech_output : {};
		return mediaSource(output.audio, 'audio/mpeg');
	}

	function transcriptionAudioSource(record: JsonRecord): string {
		const input = isJsonRecord(record.transcription_input) ? record.transcription_input : {};
		return mediaSource(input.file, 'audio/mpeg');
	}

	function mediaSource(value: unknown, mimeType: string): string {
		if (typeof value !== 'string' || !value) return '';
		return /^(data:|https?:|blob:)/i.test(value) ? value : `data:${mimeType};base64,${value}`;
	}

	function videoSources(record: JsonRecord): Array<{ src: string; type: string }> {
		const outputs = [record.video_generation_output, record.video_retrieve_output].filter(isJsonRecord);
		const result: Array<{ src: string; type: string }> = [];
		for (const output of outputs) {
			const videos = Array.isArray(output.videos) ? output.videos : [];
			for (const video of videos) {
				if (!isJsonRecord(video)) continue;
				const type = typeof video.content_type === 'string' ? video.content_type : 'video/mp4';
				const src = typeof video.url === 'string' ? video.url : mediaSource(video.base64, type);
				if (src) result.push({ src, type });
			}
		}
		const listOutput = isJsonRecord(record.video_list_output) ? record.video_list_output : {};
		for (const video of Array.isArray(listOutput.data) ? listOutput.data : []) {
			if (isJsonRecord(video) && typeof video.url === 'string') result.push({ src: video.url, type: 'video/mp4' });
		}
		return result;
	}

	function ocrImageSource(value: unknown): string {
		if (typeof value !== 'string' || !value) return '';
		if (/^(data:|https?:)/i.test(value)) return value;
		const mime = value.startsWith('/9j/') ? 'image/jpeg' : value.startsWith('UklGR') ? 'image/webp' : value.startsWith('R0lGO') ? 'image/gif' : 'image/png';
		return `data:${mime};base64,${value}`;
	}

	function diagnosis(record: JsonRecord): { result: string; reason: string; advice: string } {
		const statusValue = value(record, 'status');
		if (statusValue === 'success') {
			return {
				result: i18n.t('elygate.logResultSuccess'),
				reason: i18n.t('elygate.logReasonSuccess'),
				advice: i18n.t('elygate.logAdviceSuccess'),
			};
		}
		const raw = `${JSON.stringify(record.error_details ?? '')} ${JSON.stringify(record.raw_response ?? '')}`.toLowerCase();
		if (raw.includes('model_not_found') || raw.includes('model is not available') || raw.includes('404')) {
			return {
				result: i18n.t('elygate.logResultFailed'),
				reason: i18n.t('elygate.logReasonModelMissing'),
				advice: i18n.t('elygate.logAdviceModelMissing'),
			};
		}
		if (raw.includes('401') || raw.includes('unauthorized') || raw.includes('invalid api key')) {
			return {
				result: i18n.t('elygate.logResultFailed'),
				reason: i18n.t('elygate.logReasonAuth'),
				advice: i18n.t('elygate.logAdviceAuth'),
			};
		}
		if (raw.includes('429') || raw.includes('rate limit')) {
			return {
				result: i18n.t('elygate.logResultFailed'),
				reason: i18n.t('elygate.logReasonRateLimit'),
				advice: i18n.t('elygate.logAdviceRateLimit'),
			};
		}
		if (raw.includes('timeout') || raw.includes('deadline exceeded')) {
			return {
				result: i18n.t('elygate.logResultFailed'),
				reason: i18n.t('elygate.logReasonTimeout'),
				advice: i18n.t('elygate.logAdviceTimeout'),
			};
		}
		return {
			result: i18n.t('elygate.logResultFailed'),
			reason: i18n.t('elygate.logReasonUnknown'),
			advice: i18n.t('elygate.logAdviceUnknown'),
		};
	}


	onMount(() => {
		void Promise.all([load(), loadFilters()]);
		void connectWebSocket();
		void resumeCostRecalculation();
		return () => {
			stopped = true;
			lifecycleAbortController.abort();
			websocket?.close();
			if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
			if (reloadTimer !== null) window.clearTimeout(reloadTimer);
			recalculationAbortController?.abort();
		};
	});
</script>

<section class="page-shell">
	<header class="page-heading">
		<div>
			<p class="eyebrow">{getAppName()} / {i18n.t('elygate.observability')}</p>
			<h1>{i18n.t('elygate.logs')}</h1>
			<p><span class={['live-dot', liveConnected ? 'connected' : 'disconnected']}></span>{liveConnected ? i18n.t('elygate.liveConnected') : i18n.t('elygate.liveDisconnected')}</p>
		</div>
		<div class="heading-actions">
			<button type="button" onclick={() => void recalculateCosts()} disabled={isMutating || isRecalculating}>{i18n.t('elygate.recalculateCosts')}</button>
			{#if isRecalculating}<button type="button" onclick={() => void cancelCostRecalculation()}>{i18n.t('elygate.cancel')}</button>{/if}
			<button class="danger" type="button" onclick={() => void clearLogs()} disabled={isMutating || selectedIds.length === 0}>{i18n.t('elygate.clearLogs')} ({selectedIds.length})</button>
			<button class="primary" type="button" onclick={() => void load()} disabled={isLoading}>{i18n.t('elygate.refresh')}</button>
		</div>
	</header>

	<div class="metric-grid">
		<article><span>{i18n.t('elygate.totalRequests')}</span><strong>{(stats.total_requests ?? total).toLocaleString()}</strong></article>
		<article><span>{i18n.t('elygate.successRate')}</span><strong>{(stats.success_rate ?? 0).toFixed(1)}%</strong></article>
		<article><span>{i18n.t('elygate.averageLatency')}</span><strong>{(stats.average_latency ?? 0).toFixed(0)} ms</strong></article>
		<article><span>{i18n.t('elygate.tokenUsage')}</span><strong>{(stats.total_tokens ?? 0).toLocaleString()}</strong></article>
		<article><span>{i18n.t('elygate.totalCost')}</span><strong>{formatLogCost(stats.total_cost)}</strong></article>
	</div>

	{#if error}<div class="notice error" role="alert">{error}</div>{/if}
	{#if notice}<div class="notice success" role="status">{notice}</div>{/if}

	<form class="filters" onsubmit={submitFilters}>
		<label>{i18n.t('elygate.search')}<input bind:value={query} /></label>
		<label>{i18n.t('elygate.provider')}<select bind:value={provider} onchange={() => applyFilters()} disabled={providers.length === 0}><option value="">{providers.length === 0 ? i18n.t('elygate.noSelectableProviders') : i18n.t('elygate.all')}</option>{#each providers as item (item)}<option value={item}>{item}</option>{/each}</select></label>
		<label>{i18n.t('elygate.model')}<select bind:value={model} onchange={() => applyFilters()}><option value="">{i18n.t('elygate.all')}</option>{#each models as item (item)}<option value={item}>{item}</option>{/each}</select></label>
		<label>{i18n.t('elygate.status')}<select bind:value={status} onchange={() => applyFilters()}><option value="">{i18n.t('elygate.all')}</option><option value="success">{i18n.t('elygate.success')}</option><option value="error">{i18n.t('elygate.error')}</option><option value="cancelled">{i18n.t('elygate.cancelled')}</option><option value="processing">{i18n.t('elygate.processing')}</option></select></label>
		<label>{i18n.t('elygate.timeRange')}<select bind:value={period} onchange={() => applyFilters()}><option value="1h">{i18n.t('elygate.period.1h')}</option><option value="24h">{i18n.t('elygate.period.24h')}</option><option value="7d">{i18n.t('elygate.period.7d')}</option><option value="30d">{i18n.t('elygate.period.30d')}</option></select></label>
		<label>{i18n.t('elygate.pageSize')}<select bind:value={pageSize} onchange={() => applyFilters()}><option value="20">20</option><option value="50">50</option><option value="100">100</option></select></label>
		<button type="submit" disabled={isLoading}>{i18n.t('elygate.applyFilters')}</button>
		<p class="filter-hint">{i18n.t('elygate.filtersAutoApply')}</p>
	</form>

	<div class="table-wrap" aria-busy={isLoading}>
		<table><thead><tr><th></th><th>{i18n.t('elygate.timestamp')}</th><th>{i18n.t('elygate.provider')}</th><th>{i18n.t('elygate.model')}</th><th>{i18n.t('elygate.status')}</th><th>{i18n.t('elygate.latency')}</th><th>{i18n.t('elygate.totalCost')}</th><th>{i18n.t('elygate.app')}</th><th>{i18n.t('elygate.description')}</th><th>{i18n.t('elygate.actions')}</th></tr></thead><tbody>
			{#each logs as log (String(log.id))}
				<tr>
					<td><input type="checkbox" checked={selectedIds.includes(String(log.id))} onchange={(event) => toggleSelected(String(log.id), event.currentTarget.checked)} aria-label={i18n.t('elygate.select')} /></td><td>{new Date(value(log, 'timestamp')).toLocaleString(i18n.locale)}</td><td>{value(log, 'provider')}</td><td>{value(log, 'model')}</td><td><span class={['status', value(log, 'status')]}>{statusLabel(value(log, 'status'))}</span></td><td>{Number(log.latency ?? 0).toFixed(0)} ms</td><td>{formatLogCost(log.cost)}</td><td>{value(log, 'app')}</td><td>{value(log, 'content_summary')}</td><td><button type="button" onclick={() => void openDetail(log)}>{i18n.t('elygate.inspect')}</button></td>
				</tr>
			{:else}<tr><td colspan="10">{isLoading ? i18n.t('elygate.loading') : i18n.t('elygate.empty')}</td></tr>{/each}
		</tbody></table>
	</div>
	<footer class="pagination"><span>{formatPagination(page, totalPages, total, i18n.locale)}</span><div><button type="button" onclick={() => movePage(page - 1)} disabled={page <= 1 || isLoading}>{i18n.t('elygate.previous')}</button><button type="button" onclick={() => movePage(page + 1)} disabled={!hasNext || isLoading}>{i18n.t('elygate.next')}</button></div></footer>
</section>

{#if selectedLog}
	<div class="drawer-backdrop" onclick={(event) => event.currentTarget === event.target && (selectedLog = null)} role="presentation">
		<aside class="drawer" aria-label={i18n.t('elygate.logDetails')}>
			<header><div><p class="eyebrow">{i18n.t('elygate.logDetails')}</p><h2>{value(selectedLog, 'provider')} / {value(selectedLog, 'model')}</h2></div><button type="button" onclick={() => (selectedLog = null)}>{i18n.t('elygate.close')}</button></header>
			{#if isDetailLoading}<p>{i18n.t('elygate.loading')}</p>{:else}
				<div class="detail-badges"><span>{statusLabel(value(selectedLog, 'status'))}</span><span>{Number(selectedLog.latency ?? 0).toFixed(0)} ms</span><span>{formatLogCost(selectedLog.cost)}</span><span title={value(selectedLog, 'id')}>{value(selectedLog, 'id').slice(0, 8)}{value(selectedLog, 'id').length > 8 ? '…' : ''}</span></div>
				<section class="diagnosis"><h3>{i18n.t('elygate.logDiagnosis')}</h3><dl><div><dt>{i18n.t('elygate.logResult')}</dt><dd>{diagnosis(selectedLog).result}</dd></div><div><dt>{i18n.t('elygate.logReason')}</dt><dd>{diagnosis(selectedLog).reason}</dd></div><div><dt>{i18n.t('elygate.logAdvice')}</dt><dd>{diagnosis(selectedLog).advice}</dd></div></dl><p class="request-summary">{i18n.locale === 'zh-CN' ? '调用模型' : 'Model'}：{value(selectedLog, 'model')}{#if messageCount(selectedLog) !== undefined}；{i18n.locale === 'zh-CN' ? '输入' : 'Input'}：{messageCount(selectedLog)} {i18n.locale === 'zh-CN' ? '条消息' : 'messages'}{/if}</p></section>
				{#if selectedLog.content_hidden === true}<div class="notice">{i18n.t('elygate.contentHidden')}</div>{/if}
				{#if isJsonRecord(selectedLog.speech_input) && typeof selectedLog.speech_input.input === 'string'}<section><h3>{i18n.t('elygate.speechInput')}</h3><p class="prose-output">{selectedLog.speech_input.input}</p></section>{/if}
				{#if imageSources(selectedLog).length}<section><h3>{i18n.t('elygate.mediaOutput')}</h3><div class="media-grid">{#each imageSources(selectedLog) as source (source)}<img src={source} alt={i18n.t('elygate.mediaOutput')} />{/each}</div></section>{/if}
				{#if audioSource(selectedLog)}<section><h3>{i18n.t('elygate.mediaOutput')}</h3><audio controls src={audioSource(selectedLog)}></audio></section>{/if}
				{#if transcriptionAudioSource(selectedLog) || selectedTranscription}<section><h3>{i18n.t('elygate.transcription')}</h3>{#if transcriptionAudioSource(selectedLog)}<audio controls src={transcriptionAudioSource(selectedLog)}></audio>{/if}{#if selectedTranscription}<div class="media-meta">{#if selectedTranscription.language}<span>{i18n.t('elygate.detectedLanguage')}: {String(selectedTranscription.language)}</span>{/if}{#if selectedTranscription.duration}<span>{i18n.t('elygate.duration')}: {Number(selectedTranscription.duration).toFixed(1)}s</span>{/if}{#if selectedTranscription.task}<span>{String(selectedTranscription.task)}</span>{/if}</div><p class="prose-output">{String(selectedTranscription.text ?? '')}</p>{#if Array.isArray(selectedTranscription.segments)}<div class="segment-list">{#each selectedTranscription.segments.filter(isJsonRecord) as segment, segmentIndex (segmentIndex)}<div><small>{Number(segment.start ?? 0).toFixed(1)}s – {Number(segment.end ?? 0).toFixed(1)}s</small><span>{String(segment.text ?? '')}</span></div>{/each}</div>{/if}{/if}</section>{/if}
				{#if selectedVideoSources.length || isJsonRecord(selectedLog.video_generation_input)}<section><h3>{i18n.t('elygate.videoOutput')}</h3>{#if isJsonRecord(selectedLog.video_generation_input) && typeof selectedLog.video_generation_input.prompt === 'string'}<p class="prose-output">{selectedLog.video_generation_input.prompt}</p>{/if}<div class="video-grid">{#each selectedVideoSources as video (video.src)}<video controls preload="metadata" src={video.src}><track kind="captions" /></video>{/each}</div>{#if selectedLog.video_download_output}<pre>{formatted(selectedLog.video_download_output)}</pre>{/if}</section>{/if}
				{#if selectedOcrInput || selectedOcrOutput}<section><h3>{i18n.t('elygate.ocr')}</h3>{#if selectedOcrInput}<div class="media-meta"><span>{String(selectedOcrInput.type ?? 'OCR')}</span>{#if selectedOcrInput.document_url || selectedOcrInput.image_url}<a href={String(selectedOcrInput.document_url ?? selectedOcrInput.image_url)} target="_blank" rel="noopener noreferrer">{String(selectedOcrInput.document_url ?? selectedOcrInput.image_url)}</a>{/if}</div>{/if}{#if selectedOcrOutput?.document_annotation}<p class="prose-output"><strong>{i18n.t('elygate.documentAnnotation')}:</strong> {String(selectedOcrOutput.document_annotation)}</p>{/if}{#each selectedOcrPages as page, pageIndex (String(page.index ?? pageIndex))}<article class="ocr-page"><header><strong>{i18n.t('elygate.ocrPage')} {Number(page.index ?? pageIndex) + 1}</strong>{#if isJsonRecord(page.dimensions)}<span>{Number(page.dimensions.width ?? 0)} × {Number(page.dimensions.height ?? 0)} px · {Number(page.dimensions.dpi ?? 0)} DPI</span>{/if}</header><pre>{String(page.markdown ?? '')}</pre>{#if Array.isArray(page.images)}<div class="media-grid">{#each page.images.filter(isJsonRecord) as image, imageIndex (String(image.id ?? imageIndex))}{#if ocrImageSource(image.image_base64)}<img src={ocrImageSource(image.image_base64)} alt={`${i18n.t('elygate.extractedImage')} ${imageIndex + 1}`} />{/if}{/each}</div>{/if}</article>{/each}</section>{/if}
				<details class="technical-details"><summary>{i18n.t('elygate.technicalDetails')}</summary>
					{#each [['input_history', 'elygate.request'], ['responses_input_history', 'elygate.request'], ['output_message', 'elygate.response'], ['responses_output', 'elygate.response']] as item (item[0])}
						{#if selectedLog[item[0]] !== undefined && selectedLog[item[0]] !== ''}<section><h3>{i18n.t(item[1])}</h3><pre>{formatted(selectedLog[item[0]])}</pre></section>{/if}
					{/each}
					{#each [['error_details', 'elygate.errorDetails'], ['plugin_logs', 'elygate.pluginLogs'], ['routing_engine_logs', 'elygate.routingLogs'], ['token_usage', 'elygate.tokenUsage'], ['metadata', 'elygate.metadata'], ['raw_request', 'elygate.rawRequest'], ['raw_response', 'elygate.rawResponse']] as item (item[0])}
						{#if selectedLog[item[0]] !== undefined && selectedLog[item[0]] !== ''}<section><h3>{i18n.t(item[1])}</h3><pre>{formatted(selectedLog[item[0]])}</pre></section>{/if}
					{/each}
				</details>
			{/if}
		</aside>
	</div>
{/if}

<style>
	.page-shell { max-width: 1320px; margin: 0 auto; padding: 1.5rem; }
	.page-heading, .heading-actions, .pagination, .pagination div, .drawer header, .detail-badges { align-items: center; display: flex; gap: .5rem; }
	.page-heading { align-items: start; justify-content: space-between; margin-bottom: 1rem; }
	.eyebrow { color: var(--primary); font-size: .75rem; font-weight: 700; letter-spacing: .12em; margin: 0 0 .4rem; text-transform: uppercase; }
	h1, h2 { margin: 0; }
	h1 { font-size: clamp(1.5rem, 3vw, 2.15rem); }
	.page-heading p { color: var(--muted-foreground); margin: .5rem 0 0; }
	.live-dot { border-radius: 50%; display: inline-block; height: .55rem; margin-right: .4rem; width: .55rem; }
	.live-dot.connected { background: #22c55e; }
	.live-dot.disconnected { background: var(--muted-foreground); }
	button { background: var(--muted); border: 1px solid var(--border); border-radius: .55rem; color: var(--foreground); cursor: pointer; font-weight: 650; padding: .55rem .7rem; }
	button.primary { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	button.danger { color: var(--destructive); }
	button:disabled { cursor: wait; opacity: .55; }
	.metric-grid { display: grid; gap: .7rem; grid-template-columns: repeat(5, minmax(0, 1fr)); margin-bottom: 1rem; }
	.metric-grid article { background: var(--card); border: 1px solid var(--border); border-radius: .75rem; padding: .85rem; }
	.metric-grid span { color: var(--muted-foreground); font-size: .75rem; }
	.metric-grid strong { display: block; font-size: 1.25rem; margin-top: .3rem; }
	.filter-hint { color: var(--muted-foreground); font-size: .72rem; grid-column: 1 / -1; margin: 0; }
	.diagnosis { background: color-mix(in oklch, var(--primary) 6%, transparent); border: 1px solid var(--border); border-radius: .65rem; margin: .8rem 0; padding: .8rem; }
	.diagnosis dl { display: grid; gap: .4rem; margin: 0; }
	.diagnosis dl div { display: grid; gap: .15rem; }
	.diagnosis dt { color: var(--muted-foreground); font-size: .72rem; }
	.diagnosis dd { margin: 0; }
	.technical-details { border-top: 1px solid var(--border); margin-top: .8rem; padding-top: .8rem; }
	.technical-details summary { cursor: pointer; font-weight: 700; }
	.filters { align-items: end; display: grid; gap: .6rem; grid-template-columns: minmax(180px, 1.5fr) repeat(5, minmax(110px, .7fr)) auto; margin-bottom: .85rem; }
	.filters label { color: var(--muted-foreground); display: grid; font-size: .75rem; font-weight: 650; gap: .3rem; }
	.filters input, .filters select { background: var(--background); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); min-width: 0; padding: .55rem; }
	.table-wrap { background: var(--card); border: 1px solid var(--border); border-radius: .8rem; overflow-x: auto; }
	table { border-collapse: collapse; min-width: 1050px; width: 100%; }
	th, td { border-bottom: 1px solid var(--border); font-size: .78rem; max-width: 260px; overflow: hidden; padding: .7rem .8rem; text-align: left; text-overflow: ellipsis; white-space: nowrap; }
	th { color: var(--muted-foreground); }
	tbody tr { cursor: pointer; }
	tbody tr:hover { background: var(--muted); }
	.status { border-radius: 999px; padding: .2rem .45rem; }
	.status.success { background: color-mix(in oklch, #22c55e 14%, transparent); color: #15803d; }
	.status.error { background: color-mix(in oklch, var(--destructive) 12%, transparent); color: var(--destructive); }
	.pagination { color: var(--muted-foreground); justify-content: space-between; margin-top: .8rem; }
	.notice { border-radius: .65rem; margin-bottom: .8rem; padding: .7rem .85rem; }
	.notice.error { background: color-mix(in oklch, var(--destructive) 10%, transparent); color: var(--destructive); }
	.notice.success { background: color-mix(in oklch, var(--primary) 12%, transparent); color: var(--primary); }
	.drawer-backdrop { background: rgb(0 0 0 / .4); inset: 0; position: fixed; z-index: 100; }
	.drawer { background: var(--background); border-left: 1px solid var(--border); height: 100%; margin-left: auto; max-width: 760px; overflow: auto; padding: 1rem; width: min(92vw, 760px); }
	.drawer header { justify-content: space-between; }
	.drawer h2 { font-size: 1.15rem; }
	.detail-badges { flex-wrap: wrap; margin: .8rem 0; }
	.detail-badges span { background: var(--muted); border-radius: 999px; font-size: .75rem; padding: .3rem .5rem; }
	.drawer section { border-top: 1px solid var(--border); padding: .8rem 0; }
	.request-summary { color: var(--muted-foreground); font-size: .8rem; margin: .65rem 0 0; }
	h3 { font-size: .9rem; margin: 0 0 .5rem; }
	pre { background: var(--muted); border-radius: .55rem; max-height: 360px; overflow: auto; padding: .7rem; white-space: pre-wrap; word-break: break-word; }
	.media-grid { display: grid; gap: .6rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.media-grid img { border-radius: .55rem; max-width: 100%; }
	.video-grid { display: grid; gap: .6rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.video-grid video { background: #000; border-radius: .55rem; max-height: 360px; width: 100%; }
	.media-meta { align-items: center; display: flex; flex-wrap: wrap; gap: .4rem; margin-bottom: .6rem; }
	.media-meta span, .media-meta a { background: var(--muted); border-radius: 999px; color: var(--foreground); font-size: .72rem; max-width: 100%; overflow: hidden; padding: .25rem .45rem; text-overflow: ellipsis; }
	.prose-output { line-height: 1.65; white-space: pre-wrap; }
	.segment-list { display: grid; gap: .35rem; margin-top: .6rem; }
	.segment-list div { background: var(--muted); border-radius: .45rem; display: grid; gap: .15rem; padding: .45rem .55rem; }
	.segment-list small { color: var(--muted-foreground); }
	.ocr-page { border: 1px solid var(--border)!important; border-radius: .6rem; margin-top: .6rem; padding: .7rem!important; }
	.ocr-page header { align-items: center; display: flex; justify-content: space-between; }
	.ocr-page header span { color: var(--muted-foreground); font-size: .7rem; }
	audio { width: 100%; }
	@media (max-width: 1050px) { .filters { grid-template-columns: repeat(3, minmax(0, 1fr)); } .metric-grid { grid-template-columns: repeat(3, minmax(0, 1fr)); } }
	@media (max-width: 680px) { .page-heading { flex-direction: column; } .filters, .metric-grid { grid-template-columns: 1fr 1fr; } }
</style>
