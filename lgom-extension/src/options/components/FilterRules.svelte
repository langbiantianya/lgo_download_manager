<script>
	import { getConfig, setConfig } from '$lib/storage.js';
	import { DEFAULT_CONFIG } from '$lib/constants.js';
	import { i18nGetMessage } from '$lib/platform-api.js';
	import { isValidPattern } from '$lib/metadata.js';

	const MODES = /** @type {const} */ (['all', 'whitelist', 'blacklist']);

	const MODE_KEYS = {
		all: 'modeAll',
		whitelist: 'modeWhitelist',
		blacklist: 'modeBlacklist'
	};

	/** Joins pattern lists for comparison without colliding on 'a b' vs 'a  b'. */
	const SEPARATOR = '\u0000';

	let mode = $state(
		/** @type {import('$lib/types.js').InterceptConfig['mode']} */ (DEFAULT_CONFIG.mode)
	);
	let patterns = $state([...DEFAULT_CONFIG.patterns]);
	/** The values as they are actually stored, so the UI can tell unsaved edits. */
	let saved = $state(
		/** @type {{ mode: import('$lib/types.js').InterceptConfig['mode'], patterns: string[] }} */ ({
			mode: DEFAULT_CONFIG.mode,
			patterns: []
		})
	);
	let draft = $state('');
	/** i18n key of the inline error under the input, or '' for none. */
	let errorKey = $state('');
	let saveDone = $state(false);

	$effect(() => {
		getConfig().then((config) => {
			mode = config.mode;
			patterns = [...config.patterns];
			saved = { mode: config.mode, patterns: [...config.patterns] };
		});
	});

	const dirty = $derived(
		mode !== saved.mode || patterns.join(SEPARATOR) !== saved.patterns.join(SEPARATOR)
	);

	function addPattern() {
		const value = draft.trim();
		if (!value) return;
		if (patterns.includes(value)) {
			errorKey = 'duplicatePattern';
			return;
		}
		errorKey = '';
		patterns = [...patterns, value];
		draft = '';
	}

	/** @param {number} index */
	function removePattern(index) {
		errorKey = '';
		patterns = patterns.filter((_, i) => i !== index);
	}

	async function save() {
		try {
			await setConfig({ mode, patterns });
		} catch {
			errorKey = 'saveFailed';
			return;
		}
		errorKey = '';
		saved = { mode, patterns: [...patterns] };
		saveDone = true;
		setTimeout(() => (saveDone = false), 1500);
	}

	/**
	 * A pattern that does not compile is not an error: matching falls back to a
	 * substring on purpose. It is surprising though, so the rule is flagged.
	 *
	 * @param {string} pattern
	 * @returns {boolean}
	 */
	function isSubstringRule(pattern) {
		return !isValidPattern(pattern);
	}
</script>

<section class="flex flex-col gap-3 rounded bg-neutral-800 p-4 text-sm">
	<h2 class="font-medium">{i18nGetMessage('filterRules')}</h2>

	<fieldset class="flex flex-col gap-1">
		<legend class="text-xs text-neutral-400">{i18nGetMessage('mode')}</legend>
		{#each MODES as option (option)}
			<label class="flex items-center gap-2">
				<input
					type="radio"
					name="mode"
					value={option}
					checked={mode === option}
					onclick={() =>
						(mode = /** @type {import('$lib/types.js').InterceptConfig['mode']} */ (option))}
					class="h-4 w-4 accent-green-500"
				/>
				<span>{i18nGetMessage(MODE_KEYS[option])}</span>
			</label>
		{/each}
	</fieldset>

	{#if mode !== 'all'}
		<div class="flex flex-col gap-2">
			<div class="flex gap-2">
				<input
					bind:value={draft}
					oninput={() => (errorKey = '')}
					onkeydown={(event) => event.key === 'Enter' && addPattern()}
					placeholder={i18nGetMessage('patternPlaceholder')}
					class="flex-1 rounded bg-neutral-700 px-2 py-1 text-sm"
				/>
				<button
					onclick={addPattern}
					disabled={draft.trim() === ''}
					class="rounded bg-neutral-600 px-3 py-1 text-sm hover:bg-neutral-500 disabled:opacity-50"
				>
					{i18nGetMessage('add')}
				</button>
			</div>

			{#if patterns.length === 0}
				<p class="text-xs text-neutral-500">{i18nGetMessage('noPatterns')}</p>
			{:else}
				<ul class="flex flex-col gap-1">
					{#each patterns as pattern, index (pattern + index)}
						<li class="flex items-center justify-between gap-2 rounded bg-neutral-700 px-2 py-1">
							<span class="flex min-w-0 items-center gap-2">
								<code class="truncate text-xs">{pattern}</code>
								{#if isSubstringRule(pattern)}
									<span
										class="shrink-0 rounded bg-amber-900 px-1 text-[10px] text-amber-200"
										title={i18nGetMessage('invalidPatternHint')}
									>
										{i18nGetMessage('substringMatch')}
									</span>
								{/if}
							</span>
							<button
								onclick={() => removePattern(index)}
								class="shrink-0 text-xs text-red-400 hover:text-red-300"
							>
								{i18nGetMessage('remove')}
							</button>
						</li>
					{/each}
				</ul>
			{/if}
		</div>
	{/if}

	{#if errorKey}
		<p class="text-xs text-red-400" role="alert">{i18nGetMessage(errorKey)}</p>
	{/if}

	<div class="flex items-center gap-2">
		<button
			onclick={save}
			class="rounded bg-green-600 px-3 py-1 text-sm font-medium hover:bg-green-500"
		>
			{i18nGetMessage('save')}
		</button>
		{#if saveDone}
			<span class="text-xs text-green-400">{i18nGetMessage('saved')}</span>
		{:else if dirty}
			<span class="text-xs text-amber-400">{i18nGetMessage('unsavedChanges')}</span>
		{/if}
	</div>
</section>
