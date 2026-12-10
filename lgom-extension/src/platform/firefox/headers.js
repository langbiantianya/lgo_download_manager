import { registerHeaderCache } from '$lib/header-cache.js';

export { getCachedHeaders, warmHeaderCache } from '$lib/header-cache.js';

/** Firefox has no `extraHeaders`: Cookie is part of `requestHeaders` there. */
export function registerHeaderListener() {
	registerHeaderCache(['requestHeaders']);
}
