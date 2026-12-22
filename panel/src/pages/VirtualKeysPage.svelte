<script lang="ts">
	import { getAppName } from '../lib/branding';
	import { onMount } from 'svelte';
	import { useTranslation } from '@svadmin/core/i18n';
	import { displayError, reportMutationError } from '../lib/forms';
	import { confirmAction } from '../lib/confirm.svelte';
	import { encodePathSegment, getListPayload, getObjectPayload, getTotal, isResponseUnloaded, requestJson, type JsonRecord } from '../lib/api';
	import { formatPagination } from '../lib/display-format';
	import { resetDurationLabel } from '../lib/governance-management';
	import VirtualKeyRelayGrants from '../lib/VirtualKeyRelayGrants.svelte';
	import { relayGrantNames, relayGrantsPayload } from '../lib/relay-grants';

	interface McpConfigDraft { key: string; id?: number; clientName: string; tools: string; }
	interface BudgetDraft { key: string; maxLimit: string | number; resetDuration: string; }
	interface RateLimitDraft { tokenMaxLimit: string | number; tokenResetDuration: string; requestMaxLimit: string | number; requestResetDuration: string; }
	import { availableVirtualKeyProviders, duplicateVirtualKeyProviders, providerConfigsForForm, removedVirtualKeyProviderConfigCount, unavailableVirtualKeyProviders, virtualKeyProviderConfigsForPayload, virtualKeyOwnerForForm, virtualKeyOwnerForPayload, type VirtualKeyOwnerDraft } from '../lib/resource-forms';

	interface VirtualKeyForm {
		name: string;
		description: string;
		isActive: boolean;
		calendarAligned: boolean;
		expiresAt: string;
		owner: VirtualKeyOwnerDraft;
		mcpConfigs: McpConfigDraft[];
		relayNames: string[];
		budgets: BudgetDraft[];
		rateLimit: RateLimitDraft;
	}
	interface Props { resourceName: string; }
	let draftSequence = 0;
	function draftKey(prefix: string): string { draftSequence += 1; return `${prefix}-${draftSequence}`; }
	function emptyForm(): VirtualKeyForm {
		return { name: '', description: '', isActive: true, calendarAligned: false, expiresAt: '', owner: { type: '', id: '' }, mcpConfigs: [], relayNames: [], budgets: [], rateLimit: { tokenMaxLimit: '', tokenResetDuration: '1h', requestMaxLimit: '', requestResetDuration: '1h' } };
	}

	function stringValue(record: JsonRecord, key: string): string {
		return typeof record[key] === 'string' ? String(record[key]) : '';
	}

	function mcpConfigsForForm(value: unknown): JsonRecord[] {
		if (!Array.isArray(value)) return [];
		return value.filter((item): item is JsonRecord => !!item && typeof item === 'object' && !Array.isArray(item)).map((item) => {
			const client = item.mcp_client && typeof item.mcp_client === 'object' && !Array.isArray(item.mcp_client) ? item.mcp_client as JsonRecord : {};
			return {
				...(typeof item.id === 'number' ? { id: item.id } : {}),
				mcp_client_name: client.name ?? item.mcp_client_name,
				tools_to_execute: item.tools_to_execute ?? client.tools_to_execute ?? [],
			};
		});
	}

	function rateLimitForForm(value: unknown): JsonRecord {
		if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
		const source = value as JsonRecord;
		return {
			token_max_limit: source.token_max_limit,
			token_reset_duration: source.token_reset_duration,
			request_max_limit: source.request_max_limit,
			request_reset_duration: source.request_reset_duration,
		};
	}

	let { resourceName }: Props = $props();
	const i18n = useTranslation();
	let virtualKeys = $state.raw<JsonRecord[]>([]);
	let providers = $state.raw<JsonRecord[]>([]);
	let providerRoutes = $state<JsonRecord[]>([]);
	let modelsByProvider = $state.raw<Record<string, JsonRecord[]>>({});
	let keysByProvider = $state.raw<Record<string, JsonRecord[]>>({});
	let providerStatusAvailable = $state(false);
	let form = $state<VirtualKeyForm>(emptyForm());
	let initialRelayNames: string[] | undefined;
	let editing = $state<JsonRecord | null>(null);
	let isOpen = $state(false);
	let isLoading = $state(true);
	let isSaving = $state(false);
	let error = $state('');
	let nameError = $state('');
	let ownerError = $state('');
	let notice = $state('');
	let revealedKey = $state('');
	let revealedKeyNotApplied = $state(false);
	let total = $state(0);
	let page = $state(1);
	let loadSeq = 0;
	let mutatingIds = $state<string[]>([]);
	const pageSize = 20;
	const totalPages = $derived(Math.max(1, Math.ceil(total / pageSize)));
	const canAddProviderRoute = $derived(availableVirtualKeyProviders(providers, providerRoutes).length > 0);
	function durationLabel(duration: string): string { return resetDurationLabel(duration, i18n.locale); }
	function isMutating(id: string): boolean { return mutatingIds.includes(id); }
	function beginMutation(id: string): boolean {
		if (isMutating(id)) return false;
		mutatingIds = [...mutatingIds, id];
		return true;
	}
	function endMutation(id: string): void { mutatingIds = mutatingIds.filter((current) => current !== id); }
	function closeModal(): void { if (!isSaving) isOpen = false; }
	function handleModalKeydown(event: KeyboardEvent): void {
		if (isOpen && event.key === 'Escape') {
			event.preventDefault();
			closeModal();
		}
	}

	async function load(): Promise<void> {
		const sequence = ++loadSeq;
		const requestedPage = page;
		isLoading = true;
		error = '';
		try {
			const payload = await requestJson<unknown>(`/api/governance/virtual-keys?limit=${pageSize}&offset=${(page - 1) * pageSize}`);
			if (sequence !== loadSeq || page !== requestedPage) return;
			const nextKeys = getListPayload(payload);
			const nextTotal = getTotal(payload, nextKeys.length);
			const validPage = nextTotal > 0 ? Math.min(requestedPage, Math.max(1, Math.ceil(nextTotal / pageSize))) : 1;
			if (validPage !== requestedPage) {
				page = validPage;
				await load();
				return;
			}
			virtualKeys = nextKeys;
			total = nextTotal;
			try {
				const providerPayload = await requestJson('/api/providers');
				if (sequence !== loadSeq || page !== requestedPage) return;
				providers = getListPayload(providerPayload);
				providerStatusAvailable = true;
			} catch {
				if (sequence !== loadSeq || page !== requestedPage) return;
				providers = [];
				providerStatusAvailable = false;
			}
		} catch (cause) {
			if (sequence === loadSeq && page === requestedPage) error = displayError(cause, i18n.t('elygate.loadFailed'));
		} finally {
			if (sequence === loadSeq) isLoading = false;
		}
	}

	async function loadProviderOptions(providerName: string): Promise<void> {
		if (!providerName || (modelsByProvider[providerName] && keysByProvider[providerName])) return;
		const encoded = encodeURIComponent(providerName);
		try {
			const [modelPayload, keyPayload] = await Promise.all([
				requestJson<unknown>(`/api/models?unfiltered=true&limit=0&provider=${encoded}`),
				requestJson<unknown>(`/api/providers/${encoded}/keys`),
			]);
			modelsByProvider = { ...modelsByProvider, [providerName]: getListPayload(modelPayload) };
			keysByProvider = { ...keysByProvider, [providerName]: getListPayload(keyPayload) };
		} catch {
			// 不缓存失败结果；重新打开或切换供应商时会再次请求。
		}
	}

	function stringArray(value: unknown): string[] {
		return Array.isArray(value) ? value.map(String).filter(Boolean) : [];
	}

	function addProviderRoute(): void {
		const providerName = availableVirtualKeyProviders(providers, providerRoutes)[0]?.name;
		if (typeof providerName !== 'string') return;
		providerRoutes.push({ provider: providerName, allowed_models: ['*'], allow_all_keys: true });
		void loadProviderOptions(providerName);
	}

	function removeProviderRoute(index: number): void {
		providerRoutes.splice(index, 1);
	}

	function changeProvider(index: number, providerName: string): void {
		providerRoutes[index] = { provider: providerName, allowed_models: ['*'], allow_all_keys: true };
		void loadProviderOptions(providerName);
	}

	function setAllKeys(route: JsonRecord, checked: boolean): void {
		route.allow_all_keys = checked;
		if (checked) delete route.key_ids;
		else route.key_ids = [];
	}

	function toggleRouteValue(route: JsonRecord, field: 'allowed_models' | 'key_ids', value: string, checked: boolean): void {
		const current = stringArray(route[field]).filter((item) => item !== '*');
		route[field] = checked ? [...new Set([...current, value])] : current.filter((item) => item !== value);
		if (field === 'key_ids' && stringArray(route[field]).length > 0) route.allow_all_keys = false;
	}

	function setAllModels(route: JsonRecord, checked: boolean): void {
		route.allowed_models = checked ? ['*'] : [];
	}

	function providerWarning(record: JsonRecord): string {
		if (!providerStatusAvailable) return '';
		const unavailable = unavailableVirtualKeyProviders(record.provider_configs, providers);
		return unavailable.length
			? i18n.t('elygate.virtualKeyProviderUnavailable').replace('{providers}', unavailable.join(', '))
			: '';
	}

	function virtualKeyStatus(record: JsonRecord): string {
		if (record.is_active === false) return i18n.t('elygate.disabled');
		return providerWarning(record) || i18n.t('elygate.enabled');
	}

	function openCreate(): void {
		editing = null;
		form = emptyForm();
		initialRelayNames = undefined;
		providerRoutes = [];
		revealedKey = '';
		error = '';
		nameError = '';
		ownerError = '';
		isOpen = true;
	}

	function addMcpConfig(): void { form.mcpConfigs.push({ key: draftKey('mcp'), clientName: '', tools: '' }); }
	function removeMcpConfig(index: number): void { form.mcpConfigs.splice(index, 1); }
	function addBudget(): void { form.budgets.push({ key: draftKey('budget'), maxLimit: '', resetDuration: '1M' }); }
	function removeBudget(index: number): void { form.budgets.splice(index, 1); }
	function optionalPositiveInteger(value: string | number, label: string): number | undefined {
		if (value === '') return undefined;
		const parsed = Number(value);
		if (!Number.isInteger(parsed) || parsed < 1) throw new Error(`${label}${i18n.locale === 'zh-CN' ? '必须是大于 0 的整数。' : ' must be a positive integer.'}`);
		return parsed;
	}

	function openEdit(record: JsonRecord): void {
		let names: string[];
		let owner: VirtualKeyOwnerDraft;
		try {
			names = relayGrantNames(record.relay_grants);
			owner = virtualKeyOwnerForForm(record);
		}
		catch (cause) { error = displayError(cause, i18n.t('elygate.operationFailed')); return; }
		initialRelayNames = [...names];
		editing = record;
		revealedKey = '';
		providerRoutes = providerConfigsForForm(record.provider_configs).filter((item): item is JsonRecord => !!item && typeof item === 'object' && !Array.isArray(item));
		for (const route of providerRoutes) if (typeof route.provider === 'string') void loadProviderOptions(route.provider);
		form = {
			name: stringValue(record, 'name'),
			description: stringValue(record, 'description'),
			isActive: record.is_active !== false,
			calendarAligned: record.calendar_aligned === true,
			expiresAt: stringValue(record, 'expires_at'),
			owner,
			mcpConfigs: mcpConfigsForForm(record.mcp_configs).map((item) => ({ key: draftKey('mcp'), id: typeof item.id === 'number' ? item.id : undefined, clientName: String(item.mcp_client_name ?? ''), tools: Array.isArray(item.tools_to_execute) ? item.tools_to_execute.map(String).join(', ') : '' })),
			relayNames: names,
			budgets: (Array.isArray(record.budgets) ? record.budgets : []).filter((item): item is JsonRecord => !!item && typeof item === 'object' && !Array.isArray(item)).map((item) => ({ key: draftKey('budget'), maxLimit: typeof item.max_limit === 'number' ? item.max_limit : '', resetDuration: String(item.reset_duration ?? '1M') })),
			rateLimit: { tokenMaxLimit: Number(rateLimitForForm(record.rate_limit).token_max_limit) || '', tokenResetDuration: String(rateLimitForForm(record.rate_limit).token_reset_duration ?? '1h'), requestMaxLimit: Number(rateLimitForForm(record.rate_limit).request_max_limit) || '', requestResetDuration: String(rateLimitForForm(record.rate_limit).request_reset_duration ?? '1h') },
		};
		error = '';
		nameError = '';
		ownerError = '';
		isOpen = true;
	}

	async function save(): Promise<void> {
		if (isSaving) return;
		isSaving = true;
		error = '';
		nameError = '';
		ownerError = '';
		try {
			if (!form.name.trim()) {
				nameError = i18n.t('elygate.required').replace('{field}', i18n.t('elygate.virtualKeyName'));
				throw new Error(nameError);
			}
			if (form.owner.type && !form.owner.id.trim()) {
				ownerError = i18n.locale === 'zh-CN' ? '请填写归属 ID。' : 'Owner ID is required.';
				throw new Error(ownerError);
			}
			let providerConfigs: JsonRecord[];
			try {
				providerConfigs = virtualKeyProviderConfigsForPayload(
					JSON.parse(JSON.stringify(providerRoutes)) as unknown[],
					{ requireAllowedModels: !editing },
				);
			} catch (cause) {
				if (!editing && cause instanceof Error && cause.message.includes('.allowed_models')) {
					throw new Error(i18n.t('elygate.virtualKeyModelsRequired'));
				}
				throw cause;
			}
			const duplicateProviders = duplicateVirtualKeyProviders(providerConfigs);
			if (duplicateProviders.length) throw new Error(i18n.t('elygate.virtualKeyDuplicateProvider').replace('{providers}', duplicateProviders.join(', ')));
			for (const [index, route] of providerConfigs.entries()) {
				if (!String(route.provider ?? '').trim()) throw new Error(i18n.t('elygate.required').replace('{field}', `${i18n.t('elygate.provider')} #${index + 1}`));
			}
			const mcpConfigs = form.mcpConfigs.map((item, index) => {
				if (!item.clientName.trim()) throw new Error(i18n.t('elygate.required').replace('{field}', `${i18n.t('elygate.mcpConfigs')} #${index + 1}`));
				return { ...(item.id !== undefined ? { id: item.id } : {}), mcp_client_name: item.clientName.trim(), tools_to_execute: item.tools.split(',').map((tool) => tool.trim()).filter(Boolean) };
			});
			const budgets = form.budgets.map((item, index) => {
				const maxLimit = Number(item.maxLimit);
				if (!Number.isFinite(maxLimit) || maxLimit <= 0) throw new Error(`${i18n.t('elygate.budgets')} #${index + 1}${i18n.locale === 'zh-CN' ? '金额必须大于 0。' : ' amount must be greater than 0.'}`);
				return { max_limit: maxLimit, reset_duration: item.resetDuration };
			});
			const tokenMaxLimit = optionalPositiveInteger(form.rateLimit.tokenMaxLimit, i18n.t('elygate.tokenLimit'));
			const requestMaxLimit = optionalPositiveInteger(form.rateLimit.requestMaxLimit, i18n.t('elygate.requestLimit'));
			const rateLimit = { ...(tokenMaxLimit !== undefined ? { token_max_limit: tokenMaxLimit, token_reset_duration: form.rateLimit.tokenResetDuration } : {}), ...(requestMaxLimit !== undefined ? { request_max_limit: requestMaxLimit, request_reset_duration: form.rateLimit.requestResetDuration } : {}) };
			const removedProviderCount = removedVirtualKeyProviderConfigCount(editing?.provider_configs, providerConfigs);
			if (removedProviderCount > 0 && !(await confirmAction({ message: i18n.t('elygate.confirmReplaceVirtualKeyProviders').replace('{count}', String(removedProviderCount)), variant: 'warning' }))) return;
			const payload: JsonRecord = {
				name: form.name.trim(),
				description: form.description.trim(),
				is_active: form.isActive,
				calendar_aligned: form.calendarAligned,
				provider_configs: providerConfigs,
				mcp_configs: mcpConfigs,
				relay_grants: relayGrantsPayload(form.relayNames, initialRelayNames),
				budgets,
				rate_limit: Object.keys(rateLimit).length ? rateLimit : undefined,
				...virtualKeyOwnerForPayload(form.owner, editing),
			};
			if (form.expiresAt.trim() || editing) payload.expires_at = form.expiresAt.trim();
			let response: unknown;
			if (editing) {
				response = await requestJson(`/api/governance/virtual-keys/${encodePathSegment(stringValue(editing, 'id'))}`, { method: 'PUT', body: JSON.stringify(payload) });
			} else {
				response = await requestJson('/api/governance/virtual-keys', { method: 'POST', body: JSON.stringify(payload) });
			}
			const saved = getObjectPayload(response, 'virtual_key');
			// 创建和轮换会生成新值；普通编辑绝不能重新展示已存在的密钥。
			revealedKey = editing ? '' : stringValue(saved, 'value');
			revealedKeyNotApplied = !editing && isResponseUnloaded(response);
			notice = revealedKeyNotApplied ? '' : i18n.t('elygate.save');
			isOpen = false;
			await load();
		} catch (cause) {
			error = reportMutationError(cause, i18n.t('elygate.operationFailed'), () => load());
		} finally {
			isSaving = false;
		}
	}

	async function rotate(record: JsonRecord): Promise<void> {
		if (!(await confirmAction({ message: i18n.t('elygate.confirmRotate'), variant: 'warning' }))) return;
		const id = stringValue(record, 'id');
		if (!beginMutation(id)) return;
		error = '';
		try {
			const response = await requestJson(`/api/governance/virtual-keys/${encodePathSegment(id)}/rotate`, { method: 'POST' });
			const rotated = getObjectPayload(response, 'virtual_key');
			revealedKey = stringValue(rotated, 'value');
			revealedKeyNotApplied = isResponseUnloaded(response);
			notice = revealedKeyNotApplied ? '' : i18n.t('elygate.rotate');
			await load();
		} catch (cause) {
			error = reportMutationError(cause, i18n.t('elygate.operationFailed'), () => load());
		} finally {
			endMutation(id);
		}
	}

	async function remove(record: JsonRecord): Promise<void> {
		if (!(await confirmAction({ message: i18n.t('elygate.confirmDelete'), variant: 'danger' }))) return;
		const id = stringValue(record, 'id');
		if (!beginMutation(id)) return;
		try {
			await requestJson(`/api/governance/virtual-keys/${encodePathSegment(id)}`, { method: 'DELETE' });
			notice = i18n.t('elygate.delete');
			await load();
		} catch (cause) {
			error = reportMutationError(cause, i18n.t('elygate.operationFailed'), () => load());
		} finally {
			endMutation(id);
		}
	}

	async function copyKey(): Promise<void> {
		if (!revealedKey) return;
		try {
			await navigator.clipboard.writeText(revealedKey);
		} catch {
			error = i18n.t('elygate.copyFailed');
		}
	}

	function submit(event: SubmitEvent): void { event.preventDefault(); void save(); }
	onMount(() => { void load(); });
