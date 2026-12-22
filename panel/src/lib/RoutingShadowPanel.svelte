<script lang="ts">
	import { onDestroy, untrack } from 'svelte';
	import { FlaskConical, Play, RefreshCw, Square } from '@lucide/svelte';
	import { useTranslation } from '@svadmin/core/i18n';
	import { ConfirmDialog } from '@svadmin/ui';
	import { requestJson } from './api';
	import { displayError } from './forms';
	import {
		ROUTING_VERSION_PAGE_SIZE,
		parseRoutingPolicyVersionPage,
		type RoutingPolicyVersionSummary,
	} from './routing-policy-versions';
	import {
		RoutingShadowInputError,
		fetchRoutingShadowStatus,
		formatShadowDecision,
		saveRoutingShadowConfig,
		shadowMatchRate,
		stopRoutingShadow,
		type RoutingShadowStatus,
	} from './routing-shadow';

	let { active = false }: { active?: boolean } = $props();
	const i18n = useTranslation();

	let versions = $state.raw<RoutingPolicyVersionSummary[]>([]);
	let status = $state.raw<RoutingShadowStatus | null>(null);
	let selectedVersionId = $state('');
	let samplePercent = $state(10);
	let queueSize = $state(128);
	let busy = $state(false);
	let loaded = $state(false);
	let error = $state('');
	let notice = $state('');
	let confirmStopOpen = $state(false);
	let requestController: AbortController | undefined;

	function text(zh: string, en: string): string {
		return i18n.locale === 'zh-CN' ? zh : en;
	}

	function cancelRead(): void {
		requestController?.abort();
		requestController = undefined;
		busy = false;
	}

	async function load(): Promise<void> {
		if (busy) return;
		requestController?.abort();
		const controller = new AbortController();
		requestController = controller;
		busy = true;
		error = '';
		try {
			const [versionPayload, shadowStatus] = await Promise.all([
				requestJson(`/api/control-plane/routing/versions?limit=${ROUTING_VERSION_PAGE_SIZE}&offset=0`, { signal: controller.signal }),
				fetchRoutingShadowStatus(controller.signal),
			]);
			if (requestController !== controller) return;
			const parsedVersions = parseRoutingPolicyVersionPage(versionPayload, 0);
			versions = parsedVersions;
			status = shadowStatus;
			if (shadowStatus.active && shadowStatus.version_id) {
				selectedVersionId = shadowStatus.version_id;
				samplePercent = Math.max(1, Math.min(100, Math.round(shadowStatus.sample_rate * 100)));
				queueSize = shadowStatus.queue_size || 128;
			} else if (!parsedVersions.some((v) => v.id === selectedVersionId)) {
				selectedVersionId = parsedVersions[0]?.id ?? '';
			}
			loaded = true;
			requestController = undefined;
			busy = false;
		} catch (cause) {
			if (cause instanceof Error && cause.name === 'AbortError') return;
			error = displayError(cause, text('读取灰度评估状态失败。', 'Failed to load routing shadow status.'));
			requestController = undefined;
			busy = false;
		}
	}

	async function applyShadow(): Promise<void> {
		if (busy) return;
		busy = true;
		error = '';
		notice = '';
		try {
			const next = await saveRoutingShadowConfig({
				versionId: selectedVersionId,
				sampleRate: samplePercent / 100,
				queueSize,
			});
			status = next;
			notice = text('在线灰度评估已启用（不影响线上真实流量结果）。', 'Shadow evaluation active (live request routing remains unaffected).');
		} catch (cause) {
			if (cause instanceof RoutingShadowInputError) {
				if (cause.code === 'version-required') {
					error = text('请先选择一个已封存的策略版本。', 'Select a sealed routing policy version first.');
				} else if (cause.code === 'sample-rate') {
					error = text('采样比例必须在 1% 到 100% 之间。', 'Sample rate must be between 1% and 100%.');
				} else {
					error = text('队列大小必须在 1 到 4096 之间。', 'Queue size must be between 1 and 4096.');
				}
			} else {
				error = displayError(cause, text('启用灰度评估失败。', 'Failed to configure shadow evaluation.'));
			}
		} finally {
			busy = false;
		}
	}

	async function performStopShadow(): Promise<void> {
		if (busy) return;
		confirmStopOpen = false;
		busy = true;
		error = '';
		notice = '';
		try {
			status = await stopRoutingShadow();
			notice = text('已停止在线灰度评估。', 'Shadow evaluation stopped.');
		} catch (cause) {
			error = displayError(cause, text('停止灰度评估失败。', 'Failed to stop shadow evaluation.'));
		} finally {
			busy = false;
		}
	}

	$effect(() => {
		if (!active) untrack(cancelRead);
	});
	$effect(() => {
		if (active && !loaded && !busy) untrack(() => void load());
	});
	onDestroy(cancelRead);
