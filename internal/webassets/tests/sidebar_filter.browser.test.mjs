// Web 侧边栏「状态筛选 + 分组筛选」独立组合过滤的端到端测试。
// 用无依赖的 Node + Chrome headless（CDP 协议）加载真实 index.html 与 app.js，
// 仅把 api.js 换成内存数据桩，模拟真实鼠标点击侧边栏按钮并断言高亮与行数。
//
// 运行方式：node --test internal/webassets/tests/sidebar_filter.browser.test.mjs
// 需要环境里有 google-chrome（或 CHROME_BIN 指定的 Chrome 可执行文件）。

import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import net from 'node:net';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, '..', '..', '..');
const DIST = path.join(ROOT, 'internal', 'webassets', 'dist');
const LOCALES = path.join(ROOT, 'locales');
const CHROME_BIN = process.env.CHROME_BIN || 'google-chrome';

const TASKS = [
  { id: 'w-paused', url: 'https://example.com/wp', save_path: '/tmp/wp', status: 'Paused', group: 'Work', size: 100, downloaded: 10, priority: 0 },
  { id: 'w-dl', url: 'https://example.com/wd', save_path: '/tmp/wd', status: 'Downloading', group: 'Work', size: 100, downloaded: 50, priority: 0 },
  { id: 'm-paused', url: 'https://example.com/mp', save_path: '/tmp/mp', status: 'Paused', group: 'Movies', size: 100, downloaded: 10, priority: 0 },
  { id: 'u-paused', url: 'https://example.com/up', save_path: '/tmp/up', status: 'Paused', group: '', size: 100, downloaded: 10, priority: 0 },
];

// /js/api.js 的替身：直接返回固定任务集，事件流保持挂起不关闭。
const API_STUB = `
const API = {
  onUnauthorized: () => {},
  loadToken: () => 'test-token',
  storeToken: () => {},
  me: async () => ({ username: 'tester' }),
  authMethods: async () => [],
  oauthProbe: async () => false,
  call: async (method) => {
    if (method === 'list') return { tasks: ${JSON.stringify(TASKS)} };
    if (method === 'get_settings') return {};
    if (method === 'is_preparing') return { preparing: false };
    return {};
  },
  diskInfo: async () => ({ unset: true }),
  openStream: (onMessage, signal, onOpen) => new Promise(() => {
    if (onOpen) onOpen();
  }),
};
`;

let server;
let chrome;
let cdp;
let profileDir;

function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.on('error', reject);
    s.listen(0, '127.0.0.1', () => {
      const p = s.address().port;
      s.close(() => resolve(p));
    });
  });
}

class CDPClient {
  constructor(wsUrl) {
    this.seq = 0;
    this.pending = new Map();
    this.ws = new WebSocket(wsUrl);
    this.ready = new Promise((resolve, reject) => {
      this.ws.addEventListener('open', resolve, { once: true });
      this.ws.addEventListener('error', reject, { once: true });
    });
    this.ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(typeof ev.data === 'string' ? ev.data : Buffer.from(ev.data).toString());
      if (msg.id && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        if (msg.error) reject(new Error(JSON.stringify(msg.error)));
        else resolve(msg.result);
      }
    });
  }

  send(method, params = {}) {
    const id = ++this.seq;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  async eval(expression) {
    const res = await this.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (res.exceptionDetails) {
      throw new Error('页面脚本异常: ' + JSON.stringify(res.exceptionDetails).slice(0, 600));
    }
    return res.result ? res.result.value : undefined;
  }

  close() { this.ws.close(); }
}

