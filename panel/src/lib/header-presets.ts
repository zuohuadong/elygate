export interface HeaderDisguisePreset {
	id: string;
	name: string;
	description_zh: string;
	description_en: string;
	recommended_providers: string[];
	headers: Record<string, string>;
}

export interface HeaderPresetDetection {
	presetId: string | null;
	presetName: string | null;
	exactValueMatch: boolean;
	hasRedactedValues: boolean;
	headerNames: string[];
	managedHeaderNames: string[];
}

export const FALLBACK_HEADER_PRESETS: HeaderDisguisePreset[] = [
	{
		id: 'codex',
		name: 'Codex CLI',
		description_zh: '伪装为官方 Codex CLI（codex_cli_rs）客户端请求头与 originator。',
		description_en: 'Disguise upstream requests as official Codex CLI (codex_cli_rs).',
		recommended_providers: ['openai', 'azure', 'custom'],
		headers: {
			'User-Agent': 'codex_cli_rs/0.114.0 (Mac OS 15.3.0; arm64) xterm-256color',
			originator: 'codex_cli_rs',
		},
	},
	{
		id: 'codex-desktop',
		name: 'Codex Desktop',
		description_zh: '伪装为官方 Codex Desktop 桌面端请求头与 originator。',
		description_en: 'Disguise upstream requests as official Codex Desktop.',
		recommended_providers: ['openai', 'custom'],
		headers: {
			'User-Agent': 'codex_cli_rs/0.125.0 (Mac OS 15.3.0; arm64) xterm-256color',
			originator: 'Codex Desktop',
		},
	},
	{
		id: 'zcode',
		name: 'ZCode',
		description_zh: '伪装为智谱 ZCode 桌面端（Electron UA、X-Title 与 X-ZCode-App-Version）。',
		description_en: 'Disguise upstream requests as ZCode desktop client (Electron UA, X-Title, X-ZCode-App-Version).',
		recommended_providers: ['anthropic', 'openai', 'zai', 'custom'],
		headers: {
			'User-Agent': 'ZCode/1.0.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Electron/34.0.0 Chrome/132.0.0.0 Safari/537.36',
			'X-Title': 'Z Code@electron',
			'X-ZCode-App-Version': '1.0.0',
		},
	},
	{
		id: 'claude-code',
		name: 'Claude Code',
		description_zh: '伪装为 Anthropic Claude Code CLI（claude-cli UA、x-app 与 x-stainless-* 指纹头）。',
		description_en: 'Disguise upstream requests as Anthropic Claude Code CLI (claude-cli UA, x-app, x-stainless-* headers).',
		recommended_providers: ['anthropic', 'custom'],
		headers: {
			'User-Agent': 'claude-cli/2.1.42 (external, cli)',
			'x-app': 'cli',
			'x-stainless-lang': 'js',
			'x-stainless-package-version': '0.52.0',
			'x-stainless-os': 'MacOS',
			'x-stainless-arch': 'arm64',
			'x-stainless-runtime': 'node',
			'x-stainless-runtime-version': 'v22.14.0',
		},
	},
	{
		id: 'opencode',
		name: 'OpenCode',
		description_zh: '伪装为 OpenCode 客户端（User-Agent、X-Title 与 HTTP-Referer）。',
		description_en: 'Disguise upstream requests as OpenCode client (User-Agent, X-Title, HTTP-Referer).',
		recommended_providers: ['opencode', 'openai', 'anthropic', 'custom'],
		headers: {
			'User-Agent': 'opencode/1.0.0',
			'X-Title': 'OpenCode',
			'HTTP-Referer': 'https://opencode.ai/',
		},
	},
	{
		id: 'cursor',
		name: 'Cursor',
		description_zh: '伪装为 Cursor 编辑器客户端（User-Agent、X-Title 与 HTTP-Referer）。',
		description_en: 'Disguise upstream requests as Cursor editor client (User-Agent, X-Title, HTTP-Referer).',
		recommended_providers: ['openai', 'anthropic', 'custom'],
		headers: {
			'User-Agent': 'Cursor/1.0.0',
			'X-Title': 'Cursor',
			'HTTP-Referer': 'https://cursor.com/',
		},
	},
];

function isRecord(value: unknown): value is Record<string, unknown> {
	return !!value && typeof value === 'object' && !Array.isArray(value);
}

