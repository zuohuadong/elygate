<script lang="ts">
	import { getAppName } from '../lib/branding';
	import { onMount } from 'svelte';
	import { useTranslation } from '@svadmin/core/i18n';
	import { displayValue, getTotal, isJsonRecord, isResponseUnloaded, isSavedNotAppliedError, requestJson, type JsonRecord } from '../lib/api';
	import { displayError, prettyJson, reportMutationError } from '../lib/forms';
	import { confirmAction } from '../lib/confirm.svelte';
	import { formatPagination } from '../lib/display-format';
	import {
		WEBHOOK_EVENTS,
		buildWebhookPayload,
		buildWebhookQuery,
		emptyWebhookDraft,
		endpointPayload,
		webhookDraftFromEndpoint,
		type WebhookDraft,
		type WebhookEvent,
	} from '../lib/webhooks';

	interface Props { resourceName: string; }
	type ModalKind = 'editor' | 'detail' | 'secret' | null;

	const PAGE_SIZE = 25;
	const DELIVERY_PAGE_SIZE = 50;
	const tuningFields: { key: keyof Pick<WebhookDraft, 'maxRetries' | 'retryBackoffInitialSeconds' | 'retryBackoffMaxSeconds' | 'attemptTimeoutSeconds' | 'maxResponsePayloadKbs' | 'maxConcurrentDeliveries'>; zh: string; en: string; fallback: number }[] = [
		{ key: 'maxRetries', zh: '最大重试次数', en: 'Max retries', fallback: 4 },
		{ key: 'retryBackoffInitialSeconds', zh: '初始重试间隔（秒）', en: 'Initial backoff (seconds)', fallback: 30 },
		{ key: 'retryBackoffMaxSeconds', zh: '最大重试间隔（秒）', en: 'Max backoff (seconds)', fallback: 1800 },
		{ key: 'attemptTimeoutSeconds', zh: '单次投递超时（秒）', en: 'Attempt timeout (seconds)', fallback: 10 },
		{ key: 'maxResponsePayloadKbs', zh: '最大响应载荷（KB）', en: 'Max response payload (KB)', fallback: 256 },
		{ key: 'maxConcurrentDeliveries', zh: '最大并发投递数', en: 'Max concurrent deliveries', fallback: 10 },
	];
	let { resourceName }: Props = $props();
	const i18n = useTranslation();
	let endpoints = $state.raw<JsonRecord[]>([]);
	let total = $state(0);
	let offset = $state(0);
	let search = $state('');
	let eventFilters = $state<string[]>([]);
	let statusFilter = $state<'' | 'enabled' | 'disabled'>('');
	let isLoading = $state(true);
	let isSaving = $state(false);
	let busyId = $state('');
	let error = $state('');
	let notice = $state('');
	let modal = $state<ModalKind>(null);
	let selected = $state.raw<JsonRecord | null>(null);
	let editingId = $state('');
	let draft = $state<WebhookDraft>(emptyWebhookDraft());
	let secretName = $state('');
	let secretValue = $state('');
	let secretNotApplied = $state(false);
	let testEvent = $state<WebhookEvent>('async_job.completed');
	let deliveries = $state.raw<JsonRecord[]>([]);
	let deliveryTotal = $state(0);
	let deliveryOffset = $state(0);
	let isDeliveryLoading = $state(false);
	let loadSeq = 0;
	let deliveryLoadSeq = 0;
	let detailContextSeq = 0;
	const currentPage = $derived(Math.floor(offset / PAGE_SIZE) + 1);
	const totalPages = $derived(Math.max(1, Math.ceil(total / PAGE_SIZE)));
	const deliveryPage = $derived(Math.floor(deliveryOffset / DELIVERY_PAGE_SIZE) + 1);
	const deliveryPages = $derived(Math.max(1, Math.ceil(deliveryTotal / DELIVERY_PAGE_SIZE)));

	function text(zh: string, en: string): string { return i18n.locale === 'zh-CN' ? zh : en; }
	function list(payload: unknown, key: string): JsonRecord[] {
		if (!isJsonRecord(payload) || !Array.isArray(payload[key])) return [];
		return payload[key].filter(isJsonRecord);
	}
	function idOf(record: JsonRecord): string { return typeof record.id === 'string' ? record.id : ''; }
	function date(value: unknown): string {
		if (typeof value !== 'string' || !value) return '—';
		const parsed = new Date(value);
		return Number.isNaN(parsed.getTime()) ? value : parsed.toLocaleString(i18n.locale);
	}
	function eventLabel(event: string): string {
		return event === 'async_job.completed'
			? text('异步任务完成', 'Async job completed')
			: event === 'async_job.failed'
				? text('异步任务失败', 'Async job failed')
				: event === 'budget.threshold_reached'
					? text('预算阈值触发', 'Budget threshold reached')
					: event;
	}
	function eventDescription(event: WebhookEvent): string {
		return event === 'async_job.completed'
			? text('异步任务成功完成。', 'An async job completed successfully.')
			: event === 'async_job.failed'
				? text('异步任务达到终态失败。', 'An async job reached a terminal failure.')
				: text('项目或应用预算越过 80% 或 100% 阈值。', 'A project or application budget crossed the 80% or 100% threshold.');
	}
	function validationMessage(cause: unknown): string {
		if (!(cause instanceof Error)) return text('保存失败。', 'Failed to save.');
		if (cause.message === 'name-required') return text('名称为必填项。', 'Name is required.');
		if (cause.message === 'url-invalid') return text('请输入有效的 HTTP(S) 地址。', 'Enter a valid HTTP(S) URL.');
		if (cause.message === 'http-private-required') return text('HTTP 地址必须显式启用“允许私有网络”。', 'HTTP URLs require “Allow private network”.');
		if (cause.message === 'events-required') return text('至少订阅一个事件。', 'Subscribe to at least one event.');
		if (cause.message.startsWith('header-value:')) return text(`请求头 ${cause.message.slice(13)} 缺少值。`, `Header ${cause.message.slice(13)} requires a value.`);
		if (cause.message.startsWith('invalid:')) return text('投递参数必须是非负整数。', 'Delivery tuning values must be non-negative integers.');
		return cause.message;
	}
	function detailMatches(sequence: number, endpointId: string): boolean {
		return sequence === detailContextSeq && modal === 'detail' && Boolean(selected) && idOf(selected!) === endpointId;
	}
	function closeModal(): void {
		detailContextSeq += 1;
		modal = null;
	}

	async function load(reset = false): Promise<void> {
		if (reset) offset = 0;
		const sequence = ++loadSeq;
		const requestedOffset = offset;
		isLoading = true; error = '';
		try {
			const payload = await requestJson<unknown>(`/api/webhooks?${buildWebhookQuery({ search, events: eventFilters, status: statusFilter, limit: PAGE_SIZE, offset: requestedOffset })}`);
			if (sequence !== loadSeq || offset !== requestedOffset) return;
			endpoints = list(payload, 'endpoints');
			total = getTotal(payload, endpoints.length);
			if (selected && modal === 'detail') selected = endpoints.find((endpoint) => idOf(endpoint) === idOf(selected!)) ?? selected;
			if (total === 0 && requestedOffset !== 0) { offset = 0; await load(); return; }
			if (total > 0 && requestedOffset >= total) { offset = Math.floor((total - 1) / PAGE_SIZE) * PAGE_SIZE; await load(); return; }
		} catch (cause) {
			if (sequence === loadSeq) error = displayError(cause, text('Webhook 加载失败。', 'Failed to load webhooks.'));
		}
		finally { if (sequence === loadSeq) isLoading = false; }
	}

	async function loadDeliveries(reset = false): Promise<void> {
		if (!selected) { deliveryLoadSeq += 1; isDeliveryLoading = false; return; }
		if (reset) deliveryOffset = 0;
		const sequence = ++deliveryLoadSeq;
		const endpointId = idOf(selected);
		const requestedOffset = deliveryOffset;
		isDeliveryLoading = true;
		try {
			const payload = await requestJson<unknown>(`/api/webhooks/${encodeURIComponent(endpointId)}/deliveries?limit=${DELIVERY_PAGE_SIZE}&offset=${requestedOffset}`);
			if (sequence !== deliveryLoadSeq || deliveryOffset !== requestedOffset || !selected || idOf(selected) !== endpointId || modal !== 'detail') return;
			const nextDeliveries = list(payload, 'deliveries');
			const pagination = isJsonRecord(payload) && isJsonRecord(payload.pagination) ? payload.pagination : {};
			const nextTotal = typeof pagination.total_count === 'number' ? pagination.total_count : nextDeliveries.length;
			if (nextTotal === 0 && requestedOffset !== 0) { deliveryOffset = 0; await loadDeliveries(); return; }
			if (nextTotal > 0 && requestedOffset >= nextTotal) { deliveryOffset = Math.floor((nextTotal - 1) / DELIVERY_PAGE_SIZE) * DELIVERY_PAGE_SIZE; await loadDeliveries(); return; }
			deliveries = nextDeliveries;
			deliveryTotal = nextTotal;
		} catch (cause) {
			if (sequence === deliveryLoadSeq && selected && idOf(selected) === endpointId && modal === 'detail') error = displayError(cause, text('投递历史加载失败。', 'Failed to load delivery history.'));
		}
		finally { if (sequence === deliveryLoadSeq) isDeliveryLoading = false; }
	}

	function openCreate(): void { if (isSaving || busyId) return; detailContextSeq += 1; editingId = ''; draft = emptyWebhookDraft(); modal = 'editor'; error = ''; }
	function openEdit(endpoint: JsonRecord): void { if (isSaving || busyId) return; detailContextSeq += 1; editingId = idOf(endpoint); draft = webhookDraftFromEndpoint(endpoint); modal = 'editor'; error = ''; }
	async function openDetails(endpoint: JsonRecord): Promise<void> { if (isSaving || busyId) return; detailContextSeq += 1; selected = endpoint; deliveryOffset = 0; testEvent = webhookDraftFromEndpoint(endpoint).events[0] ?? 'async_job.completed'; modal = 'detail'; error = ''; await loadDeliveries(); }
	function toggleDraftEvent(event: WebhookEvent): void {
		draft.events = draft.events.includes(event) ? draft.events.filter((current) => current !== event) : [...draft.events, event];
	}

	async function save(): Promise<void> {
		if (isSaving || busyId) return;
		const editingIdSnapshot = editingId;
		const draftSnapshot: WebhookDraft = { ...draft, events: [...draft.events] };
		const contextSnapshot = detailContextSeq;
		isSaving = true; error = ''; notice = '';
		try {
			const payload = buildWebhookPayload(draftSnapshot);
			const response = await requestJson<unknown>(editingIdSnapshot ? `/api/webhooks/${encodeURIComponent(editingIdSnapshot)}` : '/api/webhooks', { method: editingIdSnapshot ? 'PUT' : 'POST', body: JSON.stringify(payload) });
			const contextMatches = contextSnapshot === detailContextSeq && editingId === editingIdSnapshot && modal === 'editor';
			if (!contextMatches) return;
			modal = null;
			detailContextSeq += 1;
			if (!editingIdSnapshot && isJsonRecord(response) && typeof response.secret === 'string') revealSecret(isJsonRecord(response.endpoint) ? String(response.endpoint.name ?? draftSnapshot.name) : draftSnapshot.name, response.secret, isResponseUnloaded(response));
			else notice = text('Webhook 已更新。', 'Webhook updated.');
			await load();
		} catch (cause) { if (contextSnapshot === detailContextSeq && editingId === editingIdSnapshot && modal === 'editor') error = isSavedNotAppliedError(cause) ? reportMutationError(cause, text('保存失败。', 'Failed to save.'), () => load()) : validationMessage(cause); }
		finally { isSaving = false; }
	}

	function revealSecret(name: string, secret: string, notApplied = false): void { secretName = name; secretValue = secret; secretNotApplied = notApplied; modal = 'secret'; }
	async function copySecret(): Promise<void> {
		try { await navigator.clipboard.writeText(secretValue); notice = text('Secret 已复制。', 'Secret copied.'); }
		catch { error = text('无法访问剪贴板，请手动复制。', 'Clipboard unavailable; copy manually.'); }
	}

	async function toggleEndpoint(endpoint: JsonRecord): Promise<void> {
		const id = idOf(endpoint); if (!id || isSaving || busyId) return;
		busyId = id; error = '';
		try { await requestJson<unknown>(`/api/webhooks/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify(endpointPayload(endpoint, { disabled: endpoint.disabled !== true })) }); notice = endpoint.disabled === true ? text('Webhook 已启用。', 'Webhook enabled.') : text('Webhook 已停用。', 'Webhook disabled.'); await load(); }
		catch (cause) { error = reportMutationError(cause, text('状态更新失败。', 'Failed to update status.'), () => load()); }
		finally { busyId = ''; }
	}

	async function remove(endpoint: JsonRecord): Promise<void> {
		const id = idOf(endpoint); if (!id || isSaving || busyId || !(await confirmAction({ message: text(`确认删除 Webhook ${displayValue(endpoint.name)}？`, `Delete webhook ${displayValue(endpoint.name)}?`), variant: 'danger' }))) return;
		busyId = id; error = '';
		try { await requestJson<unknown>(`/api/webhooks/${encodeURIComponent(id)}`, { method: 'DELETE' }); if (selected && idOf(selected) === id) closeModal(); notice = text('Webhook 已删除。', 'Webhook deleted.'); await load(); }
		catch (cause) { error = reportMutationError(cause, text('删除失败。', 'Failed to delete.'), () => load()); }
		finally { busyId = ''; }
	}

	async function rotateSecret(endpoint: JsonRecord): Promise<void> {
		const id = idOf(endpoint); if (!id || isSaving || busyId || !(await confirmAction({ message: text('轮换后旧 Secret 将立即失效，确认继续？', 'The old secret becomes invalid immediately. Continue?'), variant: 'warning' }))) return;
		const contextSnapshot = detailContextSeq;
		const modalSnapshot = modal;
		const selectedSnapshot = idOf(selected ?? {});
		busyId = id; error = '';
		try {
			const response = await requestJson<unknown>(`/api/webhooks/${encodeURIComponent(id)}/rotate-secret`, { method: 'POST' });
			const contextMatches = contextSnapshot === detailContextSeq && modal === modalSnapshot && (modalSnapshot !== 'detail' || selectedSnapshot === id);
			if (!contextMatches) return;
			if (!isJsonRecord(response) || typeof response.secret !== 'string') throw new Error(text('服务端未返回 Secret。', 'Server did not return a secret.'));
			revealSecret(String(isJsonRecord(response.endpoint) ? response.endpoint.name ?? endpoint.name : endpoint.name), response.secret, isResponseUnloaded(response));
			await load();
		} catch (cause) {
			if (contextSnapshot === detailContextSeq && modal === modalSnapshot && (modalSnapshot !== 'detail' || selectedSnapshot === id)) error = reportMutationError(cause, text('Secret 轮换失败。', 'Failed to rotate secret.'), () => load());
		}
		finally { if (busyId === id) busyId = ''; }
	}

	async function testEndpoint(): Promise<void> {
		if (!selected || isSaving || busyId) return;
		const id = idOf(selected); const contextSnapshot = detailContextSeq; busyId = id; error = '';
		try {
			const response = await requestJson<unknown>(`/api/webhooks/${encodeURIComponent(id)}/test`, { method: 'POST', body: JSON.stringify({ event: testEvent }) });
			if (!detailMatches(contextSnapshot, id)) return;
			if (isJsonRecord(response) && response.delivered === true) notice = text(`测试投递成功，接收端返回 ${displayValue(response.receiver_status_code)}。`, `Test delivered; receiver returned ${displayValue(response.receiver_status_code)}.`);
			else throw new Error(isJsonRecord(response) && typeof response.error === 'string' ? response.error : text('接收端拒绝测试投递。', 'Receiver rejected the test delivery.'));
			await loadDeliveries(true);
		} catch (cause) { if (detailMatches(contextSnapshot, id)) error = displayError(cause, text('测试投递失败。', 'Test delivery failed.')); }
		finally { if (busyId === id) busyId = ''; }
	}

	async function redeliver(delivery: JsonRecord): Promise<void> {
		const id = idOf(delivery); if (!id || isSaving || busyId || !(await confirmAction({ message: text('确认重新投递该事件？', 'Redeliver this event?'), variant: 'info' }))) return;
		const endpointId = selected ? idOf(selected) : ''; const contextSnapshot = detailContextSeq;
		busyId = id; error = '';
		try {
			await requestJson<unknown>(`/api/webhooks/deliveries/${encodeURIComponent(id)}/redeliver`, { method: 'POST' });
			if (!detailMatches(contextSnapshot, endpointId)) return;
			notice = text('重新投递已入队。', 'Redelivery queued.');
			await loadDeliveries();
		} catch (cause) { if (detailMatches(contextSnapshot, endpointId)) error = displayError(cause, text('重新投递失败。', 'Redelivery failed.')); }
		finally { if (busyId === id) busyId = ''; }
	}

	onMount(() => {
		void load();
		const timer = window.setInterval(() => { if (modal !== 'editor' && modal !== 'secret') { void load(); if (modal === 'detail') void loadDeliveries(); } }, 5000);
		return () => window.clearInterval(timer);
	});
</script>

<section class="page-shell" data-resource={resourceName}>
	<header class="page-heading"><div><p class="eyebrow">{getAppName()} / {i18n.t('elygate.integrations')}</p><h1>Webhook</h1></div><button class="primary" type="button" disabled={isSaving || !!busyId} onclick={openCreate}>+ {text('添加端点', 'Add endpoint')}</button></header>
	{#if error}<div class="notice error" role="alert">{error}</div>{/if}
	{#if notice}<div class="notice success" role="status">{notice}</div>{/if}
	<form class="toolbar" onsubmit={(event) => { event.preventDefault(); void load(true); }}><label>{text('搜索', 'Search')}<input bind:value={search} placeholder={text('名称或 URL', 'Name or URL')} /></label><label>{text('事件', 'Events')}<select multiple bind:value={eventFilters}>{#each WEBHOOK_EVENTS as event (event)}<option value={event}>{eventLabel(event)}</option>{/each}</select></label><label>{text('状态', 'Status')}<select bind:value={statusFilter}><option value="">{text('全部', 'All')}</option><option value="enabled">{text('启用', 'Enabled')}</option><option value="disabled">{text('停用', 'Disabled')}</option></select></label><button type="submit">{text('应用筛选', 'Apply')}</button><button type="button" onclick={() => { search = ''; eventFilters = []; statusFilter = ''; void load(true); }}>{text('清除', 'Clear')}</button></form>
		<div class={["table-wrap endpoints-table", { loading: isLoading }]}><table><thead><tr><th>{text('名称', 'Name')}</th><th>URL</th><th>{text('事件', 'Events')}</th><th>{text('状态', 'Status')}</th><th>{text('连续失败', 'Failures')}</th><th>{text('最近成功', 'Last success')}</th><th>{text('操作', 'Actions')}</th></tr></thead><tbody>{#each endpoints as endpoint (idOf(endpoint))}<tr><td><strong>{displayValue(endpoint.name)}</strong></td><td><code>{displayValue(endpoint.url)}</code></td><td><div class="badges">{#each Array.isArray(endpoint.events) ? endpoint.events : [] as event (String(event))}<span>{eventLabel(String(event))}</span>{/each}</div></td><td><button class={["status-button", { enabled: endpoint.disabled !== true }]} type="button" disabled={!!busyId || isSaving} onclick={() => void toggleEndpoint(endpoint)}>{endpoint.disabled === true ? text('停用', 'Disabled') : text('启用', 'Enabled')}</button></td><td>{displayValue(endpoint.consecutive_failures || 0)}</td><td>{date(endpoint.last_success_at)}</td><td><div class="actions"><button type="button" disabled={isSaving || !!busyId} onclick={() => void openDetails(endpoint)}>{text('详情', 'Details')}</button><button type="button" disabled={isSaving || !!busyId} onclick={() => openEdit(endpoint)}>{text('编辑', 'Edit')}</button><button type="button" disabled={isSaving || !!busyId} onclick={() => void rotateSecret(endpoint)}>{text('轮换 Secret', 'Rotate secret')}</button><button class="danger" type="button" disabled={isSaving || !!busyId} onclick={() => void remove(endpoint)}>{text('删除', 'Delete')}</button></div></td></tr>{:else}<tr><td class="empty" colspan="7">{isLoading ? text('加载中…', 'Loading…') : text('没有匹配的 Webhook。', 'No matching webhooks.')}</td></tr>{/each}</tbody></table></div>
	<footer class="pagination"><span>{formatPagination(currentPage, totalPages, total, i18n.locale)}</span><div><button type="button" disabled={offset === 0 || isLoading} onclick={() => { offset = Math.max(0, offset - PAGE_SIZE); void load(); }}>{text('上一页', 'Previous')}</button><button type="button" disabled={offset + PAGE_SIZE >= total || isLoading} onclick={() => { offset += PAGE_SIZE; void load(); }}>{text('下一页', 'Next')}</button></div></footer>
</section>

{#if modal}
		<div class="modal-backdrop" role="presentation" onclick={(event) => { if (event.target === event.currentTarget && !isSaving && !busyId) closeModal(); }}><div class={["modal", { wide: modal === 'detail' }]} role="dialog" aria-modal="true" aria-labelledby="webhook-modal-title"><header><div><h2 id="webhook-modal-title">{modal === 'editor' ? (editingId ? text('编辑 Webhook', 'Edit webhook') : text('添加 Webhook', 'Add webhook')) : modal === 'secret' ? text('保存签名 Secret', 'Save signing secret') : displayValue(selected?.name)}</h2>{#if modal === 'detail'}<p>{displayValue(selected?.url)}</p>{/if}</div><button type="button" aria-label={text('关闭', 'Close')} disabled={isSaving || !!busyId} onclick={closeModal}>×</button></header>
		{#if modal === 'editor'}
				<div class="form-grid"><label>{text('名称', 'Name')}<input bind:value={draft.name} placeholder="billing-service" disabled={isSaving} /></label><label>{text('接收地址', 'Receiver URL')}<input bind:value={draft.url} placeholder="https://example.com/hooks/gateway" disabled={isSaving} /></label><fieldset class="span-2" disabled={isSaving}><legend>{text('订阅事件', 'Subscribed events')}</legend>{#each WEBHOOK_EVENTS as event (event)}<label class="check"><input type="checkbox" checked={draft.events.includes(event)} onchange={() => toggleDraftEvent(event)} /><span><strong>{eventLabel(event)}</strong><small>{eventDescription(event)}</small></span></label>{/each}</fieldset><label class="check"><input type="checkbox" bind:checked={draft.includeResponse} disabled={isSaving} />{text('包含任务响应载荷', 'Include response payload')}</label><label class="check"><input type="checkbox" bind:checked={draft.allowPrivateNetwork} disabled={isSaving} />{text('允许私有网络地址', 'Allow private network')}</label><label class="check"><input type="checkbox" bind:checked={draft.disabled} disabled={isSaving} />{text('创建为停用状态', 'Keep endpoint disabled')}</label><label class="span-2">{text('自定义请求头 JSON', 'Custom headers JSON')}<textarea class="json-editor" rows="7" bind:value={draft.headersJson} disabled={isSaving}></textarea><small>{text('字符串值会保存为 Secret；也可使用 {"type":"env","ref":"NAME"}。', 'String values are stored as secrets; env references may use {"type":"env","ref":"NAME"}.')}</small></label></div>
			<section class="tuning"><h3>{text('投递调优', 'Delivery tuning')}</h3><p>{text('留空或 0 使用投递工作器默认值。', 'Leave blank or use 0 for worker defaults.')}</p><div class="form-grid">{#each tuningFields as field (field.key)}<label>{text(field.zh, field.en)}<input type="number" min="0" bind:value={draft[field.key]} placeholder={String(field.fallback)} disabled={isSaving} /></label>{/each}</div></section>
				<footer><button type="button" disabled={isSaving || !!busyId} onclick={closeModal}>{text('取消', 'Cancel')}</button><button class="primary" type="button" disabled={isSaving || !!busyId} onclick={() => void save()}>{isSaving ? text('保存中…', 'Saving…') : text('保存', 'Save')}</button></footer>
		{/if}
		{#if modal === 'secret'}<div class="secret-panel">{#if secretNotApplied}<div class="notice warning" role="status">{i18n.t('elygate.secretSavedNotApplied')}</div>{/if}<p>{text('此 Secret 只显示一次。关闭前请复制到接收端配置；之后只能轮换，无法重新读取。', 'This secret is shown once. Copy it into the receiver configuration before closing; it cannot be read again, only rotated.')}</p><label>{text('端点', 'Endpoint')}<input readonly value={secretName} /></label><label>Secret<textarea readonly rows="4" value={secretValue}></textarea></label><button class="primary" type="button" onclick={() => void copySecret()}>{text('复制 Secret', 'Copy secret')}</button></div>{/if}
		{#if modal === 'detail' && selected}
			<div class="detail-actions"><label>{text('测试事件', 'Test event')}<select bind:value={testEvent} disabled={!!busyId}>{#each WEBHOOK_EVENTS as event (event)}<option value={event}>{eventLabel(event)}</option>{/each}</select></label><button class="primary" type="button" disabled={!!busyId || isSaving} onclick={() => void testEndpoint()}>{text('发送测试', 'Send test')}</button><button type="button" disabled={!!busyId || isSaving} onclick={() => { closeModal(); openEdit(selected!); }}>{text('编辑配置', 'Edit configuration')}</button><button type="button" disabled={!!busyId || isSaving} onclick={() => void rotateSecret(selected!)}>{text('轮换 Secret', 'Rotate secret')}</button></div>
			<div class="detail-grid"><article><h3>{text('订阅与安全', 'Subscriptions and security')}</h3><dl><div><dt>{text('事件', 'Events')}</dt><dd>{displayValue(selected.events)}</dd></div><div><dt>{text('附带响应', 'Include response')}</dt><dd>{selected.include_response === true ? text('是', 'Yes') : text('否', 'No')}</dd></div><div><dt>{text('私有网络', 'Private network')}</dt><dd>{selected.allow_private_network === true ? text('允许', 'Allowed') : text('禁止', 'Blocked')}</dd></div><div><dt>{text('请求头', 'Headers')}</dt><dd><code>{prettyJson(selected.headers, '{}')}</code></dd></div></dl></article><article><h3>{text('运行状态', 'Runtime status')}</h3><dl><div><dt>{text('状态', 'Status')}</dt><dd>{selected.disabled === true ? text('停用', 'Disabled') : text('启用', 'Enabled')}</dd></div><div><dt>{text('连续失败', 'Consecutive failures')}</dt><dd>{displayValue(selected.consecutive_failures || 0)}</dd></div><div><dt>{text('最近成功', 'Last success')}</dt><dd>{date(selected.last_success_at)}</dd></div><div><dt>{text('最近失败', 'Last failure')}</dt><dd>{date(selected.last_failure_at)}</dd></div></dl></article></div>
				<section class="deliveries"><div class="section-heading"><h3>{text('投递历史', 'Delivery history')}</h3><button type="button" onclick={() => void loadDeliveries()} disabled={isDeliveryLoading || !!busyId}>{text('刷新', 'Refresh')}</button></div><div class="table-wrap"><table><thead><tr><th>{text('时间', 'Time')}</th><th>{text('事件', 'Event')}</th><th>{text('来源 ID', 'Source ID')}</th><th>{text('尝试', 'Attempt')}</th><th>{text('结果', 'Outcome')}</th><th>{text('状态码', 'Status')}</th><th>{text('错误', 'Error')}</th><th></th></tr></thead><tbody>{#each deliveries as delivery (idOf(delivery))}<tr><td>{date(delivery.created_at)}</td><td>{eventLabel(String(delivery.event))}</td><td><code title={displayValue(delivery.resource_id || delivery.request_id)}>{displayValue(delivery.resource_id || delivery.request_id)}</code></td><td>{displayValue(delivery.attempt_no)}</td><td><span class="badge">{displayValue(delivery.outcome)}</span></td><td>{displayValue(delivery.status_code)}</td><td>{displayValue(delivery.error)}</td><td><button type="button" disabled={!!busyId || delivery.outcome === 'retryable_failure' || selected.disabled === true} onclick={() => void redeliver(delivery)}>{text('重新投递', 'Redeliver')}</button></td></tr>{:else}<tr><td class="empty" colspan="8">{isDeliveryLoading ? text('加载中…', 'Loading…') : text('暂无投递记录。', 'No deliveries yet.')}</td></tr>{/each}</tbody></table></div><footer class="pagination"><span>{formatPagination(deliveryPage, deliveryPages, deliveryTotal, i18n.locale)}</span><div><button type="button" disabled={deliveryOffset === 0 || isDeliveryLoading || !!busyId} onclick={() => { deliveryOffset = Math.max(0, deliveryOffset - DELIVERY_PAGE_SIZE); void loadDeliveries(); }}>{text('上一页', 'Previous')}</button><button type="button" disabled={deliveryOffset + DELIVERY_PAGE_SIZE >= deliveryTotal || isDeliveryLoading || !!busyId} onclick={() => { deliveryOffset += DELIVERY_PAGE_SIZE; void loadDeliveries(); }}>{text('下一页', 'Next')}</button></div></footer></section>
		{/if}
	</div></div>
{/if}

<style>
	.page-shell { margin: 0 auto; max-width: 1380px; padding: 1.5rem; }
	.page-heading, .modal > header, .modal > footer, .section-heading, .pagination, .detail-actions { align-items: center; display: flex; gap: .75rem; justify-content: space-between; }
	.page-heading { align-items: start; }
	.page-heading h1, .modal h2, .tuning h3, .deliveries h3 { margin: 0; }
	.page-heading h1 { font-size: 1.8rem; }
	.page-heading p, .modal header p, .tuning p { color: var(--muted-foreground); margin: .45rem 0 0; max-width: 860px; }
	.eyebrow { color: var(--primary) !important; font-size: .72rem; font-weight: 700; letter-spacing: .12em; text-transform: uppercase; }
	button, input, select, textarea, fieldset { border: 1px solid var(--border); border-radius: .55rem; color: var(--foreground); font: inherit; }
	button, select { background: var(--muted); cursor: pointer; padding: .55rem .7rem; }
	input, textarea { background: var(--background); padding: .6rem .7rem; }
	button.primary { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	button.danger { color: var(--destructive); }
	button:disabled { cursor: wait; opacity: .5; }
	.actions, .badges, .pagination div, .detail-actions { display: flex; flex-wrap: wrap; gap: .5rem; }
	.toolbar { align-items: end; display: grid; gap: .65rem; grid-template-columns: minmax(260px, 1.7fr) minmax(190px, .8fr) minmax(130px, .55fr) auto auto; margin: 1rem 0 .8rem; }
	.toolbar label, .form-grid label, .secret-panel label, .detail-actions label { color: var(--muted-foreground); display: grid; font-size: .75rem; gap: .32rem; }
	.toolbar input, .toolbar select { min-width: 0; width: 100%; }
	.toolbar select[multiple] { min-height: 4.6rem; }
	.table-wrap { background: var(--card); border: 1px solid var(--border); border-radius: .8rem; overflow-x: auto; }
	.table-wrap.loading { opacity: .65; }
	table { border-collapse: collapse; min-width: 980px; table-layout: fixed; width: 100%; }
	.deliveries table { min-width: 1120px; }
	th, td { border-bottom: 1px solid var(--border); font-size: .78rem; padding: .7rem .65rem; text-align: left; vertical-align: middle; }
	.endpoints-table th:nth-child(1) { width: 12%; } .endpoints-table th:nth-child(2) { width: 22%; } .endpoints-table th:nth-child(3) { width: 16%; } .endpoints-table th:nth-child(4) { width: 8%; } .endpoints-table th:nth-child(5) { width: 8%; } .endpoints-table th:nth-child(6) { width: 14%; } .endpoints-table th:nth-child(7) { width: 20%; }
	.deliveries th:nth-child(1) { width: 13%; } .deliveries th:nth-child(2) { width: 12%; } .deliveries th:nth-child(3) { width: 18%; } .deliveries th:nth-child(4) { width: 8%; } .deliveries th:nth-child(5) { width: 13%; } .deliveries th:nth-child(6) { width: 8%; } .deliveries th:nth-child(7) { width: 16%; } .deliveries th:nth-child(8) { width: 12%; }
	th { color: var(--muted-foreground); }
	td strong { display: block; }
	td code { display: block; max-width: 340px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
	.badges { align-items: center; }
	.badges span, .badge { background: var(--muted); border-radius: 999px; font-size: .68rem; padding: .18rem .48rem; }
	.status-button.enabled { color: var(--primary); }
	.status-button { text-decoration: none; }
	td .actions { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	td .actions button { min-width: 0; white-space: nowrap; }
	.empty { color: var(--muted-foreground); padding: 2rem; text-align: center; }
	.pagination { margin-top: .75rem; }
	.notice { border-radius: .65rem; margin-top: .8rem; padding: .75rem 1rem; }
	.notice.error { background: color-mix(in oklch, var(--destructive) 10%, transparent); color: var(--destructive); }
	.notice.success { background: color-mix(in oklch, var(--primary) 10%, transparent); color: var(--primary); }
	.notice.warning { background: color-mix(in oklch, var(--warning, #d97706) 14%, transparent); border: 1px solid color-mix(in oklch, var(--warning, #d97706) 35%, transparent); color: var(--foreground); margin-top: 0; }
	.modal-backdrop { align-items: center; background: rgb(0 0 0 / .55); display: flex; inset: 0; justify-content: center; padding: 1rem; position: fixed; z-index: 100; }
	.modal { background: var(--card); border: 1px solid var(--border); border-radius: 1rem; display: grid; gap: 1rem; max-height: 92vh; max-width: 820px; overflow: auto; padding: 1.15rem; width: 100%; }
	.modal.wide { max-width: 1180px; }
	.modal > footer { border-top: 1px solid var(--border); justify-content: end; padding-top: .9rem; }
	.form-grid { display: grid; gap: .75rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.form-grid input, .form-grid textarea { width: 100%; }
	.span-2 { grid-column: 1 / -1; }
	fieldset { display: grid; gap: .65rem; padding: .85rem; }
	fieldset legend { color: var(--muted-foreground); font-size: .75rem; padding: 0 .35rem; }
	label.check { align-items: start; display: flex; gap: .5rem; }
	label.check input { margin-top: .2rem; width: auto; }
	label.check span, label.check small { display: block; }
	label.check small, label small { color: var(--muted-foreground); margin-top: .15rem; }
	.tuning { border-top: 1px solid var(--border); padding-top: .9rem; }
	.json-editor, .secret-panel textarea { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .76rem; line-height: 1.5; }
	.secret-panel { display: grid; gap: .8rem; }
	.secret-panel p { background: color-mix(in oklch, var(--primary) 9%, transparent); border-radius: .6rem; margin: 0; padding: .8rem; }
	.detail-actions { justify-content: end; }
	.detail-grid { display: grid; gap: .8rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.detail-grid article { border: 1px solid var(--border); border-radius: .75rem; padding: .9rem; }
	.detail-grid h3 { margin: 0 0 .65rem; }
	dl { display: grid; gap: .55rem; margin: 0; }
	dl div { display: grid; gap: .2rem; grid-template-columns: 130px 1fr; }
	dt { color: var(--muted-foreground); font-size: .75rem; }
	dd { font-size: .78rem; margin: 0; overflow-wrap: anywhere; }
	dd code { white-space: pre-wrap; }
	.deliveries { border-top: 1px solid var(--border); padding-top: .9rem; }
	@media (max-width: 980px) { .toolbar { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
	@media (max-width: 760px) { .page-shell { padding: 1rem; } .page-heading, .pagination, .detail-actions { align-items: stretch; flex-direction: column; } .toolbar, .form-grid, .detail-grid { grid-template-columns: 1fr; } .span-2 { grid-column: auto; } dl div { grid-template-columns: 1fr; } }
</style>
