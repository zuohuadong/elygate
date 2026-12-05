async (page) => {
	const checks = [];
	const errors = [];
	const unexpected = [];
	const writes = [];
	const ownerFields = ['team_id', 'customer_id', 'business_unit_id'];
	const records = ownerFields.map((field) => ({
		id: field, name: `Owner fixture ${field}`, [field]: 'owner-1',
		is_active: true, provider_configs: [], mcp_configs: [], budgets: [], relay_grants: [],
	}));
	const check = (condition, name) => {
		if (!condition) throw new Error(name);
		checks.push(name);
	};
	const origin = new URL(page.url()).origin;
	const onError = (error) => errors.push(error.message);
	page.on('pageerror', onError);
	const mock = async (route) => {
		const request = route.request();
		const path = new URL(request.url()).pathname;
		const json = (body, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });
		if (request.method() === 'PUT' && path.startsWith('/api/governance/virtual-keys/')) {
			const body = request.postDataJSON();
			writes.push(body);
			const record = records.find((entry) => path.endsWith(`/${entry.id}`));
			if (!record) return json({ message: 'Unknown fixture key' }, 404);
			if (ownerFields.some((field) => field in body)) ownerFields.forEach((field) => delete record[field]);
			Object.assign(record, body);
			return json({ virtual_key: record });
		}
		if (request.method() !== 'GET') throw new Error(`Unexpected fixture write: ${request.method()} ${path}`);
		switch (path) {
			case '/api/session/is-auth-enabled': return json({ is_auth_enabled: true, has_valid_token: true });
			case '/api/governance/virtual-keys': return json({ virtual_keys: records, total_count: records.length });
			case '/api/providers': return json({ providers: [] });
			case '/api/mcp/clients': return json({ clients: [] });
			case '/api/relays': return json({ relays: [] });
			case '/api/config': return json({ client_config: {}, is_db_connected: true });
			case '/api/plugins': return json({ plugins: [] });
			case '/api/notifications': return json({ data: [], total: 0 });
			case '/api/version':
			case '/api/latest-release': return json({ version: 'fixture' });
			default:
				unexpected.push(path);
				return json({ message: `Unexpected fixture read: ${path}` }, 404);
		}
	};
	await page.route('**/api/**', mock);
	const dialog = page.getByRole('dialog');
	const open = async (field) => {
		await page.getByRole('row', { name: new RegExp(`Owner fixture ${field}`) })
			.getByRole('button', { name: '编辑', exact: true }).click();
		await dialog.waitFor();
	};
	const save = async () => {
		await dialog.locator('form footer').getByRole('button', { name: '保存', exact: true }).click();
		await dialog.waitFor({ state: 'hidden' });
	};
	try {
		await page.setViewportSize({ width: 1440, height: 1000 });
		await page.goto(`${origin}/?vk-owner-fixture=${Date.now()}#/virtual-keys`);
		for (const field of ownerFields) {
			await open(field);
			check(await page.getByTestId('vk-owner-type').inputValue() === field, `hydrate-${field}`);
			check(await page.getByTestId('vk-owner-id').inputValue() === 'owner-1', `hydrate-id-${field}`);
			await save();
			check(ownerFields.every((owner) => !(owner in writes.at(-1))), `omit-unchanged-${field}`);
		}
		await open('business_unit_id');
		await page.getByTestId('vk-owner-type').selectOption('team_id');
		check(await page.getByTestId('vk-owner-id').inputValue() === '', 'switch-clears-old-id');
		await dialog.locator('form footer').getByRole('button', { name: '保存', exact: true }).click();
		check(await dialog.locator('#vk-owner-error').isVisible(), 'missing-id-inline-error');
		check(writes.length === 3, 'missing-id-blocks-write');
		await page.getByTestId('vk-owner-id').fill('team-2');
		await save();
		check(writes.at(-1).team_id === 'team-2' && !('business_unit_id' in writes.at(-1)), 'switch-exclusive-owner');
		await open('business_unit_id');
		await page.getByTestId('vk-owner-type').selectOption('');
		await save();
		check(ownerFields.every((field) => writes.at(-1)[field] === null), 'explicit-clear');
		await open('team_id');
		for (const [width, height, theme] of [[1440, 1000, 'light'], [375, 812, 'light'], [375, 812, 'dark'], [812, 375, 'dark']]) {
			await page.setViewportSize({ width, height });
			await page.emulateMedia({ colorScheme: theme, reducedMotion: 'reduce' });
			await page.evaluate((theme) => document.documentElement.classList.toggle('dark', theme === 'dark'), theme);
			check(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth + 1), `dialog-fits-${width}-${theme}`);
			await page.screenshot({ path: `output/playwright/vk-owner-${width}x${height}-${theme}.png` });
		}
		check(errors.length === 0, 'no-page-errors');
		check(unexpected.length === 0, 'no-unexpected-api-reads');
		return { checks, fixtureWrites: writes.length, errors };
	} finally {
		await page.unroute('**/api/**', mock);
		page.off('pageerror', onError);
	}
}