export function managedDisguiseHeaderKeys(presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS): Set<string> {
	const keys = new Set<string>();
	for (const preset of presets) {
		for (const key of Object.keys(preset.headers)) {
			keys.add(key.trim().toLowerCase());
		}
	}
	return keys;
}

export const MANAGED_DISGUISE_HEADER_KEYS: ReadonlySet<string> = managedDisguiseHeaderKeys(FALLBACK_HEADER_PRESETS);

export function normalizeHeaderPresetsResponse(payload: unknown): HeaderDisguisePreset[] {
	if (!isRecord(payload) || !Array.isArray(payload.presets)) {
		return FALLBACK_HEADER_PRESETS;
	}
	const valid: HeaderDisguisePreset[] = [];
	for (const item of payload.presets) {
		if (!isRecord(item) || typeof item.id !== 'string' || typeof item.name !== 'string' || !isRecord(item.headers)) {
			continue;
		}
		const headers: Record<string, string> = {};
		for (const [k, v] of Object.entries(item.headers)) {
			if (typeof v === 'string' && k.trim()) {
				headers[k] = v;
			}
		}
		if (!Object.keys(headers).length) continue;
		valid.push({
			id: item.id,
			name: item.name,
			description_zh: typeof item.description_zh === 'string' ? item.description_zh : item.name,
			description_en: typeof item.description_en === 'string' ? item.description_en : item.name,
			recommended_providers: Array.isArray(item.recommended_providers)
				? item.recommended_providers.map(String).filter(Boolean)
				: [],
			headers,
		});
	}
	return valid.length > 0 ? valid : FALLBACK_HEADER_PRESETS;
}

export function isRedactedHeaderValue(value: unknown): boolean {
	if (typeof value === 'string') {
		const trimmed = value.trim();
		return trimmed.toUpperCase() === '<REDACTED>' || /^\*{4,}$/.test(trimmed);
	}
	if (isRecord(value) && typeof value.value === 'string') {
		const trimmed = value.value.trim();
		return trimmed.toUpperCase() === '<REDACTED>' || /^\*{4,}$/.test(trimmed);
	}
	return false;
}

function headerValueAsString(value: unknown): string | null {
	if (typeof value === 'string') return value;
	if (isRecord(value) && typeof value.value === 'string') return value.value;
	return null;
}

export function clearManagedDisguiseHeaders(
	existing: Record<string, unknown>,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): Record<string, unknown> {
	const managed = managedDisguiseHeaderKeys(presets);
	const next: Record<string, unknown> = {};
	for (const [key, value] of Object.entries(existing)) {
		if (!managed.has(key.trim().toLowerCase())) {
			next[key] = value;
		}
	}
	return next;
}

export function applyHeaderPreset(
	existing: Record<string, unknown>,
	preset: HeaderDisguisePreset,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): Record<string, unknown> {
	const next = clearManagedDisguiseHeaders(existing, presets);
	for (const [key, value] of Object.entries(preset.headers)) {
		const lower = key.trim().toLowerCase();
		for (const existingKey of Object.keys(next)) {
			if (existingKey.trim().toLowerCase() === lower) {
				delete next[existingKey];
			}
		}
		next[key] = value;
	}
	return next;
}

