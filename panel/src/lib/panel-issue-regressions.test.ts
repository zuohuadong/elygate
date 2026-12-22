import { describe, expect, test } from 'bun:test';

function readSvadminComponent(component: string): Promise<string> {
	return Bun.file(new URL(`../../node_modules/@svadmin/ui/dist/components/${component}.svelte`, import.meta.url)).text();
}

describe('panel issue regressions', () => {
	test('relay log malformed responses use localized recovery text rather than an internal error code', async () => {
		const source = await Bun.file(new URL('../pages/RelayLogsPage.svelte', import.meta.url)).text();
		expect(source).toContain("cause instanceof Error && cause.message === 'invalid-relay-log-page'");
		expect(source).toContain("text('日志响应无效，请刷新重试。', 'Invalid log response. Refresh to retry.')");
		expect(source).toContain("displayError(cause, text('无法加载 Relay 日志。', 'Unable to load relay logs.'))");
	});

	test('provider keys route renders a dedicated key workspace', async () => {
		const source = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		expect(source).toContain("resourceName === 'provider-keys'");
		expect(source).toContain('provider-key-workspace');
		expect(source).toContain("i18n.t('elygate.providerKeys')");
	});

	test('credential editors use explicit form and autocomplete semantics', async () => {
		const providers = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		const caching = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		const routing = await Bun.file(new URL('../pages/RoutingNetworkSettingsPage.svelte', import.meta.url)).text();
		expect(providers).toContain('<form class="key-form" autocomplete="off"');
		expect(providers).toContain('autocomplete="off" required');
		expect(caching).toContain('<form class="vector-store-card"');
		expect(caching).toContain('<button class="primary" type="submit"');
		expect(routing).toContain('<form class={["proxy-grid", { disabled: !proxyDraft.enabled }]}');
	});

	test('credential and caching saves synchronously reject duplicate submissions', async () => {
		const providers = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		const caching = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		expect(providers).toMatch(/async function saveProvider\(\): Promise<void> \{\s*if \(hasActiveMutation\(\)\) return;/);
		expect(providers).toMatch(/async function saveKey\(\): Promise<void> \{[\s\S]*?if \(hasActiveMutation\(\)\) return;/);
		expect(caching).toMatch(/async function save\(enabled = plugin\?\.enabled === true\): Promise<void> \{\s*if \(isMutating\) return;/);
		expect(caching).toMatch(/async function saveVectorStore\(\): Promise<void> \{[\s\S]*?if \(isMutating\) return;/);
	});

	test('routing weights accept common values like 1 and 0.99', async () => {
		const source = await Bun.file(new URL('../pages/RoutingRulesPage.svelte', import.meta.url)).text();
		expect(source).toMatch(/type="number"[^>]*min="0"[^>]*max="1"[^>]*step="any"/);
		expect(source).not.toMatch(/step="0\.0*1"/);
	});

	test('complexity routing keeps technical enum values but localizes visible Chinese copy', async () => {
		const source = await Bun.file(new URL('../pages/RoutingNetworkSettingsPage.svelte', import.meta.url)).text();
		expect(source).toContain("text('路由治理', 'Routing governance')");
		expect(source).toContain("text('简单', 'Simple')");
		expect(source).not.toContain('简单（SIMPLE）');
		expect(source).not.toMatch(/>SIMPLE<|>MEDIUM<|>COMPLEX<|>REASONING</);
		expect(source).toContain('复杂度层级（complexity_tier）');
		expect(source).toContain('支持中文和英文关键词');
	});

	test('runtime config inherits the active theme foreground color', async () => {
		const source = await Bun.file(new URL('../pages/ConfigPage.svelte', import.meta.url)).text();
		expect(source).toContain('<ContentPageShell pageId={resourceName} width="wide">');
		expect(source).not.toContain('.page-shell');
	});

	test('budget status badges use theme foreground over semantic tinted surfaces', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlaneBudgetOverview.svelte', import.meta.url)).text();
		expect(source).toMatch(/\.state\s*\{[^}]*color:\s*var\(--foreground\)/);
		for (const [state, token] of [['healthy', 'success'], ['warning', 'warning'], ['exceeded', 'destructive']]) {
			const rule = source.match(new RegExp(`\\.state\\.${state}\\s*\\{([^}]+)\\}`))?.[1] ?? '';
			expect(rule).toContain(`var(--${token})`);
			expect(rule).toContain('transparent');
			expect(rule).not.toMatch(/(?:^|;)\s*color\s*:|#[\da-f]{3,8}\b/i);
		}
	});

	test('caching config identifies the system section instead of plugins', async () => {
		const source = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		expect(source).toMatch(/\{getAppName\(\)\}\s*\/\s*\{i18n\.t\('elygate\.system'\)\}/);
		expect(source).not.toContain('Elygate / Plugins');
	});

	test('runtime cache status links to the actionable storage configuration', async () => {
		const source = await Bun.file(new URL('../pages/ConfigPage.svelte', import.meta.url)).text();
		expect(source).toContain("href: '#/caching-config'");
	});

	test('request-log metrics use the same filters as the paginated log list', async () => {
		const source = await Bun.file(new URL('../pages/LogsPage.svelte', import.meta.url)).text();
		expect(source).toContain('function filterParams(): URLSearchParams');
		expect(source).toContain('requestJson<LogStats>(statsEndpoint())');
		expect(source).toContain('requestJson<LogStats>(statsEndpoint()).catch(() => ({}))');
		expect(source).toContain('requestJson<unknown>(endpoint())');
		expect(source).toContain('Promise.all([');
	});

	test('request-log detail opens from an explicit action instead of a row click', async () => {
		const source = await Bun.file(new URL('../pages/LogsPage.svelte', import.meta.url)).text();
		expect(source).toContain("i18n.t('elygate.inspect')");
		expect(source).not.toContain('tr onclick={() => void openDetail(log)}');
	});

	test('cost recalculation only resumes a persisted job id', async () => {
		const source = await Bun.file(new URL('../pages/LogsPage.svelte', import.meta.url)).text();
		expect(source).toContain("sessionStorage.getItem(RECALCULATION_JOB_KEY)");
		expect(source).toContain('recalculate-cost/status?id=');
		expect(source).toMatch(/terminalStatusObserved = true;\s+await applyCostRecalculationResult/);
		expect(source).toContain('if (terminalStatusObserved) sessionStorage.removeItem(RECALCULATION_JOB_KEY)');
		expect(source).toContain('isMissingCostRecalculation(cause) && sessionStorage.getItem(RECALCULATION_JOB_KEY) === job.id');
		expect(source).toContain('isMissingCostRecalculation(cause) && sessionStorage.getItem(RECALCULATION_JOB_KEY) === jobID');
		expect(source).not.toContain("requestJson<CostRecalculationStatus>('/api/logs/recalculate-cost/status'");
	});

	test('governance names do not append internal ids', async () => {
		const source = await Bun.file(new URL('../pages/GovernanceManagementPage.svelte', import.meta.url)).text();
		expect(source).toContain("{:else}<tr><td><strong>{nameOf(record)}</strong></td>");
	});

	test('virtual key status uses a value rather than a field label', async () => {
		const source = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(source).toContain("providerWarning(record) || i18n.t('elygate.enabled')");
		expect(source).not.toContain("providerWarning(record) || i18n.t('elygate.active')");
	});

	test('release check uses the same-origin backend proxy', async () => {
		const source = await Bun.file(new URL('../pages/PanelAssist.svelte', import.meta.url)).text();
		expect(source).toContain("Promise.race([");
		expect(source).toContain("requestJson<JsonRecord>('/api/latest-release')");
		expect(source).not.toContain("fetch('https://getbifrost.ai/latest-release'");
		expect(source).not.toContain('AbortController');
		expect(source).not.toContain('controller.abort()');
		// Issue #198: the gateway allows 10s for the third-party feed and caches
		// the success, so a 3s client race could only ever drop a valid answer.
		expect(source).toContain('resolve(undefined), 15000)');
	});

	test('provider retries are explicit and leave the default unchanged when unset', async () => {
		const source = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		expect(source).toContain('maxRetries: string | number');
		expect(source).toContain('providerMaxRetriesForPayload(providerForm.maxRetries)');
		expect(source).toContain("network.max_retries = maxRetries");
		expect(source).toContain("i18n.t('elygate.maxRetriesHint')");
	});

	test('virtual key editor provides graphical provider, key, and model controls', async () => {
		const source = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(source).toContain('class="route-editor"');
		expect(source).toContain("requestJson<unknown>(`/api/providers/${encoded}/keys`)");
		expect(source).toContain("requestJson<unknown>(`/api/models?unfiltered=true&limit=0&provider=${encoded}`)");
		expect(source).toContain("i18n.t('elygate.virtualKeyAllowAllKeys')");
		expect(source).toContain("i18n.t('elygate.virtualKeyAllowAllModels')");
		expect(source).not.toContain('bind:value={form.providerConfigs}');
	});

	test('virtual key governance uses backend pagination and structured complex fields', async () => {
		const source = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(source).toContain('/api/governance/virtual-keys?limit=${pageSize}&offset=${(page - 1) * pageSize}');
		expect(source).toContain('formatPagination(page, totalPages, total, i18n.locale)');
		expect(source).toContain('form.mcpConfigs as config');
		expect(source).toContain('form.budgets as budget');
		expect(source).toContain('form.rateLimit.tokenMaxLimit');
		expect(source).not.toContain('<details class="advanced-editor">');
		expect(source).not.toContain('bind:value={form.mcpConfigs}');
		expect(source).not.toContain('bind:value={form.budgets}');
		expect(source).not.toContain('bind:value={form.rateLimit}');
	});

	test('virtual key editor preserves all upstream owner types and omits unchanged ownership', async () => {
		const source = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(source).toContain('virtualKeyOwnerForForm(record)');
		expect(source).toContain('virtualKeyOwnerForPayload(form.owner, editing)');
		expect(source).toContain('value="business_unit_id"');
		expect(source).not.toContain('team_id: editing ?');
		expect(source).not.toContain('customer_id: editing ?');
	});

	test('dashboard CSV uses a mounted link and releases the object URL asynchronously', async () => {
		const source = await Bun.file(new URL('../pages/DashboardPage.svelte', import.meta.url)).text();
		expect(source).toContain('document.body.append(link)');
		expect(source).toContain('link.click()');
		expect(source).toContain('link.remove()');
		expect(source).toContain('window.setTimeout(() => URL.revokeObjectURL(objectUrl), 0)');
	});

	test('dashboard rankings expose svadmin table summaries for each aggregate view', async () => {
		const source = await Bun.file(new URL('../pages/DashboardPage.svelte', import.meta.url)).text();
		expect(source).toContain("import { TableSummary } from '@svadmin/ui';");
		expect(source.match(/<TableSummary/g)?.length).toBe(3);
		expect(source).toContain("aggregations={{ total_requests: 'sum', total_tokens: 'sum', total_cost: 'sum' }}");
	});

	test('observability connectors do not advertise plugins absent from the runtime', async () => {
		const source = await Bun.file(new URL('../pages/ObservabilityConnectorsPage.svelte', import.meta.url)).text();
		for (const plugin of ['datadog', 'bigquery', 'kafka', 'pubsub']) {
			expect(source).toContain(`pluginName: '${plugin}'`);
			expect(source).toContain(`pluginName: '${plugin}', label:`);
		}
		expect(source).toMatch(/pluginName: 'datadog',[^\n]*available: false/);
		expect(source).toMatch(/pluginName: 'bigquery',[^\n]*available: false/);
		expect(source).toMatch(/pluginName: 'kafka',[^\n]*available: false/);
		expect(source).toMatch(/pluginName: 'pubsub',[^\n]*available: false/);
	});

	test('model limits uses bounded virtual-key pagination for lookup data', async () => {
		const source = await Bun.file(new URL('../pages/ModelLimitsPage.svelte', import.meta.url)).text();
		expect(source).toContain('/api/governance/virtual-keys?limit=${pageSize}&offset=${offset}');
		expect(source).toContain('all.length >= expected');
		expect(source).toContain('offset += page.length');
		expect(source).toContain('Promise.allSettled([loadLookups(), load()])');
		expect(source).toContain('let loadSeq = 0;');
		expect(source).toContain('if (sequence !== loadSeq || offset !== requestedOffset) return;');
		expect(source).toContain('if (sequence === loadSeq) isLoading = false;');
		expect(source).toContain('<svelte:window onkeydown={handleModalKeydown} />');
		expect(source).toContain('if (!isSaving) finishClosingModal();');
	});

	test('control plane resets dependent selection and guards mutations', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain("selectedApplication = ''");
		expect(source).toContain('applications = []');
		expect(source).toContain('saving = true');
		expect(source).toContain('catch (cause)');
		expect(source).toContain('disabled={loading || saving || !selectedProject || !applicationName.trim()}');
		expect(source).toContain('disabled={loading || saving || !selectedApplication || !virtualKeyId.trim()}');
		expect(source).toContain('绑定后，该虚拟密钥在原应用上的绑定会自动失效');
		expect(source).toContain('projectLoadSeq');
		expect(source).toContain('keyLoadSeq');
		expect(source).toContain('sequence === projectLoadSeq && selectedProject === requestedProject');
		expect(source).toContain('sequence === keyLoadSeq && selectedApplication === requestedApplication');
		expect(source).toContain('loadApplications().catch');
		expect(source).toContain('showDisclosure');
		expect(source).toContain('disclosedApplication = applicationID');
		expect(source).toContain('if (sequence === disclosureSeq) hideDisclosure();');
	});

	test('control plane usage pagination ignores stale responses', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain('let usageLoadSeq = 0;');
		expect(source).toContain('let usageLoading = $state(false);');
		expect(source).toContain('const requested = usageRequestSnapshot();');
		expect(source).toContain('usageQueryParams(requested.offset)');
		expect(source).toContain('const requested = usageRequestSnapshot();');
		expect(source).toContain('if (sequence !== usageLoadSeq || !sameUsageRequest(usageRequestSnapshot(), requested)) return;');
		expect(source).toContain('const [usageResult, statusResult, auditResult, summaryResult] = await Promise.allSettled([');
		expect(source).toContain("if (usageResult.status === 'rejected') {");
		expect(source).toContain("usageStatus = statusResult.status === 'fulfilled' ? statusResult.value : null;");
		expect(source).toContain('if (sequence === usageLoadSeq && sameUsageRequest(usageRequestSnapshot(), requested)) {');
		expect(source).toContain('disabled={saving || loading || usageLoading || usageOffset === 0}');
	});

	test('control plane audit exposes optional correlation without rendering raw HTML', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain("text('请求关联', 'Correlation')");
		expect(source).toContain('{#if row.request_id || row.trace_id}');
		expect(source).toContain('<code>{String(row.request_id)}</code>');
		expect(source).toContain('<code>{String(row.trace_id)}</code>');
		expect(source).toContain('overflow-wrap: anywhere');
		expect(source).not.toContain('{@html');
	});

	test('control plane usage filters use the backend query contract and persist into CSV export', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain("let usageProjectFilter = $state('');");
		expect(source).toContain("let usageApplicationFilter = $state('');");
		expect(source).toContain("params.set('project_id', usageProjectFilter)");
		expect(source).toContain("params.set('application_id', usageApplicationFilter)");
		expect(source).toContain("params.set('start_time', start)");
		expect(source).toContain("params.set('end_time', end)");
		expect(source).toContain("params.set('session_id', usageSessionFilter.trim())");
		expect(source).toContain("params.set('parent_session_id', usageParentSessionFilter.trim())");
		expect(source).toContain("params.set('agent_name', usageAgentFilter.trim())");
		expect(source).toContain("params.set('is_subagent', 'true')");
		expect(source).toContain('requestJson<unknown>(`/api/control-plane/usage?${query.toString()}`)');
		expect(source).toContain('usageQueryParams(0, false)');
		expect(source).toContain("withBasePath(`/api/control-plane/usage/export${suffix ? `?${suffix}` : ''}`)");
		expect(source).toContain('document.body.append(link)');
		expect(source).toContain('link.remove()');
		expect(source).toContain("text('用量账本', 'Usage Ledger')");
		expect(source).toContain('usageTimeRange(usageStartFilter, usageEndFilter, {');
		expect(source).toContain('/api/control-plane/usage/summary?${query.toString()}');
		expect(source).toContain("if (summaryResult.status === 'rejected') throw summaryResult.reason;");
		expect(source).toContain("text('总令牌', 'Total tokens')");
		expect(source).toContain("text('输入令牌', 'Prompt tokens')");
		expect(source).toContain("text('输出令牌', 'Output tokens')");
		expect(source).toContain("text('总成本', 'Total cost')");
		expect(source).toContain("text('已取消请求', 'Cancelled requests')");
	});

	test('control plane usage filter changes reset pagination and dependent application choices', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain('function reloadUsageFromFilters(): void');
		expect(source).toContain('usageOffset = 0;');
		expect(source).toContain("usageApplicationFilter = '';");
		expect(source).toContain('usageApplicationOptions = [];');
		expect(source).toContain('let usageApplicationLoadSeq = 0;');
		expect(source).toContain('if (sequence !== usageApplicationLoadSeq || usageProjectFilter !== requestedProject) return;');
		expect(source).toContain('usageApplicationError = displayError(cause,');
		expect(source).toContain('disabled={usageLoading || usageFilterLoading || !usageProjectFilter}');
	});

	test('usage dimension filters preserve exact identities in requests, stale guards and reset', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		for (const [field, query] of [['User', 'user_id'], ['Provider', 'provider'], ['Model', 'model']]) {
			const property = field.toLowerCase();
			expect(source).toContain(`let usage${field}Filter = $state('');`);
			expect(source).toContain(`params.set('${query}', usage${field}Filter)`);
			expect(source).toContain(`${property}: usage${field}Filter,`);
			expect(source).toContain(`left.${property} === right.${property}`);
			expect(source).toContain(`usage${field}Filter = '';`);
			expect(source).toContain(`bind:value={usage${field}Filter}`);
			expect(source).not.toContain(`usage${field}Filter.trim()`);
		}
		expect(source).toContain("{ key: 'user_id', label: text('用户编号', 'User ID') }");
		expect(source).toContain("String(row.user_id ?? '—')");
		expect(source).toContain('onsubmit={(event) => { event.preventDefault(); applyUsageFilters(); }}');
		expect(source).toContain('if (usageLoading || usageFilterLoading) return;');
	});

	test('usage ledger route reuses the complete control-plane workflow', async () => {
		const app = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		const controlPlane = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(app).toContain("'usage-ledger': { list: ControlPlanePage }");
		expect(controlPlane).toContain("id: 'usage-ledger'");
		expect(app).not.toContain("'control-plane-usage'");
	});

	test('development bundling shares one QueryClient context between core and UI', async () => {
		const config = await Bun.file(new URL('../../vite.config.ts', import.meta.url)).text();
		expect(config).toContain("exclude: ['@svadmin/core', '@svadmin/ui', '@tanstack/svelte-query']");
	});

	test('MCP settings reads the real client configuration and remains distinct from gateway editing', async () => {
		const source = await Bun.file(new URL('../pages/McpSettingsPage.svelte', import.meta.url)).text();
		expect(source).toContain("configFormFromDocument(await requestJson('/api/config'))");
		expect(source).toContain('config.mcpServerAuthMode');
		expect(source).toContain('config.mcpToolSyncInterval');
		expect(source).not.toContain('document.mcp');
		const app = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		expect(app).toContain("'mcp-settings': { list: McpSettingsPage }");
		expect(app).toContain("'mcp-gateway-config': { list: ConfigPage }");
	});

	test('governance, provider, routing, and log values are localized at render time', async () => {
		const governance = await Bun.file(new URL('../pages/GovernanceManagementPage.svelte', import.meta.url)).text();
		const providers = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		const routing = await Bun.file(new URL('../pages/RoutingRulesPage.svelte', import.meta.url)).text();
		const logs = await Bun.file(new URL('../pages/LogsPage.svelte', import.meta.url)).text();
		const mcpLogs = await Bun.file(new URL('../pages/McpLogsPage.svelte', import.meta.url)).text();
		expect(governance).toContain("text('供应商治理', 'Provider governance')");
		expect(governance).toContain('scopeLabel(record.scope_kind)');
		expect(governance).toContain('requestTypesLabel(record.request_types)');
		expect(providers).toContain("status === 'success' || status === 'active'");
		expect(routing).toContain('scopeLabel(rule.scope)');
		expect(logs).toContain("statusLabel(value(log, 'status'))");
		expect(mcpLogs).toContain("statusLabel(value(log, 'status'))");
	});

	test('mobile shell does not animate the desktop content offset', async () => {
		const stylesheet = await Bun.file(new URL('../app.css', import.meta.url)).text();
		expect(stylesheet).toContain("@import '@svadmin/ui/tailwind.css';");
		expect(stylesheet).not.toContain('@svadmin/ui/app.theme.css');
		expect(stylesheet).not.toContain('@svadmin/ui/app.css');
		expect(stylesheet).toMatch(
			/@media\s*\(width < 48rem\)\s*\{\s*\[data-svadmin-layout\]\s*>\s*:is\(\s*\.svadmin-sidebar-content-expanded,\s*\.svadmin-sidebar-content-collapsed\s*\)\s*\{\s*transition-property:\s*none;/,
		);
	});

	test('the published svadmin package owns the build version', async () => {
		const packageJson = await Bun.file(new URL('../../package.json', import.meta.url)).json() as {
			dependencies: Record<string, string>;
			patchedDependencies?: Record<string, string>;
		};
		const uiVersion = packageJson.dependencies['@svadmin/ui'];
		expect(packageJson.patchedDependencies).toBeUndefined();
		const about = await readSvadminComponent('AboutSettings');
		expect(about).toContain(`const buildVersion = "${uiVersion}";`);
		expect(about).toContain('const version = $derived(suppliedVersion ?? (');
		const core = await Bun.file(new URL('../../node_modules/@svadmin/core/package.json', import.meta.url)).json();
		const ui = await Bun.file(new URL('../../node_modules/@svadmin/ui/package.json', import.meta.url)).json();
		expect(core.version).toBe(packageJson.dependencies['@svadmin/core']);
		expect(ui.version).toBe(uiVersion);
		expect(Bun.semver.satisfies(core.version, ui.peerDependencies['@svadmin/core'])).toBe(true);
	});

	test('upstream svadmin retains the migrated settings, localization and shortcut fixes', async () => {
		for (const [component, contract] of [
			['ProfilePage', "i18n.t('profile.newPassword')"],
			['Header', 'style="flex-shrink: 0; white-space: nowrap"'],
			['Sidebar', "i18n.t('common.user')"],
			['ui/sheet/sheet', 'componentText(i18n, effectiveLocale, "common.close", config.localeMessages)'],
			['ApiSettings', "i18n.t('api.keyNamePlaceholder')"],
			['ApiSettings', '{permissionLabel(permission)}'],
			['Layout', 'evaluateLayoutGlobalKeydown(e, layoutScope)'],
			['SecuritySettings', 'passwordChangedRecently = true'],
			['SecuritySettings', "i18n.t('profile.passwordChangedRecently')"],
			['SvadminLogo', 'data-svadmin-logo'],
			['AboutSettings', 'environmentLabel(getResolvedTheme(), themeLabelKeys)'],
			['AboutSettings', 'environmentLabel(getColorTheme(), accentLabelKeys)'],
			['AboutSettings', '{resource.label || resource.name}'],
		]) {
			expect(await readSvadminComponent(component)).toContain(contract);
		}
		const layoutRuntimeHelpers = await Bun.file(`${process.cwd()}/node_modules/@svadmin/ui/dist/components/layout-runtime-helpers.js`).text();
		expect(layoutRuntimeHelpers).toContain("e.key.toLowerCase() === 'k' || e.code === 'KeyK'");
		const integrations = await Bun.file(`${process.cwd()}/node_modules/@svadmin/ui/dist/components/IntegrationsSettings.svelte`).text();
		expect(integrations).toContain('onConnectionChange?:');
		expect(integrations).toContain("i18n.t('integrations.statusProvidedByHost')");
	});

	test('global search matches localized resource labels', async () => {
		const palette = await readSvadminComponent('CommandPalette');
		expect(palette).toContain('value={`${r.name} ${r.label}`}');
		expect(palette).toContain('value={`${"create-" + r.name} ${r.label}`}');
	});

	test('locale changes update document metadata and theme labels', async () => {
		const source = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		expect(source).toContain('pageTitleForHash(currentHash, locale, resourceLabels)');
		expect(source).toContain('`${pageTitle} - ${currentAppName} 管理台`');
		expect(source).toContain('document.documentElement.lang = locale');
		expect(source).toContain('builtinPresets[name].label = label');
		expect(source).toContain('applyLocaleMetadata(currentLocale)');
		expect(source).toContain("{#if currentHash === '#/login'}");
		expect(source).toContain("window.addEventListener('hashchange', syncHash)");
	});

	test('dashboard and unknown-route titles use localized labels', async () => {
		const translations = await Bun.file(new URL('./i18n.ts', import.meta.url)).text();
		const adminRouteHelpers = await Bun.file(`${process.cwd()}/node_modules/@svadmin/ui/dist/components/admin-route-helpers.js`).text();
		expect(translations).toContain("'common.dashboard': '运行概览'");
		expect(translations).toContain("'common.dashboard': 'Operations overview'");
		expect(adminRouteHelpers).toContain("pageLabel = t('common.pageNotFound');");
	});

	test('global search close control is localized at runtime', async () => {
		const app = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		expect(app).toContain('[data-slot="dialog-close"]');
		expect(app).toContain("const label = locale === 'zh-CN' ? '关闭' : 'Close'");
		expect(app).toContain('new MutationObserver(localizeDialogClose)');
	});

	test('global search resource names avoid unexplained English abbreviations', async () => {
		const translations = await Bun.file(new URL('./i18n.ts', import.meta.url)).text();
		expect(translations).toContain("'elygate.rbac': '角色权限'");
		expect(translations).toContain("'elygate.scim': '企业目录身份源'");
		expect(translations).toContain("'elygate.apiKeys': '接口密钥'");
		expect(translations).toContain("'elygate.agentHandover': '智能体交接'");
		expect(translations).toContain("'elygate.webhooks': '回调通知'");
		expect(translations).toContain("'elygate.oauthGrants': '第三方授权（OAuth）'");
	});

	test('global search matches localized resource labels and unknown routes render a fresh 404', async () => {
		const palette = await Bun.file(`${process.cwd()}/node_modules/@svadmin/ui/dist/components/CommandPalette.svelte`).text();
		const routeOutlet = await Bun.file(`${process.cwd()}/node_modules/@svadmin/ui/dist/components/AdminAppRouteOutlet.svelte`).text();
		expect(palette).toContain('value={`${r.name} ${r.label}`}');
		expect(palette).toContain('value={`${"create-" + r.name} ${r.label}`}');
		expect(routeOutlet).toContain("{#key `${resolved.path}:${renderedRoute}:${renderedResourceName ?? ''}:");
		expect(routeOutlet).toContain('<ErrorComp status="404" />');
	});

	test('hash navigation remounts the admin router on the first route change', async () => {
		const source = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		expect(source).toContain('{#key `${currentLocale}:${currentHash}`}');
	});

	test('empty virtual-key names show explicit validation feedback', async () => {
		const source = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(source).toContain('<form onsubmit={submit} novalidate>');
		expect(source).toContain('nameError = i18n.t(\'elygate.required\')');
		expect(source).toContain('class="field-error"');
		expect(source).toContain('aria-invalid={nameError ? \'true\' : \'false\'}');
	});

	test('security settings remain editable after configuration loads', async () => {
		const source = await Bun.file(new URL('../pages/ConfigPage.svelte', import.meta.url)).text();
		for (const field of ['authEnabled', 'enforceAuthOnInference', 'allowDirectKeys', 'disableDbPingsInHealth', 'dropExcessRequests']) {
			expect(source).toContain(`bind:checked={form.${field}} disabled={isLoading || isSaving}`);
			expect(source).not.toContain(`bind:checked={form.${field}} disabled={true}`);
		}
	});

	test('async branding remounts both public and admin panel routes', async () => {
		const source = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		expect(source).toContain('{#key currentAppName}');
		expect(source).toContain('onAppNameChange((name) =>');
		expect(source).toContain('currentAppName = name;');
	});

	test('login bootstrap does not request protected config before authentication', async () => {
		const source = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		expect(source).toContain('sessionStatus.is_auth_enabled && !sessionStatus.has_valid_token');
		expect(source).toContain("const payload = await requestJson<unknown>('/api/plugins')");
		expect(source).toContain("const config = await requestJson<Record<string, unknown>>('/api/config')");
	});

	test('employee editor restores focus and supports escape and tab containment', async () => {
		const source = await Bun.file(new URL('../pages/EmployeesPage.svelte', import.meta.url)).text();
		expect(source).toContain('<svelte:window onkeydown={handleModalKeydown} />');
		expect(source).toContain("if (event.key === 'Escape')");
		expect(source).toContain("if (event.key !== 'Tab') return;");
		expect(source).toContain('returnFocusElement?.focus();');
		expect(source).toContain('aria-modal="true"');
		expect(source).toMatch(/async function save\(\): Promise<void> \{\s*if \(saving\) return;/);
	});

	test('employee credential copy failures are surfaced', async () => {
		const source = await Bun.file(new URL('../pages/EmployeesPage.svelte', import.meta.url)).text();
		expect(source).toContain('await navigator.clipboard.writeText(revealedCredential);');
		expect(source).toMatch(/catch \(cause\)[\s\S]*复制凭据失败/);
	});

	test('MCP guide never generates config from redacted virtual keys and surfaces copy failures', async () => {
		const source = await Bun.file(new URL('../pages/McpUsageGuidePage.svelte', import.meta.url)).text();
		expect(source).toContain("record?.value_redacted !== true");
		expect(source).toContain("i18n.t('elygate.copyFailed')");
		expect(source).toContain("i18n.t('elygate.virtualKeyRevealRequired')");
	});

	test('virtual key copy failures are surfaced', async () => {
		const source = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(source).toContain('await navigator.clipboard.writeText(revealedKey);');
		expect(source).toContain("error = i18n.t('elygate.copyFailed');");
	});

	test('reachable page banners use localized labels and virtual keys hide raw advanced JSON', async () => {
		const resource = await Bun.file(new URL('../pages/BifrostResourcePage.svelte', import.meta.url)).text();
		const catalog = await Bun.file(new URL('../pages/ModelCatalogPage.svelte', import.meta.url)).text();
		const guide = await Bun.file(new URL('../pages/McpUsageGuidePage.svelte', import.meta.url)).text();
		const keys = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		expect(resource).toContain("i18n.locale === 'zh-CN' ? '模型管理' : 'Model management'");
		expect(catalog).toContain("i18n.t('elygate.models')");
		expect(guide).toContain("i18n.t('elygate.mcp')");
		expect(keys).not.toContain('textarea bind:value={form.advanced}');
	});

	test('current Lingxi copy and recovery controls stay localized and interactive', async () => {
		const app = await Bun.file(new URL('../App.svelte', import.meta.url)).text();
		const governance = await Bun.file(new URL('../pages/GovernanceManagementPage.svelte', import.meta.url)).text();
		const modelLimits = await Bun.file(new URL('../pages/ModelLimitsPage.svelte', import.meta.url)).text();
		const virtualKeys = await Bun.file(new URL('../pages/VirtualKeysPage.svelte', import.meta.url)).text();
		const translations = await Bun.file(new URL('./i18n.ts', import.meta.url)).text();
		expect(governance).toContain("text('令牌上限', 'Token limit')");
		expect(governance).toContain('durationLabel(duration)');
		expect(governance).not.toContain("text('Token 上限', 'Token limit')");
		expect(modelLimits).toContain('durationLabel(record.rate_limit.token_reset_duration)');
		expect(virtualKeys).toContain("i18n.locale === 'zh-CN' ? '令牌重置周期' : 'Token reset window'");
		expect(translations).toContain("'elygate.tokenLimit': '令牌最大值'");
		expect(translations).toContain("'elygate.requestJson': 'JSON 配置'");
		expect(app).toContain(':global([data-svadmin-system-error] button)');
		expect(app).toContain('pointer-events: auto !important');
	});

	test('fourth-round settings and documentation surfaces are localized', async () => {
		const generic = await Bun.file(new URL('../pages/GenericAdminPage.svelte', import.meta.url)).text();
		const operational = await Bun.file(new URL('../pages/OperationalSettingsPage.svelte', import.meta.url)).text();
		// Issue #199: the routing-rules descriptor must name a registered route.
		expect(generic).toContain("endpoint: '/api/routing/rules'");
		expect(generic).not.toContain('/api/governance/routing-rules');
		const proxy = await Bun.file(new URL('../pages/RoutingNetworkSettingsPage.svelte', import.meta.url)).text();
		const docs = await Bun.file(new URL('../pages/DocsHubPage.svelte', import.meta.url)).text();
		const translations = await Bun.file(new URL('./i18n.ts', import.meta.url)).text();
		expect(generic).toContain('localizedEyebrow(config.eyebrow)');
		expect(generic).toContain("'Enterprise Governance': '企业级管理'");
		expect(operational).toContain("'source', flag.source ?? 'default'");
		expect(proxy).toContain("text('不使用代理的主机', 'No-proxy hosts')");
		expect(proxy).toContain("text('企业目录同步', 'Enterprise directory sync')");
		expect(proxy).toContain("text('全局代理设置', 'Global proxy settings')");
		expect(proxy).toContain("text('HTTP/HTTPS 与 SOCKS5 代理均受支持。', 'HTTP/HTTPS and SOCKS5 proxies are supported.')");
		expect(proxy).toContain('<option value="socks5">SOCKS5</option>');
		expect(proxy).toContain('bind:value={proxyDraft.caCert}');
		expect(docs).toContain('const chineseDocs: Record<string, string>');
		expect(docs).toContain("content: zh ? chineseDocs.quickstart : quickstartSource");
		expect(docs).toContain('`连接服务、客户端和 ${getAppName()}。`');
		expect(docs).not.toContain('${getAppName()} 网关');
		expect(docs).not.toContain('${getAppName()} gateway');
		expect(translations).toContain("'elygate.option.dual.prefer_idp': '优先身份源令牌'");
		expect(translations).toContain("'elygate.field.compatConvertTextToChat': '文本接口转聊天接口'");
		const integrations = await Bun.file(`${process.cwd()}/node_modules/@svadmin/ui/dist/components/IntegrationsSettings.svelte`).text();
		expect(integrations).toContain("i18n.t('integrations.sourceControl')");
		expect(integrations).toContain("i18n.t('integrations.statusProvidedByHost')");
	});

	test('control-plane browser titles keep the admin console suffix', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain("<title>{activeTab.label} - {appName}{i18n.locale === 'zh-CN' ? ' 管理台' : ' Admin Console'}</title>");
	});

	test('usage ledger humanizes unknown audit actions instead of leaking resource dots', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain('const verbs: Record<string, string>');
		expect(source).toContain('dashboard_session: \'管理台会话\'');
		expect(source).toContain('dashboard_ws_ticket: \'管理台实时连接凭据\'');
		expect(source).toContain('created: \'创建\'');
		expect(source).toContain('provider_key: \'供应商密钥\'');
		expect(source).toContain('return `${verbs[verb] ?? verb}${resources[resource] ?? resource}`');
	});

	test('plugin runtime details are localized and keep raw logs folded', async () => {
		const source = await Bun.file(new URL('../pages/PluginsPage.svelte', import.meta.url)).text();
		expect(source).toContain('function placementLabel(');
		expect(source).toContain('function orderLabel(');
		expect(source).toContain("text('已加载', 'Loaded')");
		expect(source).toContain("text('内置插件之后', 'After built-ins')");
		expect(source).toContain('加载结果：成功');
		expect(source).toContain('密钥已由服务端隐藏');
		expect(source).toContain('<h2>{pluginDisplayName(selected)}</h2>');
		expect(source).toContain('技术详情：加载日志');
	});

	test('cache config unavailable state offers a retry action', async () => {
		const source = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		expect(source).toContain("text('重试', 'Retry')");
		expect(source).toContain('onclick={() => void load()}');
	});

	test('provider /v1 conflict renders inline under the network field', async () => {
		const source = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		expect(source).toContain('{#if networkInvalid}<small class="field-error" role="alert">{modalError}</small>');
		expect(source).toContain('{#if modalError && !networkInvalid}');
	});

	test('employee portal keeps a valid session when usage loading fails', async () => {
		const source = await Bun.file(new URL('../pages/EmployeePortalPage.svelte', import.meta.url)).text();
		expect(source).toMatch(/employee = response\.employee;[\s\S]*try \{[\s\S]*await loadUsageAndKeys\(\);[\s\S]*catch \(cause\)/);
		expect(source).toMatch(/catch \(cause\) \{[\s\S]*keys = \[\];[\s\S]*stats = \{\};[\s\S]*error =/);
	});
	test('control-plane projects and applications render localized names, status, and bindings', async () => {
		const source = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(source).toContain("text('项目', 'Projects')");
		expect(source).toContain('projectLabel(project.name)');
		expect(source).toContain('organizationLabel(project.organization_id)');
		expect(source).toContain('environmentLabel(application.environment)');
		expect(source).toContain('statusLabel(project.status)');
		expect(source).toContain('text(\'虚拟密钥（按名称选择）\', \'Virtual key (select by name)\')');
		expect(source).not.toContain('elygate.controlPlaneHint');
	});

	test('usage ledger localizes status, actions, currency, and record ids', async () => {
		const controlPlane = await Bun.file(new URL('../pages/ControlPlanePage.svelte', import.meta.url)).text();
		expect(controlPlane).toContain('auditActionLabel(row.action)');
		expect(controlPlane).toContain('shortId(row.resource_id)');
		expect(controlPlane).toContain('statusLabel(row.status)');
		expect(controlPlane).toContain("label: text('用量账本', 'Usage Ledger')");
		expect(controlPlane).toContain('formatUsdCost(row.cost)');
		expect(controlPlane).toContain("text('记录编号', 'Record ID')");
	});

	test('feature flags rename Warp and present a Chinese impact description', async () => {
		const source = await Bun.file(new URL('../pages/OperationalSettingsPage.svelte', import.meta.url)).text();
		expect(source).toContain('function flagTitle(');
		expect(source).toContain('智能问答助手（Warp）');
		expect(source).toContain('新日志也不会被收录用于智能检索');
		expect(source).toContain("text('已开启', 'Enabled')");
	});

	test('connectors and plugin logs keep technical payloads behind a details section', async () => {
		const connectors = await Bun.file(new URL('../pages/ObservabilityConnectorsPage.svelte', import.meta.url)).text();
		const plugins = await Bun.file(new URL('../pages/PluginsPage.svelte', import.meta.url)).text();
		expect(connectors).toContain('function connectorDescription(');
		expect(connectors).toContain('导出 OTLP 链路与指标');
		expect(connectors).toContain('technical-details');
		expect(plugins).toContain('技术详情：加载日志');
		expect(plugins).toContain('技术详情：生效配置');
		expect(plugins).toContain('{statusLabel(selected)}');
	});

	test('caching config tolerates a missing vector-store endpoint without an English duplicate error', async () => {
		const source = await Bun.file(new URL('../pages/CachingConfigPage.svelte', import.meta.url)).text();
		expect(source).toContain('Promise.allSettled([');
		expect(source).toContain('loadWarning');
		expect(source).toContain('当前服务端未提供向量存储配置接口');
		expect(source).toContain('supported: false');
	});

	test('request logs auto-apply filters, expose providers, and fold technical detail', async () => {
		const source = await Bun.file(new URL('../pages/LogsPage.svelte', import.meta.url)).text();
		expect(source).toContain("onchange={() => applyFilters()}");
		expect(source).toContain("i18n.t('elygate.applyFilters')");
		expect(source).toContain('configuredProviders');
		expect(source).toContain("requestJson<unknown>('/api/providers')");
		expect(source).toContain('function diagnosis(');
		expect(source).toContain("i18n.t('elygate.logReasonModelMissing')");
		expect(source).toContain('<details class="technical-details">');
		expect(source).toContain('<p class="eyebrow">{i18n.t(\'elygate.logDetails\')}</p>');
		expect(source).toContain("i18n.locale === 'zh-CN' ? '调用模型'");
		expect(source).toContain('function messageCount(');
		expect(source).toContain("{#each [['input_history', 'elygate.request']");
	});

	test('provider modal surfaces /v1 validation in place and provider-key page drops form hints', async () => {
		const source = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		expect(source).toContain('let modalError = $state');
		expect(source).toContain('bind:this={networkField}');
		expect(source).toContain('class={{ invalid: networkInvalid }}');
		expect(source).toContain('基础地址填在这里');
		expect(source).toContain('在此管理各供应商的接口密钥');
		expect(source).not.toContain("providerKeysPage ? i18n.t('elygate.apiKeySeparateHint')");
	});

	test('MCP guide masks the virtual key until an explicit confirmation', async () => {
		const source = await Bun.file(new URL('../pages/McpUsageGuidePage.svelte', import.meta.url)).text();
		expect(source).toContain('maskedCommand');
		expect(source).toContain('function toggleSecret(');
		expect(source).toContain("i18n.t('elygate.mcpSecretWarningAbove')");
		expect(source).toContain('revealSecret ? command : maskedCommand');
		expect(source).toContain('selectedClientIds = []; revealSecret = false;');
		expect(source).toContain('revealSecret = false;\n\t\t\tselectedVirtualKeyId');
	});

	test('employee list labels the login account and separates software from account type', async () => {
		const source = await Bun.file(new URL('../pages/EmployeesPage.svelte', import.meta.url)).text();
		expect(source).toContain("text('登录账号', 'Login account')");
		expect(source).toContain("text('账号类型', 'Account type')");
		expect(source).toContain("text('已绑定', 'Bound')");
		expect(source).toContain('function applicationLabel(');
	});

	test('skills, docs, and UA mappings expose business wording with technical tails folded', async () => {
		const skills = await Bun.file(new URL('../pages/SkillsPage.svelte', import.meta.url)).text();
		const docs = await Bun.file(new URL('../pages/DocsHubPage.svelte', import.meta.url)).text();
		const settings = await Bun.file(new URL('../pages/OperationalSettingsPage.svelte', import.meta.url)).text();
		expect(skills).toContain("i18n.t('elygate.technicalDetails')");
		expect(skills).toContain('原始字段名：extra_frontmatter');
		expect(docs).toContain('面向研发：本地启动命令与接口示例');
		expect(docs).toContain('回调通知（Webhook）');
		expect(settings).toContain("text('图标', 'Icon')");
	});

	test('providers and relay editors provide one-click client header disguise presets and strip extra_headers_secret_vars', async () => {
		const providers = await Bun.file(new URL('../pages/ProvidersPage.svelte', import.meta.url)).text();
		const relays = await Bun.file(new URL('../pages/RelayManagementPage.svelte', import.meta.url)).text();
		expect(providers).toContain('networkConfigForForm');
		expect(providers).toContain('/api/header-presets');
		expect(providers).toContain('applyHeaderPresetToNetworkJson');
		expect(providers).toContain('clearHeaderPresetFromNetworkJson');
		expect(providers).toContain("i18n.t('elygate.headerDisguise')");
		expect(relays).toContain('/api/header-presets');
		expect(relays).toContain('applyHeaderPresetToHeadersJson');
		expect(relays).toContain('clearHeaderPresetFromHeadersJson');
		expect(relays).toContain("i18n.t('elygate.headerDisguise')");
	});
});
