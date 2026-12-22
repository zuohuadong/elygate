import { describe, expect, test } from 'bun:test';
import { pluginConfigForMutation, pluginFromMutationResponse, vectorStoreDraft, vectorStorePayload } from './caching-config';

describe('caching plugin mutations', () => {
	test('unwraps the plugin returned by create and update responses', () => {
		const enabled = pluginFromMutationResponse({ message: 'updated', plugin: { name: 'semantic_cache', enabled: true, config: { ttl: 30 } } });
		expect(enabled.name).toBe('semantic_cache');
		expect(enabled.enabled).toBe(true);

		const disabled = pluginFromMutationResponse({ message: 'updated', plugin: { name: 'semantic_cache', enabled: false, config: { ttl: 30 } } });
		expect(disabled.enabled).toBe(false);
	});

	test('rejects acknowledgement-only responses instead of silently disabling the editor', () => {
		expect(() => pluginFromMutationResponse({ message: 'updated' })).toThrow('invalid-plugin-response');
	});

	test('preserves a redacted pgvector connection string when only the schema changes', () => {
		const previous = {
			enabled: true,
			type: 'pgvector' as const,
			supported: true,
			config: { connection_string: { value: '<REDACTED>' }, schema: 'old_vectors' },
			runtime_connected: false,
			restart_required: false,
			editable: true,
			managed_by: 'database' as const,
		};
		const draft = vectorStoreDraft(previous);
		expect(vectorStorePayload({ ...draft, schema: 'new_vectors' }, previous)).toEqual({
			enabled: true,
			type: 'pgvector',
			config: { connection_string: { value: '<REDACTED>' }, schema: 'new_vectors' },
		});
	});

	test('preserves a secret reference without exposing its resolved value', () => {
		const previous = {
			enabled: true,
			type: 'pgvector' as const,
			supported: true,
			config: { connection_string: { value: '', ref: 'env.PGVECTOR_DSN', type: 'env' }, schema: 'bifrost_vectors' },
			runtime_connected: true,
			restart_required: false,
			editable: true,
			managed_by: 'database' as const,
		};
		const draft = vectorStoreDraft(previous);
		expect(draft.connectionString).toBe('<REDACTED>');
		expect(vectorStorePayload(draft, previous).config).toEqual({
			connection_string: previous.config.connection_string,
			schema: 'bifrost_vectors',
		});
	});

	test('does not present an empty plaintext secret as an existing connection', () => {
		const config = {
			enabled: false,
			type: 'pgvector' as const,
			supported: true,
			config: { connection_string: { value: '', type: 'plain_text' }, schema: 'bifrost_vectors' },
			runtime_connected: false,
			restart_required: false,
			editable: true,
			managed_by: 'database' as const,
		};

		expect(vectorStoreDraft(config).connectionString).toBe('');
	});


	test('round-trips a sqlite vector store without a connection string', () => {
		const previous = {
			enabled: true,
			type: 'sqlite',
			supported: true,
			config: { path: '/app/data/elygate.db' },
			runtime_connected: true,
			restart_required: false,
			editable: true,
			managed_by: 'database' as const,
		};
		const draft = vectorStoreDraft(previous);
		expect(draft.type).toBe('sqlite');
		expect(draft.path).toBe('/app/data/elygate.db');
		expect(vectorStorePayload(draft, previous)).toEqual({
			enabled: true,
			type: 'sqlite',
			config: { path: '/app/data/elygate.db' },
		});
	});
	test('round-trips pgvector pool isolation settings and omits blank overrides', () => {
		const previous = {
			enabled: true,
			type: 'pgvector' as const,
			supported: true,
			config: {
				connection_string: { value: '<REDACTED>' },
				schema: 'bifrost_vectors',
				max_conns: 12,
				min_conns: 2,
				connect_timeout: '3s',
				statement_timeout: '10s',
				max_conn_lifetime: '20m',
				max_conn_idle_time: '4m',
			},
			runtime_connected: true,
			restart_required: false,
			editable: true,
			managed_by: 'database' as const,
		};
		const draft = vectorStoreDraft(previous);
		expect(draft.maxConns).toBe('12');
		expect(draft.minConns).toBe('2');
		expect(draft.statementTimeout).toBe('10s');
		expect(vectorStorePayload(draft, previous)).toEqual({
			enabled: true,
			type: 'pgvector',
			config: {
				connection_string: { value: '<REDACTED>' },
				schema: 'bifrost_vectors',
				max_conns: 12,
				min_conns: 2,
				connect_timeout: '3s',
				statement_timeout: '10s',
				max_conn_lifetime: '20m',
				max_conn_idle_time: '4m',
			},
		});
		expect(vectorStorePayload({ ...draft, maxConns: '', minConns: '', statementTimeout: '' }, previous).config).toEqual({
			connection_string: { value: '<REDACTED>' },
			schema: 'bifrost_vectors',
			connect_timeout: '3s',
			max_conn_lifetime: '20m',
			max_conn_idle_time: '4m',
		});
	});

	test('disables a broken plugin without validating the editor draft', () => {
		const storedConfig = { ttl: -1, threshold: 2 };
		let draftBuilt = false;
		const selected = pluginConfigForMutation(false, storedConfig, () => {
			draftBuilt = true;
			throw new Error('invalid editor draft');
		});

		expect(selected).toEqual(storedConfig);
		expect(draftBuilt).toBe(false);
	});

	test('keeps cache settings save available while the vector store is disconnected', async () => {
		const source = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		expect(source).not.toContain('disabled={isSaving || isLoading || !vectorStoreConnected}');
		expect(source).toContain('elygate.restartInstructions');
	});

	test('explains why enabling the cache is unavailable', async () => {
		const source = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		expect(source).toContain('cacheEnableBlocked');
		expect(source).toContain('class="toggle-hint"');
	});
});
