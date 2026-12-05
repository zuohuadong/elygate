import { describe, expect, test } from 'bun:test';
import {
	buildRoutingShadowPayload,
	formatShadowDecision,
	normalizeRoutingShadowStatus,
	RoutingShadowInputError,
	shadowMatchRate,
} from './routing-shadow';

describe('routing shadow helpers', () => {
	test('validates candidate version UUID, sample rate, and queue size', () => {
		const id = '11111111-2222-3333-4444-555555555555';
		expect(buildRoutingShadowPayload({ versionId: id, sampleRate: 0.25, queueSize: 256 })).toEqual({
			version_id: id,
			sample_rate: 0.25,
			queue_size: 256,
		});
		expect(() => buildRoutingShadowPayload({ versionId: 'bad', sampleRate: 0.25, queueSize: 128 })).toThrow(RoutingShadowInputError);
		expect(() => buildRoutingShadowPayload({ versionId: id, sampleRate: 0, queueSize: 128 })).toThrow(RoutingShadowInputError);
		expect(() => buildRoutingShadowPayload({ versionId: id, sampleRate: 1.5, queueSize: 128 })).toThrow(RoutingShadowInputError);
		expect(() => buildRoutingShadowPayload({ versionId: id, sampleRate: 0.5, queueSize: 5000 })).toThrow(RoutingShadowInputError);
	});

	test('normalizes missing fields and computes match rate cleanly', () => {
		const status = normalizeRoutingShadowStatus({
			active: true,
			version_id: '11111111-2222-3333-4444-555555555555',
			sample_rate: 0.5,
			total_reports: 40,
			match_count: 35,
			mismatch_count: 4,
			error_count: 1,
		});
		expect(status.active).toBe(true);
		expect(status.reports).toEqual([]);
		expect(shadowMatchRate(status)).toBe('87.5%');
		expect(shadowMatchRate(normalizeRoutingShadowStatus(null))).toBe('—');
		expect(formatShadowDecision({ matched_rule_name: 'Fast path', provider: 'openai', model: 'gpt-4o-mini', key_id: 'abcdef123456' })).toBe(
			'Fast path → openai/gpt-4o-mini (#abcdef12)',
		);
	});
});
