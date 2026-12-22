<script lang="ts">
	import { getAppName } from '../lib/branding';
	import { onMount } from 'svelte';
	import { useTranslation } from '@svadmin/core/i18n';
	import { displayError, parseJsonObject, prettyJson, csv } from '../lib/forms';
	import { confirmAction } from '../lib/confirm.svelte';
	import { encodePathSegment, getListPayload, requestJson, type JsonRecord } from '../lib/api';
	import { shouldApplyProviderKeyLoad, type ProviderKeyLoadSnapshot } from '../lib/provider-keys';
	import {
		hasOpenAIBaseURLVersionConflict,
		isMissingProviderKeyError,
		keyAdvancedForForm,
		networkConfigForForm,
		providerMaxRetriesForPayload,
		providerKeyModelAccess,
		providerKeyModelsForPayload,
		providerKeyValueCanBeEmpty,
		providerKeyValueForPayload,
		unsupportedProviderConfigFields,
		type ProviderConfigSection,
	} from '../lib/resource-forms';
	import {
		applyHeaderPresetToNetworkJson,
		clearHeaderPresetFromNetworkJson,
		detectHeaderPreset,
		FALLBACK_HEADER_PRESETS,
		normalizeHeaderPresetsResponse,
		type HeaderDisguisePreset,
		type HeaderPresetDetection,
	} from '../lib/header-presets';

	type Modal = 'create' | 'edit' | 'keys' | null;
	interface Props { resourceName: string; }

	interface ProviderForm {
		name: string;
		network: string;
		maxRetries: string | number;
		concurrency: string;
		bufferSize: string;
		proxy: string;
		custom: string;
		openai: string;
		sendBackRequest: boolean;
		sendBackResponse: boolean;
		storeRaw: boolean;
	}

	interface KeyForm {
		name: string;
		value: string;
		models: string;
		blacklistedModels: string;
		weight: string;
		enabled: boolean;
		advanced: string;
	}

	function emptyProviderForm(): ProviderForm {
		return {
			name: '',
			network: '',
			maxRetries: '',
			concurrency: '10',
			bufferSize: '100',
			proxy: '',
			custom: '',
			openai: '',
			sendBackRequest: false,
			sendBackResponse: false,
			storeRaw: false,
		};
	}

	function emptyKeyForm(): KeyForm {
		return { name: '', value: '', models: '', blacklistedModels: '', weight: '1', enabled: true, advanced: '' };
	}

	function stringValue(record: JsonRecord, key: string): string {
		return typeof record[key] === 'string' ? String(record[key]) : '';
	}

	function numberValue(record: JsonRecord, key: string, fallback: number): string {
		return typeof record[key] === 'number' ? String(record[key]) : String(fallback);
	}

	function providerStatusLabel(status: string): string {
		if (status === 'active') return i18n.locale === 'zh-CN' ? '运行中' : 'Active';
		if (status === 'inactive' || status === 'disabled') return i18n.t('elygate.disabled');
		if (status === 'error' || status === 'unhealthy') return i18n.locale === 'zh-CN' ? '异常' : 'Error';
		return status || '—';
	}

	function providerKeyStatusLabel(key: JsonRecord): string {
		if (key.enabled === false) return i18n.t('elygate.disabled');
		const status = stringValue(key, 'status');
		if (status === 'success' || status === 'active') return i18n.locale === 'zh-CN' ? '验证成功' : 'Verified';
		if (status === 'error' || status === 'failed') return i18n.locale === 'zh-CN' ? '验证失败' : 'Failed';
		if (status === 'list_models_failed') return i18n.locale === 'zh-CN' ? '模型列表获取失败' : 'Model list unavailable';
		return status || i18n.t('elygate.enabled');
	}

	function networkFormValues(provider: JsonRecord): { network: string; maxRetries: string } {
		const { network, maxRetries } = networkConfigForForm(provider.network_config);
		return { network: prettyJson(network), maxRetries };
	}

	function tryReadNetworkExtraHeaders(networkJson: string): unknown {
		const trimmed = networkJson.trim();
		if (!trimmed) return undefined;
		try {
			const parsed = JSON.parse(trimmed) as unknown;
			if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
			return (parsed as JsonRecord).extra_headers;
		} catch {
			return undefined;
		}
	}

	function detectionBadgeLabel(detection: HeaderPresetDetection): string {
		if (detection.presetName) {
			return detection.exactValueMatch
				? detection.presetName
				: `${detection.presetName} (${i18n.t('elygate.headerDisguiseSuffix')})`;
		}
		if (detection.managedHeaderNames.length > 0) {
			return `${i18n.t('elygate.headerDisguiseSuffix')} (${detection.managedHeaderNames.length})`;
		}
		if (detection.headerNames.length > 0) {
			return i18n.t('elygate.customHeadersCount').replace('{count}', String(detection.headerNames.length));
		}
		return '—';
	}

	function providerHeaderDetection(provider: JsonRecord): HeaderPresetDetection {
		const nc = provider.network_config as JsonRecord | undefined;
		return detectHeaderPreset(nc?.extra_headers, headerPresets);
	}

	let { resourceName }: Props = $props();
	const i18n = useTranslation();
	let providers = $state.raw<JsonRecord[]>([]);
	let headerPresets = $state.raw<HeaderDisguisePreset[]>(FALLBACK_HEADER_PRESETS);
	let keys = $state.raw<JsonRecord[]>([]);
	let modal = $state<Modal>(null);
	let selectedProvider = $state('');
	let editingKey = $state<JsonRecord | null>(null);
	let providerForm = $state<ProviderForm>(emptyProviderForm());
	let keyForm = $state<KeyForm>(emptyKeyForm());
	let isLoading = $state(true);
	let isKeysLoading = $state(false);
	let isSaving = $state(false);
	let revalidatingKeyId = $state('');
	let deletingKeyId = $state('');
	let deletingProviderName = $state('');
	let error = $state('');
	let notice = $state('');
	let warning = $state('');
	let modalError = $state('');
	let presetNotice = $state('');
	let networkInvalid = $state(false);
	let networkField = $state<HTMLTextAreaElement | null>(null);
	let providerLoadGeneration = 0;
	let keyLoadGeneration = 0;
	const providerKeysPage = $derived(resourceName === 'provider-keys');
	const modalHeaderDetection = $derived(detectHeaderPreset(tryReadNetworkExtraHeaders(providerForm.network), headerPresets));
	function text(zh: string, en: string): string { return i18n.locale === 'zh-CN' ? zh : en; }

	function hasActiveMutation(): boolean {
		return isSaving || revalidatingKeyId !== '' || deletingKeyId !== '' || deletingProviderName !== '';
	}

	async function loadProviders(): Promise<void> {
		const generation = ++providerLoadGeneration;
		isLoading = true;
		error = '';
		try {
			const nextProviders = getListPayload(await requestJson('/api/providers'));
			if (generation === providerLoadGeneration) providers = nextProviders;
		} catch (cause) {
			if (generation === providerLoadGeneration) error = displayError(cause, i18n.t('elygate.loadFailed'));
		} finally {
			if (generation === providerLoadGeneration) isLoading = false;
		}
	}

	async function loadKeys(provider = selectedProvider): Promise<void> {
		const snapshot: ProviderKeyLoadSnapshot = { provider, generation: ++keyLoadGeneration };
		if (!provider) {
			keys = [];
			isKeysLoading = false;
			return;
		}
		if (shouldApplyProviderKeyLoad(snapshot, selectedProvider, keyLoadGeneration)) {
			error = '';
			isKeysLoading = true;
		}
		try {
			const nextKeys = getListPayload(await requestJson(`/api/providers/${encodePathSegment(provider)}/keys`));
			if (shouldApplyProviderKeyLoad(snapshot, selectedProvider, keyLoadGeneration)) keys = nextKeys;
		} catch (cause) {
			if (shouldApplyProviderKeyLoad(snapshot, selectedProvider, keyLoadGeneration)) {
				error = displayError(cause, i18n.t('elygate.loadFailed'));
			}
		} finally {
			if (shouldApplyProviderKeyLoad(snapshot, selectedProvider, keyLoadGeneration)) isKeysLoading = false;
		}
	}

	function openCreate(): void {
		providerForm = emptyProviderForm();
		notice = '';
		error = '';
		modalError = '';
		presetNotice = '';
		networkInvalid = false;
		warning = '';
		modal = 'create';
	}

	function openEdit(provider: JsonRecord): void {
		const network = networkFormValues(provider);
		providerForm = {
			name: stringValue(provider, 'name'),
			network: network.network,
			maxRetries: network.maxRetries,
			concurrency: numberValue((provider.concurrency_and_buffer_size as JsonRecord | undefined) ?? {}, 'concurrency', 10),
			bufferSize: numberValue((provider.concurrency_and_buffer_size as JsonRecord | undefined) ?? {}, 'buffer_size', 100),
			proxy: prettyJson(provider.proxy_config),
			custom: prettyJson(provider.custom_provider_config),
			openai: prettyJson(provider.openai_config),
			sendBackRequest: provider.send_back_raw_request === true,
			sendBackResponse: provider.send_back_raw_response === true,
			storeRaw: provider.store_raw_request_response === true,
		};
		notice = '';
		error = '';
		modalError = '';
		presetNotice = '';
		networkInvalid = false;
		warning = '';
		modal = 'edit';
	}

	function applyDisguisePreset(preset: HeaderDisguisePreset): void {
		modalError = '';
		networkInvalid = false;
		try {
			providerForm.network = applyHeaderPresetToNetworkJson(providerForm.network, preset, headerPresets);
			presetNotice = i18n.t('elygate.headerDisguiseApplied').replace('{name}', preset.name);
		} catch {
			networkInvalid = true;
			modalError = i18n.t('elygate.invalidJson').replace('{field}', i18n.t('elygate.networkConfig'));
			void networkField?.focus();
		}
	}

	function clearDisguisePreset(): void {
		modalError = '';
		networkInvalid = false;
		try {
			providerForm.network = clearHeaderPresetFromNetworkJson(providerForm.network, headerPresets);
			presetNotice = i18n.t('elygate.headerDisguiseCleared');
		} catch {
			networkInvalid = true;
			modalError = i18n.t('elygate.invalidJson').replace('{field}', i18n.t('elygate.networkConfig'));
			void networkField?.focus();
		}
	}

	function assertSupportedFields(section: ProviderConfigSection, value: JsonRecord, label: string): void {
		const fields = unsupportedProviderConfigFields(section, value);
		if (!fields.length) return;
		throw new Error(i18n.t('elygate.providerFieldsUnsupported')
			.replace('{section}', label)
			.replace('{fields}', fields.join(', ')));
	}

	async function saveProvider(): Promise<void> {
		if (hasActiveMutation()) return;
		isSaving = true;
		error = '';
		modalError = '';
		networkInvalid = false;
		try {
			const invalidJson = i18n.t('elygate.invalidJson');
			const network = parseJsonObject(providerForm.network, i18n.t('elygate.networkConfig'), invalidJson);
			let maxRetries: number | undefined;
			try {
				maxRetries = providerMaxRetriesForPayload(providerForm.maxRetries);
			} catch {
				throw new Error(i18n.t('elygate.maxRetriesInvalid'));
			}
			if (maxRetries !== undefined) {
				network.max_retries = maxRetries;
			}
			const proxy = parseJsonObject(providerForm.proxy, i18n.t('elygate.proxyConfig'), invalidJson);
			const custom = parseJsonObject(providerForm.custom, i18n.t('elygate.customConfig'), invalidJson);
			const openai = parseJsonObject(providerForm.openai, i18n.t('elygate.openaiConfig'), invalidJson);
			assertSupportedFields('network', network, i18n.t('elygate.networkConfig'));
			assertSupportedFields('proxy', proxy, i18n.t('elygate.proxyConfig'));
			assertSupportedFields('custom', custom, i18n.t('elygate.customConfig'));
			assertSupportedFields('openai', openai, i18n.t('elygate.openaiConfig'));
			if (hasOpenAIBaseURLVersionConflict(network, custom)) {
				networkInvalid = true;
				void networkField?.focus();
				throw new Error(i18n.t('elygate.baseUrlV1Conflict'));
			}
			if (!providerForm.name.trim()) throw new Error(i18n.t('elygate.required').replace('{field}', i18n.t('elygate.providerName')));
			const payload: JsonRecord = {
				network_config: Object.keys(network).length ? network : undefined,
				concurrency_and_buffer_size: {
					concurrency: Number(providerForm.concurrency),
					buffer_size: Number(providerForm.bufferSize),
				},
				proxy_config: Object.keys(proxy).length ? proxy : undefined,
				custom_provider_config: Object.keys(custom).length ? custom : undefined,
				openai_config: Object.keys(openai).length ? openai : undefined,
				send_back_raw_request: providerForm.sendBackRequest,
				send_back_raw_response: providerForm.sendBackResponse,
				store_raw_request_response: providerForm.storeRaw,
			};
			if (modal === 'create') {
				await requestJson('/api/providers', { method: 'POST', body: JSON.stringify({ provider: providerForm.name.trim(), ...payload }) });
			} else {
				await requestJson(`/api/providers/${encodePathSegment(providerForm.name)}`, { method: 'PUT', body: JSON.stringify(payload) });
			}
			modal = null;
			warning = '';
			notice = i18n.t('elygate.save');
			await loadProviders();
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
			if (modal === 'create' || modal === 'edit') modalError = error;
		} finally {
			isSaving = false;
		}
	}

	async function removeProvider(provider: JsonRecord): Promise<void> {
		const name = stringValue(provider, 'name');
		if (hasActiveMutation() || !name || !(await confirmAction({ message: i18n.t('elygate.confirmDelete'), variant: 'danger' }))) return;
		deletingProviderName = name;
		error = '';
		try {
			await requestJson(`/api/providers/${encodePathSegment(name)}`, { method: 'DELETE' });
			notice = i18n.t('elygate.delete');
			await loadProviders();
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			deletingProviderName = '';
		}
	}

	async function selectProvider(name: string): Promise<void> {
		selectedProvider = name;
		keys = [];
		editingKey = null;
		keyForm = emptyKeyForm();
		error = '';
		const provider = providers.find((item) => stringValue(item, 'name') === name) ?? {};
		const providerStatus = stringValue(provider, 'provider_status');
		const reason = stringValue(provider, 'description') || providerStatus || i18n.t('elygate.operationFailed');
		warning = providerStatus === 'active'
			? ''
			: i18n.t('elygate.providerNeedsAttention').replace('{provider}', selectedProvider).replace('{reason}', reason);
		await loadKeys(name);
	}

	async function openKeys(provider: JsonRecord): Promise<void> {
		modal = 'keys';
		await selectProvider(stringValue(provider, 'name'));
	}

	function editKey(key: JsonRecord): void {
		editingKey = key;
		keyForm = {
			name: stringValue(key, 'name'),
			value: '',
			models: Array.isArray(key.models) ? key.models.map(String).join(', ') : '',
			blacklistedModels: Array.isArray(key.blacklisted_models) ? key.blacklisted_models.map(String).join(', ') : '',
			weight: numberValue(key, 'weight', 1),
			enabled: key.enabled !== false,
			advanced: prettyJson(keyAdvancedForForm(key), '{}'),
		};
	}

	function clearDeletedKeyFromEditor(id: string): void {
		if (stringValue(editingKey ?? {}, 'id') !== id) return;
		editingKey = null;
		keyForm = emptyKeyForm();
	}

	async function saveKey(): Promise<void> {
		if (!selectedProvider || !keyForm.name.trim()) return;
		if (hasActiveMutation()) return;
		const providerContext = selectedProvider;
		isSaving = true;
		error = '';
		try {
			const advanced = parseJsonObject(keyForm.advanced, i18n.t('elygate.advancedJson'), i18n.t('elygate.invalidJson'));
			const payload: JsonRecord = {
				...advanced,
				name: keyForm.name.trim(),
				models: providerKeyModelsForPayload(keyForm.models),
				blacklisted_models: csv(keyForm.blacklistedModels),
				weight: Number(keyForm.weight),
				enabled: keyForm.enabled,
				value: providerKeyValueForPayload(keyForm.value, advanced, editingKey),
			};
			const provider = providers.find((entry) => entry.name === providerContext) ?? { name: providerContext };
			if (payload.value === undefined && !providerKeyValueCanBeEmpty(provider, payload)) {
				throw new Error(i18n.t('elygate.keyValueHelp'));
			}
			if (editingKey) {
				await requestJson(`/api/providers/${encodePathSegment(providerContext)}/keys/${encodePathSegment(stringValue(editingKey, 'id'))}`, {
					method: 'PUT',
					body: JSON.stringify(payload),
				});
			} else {
				await requestJson(`/api/providers/${encodePathSegment(providerContext)}/keys`, { method: 'POST', body: JSON.stringify(payload) });
			}
			if (selectedProvider === providerContext) {
				editingKey = null;
				keyForm = emptyKeyForm();
				notice = i18n.t('elygate.save');
				await loadKeys(providerContext);
			}
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			isSaving = false;
		}
	}

	async function removeKey(key: JsonRecord): Promise<void> {
		const id = stringValue(key, 'id');
		if (hasActiveMutation() || !selectedProvider || !id || !(await confirmAction({ message: i18n.t('elygate.confirmDelete'), variant: 'danger' }))) return;
		const providerContext = selectedProvider;
		deletingKeyId = id;
		error = '';
		try {
			await requestJson(`/api/providers/${encodePathSegment(providerContext)}/keys/${encodePathSegment(id)}`, { method: 'DELETE' });
			clearDeletedKeyFromEditor(id);
			notice = i18n.t('elygate.delete');
			if (selectedProvider === providerContext) await loadKeys(providerContext);
		} catch (cause) {
			if (isMissingProviderKeyError(cause)) {
				clearDeletedKeyFromEditor(id);
				notice = i18n.t('elygate.keyAlreadyRemoved');
				if (selectedProvider === providerContext) await loadKeys(providerContext);
				return;
			}
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			deletingKeyId = '';
		}
	}

	async function revalidateKey(key: JsonRecord): Promise<void> {
		const id = stringValue(key, 'id');
		if (hasActiveMutation() || !selectedProvider || !id) return;
		const providerContext = selectedProvider;
		revalidatingKeyId = id;
		error = '';
		try {
			const payload: JsonRecord = {
				...keyAdvancedForForm(key),
				name: stringValue(key, 'name'),
				models: providerKeyModelsForPayload(Array.isArray(key.models) ? key.models.map(String).join(',') : ''),
				blacklisted_models: Array.isArray(key.blacklisted_models) ? key.blacklisted_models : [],
				weight: typeof key.weight === 'number' ? key.weight : 1,
				enabled: key.enabled !== false,
			};
			if (key.value !== undefined) payload.value = key.value;
			await requestJson(`/api/providers/${encodePathSegment(providerContext)}/keys/${encodePathSegment(id)}`, {
				method: 'PUT',
				body: JSON.stringify(payload),
			});
			if (selectedProvider === providerContext) {
				notice = i18n.t('elygate.keyRevalidated');
				await loadKeys(providerContext);
			}
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			revalidatingKeyId = '';
		}
	}

	function keyModelsLabel(key: JsonRecord): string {
		const access = providerKeyModelAccess(key.models);
		if (access === 'all') return i18n.t('elygate.allModels');
		if (access === 'none') return i18n.t('elygate.modelsNotConfigured');
		return (key.models as unknown[]).map(String).join(', ');
	}

	function submitProvider(event: SubmitEvent): void { event.preventDefault(); void saveProvider(); }
	function submitKey(event: SubmitEvent): void { event.preventDefault(); void saveKey(); }

	async function loadHeaderPresets(): Promise<void> {
		try {
			const payload = await requestJson<unknown>('/api/header-presets');
			headerPresets = normalizeHeaderPresetsResponse(payload);
		} catch {
			// Fall back silently to built-in presets if endpoint is unavailable.
		}
	}

	async function initialize(): Promise<void> {
		await Promise.all([loadProviders(), loadHeaderPresets()]);
		if (providerKeysPage && providers.length > 0) await selectProvider(stringValue(providers[0], 'name'));
	}

	onMount(() => { void initialize(); });
