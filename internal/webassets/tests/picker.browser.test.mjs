// Web 时间/日期选择器真实浏览器测试（Chrome headless + CDP，无第三方 npm 依赖）。
//
// 运行方式（需本机有 google-chrome 与 Node 22+）：
//   node --test internal/webassets/tests/picker.browser.test.mjs
//
// 测试页通过本地临时 HTTP 服务托管真实的 dist/ 脚本与共享 locales/*.json，
// 覆盖：月历计算、createDateTime 组件交互（弹层挂 <dialog> 内、Esc 只关弹层不关
// 对话框、外部点击关闭）、UI.buildField 的 datetime 类型、TaskDialog 新建/编辑
// 端到端提交流程，以及 createHour 在时段限速中的整点选择行为。

import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import net from 'node:net';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(__dirname, '..', '..', '..');
const DIST = path.join(ROOT, 'internal', 'webassets', 'dist');
const LOCALES = path.join(ROOT, 'locales');

const TEST_HTML = `<!doctype html>
<html lang="zh-Hans">
<head><meta charset="utf-8"><link rel="stylesheet" href="/app.css"><title>picker test</title></head>
<body>
<div id="page-host"></div>
<div id="view-app"></div>
<section id="view-settings" hidden>
  <nav class="settings-tabs" id="settings-tabs"></nav>
  <div class="settings-panes" id="settings-panes"></div>
</section>
<button type="button" id="outside-btn">outside</button>
<dialog id="dlg-task" class="dlg">
  <form method="dialog" class="dlg-form" id="task-form">
    <h2 class="dlg-title" id="task-dlg-title"></h2>
    <div class="dlg-body" id="task-fields"></div>
    <footer class="dlg-foot">
      <button class="btn" value="cancel" type="submit">cancel</button>
    </footer>
  </form>
</dialog>
<script src="/js/i18n.js"></script>
<script src="/js/ui.js"></script>
<script src="/js/picker.js"></script>
<script src="/js/dialogs.js"></script>
<script src="/js/settings.js"></script>
<script>
  var App = {
    getSettings: () => ({ default_save_dir: '/tmp' }),
    onTaskChanged: () => {},
    onSettingsChanged: () => {},
  };
  window.__apiCalls = [];
  window.__mockSettings = { bandwidth_schedule: '[{"start_hour":22,"end_hour":24,"limit_kib":128}]' };
  var API = {
    call: async (method, payload) => {
      window.__apiCalls.push({ method, payload });
      if (method === 'get_settings') return JSON.parse(JSON.stringify(window.__mockSettings));
      if (method === 'probe') return { protocol: 'https', size: 1024 };
      if (method === 'add') return { id: 'task-1' };
      return {};
    },
    uploadTorrent: async () => ({ path: '' }),
  };
</script>
</body>
</html>`;

function startStaticServer() {
  const types = { '.js': 'text/javascript; charset=utf-8', '.css': 'text/css; charset=utf-8', '.html': 'text/html; charset=utf-8', '.json': 'application/json; charset=utf-8' };
  const server = http.createServer((req, res) => {
    const urlPath = decodeURIComponent((req.url || '/').split('?')[0]);
    if (urlPath === '/__picker_test.html') {
      res.writeHead(200, { 'Content-Type': types['.html'] });
      res.end(TEST_HTML);
      return;
    }
    let filePath = null;
    if (urlPath.startsWith('/locales/')) {
      filePath = path.join(LOCALES, path.basename(urlPath));
    } else {
      filePath = path.join(DIST, urlPath);
    }
    if (!filePath || !filePath.startsWith(ROOT) || !fs.existsSync(filePath) || !fs.statSync(filePath).isFile()) {
      res.writeHead(404);
      res.end('not found');
      return;
    }
    res.writeHead(200, { 'Content-Type': types[path.extname(filePath)] || 'application/octet-stream' });
    fs.createReadStream(filePath).pipe(res);
  });
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => resolve({ server, port: server.address().port }));
  });
}

async function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const port = srv.address().port;
      srv.close(() => resolve(port));
    });
  });
}

