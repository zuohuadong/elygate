<script lang="ts">
	import { getAppName } from '../lib/branding';
	import { onMount } from 'svelte';
	import { useTranslation } from '@svadmin/core/i18n';
	import { TableSummary } from '@svadmin/ui';
	import { displayError } from '../lib/forms';
	import { requestJson } from '../lib/api';
	import { bucketLatencyAverage, providerMetric, sumProviderMetric, weightedAverage } from '../lib/dashboard-metrics';
	import { formatRankedCost, formatUsdCost } from '../lib/display-format';

	type DashboardTab = 'overview' | 'providers' | 'models' | 'mcp' | 'dimensions';
	interface Bucket { timestamp: string; [key: string]: unknown; }
	interface Ranking { model?: string; provider?: string; name?: string; id?: string; total_requests?: number; total_tokens?: number; total_cost?: number; success_rate?: number; avg_latency?: number; throughput?: number; }
	interface DashboardData {
		meta: { generated_at: string; start_time?: string; end_time?: string };
		overview: {
			stats: { total_requests: number; success_rate: number; user_facing_success_rate: number; average_latency: number; total_tokens: number; prompt_tokens: number; completion_tokens: number; total_cost: number; direct_cache_hits?: number; semantic_cache_hits?: number; cache_hit_rate_total_requests?: number };
			requests: { buckets: Bucket[] };
			tokens: { buckets: Bucket[] };
			cost: { buckets: Bucket[] };
			latency: { buckets: Bucket[] };
			throughput: { buckets: Bucket[] };
		};
		provider_usage: {
			cost: { buckets: Bucket[]; providers: string[] };
			tokens: { buckets: Bucket[]; providers: string[] };
			latency: { buckets: Bucket[]; providers: string[] };
			throughput: { buckets: Bucket[]; providers: string[] };
		};
		model_rankings: { rankings: { rankings: Ranking[] } };
		dimension_rankings: Record<string, { rankings: Ranking[] }>;
		mcp: { volume: { buckets: Bucket[] }; cost: { buckets: Bucket[] }; top_tools: { tools: { tool_name: string; count: number; cost: number }[] } };
	}
	interface ChartDefinition { labelKey: string; buckets: Bucket[]; key: string; format: (value: number) => string; aggregate?: (buckets: Bucket[]) => number; }
	interface ChartPoint { x: number; y: number; index: number; value: number; }
	interface DonutSlice { label: string; value: number; share: number; color: string; }
	interface DonutSegment extends DonutSlice { length: number; offset: number; }

	const CHART_PALETTE = [
		'var(--chart-1, var(--primary))',
		'var(--chart-2, var(--success, var(--primary)))',
		'var(--chart-3, var(--warning, var(--primary)))',
		'var(--chart-4, var(--destructive, var(--primary)))',
		'var(--chart-5, color-mix(in oklch, var(--primary) 60%, var(--muted-foreground)))',
		'var(--chart-6, color-mix(in oklch, var(--primary) 35%, var(--border)))',
		'var(--chart-7, color-mix(in oklch, var(--primary) 75%, var(--foreground)))',
		'var(--chart-8, color-mix(in oklch, var(--primary) 45%, transparent))',
	];
	const DONUT_RADIUS = 42;
	const DONUT_CIRCUMFERENCE = 2 * Math.PI * DONUT_RADIUS;

	const i18n = useTranslation();
	let data = $state.raw<DashboardData | null>(null);
	let period = $state('24h');
	let tab = $state<DashboardTab>('overview');
	let dimension = $state('team');
	let isLoading = $state(true);
	let error = $state('');
	let loadSeq = 0;
	let activeChartKey = $state<string | null>(null);
	let activeBucketIndex = $state(0);
	let modelShareMetric = $state<'cost' | 'tokens'>('cost');

	const stats = $derived(data?.overview.stats);
	const cacheHits = $derived((stats?.direct_cache_hits ?? 0) + (stats?.semantic_cache_hits ?? 0));
	const cacheRate = $derived(stats?.cache_hit_rate_total_requests ? cacheHits / stats.cache_hit_rate_total_requests * 100 : 0);
	const overviewCharts = $derived.by<ChartDefinition[]>(() => data ? [
		{ labelKey: 'elygate.requestVolume', buckets: data.overview.requests.buckets, key: 'count', format: integer },
		{ labelKey: 'elygate.tokenUsage', buckets: data.overview.tokens.buckets, key: 'total_tokens', format: compact },
		{ labelKey: 'elygate.totalCost', buckets: data.overview.cost.buckets, key: 'total_cost', format: currency },
		{ labelKey: 'elygate.averageLatency', buckets: data.overview.latency.buckets, key: 'avg_latency', format: milliseconds, aggregate: bucketLatencyAverage },
		{ labelKey: 'elygate.throughput', buckets: data.overview.throughput.buckets, key: 'tokens_per_second', format: throughput },
	] : []);
	const providerRows = $derived(providerUsageRows(data));
	const modelRows = $derived(data?.model_rankings.rankings.rankings ?? []);
	const dimensionRows = $derived(data?.dimension_rankings[dimension]?.rankings ?? []);
	const rankingSummaryRows = $derived.by<Record<string, unknown>[]>(() => {
		const rows = tab === 'providers' ? providerRows : tab === 'models' ? modelRows : dimensionRows;
		return rows.map((row) => ({ ...row }));
	});
	const requestSpark = $derived(data ? chartValues(data.overview.requests.buckets, 'count') : []);
	const successSpark = $derived.by(() => {
		const buckets = data?.overview.requests.buckets ?? [];
		return buckets.map((bucket) => {
			const count = numberValue(bucket.count);
			return count > 0 ? (numberValue(bucket.success) / count) * 100 : 0;
		});
	});
	const latencySpark = $derived(data ? chartValues(data.overview.latency.buckets, 'avg_latency') : []);
	const tokenSpark = $derived(data ? chartValues(data.overview.tokens.buckets, 'total_tokens') : []);
	const costSpark = $derived(data ? chartValues(data.overview.cost.buckets, 'total_cost') : []);
	const tokenSplit = $derived.by(() => {
		const prompt = numberValue(stats?.prompt_tokens);
		const completion = numberValue(stats?.completion_tokens);
		const total = prompt + completion;
		if (total <= 0) return { prompt: 0, completion: 0, total: 0, promptShare: 0, completionShare: 0 };
		return { prompt, completion, total, promptShare: (prompt / total) * 100, completionShare: (completion / total) * 100 };
	});
	const cacheSplit = $derived.by(() => {
		const direct = numberValue(stats?.direct_cache_hits);
		const semantic = numberValue(stats?.semantic_cache_hits);
		const total = direct + semantic;
		if (total <= 0) return { direct: 0, semantic: 0, total: 0, directShare: 0, semanticShare: 0 };
		return { direct, semantic, total, directShare: (direct / total) * 100, semanticShare: (semantic / total) * 100 };
	});
	const providerTraffic = $derived.by(() => {
		const rows = providerRows.map((row) => ({
			provider: String(row.provider ?? '—'),
			requests: numberValue(row.total_requests),
			avgLatency: numberValue(row.avg_latency),
			cost: numberValue(row.total_cost),
			tokens: numberValue(row.total_tokens),
		})).sort((left, right) => right.requests - left.requests);
		const total = rows.reduce((sum, row) => sum + row.requests, 0);
		const maxRequests = Math.max(...rows.map((row) => row.requests), 0);
		return rows.map((row, index) => ({
			...row,
			share: total > 0 ? (row.requests / total) * 100 : 0,
			barWidth: maxRequests > 0 ? Math.min(100, Math.max(0, (row.requests / maxRequests) * 100)) : 0,
			color: CHART_PALETTE[index % CHART_PALETTE.length],
		}));
	});
	const modelSlices = $derived.by(() => donutSlices(modelRows, modelShareMetric));
	const modelShareTotal = $derived.by(() => modelSlices.reduce((sum, slice) => sum + slice.value, 0));
	const modelDonutSegments = $derived.by<DonutSegment[]>(() => {
		let offset = 0;
		return modelSlices.map((slice) => {
			const length = (slice.share / 100) * DONUT_CIRCUMFERENCE;
			const segment = { ...slice, length, offset };
			offset += length;
			return segment;
		});
	});

	function text(zh: string, en: string): string {
		return i18n.locale === 'zh-CN' ? zh : en;
	}

	function numberValue(value: unknown): number {
		return typeof value === 'number' && Number.isFinite(value) ? value : 0;
	}

	function integer(value: number): string { return Math.round(value).toLocaleString(); }
	function compact(value: number): string { return new Intl.NumberFormat(i18n.locale, { notation: 'compact', maximumFractionDigits: 1 }).format(value); }
	function currency(value: number): string { return formatUsdCost(value); }
	function milliseconds(value: number): string { return `${value.toFixed(0)} ms`; }
	function throughput(value: number): string { return `${value.toFixed(1)} ${i18n.locale === 'zh-CN' ? '令牌/秒' : 'tok/s'}`; }
	function percentage(value: number): string { return `${value.toFixed(1)}%`; }
	function isKnownFreeModel(row: Ranking): boolean {
		return row.provider === 'Agnes-AI' && row.model === 'agnes-2.0-flash';
	}

	function chartValues(buckets: Bucket[], key: string): number[] {
		return buckets.map((bucket) => Math.max(0, numberValue(bucket[key])));
	}

	function seriesPoints(values: number[], width: number, padX: number, top: number, bottom: number): ChartPoint[] {
		if (!values.length) return [];
		const max = Math.max(...values, 0);
		const count = values.length;
		return values.map((value, index) => ({
			x: count === 1 ? width / 2 : padX + (index / (count - 1)) * (width - padX * 2),
			y: max > 0 ? bottom - (Math.max(0, value) / max) * (bottom - top) : bottom,
			index,
			value,
		}));
	}

	function smoothLinePath(points: ChartPoint[]): string {
		if (!points.length) return '';
		if (points.length === 1) return `M ${points[0].x.toFixed(2)} ${points[0].y.toFixed(2)}`;
		let path = `M ${points[0].x.toFixed(2)} ${points[0].y.toFixed(2)}`;
		for (let index = 0; index < points.length - 1; index += 1) {
			const p0 = points[index - 1] ?? points[index];
			const p1 = points[index];
			const p2 = points[index + 1];
			const p3 = points[index + 2] ?? p2;
			const cp1x = p1.x + (p2.x - p0.x) / 6;
			const cp1y = p1.y + (p2.y - p0.y) / 6;
			const cp2x = p2.x - (p3.x - p1.x) / 6;
			const cp2y = p2.y - (p3.y - p1.y) / 6;
			path += ` C ${cp1x.toFixed(2)} ${cp1y.toFixed(2)} ${cp2x.toFixed(2)} ${cp2y.toFixed(2)} ${p2.x.toFixed(2)} ${p2.y.toFixed(2)}`;
		}
		return path;
	}

	function areaPathFromPoints(points: ChartPoint[], baseline: number): string {
		if (!points.length) return '';
		const last = points[points.length - 1];
		const first = points[0];
		return `${smoothLinePath(points)} L ${last.x.toFixed(2)} ${baseline} L ${first.x.toFixed(2)} ${baseline} Z`;
	}

	function sparklineLine(values: number[]): string {
		return smoothLinePath(seriesPoints(values, 100, 2, 3, 29));
	}

	function sparklineArea(values: number[]): string {
		return areaPathFromPoints(seriesPoints(values, 100, 2, 3, 29), 29);
	}

	function chartSeriesPoints(buckets: Bucket[], key: string): ChartPoint[] {
		return seriesPoints(chartValues(buckets, key), 100, 3, 6, 50);
	}

	function chartLinePath(buckets: Bucket[], key: string): string {
		return smoothLinePath(chartSeriesPoints(buckets, key));
	}

	function chartAreaPath(buckets: Bucket[], key: string): string {
		return areaPathFromPoints(chartSeriesPoints(buckets, key), 50);
	}

	function chartPoints(buckets: Bucket[], key: string): string {
		if (!buckets.length) return '';
		const values = buckets.map((bucket) => numberValue(bucket[key]));
		const max = Math.max(...values, 1);
		return values.map((value, index) => `${buckets.length === 1 ? 50 : (index / (buckets.length - 1)) * 100},${52 - (value / max) * 46}`).join(' ');
	}

	function chartTotal(buckets: Bucket[], key: string): number {
		return buckets.reduce((total, bucket) => total + numberValue(bucket[key]), 0);
	}

	function seriesStats(values: number[]): { min: number; max: number; average: number; latest: number; hasData: boolean } {
		if (!values.length) return { min: 0, max: 0, average: 0, latest: 0, hasData: false };
		let min = values[0];
		let max = values[0];
		let total = 0;
		for (const value of values) {
			min = Math.min(min, value);
			max = Math.max(max, value);
			total += value;
		}
		return { min, max, average: total / values.length, latest: values[values.length - 1], hasData: true };
	}

	function seriesAverage(chart: ChartDefinition): number {
		if (!chart.buckets.length) return 0;
		if (chart.aggregate) return chart.aggregate(chart.buckets);
		return chartValues(chart.buckets, chart.key).reduce((sum, value) => sum + value, 0) / chart.buckets.length;
	}

	function averageMarkY(chart: ChartDefinition): number {
		const values = chartValues(chart.buckets, chart.key);
		const max = Math.max(...values, 0);
		if (max <= 0) return 50;
		const average = Math.max(0, Math.min(max, seriesAverage(chart)));
		return 50 - (average / max) * 44;
	}

	function formatBucketTime(timestamp: unknown): string {
		if (typeof timestamp !== 'string' || !timestamp) return '—';
		const date = new Date(timestamp);
		return Number.isNaN(date.getTime()) ? timestamp : date.toLocaleString(i18n.locale, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
	}

	function handleChartPointer(event: PointerEvent, chart: ChartDefinition): void {
		if (!chart.buckets.length) return;
		const target = event.currentTarget as HTMLElement;
		const rect = target.getBoundingClientRect();
		const ratio = rect.width > 0 ? (event.clientX - rect.left) / rect.width : 0;
		const clamped = Math.min(1, Math.max(0, ratio));
		const index = chart.buckets.length === 1 ? 0 : Math.round(clamped * (chart.buckets.length - 1));
		activeChartKey = chart.labelKey;
		activeBucketIndex = index;
	}

	function handleChartFocus(chart: ChartDefinition): void {
		if (!chart.buckets.length) return;
		if (activeChartKey !== chart.labelKey) {
			activeChartKey = chart.labelKey;
			activeBucketIndex = chart.buckets.length - 1;
		}
	}

	function handleChartKeydown(event: KeyboardEvent, chart: ChartDefinition): void {
		if (!chart.buckets.length) return;
		const count = chart.buckets.length;
		if (activeChartKey !== chart.labelKey) {
			activeChartKey = chart.labelKey;
			activeBucketIndex = count - 1;
			return;
		}
		if (event.key === 'ArrowLeft') {
			activeBucketIndex = Math.max(0, activeBucketIndex - 1);
			event.preventDefault();
		} else if (event.key === 'ArrowRight') {
			activeBucketIndex = Math.min(count - 1, activeBucketIndex + 1);
			event.preventDefault();
		} else if (event.key === 'Home') {
			activeBucketIndex = 0;
			event.preventDefault();
		} else if (event.key === 'End') {
			activeBucketIndex = count - 1;
			event.preventDefault();
		}
	}

	function clearActive(chart: ChartDefinition): void {
		if (activeChartKey === chart.labelKey) activeChartKey = null;
	}

	function activeIndexFor(chart: ChartDefinition): number {
		if (activeChartKey !== chart.labelKey || !chart.buckets.length) return -1;
		return Math.min(Math.max(0, activeBucketIndex), chart.buckets.length - 1);
	}

	function activeBucket(chart: ChartDefinition): Bucket | null {
		const index = activeIndexFor(chart);
		return index >= 0 ? chart.buckets[index] ?? null : null;
	}

	function activePoint(chart: ChartDefinition): ChartPoint | null {
		const index = activeIndexFor(chart);
		if (index < 0) return null;
		return chartSeriesPoints(chart.buckets, chart.key)[index] ?? null;
	}

	function donutSlices(rows: Ranking[], metric: 'cost' | 'tokens'): DonutSlice[] {
		const key = metric === 'cost' ? 'total_cost' : 'total_tokens';
		const sorted = rows.map((row) => ({
			label: `${row.model ?? '—'}${row.provider ? ` · ${row.provider}` : ''}`,
			value: Math.max(0, numberValue(row[key])),
		})).filter((item) => item.value > 0).sort((left, right) => right.value - left.value);
		const total = sorted.reduce((sum, item) => sum + item.value, 0);
		if (total <= 0) return [];
		const top = sorted.slice(0, 6);
		const rest = sorted.slice(6);
		const entries = rest.length
			? [...top, { label: text('其他', 'Other'), value: rest.reduce((sum, item) => sum + item.value, 0) }]
			: top;
		return entries.map((item, index) => ({
			...item,
			share: (item.value / total) * 100,
			color: CHART_PALETTE[index % CHART_PALETTE.length],
		}));
	}

	function providerUsageRows(source: DashboardData | null): Ranking[] {
		if (!source) return [];
		const providers = new Set([
			...(source.provider_usage.cost.providers ?? []),
			...(source.provider_usage.tokens.providers ?? []),
			...(source.provider_usage.latency.providers ?? []),
			...(source.provider_usage.throughput.providers ?? []),
		]);
		return [...providers].map((provider) => {
			const cost = sumProviderMetric(source.provider_usage.cost.buckets, provider);
			const tokens = sumProviderMetric(source.provider_usage.tokens.buckets, provider, 'total_tokens');
			const latencyValues = source.provider_usage.latency.buckets.map((bucket) => ({
				value: providerMetric(bucket, provider, 'avg_latency'),
				weight: providerMetric(bucket, provider, 'total_requests'),
			}));
			const throughputValues = source.provider_usage.throughput.buckets.map((bucket) => providerMetric(bucket, provider, 'tokens_per_second')).filter(Boolean);
			const totalRequests = sumProviderMetric(source.provider_usage.latency.buckets, provider, 'total_requests');
			return {
				provider,
				total_requests: totalRequests,
				total_cost: cost,
				total_tokens: tokens,
				avg_latency: weightedAverage(latencyValues),
				throughput: throughputValues.length ? throughputValues.reduce((sum, value) => sum + value, 0) / throughputValues.length : 0,
			};
		}).sort((left, right) => (right.total_cost ?? 0) - (left.total_cost ?? 0));
	}

	async function load(): Promise<void> {
		const sequence = ++loadSeq;
		const requestedPeriod = period;
		isLoading = true;
		error = '';
		try {
			const nextData = await requestJson<DashboardData>(`/api/logs/dashboard?period=${encodeURIComponent(requestedPeriod)}&limit=20`);
			if (sequence !== loadSeq || period !== requestedPeriod) return;
			data = nextData;
		} catch (cause) {
			if (sequence === loadSeq && period === requestedPeriod) error = displayError(cause, i18n.t('elygate.loadFailed'));
		} finally {
			if (sequence === loadSeq) isLoading = false;
		}
	}

	function exportCsv(): void {
		if (!data) return;
		const rows = modelRows.map((row) => [row.model, row.provider, row.total_requests, row.total_tokens, row.total_cost, row.success_rate, row.avg_latency, row.throughput]);
		const csv = [['model', 'provider', 'requests', 'tokens', 'cost', 'success_rate', 'avg_latency_ms', 'throughput'], ...rows]
			.map((row) => row.map((value) => `"${String(value ?? '').replace(/"/g, '""')}"`).join(',')).join('\n');
		const link = document.createElement('a');
		const objectUrl = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' }));
		link.href = objectUrl;
		document.body.append(link);
		link.download = `${getAppName().toLowerCase()}-dashboard-${period}.csv`;
		link.click();
		link.remove();
		window.setTimeout(() => URL.revokeObjectURL(objectUrl), 0);
	}

	onMount(() => {
		void load();
	});
</script>

<section class="page-shell">
	<header class="page-heading">
		<div>
			<p class="eyebrow">{getAppName()} / {i18n.t('elygate.observability')}</p>
			<h1>{i18n.t('elygate.dashboard')}</h1>
			<p>{i18n.t('elygate.dashboardHint')}</p>
		</div>
		<div class="heading-actions">
			<select bind:value={period} onchange={() => void load()} disabled={isLoading} aria-label={i18n.t('elygate.timeRange')}>
				<option value="1h">{i18n.t('elygate.lastHour')}</option>
				<option value="24h">{i18n.t('elygate.lastDay')}</option>
				<option value="7d">{i18n.t('elygate.lastWeek')}</option>
				<option value="30d">{i18n.t('elygate.lastMonth')}</option>
			</select>
			<button type="button" onclick={exportCsv} disabled={!data || isLoading}>{i18n.t('elygate.exportCsv')}</button>
			<button class="primary" type="button" onclick={() => void load()} disabled={isLoading}>{i18n.t('elygate.refresh')}</button>
		</div>
	</header>
	{#if error}<div class="notice error" role="alert">{error}</div>{/if}

	<div class="metric-grid" aria-busy={isLoading}>
		<article class="kpi-card">
			<div class="kpi-head"><span>{i18n.t('elygate.totalRequests')}</span><strong>{integer(stats?.total_requests ?? 0)}</strong></div>
			{@render Sparkline('kpi-requests', requestSpark)}
		</article>
		<article class="kpi-card">
			<div class="kpi-head"><span>{i18n.t('elygate.successRate')}</span><strong>{percentage(stats?.user_facing_success_rate ?? stats?.success_rate ?? 0)}</strong></div>
			{@render Sparkline('kpi-success', successSpark)}
		</article>
		<article class="kpi-card">
			<div class="kpi-head"><span>{i18n.t('elygate.averageLatency')}</span><strong>{milliseconds(stats?.average_latency ?? 0)}</strong></div>
			{@render Sparkline('kpi-latency', latencySpark)}
		</article>
		<article class="kpi-card">
			<div class="kpi-head"><span>{i18n.t('elygate.tokenUsage')}</span><strong>{compact(stats?.total_tokens ?? 0)}</strong></div>
			{@render Sparkline('kpi-tokens', tokenSpark)}
			<div class="split-bar" role="img" aria-label={text('输入与输出令牌占比', 'Prompt and completion token share')}>
				{#if tokenSplit.total > 0}
					<span class="split-segment prompt" style={`width: ${tokenSplit.promptShare}%`}></span>
					<span class="split-segment completion" style={`width: ${tokenSplit.completionShare}%`}></span>
				{:else}<span class="split-empty"></span>{/if}
			</div>
			<div class="split-legend">
				<span><i class="split-dot prompt"></i>{text('输入', 'Prompt')} {percentage(tokenSplit.promptShare)}</span>
				<span><i class="split-dot completion"></i>{text('输出', 'Completion')} {percentage(tokenSplit.completionShare)}</span>
			</div>
		</article>
		<article class="kpi-card">
			<div class="kpi-head"><span>{i18n.t('elygate.totalCost')}</span><strong>{currency(stats?.total_cost ?? 0)}</strong></div>
			{@render Sparkline('kpi-cost', costSpark)}
		</article>
		<article class="kpi-card">
			<div class="kpi-head"><span>{i18n.t('elygate.cacheHitRate')}</span><strong>{percentage(cacheRate)}</strong></div>
			<div class="split-bar" role="img" aria-label={text('精确与语义缓存命中占比', 'Direct and semantic cache hit share')}>
				{#if cacheSplit.total > 0}
					<span class="split-segment direct" style={`width: ${cacheSplit.directShare}%`}></span>
					<span class="split-segment semantic" style={`width: ${cacheSplit.semanticShare}%`}></span>
				{:else}<span class="split-empty"></span>{/if}
			</div>
			<div class="split-legend">
				<span><i class="split-dot direct"></i>{text('精确', 'Direct')} {percentage(cacheSplit.directShare)}</span>
				<span><i class="split-dot semantic"></i>{text('语义', 'Semantic')} {percentage(cacheSplit.semanticShare)}</span>
			</div>
			<p class="kpi-foot">{integer(cacheHits)} {text('次缓存命中', 'cache hits')}</p>
		</article>
	</div>

	<nav class="tabs" aria-label={i18n.t('elygate.dashboard')}>
		{#each [['overview', 'elygate.overview'], ['providers', 'elygate.providerUsage'], ['models', 'elygate.modelRankings'], ['mcp', 'elygate.mcpUsage'], ['dimensions', 'elygate.governanceRankings']] as item (item[0])}
			<button type="button" class={{ "is-active": tab === item[0] }} onclick={() => (tab = item[0] as DashboardTab)}>{i18n.t(item[1])}</button>
		{/each}
	</nav>

	{#if tab === 'overview'}
		<div class="chart-grid">
			{#each overviewCharts as chart (chart.labelKey)}
				{const chartStats = $derived(seriesStats(chartValues(chart.buckets, chart.key)))}
				{const active = $derived(activeBucket(chart))}
				{const point = $derived(activePoint(chart))}
				<article class="chart-card">
					<div class="chart-meta">
						<div><span>{i18n.t(chart.labelKey)}</span><strong>{chart.format(chart.aggregate ? chart.aggregate(chart.buckets) : chartTotal(chart.buckets, chart.key))}</strong></div>
						<div class="chart-badges">
							<span class="badge peak">{text('峰值', 'Peak')} {chartStats.hasData ? chart.format(chartStats.max) : '—'}</span>
							<span class="badge avg">{text('均值', 'Avg')} {chartStats.hasData ? chart.format(seriesAverage(chart)) : '—'}</span>
							<span class="badge min">{text('最低', 'Min')} {chartStats.hasData ? chart.format(chartStats.min) : '—'}</span>
						</div>
					</div>
					<div
						class="chart-surface"
						role="slider"
						tabindex="0"
						aria-valuemin="0"
						aria-valuemax={Math.max(0, chart.buckets.length - 1)}
						aria-valuenow={Math.max(0, activeIndexFor(chart))}
						aria-label={`${i18n.t(chart.labelKey)}: ${text('使用方向键查看分桶', 'use arrow keys to inspect buckets')}`}
						onpointermove={(event) => handleChartPointer(event, chart)}
						onpointerleave={() => clearActive(chart)}
						onfocus={() => handleChartFocus(chart)}
						onblur={() => clearActive(chart)}
						onkeydown={(event) => handleChartKeydown(event, chart)}
					>
						<svg class="area-chart" viewBox="0 0 100 56" preserveAspectRatio="none" aria-hidden="true">
							<defs>
								<linearGradient id={`overview-area-${chart.key}`} x1="0" y1="0" x2="0" y2="1">
									<stop offset="0%" class="gradient-start" />
									<stop offset="100%" class="gradient-end" />
								</linearGradient>
							</defs>
							{#each [6, 17, 28, 39, 50] as gridY (gridY)}
								<line class="grid-line" x1="0" x2="100" y1={gridY} y2={gridY} />
							{/each}
							<line class="average-line" x1="0" x2="100" y1={averageMarkY(chart)} y2={averageMarkY(chart)} />
							{#if chartLinePath(chart.buckets, chart.key)}
								<path class="area-fill" d={chartAreaPath(chart.buckets, chart.key)} fill={`url(#overview-area-${chart.key})`} />
								<path class="area-line" d={chartLinePath(chart.buckets, chart.key)} />
							{/if}
							{#if point}
								<line class="cursor-line" x1={point.x} x2={point.x} y1="6" y2="50" />
								<circle class="cursor-dot" cx={point.x} cy={point.y} r="1.8" />
							{/if}
						</svg>
					</div>
					<div class="chart-readout" aria-live="polite">
						{#if active}
							<span>{formatBucketTime(active.timestamp)}</span>
							<strong>{chart.format(numberValue(active[chart.key]))}</strong>
						{:else}
							<span>{text('悬停或聚焦图表查看分桶数据', 'Hover or focus the chart to inspect buckets')}</span>
						{/if}
					</div>
				</article>
			{/each}
		</div>

		<section class="bento-grid">
			<article class="panel bento-card">
				<header class="panel-head">
					<div>
						<h2>{text('供应商流量与平均延迟', 'Provider traffic & avg latency')}</h2>
						<p>{text('按真实请求数计算流量占比与加权平均延迟', 'Traffic share from real requests and weighted average latency')}</p>
					</div>
				</header>
				{#if providerTraffic.length}
					<div class="provider-bars">
						{#each providerTraffic as row (row.provider)}
							<div class="provider-row">
								<div class="provider-row-head">
									<span class="provider-name"><i class="legend-swatch" style={`background: ${row.color}`}></i>{row.provider}</span>
									<strong>{percentage(row.share)}</strong>
								</div>
								<div class="bar-track" aria-hidden="true"><span class="bar-fill" style={`width: ${row.barWidth}%; background: ${row.color}`}></span></div>
								<div class="provider-row-foot">
									<span>{integer(row.requests)} {text('次请求', 'requests')}</span>
									<span>{text('平均延迟', 'Avg latency')} {milliseconds(row.avgLatency)}</span>
								</div>
							</div>
						{/each}
					</div>
				{:else}<p class="empty-state">{i18n.t('elygate.empty')}</p>{/if}
			</article>
			<article class="panel bento-card">
				<header class="panel-head">
					<div>
						<h2>{text('热门模型成本与令牌占比', 'Top models cost & token share')}</h2>
						<p>{text('基于真实模型排行计算占比', 'Share computed from real model rankings')}</p>
					</div>
					<div class="toggle-group" role="group" aria-label={text('占比维度', 'Share metric')}>
						<button type="button" class={{ "is-active": modelShareMetric === 'cost' }} onclick={() => (modelShareMetric = 'cost')}>{i18n.t('elygate.totalCost')}</button>
						<button type="button" class={{ "is-active": modelShareMetric === 'tokens' }} onclick={() => (modelShareMetric = 'tokens')}>{i18n.t('elygate.tokenUsage')}</button>
					</div>
				</header>
				{#if modelDonutSegments.length}
					<div class="donut-layout">
						<div class="donut-wrap">
							<svg class="donut" viewBox="0 0 120 120" role="img" aria-label={text('热门模型占比环形图', 'Top model share donut chart')}>
								<circle class="donut-track" cx="60" cy="60" r={DONUT_RADIUS} />
								{#each modelDonutSegments as slice (slice.label)}
									<circle
										class="donut-slice"
										cx="60"
										cy="60"
										r={DONUT_RADIUS}
										style={`stroke: ${slice.color}`}
										stroke-dasharray={`${slice.length} ${Math.max(0, DONUT_CIRCUMFERENCE - slice.length)}`}
										stroke-dashoffset={-slice.offset}
										transform="rotate(-90 60 60)"
									/>
								{/each}
							</svg>
							<div class="donut-center">
								<strong>{modelShareMetric === 'cost' ? currency(modelShareTotal) : compact(modelShareTotal)}</strong>
								<span>{modelShareMetric === 'cost' ? i18n.t('elygate.totalCost') : i18n.t('elygate.tokenUsage')}</span>
							</div>
						</div>
						<ul class="donut-legend">
							{#each modelDonutSegments as slice (slice.label)}
								<li>
									<span class="legend-label"><i class="legend-swatch" style={`background: ${slice.color}`}></i>{slice.label}</span>
									<span class="legend-value">{percentage(slice.share)} · {modelShareMetric === 'cost' ? currency(slice.value) : compact(slice.value)}</span>
								</li>
							{/each}
						</ul>
					</div>
				{:else}<p class="empty-state">{i18n.t('elygate.empty')}</p>{/if}
			</article>
		</section>
	{:else if tab === 'providers'}
		<div class="ranking-stack">
			<TableSummary
				columns={[
					{ key: 'total_requests', label: i18n.t('elygate.totalRequests'), align: 'right' },
					{ key: 'total_tokens', label: i18n.t('elygate.tokenUsage'), align: 'right' },
					{ key: 'total_cost', label: i18n.t('elygate.totalCost'), align: 'right' },
				]}
				data={rankingSummaryRows}
				aggregations={{ total_requests: 'sum', total_tokens: 'sum', total_cost: 'sum' }}
				precision={{ total_cost: 4 }}
				suffix={{ total_cost: i18n.locale === 'zh-CN' ? ' 元' : ' CNY' }}
			/>
			{@render RankingTable(providerRows, 'provider', i18n)}
		</div>
	{:else if tab === 'models'}
		<div class="ranking-stack">
			<TableSummary
				columns={[
					{ key: 'total_requests', label: i18n.t('elygate.totalRequests'), align: 'right' },
					{ key: 'total_tokens', label: i18n.t('elygate.tokenUsage'), align: 'right' },
					{ key: 'total_cost', label: i18n.t('elygate.totalCost'), align: 'right' },
				]}
				data={rankingSummaryRows}
				aggregations={{ total_requests: 'sum', total_tokens: 'sum', total_cost: 'sum' }}
				precision={{ total_cost: 4 }}
				suffix={{ total_cost: i18n.locale === 'zh-CN' ? ' 元' : ' CNY' }}
			/>
			{@render RankingTable(modelRows, 'model', i18n)}
		</div>
	{:else if tab === 'mcp'}
		<div class="mcp-grid">
			<article class="chart-card"><div class="chart-meta"><div><span>{i18n.t('elygate.mcpCalls')}</span><strong>{integer(chartTotal(data?.mcp.volume.buckets ?? [], 'count'))}</strong></div></div><svg class="area-chart" viewBox="0 0 100 56" preserveAspectRatio="none" aria-hidden="true">{#if chartLinePath(data?.mcp.volume.buckets ?? [], 'count')}<path class="area-line" d={chartLinePath(data?.mcp.volume.buckets ?? [], 'count')} />{/if}</svg></article>
			<article class="chart-card"><div class="chart-meta"><div><span>{i18n.t('elygate.mcpCost')}</span><strong>{currency(chartTotal(data?.mcp.cost.buckets ?? [], 'total_cost'))}</strong></div></div><svg class="area-chart" viewBox="0 0 100 56" preserveAspectRatio="none" aria-hidden="true">{#if chartLinePath(data?.mcp.cost.buckets ?? [], 'total_cost')}<path class="area-line" d={chartLinePath(data?.mcp.cost.buckets ?? [], 'total_cost')} />{/if}</svg></article>
			<article class="panel top-tools"><h2>{i18n.t('elygate.topMcpTools')}</h2>{#each data?.mcp.top_tools.tools ?? [] as tool (tool.tool_name)}<div><span>{tool.tool_name}</span><strong>{integer(tool.count)} · {currency(tool.cost)}</strong></div>{:else}<p>{i18n.t('elygate.empty')}</p>{/each}</article>
		</div>
	{:else}
		<div class="dimension-picker">
			{#each ['team', 'user', 'virtual_key', 'customer', 'business_unit'] as item (item)}
				<button type="button" class={{ "is-active": dimension === item }} onclick={() => (dimension = item)}>{i18n.t(`elygate.dimension.${item}`)}</button>
			{/each}
		</div>
		<div class="ranking-stack">
			<TableSummary
				columns={[
					{ key: 'total_requests', label: i18n.t('elygate.totalRequests'), align: 'right' },
					{ key: 'total_tokens', label: i18n.t('elygate.tokenUsage'), align: 'right' },
					{ key: 'total_cost', label: i18n.t('elygate.totalCost'), align: 'right' },
				]}
				data={rankingSummaryRows}
				aggregations={{ total_requests: 'sum', total_tokens: 'sum', total_cost: 'sum' }}
				precision={{ total_cost: 4 }}
				suffix={{ total_cost: i18n.locale === 'zh-CN' ? ' 元' : ' CNY' }}
			/>
			{@render RankingTable(dimensionRows, 'name', i18n)}
		</div>
	{/if}

	<p class="updated">{i18n.t('elygate.lastUpdated')}: {data?.meta.generated_at ? new Date(data.meta.generated_at).toLocaleString(i18n.locale) : '—'}</p>
</section>

{#snippet Sparkline(id: string, values: number[])}
	<svg class="sparkline" viewBox="0 0 100 32" preserveAspectRatio="none" aria-hidden="true">
		{#if values.length}
			<defs>
				<linearGradient id={id} x1="0" y1="0" x2="0" y2="1">
					<stop offset="0%" class="gradient-start" />
					<stop offset="100%" class="gradient-end" />
				</linearGradient>
			</defs>
			<path class="spark-area" d={sparklineArea(values)} fill={`url(#${id})`} />
			<path class="spark-line" d={sparklineLine(values)} />
		{:else}
			<line class="spark-empty" x1="2" x2="98" y1="29" y2="29" />
		{/if}
	</svg>
{/snippet}

{#snippet RankingTable(rows: Ranking[], nameKey: 'model' | 'provider' | 'name', i18n: ReturnType<typeof useTranslation>)}
	<div class="table-wrap"><table><thead><tr><th>{i18n.t('elygate.name')}</th><th>{i18n.t('elygate.totalRequests')}</th><th>{i18n.t('elygate.tokenUsage')}</th><th>{i18n.t('elygate.totalCost')}</th><th>{i18n.t('elygate.successRate')}</th><th>{i18n.t('elygate.averageLatency')}</th><th>{i18n.t('elygate.throughput')}</th></tr></thead><tbody>
		{#each rows as row, index (`${String(row[nameKey] ?? row.id ?? '')}:${index}`)}
			<tr><td><strong>{String(row[nameKey] ?? row.id ?? '—')}</strong>{#if nameKey === 'model' && row.provider}<small>{row.provider}</small>{/if}</td><td>{integer(row.total_requests ?? 0)}</td><td>{compact(row.total_tokens ?? 0)}</td><td>{formatRankedCost(row.total_cost, nameKey === 'model' && isKnownFreeModel(row), i18n.locale)}</td><td>{row.success_rate === undefined ? '—' : percentage(row.success_rate)}</td><td>{row.avg_latency === undefined ? '—' : milliseconds(row.avg_latency)}</td><td>{row.throughput === undefined ? '—' : throughput(row.throughput)}</td></tr>
		{:else}<tr><td colspan="7">{i18n.t('elygate.empty')}</td></tr>{/each}
	</tbody></table></div>
{/snippet}

<style>
	.page-shell { max-width: 1260px; margin: 0 auto; padding: 1.5rem; }
	.page-heading { align-items: start; display: flex; gap: 1rem; justify-content: space-between; margin-bottom: 1.25rem; }
	.eyebrow { color: var(--primary); font-size: .75rem; font-weight: 700; letter-spacing: .12em; margin: 0 0 .45rem; text-transform: uppercase; }
	h1 { font-size: clamp(1.5rem, 3vw, 2.15rem); margin: 0; }
	.page-heading p, .updated { color: var(--muted-foreground); }
	.page-heading p { margin: .55rem 0 0; max-width: 720px; }
	.heading-actions, .tabs, .dimension-picker { display: flex; flex-wrap: wrap; gap: .45rem; }
	button, select { background: var(--muted); border: 1px solid var(--border); border-radius: .55rem; color: var(--foreground); cursor: pointer; font-weight: 650; padding: .55rem .7rem; }
	button.primary, button.is-active { background: var(--primary); border-color: var(--primary); color: var(--primary-foreground); }
	button:disabled { cursor: wait; opacity: .55; }
	.metric-grid { display: grid; gap: .75rem; grid-template-columns: repeat(6, minmax(0, 1fr)); }
	.metric-grid article, .chart-card, .panel { background: var(--card); border: 1px solid var(--border); border-radius: .85rem; }
	.kpi-card { display: flex; flex-direction: column; gap: .55rem; min-width: 0; padding: 1rem; }
	.kpi-head { align-items: baseline; display: flex; flex-direction: column; gap: .25rem; }
	.kpi-head span, .chart-meta span { color: var(--muted-foreground); font-size: .78rem; }
	.kpi-head strong { display: block; font-size: 1.45rem; line-height: 1.15; overflow-wrap: anywhere; }
	.kpi-foot { color: var(--muted-foreground); font-size: .72rem; margin: 0; }
	.sparkline { display: block; height: 34px; overflow: visible; width: 100%; }
	.spark-line { fill: none; stroke: var(--primary); stroke-linecap: round; stroke-linejoin: round; stroke-width: 2; vector-effect: non-scaling-stroke; }
	.spark-area { opacity: .22; }
	.spark-empty { stroke: var(--border); stroke-dasharray: 3 3; stroke-width: 1.5; vector-effect: non-scaling-stroke; }
	.gradient-start { stop-color: var(--primary); stop-opacity: .42; }
	.gradient-end { stop-color: var(--primary); stop-opacity: 0; }
	.split-bar { background: var(--muted); border-radius: 999px; display: flex; height: .42rem; overflow: hidden; width: 100%; }
	.split-segment { display: block; height: 100%; min-width: 0; }
	.split-empty { background: var(--border); display: block; height: 100%; width: 100%; }
	.split-segment.prompt, .split-dot.prompt { background: var(--primary); }
	.split-segment.completion, .split-dot.completion { background: var(--secondary, color-mix(in oklch, var(--primary) 55%, var(--card))); }
	.split-segment.direct, .split-dot.direct { background: var(--success, var(--primary)); }
	.split-segment.semantic, .split-dot.semantic { background: var(--warning, var(--primary)); }
	.split-legend { color: var(--muted-foreground); display: flex; flex-wrap: wrap; font-size: .7rem; gap: .35rem .65rem; }
	.split-legend span { align-items: center; display: inline-flex; gap: .3rem; }
	.split-dot, .legend-swatch { border-radius: 999px; display: inline-block; flex: none; height: .55rem; width: .55rem; }
	.tabs { border-bottom: 1px solid var(--border); margin: 1rem 0; padding-bottom: .65rem; }
	.chart-grid { display: grid; gap: .75rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.chart-card { padding: .9rem; }
	.chart-meta { align-items: center; display: flex; flex-wrap: wrap; gap: .5rem; justify-content: space-between; }
	.chart-meta > div:first-child { display: flex; flex-direction: column; gap: .25rem; }
	.chart-meta strong { font-size: 1.15rem; }
	.chart-badges { display: flex; flex-wrap: wrap; gap: .35rem; }
	.badge { background: color-mix(in oklch, var(--muted) 82%, var(--card)); border: 1px solid var(--border); border-radius: 999px; color: var(--muted-foreground); font-size: .68rem; font-weight: 600; padding: .2rem .5rem; white-space: nowrap; }
	.badge.peak { color: var(--primary); }
	.badge.avg { color: var(--foreground); }
	.chart-readout { align-items: center; color: var(--muted-foreground); display: flex; font-size: .72rem; justify-content: space-between; min-height: 1.1rem; }
	.chart-readout strong { color: var(--foreground); }
	.chart-surface { margin-top: .7rem; outline: none; touch-action: pan-y; }
	.chart-surface:focus-visible { border-radius: .4rem; box-shadow: 0 0 0 2px color-mix(in oklch, var(--primary) 35%, transparent); }
	.area-chart { display: block; height: 145px; width: 100%; }
	.grid-line { stroke: var(--border); stroke-dasharray: 2 3; stroke-width: 1; vector-effect: non-scaling-stroke; }
	.average-line { stroke: var(--warning, var(--muted-foreground)); stroke-dasharray: 4 3; stroke-width: 1.4; vector-effect: non-scaling-stroke; }
	.area-line { fill: none; stroke: var(--primary); stroke-linecap: round; stroke-linejoin: round; stroke-width: 2.2; vector-effect: non-scaling-stroke; }
	.area-fill { opacity: .8; }
	.cursor-line { stroke: color-mix(in oklch, var(--primary) 55%, var(--border)); stroke-dasharray: 2 2; stroke-width: 1; vector-effect: non-scaling-stroke; }
	.cursor-dot { fill: var(--card); stroke: var(--primary); stroke-width: 2; vector-effect: non-scaling-stroke; }
	.bento-grid { display: grid; gap: .75rem; grid-template-columns: repeat(2, minmax(0, 1fr)); margin-top: .75rem; }
	.bento-card { min-width: 0; padding: 1rem; }
	.panel-head { align-items: start; display: flex; flex-wrap: wrap; gap: .65rem; justify-content: space-between; margin-bottom: .85rem; }
	.panel-head h2 { font-size: 1rem; margin: 0; }
	.panel-head p { color: var(--muted-foreground); font-size: .74rem; margin: .3rem 0 0; }
	.toggle-group { display: inline-flex; gap: .3rem; }
	.toggle-group button { font-size: .72rem; padding: .35rem .55rem; }
	.provider-bars { display: grid; gap: .75rem; max-height: 360px; overflow-y: auto; padding-right: .15rem; }
	.provider-row { display: grid; gap: .35rem; }
	.provider-row-head, .provider-row-foot { align-items: center; display: flex; gap: .5rem; justify-content: space-between; }
	.provider-row-head strong { font-size: .8rem; }
	.provider-row-foot { color: var(--muted-foreground); font-size: .7rem; }
	.provider-name { align-items: center; display: inline-flex; gap: .4rem; font-size: .8rem; font-weight: 650; min-width: 0; overflow-wrap: anywhere; }
	.bar-track { background: var(--muted); border-radius: 999px; height: .55rem; overflow: hidden; width: 100%; }
	.bar-fill { border-radius: 999px; display: block; height: 100%; transition: width .25s ease; }
	.donut-layout { align-items: center; display: grid; gap: 1rem; grid-template-columns: minmax(140px, 180px) minmax(0, 1fr); }
	.donut-wrap { margin: 0 auto; max-width: 180px; position: relative; width: 100%; }
	.donut { display: block; height: auto; width: 100%; }
	.donut-track { fill: none; stroke: var(--muted); stroke-width: 16; }
	.donut-slice { fill: none; stroke-width: 16; transition: stroke-dasharray .25s ease; }
	.donut-center { align-items: center; display: flex; flex-direction: column; gap: .15rem; inset: 0; justify-content: center; pointer-events: none; position: absolute; text-align: center; }
	.donut-center strong { font-size: .95rem; }
	.donut-center span { color: var(--muted-foreground); font-size: .68rem; }
	.donut-legend { display: grid; gap: .5rem; list-style: none; margin: 0; min-width: 0; padding: 0; }
	.donut-legend li { align-items: center; display: flex; gap: .5rem; justify-content: space-between; min-width: 0; }
	.legend-label { align-items: center; display: inline-flex; gap: .4rem; font-size: .76rem; min-width: 0; overflow-wrap: anywhere; }
	.legend-value { color: var(--muted-foreground); flex: none; font-size: .7rem; }
	.empty-state { color: var(--muted-foreground); font-size: .8rem; margin: 0; padding: .5rem 0; }
	.table-wrap { background: var(--card); border: 1px solid var(--border); border-radius: .85rem; overflow-x: auto; }
	.ranking-stack { display: grid; gap: .75rem; }
	table { border-collapse: collapse; min-width: 900px; width: 100%; }
	th, td { border-bottom: 1px solid var(--border); font-size: .8rem; padding: .7rem .8rem; text-align: left; }
	th { color: var(--muted-foreground); }
	td small { color: var(--muted-foreground); display: block; margin-top: .2rem; }
	.mcp-grid { display: grid; gap: .75rem; grid-template-columns: repeat(2, minmax(0, 1fr)); }
	.top-tools { grid-column: 1 / -1; padding: 1rem; }
	.top-tools h2 { font-size: 1rem; margin: 0 0 .65rem; }
	.top-tools > div { border-top: 1px solid var(--border); display: flex; justify-content: space-between; padding: .6rem 0; }
	.dimension-picker { margin-bottom: .7rem; }
	.updated { font-size: .8rem; margin-top: .85rem; }
	.notice { border-radius: .65rem; margin-bottom: 1rem; padding: .75rem 1rem; }
	.error { background: color-mix(in oklch, var(--destructive) 10%, transparent); color: var(--destructive); }
	@media (max-width: 1040px) { .metric-grid { grid-template-columns: repeat(3, minmax(0, 1fr)); } }
	@media (max-width: 820px) { .bento-grid { grid-template-columns: 1fr; } }
	@media (max-width: 720px) { .page-heading { flex-direction: column; } .metric-grid, .chart-grid, .mcp-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } .donut-layout { grid-template-columns: 1fr; } }
	@media (max-width: 520px) { .metric-grid, .chart-grid, .mcp-grid { grid-template-columns: 1fr; } }
</style>
