import {
	HEADER_CACHE_KEY,
	HEADER_CACHE_LIMIT,
	HEADER_CACHE_TTL,
	HEADER_FLUSH_DELAY
} from './constants.js';
import { browser } from './platform-api.js';

/**
 * Request headers observed for one URL, with the time they were seen.
 *
 * @typedef {{ at: number, headers: Record<string, string | string[]> }} CacheEntry
 */

/**
 * Chrome's MV3 service worker and Firefox's event page are both evicted when
 * idle, and the eviction can land between `onBeforeSendHeaders` (which sees the
 * Cookie the server needs) and `downloads.onCreated` (which hands the download
 * off). The cache therefore lives in `storage.session` with this module's map
 * as the fast path.
 *
 * Every entry is mirrored under its own key (`lgom_header_cache:<url>`) rather
 * than as one big snapshot: a snapshot write would serialise the whole cache —
 * up to {@link HEADER_CACHE_LIMIT} entries — on every flush while the user
 * browses, and any single lost write would take the whole cache with it.
 *
 * @type {Map<string, CacheEntry>}
 */
const memory = new Map();

/** URLs whose newest entry has not reached storage.session yet. */
const pending = new Set();

/** URLs dropped from memory whose mirror key still has to be removed. */
const evicted = new Set();

/** @type {ReturnType<typeof setTimeout> | null} */
let flushTimer = null;

/**
 * Start observing request headers.
 *
 * @param {string[]} extraInfoSpec  Platform-specific `extraInfoSpec`; Chrome
 * needs `extraHeaders` to see Cookie, Firefox has no such flag.
 */
export function registerHeaderCache(extraInfoSpec) {
	browser.webRequest.onBeforeSendHeaders.addListener(
		onBeforeSendHeaders,
		{ urls: ['<all_urls>'] },
		extraInfoSpec
	);
}

/**
 * @param {import('./types.js').HeaderEvent} details
 */
function onBeforeSendHeaders(details) {
	const now = Date.now();
	memory.set(details.url, { at: now, headers: toHeaderRecord(details.requestHeaders) });
	pending.add(details.url);
	if (memory.size > HEADER_CACHE_LIMIT) prune(now);
	scheduleFlush();
}

/**
 * @param {import('./types.js').HeaderEvent['requestHeaders']} headers
 * @returns {Record<string, string | string[]>}
 */
function toHeaderRecord(headers) {
	/** @type {Record<string, string | string[]>} */
	const record = {};
	for (const header of headers ?? []) {
		const previous = record[header.name];
		if (previous === undefined) record[header.name] = header.value ?? '';
		else if (Array.isArray(previous)) previous.push(header.value ?? '');
		else record[header.name] = [previous, header.value ?? ''];
	}
	return record;
}

/**
 * Look up the headers seen for `url`, or `undefined` when none were seen (or
 * the ones we saw are too old to represent the request).
 *
 * @param {string} url
 * @returns {Promise<Record<string, string | string[]> | undefined>}
 */
export async function getCachedHeaders(url) {
	const now = Date.now();
	const hit = memory.get(url);
	if (hit && now - hit.at < HEADER_CACHE_TTL) return hit.headers;

	const key = cacheKey(url);
	try {
		const stored = await browser.storage.session.get(key);
		const entry = /** @type {CacheEntry | undefined} */ (stored[key]);
		if (!entry || typeof entry.at !== 'number') return undefined;
		if (now - entry.at >= HEADER_CACHE_TTL) return undefined;
		memory.set(url, entry);
		return entry.headers;
	} catch {
		// No mirror: the in-memory map is still authoritative for this worker.
		return undefined;
	}
}

/**
 * Pull `url` from the mirror into memory before a hand-off reads it.
 *
 * @param {string} url
 * @returns {Promise<void>}
 */
export async function warmHeaderCache(url) {
	await getCachedHeaders(url);
}

/**
 * @param {string} url
 * @returns {string}
 */
function cacheKey(url) {
	return `${HEADER_CACHE_KEY}:${url}`;
}

/** Coalesce bursts: the write is per changed entry, so it stays small. */
function scheduleFlush() {
	if (flushTimer !== null) return;
	flushTimer = setTimeout(() => {
		flushTimer = null;
		void flush();
	}, HEADER_FLUSH_DELAY);
}

/** Write the entries that changed since the last flush and drop the dead ones. */
async function flush() {
	const now = Date.now();
	/** @type {Record<string, CacheEntry>} */
	const batch = {};

	for (const url of [...pending]) {
		pending.delete(url);
		const entry = memory.get(url);
		if (!entry || now - entry.at >= HEADER_CACHE_TTL) {
			evicted.add(url);
			continue;
		}
		batch[cacheKey(url)] = entry;
	}

	const evictedKeys = [...evicted].map(cacheKey);
	evicted.clear();

	try {
		if (Object.keys(batch).length > 0) await browser.storage.session.set(batch);
		if (evictedKeys.length > 0) await browser.storage.session.remove(evictedKeys);
	} catch {
		// The mirror only has to survive an eviction; failing to write it costs
		// a Cookie/UA on a later download, never the download itself.
	}
}

/**
 * Drop expired entries, then the oldest ones, so a long browsing session cannot
 * grow the cache past {@link HEADER_CACHE_LIMIT} entries.
 *
 * @param {number} now
 */
function prune(now) {
	for (const [url, entry] of memory) {
		if (now - entry.at >= HEADER_CACHE_TTL) drop(url);
	}
	if (memory.size <= HEADER_CACHE_LIMIT) return;

	const oldest = [...memory.entries()].sort((a, b) => a[1].at - b[1].at);
	for (const [url] of oldest.slice(0, memory.size - HEADER_CACHE_LIMIT)) drop(url);
}

/** @param {string} url */
function drop(url) {
	memory.delete(url);
	pending.delete(url);
	evicted.add(url);
}