test.before(async () => {
  server = http.createServer((req, res) => {
    const u = decodeURIComponent(req.url.split('?')[0]);
    if (u === '/' || u === '/index.html') {
      res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
      fs.createReadStream(path.join(DIST, 'index.html')).pipe(res);
      return;
    }
    if (u === '/js/api.js') {
      res.writeHead(200, { 'content-type': 'text/javascript; charset=utf-8' });
      res.end(API_STUB);
      return;
    }
    const file = u.startsWith('/locales/')
      ? path.join(LOCALES, u.slice('/locales/'.length))
      : path.join(DIST, u);
    if (!file.startsWith(DIST) && !file.startsWith(LOCALES)) {
      res.writeHead(403); res.end(); return;
    }
    if (!fs.existsSync(file) || !fs.statSync(file).isFile()) {
      res.writeHead(404); res.end(); return;
    }
    const ext = path.extname(file);
    const type = ext === '.html' ? 'text/html; charset=utf-8'
      : ext === '.css' ? 'text/css; charset=utf-8'
        : ext === '.json' ? 'application/json; charset=utf-8'
          : ext === '.svg' ? 'image/svg+xml' : 'text/javascript; charset=utf-8';
    res.writeHead(200, { 'content-type': type });
    fs.createReadStream(file).pipe(res);
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));

  const debugPort = await freePort();
  profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'lgdm-side-test-'));
  chrome = spawn(CHROME_BIN, [
    '--headless=new', '--no-sandbox', '--disable-gpu', '--disable-dev-shm-usage',
    '--no-first-run', '--no-default-browser-check', '--window-size=1280,900',
    `--remote-debugging-port=${debugPort}`, `--user-data-dir=${profileDir}`,
    'about:blank',
  ], { stdio: 'ignore', detached: true });

  let wsUrl = null;
  for (let i = 0; i < 80; i++) {
    try {
      const list = await (await fetch(`http://127.0.0.1:${debugPort}/json/list`)).json();
      const page = list.find((t) => t.type === 'page');
      if (page) { wsUrl = page.webSocketDebuggerUrl; break; }
    } catch { /* Chrome 尚未就绪 */ }
    await new Promise((r) => setTimeout(r, 100));
  }
  assert.ok(wsUrl, '未能在限定时间内连上 Chrome DevTools');
  cdp = new CDPClient(wsUrl);
  await cdp.ready;
  await cdp.send('Page.enable');
  await cdp.send('Runtime.enable');
  await cdp.send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  await cdp.send('Page.navigate', { url: `http://127.0.0.1:${server.address().port}/index.html` });
  for (let i = 0; i < 80; i++) {
    const ready = await cdp.eval(`typeof App !== 'undefined' && document.querySelectorAll('#filter-list .side-item').length > 0`);
    if (ready) break;
    await new Promise((r) => setTimeout(r, 100));
  }
  // 固定为简体中文断言界面文案，清掉默认 localStorage 主题/语言干扰。
  await cdp.eval(`localStorage.clear(); localStorage.setItem('lgdm.lang', 'zh-Hans'); App.setLanguage('zh-Hans')`);
  for (let i = 0; i < 50; i++) {
    const n = await cdp.eval(`document.querySelectorAll('#task-body tr').length`);
    if (n === TASKS.length) break;
    await new Promise((r) => setTimeout(r, 50));
  }
});

test.after(async () => {
  if (cdp) cdp.close();
  if (chrome && chrome.pid) {
    try { process.kill(-chrome.pid, 'SIGKILL'); } catch { try { chrome.kill('SIGKILL'); } catch { /* 已退出 */ } }
  }
  if (server) server.close();
  if (profileDir) {
    try { fs.rmSync(profileDir, { recursive: true, force: true }); } catch { /* 忽略清理失败 */ }
  }
});