async function launchChrome(port, profileDir) {
  const proc = spawn('google-chrome', [
    '--headless=new', '--no-sandbox', '--disable-gpu', '--disable-dev-shm-usage',
    '--no-first-run', '--no-default-browser-check', '--disable-background-networking',
    '--window-size=1280,900', `--remote-debugging-port=${port}`, `--user-data-dir=${profileDir}`,
    'about:blank',
  ], { stdio: 'ignore' });

  const deadline = Date.now() + 15000;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(`http://127.0.0.1:${port}/json/list`);
      const list = await res.json();
      const page = list.find((t) => t.type === 'page');
      if (page && page.webSocketDebuggerUrl) return { proc, wsUrl: page.webSocketDebuggerUrl };
    } catch (e) { /* Chrome 尚未监听端口 */ }
    await new Promise((r) => setTimeout(r, 120));
  }
  proc.kill('SIGKILL');
  throw new Error('Chrome DevTools 端口未就绪');
}

class CDP {
  constructor(ws) {
    this.ws = ws;
    this.seq = 0;
    this.pending = new Map();
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(typeof ev.data === 'string' ? ev.data : String(ev.data));
      if (msg.id && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        if (msg.error) reject(new Error(JSON.stringify(msg.error)));
        else resolve(msg.result);
      }
    });
  }

  static connect(url) {
    return new Promise((resolve, reject) => {
      const ws = new WebSocket(url);
      ws.addEventListener('open', () => resolve(new CDP(ws)));
      ws.addEventListener('error', (e) => reject(new Error('WebSocket 连接失败: ' + String(e.message || e))));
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
    const r = await this.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (r.exceptionDetails) {
      throw new Error('页面脚本异常: ' + JSON.stringify(r.exceptionDetails).slice(0, 600));
    }
    return r.result.value;
  }

  close() { this.ws.close(); }
}

let server;
let chrome;
let cdp;
let profileDir;

test.before(async () => {
  ({ server } = await startStaticServer());
  // 重新拿端口以拿到真实监听地址（startStaticServer 返回的对象里已含 server）。
  const httpPort = server.address().port;
  const cdpPort = await freePort();
  profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'lgdm-picker-test-'));
  chrome = await launchChrome(cdpPort, profileDir);
  cdp = await CDP.connect(chrome.wsUrl);
  await cdp.send('Page.enable');
  await cdp.send('Page.navigate', { url: `http://127.0.0.1:${httpPort}/__picker_test.html` });
  // 等 Picker 就绪并加载中文语言包。
  const deadline = Date.now() + 10000;
  while (Date.now() < deadline) {
    try {
      if (await cdp.eval('typeof Picker !== "undefined" && typeof TaskDialog !== "undefined" && typeof SettingsPage !== "undefined"')) break;
    } catch (e) { /* 页面导航中 */ }
    await new Promise((r) => setTimeout(r, 100));
  }
  await cdp.eval("I18n.setLang('zh-Hans')");
});

test.after(async () => {
  try { if (cdp) await cdp.send('Browser.close'); } catch (e) { /* 已退出 */ }
  if (cdp) cdp.close();
  if (chrome && chrome.proc) {
    await Promise.race([
      new Promise((r) => chrome.proc.once('exit', r)),
      new Promise((r) => setTimeout(r, 2000)),
    ]);
    if (chrome.proc.exitCode === null) chrome.proc.kill('SIGKILL');
  }
  if (server) server.close();
  if (profileDir) {
    try {
      fs.rmSync(profileDir, { recursive: true, force: true, maxRetries: 3, retryDelay: 100 });
    } catch (e) { /* /tmp 下临时目录留给系统清理 */ }
  }
});

async function resetPage() {
  await cdp.eval(`(() => {
    Picker.closeOpenPop();
    const d = document.getElementById('dlg-task');
    if (d.open) d.close();
    document.getElementById('view-app').hidden = false;
    document.getElementById('view-settings').hidden = true;
    document.getElementById('page-host').innerHTML = '';
    return true;
  })()`);
}

async function pressEscape() {
  await cdp.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
  await cdp.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
}

