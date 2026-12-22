import { afterEach, describe, expect, test } from 'bun:test';
import { bifrostDataProvider } from './data-provider';
import {
	availableVirtualKeyProviders,
	duplicateVirtualKeyProviders,
	hasOpenAIBaseURLVersionConflict,
	isMissingProviderKeyError,
	keyAdvancedForForm,
	networkConfigForForm,
	providerKeyModelAccess,
	providerKeyModelsForPayload,
	providerKeyValueCanBeEmpty,
	providerKeyValueForPayload,
	providerConfigsForForm,
	providerMaxRetriesForPayload,
	removedVirtualKeyProviderConfigCount,
	unavailableVirtualKeyProviders,
	unsupportedProviderConfigFields,
	virtualKeyAdvancedProviderFields,
	virtualKeyProviderConfigsForPayload,
	virtualKeyOwnerForForm,
	virtualKeyOwnerForPayload,
} from './resource-forms';

const originalFetch = globalThis.fetch;

function respond(payload: unknown): Promise<Response> {
	return Promise.resolve(new Response(JSON.stringify(payload), { status: 200, headers: { 'Content-Type': 'application/json' } }));
}

afterEach(() => { globalThis.fetch = originalFetch; });

describe('Bifrost DataProvider', () => {
	test('keeps each unchanged virtual-key owner out of update payloads', async () => {
		for (const type of ['team_id', 'customer_id', 'business_unit_id'] as const) {
			const original = { id: 'vk-1', [type]: 'owner-1' };
			const owner = virtualKeyOwnerForForm(original);
			expect(owner).toEqual({ type, id: 'owner-1' });
			let submitted = '';
			globalThis.fetch = ((_input, init) => { submitted = String(init?.body); return respond({ virtual_key: original }); }) as typeof fetch;
			await bifrostDataProvider.update({
				resource: 'virtual-keys', id: 'vk-1',
				variables: { name: 'renamed', ...virtualKeyOwnerForPayload(owner, original) },
			});
			expect(JSON.parse(submitted)).toEqual({ name: 'renamed' });
		}
	});

	test('switches between exclusive owner types and clears ownership explicitly', () => {
		for (const type of ['team_id', 'customer_id', 'business_unit_id'] as const) {
			for (const previousType of ['team_id', 'customer_id', 'business_unit_id'] as const) {
				expect(virtualKeyOwnerForPayload({ type, id: ' next ' }, { [previousType]: 'old' }))
					.toEqual({ [type]: 'next' });
			}
			expect(virtualKeyOwnerForPayload({ type: '', id: '' }, { [type]: 'old' }))
				.toEqual({ team_id: null, customer_id: null, business_unit_id: null });
			expect(virtualKeyOwnerForPayload({ type, id: 'new' }, null)).toEqual({ [type]: 'new' });
			expect(() => virtualKeyOwnerForPayload({ type, id: ' ' }, null)).toThrow('Owner ID is required');
		}
		expect(virtualKeyOwnerForPayload({ type: '', id: '' }, null)).toEqual({});
		expect(virtualKeyOwnerForForm({ team_id: ' ', customer_id: null })).toEqual({ type: '', id: '' });
		expect(() => virtualKeyOwnerForForm({ team_id: 'team', customer_id: 'customer' })).toThrow('at most one owner');
		expect(() => virtualKeyOwnerForForm({ business_unit_id: 123 })).toThrow('Invalid business_unit_id');
	});

	test('maps virtual-key pagination and total', async () => {
		let requested = '';
		globalThis.fetch = ((input) => { requested = String(input); return respond({ virtual_keys: [{ id: 'vk-1' }], total_count: 7 }); }) as typeof fetch;
		const result = await bifrostDataProvider.getList({ resource: 'virtual-keys', pagination: { current: 2, pageSize: 3 } });
		expect(requested).toBe('/api/governance/virtual-keys?limit=3&offset=3');
		expect(result.total).toBe(7);
		expect(result.data).toEqual([{ id: 'vk-1' }]);
	});

	test('encodes provider ids and sends complete update body', async () => {
		let requested = '';
		let body = '';
		globalThis.fetch = ((input, init) => { requested = String(input); body = String(init?.body); return respond({ name: 'open ai' }); }) as typeof fetch;
		const variables = { network_config: { max_retries: 1 }, concurrency_and_buffer_size: { concurrency: 2, buffer_size: 4 } };
		const result = await bifrostDataProvider.update({ resource: 'providers', id: 'open ai', variables });
		expect(requested).toBe('/api/providers/open%20ai');
		expect(JSON.parse(body)).toEqual(variables);
		expect(result.data.name).toBe('open ai');
	});

	test('unwraps virtual-key mutation responses', async () => {
		globalThis.fetch = (() => respond({ message: 'ok', virtual_key: { id: 'vk-2', name: 'production' } })) as typeof fetch;
		const result = await bifrostDataProvider.create({ resource: 'virtual-keys', variables: { name: 'production' } });
		expect(result.data).toEqual({ id: 'vk-2', name: 'production' });
	});

	test('preserves allow-all provider-key semantics when hydrating a virtual key form', () => {
		expect(providerConfigsForForm([{ id: 3, provider: 'openai', allow_all_keys: true, keys: [] }])).toEqual([
			{
				id: 3,
				provider: 'openai',
				weight: undefined,
				allowed_models: [],
				blacklisted_models: [],
				allow_all_keys: true,
				budgets: undefined,
				rate_limit: undefined,
			},
		]);
	});

	test('normalizes virtual-key provider routing modes without accepting response projections', () => {
		expect(virtualKeyProviderConfigsForPayload([
			{ provider: 'openai', allow_all_keys: true, key_ids: [] },
			{ provider: 'anthropic', key_ids: ['key-1'] },
		])).toEqual([
			{ provider: 'openai', allow_all_keys: true },
			{ provider: 'anthropic', key_ids: ['key-1'] },
		]);
		expect(() => virtualKeyProviderConfigsForPayload([{ provider: 'openai', keys: ['key-1'] }]))
			.toThrow('keys is response-only');
		expect(() => virtualKeyProviderConfigsForPayload([{ provider: 'openai', allow_all_keys: true, key_ids: ['key-1'] }]))
			.toThrow('allow_all_keys');
	});

	test('reports provider routing fields misplaced in virtual-key advanced JSON', () => {
		expect(virtualKeyAdvancedProviderFields({ allow_all_keys: true, key_ids: ['key-1'], description: 'ok' }))
			.toEqual(['allow_all_keys', 'key_ids']);
	});

	test('detects provider routes removed by a full virtual-key replacement', () => {
		expect(removedVirtualKeyProviderConfigCount(
			[{ id: 1, provider: 'openai' }, { id: 2, provider: 'anthropic' }],
			[{ id: 1, provider: 'openai', allow_all_keys: true }, { provider: 'gemini', key_ids: ['key-1'] }],
		)).toBe(1);
		expect(removedVirtualKeyProviderConfigCount([{ id: 1 }], [{ id: 1, provider: 'openai' }])).toBe(0);
	});

	test('prevents ambiguous duplicate provider routes without rewriting deny-all models', () => {
		const providers = [{ name: 'openai' }, { name: 'anthropic' }, { name: 'gemini' }];
		const routes = [
			{ provider: 'openai', allowed_models: [] },
			{ provider: 'anthropic', allowed_models: ['*'] },
			{ provider: 'openai', allowed_models: ['gpt-5'] },
		];
		expect(duplicateVirtualKeyProviders(routes)).toEqual(['openai']);
		expect(availableVirtualKeyProviders(providers, routes, 1)).toEqual([{ name: 'anthropic' }, { name: 'gemini' }]);
		expect(virtualKeyProviderConfigsForPayload([{ provider: 'openai', allowed_models: [] }]))
			.toEqual([{ provider: 'openai', allowed_models: [] }]);
		expect(() => virtualKeyProviderConfigsForPayload(
			[{ provider: 'openai', allowed_models: [] }],
			{ requireAllowedModels: true },
		)).toThrow('allowed_models');
		expect(virtualKeyProviderConfigsForPayload(
			[{ provider: 'openai', allowed_models: ['*'] }],
			{ requireAllowedModels: true },
		)).toEqual([{ provider: 'openai', allowed_models: ['*'] }]);
	});

	test('accepts retry values emitted by Svelte number inputs', () => {
		expect(providerMaxRetriesForPayload(2)).toBe(2);
		expect(providerMaxRetriesForPayload('1')).toBe(1);
		expect(providerMaxRetriesForPayload('')).toBeUndefined();
		expect(() => providerMaxRetriesForPayload(-1)).toThrow('non-negative integer');
		expect(() => providerMaxRetriesForPayload(1.5)).toThrow('non-negative integer');
	});

	test('preserves provider-specific key configuration in the advanced form', () => {
		const advanced = keyAdvancedForForm({
			id: 'key-1',
			name: 'primary',
			value: { value: 'sk-********' },
			aliases: { fast: { model: 'gpt-5' } },
			azure_key_config: { endpoint: { value: 'https://example.test' } },
			sagemaker_key_config: { region: { value: 'us-east-1' } },
			use_for_batch_api: false,
			status: 'active',
		});
		expect(advanced).toEqual({
			aliases: { fast: { model: 'gpt-5' } },
			azure_key_config: { endpoint: { value: 'https://example.test' } },
			sagemaker_key_config: { region: { value: 'us-east-1' } },
			use_for_batch_api: false,
		});
	});

	test('matches upstream providers that can use configuration or ambient credentials without a key value', () => {
		for (const provider of ['azure', 'bedrock', 'bedrock_mantle', 'databricks', 'ollama', 'sagemaker', 'sgl', 'vertex', 'vllm']) {
			expect(providerKeyValueCanBeEmpty({ name: provider }, {})).toBe(true);
		}
		for (const provider of ['openai', 'anthropic', 'cloudflare', '', 'bedrock-mantle']) {
			expect(providerKeyValueCanBeEmpty({ name: provider }, {})).toBe(false);
		}
	});

	test('uses the custom base provider and allows OAuth configuration without a static value', () => {
		const custom = { name: 'custom-cloud', custom_provider_config: { base_provider_type: 'sagemaker' } };
		expect(providerKeyValueCanBeEmpty(custom, {})).toBe(true);
		expect(providerKeyValueCanBeEmpty({ name: 'sagemaker', custom_provider_config: { base_provider_type: 'openai' } }, {})).toBe(false);
		expect(providerKeyValueCanBeEmpty({ name: 'openai' }, { oauth_key_config: { grant_type: 'client_credentials' } })).toBe(true);
		expect(providerKeyValueCanBeEmpty({ name: 'openai' }, { oauth_key_config: null })).toBe(false);
		expect(providerKeyValueCanBeEmpty({ name: 'openai' }, { oauth_key_config: [] })).toBe(false);
	});

	test('preserves omitted values but permits an explicit authentication change without mutating stored metadata', () => {
		// Cases: new ambient key / existing masked reference / explicit clear / replacement / JSON reference.
		const stored = { value: { value: '********', type: 'env', ref: 'env.PROVIDER_TOKEN' } };
		expect(providerKeyValueForPayload('', {}, null)).toBeUndefined();
		expect(JSON.parse(JSON.stringify({ value: providerKeyValueForPayload('', {}, null) }))).toEqual({});
		expect(providerKeyValueForPayload(' ', {}, stored)).toBe(stored.value);
		expect(providerKeyValueForPayload('', { value: { value: '' } }, stored)).toEqual({ value: '' });
		expect(providerKeyValueForPayload(' replacement ', { value: { value: '' } }, stored)).toEqual({ value: 'replacement' });
		expect(providerKeyValueForPayload('', { value: 'env.REPLACEMENT_TOKEN' }, stored)).toBe('env.REPLACEMENT_TOKEN');
		expect(stored.value).toEqual({ value: '********', type: 'env', ref: 'env.PROVIDER_TOKEN' });
	});

	test('retains every documented provider-specific key config when editing or revalidating', async () => {
		const schema = await Bun.file(new URL('../../../docs/openapi/openapi.json', import.meta.url)).json();
		const sections = Object.keys(schema.components.schemas.Key.properties).filter((field) => field.endsWith('_key_config'));
		expect(sections).toContain('sagemaker_key_config');
		for (const section of [...sections, 'databricks_key_config']) {
			const key = { [section]: { region: { value: 'us-east-1', ref: 'env.AWS_REGION', type: 'env' } } };
			expect(keyAdvancedForForm(key)).toEqual(key);
		}
		expect(keyAdvancedForForm({ use_openai_endpoints: false })).toEqual({ use_openai_endpoints: false });
	});

	test('reports provider JSON fields that the management API would otherwise discard', () => {
		expect(unsupportedProviderConfigFields('openai', { disable_store: false, base_url: 'https://example.com', api_key: 'secret', model: 'gpt-4o' }))
			.toEqual(['api_key', 'base_url', 'model']);
		expect(unsupportedProviderConfigFields('network', { base_url: 'https://example.com' })).toEqual([]);
		expect(unsupportedProviderConfigFields('custom', { base_provider_type: 'openai', is_key_less: false })).toEqual([]);
	});

	test('rejects an OpenAI-compatible base URL that already ends in /v1', () => {
		expect(hasOpenAIBaseURLVersionConflict(
			{ base_url: 'https://api.example.com/v1/' },
			{ base_provider_type: 'openai' },
		)).toBeTrue();
		expect(hasOpenAIBaseURLVersionConflict(
			{ base_url: 'https://api.example.com/gateway' },
			{ base_provider_type: 'openai' },
		)).toBeFalse();
		expect(hasOpenAIBaseURLVersionConflict(
			{ base_url: 'https://api.example.com/v1/' },
			{ base_provider_type: 'anthropic' },
		)).toBeFalse();
	});

	test('normalizes an empty provider-key model list to the explicit wildcard', () => {
		expect(providerKeyModelsForPayload('')).toEqual(['*']);
		expect(providerKeyModelsForPayload(' gpt-4o, claude-sonnet ')).toEqual(['gpt-4o', 'claude-sonnet']);
		expect(providerKeyModelAccess([])).toBe('none');
		expect(providerKeyModelAccess(['*'])).toBe('all');
		expect(providerKeyModelAccess(['gpt-4o'])).toBe('limited');
	});

	test('treats a missing key on delete as an idempotent result', () => {
		expect(isMissingProviderKeyError({ status: 404 })).toBeTrue();
		expect(isMissingProviderKeyError({ status: 500 })).toBeFalse();
	});

	test('marks virtual-key provider routes unavailable when a provider is missing or unhealthy', () => {
		const configs = [{ provider: 'healthy' }, { provider: 'broken' }, { provider: 'missing' }];
		const providers = [
			{ name: 'healthy', provider_status: 'active' },
			{ name: 'broken', provider_status: 'error' },
		];
		expect(unavailableVirtualKeyProviders(configs, providers)).toEqual(['broken', 'missing']);
	});

	test('strips response-only extra_headers_secret_vars and extracts max_retries when loading network config for edit', () => {
		const result = networkConfigForForm({
			base_url: 'https://api.example.com',
			max_retries: 2,
			extra_headers: { 'User-Agent': '<REDACTED>', originator: '<REDACTED>' },
			extra_headers_secret_vars: {
				'User-Agent': { value: '<REDACTED>', type: 'plain_text' },
				originator: { value: '<REDACTED>', type: 'plain_text' },
			},
		});
		expect(result.maxRetries).toBe('2');
		expect(result.network).toEqual({
			base_url: 'https://api.example.com',
			extra_headers: { 'User-Agent': '<REDACTED>', originator: '<REDACTED>' },
		});
		expect(unsupportedProviderConfigFields('network', result.network)).toEqual([]);
	});
});