async function clickSidebarButton(listSelector, labelText, occurrence = 0) {
  const point = await cdp.eval(`(() => {
    const list = document.querySelector(${JSON.stringify(listSelector)});
    const matches = Array.from(list.querySelectorAll('.side-item')).filter((b) => {
      const first = b.querySelector('span');
      return first && first.textContent === ${JSON.stringify(labelText)};
    });
    const btn = matches[${occurrence}];
    if (!btn) return null;
    btn.scrollIntoView({ block: 'center' });
    const r = btn.getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  assert.ok(point, `未找到侧边栏按钮 ${listSelector} ${labelText}`);
  for (const type of ['mouseMoved', 'mousePressed', 'mouseReleased']) {
    await cdp.send('Input.dispatchMouseEvent', {
      type, x: point.x, y: point.y, button: 'left', clickCount: type === 'mouseMoved' ? 0 : 1,
    });
  }
  await new Promise((r) => setTimeout(r, 30));
}

async function snapshot() {
  return cdp.eval(`(() => {
    const activeIn = (sel) => Array.from(document.querySelectorAll(sel + ' .side-item.active')).map((b) => b.querySelector('span').textContent);
    const labels = {};
    for (const langKey of ['mainFilterAll', 'mainFilterPaused', 'mainFilterDownloading', 'mainFilterUngrouped']) {
      labels[langKey] = I18n.t(langKey);
    }
    return {
      activeStatus: activeIn('#filter-list'),
      activeGroups: activeIn('#group-list'),
      rowTexts: Array.from(document.querySelectorAll('#task-body tr')).map((tr) => tr.textContent),
      emptyHidden: document.getElementById('empty-state').hidden,
    };
  })()`);
}

test('Web 侧边栏：状态与分组可独立叠加筛选并同时高亮，互不重置', async () => {
  const labels = await cdp.eval(`({ all: I18n.t('mainFilterAll'), paused: I18n.t('mainFilterPaused'), dl: I18n.t('mainFilterDownloading'), ungrouped: I18n.t('mainFilterUngrouped') })`);

  // 初始：状态区与分组区各有一个「全部」高亮，共 4 行。
  let s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.all]);
  assert.deepEqual(s.activeGroups, [labels.all]);
  assert.equal(s.rowTexts.length, 4);

  // 1. 点分组 Work：状态「全部」保持高亮，列表变 2 行。
  await clickSidebarButton('#group-list', 'Work');
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.all], '点分组后状态区高亮不应被清除');
  assert.deepEqual(s.activeGroups, ['Work']);
  assert.equal(s.rowTexts.length, 2);

  // 2. 点状态「已暂停」：分组 Work 保持高亮，列表只剩 w-paused 1 行。
  await clickSidebarButton('#filter-list', labels.paused);
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.paused]);
  assert.deepEqual(s.activeGroups, ['Work'], '点状态后分组高亮不应被清除');
  assert.equal(s.rowTexts.length, 1);
  assert.ok(s.rowTexts[0].includes('wp'));

  // 3. 改点状态「下载中」与 Work 组合：无交集，出现筛选空状态提示，高亮仍各自保留。
  await clickSidebarButton('#filter-list', labels.dl);
  await clickSidebarButton('#group-list', 'Movies');
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.dl]);
  assert.deepEqual(s.activeGroups, ['Movies']);
  assert.equal(s.rowTexts.length, 0);
  assert.equal(s.emptyHidden, false, '组合无命中时应显示筛选空状态而非全部无任务');

  // 4. 切回「已暂停」+ Movies：命中 m-paused 1 行（跨组切分组不动状态）。
  await clickSidebarButton('#filter-list', labels.paused);
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.paused]);
  assert.deepEqual(s.activeGroups, ['Movies']);
  assert.equal(s.rowTexts.length, 1);
  assert.ok(s.rowTexts[0].includes('mp'));

  // 5. 点分组区「全部」：只取消分组过滤，状态仍为「已暂停」（3 行）。
  await clickSidebarButton('#group-list', labels.all);
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.paused], '点分组区全部不应重置状态筛选');
  assert.deepEqual(s.activeGroups, [labels.all]);
  assert.equal(s.rowTexts.length, 3);

  // 6. 未分组 + 已暂停：只命中 u-paused。
  await clickSidebarButton('#group-list', labels.ungrouped);
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.paused]);
  assert.deepEqual(s.activeGroups, [labels.ungrouped]);
  assert.equal(s.rowTexts.length, 1);
  assert.ok(s.rowTexts[0].includes('up'));

  // 7. 点状态区「全部」：只取消状态过滤，未分组仍生效（未分组共 1 条）。
  await clickSidebarButton('#filter-list', labels.all);
  s = await snapshot();
  assert.deepEqual(s.activeStatus, [labels.all]);
  assert.deepEqual(s.activeGroups, [labels.ungrouped]);
  assert.equal(s.rowTexts.length, 1);
});