// clickSelector 通过 CDP 派发真实鼠标按下/抬起事件（含 pointerdown/up/click 全链路，
// 并按浏览器真实命中测试分发），比 JS 合成 .click() 更接近用户点击。
async function clickSelector(selector) {
  const pt = await cdp.eval(`(() => {
    const el = document.querySelector(${JSON.stringify(selector)});
    if (!el) throw new Error('元素不存在: ' + ${JSON.stringify(selector)});
    el.scrollIntoView({ block: 'center' });
    const r = el.getBoundingClientRect();
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 };
  })()`);
  await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: pt.x, y: pt.y });
  await cdp.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: pt.x, y: pt.y, button: 'left', clickCount: 1 });
  await cdp.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: pt.x, y: pt.y, button: 'left', clickCount: 1 });
  return pt;
}

test('月历纯函数：本地时间解析严格拒绝越界日期，月历格子周一开头', async () => {
  await resetPage();
  const r = await cdp.eval(`(() => {
    const ok = Picker.formatLocalDateTime(Picker.parseLocalDateTime('2026-12-26 09:05'));
    return {
      ok,
      feb30: Picker.parseLocalDateTime('2026-02-30 10:00'),
      h24: Picker.parseLocalDateTime('2026-12-26 24:00'),
      empty: Picker.parseLocalDateTime(''),
      cells: Picker.monthCells(2026, 11, new Date(2026, 11, 25)),
    };
  })()`);
  assert.equal(r.ok, '2026-12-26 09:05');
  assert.equal(r.feb30, null);
  assert.equal(r.h24, null);
  assert.equal(r.empty, null);
  assert.equal(r.cells.length, 42);
  assert.deepEqual([r.cells[0].year, r.cells[0].month, r.cells[0].day, r.cells[0].inMonth], [2026, 10, 30, false]);
  assert.equal(r.cells.filter((c) => c.isToday).length, 1);
  assert.equal(r.cells.filter((c) => c.isToday)[0].day, 25);
});

