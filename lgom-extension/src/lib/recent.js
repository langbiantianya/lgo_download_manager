import { browser } from './platform-api.js';
import { createSerialQueue } from './serial-queue.js';

const KEY = 'lgom_recent';
const LIMIT = 50;

/**
 * Appends are read-modify-write on one key. A page that starts several
 * downloads at once fires as many `onCreated` callbacks at the same time, and
 * unserialized they all read the same list and the last write wins — the rest
 * of the entries are simply lost. Queue them instead.
 */
const runSerially = createSerialQueue();

/**
 * Append an entry to the recent-interception log (newest first).
 *
 * @param {import('./types.js').RecentDownload} entry
 * @returns {Promise<void>}
 */
export async function appendRecent(entry) {
	await runSerially(async () => {
		const stored = await browser.storage.local.get(KEY);
		const list = Array.isArray(stored[KEY]) ? stored[KEY] : [];
		list.unshift(entry);
		await browser.storage.local.set({ [KEY]: list.slice(0, LIMIT) });
	});
}

/**
 * @returns {Promise<import('./types.js').RecentDownload[]>}
 */
export async function getRecent() {
	// Reads wait for queued writes, so a popup opened right after a download
	// does not show the list as it was before that download.
	await runSerially(async () => {});
	const stored = await browser.storage.local.get(KEY);
	return Array.isArray(stored[KEY]) ? stored[KEY] : [];
}

/**
 * @returns {Promise<void>}
 */
export async function clearRecent() {
	await runSerially(async () => {
		await browser.storage.local.remove(KEY);
	});
}