</script>

<section class="page-shell" data-resource={resourceName}>
	<header class="page-heading"><div><p class="eyebrow">{getAppName()} / {i18n.t('elygate.securityAccess')}</p><h1>{i18n.t('elygate.virtualKeys')}</h1><p>{i18n.t('elygate.securityNotice')}</p></div><div class="heading-actions"><button class="primary" type="button" onclick={() => void load()} disabled={isLoading}>{i18n.t('elygate.refresh')}</button><button class="primary" type="button" onclick={openCreate}>{i18n.t('elygate.create')}</button></div></header>
	{#if error}<div class="notice error" role="alert">{error}</div>{/if}
	{#if notice}<div class="notice success" role="status">{notice}</div>{/if}
	{#if revealedKey}<div class={["secret-reveal", { unloaded: revealedKeyNotApplied }]} role="status"><div><strong>{i18n.t('elygate.newKeyValue')}</strong><code>{revealedKey}</code>{#if revealedKeyNotApplied}<span class="warning-text">{i18n.t('elygate.secretSavedNotApplied')}</span>{/if}</div><button type="button" onclick={() => void copyKey()}>{i18n.t('elygate.copy')}</button><button type="button" onclick={() => { revealedKey = ''; revealedKeyNotApplied = false; }}>{i18n.t('elygate.close')}</button></div>{/if}
	<div class="table-wrap" aria-busy={isLoading}><table><thead><tr><th>{i18n.t('elygate.virtualKeyName')}</th><th>{i18n.t('elygate.status')}</th><th>{i18n.t('elygate.expiresAt')}</th><th>{i18n.t('elygate.description')}</th><th>{i18n.t('elygate.actions')}</th></tr></thead><tbody>{#each virtualKeys as key (stringValue(key, 'id'))}<tr><td><strong>{stringValue(key, 'name')}</strong></td><td class={providerWarning(key) ? 'warning-text' : undefined} title={providerWarning(key)}>{virtualKeyStatus(key)}</td><td>{stringValue(key, 'expires_at') || '—'}</td><td>{stringValue(key, 'description') || '—'}</td><td class="actions"><button type="button" disabled={isMutating(stringValue(key, 'id'))} onclick={() => openEdit(key)}>{i18n.t('elygate.edit')}</button><button type="button" disabled={isMutating(stringValue(key, 'id'))} onclick={() => void rotate(key)}>{i18n.t('elygate.rotate')}</button><button class="danger" type="button" disabled={isMutating(stringValue(key, 'id'))} onclick={() => void remove(key)}>{i18n.t('elygate.delete')}</button></td></tr>{:else}<tr><td colspan="5" class="empty">{i18n.t('elygate.noResults')}</td></tr>{/each}</tbody></table></div>
	<footer class="pagination"><span>{formatPagination(page, totalPages, total, i18n.locale)}</span><div><button type="button" disabled={page <= 1 || isLoading} onclick={() => { page -= 1; void load(); }}>{i18n.t('elygate.previous')}</button><button type="button" disabled={page >= totalPages || isLoading} onclick={() => { page += 1; void load(); }}>{i18n.t('elygate.next')}</button></div></footer>
</section>

<svelte:window onkeydown={handleModalKeydown} />

{#if isOpen}
	<div class="modal-backdrop" role="presentation" onclick={(event) => { if (event.target === event.currentTarget) closeModal(); }}>
		<div class="modal" role="dialog" aria-modal="true" aria-labelledby="vk-dialog-title">
			<header>
				<h2 id="vk-dialog-title">{editing ? i18n.t('elygate.edit') : i18n.t('elygate.create')} {i18n.t('elygate.virtualKeys')}</h2>
				<button type="button" disabled={isSaving} onclick={closeModal}>{i18n.t('elygate.close')}</button>
			</header>
			<form onsubmit={submit} novalidate>
				<label class={{ "name-invalid": !!nameError }}>{i18n.t('elygate.virtualKeyName')}<input bind:value={form.name} aria-invalid={nameError ? 'true' : 'false'} aria-describedby={nameError ? 'vk-name-error' : undefined} oninput={() => (nameError = '')} />{#if nameError}<small id="vk-name-error" class="field-error">{nameError}</small>{/if}</label>
				<label>{i18n.t('elygate.description')}<input bind:value={form.description} /></label>
				<div class="grid-two">
					<label>{i18n.locale === 'zh-CN' ? '归属类型' : 'Owner type'}<select bind:value={form.owner.type} onchange={() => { form.owner.id = ''; ownerError = ''; }} data-testid="vk-owner-type">
						<option value="">{i18n.locale === 'zh-CN' ? '无归属' : 'Unassigned'}</option>
						<option value="team_id">{i18n.t('elygate.teams')}</option>
						<option value="customer_id">{i18n.t('elygate.customers')}</option>
						<option value="business_unit_id">{i18n.locale === 'zh-CN' ? '业务单元' : 'Business unit'}</option>
					</select></label>
					{#if form.owner.type}<label>{i18n.locale === 'zh-CN' ? '归属 ID' : 'Owner ID'}<input bind:value={form.owner.id} data-testid="vk-owner-id" aria-invalid={ownerError ? 'true' : 'false'} aria-describedby={ownerError ? 'vk-owner-error' : undefined} oninput={() => (ownerError = '')} />{#if ownerError}<small id="vk-owner-error" class="field-error">{ownerError}</small>{/if}</label>{/if}
				</div>
				<label>{i18n.t('elygate.expiresAt')}<input bind:value={form.expiresAt} placeholder="2030-01-01T00:00:00Z" /></label>
				<div class="checks">
					<label><input type="checkbox" bind:checked={form.isActive} /> {i18n.t('elygate.enabled')}</label>
					<label><input type="checkbox" bind:checked={form.calendarAligned} /> {i18n.t('elygate.calendarAligned')}</label>
				</div>
				<fieldset class="route-editor">
					<legend>{i18n.t('elygate.providerConfigs')}</legend>
					{#each providerRoutes as route, routeIndex (route)}
						<section class="route-row">
							<header><strong>{i18n.t('elygate.provider')} #{routeIndex + 1}</strong><button class="danger" type="button" onclick={() => removeProviderRoute(routeIndex)}>{i18n.t('elygate.delete')}</button></header>
							<label>{i18n.t('elygate.provider')}<select value={String(route.provider ?? '')} onchange={(event) => changeProvider(routeIndex, event.currentTarget.value)}><option value="">{i18n.t('elygate.select')}</option>{#each availableVirtualKeyProviders(providers, providerRoutes, routeIndex) as provider (String(provider.name))}<option value={String(provider.name)}>{String(provider.name)}</option>{/each}</select></label>
							<label class="check"><input type="checkbox" checked={route.allow_all_keys === true} onchange={(event) => setAllKeys(route, event.currentTarget.checked)} />{i18n.t('elygate.virtualKeyAllowAllKeys')}</label>
							{#if route.allow_all_keys !== true}<div class="choice-grid"><strong>{i18n.t('elygate.providerKeys')}</strong>{#each keysByProvider[String(route.provider ?? '')] ?? [] as key (String(key.id ?? key.key_id))}<label class="check"><input type="checkbox" checked={stringArray(route.key_ids).includes(String(key.id ?? key.key_id))} onchange={(event) => toggleRouteValue(route, 'key_ids', String(key.id ?? key.key_id), event.currentTarget.checked)} />{String(key.name ?? key.id ?? key.key_id)}</label>{:else}<small>{i18n.t('elygate.empty')}</small>{/each}</div>{/if}
							<label class="check"><input type="checkbox" checked={stringArray(route.allowed_models).includes('*')} onchange={(event) => setAllModels(route, event.currentTarget.checked)} />{i18n.t('elygate.virtualKeyAllowAllModels')}</label>
							{#if !stringArray(route.allowed_models).includes('*')}<div class="choice-grid"><strong>{i18n.t('elygate.models')}</strong>{#each modelsByProvider[String(route.provider ?? '')] ?? [] as model (String(model.name))}<label class="check"><input type="checkbox" checked={stringArray(route.allowed_models).includes(String(model.name))} onchange={(event) => toggleRouteValue(route, 'allowed_models', String(model.name), event.currentTarget.checked)} />{String(model.name)}</label>{:else}<small>{i18n.t('elygate.empty')}</small>{/each}</div>{/if}
						</section>
					{:else}<p class="empty">{i18n.t('elygate.virtualKeyNoProviderRoutes')}</p>{/each}
					<button type="button" onclick={addProviderRoute} disabled={!canAddProviderRoute}>{i18n.t('elygate.virtualKeyAddProviderRoute')}</button>
					<small>{i18n.t('elygate.virtualKeyProviderConfigsHint')}</small>
				</fieldset>
				<fieldset class="structured-editor">
					<legend>{i18n.t('elygate.mcpConfigs')}</legend>
					{#each form.mcpConfigs as config, index (config.key)}<div class="structured-row"><label>{i18n.locale === 'zh-CN' ? 'MCP 客户端名称' : 'MCP client name'}<input bind:value={config.clientName} /></label><label>{i18n.locale === 'zh-CN' ? '允许工具（逗号分隔）' : 'Allowed tools (comma-separated)'}<input bind:value={config.tools} /></label><button class="danger" type="button" onclick={() => removeMcpConfig(index)}>{i18n.t('elygate.delete')}</button></div>{:else}<p class="empty">{i18n.locale === 'zh-CN' ? '未授权 MCP 客户端。' : 'No MCP clients are authorized.'}</p>{/each}
					<button type="button" onclick={addMcpConfig}>+ {i18n.locale === 'zh-CN' ? '添加 MCP 客户端' : 'Add MCP client'}</button>
				</fieldset>
				<VirtualKeyRelayGrants bind:names={form.relayNames} locale={i18n.locale === 'zh-CN' ? 'zh-CN' : 'en'} disabled={isSaving} />
				<fieldset class="structured-editor">
					<legend>{i18n.t('elygate.budgets')}</legend>
					{#each form.budgets as budget, index (budget.key)}<div class="structured-row"><label>{i18n.locale === 'zh-CN' ? '金额上限' : 'Amount limit'}<input type="number" min="0.01" step="0.01" bind:value={budget.maxLimit} /></label><label>{i18n.locale === 'zh-CN' ? '重置周期' : 'Reset window'}<select bind:value={budget.resetDuration}>{#each ['1m', '5m', '15m', '30m', '1h', '6h', '1d', '1w', '1M', '1Q'] as duration (duration)}<option value={duration}>{durationLabel(duration)}</option>{/each}</select></label><button class="danger" type="button" onclick={() => removeBudget(index)}>{i18n.t('elygate.delete')}</button></div>{:else}<p class="empty">{i18n.locale === 'zh-CN' ? '未设置预算。' : 'No budgets configured.'}</p>{/each}
					<button type="button" onclick={addBudget}>+ {i18n.t('elygate.addBudget')}</button>
				</fieldset>
				<fieldset class="structured-editor">
					<legend>{i18n.locale === 'zh-CN' ? '请求限流' : 'Rate limits'}</legend>
					<div class="grid-two"><label>{i18n.t('elygate.tokenLimit')}<input type="number" min="1" step="1" bind:value={form.rateLimit.tokenMaxLimit} /></label><label>{i18n.locale === 'zh-CN' ? '令牌重置周期' : 'Token reset window'}<select bind:value={form.rateLimit.tokenResetDuration}>{#each ['1m', '5m', '15m', '30m', '1h', '6h', '1d', '1w', '1M'] as duration (duration)}<option value={duration}>{durationLabel(duration)}</option>{/each}</select></label><label>{i18n.t('elygate.requestLimit')}<input type="number" min="1" step="1" bind:value={form.rateLimit.requestMaxLimit} /></label><label>{i18n.locale === 'zh-CN' ? '请求重置周期' : 'Request reset window'}<select bind:value={form.rateLimit.requestResetDuration}>{#each ['1m', '5m', '15m', '30m', '1h', '6h', '1d', '1w', '1M'] as duration (duration)}<option value={duration}>{durationLabel(duration)}</option>{/each}</select></label></div>
				</fieldset>
				<footer>
					<button type="button" disabled={isSaving} onclick={closeModal}>{i18n.t('elygate.cancel')}</button>
					<button class="primary" type="submit" disabled={isSaving}>{i18n.t('elygate.save')}</button>
				</footer>
			</form>
		</div>
	</div>
{/if}

<style>
	.page-shell { max-width: 1280px; margin: 0 auto; padding: 1.5rem; }
	.page-heading { align-items: flex-start; display: flex; justify-content: space-between; gap: 1rem; margin-bottom: 1.5rem; }
	.eyebrow { color: var(--primary); font-size: .75rem; font-weight: 700; letter-spacing: .12em; margin: 0 0 .45rem; text-transform: uppercase; }
	h1 { margin: 0; font-size: clamp(1.5rem, 3vw, 2.15rem); }
	.page-heading p { color: var(--muted-foreground); margin: .55rem 0 0; }
	.heading-actions, .actions, footer, .checks, .pagination, .pagination div { align-items: center; display: flex; gap: .5rem; }
	button { background: var(--muted); border: 1px solid var(--border); border-radius: .55rem; color: var(--foreground); cursor: pointer; font-weight: 600; padding: .55rem .75rem; white-space: nowrap; }
	button.primary { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	button.danger { color: var(--destructive); }
	.table-wrap { background: var(--card); border: 1px solid var(--border); border-radius: .9rem; overflow-x: auto; }
	table { border-collapse: collapse; min-width: 920px; width: 100%; }
	th, td { border-bottom: 1px solid var(--border); max-width: 320px; overflow: hidden; padding: .8rem 1rem; text-align: left; text-overflow: ellipsis; white-space: nowrap; }
	th { background: var(--muted); color: var(--muted-foreground); font-size: .75rem; text-transform: uppercase; }
	.notice, .secret-reveal { border-radius: .65rem; margin-bottom: 1rem; padding: .75rem 1rem; }
	.notice.error { background: color-mix(in oklch, var(--destructive) 10%, transparent); color: var(--destructive); }
	.notice.success, .secret-reveal { background: color-mix(in oklch, var(--primary) 12%, transparent); color: var(--primary); }
	.secret-reveal.unloaded { background: color-mix(in oklch, var(--warning, #d97706) 14%, transparent); border: 1px solid color-mix(in oklch, var(--warning, #d97706) 35%, transparent); }
	.warning-text { color: var(--warning, #b45309); font-weight: 650; }
	.secret-reveal { align-items: center; display: flex; gap: .5rem; justify-content: space-between; }
	.secret-reveal div { display: grid; gap: .35rem; min-width: 0; }
	.secret-reveal code { color: var(--foreground); overflow-wrap: anywhere; }
	.empty { color: var(--muted-foreground); text-align: center; }
	.modal-backdrop { align-items: center; background: rgb(0 0 0 / .45); display: flex; inset: 0; justify-content: center; padding: 1rem; position: fixed; z-index: 100; }
	.modal { background: var(--card); border: 1px solid var(--border); border-radius: 1rem; max-height: calc(100vh - 2rem); max-width: 820px; overflow: auto; padding: 1.25rem; width: 100%; }
	.modal > header { align-items: center; display: flex; justify-content: space-between; margin-bottom: 1rem; }
	h2 { margin: 0; }
	form { display: grid; gap: .85rem; }
	label { display: grid; font-size: .85rem; font-weight: 650; gap: .35rem; }
	label.name-invalid { color: var(--destructive); }
	.field-error { color: var(--destructive); font-size: .78rem; font-weight: 500; }
	input, select { background: var(--background); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); font: inherit; padding: .6rem .7rem; width: 100%; }
	.route-editor { border: 1px solid var(--border); border-radius: .65rem; display: grid; gap: .75rem; margin: 0; padding: .85rem; }
	.route-editor legend { font-size: .85rem; font-weight: 700; padding: 0 .3rem; }
	.structured-editor { border: 1px solid var(--border); border-radius: .65rem; display: grid; gap: .75rem; margin: 0; padding: .85rem; }
	.structured-editor legend { font-size: .85rem; font-weight: 700; padding: 0 .3rem; }
	.structured-row { align-items: end; display: grid; gap: .65rem; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto; }
	.pagination { justify-content: space-between; margin-top: 1rem; }
	.route-row { border-bottom: 1px solid var(--border); display: grid; gap: .7rem; padding-bottom: .85rem; }
	.route-row header { align-items: center; display: flex; justify-content: space-between; }
	.check { align-items: center; display: flex; font-weight: 500; gap: .45rem; }
	.check input { flex: 0 0 auto; width: auto; }
	.choice-grid { background: var(--muted); border-radius: .5rem; display: grid; gap: .45rem; max-height: 12rem; overflow: auto; padding: .65rem; }
	.grid-two { display: grid; gap: .75rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.checks { flex-wrap: wrap; gap: 1rem; }
	.checks label { align-items: center; display: flex; font-weight: 500; }
	.checks input { width: auto; }
	form footer { justify-content: flex-end; }
	@media (max-width: 760px) { .page-heading, .secret-reveal, .pagination { align-items: stretch; flex-direction: column; } .grid-two, .structured-row { grid-template-columns: 1fr; } }
</style>