</script>

<section class="shadow-panel" aria-labelledby="routing-shadow-heading" aria-busy={busy}>
	<header class="panel-header">
		<div>
			<h2 id="routing-shadow-heading"><FlaskConical size={18} aria-hidden="true" /> {text('在线灰度评估（Shadow Evaluation）', 'Online Shadow Evaluation')}</h2>
			<p>{text('按采样比例对线上真实请求异步执行候选策略版本评估，对比裁决差异且不篡改线上路由结果。', 'Asynchronously evaluate a sealed candidate policy version against sampled live requests without altering live traffic decisions.')}</p>
		</div>
		<div class="header-actions">
			<button type="button" disabled={busy || !active} onclick={() => void load()}><RefreshCw size={15} aria-hidden="true" /> {text('刷新状态', 'Refresh')}</button>
			{#if status?.active}
				<button type="button" class="danger" disabled={busy} onclick={() => (confirmStopOpen = true)}><Square size={15} aria-hidden="true" /> {text('停止灰度', 'Stop shadow')}</button>
			{/if}
		</div>
	</header>

	{#if error}<div class="notice error" role="alert">{error}</div>{/if}
	{#if notice}<div class="notice success" role="status">{notice}</div>{/if}

	<form class="config-bar" onsubmit={(e) => { e.preventDefault(); void applyShadow(); }}>
		<label class="wide">
			{text('候选封存版本', 'Candidate policy version')}
			<select bind:value={selectedVersionId} disabled={busy || !versions.length}>
				{#each versions as version (version.id)}
					<option value={version.id}>{version.name} · r{version.draft_revision} · {version.content_sha256.slice(0, 12)}</option>
				{:else}
					<option value="">{text('暂无封存版本，请先在“策略模拟与草稿”封存版本', 'No sealed versions yet — seal a draft in Simulation first')}</option>
				{/each}
			</select>
		</label>
		<label>
			{text('采样率 (%)', 'Sample rate (%)')}
			<input type="number" min="1" max="100" step="1" bind:value={samplePercent} disabled={busy} />
		</label>
		<label>
			{text('有界队列', 'Queue size')}
			<input type="number" min="1" max="4096" step="1" bind:value={queueSize} disabled={busy} />
		</label>
		<button class="primary" type="submit" disabled={busy || !selectedVersionId}>
			<Play size={15} aria-hidden="true" /> {status?.active ? text('更新灰度配置', 'Update shadow') : text('启动灰度评估', 'Start shadow')}
		</button>
	</form>

	{#if status}
		<div class="kpi-grid">
			<article>
				<span>{text('运行状态', 'Status')}</span>
				<strong>{status.active ? text('运行中', 'Active') : text('已停止', 'Inactive')}</strong>
				<small>{status.active ? `${status.version_name || status.version_id} · ${(status.sample_rate * 100).toFixed(0)}%` : text('未挂接候选版本', 'No candidate attached')}</small>
			</article>
			<article>
				<span>{text('累计采样', 'Samples')}</span>
				<strong>{status.total_reports}</strong>
				<small>{text('最近保留', 'Retained')} {status.reports.length} / 200</small>
			</article>
			<article>
				<span>{text('裁决一致率', 'Match rate')}</span>
				<strong>{shadowMatchRate(status)}</strong>
				<small>{text('一致', 'Matches')}: {status.match_count}</small>
			</article>
			<article>
				<span>{text('差异 / 异常', 'Mismatch / Errors')}</span>
				<strong>{status.mismatch_count} / {status.error_count}</strong>
				<small>{status.mismatch_count > 0 ? text('建议检查下方差异明细后再发布', 'Review mismatches below before publishing') : text('暂未发现差异或异常', 'No mismatches or candidate errors')}</small>
			</article>
		</div>

		{#if status.reports.length}
			<div class="table-wrap">
				<table>
					<thead>
						<tr>
							<th>{text('时间', 'Time')}</th>
							<th>{text('请求模型', 'Request')}</th>
							<th>{text('状态', 'Verdict')}</th>
							<th>{text('线上裁决', 'Live decision')}</th>
							<th>{text('候选裁决', 'Candidate decision')}</th>
						</tr>
					</thead>
					<tbody>
						{#each status.reports as item, index (`${item.timestamp}-${index}`)}
							<tr class={{ mismatch: !item.match || Boolean(item.candidate_error) }}>
								<td><time datetime={item.timestamp}>{new Date(item.timestamp).toLocaleTimeString(i18n.locale)}</time></td>
								<td><code>{item.provider || '*'} / {item.model || '*'}</code></td>
								<td>
									{#if item.candidate_error}
										<span class="badge error">{text('评估失败', 'Error')}</span>
									{:else if item.match}
										<span class="badge ok">{text('一致', 'Match')}</span>
									{:else}
										<span class="badge warn">{text('存在差异', 'Mismatch')}</span>
									{/if}
								</td>
								<td><code>{formatShadowDecision(item.live)}</code></td>
								<td>
									{#if item.candidate_error}
										<span class="err-msg">{item.candidate_error}</span>
									{:else}
										<code>{formatShadowDecision(item.candidate)}</code>
									{/if}
								</td>
							</tr>
						{/each}
					</tbody>
				</table>
			</div>
		{:else}
			<p class="empty">{status.active ? text('灰度评估已就绪，等待采样推理流量进入后将在此显示对照结果。', 'Shadow evaluator is ready; comparison reports will appear here as sampled traffic arrives.') : text('尚未开始灰度评估。请选择候选版本并点击“启动灰度评估”。', 'Shadow evaluation is not running. Select a sealed version and start shadow evaluation.')}</p>
		{/if}
	{/if}
</section>

<ConfirmDialog
	open={confirmStopOpen}
	title={text('停止在线灰度评估', 'Stop shadow evaluation')}
	message={text('确认卸载当前候选策略灰度评估器？这不会影响当前线上生产路由策略。', 'Detach the active candidate shadow evaluator? Live production routing rules will not be affected.')}
	confirmText={text('停止评估', 'Stop')}
	cancelText={text('取消', 'Cancel')}
	variant="warning"
	confirming={busy}
	onconfirm={() => void performStopShadow()}
	oncancel={() => (confirmStopOpen = false)}
/>

<style>
	.shadow-panel { background: var(--card); border: 1px solid var(--border); border-radius: .85rem; display: grid; gap: 1rem; padding: 1.15rem; }
	.panel-header { align-items: start; display: flex; gap: 1rem; justify-content: space-between; flex-wrap: wrap; }
	.panel-header h2 { align-items: center; display: flex; gap: .45rem; margin: 0 0 .25rem; font-size: 1.05rem; }
	.panel-header p { color: var(--muted-foreground); margin: 0; font-size: .85rem; }
	.header-actions { display: flex; gap: .5rem; }
	.config-bar { align-items: end; display: grid; gap: .75rem; grid-template-columns: 2fr .8fr .8fr auto; }
	label { color: var(--foreground); display: grid; gap: .3rem; font-size: .82rem; font-weight: 600; }
	select, input { background: var(--background); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); min-height: 40px; padding: .45rem .65rem; }
	button { align-items: center; background: var(--muted); border: 1px solid var(--border); border-radius: .5rem; color: var(--foreground); cursor: pointer; display: inline-flex; font-weight: 650; gap: .35rem; min-height: 40px; padding: .45rem .8rem; }
	button.primary { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	button.danger { color: var(--destructive); }
	button:disabled { cursor: not-allowed; opacity: .55; }
	.notice { border-radius: .55rem; font-size: .85rem; padding: .6rem .8rem; }
	.notice.error { background: color-mix(in srgb, var(--destructive) 12%, transparent); color: var(--destructive); }
	.notice.success { background: color-mix(in srgb, var(--primary) 12%, transparent); color: var(--foreground); }
	.kpi-grid { display: grid; gap: .75rem; grid-template-columns: repeat(4, minmax(0, 1fr)); }
	.kpi-grid article { background: var(--muted); border: 1px solid var(--border); border-radius: .65rem; display: grid; gap: .2rem; padding: .75rem; }
	.kpi-grid span { color: var(--muted-foreground); font-size: .75rem; }
	.kpi-grid strong { font-size: 1.15rem; }
	.kpi-grid small { color: var(--muted-foreground); font-size: .74rem; }
	.table-wrap { overflow-x: auto; }
	table { border-collapse: collapse; font-size: .82rem; width: 100%; }
	th, td { border-bottom: 1px solid var(--border); padding: .55rem .5rem; text-align: left; }
	tr.mismatch { background: color-mix(in srgb, var(--destructive) 6%, transparent); }
	.badge { border-radius: 999px; font-size: .72rem; font-weight: 700; padding: .15rem .5rem; }
	.badge.ok { background: color-mix(in srgb, #10b981 18%, transparent); color: #047857; }
	.badge.warn { background: color-mix(in srgb, #f59e0b 18%, transparent); color: #b45309; }
	.badge.error { background: color-mix(in srgb, var(--destructive) 16%, transparent); color: var(--destructive); }
	.err-msg { color: var(--destructive); font-size: .78rem; }
	.empty { color: var(--muted-foreground); font-size: .88rem; margin: .25rem 0; }
	@media (max-width: 900px) {
		.config-bar { grid-template-columns: 1fr; }
		.kpi-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
	}
</style>
