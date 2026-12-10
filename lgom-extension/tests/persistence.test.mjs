import assert from 'node:assert/strict';
import { beforeEach, describe, it } from 'node:test';

import { createBrowserStub } from './helpers/browser-stub.mjs';

// platform-api.js 在 import 时求值 globalThis.browser || globalThis.chrome，
// 所以桩要先装好再动态 import 被它读 API 的模块。
const stub = createBrowserStub({ platform: 'chrome' });
globalThis.chrome = stub.api;

const { appendRecent, clearRecent, getRecent } = await import('../src/lib/recent.js');
const { getConfig, setConfig } = await import('../src/lib/storage.js');

beforeEach(() => stub.reset());

/**
 * @param {number} n
 * @returns {import('../src/lib/types.js').RecentDownload}
 */
function entry(n) {
	return {
		url: `https://example.com/${n}.zip`,
		name: `${n}.zip`,
		ok: true,
		reason: 'forwarded-port',
		timestamp: n
	};
}

describe('最近拦截日志', () => {
	it('同时追加的几条记录都留得下来', async () => {
		// 一次页面加载里并发下载多个文件时，每个 onCreated 都做一次
		// 「读列表 → 插到最前 → 写回」。不排队的话三次读都读到空列表，
		// 最后一次写覆盖前两次，只剩一条。
		await Promise.all([1, 2, 3].map((n) => appendRecent(entry(n))));

		const list = await getRecent();

		assert.deepEqual(
			list.map((item) => item.url),
			['https://example.com/3.zip', 'https://example.com/2.zip', 'https://example.com/1.zip']
		);
	});

	it('日志最多保留 50 条，新的在前', async () => {
		for (let n = 1; n <= 60; n += 1) await appendRecent(entry(n));

		const list = await getRecent();

		assert.equal(list.length, 50);
		assert.equal(list[0]?.timestamp, 60);
		assert.equal(list.at(-1)?.timestamp, 11);
	});

	it('清除之后读回空列表', async () => {
		await appendRecent(entry(1));
		await clearRecent();

		assert.deepEqual(await getRecent(), []);
	});
});

describe('拦截配置', () => {
	it('同时保存的两个字段都生效', async () => {
		// 弹窗的开关和选项页的规则各写一次，两边都是「读整份 → 改一个字段 →
		// 写回」，不排队时后写的会把先写的改回来。
		await Promise.all([setConfig({ enabled: false }), setConfig({ mode: 'whitelist' })]);

		const config = await getConfig();

		assert.equal(config.enabled, false);
		assert.equal(config.mode, 'whitelist');
	});

	it('部分更新保留其余字段', async () => {
		await setConfig({ maxUrlLength: 3000 });

		const config = await getConfig();

		assert.equal(config.maxUrlLength, 3000);
		assert.equal(config.enabled, true);
		assert.deepEqual(config.patterns, []);
	});

	it('没存过配置时返回默认值', async () => {
		const config = await getConfig();

		assert.equal(config.enabled, true);
		assert.equal(config.mode, 'all');
		assert.deepEqual(config.patterns, []);
		assert.equal(config.maxUrlLength, 2000);
	});
});