test('createDateTime：启用开关、日历选日、时刻选择、Esc 只关弹层', async () => {
  await resetPage();
  // 挂载到 <dialog> 中并 showModal，模拟真实任务对话框。
  await cdp.eval(`(() => {
    window.__picker = Picker.createDateTime({ value: '' });
    window.__inputEvents = 0;
    window.__picker.input.addEventListener('input', () => { window.__inputEvents++; });
    document.getElementById('task-fields').appendChild(window.__picker.el);
    document.getElementById('dlg-task').showModal();
  })()`);

  const initial = await cdp.eval(`({
    value: window.__picker.getValue(),
    check: document.querySelector('#dlg-task .picker-check').checked,
    disabled: document.querySelector('#dlg-task .picker-date-btn').disabled,
  })`);
  assert.deepEqual(initial, { value: '', check: false, disabled: true });

  // 勾选「启用」。
  await cdp.eval(`document.querySelector('#dlg-task .picker-check').click()`);
  const afterEnable = await cdp.eval(`({
    value: window.__picker.getValue(),
    disabled: document.querySelector('#dlg-task .picker-date-btn').disabled,
    events: window.__inputEvents,
  })`);
  assert.match(afterEnable.value, /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}$/);
  assert.equal(afterEnable.disabled, false);
  assert.equal(afterEnable.events, 1);

  // 打开日期弹窗（必须在 <dialog> 内部、月历 42 格），切到下月选 15 号。
  await cdp.eval(`document.querySelector('#dlg-task .picker-date-btn').click()`);
  const calState = await cdp.eval(`(() => {
    const pop = document.querySelector('.picker-pop');
    const dlg = document.getElementById('dlg-task');
    const inDialog = dlg.contains(pop); // 选日期后弹层会移除，须在点击前判断归属
    const days = pop.querySelectorAll('.picker-day');
    pop.querySelectorAll('.picker-nav')[1].click();
    const titleAfter = pop.querySelector('.picker-cal-title').textContent;
    let target = Array.from(pop.querySelectorAll('.picker-day')).find((n) => !n.classList.contains('muted') && n.textContent === '15');
    target.click();
    return {
      inDialog,
      count: days.length,
      titleAfter,
      pickedDate: target.dataset.date,
      popClosed: !document.querySelector('.picker-pop'),
    };
  })()`);
  assert.equal(calState.inDialog, true);
  assert.equal(calState.count, 42);
  assert.ok(calState.titleAfter.length > 0);
  assert.equal(calState.popClosed, true);
  const afterDate = await cdp.eval(`window.__picker.getValue()`);
  assert.equal(afterDate.slice(0, 10), calState.pickedDate);

  // 打开时间弹窗：点小时 18、分钟 45（弹层保持打开便于连续调整），再点 OK 关闭。
  await cdp.eval(`document.querySelector('#dlg-task .picker-time-btn').click()`);
  const afterTime = await cdp.eval(`(() => {
    const pop = document.querySelector('.picker-time-pop');
    const cols = pop.querySelectorAll('.picker-list');
    cols[0].querySelector('[data-val="18"]').click();
    cols[1].querySelector('[data-val="45"]').click();
    const whileOpen = window.__picker.getValue();
    const popStillOpen = !!document.querySelector('.picker-time-pop');
    pop.querySelector('.picker-foot-btn').click();
    return { whileOpen, popStillOpen, closedAfterOk: !document.querySelector('.picker-pop') };
  })()`);
  assert.equal(afterTime.whileOpen, calState.pickedDate + ' 18:45');
  assert.equal(afterTime.popStillOpen, true);
  assert.equal(afterTime.closedAfterOk, true);

  // 再次打开时间弹层，发送真实 Esc：弹层关闭，外层 <dialog> 仍开着。
  await cdp.eval(`document.querySelector('#dlg-task .picker-time-btn').click()`);
  assert.equal(await cdp.eval(`!!document.querySelector('.picker-pop')`), true);
  await pressEscape();
  const afterEsc = await cdp.eval(`({
    pop: !!document.querySelector('.picker-pop'),
    dialogOpen: document.getElementById('dlg-task').open,
  })`);
  assert.deepEqual(afterEsc, { pop: false, dialogOpen: true });

  // 再次打开日期弹层，真实鼠标点击弹层外的标题文本（触发 pointerdown 外部关闭）。
  await clickSelector('#dlg-task .picker-date-btn');
  await clickSelector('#task-dlg-title');
  assert.equal(await cdp.eval(`!!document.querySelector('.picker-pop')`), false);

  await resetPage();
});

test('TaskDialog 新建：选择器替代文本框、主按钮文案联动、提交 RFC3339 且不立即启动', async () => {
  await resetPage();
  const result = await cdp.eval(`(async () => {
    const openPromise = TaskDialog.open('add', null, null);
    document.querySelector('[data-key="url"]').value = 'https://example.com/a.bin';
    document.querySelector('input[data-key="save_path"]').value = '/tmp/a.bin';

    const hasTextTimeInput = !!document.querySelector('input[type="text"][data-key="scheduled_start_at"]');
    const hasPicker = !!document.querySelector('#dlg-task .picker-dt');

    // 先勾选「立即开始下载」，主按钮应为开始下载文案；再启用定时开始，应变为仅添加。
    document.querySelector('input[data-key="start_now"]').click();
    const labelStartNow = document.querySelector('#dlg-task button[value="add"]').textContent;
    document.querySelector('input[data-key="scheduled_start_at"]').closest('.picker-dt').querySelector('.picker-check').click();
    const labelAfterEnable = document.querySelector('#dlg-task button[value="add"]').textContent;

    // 通过日期弹窗选下个月 15 号（确保晚于当前时间），时间弹窗设 12:30。
    document.querySelector('input[data-key="scheduled_start_at"]').closest('.picker-dt').querySelector('.picker-date-btn').click();
    document.querySelector('.picker-pop .picker-nav:last-child').click();
    document.querySelector('.picker-pop .picker-day:not(.muted)').click(); // 下月 1 号
    document.querySelector('input[data-key="scheduled_start_at"]').closest('.picker-dt').querySelector('.picker-time-btn').click();
    document.querySelectorAll('.picker-time-pop .picker-list')[0].querySelector('[data-val="12"]').click();
    document.querySelectorAll('.picker-time-pop .picker-list')[1].querySelector('[data-val="30"]').click();
    document.querySelector('.picker-time-pop .picker-foot-btn').click();

    const chosen = document.querySelector('input[data-key="scheduled_start_at"]').value;
    window.__apiCalls.length = 0;
    document.querySelector('#dlg-task button[value="add"]').click();
    await openPromise;
    const addCall = window.__apiCalls.find((c) => c.method === 'add');
    const started = window.__apiCalls.some((c) => c.method === 'start');
    return {
      hasTextTimeInput, hasPicker, labelStartNow, labelAfterEnable,
      wantStart: I18n.t('addTaskStart'), wantAddOnly: I18n.t('addTaskAddOnly'),
      chosen,
      payloadStart: addCall && addCall.payload.scheduled_start_at,
      hasStop: !!(addCall && addCall.payload.scheduled_stop_at),
      started,
    };
  })()`);

  assert.equal(result.hasTextTimeInput, false);
  assert.equal(result.hasPicker, true);
  assert.equal(result.labelStartNow, result.wantStart);
  assert.equal(result.labelAfterEnable, result.wantAddOnly);
  assert.match(result.chosen, /^\d{4}-\d{2}-\d{2} 12:30$/);
  assert.match(result.payloadStart, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/);
  const localStr = await cdp.eval(`UI.fmtLocalInput('${result.payloadStart}')`);
  assert.equal(localStr, result.chosen);
  assert.equal(result.hasStop, false);
  assert.equal(result.started, false);
});

