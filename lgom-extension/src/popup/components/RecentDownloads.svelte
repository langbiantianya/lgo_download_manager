<script>
	import { getRecent } from '$lib/recent.js';
	import { i18nGetMessage } from '$lib/platform-api.js';
	import { handoffChannelLabel } from '$lib/channels.js';

	/** Rows kept in view; the log itself keeps more (see recent.js). */
	const VISIBLE = 12;

	let items = $state(/** @type {import('$lib/types.js').RecentDownload[]} */ ([]));

	$effect(() => {
		getRecent().then((loaded) => {
			items = loaded.slice(0, VISIBLE);
		});
	});

	/**
	 * A row used to read "skipped" whenever `ok` was false, which labelled a
	 * failed hand-off the same as one the filter rules deliberately passed by.
	 *
	 * @param {import('$lib/types.js').RecentDownload} item
	 * @returns {string}
	 */
	function statusLabel(item) {
		if (item.ok) return 'sent';
		return item.reason === 'skipped' ? 'skipped' : 'failed';
	}

	/**
	 * Why a hand-off failed, as the worker recorded it (`failed: <message>`).
	 * Shown as the row's tooltip: the text is not user-facing copy, so it stays
	 * out of the i18n catalog.
	 *
	 * @param {import('$lib/types.js').RecentDownload} item
	 * @returns {string}
	 */
	function statusHint(item) {
		if (item.ok || item.reason === 'skipped') return '';
		return item.reason.replace(/^failed:\s*/, '');
	}

	/**
	 * @param {import('$lib/types.js').RecentDownload} item
	 * @returns {string}
	 */
	function rowTone(item) {
		if (item.ok) return 'text-green-400';
		return item.reason === 'skipped' ? 'text-neutral-500' : 'text-red-400';
	}

	/**
	 * @param {number} at
	 * @returns {string}
	 */
	function formatTime(at) {
		if (!Number.isFinite(at) || at <= 0) return '';
		return new Date(at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
	}
</script>

<section class="rounded bg-neutral-800 p-3 text-xs">
	<h2 class="mb-2 font-medium">{i18nGetMessage('recent')}</h2>
	{#if items.length === 0}
		<p class="text-neutral-400">{i18nGetMessage('noInterceptionsYet')}</p>
	{:else}
		<ul class="flex max-h-40 flex-col gap-1 overflow-y-auto">
			{#each items as item (item.timestamp + item.url)}
				{@const channel = handoffChannelLabel(item.reason)}
				<li class="flex items-center gap-2">
					<span class={rowTone(item)} title={statusHint(item)}>
						{i18nGetMessage(statusLabel(item))}
					</span>
					{#if channel !== null}
						<span class="rounded bg-neutral-700 px-1 text-[10px] text-neutral-300">
							{i18nGetMessage(channel)}
						</span>
					{/if}
					<span class="truncate" title={item.url}>{item.name || item.url}</span>
					<span class="ml-auto shrink-0 text-[10px] text-neutral-500">
						{formatTime(item.timestamp)}
					</span>
				</li>
			{/each}
		</ul>
	{/if}
</section>
