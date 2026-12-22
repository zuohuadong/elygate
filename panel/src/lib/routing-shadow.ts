import { requestJson } from './api';

export interface RoutingShadowDecisionSnapshot {
	matched_rule_id?: string;
	matched_rule_name?: string;
	provider?: string;
	model?: string;
	key_id?: string;
	fallbacks?: string[];
	ttft_timeout_ms?: number;
}

export interface RoutingShadowReportItem {
	timestamp: string;
	request_type: string;
	provider: string;
	model: string;
	virtual_key_id?: string;
	match: boolean;
	candidate_error?: string;
	live?: RoutingShadowDecisionSnapshot | null;
	candidate?: RoutingShadowDecisionSnapshot | null;
}

export interface RoutingShadowStatus {
	active: boolean;
	version_id?: string;
	version_name?: string;
	sample_rate: number;
	queue_size: number;
	total_reports: number;
	match_count: number;
	mismatch_count: number;
	error_count: number;
	reports: RoutingShadowReportItem[];
}

export interface ConfigureRoutingShadowInput {
	versionId: string;
	sampleRate: number;
	queueSize: number;
}

export class RoutingShadowInputError extends Error {
	code: 'version-required' | 'sample-rate' | 'queue-size';

	constructor(code: 'version-required' | 'sample-rate' | 'queue-size') {
		super(code);
		this.code = code;
	}
}

export const ROUTING_SHADOW_PATH = '/api/control-plane/routing/shadow';

export function buildRoutingShadowPayload(input: ConfigureRoutingShadowInput): {
	version_id: string;
	sample_rate: number;
	queue_size: number;
} {
	const versionId = input.versionId.trim();
	if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(versionId)) {
		throw new RoutingShadowInputError('version-required');
	}
	if (!Number.isFinite(input.sampleRate) || input.sampleRate <= 0 || input.sampleRate > 1) {
		throw new RoutingShadowInputError('sample-rate');
	}
	const queueSize = Number.isFinite(input.queueSize) ? Math.trunc(input.queueSize) : 0;
	if (queueSize < 1 || queueSize > 4096) {
		throw new RoutingShadowInputError('queue-size');
	}
	return {
		version_id: versionId,
		sample_rate: Number(input.sampleRate.toFixed(4)),
		queue_size: queueSize,
	};
}

export function normalizeRoutingShadowStatus(raw: unknown): RoutingShadowStatus {
	const record = typeof raw === 'object' && raw !== null ? (raw as Record<string, unknown>) : {};
	const rawReports = Array.isArray(record.reports) ? record.reports : [];
	return {
		active: record.active === true,
		version_id: typeof record.version_id === 'string' ? record.version_id : undefined,
		version_name: typeof record.version_name === 'string' ? record.version_name : undefined,
		sample_rate: typeof record.sample_rate === 'number' && Number.isFinite(record.sample_rate) ? record.sample_rate : 0,
		queue_size: typeof record.queue_size === 'number' && Number.isFinite(record.queue_size) ? record.queue_size : 0,
		total_reports: typeof record.total_reports === 'number' && Number.isFinite(record.total_reports) ? record.total_reports : 0,
		match_count: typeof record.match_count === 'number' && Number.isFinite(record.match_count) ? record.match_count : 0,
		mismatch_count: typeof record.mismatch_count === 'number' && Number.isFinite(record.mismatch_count) ? record.mismatch_count : 0,
		error_count: typeof record.error_count === 'number' && Number.isFinite(record.error_count) ? record.error_count : 0,
		reports: rawReports.filter((item): item is RoutingShadowReportItem => typeof item === 'object' && item !== null),
	};
}

export function shadowMatchRate(status: RoutingShadowStatus): string {
	if (!status.total_reports) return '—';
	return `${((status.match_count / status.total_reports) * 100).toFixed(1)}%`;
}

export function formatShadowDecision(decision?: RoutingShadowDecisionSnapshot | null): string {
	if (!decision) return '—';
	const target = [decision.provider || '*', decision.model || '*'].join('/');
	const rule = decision.matched_rule_name || decision.matched_rule_id || 'default';
	return decision.key_id ? `${rule} → ${target} (#${decision.key_id.slice(0, 8)})` : `${rule} → ${target}`;
}

export async function fetchRoutingShadowStatus(signal?: AbortSignal): Promise<RoutingShadowStatus> {
	const payload = await requestJson<unknown>(ROUTING_SHADOW_PATH, { signal });
	return normalizeRoutingShadowStatus(payload);
}

export async function saveRoutingShadowConfig(input: ConfigureRoutingShadowInput, signal?: AbortSignal): Promise<RoutingShadowStatus> {
	const payload = buildRoutingShadowPayload(input);
	const response = await requestJson<unknown>(ROUTING_SHADOW_PATH, {
		method: 'PUT',
		headers: { 'Content-Type': 'application/json' },
		body: JSON.stringify(payload),
		signal,
	});
	return normalizeRoutingShadowStatus(response);
}

export async function stopRoutingShadow(signal?: AbortSignal): Promise<RoutingShadowStatus> {
	const response = await requestJson<unknown>(ROUTING_SHADOW_PATH, {
		method: 'DELETE',
		headers: { 'Content-Type': 'application/json' },
		body: '{}',
		signal,
	});
	return normalizeRoutingShadowStatus(response);
}