test('TaskDialog 编辑：已有定时回填选择器，取消启用后提交不带定时字段（后端零值清空）', async () => {
  await resetPage();
  const r = await cdp.eval(`(async () => {
    const future = new Date(Date.now() + 86400000);
    future.setSeconds(0, 0);
    const iso = future.toISOString();
    const expectedLocal = UI.fmtLocalInput(iso);
    const task = {
      id: 't-edit', url: 'https://example.com/b.bin', save_path: '/tmp/b.bin',
      status: 'Paused', protocol: 'https', chunk_count: 2, priority: 0,
      scheduled_start_at: iso, scheduled_stop_at: '',
    };
    const openPromise = TaskDialog.open('edit', task, null);
    const row = document.querySelector('input[data-key="scheduled_start_at"]').closest('.row');
    const dateShown = row.querySelector('.picker-date-text').textContent;
    const timeShown = row.querySelector('.picker-time-text').textContent;
    const checkBefore = row.querySelector('.picker-check').checked;

    // 取消勾选「启用」，提交编辑。
    row.querySelector('.picker-check').click();
    window.__apiCalls.length = 0;
    document.querySelector('#dlg-task button[value="edit"]').click();
    await openPromise;
    const editCall = window.__apiCalls.find((c) => c.method === 'edit_task');
    return {
      dateShown, timeShown, checkBefore, expectedLocal,
      hasStartKey: !!(editCall && Object.prototype.hasOwnProperty.call(editCall.payload, 'scheduled_start_at')),
    };
  })()`);

  assert.equal(r.checkBefore, true);
  assert.equal(r.dateShown + ' ' + r.timeShown, r.expectedLocal);
  assert.equal(r.hasStartKey, false);
});

