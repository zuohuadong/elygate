import { afterEach, describe, expect, test } from 'bun:test';
import {
	ApiError,
	SAVED_NOT_APPLIED_CODE,
	configureRequestErrorFormatter,
	configureSavedNotAppliedFormatter,
	getListPayload,
	isResponseUnloaded,
	isSavedNotAppliedError,
	requestJson,
	unloadedKeys,
} from './api';
import { displayError, reportMutationError } from './forms';

const originalFetch = globalThis.fetch;

afterEach(() => {
	globalThis.fetch = originalFetch;
	configureRequestErrorFormatter();
	configureSavedNotAppliedFormatter();
});

describe('requestJson', () => {
	test.each(['POST', 'PUT', 'PATCH', 'DELETE'])('sets JSON content type for bodyless %s', async (method) => {
		globalThis.fetch = (async (_path, init) => {
			expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');
			expect(init?.credentials).toBe('same-origin');
			return new Response(null, { status: 204 });
		}) as typeof fetch;
		await requestJson('/api/control-plane/test', { method });
	});

	test('preserves Headers and tuple header overrides', async () => {
		for (const headers of [new Headers({ 'X-Test': 'yes', Accept: 'text/plain' }), [['X-Test', 'yes'], ['Accept', 'text/plain']] as [string, string][]]) {
			globalThis.fetch = (async (_path, init) => {
				expect(new Headers(init?.headers).get('X-Test')).toBe('yes');
				expect(new Headers(init?.headers).get('Accept')).toBe('text/plain');
				return new Response('{}');
			}) as typeof fetch;
			await requestJson('/api/test', { headers });
		}
	});
	test('uses the active localized fallback for unstructured errors', async () => {
		configureRequestErrorFormatter((status) => `请求失败（HTTP ${status}）`);
		globalThis.fetch = (() => Promise.resolve(new Response('', { status: 503 }))) as typeof fetch;

		await expect(requestJson('/api/test')).rejects.toEqual(new ApiError(503, '请求失败（HTTP 503）'));
	});

	test('prefers a structured server error message', async () => {
		configureRequestErrorFormatter((status) => `Request failed (HTTP ${status})`);
		const payload = { error: 'Provider unavailable' };
		globalThis.fetch = (() => Promise.resolve(new Response(JSON.stringify(payload), {
			status: 502,
			headers: { 'Content-Type': 'application/json' },
		}))) as typeof fetch;

		await expect(requestJson('/api/test')).rejects.toEqual(new ApiError(502, 'Provider unavailable', payload));
	});

	test('extracts the nested Bifrost error message', async () => {
		const payload = {
			status_code: 409,
			error: { message: 'Provider is not healthy' },
		};
		globalThis.fetch = (async () => new Response(JSON.stringify({
			...payload,
		}), {
			status: 409,
			headers: { 'Content-Type': 'application/json' },
		})) as typeof fetch;

		await expect(requestJson('/api/test')).rejects.toEqual(new ApiError(409, 'Provider is not healthy', payload));
	});

	test('extracts saved_not_applied code and formats reload-failure warning', async () => {
		configureSavedNotAppliedFormatter(() => 'Saved, not applied yet. Refreshing list…');
		const nestedPayload = { error: { code: SAVED_NOT_APPLIED_CODE, message: 'Routing rule created, failed to reload.' } };
		globalThis.fetch = (async () => new Response(JSON.stringify(nestedPayload), {
			status: 500,
			headers: { 'Content-Type': 'application/json' },
		})) as typeof fetch;

		let caught: unknown;
		try {
			await requestJson('/api/routing/rules', { method: 'POST', body: '{}' });
		} catch (error) {
			caught = error;
		}
		expect(caught).toBeInstanceOf(ApiError);
		expect((caught as ApiError).code).toBe(SAVED_NOT_APPLIED_CODE);
		expect(isSavedNotAppliedError(caught)).toBe(true);
		expect(displayError(caught, 'Operation failed')).toBe('Saved, not applied yet. Refreshing list…');

		let refreshed = 0;
		const topLevel = new ApiError(500, 'Saved', { code: SAVED_NOT_APPLIED_CODE });
		expect(isSavedNotAppliedError(topLevel)).toBe(true);
		expect(reportMutationError(topLevel, 'Operation failed', () => { refreshed += 1; })).toBe('Saved, not applied yet. Refreshing list…');
		expect(refreshed).toBe(1);

		const ordinary = new ApiError(500, 'Database down', { error: { code: 'internal_error', message: 'Database down' } });
		expect(isSavedNotAppliedError(ordinary)).toBe(false);
		expect(reportMutationError(ordinary, 'Operation failed', () => { refreshed += 1; })).toBe('Database down');
		expect(refreshed).toBe(1);
	});
});

describe('saved-but-unloaded responses', () => {
	test('treats omitted or true loaded as applied, and flags false or partial bulk maps', () => {
		expect(isResponseUnloaded(undefined)).toBe(false);
		expect(isResponseUnloaded({ endpoint: { id: 'wh-1' }, secret: 'whsec_1' })).toBe(false);
		expect(isResponseUnloaded({ endpoint: { id: 'wh-1' }, loaded: true })).toBe(false);
		expect(isResponseUnloaded({ endpoint: { id: 'wh-1' }, secret: 'whsec_1', loaded: false })).toBe(true);
		expect(isResponseUnloaded({ loaded: { 'vk-1': true, 'vk-2': false } })).toBe(true);
		expect(unloadedKeys({ loaded: { 'vk-1': true, 'vk-2': false, 'vk-3': false } })).toEqual(['vk-2', 'vk-3']);
		expect(isResponseUnloaded({ loaded: { 'vk-1': true, 'vk-2': true } })).toBe(false);
		expect(unloadedKeys({ loaded: true })).toEqual([]);
	});
});

describe('getListPayload', () => {
	test('unwraps Bifrost management list responses used by the lightweight panel', () => {
		expect(getListPayload({ teams: [{ id: 'team-1' }] })).toEqual([{ id: 'team-1' }]);
		expect(getListPayload({ pricing_overrides: [{ id: 'price-1' }] })).toEqual([{ id: 'price-1' }]);
		expect(getListPayload({ endpoints: [{ id: 'webhook-1' }] })).toEqual([{ id: 'webhook-1' }]);
		expect(getListPayload({ sessions: [{ id: 'mcp-session-1' }] })).toEqual([{ id: 'mcp-session-1' }]);
	});
});
