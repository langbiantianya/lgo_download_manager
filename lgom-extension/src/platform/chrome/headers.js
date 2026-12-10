import { registerHeaderCache } from '$lib/header-cache.js';

export { getCachedHeaders, warmHeaderCache } from '$lib/header-cache.js';

/**
 * Chrome hides Cookie behind the `extraHeaders` extra-info flag; without it
 * the forwarded download loses its authenticated session.
 */
export function registerHeaderListener() {
	registerHeaderCache(['requestHeaders', 'extraHeaders']);
}