test('TaskDialog 编辑：按任务状态动态禁用字段，运行中/做种中也能保存且不改状态', async () => {
  await resetPage();
  const inspect = (status, extra) => cdp.eval(`(async () => {
    const task = Object.assign({
      id: 't-${status}', url: 'https://example.com/a.bin', save_path: '/tmp/a.bin',
      status: ${JSON.stringify(status)}, protocol: 'https', chunk_count: 2, priority: 0,
    }, ${JSON.stringify(extra || {})});
    const openPromise = TaskDialog.open('edit', task, null);
    const pathEl = document.querySelector('input[data-key="save_path"]');
    const threadsEl = document.querySelector('input[data-key="chunk_count"]');
    const startCheck = document.querySelector('input[data-key="scheduled_start_at"]')
      .closest('.picker-dt').querySelector('.picker-check');
    const stopCheck = document.querySelector('input[data-key="scheduled_stop_at"]')
      .closest('.picker-dt').querySelector('.picker-check');
    const startRow = startCheck.closest('.row');
    const stopRow = stopCheck.closest('.row');
    const hint = (row) => {
      const el = row.querySelector('.edit-disabled-hint');
      return el ? el.textContent : '';
    };
    const result = {
      pathDisabled: pathEl.disabled,
      threadsDisabled: threadsEl.disabled,
      startDisabled: startCheck.disabled,
      stopDisabled: stopCheck.disabled,
      startHint: hint(startRow),
      stopHint: hint(stopRow),
      lockedHint: !!document.querySelector('#task-fields > .desc'),
    };
    if (${JSON.stringify(status)} === 'Downloading') {
      document.querySelector('input[data-key="group"]').value = 'Running';
      document.querySelector('input[data-key="upload_limit_kib"]').value = '64';
      window.__apiCalls.length = 0;
      document.querySelector('#dlg-task button[value="edit"]').click();
      await openPromise;
      const call = window.__apiCalls.find((c) => c.method === 'edit_task');
      result.payload = call ? call.payload : null;
      result.closed = !document.getElementById('dlg-task').open;
    } else {
      document.getElementById('dlg-task').close();
      await openPromise;
    }
    return result;
  })()`);

  const downloading = await inspect('Downloading', {});
  assert.equal(downloading.pathDisabled, true);
  assert.equal(downloading.threadsDisabled, true);
  assert.equal(downloading.startDisabled, true);
  assert.equal(downloading.stopDisabled, false);
  assert.ok(downloading.startHint.length > 0);
  assert.equal(downloading.lockedHint, true);
  assert.ok(downloading.payload);
  assert.equal(downloading.payload.id, 't-Downloading');
  assert.equal(downloading.payload.save_path, '/tmp/a.bin');
  assert.equal(downloading.payload.chunk_count, 2);
  assert.equal(downloading.payload.group, 'Running');
  assert.equal(downloading.payload.upload_limit_kib, 64);
  assert.equal(Object.prototype.hasOwnProperty.call(downloading.payload, 'status'), false);
  assert.equal(downloading.closed, true);

  const seeding = await inspect('Seeding', { downloaded: 100, chunk_progress: [100, 0] });
  assert.equal(seeding.pathDisabled, true);
  assert.equal(seeding.startDisabled, true);
  assert.equal(seeding.stopDisabled, false);

  const paused = await inspect('Paused', {});
  assert.equal(paused.pathDisabled, false);
  assert.equal(paused.startDisabled, false);
  assert.equal(paused.stopDisabled, false);
  assert.equal(paused.lockedHint, false);

  const pausedProgress = await inspect('Paused', { downloaded: 10, chunk_progress: [10, 0] });
  assert.equal(pausedProgress.pathDisabled, true);
  assert.equal(pausedProgress.threadsDisabled, true);

  const completed = await inspect('Completed', { downloaded: 100, chunk_progress: [100, 100] });
  assert.equal(completed.pathDisabled, true);
  assert.equal(completed.startDisabled, true);
  assert.equal(completed.stopDisabled, true);
  assert.ok(completed.stopHint.length > 0);

  await resetPage();
});

test('createHour：整点小时弹层选择即回调，end_hour=24 归一为 00:00', async () => {
  await resetPage();
  const r = await cdp.eval(`(() => {
    let picked = null;
    const p = Picker.createHour({ value: 8, label: 'Start', onChange: (h) => { picked = h; } });
    document.getElementById('page-host').appendChild(p.el);
    const btnTextBefore = p.el.querySelector('.picker-time-text').textContent;
    p.el.querySelector('button').click();
    const opts = document.querySelectorAll('.picker-pop .picker-opt');
    const count = opts.length;
    Array.from(opts).find((n) => n.dataset.val === '22').click();
    return {
      btnTextBefore, count, picked,
      afterText: p.el.querySelector('.picker-time-text').textContent,
      hidden: p.input.value,
      closed: !document.querySelector('.picker-pop'),
    };
  })()`);
  assert.equal(r.btnTextBefore, '08:00');
  assert.equal(r.count, 24);
  assert.equal(r.picked, 22);
  assert.equal(r.afterText, '22:00');
  assert.equal(r.hidden, '22');
  assert.equal(r.closed, true);
});

