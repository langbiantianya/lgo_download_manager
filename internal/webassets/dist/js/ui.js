/* =====================================================================
   ui.js —— DOM 与格式化小工具
   ---------------------------------------------------------------------
   这一层只做两件事：造 DOM 元素、把契约里的数值变成人话。
   不含业务逻辑，也不直接碰业务 API。
   ===================================================================== */

const UI = (() => {
  'use strict';

  // el 造一个元素。props 里的键直接对应 DOM 属性或事件：
  //   class / text / title / type / value / checked / disabled / placeholder
  //   dataset / style / onClick 之类的 on* 事件
  // 刻意不提供 html 属性——任务名、URL 都来自服务端，拼 innerHTML 就是
  // 把注入点直接敞开。
  function el(tag, props, children) {
    const node = document.createElement(tag);
    if (props) {
      Object.keys(props).forEach((key) => {
        const value = props[key];
        if (value === undefined || value === null) return;
        if (key === 'class') node.className = value;
        else if (key === 'text') node.textContent = value;
        else if (key === 'dataset') Object.assign(node.dataset, value);
        else if (key === 'style') Object.assign(node.style, value);
        else if (key.indexOf('on') === 0 && typeof value === 'function') {
          node.addEventListener(key.slice(2).toLowerCase(), value);
        } else if (value === true) node.setAttribute(key, '');
        else if (value === false) node.setAttribute(key, '0');
        else node.setAttribute(key, value);
      });
    }
    append(node, children);
    return node;
  }

  function append(parent, children) {
    if (children === undefined || children === null) return;
    const list = Array.isArray(children) ? children : [children];
    list.forEach((child) => {
      if (child === undefined || child === null || child === false) return;
      parent.appendChild(typeof child === 'object' ? child : document.createTextNode(String(child)));
    });
  }

  function clear(node) {
    while (node && node.firstChild) node.removeChild(node.firstChild);
  }

  function $(id) { return document.getElementById(id); }

  // buildField 按规格造一行表单控件：标签 + 控件（+ 单位 + 说明）。
  // 任务对话框与设置页共用它，两边的字段写法因此完全一致。
  //
  // 规格字段：key / type(text|number|password|select|checkbox|textarea) /
  //           label / placeholder / unit / hint / options / min / max / step
  function buildField(spec, value) {
    let input;
    if (spec.type === 'checkbox') {
      input = el('input', { type: 'checkbox' });
      input.checked = !!value;
      const line = el('label', { class: 'checkline' }, [input, el('span', { text: I18n.t(spec.label) })]);
      return { row: el('div', { class: 'row' }, [el('div'), line]), input: input };
    }

    if (spec.type === 'select') {
      input = el('select');
      (spec.options || []).forEach((o) => {
        input.appendChild(el('option', { value: o.value, text: o.labelKey ? I18n.t(o.labelKey) : o.label }));
      });
      input.value = value === undefined || value === null ? '' : String(value);
    } else if (spec.type === 'textarea') {
      input = el('textarea');
      if (spec.placeholder) input.placeholder = I18n.t(spec.placeholder);
      input.value = value === undefined || value === null ? '' : String(value);
    } else {
      const type = spec.type === 'password' ? 'password' : (spec.type === 'number' ? 'number' : 'text');
      input = el('input', { type: type });
      if (spec.placeholder) input.placeholder = I18n.t(spec.placeholder);
      if (spec.min !== undefined) input.min = String(spec.min);
      if (spec.max !== undefined) input.max = String(spec.max);
      if (spec.step !== undefined) input.step = String(spec.step);
      input.value = value === undefined || value === null ? '' : String(value);
    }
    input.dataset.key = spec.key;

    const control = el('div', { class: 'control' }, [input]);
    if (spec.unit) control.appendChild(el('span', { class: 'unit', text: I18n.t(spec.unit) }));

    const row = el('div', { class: 'row' }, [el('label', { text: I18n.t(spec.label) }), control]);
    if (spec.hint) row.appendChild(el('div', { class: 'desc', text: I18n.t(spec.hint) }));
    return { row: row, input: input };
  }

  // ------------------------------------------------------------ 格式化

  // fmtBytes 与桌面端 internal/ui/format.go 的 formatBytes 保持一致：
  // 1024 进制，TB/GB 两位小数、MB/KB 一位小数。
  function fmtBytes(n) {
    const v = Number(n) || 0;
    if (v <= 0) return '0 B';
    const KB = 1024, MB = 1048576, GB = 1073741824, TB = 1099511627776;
    if (v >= TB) return (v / TB).toFixed(2) + ' TB';
    if (v >= GB) return (v / GB).toFixed(2) + ' GB';
    if (v >= MB) return (v / MB).toFixed(1) + ' MB';
    if (v >= KB) return (v / KB).toFixed(1) + ' KB';
    return v + ' B';
  }

  function fmtSpeed(bps) {
    const v = Number(bps) || 0;
    if (v <= 0) return '0 B/s';
    return fmtBytes(Math.trunc(v)) + '/s';
  }

  // fmtDuration 用语言包里的单位串拼时长，措辞与桌面端一致。
  function fmtDuration(seconds) {
    if (seconds === null || seconds === undefined || !isFinite(seconds) || seconds < 0) {
      return I18n.t('taskRowEtaUnknown');
    }
    const total = Math.round(seconds);
    if (total < 60) return I18n.t('timeSeconds', { n: total });
    const minutes = Math.floor(total / 60);
    if (minutes < 60) return I18n.t('timeMinutes', { n: minutes });
    const hours = Math.floor(minutes / 60);
    const rest = minutes % 60;
    if (hours < 24 && rest > 0) return I18n.t('timeHoursMinutes', { h: hours, m: rest });
    return I18n.t('timeHours', { n: hours });
  }

  // fmtDateTime 输出本地时间 "YYYY-MM-DD HH:MM:SS"，与桌面端
  // formatTime 的形状一致。Go 的零值时间显示为 "-"。
  function fmtDateTime(iso) {
    if (!iso) return '-';
    const d = new Date(iso);
    if (isNaN(d.getTime())) return '-';
    if (d.getFullYear() <= 1) return '-'; // Go 的零值时间
    const p = (x) => String(x).padStart(2, '0');
    return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) +
      ' ' + p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
  }

  // fmtLocalInput 把本地时间格式化成 "YYYY-MM-DD HH:MM"，
  // 供定时开始/暂停的输入框回填。
  function fmtLocalInput(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (isNaN(d.getTime()) || d.getFullYear() <= 1) return '';
    const p = (x) => String(x).padStart(2, '0');
    return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) +
      ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
  }

  // parseLocalInput 解析 "YYYY-MM-DD HH:MM"（本地时区）并转成 RFC3339
  // 的 UTC 字符串——契约里的 time.Time 走 JSON 就是这个形状。
  // 解析不出来返回 null。
  function parseLocalInput(raw) {
    const text = String(raw || '').trim();
    if (!text) return null;
    const m = text.match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})[T ](\d{1,2}):(\d{2})(?::(\d{2}))?$/);
    if (!m) return null;
    const d = new Date(
      Number(m[1]), Number(m[2]) - 1, Number(m[3]),
      Number(m[4]), Number(m[5]), Number(m[6] || 0)
    );
    if (isNaN(d.getTime())) return null;
    return d.toISOString().replace(/\.\d{3}Z$/, 'Z');
  }

  // baseName 取路径末段。服务端可能给 Windows 路径，所以两种分隔符都切。
  function baseName(path) {
    if (!path) return '';
    const parts = String(path).split(/[\\/]+/).filter(Boolean);
    return parts.length ? parts[parts.length - 1] : String(path);
  }

  function taskDisplayName(task) {
    if (!task) return '';
    if (task.save_path) return baseName(task.save_path);
    return task.url || '';
  }

  function taskProgress(task) {
    if (!task || !(task.total_size > 0)) return null;
    return Math.min(1, Math.max(0, task.downloaded / task.total_size));
  }

  // statusText 把契约里的状态取值映射成语言包里的文案。
  const STATUS_KEYS = {
    Pending: 'taskRowStatusPending',
    Downloading: 'taskRowStatusDownloading',
    Paused: 'taskRowStatusPaused',
    Seeding: 'taskRowStatusSeeding',
    Completed: 'taskRowStatusCompleted',
    Failed: 'taskRowStatusFailed',
    FileLost: 'taskRowStatusFilelost',
  };

  // isBTTask 与桌面端 isBittorrentTask 一致：协议显式为 BT 成立，协议
  // 非空且非 BT 直接否定，协议为空时按磁力链接 / .torrent 或 bt_file 兜底。
  function isBTTask(task) {
    if (!task) return false;
    if (task.protocol === 'BT') return true;
    if (task.protocol) return false;
    if (task.bt_file) return true;
    const url = String(task.url || '');
    return /^magnet:/i.test(url) || /\.torrent(\?|#|$)/i.test(url);
  }

  function statusText(status) {
    const key = STATUS_KEYS[status];
    return key ? I18n.t(key) : String(status || '');
  }

  function statusClass(status) {
    switch (status) {
      case 'Downloading': return 'downloading';
      case 'Pending': return 'pending';
      case 'Paused': return 'paused';
      case 'Seeding': return 'seeding';
      case 'Completed': return 'completed';
      case 'Failed': return 'failed';
      case 'FileLost': return 'filelost';
      default: return 'pending';
    }
  }

  const PRIORITY_KEYS = { 0: 'addTaskPriorityNormal', 1: 'addTaskPriorityHigh', 2: 'addTaskPriorityUrgent' };

  function priorityText(p) {
    const key = PRIORITY_KEYS[p];
    return key ? I18n.t(key) : String(p);
  }

  // ------------------------------------------------------------ 交互

  function toast(message, kind) {
    const host = $('toasts');
    if (!host) return;
    const node = el('div', { class: 'toast' + (kind ? ' ' + kind : ''), text: message });
    host.appendChild(node);
    setTimeout(() => {
      if (node.parentNode) node.parentNode.removeChild(node);
    }, kind === 'bad' ? 6000 : 3500);
  }

  // confirmDialog 弹一个确认框，返回被点按钮的 value；取消/ESC 返回 null。
  function confirmDialog(options) {
    const opts = options || {};
    const dlg = $('dlg-confirm');
    const title = $('confirm-title');
    const body = $('confirm-body');
    const foot = $('confirm-foot');
    if (!dlg) return Promise.resolve(null);

    title.textContent = opts.title || '';
    body.textContent = opts.message || '';
    clear(foot);

    const buttons = opts.buttons || [
      { value: 'ok', label: I18n.t('commonOk'), cls: 'primary' },
    ];

    return new Promise((resolve) => {
      let settled = false;
      const done = (value) => {
        if (settled) return;
        settled = true;
        resolve(value);
      };
      buttons.forEach((b) => {
        const btn = el('button', {
          type: 'button',
          class: 'btn' + (b.cls ? ' ' + b.cls : ''),
          text: b.label,
          onclick: () => {
            done(b.value);
            if (dlg.open) dlg.close();
          },
        });
        foot.appendChild(btn);
      });
      dlg.addEventListener('close', () => done(null), { once: true });
      dlg.showModal();
    });
  }

  // copyText 复制文本。navigator.clipboard 只在安全上下文里可用，
  // 局域网上的 http:// 访问不算安全上下文，因此保留 execCommand 兜底。
  async function copyText(text) {
    const value = String(text || '');
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(value);
        return true;
      }
    } catch (e) { /* 落到下面的兜底 */ }
    try {
      const area = document.createElement('textarea');
      area.value = value;
      area.setAttribute('readonly', '');
      area.style.position = 'fixed';
      area.style.opacity = '0';
      document.body.appendChild(area);
      area.select();
      const ok = document.execCommand('copy');
      document.body.removeChild(area);
      return ok;
    } catch (e) {
      return false;
    }
  }

  return {
    el, append, clear, $, buildField, fmtBytes, fmtSpeed, fmtDuration, fmtDateTime, fmtLocalInput,
    parseLocalInput, baseName, taskDisplayName, taskProgress, isBTTask, statusText, statusClass,
    priorityText, toast, confirmDialog, copyText,
  };
})();