</script>

{#snippet keyWorkspace()}
	<div class="provider-key-workspace">
		{#if warning}<div class="notice warning" role="status">{warning}</div>{/if}
			<div class="key-layout"><div class="table-wrap" aria-busy={isKeysLoading}><table><thead><tr><th>{i18n.t('elygate.keyName')}</th><th>{i18n.t('elygate.status')}</th><th>{i18n.t('elygate.models')}</th><th>{i18n.t('elygate.actions')}</th></tr></thead><tbody>{#each keys as key (stringValue(key, 'id'))}<tr><td>{stringValue(key, 'name')}</td><td title={stringValue(key, 'description')}>{providerKeyStatusLabel(key)}</td><td>{keyModelsLabel(key)}</td><td class="actions"><button type="button" disabled={hasActiveMutation()} onclick={() => editKey(key)}>{i18n.t('elygate.edit')}</button><button type="button" onclick={() => void revalidateKey(key)} disabled={hasActiveMutation()}>{i18n.t('elygate.revalidate')}</button><button class="danger" type="button" onclick={() => void removeKey(key)} disabled={hasActiveMutation()}>{i18n.t('elygate.delete')}</button></td></tr>{:else}<tr><td colspan="4" class="empty">{isKeysLoading ? i18n.t('elygate.loading') : i18n.t('elygate.noResults')}</td></tr>{/each}</tbody></table></div>
			<form class="key-form" autocomplete="off" onsubmit={submitKey}><h3>{editingKey ? i18n.t('elygate.edit') : i18n.t('elygate.create')} {i18n.t('elygate.keyName')}</h3><label>{i18n.t('elygate.keyName')}<input bind:value={keyForm.name} autocomplete="off" required disabled={hasActiveMutation()} /></label><label>{i18n.t('elygate.keyValue')}<input type="password" bind:value={keyForm.value} autocomplete="new-password" disabled={hasActiveMutation()} /><small>{i18n.t('elygate.keyValueHelp')}</small></label><label>{i18n.t('elygate.modelsCsv')}<input bind:value={keyForm.models} placeholder="*" disabled={hasActiveMutation()} /><small>{i18n.t('elygate.keyModelsHelp')}</small></label><label>{i18n.t('elygate.blacklistedModelsCsv')}<input bind:value={keyForm.blacklistedModels} disabled={hasActiveMutation()} /></label><div class="grid-two"><label>{i18n.t('elygate.weight')}<input type="number" min="0" step="0.01" bind:value={keyForm.weight} disabled={hasActiveMutation()} /></label><label class="check"><input type="checkbox" bind:checked={keyForm.enabled} disabled={hasActiveMutation()} /> {i18n.t('elygate.enabled')}</label></div><label>{i18n.t('elygate.advancedJson')}<textarea bind:value={keyForm.advanced} rows="5" disabled={hasActiveMutation()}></textarea></label><footer><button type="button" disabled={hasActiveMutation()} onclick={() => { editingKey = null; keyForm = emptyKeyForm(); }}>{i18n.t('elygate.cancel')}</button><button class="primary" type="submit" disabled={hasActiveMutation()}>{i18n.t('elygate.save')}</button></footer></form>
		</div>
	</div>
{/snippet}

<section class="page-shell" data-resource={resourceName}>
	<header class="page-heading">
		<div><p class="eyebrow">{getAppName()} / {i18n.t('elygate.modelManagement')}</p><h1>{providerKeysPage ? i18n.t('elygate.providerKeys') : i18n.t('elygate.providers')}</h1><p>{providerKeysPage ? text('在此管理各供应商的接口密钥，可新建、编辑、重新验证或删除。', 'Manage provider API keys here: create, edit, revalidate, or delete.') : text('配置上游供应商、接口地址与连接参数。', 'Configure upstream providers, base URLs, and connection settings.')}</p></div>
		<div class="heading-actions"><button class="primary" type="button" onclick={() => void (providerKeysPage ? loadKeys() : loadProviders())} disabled={isLoading || isKeysLoading || hasActiveMutation()}>{i18n.t('elygate.refresh')}</button>{#if !providerKeysPage}<button class="primary" type="button" onclick={openCreate} disabled={hasActiveMutation()}>{i18n.t('elygate.create')}</button>{/if}</div>
	</header>
	{#if error}<div class="notice error" role="alert">{error}</div>{/if}
	{#if notice}<div class="notice success" role="status">{notice}</div>{/if}
	{#if providerKeysPage}
		<label class="provider-selector">{i18n.t('elygate.providers')}<select bind:value={selectedProvider} onchange={() => void selectProvider(selectedProvider)} disabled={isLoading || providers.length === 0 || hasActiveMutation()}>{#each providers as provider (stringValue(provider, 'name'))}<option value={stringValue(provider, 'name')}>{stringValue(provider, 'name')}</option>{/each}</select></label>
		{@render keyWorkspace()}
	{:else}
		<div class="table-wrap" aria-busy={isLoading}>
			<table><thead><tr><th>{i18n.t('elygate.providerName')}</th><th>{i18n.t('elygate.status')}</th><th>{i18n.t('elygate.baseUrl')}</th><th>{i18n.t('elygate.headerDisguiseColumn')}</th><th>{i18n.t('elygate.actions')}</th></tr></thead>
			<tbody>
			{#each providers as provider (stringValue(provider, 'name'))}
				{const detection = $derived(providerHeaderDetection(provider))}
					<tr><td><strong>{stringValue(provider, 'name')}</strong></td><td title={stringValue(provider, 'description')}>{providerStatusLabel(stringValue(provider, 'provider_status'))}</td><td>{stringValue((provider.network_config as JsonRecord | undefined) ?? {}, 'base_url') || '—'}</td><td title={detection.headerNames.join(', ')}><span class={["disguise-badge", { active: detection.presetId !== null || detection.managedHeaderNames.length > 0 }]}>{detectionBadgeLabel(detection)}</span></td><td class="actions"><button type="button" disabled={hasActiveMutation()} onclick={() => openEdit(provider)}>{i18n.t('elygate.edit')}</button><button type="button" disabled={hasActiveMutation()} onclick={() => void openKeys(provider)}>{i18n.t('elygate.manageKeys')}</button><button class="danger" type="button" disabled={hasActiveMutation()} onclick={() => void removeProvider(provider)}>{i18n.t('elygate.delete')}</button></td></tr>
			{:else}<tr><td colspan="5" class="empty">{i18n.t('elygate.noResults')}</td></tr>{/each}
			</tbody></table>
		</div>
	{/if}
</section>

{#if modal === 'create' || modal === 'edit'}
	<div class="modal-backdrop"><div class="modal" role="dialog" aria-modal="true" aria-labelledby="provider-dialog-title"><header><h2 id="provider-dialog-title">{modal === 'create' ? i18n.t('elygate.create') : i18n.t('elygate.edit')} {i18n.t('elygate.providers')}</h2><button type="button" onclick={() => (modal = null)}>{i18n.t('elygate.close')}</button></header>
		<form onsubmit={submitProvider}><div class="form-hint" role="note">{i18n.t('elygate.apiKeySeparateHint')}</div>{#if modalError && !networkInvalid}<div class="notice error" role="alert">{modalError}</div>{/if}<label>{i18n.t('elygate.providerName')}<input bind:value={providerForm.name} required disabled={modal === 'edit' || hasActiveMutation()} /><small>{i18n.t('elygate.providerNameHelp')}</small></label>
			<div class="grid-two"><label>{i18n.t('elygate.concurrency')}<input type="number" min="1" bind:value={providerForm.concurrency} /></label><label>{i18n.t('elygate.bufferSize')}<input type="number" min="1" bind:value={providerForm.bufferSize} /></label></div>
			<label>{i18n.t('elygate.maxRetries')}<input type="number" min="0" step="1" bind:value={providerForm.maxRetries} placeholder={i18n.t('elygate.unset')} /><small>{i18n.t('elygate.maxRetriesHint')}</small></label>
			<div class="disguise-box">
				<div class="disguise-header">
					<div>
						<strong>{i18n.t('elygate.headerDisguise')}</strong>
						<small>{i18n.t('elygate.headerDisguiseHint')}</small>
					</div>
					<button type="button" class="disguise-clear" disabled={hasActiveMutation()} onclick={clearDisguisePreset}>{i18n.t('elygate.clearHeaderDisguise')}</button>
				</div>
				<div class="disguise-presets">
					{#each headerPresets as preset (preset.id)}
						<button
							type="button"
							class={["disguise-pill", { selected: modalHeaderDetection.presetId === preset.id || (modalHeaderDetection.presetId === 'codex' && preset.id === 'codex' && !modalHeaderDetection.exactValueMatch) }]}
							
							title={i18n.locale === 'zh-CN' ? preset.description_zh : preset.description_en}
							disabled={hasActiveMutation()}
							onclick={() => applyDisguisePreset(preset)}
						>{preset.name}</button>
					{/each}
				</div>
				{#if presetNotice}<small class="disguise-notice" role="status">{presetNotice}</small>{/if}
				{#if modalHeaderDetection.hasRedactedValues}<small class="disguise-redacted">{i18n.t('elygate.headerDisguiseRedactedHint')}</small>{/if}
			</div>
			<label>{i18n.t('elygate.networkConfig')}<textarea class={{ invalid: networkInvalid }} bind:this={networkField} bind:value={providerForm.network} rows="5"></textarea>{#if networkInvalid}<small class="field-error" role="alert">{modalError}</small>{:else}<small>{text('基础地址填在这里，例如 https://token.sensenova.cn（不要带 /v1，系统会自动补齐）；填写完整接口地址会导致请求路径重复。', 'Enter the base URL here, for example https://token.sensenova.cn (do not include /v1; it is appended automatically).')}</small>{/if}</label><label>{i18n.t('elygate.proxyConfig')}<textarea bind:value={providerForm.proxy} rows="3"></textarea></label>
				<label>{i18n.t('elygate.customConfig')}<textarea bind:value={providerForm.custom} rows="3"></textarea><small>{i18n.t('elygate.providerCustomHint')}</small></label><label>{i18n.t('elygate.openaiConfig')}<textarea bind:value={providerForm.openai} rows="2"></textarea><small>{i18n.t('elygate.providerOpenAIHint')}</small></label>
			<div class="checks"><label><input type="checkbox" bind:checked={providerForm.sendBackRequest} /> {i18n.t('elygate.sendBackRawRequest')}</label><label><input type="checkbox" bind:checked={providerForm.sendBackResponse} /> {i18n.t('elygate.sendBackRawResponse')}</label><label><input type="checkbox" bind:checked={providerForm.storeRaw} /> {i18n.t('elygate.storeRawRequestResponse')}</label></div>
			<footer><button type="button" disabled={hasActiveMutation()} onclick={() => { if (!hasActiveMutation()) modal = null; }}>{i18n.t('elygate.cancel')}</button><button class="primary" type="submit" disabled={hasActiveMutation()}>{i18n.t('elygate.save')}</button></footer>
		</form>
	</div></div>
{/if}

	{#if modal === 'keys'}
		<div class="modal-backdrop"><div class="modal wide" role="dialog" aria-modal="true" aria-labelledby="keys-dialog-title"><header><h2 id="keys-dialog-title">{i18n.t('elygate.manageKeys')}: {selectedProvider}</h2><button type="button" onclick={() => (modal = null)}>{i18n.t('elygate.close')}</button></header>
			{@render keyWorkspace()}
	</div></div>
{/if}

<style>
		textarea.invalid { border-color: var(--destructive); box-shadow: 0 0 0 1px var(--destructive); }
		.field-error { color: var(--destructive); }
	.page-shell { max-width: 1280px; margin: 0 auto; padding: 1.5rem; }
	.page-heading { align-items: flex-start; display: flex; justify-content: space-between; gap: 1rem; margin-bottom: 1.5rem; }
	.eyebrow { color: var(--primary); font-size: .75rem; font-weight: 700; letter-spacing: .12em; margin: 0 0 .45rem; text-transform: uppercase; }
	h1 { margin: 0; font-size: clamp(1.5rem, 3vw, 2.15rem); }
	.page-heading p { color: var(--muted-foreground); margin: .55rem 0 0; }
	.heading-actions, .actions, footer { align-items: center; display: flex; gap: .5rem; }
	button { background: var(--muted); border: 1px solid var(--border); border-radius: .55rem; color: var(--foreground); cursor: pointer; font-weight: 600; padding: .55rem .75rem; white-space: nowrap; }
	button.primary { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	button.danger { color: var(--destructive); }
	button:disabled { cursor: wait; opacity: .55; }
	.table-wrap { background: var(--card); border: 1px solid var(--border); border-radius: .9rem; overflow-x: auto; }
	table { border-collapse: collapse; min-width: 860px; width: 100%; }
	th, td { border-bottom: 1px solid var(--border); padding: .8rem 1rem; text-align: left; white-space: nowrap; }
	th { background: var(--muted); color: var(--muted-foreground); font-size: .75rem; text-transform: uppercase; }
	.notice { border-radius: .65rem; margin-bottom: 1rem; padding: .75rem 1rem; }
	.notice.error { background: color-mix(in oklch, var(--destructive) 10%, transparent); color: var(--destructive); }
	.notice.warning { background: color-mix(in oklch, var(--warning, #d97706) 12%, transparent); color: var(--warning, #b45309); }
	.notice.success { background: color-mix(in oklch, var(--primary) 12%, transparent); color: var(--primary); }
	.form-hint { background: color-mix(in oklch, var(--primary) 9%, transparent); border: 1px solid color-mix(in oklch, var(--primary) 28%, var(--border)); border-radius: .65rem; color: var(--foreground); line-height: 1.55; padding: .75rem .85rem; }
	.empty { color: var(--muted-foreground); text-align: center; }
	.modal-backdrop { align-items: center; background: rgb(0 0 0 / .45); display: flex; inset: 0; justify-content: center; padding: 1rem; position: fixed; z-index: 100; }
	.modal { background: var(--card); border: 1px solid var(--border); border-radius: 1rem; max-height: calc(100vh - 2rem); max-width: 760px; overflow: auto; padding: 1.25rem; width: 100%; }
	.modal.wide { max-width: 1200px; }
	.modal > header { align-items: center; display: flex; justify-content: space-between; margin-bottom: 1rem; }
	h2, h3 { margin: 0; }
	form { display: grid; gap: .85rem; }
	label { color: var(--foreground); display: grid; font-size: .85rem; font-weight: 650; gap: .35rem; }
	input, textarea { background: var(--background); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); font: inherit; padding: .6rem .7rem; width: 100%; }
	textarea { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .8rem; resize: vertical; }
	small { color: var(--muted-foreground); font-weight: 400; }
	.grid-two { display: grid; gap: .75rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.checks { display: flex; flex-wrap: wrap; gap: .75rem 1rem; }
	.checks label, .check { align-items: center; display: flex; font-weight: 500; }
	.checks input, .check input { width: auto; }
	form footer { justify-content: flex-end; margin-top: .25rem; }
	.key-layout { display: grid; gap: 1rem; grid-template-columns: minmax(0, 1.5fr) minmax(280px, 1fr); }
		.key-form { border: 1px solid var(--border); border-radius: .75rem; padding: 1rem; }
		.provider-selector { background: var(--card); border: 1px solid var(--border); border-radius: .75rem; margin-bottom: 1rem; max-width: 360px; padding: .8rem; }
	.provider-selector select { background: var(--background); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); font: inherit; padding: .6rem .7rem; width: 100%; }
	.disguise-badge { border-radius: 999px; color: var(--muted-foreground); display: inline-block; font-size: .78rem; padding: .15rem .5rem; }
	.disguise-badge.active { background: color-mix(in oklch, var(--primary) 12%, transparent); color: var(--primary); font-weight: 600; }
	.disguise-box { background: color-mix(in oklch, var(--muted) 65%, transparent); border: 1px solid var(--border); border-radius: .75rem; display: grid; gap: .55rem; padding: .75rem .85rem; }
	.disguise-header { align-items: start; display: flex; gap: .75rem; justify-content: space-between; }
	.disguise-header strong { display: block; font-size: .85rem; }
	.disguise-presets { display: flex; flex-wrap: wrap; gap: .4rem; }
	button.disguise-pill { background: var(--background); font-size: .8rem; padding: .35rem .65rem; }
	button.disguise-pill.selected { background: color-mix(in oklch, var(--primary) 14%, transparent); border-color: var(--primary); color: var(--primary); }
	button.disguise-clear { font-size: .78rem; padding: .35rem .6rem; }
	.disguise-notice { color: var(--primary); font-weight: 500; }
	.disguise-redacted { color: var(--warning, #b45309); }
	@media (max-width: 800px) { .page-heading, .key-layout { display: flex; flex-direction: column; } .heading-actions { width: 100%; } .heading-actions button { flex: 1; } .grid-two { grid-template-columns: 1fr; } }
</style>
