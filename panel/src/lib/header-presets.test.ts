import { describe, expect, test } from 'bun:test';
import {
	applyHeaderPreset,
	applyHeaderPresetToHeadersJson,
	applyHeaderPresetToNetworkJson,
	clearHeaderPresetFromHeadersJson,
	clearHeaderPresetFromNetworkJson,
	clearManagedDisguiseHeaders,
	detectHeaderPreset,
	FALLBACK_HEADER_PRESETS,
	isRedactedHeaderValue,
	normalizeHeaderPresetsResponse,
} from './header-presets';

describe('header disguise presets', () => {
	const byId = new Map(FALLBACK_HEADER_PRESETS.map((preset) => [preset.id, preset]));

	test('stays in sync with Go backend DefaultHeaderDisguisePresets', async () => {
		const goSource = await Bun.file(new URL('../../../transports/bifrost-http/handlers/header_presets.go', import.meta.url)).text();
		for (const preset of FALLBACK_HEADER_PRESETS) {
			expect(goSource).toContain(`ID:                   "${preset.id}"`);
			expect(goSource).toContain(`Name:                 "${preset.name}"`);
			for (const [key, value] of Object.entries(preset.headers)) {
				expect(goSource).toContain(`"${key}"`);
				expect(goSource).toContain(`"${value}"`);
			}
		}
	});

	test('normalizes valid API responses and falls back on malformed payloads', () => {
		expect(normalizeHeaderPresetsResponse(null)).toEqual(FALLBACK_HEADER_PRESETS);
		expect(normalizeHeaderPresetsResponse({ presets: [{ id: 'bad' }] })).toEqual(FALLBACK_HEADER_PRESETS);
		const normalized = normalizeHeaderPresetsResponse({
			presets: [
				{
					id: 'codex',
					name: 'Codex CLI',
					description_zh: 'desc zh',
					description_en: 'desc en',
					recommended_providers: ['openai'],
					headers: { 'User-Agent': 'codex_cli_rs/1.0.0', originator: 'codex_cli_rs' },
				},
			],
		});
		expect(normalized).toHaveLength(1);
		expect(normalized[0].headers.originator).toBe('codex_cli_rs');
	});

	test('applies codex and switches to zcode without leaking stale disguise headers while preserving custom headers', () => {
		const codex = byId.get('codex')!;
		const zcode = byId.get('zcode')!;

		const withCodex = applyHeaderPreset(
			{
				'X-Tenant': 'acme',
				Authorization: { value: '********', type: 'plain_text' },
				'user-agent': 'old-agent',
			},
			codex,
		);
		expect(withCodex).toEqual({
			'X-Tenant': 'acme',
			Authorization: { value: '********', type: 'plain_text' },
			'User-Agent': codex.headers['User-Agent'],
			originator: 'codex_cli_rs',
		});

		const switchedToZcode = applyHeaderPreset(withCodex, zcode);
		expect(switchedToZcode).toEqual({
			'X-Tenant': 'acme',
			Authorization: { value: '********', type: 'plain_text' },
			'User-Agent': zcode.headers['User-Agent'],
			'X-Title': 'Z Code@electron',
			'X-ZCode-App-Version': '1.0.0',
		});
		expect(switchedToZcode.originator).toBeUndefined();

		const cleared = clearManagedDisguiseHeaders(switchedToZcode);
		expect(cleared).toEqual({
			'X-Tenant': 'acme',
			Authorization: { value: '********', type: 'plain_text' },
		});
	});

	test('detects plaintext presets accurately and handles redacted backend headers safely', () => {
		const codexDesktop = byId.get('codex-desktop')!;
		const detectedDesktop = detectHeaderPreset(codexDesktop.headers);
		expect(detectedDesktop.presetId).toBe('codex-desktop');
		expect(detectedDesktop.exactValueMatch).toBeTrue();

		const zcode = byId.get('zcode')!;
		const detectedZcode = detectHeaderPreset(zcode.headers);
		expect(detectedZcode.presetId).toBe('zcode');
		expect(detectedZcode.exactValueMatch).toBeTrue();

		const redactedZcode = detectHeaderPreset({
			'User-Agent': '<REDACTED>',
			'X-Title': '<REDACTED>',
			'X-ZCode-App-Version': '<REDACTED>',
		});
		expect(redactedZcode.presetId).toBe('zcode');
		expect(redactedZcode.exactValueMatch).toBeFalse();
		expect(redactedZcode.hasRedactedValues).toBeTrue();

		const redactedCodex = detectHeaderPreset({
			'User-Agent': '<REDACTED>',
			originator: '<REDACTED>',
		});
		expect(redactedCodex.presetId).toBe('codex');
		expect(redactedCodex.presetName).toBe('Codex');
		expect(redactedCodex.exactValueMatch).toBeFalse();

		// OpenCode and Cursor share identical header keys (User-Agent, X-Title, HTTP-Referer);
		// when values are redacted we must not misidentify one as the other.
		const redactedAmbiguous = detectHeaderPreset({
			'User-Agent': '<REDACTED>',
			'X-Title': '<REDACTED>',
			'HTTP-Referer': '<REDACTED>',
		});
		expect(redactedAmbiguous.presetId).toBeNull();
		expect(redactedAmbiguous.managedHeaderNames).toEqual(['User-Agent', 'X-Title', 'HTTP-Referer']);
	});

	test('recognizes redacted placeholders and SecretVar objects', () => {
		expect(isRedactedHeaderValue('<REDACTED>')).toBeTrue();
		expect(isRedactedHeaderValue('********')).toBeTrue();
		expect(isRedactedHeaderValue({ value: '<REDACTED>', type: 'plain_text' })).toBeTrue();
		expect(isRedactedHeaderValue({ value: '********', type: 'plain_text' })).toBeTrue();
		expect(isRedactedHeaderValue('codex_cli_rs/0.114.0')).toBeFalse();
	});

	test('updates provider network JSON while preserving base_url and clears cleanly', () => {
		const zcode = byId.get('zcode')!;
		const updated = applyHeaderPresetToNetworkJson(
			JSON.stringify({ base_url: 'https://open.bigmodel.cn/api/anthropic', extra_headers: { 'X-Custom': '1' } }),
			zcode,
		);
		const parsed = JSON.parse(updated);
		expect(parsed.base_url).toBe('https://open.bigmodel.cn/api/anthropic');
		expect(parsed.extra_headers['X-Custom']).toBe('1');
		expect(parsed.extra_headers['X-ZCode-App-Version']).toBe('1.0.0');

		const clearedWithCustom = JSON.parse(clearHeaderPresetFromNetworkJson(updated));
		expect(clearedWithCustom).toEqual({
			base_url: 'https://open.bigmodel.cn/api/anthropic',
			extra_headers: { 'X-Custom': '1' },
		});

		const emptyResult = clearHeaderPresetFromNetworkJson(
			applyHeaderPresetToNetworkJson('', byId.get('codex')!),
		);
		expect(emptyResult).toBe('');
	});

	test('updates relay extra_headers JSON cleanly', () => {
		const codex = byId.get('codex')!;
		const applied = applyHeaderPresetToHeadersJson('{"X-Tenant":"acme"}', codex);
		expect(JSON.parse(applied)).toEqual({
			'X-Tenant': 'acme',
			'User-Agent': codex.headers['User-Agent'],
			originator: 'codex_cli_rs',
		});

		const cleared = clearHeaderPresetFromHeadersJson(applied);
		expect(JSON.parse(cleared)).toEqual({ 'X-Tenant': 'acme' });
	});
});
