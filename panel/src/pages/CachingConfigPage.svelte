<script lang="ts">
	import { getAppName } from '../lib/branding';
	import { onMount } from 'svelte';
	import { useTranslation } from '@svadmin/core/i18n';
	import { displayError } from '../lib/forms';
	import { confirmAction } from '../lib/confirm.svelte';
	import { getListPayload, isJsonRecord, requestJson, type JsonRecord } from '../lib/api';
	import {
		pluginConfigForMutation,
		pluginFromMutationResponse,
		vectorStoreDraft,
		vectorStorePayload,
		type VectorStoreConfigResponse,
		type VectorStoreDraft,
	} from '../lib/caching-config';

	interface Props { resourceName: string; }
	type CacheMode = 'direct' | 'semantic';
	interface CacheForm {
		ttl: number;
		threshold: number;
		dimension: number;
		conversationHistoryThreshold: number;
		excludeSystemPrompt: boolean;
		cacheByModel: boolean;
		cacheByProvider: boolean;
		provider: string;
		embeddingModel: string;
		vectorStoreNamespace: string;
		defaultCacheKey: string;
	}

	const PLUGIN_NAME = 'semantic_cache';
	let { resourceName: _resourceName }: Props = $props();
	const i18n = useTranslation();
	let plugin = $state.raw<JsonRecord | null>(null);
	let providers = $state.raw<JsonRecord[]>([]);
	let mode = $state<CacheMode>('direct');
	let form = $state<CacheForm>(defaults());
	let cacheId = $state('');
	let cacheKey = $state('');
	let vectorStoreConnected = $state(false);
	let vectorStore = $state.raw<VectorStoreConfigResponse | null>(null);
	let vectorStoreForm = $state<VectorStoreDraft>({
		enabled: false,
		type: 'pgvector',
		connectionString: '',
		schema: 'bifrost_vectors',
		path: '',
		maxConns: '',
		minConns: '',
		maxConnLifetime: '',
		maxConnIdleTime: '',
		connectTimeout: '',
		statementTimeout: '',
	});
	let isSavingVectorStore = $state(false);
	let isLoading = $state(true);
	let isSaving = $state(false);
	let error = $state('');
	let notice = $state('');
	let loadWarning = $state('');
	let isClearing = $state(false);
	const cacheEnableBlocked = $derived(plugin?.enabled !== true && !vectorStoreConnected);
	const isMutating = $derived(isSaving || isSavingVectorStore || isClearing);

	function text(zh: string, en: string): string { return i18n.locale === 'zh-CN' ? zh : en; }

	function defaults(): CacheForm {
		return { ttl: 300, threshold: .8, dimension: 1, conversationHistoryThreshold: 3, excludeSystemPrompt: false, cacheByModel: true, cacheByProvider: true, provider: '', embeddingModel: '', vectorStoreNamespace: '', defaultCacheKey: '' };
	}

	function numberValue(record: JsonRecord, key: string, fallback: number): number {
		return typeof record[key] === 'number' ? Number(record[key]) : fallback;
	}

	function boolValue(record: JsonRecord, key: string, fallback: boolean): boolean {
		return typeof record[key] === 'boolean' ? Boolean(record[key]) : fallback;
	}

	function stringValue(record: JsonRecord, key: string): string {
		return typeof record[key] === 'string' ? String(record[key]) : '';
	}

	function applyConfig(config: JsonRecord): void {
		form = {
			ttl: numberValue(config, 'ttl', 300),
			threshold: numberValue(config, 'threshold', .8),
			dimension: numberValue(config, 'dimension', 1),
			conversationHistoryThreshold: numberValue(config, 'conversation_history_threshold', 3),
			excludeSystemPrompt: boolValue(config, 'exclude_system_prompt', false),
			cacheByModel: boolValue(config, 'cache_by_model', true),
			cacheByProvider: boolValue(config, 'cache_by_provider', true),
			provider: stringValue(config, 'provider'),
			embeddingModel: stringValue(config, 'embedding_model'),
			vectorStoreNamespace: stringValue(config, 'vector_store_namespace'),
			defaultCacheKey: stringValue(config, 'default_cache_key'),
		};
		mode = form.dimension > 1 && form.provider ? 'semantic' : 'direct';
	}

	async function load(): Promise<void> {
		isLoading = true;
		error = '';
		loadWarning = '';
		try {
			const [pluginResult, providerResult, configResult, vectorStoreResult] = await Promise.allSettled([
				requestJson('/api/plugins'),
				requestJson('/api/providers'),
				requestJson<JsonRecord>('/api/config'),
				requestJson<VectorStoreConfigResponse>('/api/vector-store-config'),
			]);
			if (pluginResult.status === 'rejected') throw pluginResult.reason;
			const pluginPayload = pluginResult.value;
			plugin = getListPayload(pluginPayload).find((item) => item.name === PLUGIN_NAME) ?? null;
			providers = providerResult.status === 'fulfilled' ? getListPayload(providerResult.value) : [];
			vectorStoreConnected = configResult.status === 'fulfilled' && configResult.value.is_cache_connected === true;
			if (vectorStoreResult.status === 'fulfilled') {
				vectorStore = vectorStoreResult.value;
				vectorStoreForm = vectorStoreDraft(vectorStoreResult.value);
			} else {
				vectorStore = {
					enabled: false,
					type: 'pgvector',
					supported: false,
					runtime_connected: false,
					restart_required: false,
					editable: false,
					managed_by: 'config.json',
				};
				vectorStoreForm = vectorStoreDraft(vectorStore);
				loadWarning = text(
					'当前服务端未提供向量存储配置接口，缓存存储设置暂不可用；请确认服务端版本已启用该接口。',
					'The server does not expose the vector-store configuration endpoint; cache storage settings are unavailable until the server enables it.',
				);
			}
			applyConfig(plugin && isJsonRecord(plugin.config) ? plugin.config : {});
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.loadFailed'));
		} finally {
			isLoading = false;
		}
	}

	function payload(): JsonRecord {
		if (form.ttl < 0) throw new Error(i18n.t('elygate.cacheTtlInvalid'));
		if (form.threshold < 0 || form.threshold > 1) throw new Error(i18n.t('elygate.cacheThresholdInvalid'));
		if (form.conversationHistoryThreshold < 1 || form.conversationHistoryThreshold > 50) throw new Error(i18n.t('elygate.cacheHistoryInvalid'));
		const base: JsonRecord = {
			ttl: form.ttl,
			threshold: form.threshold,
			conversation_history_threshold: form.conversationHistoryThreshold,
			exclude_system_prompt: form.excludeSystemPrompt,
			cache_by_model: form.cacheByModel,
			cache_by_provider: form.cacheByProvider,
			vector_store_namespace: form.vectorStoreNamespace.trim() || undefined,
			default_cache_key: form.defaultCacheKey.trim() || undefined,
		};
		if (mode === 'direct') return { ...base, dimension: 1 };
		if (!form.provider || !form.embeddingModel.trim() || form.dimension <= 1) throw new Error(i18n.t('elygate.semanticCacheRequired'));
		return { ...base, provider: form.provider, embedding_model: form.embeddingModel.trim(), dimension: form.dimension };
	}

	async function save(enabled = plugin?.enabled === true): Promise<void> {
		if (isMutating) return;
		const pluginSnapshot = plugin;
		const formSnapshot = JSON.stringify(form);
		const modeSnapshot = mode;
		isSaving = true;
		error = '';
		notice = '';
		try {
			const body = {
				enabled,
				config: pluginConfigForMutation(enabled, plugin?.config, payload),
				path: plugin?.path ?? null,
				placement: plugin?.placement ?? null,
				order: plugin?.order ?? null,
			};
			const response = plugin
				? await requestJson<JsonRecord>(`/api/plugins/${PLUGIN_NAME}`, { method: 'PUT', body: JSON.stringify(body) })
				: await requestJson<JsonRecord>('/api/plugins', { method: 'POST', body: JSON.stringify({ name: PLUGIN_NAME, ...body }) });
			if (pluginSnapshot !== plugin || JSON.stringify(form) !== formSnapshot || mode !== modeSnapshot) return;
			plugin = pluginFromMutationResponse(response);
			applyConfig(isJsonRecord(plugin.config) ? plugin.config : {});
			notice = i18n.t('elygate.saveSuccess');
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			isSaving = false;
		}
	}

	async function saveVectorStore(): Promise<void> {
		if (!vectorStore || !vectorStore.editable) return;
		if (isMutating) return;
		if (vectorStoreForm.enabled && !vectorStoreForm.connectionString.trim()) {
			error = i18n.t('elygate.vectorStoreConnectionRequired');
			return;
		}
		isSavingVectorStore = true;
		const vectorStoreSnapshot = vectorStore;
		const vectorStoreFormSnapshot = JSON.stringify(vectorStoreForm);
		error = '';
		notice = '';
		try {
			const response = await requestJson<VectorStoreConfigResponse>('/api/vector-store-config', {
				method: 'PUT',
				body: JSON.stringify(vectorStorePayload(vectorStoreForm, vectorStore)),
			});
			if (vectorStoreSnapshot !== vectorStore || JSON.stringify(vectorStoreForm) !== vectorStoreFormSnapshot) return;
			vectorStore = response;
			vectorStoreForm = vectorStoreDraft(vectorStore);
			notice = i18n.t('elygate.vectorStoreSaved');
		} catch (cause) {
			error = displayError(cause, i18n.t('elygate.operationFailed'));
		} finally {
			isSavingVectorStore = false;
		}
	}

	async function clearCache(kind: 'id' | 'key'): Promise<void> {
		if (isMutating) return;
		const value = (kind === 'id' ? cacheId : cacheKey).trim();
		if (!value || !(await confirmAction({ message: i18n.t('elygate.confirmAction'), variant: 'danger' }))) return;
		isClearing = true;
		try {
			await requestJson(`/api/cache/${kind === 'id' ? 'clear' : 'clear-by-key'}/${encodeURIComponent(value)}`, { method: 'DELETE' });
			notice = i18n.t('elygate.cacheCleared');
			if (kind === 'id') cacheId = ''; else cacheKey = '';
		} catch (cause) { error = displayError(cause, i18n.t('elygate.operationFailed')); }
		finally { isClearing = false; }
	}

	onMount(() => { void load(); });
