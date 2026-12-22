import { getObjectPayload, isJsonRecord, type JsonRecord } from './api';

export interface VectorStoreConfigResponse {
	enabled: boolean;
	type: string;
	config?: {
		connection_string?: { value?: string; ref?: string; type?: string };
		schema?: string;
		path?: string;
		max_conns?: number;
		min_conns?: number;
		max_conn_lifetime?: string;
		max_conn_idle_time?: string;
		connect_timeout?: string;
		statement_timeout?: string;
	};
	supported: boolean;
	runtime_connected: boolean;
	restart_required: boolean;
	restart_reason?: string;
	editable: boolean;
	managed_by: 'database' | 'config.json';
	management_message?: string;
}

export type VectorStoreDraftType = 'pgvector' | 'sqlite';

export interface VectorStoreDraft {
	enabled: boolean;
	type: VectorStoreDraftType;
	connectionString: string;
	schema: string;
	path: string;
	maxConns: string;
	minConns: string;
	maxConnLifetime: string;
	maxConnIdleTime: string;
	connectTimeout: string;
	statementTimeout: string;
}

export function pluginFromMutationResponse(value: unknown): JsonRecord {
	const plugin = getObjectPayload(value, 'plugin');
	if (!isJsonRecord(plugin) || typeof plugin.name !== 'string') throw new Error('invalid-plugin-response');
	return plugin;
}

export function pluginConfigForMutation(enabled: boolean, storedConfig: unknown, buildDraft: () => JsonRecord): JsonRecord {
	if (!enabled && isJsonRecord(storedConfig)) return storedConfig;
	return buildDraft();
}

function optionalIntString(value: unknown): string {
	return typeof value === 'number' && Number.isFinite(value) && value > 0 ? String(value) : '';
}

function optionalMinIntString(value: unknown): string {
	return typeof value === 'number' && Number.isFinite(value) && value >= 0 ? String(value) : '';
}

export function vectorStoreDraft(config: VectorStoreConfigResponse): VectorStoreDraft {
	const connection = config.config?.connection_string;
	const hasStoredConnection = Boolean(connection && (connection.value || connection.ref));
	return {
		enabled: config.enabled,
		type: config.type === 'sqlite' ? 'sqlite' : 'pgvector',
		connectionString: hasStoredConnection ? '<REDACTED>' : '',
		schema: config.config?.schema?.trim() || 'bifrost_vectors',
		path: config.config?.path?.trim() || '',
		maxConns: optionalIntString(config.config?.max_conns),
		minConns: optionalMinIntString(config.config?.min_conns),
		maxConnLifetime: config.config?.max_conn_lifetime?.trim() || '',
		maxConnIdleTime: config.config?.max_conn_idle_time?.trim() || '',
		connectTimeout: config.config?.connect_timeout?.trim() || '',
		statementTimeout: config.config?.statement_timeout?.trim() || '',
	};
}

function parseOptionalPoolInt(raw: string): number | undefined {
	const trimmed = String(raw ?? '').trim();
	if (!trimmed) return undefined;
	if (!/^\d+$/.test(trimmed)) return undefined;
	return Number.parseInt(trimmed, 10);
}

export function vectorStorePayload(draft: VectorStoreDraft, previous: VectorStoreConfigResponse): JsonRecord {
	if (draft.type === 'sqlite') {
		return {
			enabled: draft.enabled,
			type: 'sqlite',
			config: {
				path: draft.path.trim() || previous.config?.path || '',
			},
		};
	}
	const connectionString = draft.connectionString.trim();
	const pgConfig: JsonRecord = {
		connection_string: connectionString === '<REDACTED>' ? previous.config?.connection_string : { value: connectionString },
		schema: draft.schema.trim() || 'bifrost_vectors',
	};
	const maxConns = parseOptionalPoolInt(draft.maxConns);
	if (maxConns !== undefined) pgConfig.max_conns = maxConns;
	const minConns = parseOptionalPoolInt(draft.minConns);
	if (minConns !== undefined) pgConfig.min_conns = minConns;
	if (draft.maxConnLifetime.trim()) pgConfig.max_conn_lifetime = draft.maxConnLifetime.trim();
	if (draft.maxConnIdleTime.trim()) pgConfig.max_conn_idle_time = draft.maxConnIdleTime.trim();
	if (draft.connectTimeout.trim()) pgConfig.connect_timeout = draft.connectTimeout.trim();
	if (draft.statementTimeout.trim()) pgConfig.statement_timeout = draft.statementTimeout.trim();
	return {
		enabled: draft.enabled,
		type: 'pgvector',
		config: pgConfig,
	};
}
