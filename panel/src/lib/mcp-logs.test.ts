import { describe, expect, test } from 'bun:test';
import {
	buildMcpLogFilterParams,
	extractMcpGovernanceSummary,
	MCP_APPROVAL_STATES,
	MCP_GOVERNANCE_DECISIONS,
	mcpApprovalStateLabel,
	mcpDecisionLabel,
	mcpRiskLabel,
} from './mcp-logs';

describe('mcp log governance helpers', () => {
	test('exposes exact backend governance enum values', () => {
		expect([...MCP_APPROVAL_STATES]).toEqual(['not_required', 'approved', 'missing', 'expired', 'mismatched', 'legacy']);
		expect([...MCP_GOVERNANCE_DECISIONS]).toEqual(['allow', 'deny']);
	});

	test('encodes risk_levels, approval_states, and governance_decisions filters', () => {
		const params = buildMcpLogFilterParams({
			period: '7d',
			query: '  delete  ',
			toolName: 'fs-rm',
			serverLabel: 'filesystem',
			status: 'error',
			riskLevel: 'high',
			approvalState: 'missing',
			governanceDecision: 'deny',
		});
		expect(params.get('period')).toBe('7d');
		expect(params.get('content_search')).toBe('delete');
		expect(params.get('tool_names')).toBe('fs-rm');
		expect(params.get('server_labels')).toBe('filesystem');
		expect(params.get('status')).toBe('error');
		expect(params.get('risk_levels')).toBe('high');
		expect(params.get('approval_states')).toBe('missing');
		expect(params.get('governance_decisions')).toBe('deny');
	});

	test('extracts governance verdict fields and formats localized labels', () => {
		const summary = extractMcpGovernanceSummary({
			risk_level: 'high',
			approval_state: 'approved',
			approval_expires_at: '2026-12-05T10:00:00Z',
			governance_decision: 'allow',
			governance_reason: 'allowed',
		});
		expect(summary.riskLevel).toBe('high');
		expect(summary.approvalState).toBe('approved');
		expect(summary.decision).toBe('allow');
		expect(mcpRiskLabel(summary.riskLevel, 'zh-CN')).toBe('高风险');
		expect(mcpApprovalStateLabel('approved', 'zh-CN')).toBe('已批准');
		expect(mcpApprovalStateLabel('approved', 'en')).toBe('Approved');
		expect(mcpApprovalStateLabel('missing', 'zh-CN')).toBe('缺少审批');
		expect(mcpApprovalStateLabel('expired', 'en')).toBe('Expired');
		expect(mcpApprovalStateLabel('mismatched', 'zh-CN')).toBe('目标不匹配');
		expect(mcpApprovalStateLabel('legacy', 'en')).toBe('Legacy approval');
		expect(mcpApprovalStateLabel('not_required', 'en')).toBe('Not required');
		expect(mcpDecisionLabel('allow', 'zh-CN')).toBe('允许');
		expect(mcpDecisionLabel('deny', 'en')).toBe('Deny');
	});
});