</script>

<section class="page-shell">
	<header class="page-heading"><div><p class="eyebrow">{getAppName()} / {i18n.t('elygate.system')}</p><h1>{i18n.t('elygate.cachingConfig')}</h1><p>{i18n.t('elygate.cachingHint')}</p></div><div class="toggle"><span>{plugin?.enabled === true ? i18n.t('elygate.enabled') : i18n.t('elygate.disabled')}</span><button type="button" onclick={() => void save(plugin?.enabled !== true)} disabled={isMutating || cacheEnableBlocked} title={cacheEnableBlocked ? i18n.t('elygate.vectorStoreRequired') : undefined}>{plugin?.enabled === true ? i18n.t('elygate.disable') : i18n.t('elygate.enable')}</button>{#if cacheEnableBlocked}<span class="toggle-hint">{i18n.t('elygate.vectorStoreRequired')}</span>{/if}</div></header>
	{#if !vectorStoreConnected}<div class="notice warning">{i18n.t('elygate.vectorStoreRequired')}</div>{/if}{#if loadWarning}<div class="notice warning" role="status"><span>{loadWarning}</span> <button type="button" onclick={() => void load()} disabled={isLoading}>{text('重试', 'Retry')}</button></div>{/if}{#if error}<div class="notice error" role="alert">{error}</div>{/if}{#if notice}<div class="notice success" role="status">{notice}</div>{/if}
	<form class="vector-store-card" onsubmit={(event) => { event.preventDefault(); void saveVectorStore(); }}>
		<header><div><h2>{i18n.t('elygate.vectorStore')}</h2><p>{i18n.t('elygate.vectorStoreHint')}</p></div><span class={{ ok: vectorStoreConnected }}>{vectorStoreConnected ? i18n.t('elygate.conn.connected') : i18n.t('elygate.conn.disconnected')}</span></header>
		{#if vectorStore?.management_message}<div class="notice warning">{vectorStore.management_message}</div>{/if}
		{#if vectorStore?.restart_required}<div class="notice warning"><strong>{i18n.t('elygate.restartRequired')}</strong> {vectorStore.restart_reason ?? ''}<p>{i18n.t('elygate.restartInstructions')}</p></div>{/if}
		<div class="form-grid">
			{#if vectorStore?.supported === false}
				<label>{i18n.t('elygate.vectorStoreType')}<input value={vectorStore?.type ?? 'pgvector'} disabled /></label>
			{:else}
				<label>{i18n.t('elygate.vectorStoreType')}<select bind:value={vectorStoreForm.type} disabled={vectorStore ? !vectorStore.editable || isMutating : true}><option value="pgvector">pgvector</option><option value="sqlite">sqlite</option></select></label>
				{#if vectorStoreForm.type === 'pgvector'}
					<label>{i18n.t('elygate.pgvectorConnection')}<input type="password" autocomplete="new-password" bind:value={vectorStoreForm.connectionString} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="postgres://…" /></label>
					<label>{i18n.t('elygate.pgvectorSchema')}<input bind:value={vectorStoreForm.schema} disabled={vectorStore ? !vectorStore.editable || isMutating : true} /></label>
					<label>{i18n.t('elygate.pgvectorMaxConns')}<input inputmode="numeric" bind:value={vectorStoreForm.maxConns} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="8" /></label>
					<label>{i18n.t('elygate.pgvectorMinConns')}<input inputmode="numeric" bind:value={vectorStoreForm.minConns} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="1" /></label>
					<label>{i18n.t('elygate.pgvectorConnectTimeout')}<input bind:value={vectorStoreForm.connectTimeout} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="5s" /></label>
					<label>{i18n.t('elygate.pgvectorStatementTimeout')}<input bind:value={vectorStoreForm.statementTimeout} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="15s" /></label>
					<label>{i18n.t('elygate.pgvectorMaxConnLifetime')}<input bind:value={vectorStoreForm.maxConnLifetime} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="30m" /></label>
					<label>{i18n.t('elygate.pgvectorMaxConnIdleTime')}<input bind:value={vectorStoreForm.maxConnIdleTime} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="5m" /></label>
				{:else}
					<label>{i18n.t('elygate.sqliteVectorPath')}<input bind:value={vectorStoreForm.path} disabled={vectorStore ? !vectorStore.editable || isMutating : true} placeholder="/app/data/elygate.db" /></label>
				{/if}
			{/if}
		</div>
		{#if vectorStore?.supported !== false}<div class="vector-store-actions"><label><input type="checkbox" bind:checked={vectorStoreForm.enabled} disabled={vectorStore ? !vectorStore.editable || isMutating : true} />{i18n.t('elygate.enablePgvector')}</label><button class="primary" type="submit" disabled={!vectorStore?.editable || isMutating}>{i18n.t('elygate.saveVectorStore')}</button></div>{/if}
	</form>
	<form onsubmit={(event) => { event.preventDefault(); void save(); }}>
		<div class="mode-picker"><button type="button" class={{ "is-active": mode === 'direct' }} disabled={isMutating} onclick={() => (mode = 'direct')}>{i18n.t('elygate.directCache')}</button><button type="button" class={{ "is-active": mode === 'semantic' }} disabled={isMutating} onclick={() => (mode = 'semantic')}>{i18n.t('elygate.semanticCache')}</button></div>
		<div class="form-grid">
			{#if mode === 'semantic'}<label>{i18n.t('elygate.provider')}<select bind:value={form.provider} disabled={isMutating}><option value="">{i18n.t('elygate.selectProvider')}</option>{#each providers as item (String(item.name))}<option value={String(item.name)}>{String(item.name)}</option>{/each}</select></label><label>{i18n.t('elygate.embeddingModel')}<input bind:value={form.embeddingModel} disabled={isMutating} /></label><label>{i18n.t('elygate.embeddingDimension')}<input type="number" min="2" bind:value={form.dimension} disabled={isMutating} /></label>{/if}
			<label>{i18n.t('elygate.cacheTtl')}<input type="number" min="0" bind:value={form.ttl} disabled={isMutating} /></label><label>{i18n.t('elygate.similarityThreshold')}<input type="number" min="0" max="1" step="0.01" bind:value={form.threshold} disabled={isMutating} /></label><label>{i18n.t('elygate.conversationThreshold')}<input type="number" min="1" max="50" bind:value={form.conversationHistoryThreshold} disabled={isMutating} /></label><label>{i18n.t('elygate.vectorNamespace')}<input bind:value={form.vectorStoreNamespace} disabled={isMutating} /></label><label>{i18n.t('elygate.defaultCacheKey')}<input bind:value={form.defaultCacheKey} disabled={isMutating} /></label>
		</div>
		<div class="switches"><label><input type="checkbox" bind:checked={form.excludeSystemPrompt} disabled={isMutating} />{i18n.t('elygate.excludeSystemPrompt')}</label><label><input type="checkbox" bind:checked={form.cacheByModel} disabled={isMutating} />{i18n.t('elygate.cacheByModel')}</label><label><input type="checkbox" bind:checked={form.cacheByProvider} disabled={isMutating} />{i18n.t('elygate.cacheByProvider')}</label></div>
		<footer><button class="primary" type="submit" disabled={isMutating || isLoading}>{i18n.t('elygate.save')}</button></footer>
	</form>
	<section class="cache-tools"><h2>{i18n.t('elygate.cacheManagement')}</h2><p>{i18n.t('elygate.cacheManagementHint')}</p><div><input bind:value={cacheId} placeholder={i18n.t('elygate.cacheId')} disabled={isMutating} /><button type="button" disabled={isMutating} onclick={() => void clearCache('id')}>{i18n.t('elygate.clear')}</button></div><div><input bind:value={cacheKey} placeholder={i18n.t('elygate.cacheKey')} disabled={isMutating} /><button type="button" disabled={isMutating} onclick={() => void clearCache('key')}>{i18n.t('elygate.clear')}</button></div></section>
</section>

<style>
	.page-shell { color: var(--foreground); max-width: 980px; margin: 0 auto; padding: 1.5rem; }
	.page-heading, .toggle, footer, .mode-picker, .switches, .cache-tools > div { align-items: center; display: flex; gap: .55rem; }
	.toggle { flex-wrap: wrap; justify-content: flex-end; }
	.toggle-hint { color: var(--muted-foreground); flex-basis: 100%; font-size: .72rem; max-width: 20rem; text-align: right; }
	.page-heading { align-items: start; justify-content: space-between; margin-bottom: 1rem; }
	.eyebrow { color: var(--primary); font-size: .75rem; font-weight: 700; letter-spacing: .12em; margin: 0 0 .4rem; text-transform: uppercase; }
	h1 { margin: 0; } .page-heading p, .cache-tools p { color: var(--muted-foreground); margin: .5rem 0 0; }
	button { background: var(--muted); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); cursor: pointer; font-weight: 650; padding: .55rem .7rem; }
	button.primary, button.is-active { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	form, .cache-tools, .vector-store-card { background: var(--card); border: 1px solid var(--border); border-radius: .8rem; display: grid; gap: 1rem; padding: 1rem; }
	.vector-store-card { margin-bottom: 1rem; }
	.vector-store-card > header, .vector-store-actions { align-items: center; display: flex; gap: 1rem; justify-content: space-between; }
	.vector-store-card h2 { font-size: 1rem; margin: 0; }
	.vector-store-card header p { color: var(--muted-foreground); font-size: .8rem; margin: .3rem 0 0; }
	.vector-store-card header > span { border: 1px solid var(--border); border-radius: 999px; color: var(--muted-foreground); font-size: .72rem; padding: .25rem .55rem; }
	.vector-store-card header > span.ok { color: var(--primary); }
	.vector-store-actions label { align-items: center; display: flex; }
	.form-grid { display: grid; gap: .7rem; grid-template-columns: repeat(3, minmax(0, 1fr)); }
	label { display: grid; font-size: .8rem; font-weight: 650; gap: .35rem; }
	input, select { background: var(--background); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); padding: .6rem; }
	.switches { align-items: start; flex-wrap: wrap; }
	.switches label { align-items: center; display: flex; }
	footer { justify-content: flex-end; }
	.cache-tools { margin-top: 1rem; }
	.cache-tools h2 { font-size: 1rem; margin: 0; }
	.cache-tools input { flex: 1; }
	.notice { border-radius: .65rem; margin-bottom: .8rem; padding: .7rem .85rem; }
	.notice.error { background: color-mix(in oklch, var(--destructive) 10%, transparent); color: var(--destructive); }
	.notice.success { background: color-mix(in oklch, var(--primary) 12%, transparent); color: var(--primary); }
	.notice.warning { background: color-mix(in oklch, #d97706 12%, transparent); color: #b45309; }
	.notice.warning p { margin: .45rem 0 0; }
	.notice.warning button { margin-left: .5rem; padding: .25rem .5rem; }
	@media (max-width: 760px) { .page-heading { flex-direction: column; } .form-grid { grid-template-columns: 1fr 1fr; } }
	@media (max-width: 520px) { .form-grid { grid-template-columns: 1fr; } }
</style>