test('设置页时段限速：端到端使用整点选择器，end_hour=24 显示为 00:00，选小时自动持久化', async () => {
  await resetPage();
  await cdp.eval(`(() => {
    window.__mockSettings = { bandwidth_schedule: '[{"start_hour":22,"end_hour":24,"limit_kib":128}]' };
    window.__apiCalls.length = 0;
    SettingsPage.open();
  })()`);
  // 等设置加载完成后切到「限速」页签（时段表挂在 limit 页签的 pane 下）。
  for (let i = 0; i < 50; i++) {
    if (await cdp.eval(`document.querySelectorAll('#settings-tabs .tab-btn').length >= 3`)) break;
    await new Promise((r) => setTimeout(r, 50));
  }
  await cdp.eval(`document.querySelectorAll('#settings-tabs .tab-btn')[2].setAttribute('data-pick-test', 'limit')`);
  await clickSelector('#settings-tabs .tab-btn[data-pick-test="limit"]');
  const visibleSize = await cdp.eval(`(() => {
    const btn = document.querySelector('#bw-schedule-box .picker-hour-btn');
    const r = btn && btn.getBoundingClientRect();
    return r ? { w: r.width, h: r.height } : { w: 0, h: 0 };
  })()`);
  assert.ok(visibleSize.w > 0 && visibleSize.h > 0, `时段限速按钮应可见: ${JSON.stringify(visibleSize)}`);
  const before = await cdp.eval(`Array.from(document.querySelectorAll('#bw-schedule-box .picker-hour-btn .picker-time-text')).map((n) => n.textContent)`);
  assert.deepEqual(before, ['22:00', '00:00']);

  await clickSelector('#bw-schedule-box .sched-row .picker-hour-btn');
  const openOpts = await cdp.eval(`document.querySelectorAll('.picker-pop .picker-opt').length`);
  assert.equal(openOpts, 24);
  await clickSelector('.picker-pop .picker-opt[data-val="20"]');

  const after = await cdp.eval(`({
    text: document.querySelector('#bw-schedule-box .picker-hour-btn .picker-time-text').textContent,
    closed: !document.querySelector('.picker-pop'),
    saveCall: window.__apiCalls.find((c) => c.method === 'save_settings'),
  })`);
  assert.equal(after.text, '20:00');
  assert.equal(after.closed, true);
  assert.ok(after.saveCall, '应触发 save_settings 持久化');
  assert.deepEqual(JSON.parse(after.saveCall.payload.bandwidth_schedule), [{ start_hour: 20, end_hour: 0, limit_kib: 128 }]);

  // 清理设置页状态并恢复原 mock，避免影响其它测试。
  await resetPage();
  await cdp.eval(`window.__mockSettings = { bandwidth_schedule: '' }`);
});

test('6 种语言文案：5 个 webPicker 键与复用的「启用」键均可加载且非空', async () => {
  await resetPage();
  const r = await cdp.eval(`(async () => {
    const out = {};
    for (const lang of I18n.LANGS) {
      const ok = await I18n.setLang(lang);
      const keys = ['webPickerToday', 'webPickerPrevMonth', 'webPickerNextMonth', 'webPickerHours', 'webPickerMinutes', 'addTaskScheduleEnable'];
      const values = keys.map((k) => I18n.t(k));
      const p = Picker.createDateTime({ value: '' });
      const label = p.el.querySelector('.picker-enable span').textContent;
      out[lang] = { ok, values, label };
    }
    await I18n.setLang('zh-Hans');
    return out;
  })()`);
  for (const lang of ['zh-Hans', 'zh-Hant', 'en', 'ja', 'de', 'ru']) {
    const item = r[lang];
    assert.equal(item.ok, true, `${lang} 语言包加载失败`);
    item.values.forEach((v, idx) => {
      assert.ok(v && v.length > 0, `${lang} 第 ${idx} 个文案为空`);
    });
    assert.equal(item.label, item.values[5]);
  }
  assert.equal(r['en'].label, 'Enable');
  assert.equal(r['zh-Hans'].label, '启用');
});
