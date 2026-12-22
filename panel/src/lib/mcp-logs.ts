import type { JsonRecord } from './api';

export interface McpLogFilterInput {
	period: string;
	query: string;
	toolName: string;
	serverLabel: string;
	status: string;
	riskLevel: string;
	approvalState: string;
	governanceDecision: string;
}

export interface McpGovernanceSummary {
	riskLevel: string;
	approvalState: string;
	approvalExpiresAt: string;
	decision: string;
	reason: string;
}

export const MCP_RISK_LEVELS = ['low', 'medium', 'high', 'unknown'] as const;
export const MCP_APPROVAL_STATES = ['not_required', 'approved', 'missing', 'expired', 'mismatched', 'legacy'] as const;
export const MCP_GOVERNANCE_DECISIONS = ['allow', 'deny'] as const;

export function buildMcpLogFilterParams(input: McpLogFilterInput): URLSearchParams {
	const params = new URLSearchParams({ period: input.period || '24h' });
	if (input.query.trim()) params.set('content_search', input.query.trim());
	if (input.toolName) params.set('tool_names', input.toolName);
	if (input.serverLabel) params.set('server_labels', input.serverLabel);
	if (input.status) params.set('status', input.status);
	if (input.riskLevel) params.set('risk_levels', input.riskLevel);
	if (input.approvalState) params.set('approval_states', input.approvalState);
	if (input.governanceDecision) params.set('governance_decisions', input.governanceDecision);
	return params;
}

export function extractMcpGovernanceSummary(record: JsonRecord | null | undefined): McpGovernanceSummary {
	if (!record) {
		return { riskLevel: '', approvalState: '', approvalExpiresAt: '', decision: '', reason: '' };
	}
	return {
		riskLevel: typeof record.risk_level === 'string' ? record.risk_level : '',
		approvalState: typeof record.approval_state === 'string' ? record.approval_state : '',
		approvalExpiresAt: typeof record.approval_expires_at === 'string' ? record.approval_expires_at : '',
		decision: typeof record.governance_decision === 'string' ? record.governance_decision : '',
		reason: typeof record.governance_reason === 'string' ? record.governance_reason : '',
	};
}

export function mcpRiskLabel(riskLevel: string, locale: string): string {
	const zh = locale === 'zh-CN';
	switch (riskLevel) {
		case 'low': return zh ? '低风险' : 'Low risk';
		case 'medium': return zh ? '中风险' : 'Medium risk';
		case 'high': return zh ? '高风险' : 'High risk';
		case 'unknown': return zh ? '未知风险' : 'Unknown risk';
		default: return riskLevel || '—';
	}
}

export function mcpApprovalStateLabel(state: string, locale: string): string {
	const zh = locale === 'zh-CN';
	switch (state) {
		case 'not_required': return zh ? '无需审批' : 'Not required';
		case 'approved': return zh ? '已批准' : 'Approved';
		case 'missing': return zh ? '缺少审批' : 'Missing approval';
		case 'expired': return zh ? '审批已过期' : 'Expired';
		case 'mismatched': return zh ? '目标不匹配' : 'Target mismatched';
		case 'legacy': return zh ? '旧版授权' : 'Legacy approval';
		default: return state || '—';
	}
}

export function mcpDecisionLabel(decision: string, locale: string): string {
	const zh = locale === 'zh-CN';
	switch (decision) {
		case 'allow': return zh ? '允许' : 'Allow';
		case 'deny': return zh ? '拒绝' : 'Deny';
		default: return decision || '—';
	}
}