export function detectHeaderPreset(
	headers: unknown,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): HeaderPresetDetection {
	if (!isRecord(headers)) {
		return {
			presetId: null,
			presetName: null,
			exactValueMatch: false,
			hasRedactedValues: false,
			headerNames: [],
			managedHeaderNames: [],
		};
	}

	const headerNames = Object.keys(headers);
	const managed = managedDisguiseHeaderKeys(presets);
	const managedHeaderNames = headerNames.filter((name) => managed.has(name.trim().toLowerCase()));
	const hasRedactedValues = headerNames.some((name) => isRedactedHeaderValue(headers[name]));

	const lowerValues = new Map<string, string | null>();
	const lowerKeys = new Set<string>();
	for (const [k, v] of Object.entries(headers)) {
		const lower = k.trim().toLowerCase();
		lowerKeys.add(lower);
		lowerValues.set(lower, headerValueAsString(v));
	}

	// 1. Exact plaintext match (only when all keys in the preset are present with matching values)
	for (const preset of presets) {
		const entries = Object.entries(preset.headers);
		const allMatch = entries.every(([k, want]) => {
			const got = lowerValues.get(k.trim().toLowerCase());
			return got !== null && got !== undefined && got === want;
		});
		if (allMatch) {
			return {
				presetId: preset.id,
				presetName: preset.name,
				exactValueMatch: true,
				hasRedactedValues,
				headerNames,
				managedHeaderNames,
			};
		}
	}

	// 2. Key fingerprint match when backend returned redacted values (<REDACTED> / ********)
	if (hasRedactedValues) {
		const byId = new Map(presets.map((p) => [p.id, p]));
		const findAndReturn = (id: string, fallbackName: string): HeaderPresetDetection | null => {
			const preset = byId.get(id);
			if (!preset) return null;
			return {
				presetId: preset.id,
				presetName: fallbackName,
				exactValueMatch: false,
				hasRedactedValues: true,
				headerNames,
				managedHeaderNames,
			};
		};

		if (lowerKeys.has('x-zcode-app-version') && lowerKeys.has('user-agent')) {
			const match = findAndReturn('zcode', byId.get('zcode')!.name);
			if (match) return match;
		}
		if (lowerKeys.has('x-app') && lowerKeys.has('x-stainless-lang') && lowerKeys.has('user-agent')) {
			const match = findAndReturn('claude-code', byId.get('claude-code')!.name);
			if (match) return match;
		}
		if (lowerKeys.has('originator') && lowerKeys.has('user-agent')) {
			// Codex CLI and Codex Desktop share the exact same key set; mark as generic 'codex'
			// family with exactValueMatch: false so UI does not falsely highlight a specific variant.
			const codexPreset = byId.get('codex');
			if (codexPreset) {
				return {
					presetId: 'codex',
					presetName: 'Codex',
					exactValueMatch: false,
					hasRedactedValues: true,
					headerNames,
					managedHeaderNames,
				};
			}
		}
	}

	return {
		presetId: null,
		presetName: null,
		exactValueMatch: false,
		hasRedactedValues,
		headerNames,
		managedHeaderNames,
	};
}

function parseEditableJsonObject(raw: string, emptyFallback = '{}'): Record<string, unknown> {
	const trimmed = raw.trim();
	const source = trimmed === '' ? emptyFallback : trimmed;
	let parsed: unknown;
	try {
		parsed = JSON.parse(source);
	} catch {
		throw new Error('invalid-json');
	}
	if (!isRecord(parsed)) {
		throw new Error('not-json-object');
	}
	return parsed;
}

export function applyHeaderPresetToNetworkJson(
	networkJson: string,
	preset: HeaderDisguisePreset,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): string {
	const network = parseEditableJsonObject(networkJson);
	const rawExtra = network.extra_headers;
	if (rawExtra !== undefined && !isRecord(rawExtra)) {
		throw new Error('extra-headers-not-object');
	}
	const existingHeaders = isRecord(rawExtra) ? rawExtra : {};
	network.extra_headers = applyHeaderPreset(existingHeaders, preset, presets);
	return JSON.stringify(network, null, 2);
}

export function clearHeaderPresetFromNetworkJson(
	networkJson: string,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): string {
	const trimmed = networkJson.trim();
	if (!trimmed) return '';
	const network = parseEditableJsonObject(trimmed);
	const rawExtra = network.extra_headers;
	if (rawExtra === undefined) return JSON.stringify(network, null, 2);
	if (!isRecord(rawExtra)) {
		throw new Error('extra-headers-not-object');
	}
	const cleared = clearManagedDisguiseHeaders(rawExtra, presets);
	if (Object.keys(cleared).length === 0) {
		delete network.extra_headers;
	} else {
		network.extra_headers = cleared;
	}
	return Object.keys(network).length === 0 ? '' : JSON.stringify(network, null, 2);
}

export function applyHeaderPresetToHeadersJson(
	headersJson: string,
	preset: HeaderDisguisePreset,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): string {
	const existing = parseEditableJsonObject(headersJson);
	return JSON.stringify(applyHeaderPreset(existing, preset, presets), null, 2);
}

export function clearHeaderPresetFromHeadersJson(
	headersJson: string,
	presets: HeaderDisguisePreset[] = FALLBACK_HEADER_PRESETS,
): string {
	const existing = parseEditableJsonObject(headersJson);
	return JSON.stringify(clearManagedDisguiseHeaders(existing, presets), null, 2);
}
