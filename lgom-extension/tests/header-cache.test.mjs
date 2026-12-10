import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

import { createBrowserStub } from './helpers/browser-stub.mjs';
import { HEADER_CACHE_KEY, HEADER_CACHE_LIMIT, HEADER_CACHE_TTL } from '../src/lib/constants.js';

const stub = createBrowserStub({ platform: 'chrome' });
globalThis.chrome = stub.api;

const { getCachedHeaders, registerHeaderCache } = await import('../src/lib/header-cache.js');

registerHeaderCache(['requestHeaders']);

/** @param {string} url */
const key = (url) => `${HEADER_CACHE_KEY}:${url}`;

/** @param {number} ms */
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

const URL_A = 'https://example.com/a.zip';
const URL_B = 'https://example.com/b.zip';
const URL_C = 'https://example.com/c.zip';

beforeEach(() => stub.reset());

describe('请求头缓存', () => {
	it('观察到的请求头按 URL 交给接手方', async () => {
		stub.emitRequestHeaders({
			url: URL_A,
			requestHeaders: [
				{ name: 'Cookie', value: 'sid=abc' },
				{ name: 'User-Agent', value: 'UA/1.0' }
			]
		});

		const headers = await getCachedHeaders(URL_A);

		assert.equal(headers?.Cookie, 'sid=abc');
		assert.equal(headers?.['User-Agent'], 'UA/1.0');
	});

	it('没观察过的 URL 没有缓存', async () => {
		assert.equal(await getCachedHeaders('https://example.com/never-seen.zip'), undefined);
	});

	it('防抖窗口过后写进 storage.session（服务进程被回收后仍可读回）', async () => {
		stub.emitRequestHeaders({
			url: URL_B,
			requestHeaders: [{ name: 'Cookie', value: 'sid=mirror' }]
		});

		await sleep(400);

		const mirrored = /** @type {{ at: number, headers: Record<string, string> } | undefined} */ (
			stub.session.get(key(URL_B))
		);
		assert.ok(mirrored, '每个 URL 自己一条镜像，而不是整张快照');
		assert.equal(mirrored.headers.Cookie, 'sid=mirror');
	});

	it('内存里没有的条目从镜像里读回来', async () => {
		// 内存映射只属于当前这次后台进程；进程被回收后新进程只能靠镜像。
		stub.session.set(key(URL_C), {
			at: Date.now(),
			headers: { Cookie: 'sid=restored' }
		});

		const headers = await getCachedHeaders(URL_C);

		assert.equal(headers?.Cookie, 'sid=restored');
	});

	it('过期的镜像条目不再使用', async () => {
		const url = 'https://example.com/stale.zip';
		stub.session.set(key(url), {
			at: Date.now() - HEADER_CACHE_TTL - 1000,
			headers: { Cookie: 'sid=stale' }
		});

		assert.equal(await getCachedHeaders(url), undefined);
	});

	it('超过上限时丢掉最旧的条目，镜像里也不留', async () => {
		for (let n = 0; n <= HEADER_CACHE_LIMIT; n += 1) {
			stub.emitRequestHeaders({
				url: `https://example.com/bulk/${n}.zip`,
				requestHeaders: [{ name: 'Cookie', value: `sid=${n}` }]
			});
		}

		await sleep(400);

		assert.equal(await getCachedHeaders('https://example.com/bulk/0.zip'), undefined);
		assert.equal(stub.session.has(key('https://example.com/bulk/0.zip')), false);
		assert.ok(await getCachedHeaders(`https://example.com/bulk/${HEADER_CACHE_LIMIT}.zip`));
	});
});
