import { describe, expect, test } from 'bun:test';
import { confirmAction, confirmState, resolveConfirm } from './confirm.svelte';

describe('confirm dialog store', () => {
	test('resolves true or false and resets state cleanly', async () => {
		const first = confirmAction({
			title: 'Confirm delete',
			message: 'Delete item?',
			variant: 'danger',
		});
		expect(confirmState.open).toBe(true);
		expect(confirmState.title).toBe('Confirm delete');
		expect(confirmState.message).toBe('Delete item?');
		expect(confirmState.variant).toBe('danger');
		resolveConfirm(true);
		expect(await first).toBe(true);
		expect(confirmState.open).toBe(false);

		const superseded = confirmAction('First');
		const replacement = confirmAction('Second');
		expect(await superseded).toBe(false);
		resolveConfirm(true);
		expect(await replacement).toBe(true);
	});
});
