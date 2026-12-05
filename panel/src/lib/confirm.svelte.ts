export interface ConfirmOptions {
	title?: string;
	message: string;
	confirmText?: string;
	cancelText?: string;
	variant?: 'danger' | 'warning' | 'info';
}

export interface ActiveConfirmState extends ConfirmOptions {
	open: boolean;
}

const emptyConfirmState: ActiveConfirmState = {
	open: false,
	message: '',
	variant: 'warning',
};

let pendingResolver: ((confirmed: boolean) => void) | null = null;

export const confirmState = $state<ActiveConfirmState>({ ...emptyConfirmState });

export function confirmAction(input: ConfirmOptions | string): Promise<boolean> {
	const options: ConfirmOptions = typeof input === 'string' ? { message: input } : input;
	if (pendingResolver) {
		pendingResolver(false);
		pendingResolver = null;
	}
	confirmState.open = true;
	confirmState.title = options.title;
	confirmState.message = options.message;
	confirmState.confirmText = options.confirmText;
	confirmState.cancelText = options.cancelText;
	confirmState.variant = options.variant ?? 'warning';
	return new Promise<boolean>((resolve) => {
		pendingResolver = resolve;
	});
}

export function resolveConfirm(confirmed: boolean): void {
	const resolve = pendingResolver;
	pendingResolver = null;
	confirmState.open = false;
	confirmState.message = '';
	confirmState.title = undefined;
	confirmState.confirmText = undefined;
	confirmState.cancelText = undefined;
	confirmState.variant = 'warning';
	resolve?.(confirmed);
}
