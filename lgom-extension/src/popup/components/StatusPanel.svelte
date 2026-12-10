<script>
	import { getConfig } from '$lib/storage.js';
	import { DEFAULT_CONFIG } from '$lib/constants.js';
	import { i18nGetMessage } from '$lib/platform-api.js';
	import { probeLocalPort } from '$lib/local-port.js';

	let config = $state(
		/** @type {import('$lib/types.js').InterceptConfig} */ ({ ...DEFAULT_CONFIG })
	);
	let loading = $state(true);
	/** Port the desktop client answers on, or null while it is not running. */
	let port = $state(/** @type {number | null} */ (null));
	let probing = $state(true);

	$effect(() => {
		getConfig().then((loaded) => {
			config = loaded;
			loading = false;
		});
	});

	/**
	 * Re-run port discovery. The popup is opened for a single moment in the
	 * client's life, so the result of the probe at open time is often stale —
	 * the user starts the desktop client and expects the panel to catch up
	 * without closing and reopening the popup.
	 */
	async function reprobe() {
		probing = true;
		port = await probeLocalPort().catch(() => null);
		probing = false;
	}

	void reprobe();

	const desktopLabel = $derived(
		probing
			? i18nGetMessage('loading')
			: port === null
				? i18nGetMessage('portDisconnected')
				: i18nGetMessage('portConnected', [String(port)])
	);

	const MODE_LABELS = {
		all: 'modeAll',
		whitelist: 'modeWhitelist',
		blacklist: 'modeBlacklist'
	};
</script>

<section class="rounded bg-neutral-800 p-3 text-xs">
	{#if loading}
		<p class="text-neutral-400">{i18nGetMessage('loading')}</p>
	{:else}
		<dl class="grid grid-cols-[auto_1fr] items-baseline gap-x-2 gap-y-1">
			<dt class="text-neutral-400">{i18nGetMessage('status')}</dt>
			<dd class={config.enabled ? 'text-green-400' : 'text-red-400'}>
				{config.enabled ? i18nGetMessage('active') : i18nGetMessage('paused')}
			</dd>
			<dt class="text-neutral-400">{i18nGetMessage('mode')}</dt>
			<dd>{i18nGetMessage(MODE_LABELS[config.mode])}</dd>
			<dt class="text-neutral-400">{i18nGetMessage('patterns')}</dt>
			<dd>{config.patterns.length}</dd>
			<dt class="text-neutral-400">{i18nGetMessage('urlBudget')}</dt>
			<dd>{config.maxUrlLength}</dd>
			<dt class="text-neutral-400">{i18nGetMessage('desktopClient')}</dt>
			<dd class="flex items-center gap-1">
				<span
					class={port === null ? 'text-neutral-400' : 'text-green-400'}
					title={i18nGetMessage('desktopClientHint')}
				>
					{desktopLabel}
				</span>
				<button
					onclick={reprobe}
					disabled={probing}
					class="shrink-0 rounded bg-neutral-700 px-1.5 py-0.5 text-[10px] leading-none whitespace-nowrap text-neutral-300 hover:bg-neutral-600 disabled:opacity-50"
					title={i18nGetMessage('refreshHint')}
				>
					{i18nGetMessage('refresh')}
				</button>
			</dd>
		</dl>
	{/if}
</section>
