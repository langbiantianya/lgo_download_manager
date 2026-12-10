import { CONFIG_STORAGE_KEY, DEFAULT_CONFIG } from './constants.js';
import { browser } from './platform-api.js';
import { createSerialQueue } from './serial-queue.js';

/**
 * The popup's toggle and the options page can save at the same time; both
 * patch one stored object, so the updates have to be applied one at a time or
 * the later write resurrects the fields the earlier one changed.
 */
const runSerially = createSerialQueue();

/**
 * Load the intercept config, merged over defaults.
 *
 * @returns {Promise<import('./types.js').InterceptConfig>}
 */
export async function getConfig() {
	const stored = await browser.storage.local.get(CONFIG_STORAGE_KEY);
	/** @type {unknown} */
	const raw = stored[CONFIG_STORAGE_KEY];
	return {
		...DEFAULT_CONFIG,
		.../** @type {Partial<import('./types.js').InterceptConfig>} */ (raw ?? {})
	};
}

/**
 * Persist a partial config update.
 *
 * @param {Partial<import('./types.js').InterceptConfig>} partial
 * @returns {Promise<void>}
 */
export async function setConfig(partial) {
	await runSerially(async () => {
		const current = await getConfig();
		await browser.storage.local.set({ [CONFIG_STORAGE_KEY]: { ...current, ...partial } });
	});
}
