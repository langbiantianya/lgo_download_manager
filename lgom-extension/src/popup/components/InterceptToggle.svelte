<script>
	import { getConfig, setConfig } from '$lib/storage.js';
	import { i18nGetMessage } from '$lib/platform-api.js';

	let enabled = $state(true);
	let saving = $state(false);
	let failed = $state(false);

	$effect(() => {
		getConfig().then((config) => {
			enabled = config.enabled;
		});
	});

	/**
	 * The checkbox has already moved by the time this runs, so the stored value
	 * is what decides: on a failed write the box goes back to the value that is
	 * actually saved instead of showing a state nobody persisted.
	 *
	 * @param {Event} event
	 */
	async function toggle(event) {
		const next = /** @type {HTMLInputElement} */ (event.currentTarget).checked;
		saving = true;
		failed = false;
		enabled = next;
		try {
			await setConfig({ enabled: next });
		} catch {
			enabled = !next;
			failed = true;
		} finally {
			saving = false;
		}
	}
</script>

<section class="rounded bg-neutral-800 p-3">
	<label class="flex items-center justify-between gap-2 text-xs">
		<span>{i18nGetMessage('interceptDownloadsLabel')}</span>
		<input
			type="checkbox"
			checked={enabled}
			disabled={saving}
			onchange={toggle}
			class="h-4 w-4 accent-green-500"
		/>
	</label>
	{#if failed}
		<p class="mt-1 text-xs text-red-400" role="alert">{i18nGetMessage('saveFailed')}</p>
	{/if}
</section>
