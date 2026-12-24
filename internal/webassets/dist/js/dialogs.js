/* =====================================================================
   dialogs.js —— 新建/编辑任务对话框与任务详情面板
   ---------------------------------------------------------------------
   表单是**schema 驱动**的：字段规格写成一张表，渲染与取值都从表里走。
   加一个字段只要往表里加一行，不必改渲染逻辑；编辑态与新建态也只是
   字段集合不同。
   ===================================================================== */

const TaskDialog = (() => {
  'use strict';

  const PROTOCOLS = [
    { value: '', labelKey: 'web.protocolAuto' },
    { value: 'HTTP', label: 'HTTP' },
    { value: 'HTTPS', label: 'HTTPS' },
    { value: 'FTP', label: 'FTP' },
    { value: 'WEBDAV', label: 'WebDAV' },
    { value: 'BT', label: 'BitTorrent' },
  ];

  const PROXY_MODES = [
    { value: 'system', labelKey: 'settingsProxyModeSystem' },
    { value: 'disabled', labelKey: 'settingsProxyModeDisabled' },
    { value: 'manual', labelKey: 'settingsProxyModeManual' },
  ];

  const PRIORITIES = [
    { value: 0, labelKey: 'addTaskPriorityNormal' },
    { value: 1, labelKey: 'addTaskPriorityHigh' },
    { value: 2, labelKey: 'addTaskPriorityUrgent' },
  ];

  // BASIC_FIELDS 是新建与编辑共用的任务字段。editable 标了 false 的
  // 字段在编辑态不出现——契约里 EditTaskParams 本来就没有 url 与协议。
  const BASIC_FIELDS = [
    { key: 'url', type: 'text', label: 'addTaskUrlLabel', placeholder: 'addTaskUrlPlaceholder', required: true, editable: false },
    { key: 'save_path', type: 'text', label: 'addTaskSavePathLabel' },
    { key: 'protocol', type: 'select', label: 'web.protocol', options: PROTOCOLS, editable: false },
    { key: 'chunk_count', type: 'number', label: 'editTaskThreadsLabel', min: 1 },
    { key: 'priority', type: 'select', label: 'addTaskPriorityLabel', options: PRIORITIES },
    { key: 'group', type: 'text', label: 'addTaskGroupLabel', placeholder: 'addTaskGroupPlaceholder' },
    { key: 'mirrors', type: 'textarea', label: 'addTaskMirrorsLabel', placeholder: 'addTaskMirrorsPlaceholder' },
    { key: 'download_limit_kib', type: 'number', label: 'addTaskDownloadLimitLabel', placeholder: 'addTaskLimitPlaceholder', unit: 'settingsDownloadLimitUnit' },
    { key: 'upload_limit_kib', type: 'number', label: 'addTaskUploadLimitLabel', placeholder: 'addTaskLimitPlaceholder', unit: 'settingsDownloadLimitUnit' },
    { key: 'scheduled_start_at', type: 'text', label: 'addTaskScheduleStartLabel', placeholder: 'addTaskSchedulePlaceholder', hint: 'addTaskScheduleHint' },
    { key: 'scheduled_stop_at', type: 'text', label: 'addTaskScheduleStopLabel', placeholder: 'addTaskSchedulePlaceholder' },
  ];

  const AUTH_FIELDS = [
    { key: 'auth.username', type: 'text', label: 'taskAuthUsernameLabel' },
    { key: 'auth.password', type: 'password', label: 'taskAuthPasswordLabel' },
    { key: 'auth.user_agent', type: 'text', label: 'editTaskUserAgentLabel' },
    { key: 'auth.cookies', type: 'text', label: 'editTaskCookiesLabel' },
    { key: 'auth.referer', type: 'text', label: 'taskAuthRefererLabel' },
    { key: 'auth.headers', type: 'textarea', label: 'taskAuthHeadersLabel', placeholder: 'taskAuthHeadersPlaceholder' },
    { key: 'auth.insecure_skip_verify', type: 'checkbox', label: 'taskAuthInsecureTLSLabel' },
    { key: 'auth.ftp_passive', type: 'checkbox', label: 'settingsFtpPasv' },
    { key: 'auth.proxy_mode', type: 'select', label: 'settingsLabelProxyMode', options: PROXY_MODES },
    { key: 'auth.proxy_url', type: 'text', label: 'settingsLabelProxyURL', placeholder: 'settingsProxyURLPlaceholder' },
    { key: 'auth.proxy_bypass', type: 'text', label: 'settingsLabelProxyBypass', placeholder: 'settingsProxyBypassPlaceholder' },
    { key: 'auth.proxy_auto_config_url', type: 'text', label: 'settingsLabelProxyPAC', placeholder: 'settingsProxyPACPlaceholder' },
  ];

  const BT_FIELDS = [
    { key: 'bt_sequential', type: 'checkbox', label: 'addTaskBtSequentialLabel' },
    { key: 'bt_files', type: 'textarea', label: 'addTaskBtFilesLabel', placeholder: 'addTaskBtFilesPlaceholder' },
    { key: 'bt_trackers', type: 'textarea', label: 'editTaskTrackersLabel', placeholder: 'editTaskTrackersPlaceholder' },
  ];

  let dlg = null;
  let form = null;
  let fieldsHost = null;
  let footHost = null;
  let mode = 'add';
  let current = null;
  const inputs = {};
  let btFileList = null;

  function ensure() {
    if (dlg) return;
    dlg = UI.$('dlg-task');
    form = UI.$('task-form');
    fieldsHost = UI.$('task-fields');
    footHost = dlg.querySelector('.dlg-foot');
    // 表单是 method="dialog"：提交事件里 preventDefault 可以挡住自动关闭，
    // 于是「提交成功才关对话框」成为可能——失败时用户填的内容还在。
    form.addEventListener('submit', onFormSubmit);
    dlg.addEventListener('close', () => {
      if (resolveOpen) {
        const done = resolveOpen;
        resolveOpen = null;
        done(submitResult);
      }
    });
  }

  // onFormSubmit 按被点按钮的 value 分派：cancel / add / add-start / edit。
  // 没有 submitter（用户在输入框里按回车）时走主操作。
  function onFormSubmit(ev) {
    ev.preventDefault();
    const value = ev.submitter && ev.submitter.value ? ev.submitter.value : defaultAction();
    if (value === 'cancel') {
      dlg.close();
      return;
    }
    submit(value);
  }

  function defaultAction() {
    return mode === 'add' ? 'add-start' : 'edit';
  }

  // 表单行的构造交给 UI.buildField——设置页用的是同一套规格写法。
  function buildField(spec, value) {
    return UI.buildField(spec, value);
  }

  function readValues() {
    const out = {};
    Object.keys(inputs).forEach((key) => {
      const input = inputs[key];
      if (input.type === 'checkbox') out[key] = input.checked;
      else if (input.type === 'number') out[key] = input.value === '' ? 0 : Number(input.value);
      else out[key] = input.value;
    });
    return out;
  }

  function splitLines(text) {
    return String(text || '')
      .split(/[\n,]+/)
      .map((s) => s.trim())
      .filter(Boolean);
  }

  // buildAuth 从表单值拼出契约里的 AuthOptions。
  function buildAuth(v) {
    return {
      username: v['auth.username'] || '',
      password: v['auth.password'] || '',
      user_agent: v['auth.user_agent'] || '',
      cookies: v['auth.cookies'] || '',
      referer: v['auth.referer'] || '',
      headers: v['auth.headers'] || '',
      insecure_skip_verify: !!v['auth.insecure_skip_verify'],
      ftp_passive: !!v['auth.ftp_passive'],
      proxy_mode: v['auth.proxy_mode'] || 'system',
      proxy_url: v['auth.proxy_url'] || '',
      proxy_bypass: v['auth.proxy_bypass'] || '',
      proxy_auto_config_url: v['auth.proxy_auto_config_url'] || '',
    };
  }

  // buildSchedule 解析定时字段。空串表示不设置；解析不出来抛错。
  function buildSchedule(v) {
    const out = {};
    const start = String(v.scheduled_start_at || '').trim();
    const stop = String(v.scheduled_stop_at || '').trim();
    if (start) {
      const parsed = UI.parseLocalInput(start);
      if (!parsed) throw new Error(I18n.t('taskScheduleInvalidFormat'));
      out.scheduled_start_at = parsed;
    }
    if (stop) {
      const parsed = UI.parseLocalInput(stop);
      if (!parsed) throw new Error(I18n.t('taskScheduleInvalidFormat'));
      out.scheduled_stop_at = parsed;
    }
    return out;
  }

  function renderFields() {
    UI.clear(fieldsHost);
    UI.clear(footHost);
    Object.keys(inputs).forEach((k) => delete inputs[k]);
    btFileList = null;

    const isAdd = mode === 'add';
    const task = current || {};

    const groups = [];
    groups.push({ legend: 'web.sectionBasic', fields: BASIC_FIELDS.filter((f) => isAdd || f.editable !== false) });
    groups.push({ legend: 'web.sectionAuth', fields: AUTH_FIELDS });
    groups.push({ legend: 'web.sectionBT', fields: BT_FIELDS.filter((f) => isAdd || f.key === 'bt_trackers') });

    groups.forEach((group) => {
      const box = UI.el('fieldset', {}, [UI.el('legend', { text: I18n.t(group.legend) })]);
      group.fields.forEach((spec) => {
        const value = readTaskValue(task, spec.key);
        const built = buildField(spec, value);
        inputs[spec.key] = built.input;
        box.appendChild(built.row);
      });
      fieldsHost.appendChild(box);
    });

    if (isAdd) {
      // 探测体积：拿到总大小与（BT 的）文件清单，提交前先看一眼。
      const probeBtn = UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('web.probeSize'),
        onclick: onProbe,
      });
      fieldsHost.appendChild(UI.el('div', { class: 'row' }, [UI.el('div'), UI.el('div', { class: 'control' }, [probeBtn])]));
    } else {
      fieldsHost.appendChild(UI.el('div', { class: 'desc', text: I18n.t('editTaskLockedHint') }));
    }

    // 底部按钮：新建有三种提交方式，编辑只有保存。它们是表单的
    // submit 按钮，动作靠 value 传给 onFormSubmit 分派。
    footHost.appendChild(UI.el('button', {
      type: 'submit', class: 'btn', value: 'cancel', text: I18n.t('commonCancel'),
    }));
    if (isAdd) {
      footHost.appendChild(UI.el('button', {
        type: 'submit', class: 'btn', value: 'add', text: I18n.t('addTaskAddOnly'),
      }));
      footHost.appendChild(UI.el('button', {
        type: 'submit', class: 'btn primary', value: 'add-start', text: I18n.t('web.addAndStart'),
      }));
    } else {
      footHost.appendChild(UI.el('button', {
        type: 'submit', class: 'btn primary', value: 'edit', text: I18n.t('editTaskSave'),
      }));
    }
  }

  // readTaskValue 从任务对象里取出字段初值。
  function readTaskValue(task, key) {
    if (key.indexOf('auth.') === 0) {
      const auth = task.auth_data ? parseAuthData(task.auth_data) : {};
      return auth[key.slice(5)] !== undefined ? auth[key.slice(5)] : '';
    }
    if (key === 'scheduled_start_at') return UI.fmtLocalInput(task.scheduled_start_at);
    if (key === 'scheduled_stop_at') return UI.fmtLocalInput(task.scheduled_stop_at);
    if (key === 'bt_files') return (task.bt_files || []).join('\n');
    if (key === 'bt_trackers') return (task.bt_trackers || []).join('\n');
    if (key === 'mirrors') return (task.mirrors || []).join('\n');
    if (key === 'priority') return task.priority || 0;
    if (key === 'auth.proxy_mode') return 'system';
    return task[key] !== undefined ? task[key] : '';
  }

  // parseAuthData 解析任务上的 auth_data。契约里它是一段 JSON 字符串，
  // 解析不了就退回空对象——不该因为一段脏数据让整个对话框打不开。
  function parseAuthData(raw) {
    if (!raw) return {};
    try {
      const parsed = JSON.parse(raw);
      return parsed && typeof parsed === 'object' ? parsed : {};
    } catch (e) {
      return {};
    }
  }

  // onProbe 探测 URL 的体积；BT 源还会带回文件清单供勾选。
  async function onProbe() {
    const url = (inputs.url && inputs.url.value || '').trim();
    if (!url) {
      UI.toast(I18n.t('addTaskRequired'), 'bad');
      return;
    }
    UI.toast(I18n.t('web.probing'));
    try {
      const res = await API.call('probe', { url: url });
      const parts = [];
      if (res.total_size > 0) parts.push(UI.fmtBytes(res.total_size));
      if (res.filename) parts.push(res.filename);
      UI.toast(parts.length ? parts.join(' · ') : I18n.t('web.success'));
      if (res.bt_files && res.bt_files.length) {
        renderBtFiles(res.bt_files);
      }
    } catch (e) {
      UI.toast(e.message || I18n.t('web.error'), 'bad');
    }
  }

  // renderBtFiles 把种子文件清单渲染成勾选列表，勾选结果写回
  // bt_files 文本框——文本框是唯一的真值来源。
  function renderBtFiles(files) {
    if (!fieldsHost) return;
    const old = UI.$('bt-file-list');
    if (old && old.parentNode) old.parentNode.removeChild(old);

    const textarea = inputs.bt_files;
    const list = UI.el('div', { class: 'file-list', id: 'bt-file-list' });
    const toolbar = UI.el('div', { class: 'control' }, [
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('addTaskBtSelectAll'),
        onclick: () => setAll(true),
      }),
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('addTaskBtSelectNone'),
        onclick: () => setAll(false),
      }),
    ]);

    const boxes = [];
    files.forEach((f) => {
      const box = UI.el('input', { type: 'checkbox' });
      box.checked = true;
      boxes.push({ box: box, path: f.path });
      list.appendChild(UI.el('div', { class: 'file-row' }, [
        box,
        UI.el('span', { class: 'p', title: f.path, text: f.path }),
        UI.el('span', { class: 's', text: UI.fmtBytes(f.length) }),
      ]));
    });

    function sync() {
      const picked = boxes.filter((b) => b.box.checked).map((b) => b.path);
      textarea.value = picked.join('\n');
    }
    function setAll(on) {
      boxes.forEach((b) => { b.box.checked = on; });
      sync();
    }
    boxes.forEach((b) => b.box.addEventListener('change', sync));

    const box = UI.el('div', { class: 'row stack' }, [
      UI.el('label', { text: I18n.t('web.btFileSelection') }),
      UI.el('div', { class: 'control' }, [toolbar, list]),
    ]);
    // 插到 BT 分组里（最后一个 fieldset）的末尾。
    const fieldsets = fieldsHost.querySelectorAll('fieldset');
    if (fieldsets.length) fieldsets[fieldsets.length - 1].appendChild(box);
    else fieldsHost.appendChild(box);
    sync();
    btFileList = list;
  }

  async function submit(action) {
    const v = readValues();
    if (mode === 'add' && !String(v.url || '').trim()) {
      UI.toast(I18n.t('addTaskRequired'), 'bad');
      return;
    }
    let schedule;
    try {
      schedule = buildSchedule(v);
    } catch (e) {
      UI.toast(e.message, 'bad');
      return;
    }

    try {
      if (action === 'edit') {
        const payload = {
          id: current.id,
          save_path: v.save_path || '',
          chunk_count: Number(v.chunk_count) || 0,
          priority: Number(v.priority) || 0,
          mirrors: splitLines(v.mirrors),
          bt_trackers: splitLines(v.bt_trackers),
          auth: buildAuth(v),
          group: v.group || '',
          download_limit_kib: Number(v.download_limit_kib) || 0,
          upload_limit_kib: Number(v.upload_limit_kib) || 0,
        };
        Object.keys(schedule).forEach((k) => { payload[k] = schedule[k]; });
        await API.call('edit_task', payload);
        UI.toast(I18n.t('web.success'));
      } else {
        const payload = {
          url: String(v.url).trim(),
          save_path: v.save_path || '',
          protocol: v.protocol || '',
          chunk_count: Number(v.chunk_count) || 0,
          priority: Number(v.priority) || 0,
          mirrors: splitLines(v.mirrors),
          bt_files: splitLines(v.bt_files),
          bt_sequential: !!v.bt_sequential,
          auth: buildAuth(v),
          group: v.group || '',
          download_limit_kib: Number(v.download_limit_kib) || 0,
          upload_limit_kib: Number(v.upload_limit_kib) || 0,
        };
        Object.keys(schedule).forEach((k) => { payload[k] = schedule[k]; });
        const task = await API.call('add', payload);
        if (action === 'add-start' && task && task.id) {
          await API.call('start', { id: task.id });
        }
        UI.toast(I18n.t('web.taskAdded'));
      }
      submitResult = true;
      dlg.close();
      if (App && App.onTaskChanged) App.onTaskChanged();
    } catch (e) {
      UI.toast(e.message || I18n.t('web.error'), 'bad');
    }
  }

  let resolveOpen = null;
  let submitResult = false;

  function open(m, task, prefill) {
    ensure();
    mode = m || 'add';
    current = task || null;
    UI.$('task-dlg-title').textContent = mode === 'add'
      ? I18n.t('mainToolbarNew')
      : I18n.t('editTaskTitle');
    renderFields();
    if (prefill && prefill.url && inputs.url) {
      inputs.url.value = prefill.url;
    }
    return new Promise((resolve) => {
      submitResult = false;
      resolveOpen = resolve;
      dlg.showModal();
    });
  }

  return { open };
})();


/* =====================================================================
   任务详情面板
   ===================================================================== */

const DetailDialog = (() => {
  'use strict';

  let dlg = null;
  let body = null;
  let basicHost = null;
  let btHost = null;
  let footActions = null;
  let current = null;
  let currentSpeed = 0;
  let lastBtDetail = null;
  let timer = null;
  let busy = false;
  let loadSeq = 0; // 防止慢响应晚到覆盖新状态或串到另一个任务上
  let renderThrottle = null;

  function ensure() {
    if (dlg) return;
    dlg = UI.$('dlg-detail');
    body = UI.$('detail-body');
    UI.$('btn-detail-close').addEventListener('click', () => dlg.close());
    UI.$('btn-detail-refresh').addEventListener('click', () => manualRefresh());
    dlg.addEventListener('close', stopPolling);
    // 底部左侧放任务操作（状态操作互斥 + 复制/导出工具），右侧放刷新与关闭。
    const foot = dlg.querySelector('.dlg-foot');
    footActions = UI.el('div', { class: 'foot-actions' });
    foot.insertBefore(footActions, foot.firstChild);
  }

  async function copyLink() {
    if (!current) return;
    const ok = await UI.copyText(current.url || '');
    UI.toast(ok ? I18n.t('web.copied') : I18n.t('web.copyFailed'), ok ? 'ok' : 'bad');
  }

  async function runAction(action) {
    if (!current || busy) return;
    const id = current.id;
    if (action === 'redownload') {
      const choice = await UI.confirmDialog({
        title: I18n.t('taskRowActionRedownload'),
        message: I18n.t('web.taskRedownloadConfirm'),
        buttons: [
          { value: 'cancel', label: I18n.t('commonCancel') },
          { value: 'ok', label: I18n.t('taskRowActionRedownload'), cls: 'danger' },
        ],
      });
      if (choice !== 'ok') return;
    }

    busy = true;
    renderActions();
    try {
      switch (action) {
        case 'start':
          await API.call('start', { id: id });
          break;
        case 'pause':
          await API.call('pause', { id: id });
          break;
        case 'resume-seeding':
          await API.call('resume_seeding', { id: id });
          break;
        case 'stop-seeding':
          await API.call('stop_seeding', { id: id });
          break;
        case 'redownload':
          // 重新下载 = 清零进度 + 重新开始，与恢复做种互不替代。
          await API.call('reset_task', { id: id });
          await API.call('start', { id: id });
          break;
        default:
          return;
      }
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
    } finally {
      // 同步主列表（其他端/行内按钮也看同一份状态），再重绘详情与种子信息。
      await App.onTaskChanged();
      syncFromCache(id);
      busy = false;
      renderContent();
      if (isBt(current)) loadBt();
    }
  }

  // exportTorrent 导出 .torrent。契约里字节走 JSON 的 base64，
  // 浏览器侧解回二进制再触发下载。
  async function exportTorrent() {
    if (!current) return;
    try {
      const res = await API.call('export_torrent', { id: current.id });
      const bin = atob(res.data || '');
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      const blob = new Blob([bytes], { type: 'application/x-bittorrent' });
      const url = URL.createObjectURL(blob);
      // save_path 可能已带 .torrent 后缀，先剥掉再拼，避免出现 foo.torrent.torrent。
      const base = (UI.baseName(current.save_path) || current.id || 'task').replace(/\.torrent$/i, '');
      const a = UI.el('a', { href: url, download: base + '.torrent' });
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
      URL.revokeObjectURL(url);
    } catch (e) {
      UI.toast(e.message, 'bad');
    }
  }

  function kv(pairs) {
    const dl = UI.el('dl', { class: 'kv' });
    pairs.forEach((p) => {
      if (!p) return;
      dl.appendChild(UI.el('dt', { text: p[0] }));
      dl.appendChild(UI.el('dd', null, [p[1]]));
    });
    return dl;
  }

  function sectionTitle(text) {
    return UI.el('h4', { class: 'section-title', text: text });
  }

  function isBt(task) {
    return UI.isBTTask(task);
  }

  function statusChip(status) {
    return UI.el('span', { class: 'chip ' + UI.statusClass(status), text: UI.statusText(status) });
  }

  // chunkMap 画 HTTP 分块进度：一格 = 一个引擎实际分块（与桌面端一致）。
  // chunk_ranges 是闭区间 [start, end] 的成对数组，且必须从 0 连续覆盖。
  function chunkMap(task) {
    const progress = task.chunk_progress || [];
    if (!progress.length) return null;
    const ranges = task.chunk_ranges || [];
    const useRanges = ranges.length === progress.length * 2 && ranges[0] === 0 &&
      progress.every((_, i) => i === 0 || ranges[i * 2] === ranges[i * 2 - 1] + 1);
    const total = task.total_size || 0;
    const wrap = UI.el('div', { class: 'chunks' });
    progress.forEach((done, i) => {
      let span = 0;
      if (useRanges) span = ranges[i * 2 + 1] - ranges[i * 2] + 1;
      else if (total > 0) span = total / progress.length;
      const ratio = span > 0 ? Math.min(1, Math.max(0, done / span)) : 0;
      const cell = UI.el('i', {
        class: 'chunk' + (ratio >= 1 ? ' done' : ''),
        title: '#' + (i + 1) + ' · ' + (ratio * 100).toFixed(1) + '%',
      });
      cell.style.opacity = ratio >= 1 ? '1' : String(0.25 + 0.75 * ratio);
      wrap.appendChild(cell);
    });
    return wrap;
  }

  // heatMap 画 BT 分片桶热力图（值 0-255）。verified 模式画已校验完整分片，
  // 配色用 --ok 与进度热力图区分（对应桌面端的两张热力图）。
  function heatMap(buckets, verified) {
    if (!buckets || !buckets.length) return null;
    const wrap = UI.el('div', { class: 'pieces' + (verified ? ' verified' : '') });
    buckets.forEach((v) => {
      const value = Number(v) || 0;
      const cell = UI.el('i', { class: 'piece' });
      if (value >= 255) cell.classList.add('full');
      else if (value > 0) {
        cell.classList.add('half');
        cell.style.opacity = String(0.3 + 0.7 * (value / 255));
      }
      wrap.appendChild(cell);
    });
    return wrap;
  }

  // BT_STATE_KEYS 把契约里的状态取值映射到语言包里的文案。
  // 不能拼 key 名——语言包里的键是 detailsBtState* 前缀，拼出来的键取不到。
  const BT_STATE_KEYS = {
    metadata: 'detailsBtStateMetadata',
    searching: 'detailsBtStateSearching',
    stalled: 'detailsBtStateStalled',
    downloading: 'detailsBtStateDownloading',
    seeding: 'detailsBtStateSeeding',
    completed: 'detailsBtStateComplete',
    inactive: 'detailsBtStateInactive',
  };

  function btStateKey(d) {
    if (d.state && BT_STATE_KEYS[d.state]) return BT_STATE_KEYS[d.state];
    // 旧后端或离线快照没有 state 字段时按布尔位兜底（与桌面端一致）。
    if (d.complete && d.seeding) return 'detailsBtStateSeeding';
    if (d.complete) return 'detailsBtStateComplete';
    return 'detailsBtStateWaiting';
  }

  function trackerRows(detail) {
    let statuses = detail.tracker_statuses || [];
    // 旧服务端只给 URL 列表时按「等待 announce」展示（与桌面端一致）。
    if (!statuses.length && (detail.trackers || []).length) {
      statuses = detail.trackers.map((u) => ({ url: u, status: 'idle' }));
    }
    if (!statuses.length) {
      return UI.el('div', { class: 'hint', text: I18n.t('detailsBtTrackersEmpty') });
    }
    const list = UI.el('div', { class: 'file-list' });
    statuses.forEach((t) => {
      let state = I18n.t('detailsBtTrackerIdle');
      if (t.status === 'working' || t.status === 'ok') {
        state = I18n.t('detailsBtTrackerWorking', { successes: t.successes || 0, failures: t.failures || 0 });
      } else if (t.status === 'error') {
        state = I18n.t('detailsBtTrackerError', {
          message: t.message || '-', successes: t.successes || 0, failures: t.failures || 0,
        });
      }
      list.appendChild(UI.el('div', { class: 'file-row' }, [
        UI.el('span', { class: 'p', title: t.url, text: t.url }),
        UI.el('span', { class: 's', text: state }),
      ]));
    });
    return list;
  }

  function peerRows(detail) {
    const peers = detail.peer_list || [];
    if (!peers.length) {
      return UI.el('div', { class: 'hint', text: I18n.t('detailsBtPeersEmpty') });
    }
    const box = UI.el('div', { class: 'file-list peer-list' });
    peers.forEach((p) => {
      const row = UI.el('div', { class: 'peer-row' }, [
        UI.el('span', { class: 'addr', title: p.addr, text: p.addr || '-' }),
        UI.el('span', { class: 'info', text: I18n.t('detailsBtPeerInfo', {
          down: UI.fmtSpeed(p.down_bps),
          up: UI.fmtSpeed(p.up_bps),
          pieces: String(p.pieces || 0),
          total: String(detail.pieces || 0), // 分母是种子总分片数，不是该 peer 已有分片数
          source: p.source || '-',
        }) }),
      ]);
      box.appendChild(row);
    });
    return box;
  }

  function fileRows(detail, taskStatus) {
    const files = detail.files || [];
    if (!files.length) {
      return UI.el('div', { class: 'hint', text: '-' });
    }
    const canSelect = taskStatus === 'Downloading';
    const list = UI.el('div', { class: 'file-list' });
    files.forEach((f) => {
      const frac = f.length > 0 ? Math.min(1, Math.max(0, f.completed / f.length)) : 0;
      const check = UI.el('input', {
        type: 'checkbox',
        title: canSelect ? '' : I18n.t('detailsBtFileProgress', {
          done: UI.fmtBytes(f.completed), total: UI.fmtBytes(f.length), pct: (frac * 100).toFixed(1),
        }),
      });
      // 用 DOM 属性赋值：setAttribute('checked', '0') 在 HTML 里同样是勾选。
      check.checked = f.selected !== false;
      check.disabled = !canSelect || busy;
      check.addEventListener('change', () => toggleBTFile(f.path, check.checked));

      const bar = UI.el('div', { class: 'file-bar' }, [UI.el('i')]);
      bar.firstChild.style.width = (frac * 100).toFixed(1) + '%';
      const main = UI.el('div', { class: 'file-main' }, [
        UI.el('span', { class: 'p', title: f.path, text: f.path }),
        bar,
      ]);
      if (f.selected === false) main.classList.add('unselected');

      list.appendChild(UI.el('div', { class: 'file-row' }, [
        check,
        main,
        UI.el('span', { class: 's', text: I18n.t('detailsBtFileProgress', {
          done: UI.fmtBytes(f.completed), total: UI.fmtBytes(f.length), pct: (frac * 100).toFixed(1),
        }) }),
      ]));
    });
    return list;
  }

  // toggleBTFile 与桌面端一致：至少保留一个选中文件；全选时提交空列表表示全部。
  async function toggleBTFile(path, checked) {
    if (!current || !lastBtDetail || busy) return;
    const chosen = [];
    let allSelected = true;
    (lastBtDetail.files || []).forEach((f) => {
      const sel = f.path === path ? checked : (f.selected !== false);
      if (sel) chosen.push(f.path);
      else allSelected = false;
    });
    if (!chosen.length) {
      UI.toast(I18n.t('addTaskBtFilesRequired'), 'bad');
      loadBt();
      return;
    }
    const payload = allSelected ? [] : chosen;
    try {
      await API.call('set_bt_files', { task_id: current.id, files: payload });
      await loadBt();
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
      loadBt();
    }
  }

  function btSection(detail, taskStatus) {
    const frag = document.createDocumentFragment();
    frag.appendChild(sectionTitle(I18n.t('detailsBtSection')));

    frag.appendChild(kv([
      [I18n.t('detailsBtState'), UI.el('span', { text: I18n.t(btStateKey(detail)) })],
      [I18n.t('detailsBtInfoHash'), UI.el('span', { class: 'mono', text: detail.info_hash || '-' })],
      [I18n.t('detailsBtDownloadSpeed'), UI.fmtSpeed(detail.speed_bps)],
      [I18n.t('detailsBtUploadSpeed'), UI.fmtSpeed(detail.upload_bps)],
      [I18n.t('detailsBtTotal'), detail.total > 0 ? UI.fmtBytes(detail.total) : '-'],
      [I18n.t('detailsBtDownloaded'), UI.fmtBytes(detail.downloaded)],
      [I18n.t('detailsBtUploaded'), UI.fmtBytes(detail.uploaded)],
      [I18n.t('detailsBtRatio'), detail.downloaded > 0 ? (detail.uploaded / detail.downloaded).toFixed(2) : '-'],
      [I18n.t('detailsBtPeers'), String(detail.peers || 0)],
      [I18n.t('detailsBtTotalPeers'), String(detail.total_peers || 0)],
      [I18n.t('detailsBtSeeders'), String(detail.seeders || 0)],
      [I18n.t('detailsBtLeechers'), String(detail.leechers || 0)],
      [I18n.t('detailsBtPieceLength'), detail.piece_length > 0 ? UI.fmtBytes(detail.piece_length) : '-'],
      [I18n.t('detailsBtPiecesDone'), String(detail.pieces_done || 0) + ' / ' + String(detail.pieces || 0)],
    ]));

    // 进度分片与已校验完整分片并排两张热力图，窄屏自动堆叠。
    const progressMap = heatMap(detail.piece_buckets, false);
    const completeMap = heatMap(detail.complete_piece_buckets, true);
    if (progressMap || completeMap) {
      const grid = UI.el('div', { class: 'mosaic-grid' });
      if (progressMap) {
        grid.appendChild(UI.el('div', {}, [
          sectionTitle(I18n.t('detailsBtSectionPieces')), progressMap,
        ]));
      }
      if (completeMap) {
        grid.appendChild(UI.el('div', {}, [
          sectionTitle(I18n.t('detailsBtSectionPiecesComplete')), completeMap,
        ]));
      }
      frag.appendChild(grid);
    }

    frag.appendChild(sectionTitle(I18n.t('detailsBtSectionPeers')));
    frag.appendChild(peerRows(detail));

    frag.appendChild(sectionTitle(I18n.t('detailsBtSectionTrackers')));
    frag.appendChild(trackerRows(detail));

    frag.appendChild(sectionTitle(I18n.t('detailsBtSectionFiles')));
    frag.appendChild(fileRows(detail, taskStatus));

    return frag;
  }

  function renderBasic(task) {
    const frag = document.createDocumentFragment();
    const bt = isBt(task);
    const pct = UI.taskProgress(task);
    const progressText = pct === null ? '-' : (pct * 100).toFixed(1) + '% (' +
      UI.fmtBytes(task.downloaded) + ' / ' + UI.fmtBytes(task.total_size) + ')';

    // 纯标签 + 值的两列布局：标签列不放 "状态: xxx" 这类整句文案；
    // BT 的速度/上下载量/分片在下方种子信息区展示，这里不重复铺一遍。
    const pairs = [
      [I18n.t('web.labelUrl'), UI.el('span', { class: 'mono', text: task.url || '-' })],
      [I18n.t('web.labelProtocol'), task.protocol || '-'],
      [I18n.t('web.labelPath'), UI.el('span', { class: 'mono', text: task.save_path || '-' })],
      [I18n.t('taskListHeaderStatus'), statusChip(task.status)],
    ];
    if (!bt) {
      pairs.push([I18n.t('web.labelTotal'), task.total_size > 0 ? UI.fmtBytes(task.total_size) : I18n.t('taskRowSizeUnknown')]);
      pairs.push([I18n.t('web.taskProgress'), progressText]);
      if (task.status === 'Downloading') {
        pairs.push([I18n.t('web.taskSpeed'), UI.fmtSpeed(currentSpeed)]);
        pairs.push([I18n.t('web.taskEta'), task.eta_seconds > 0 ? UI.fmtDuration(task.eta_seconds) : I18n.t('taskRowEtaUnknown')]);
      }
      pairs.push([I18n.t('web.labelChunks'), String(task.chunk_count || (task.chunk_progress || []).length || 0)]);
      pairs.push([I18n.t('web.labelMinChunk'), task.min_chunk_size > 0 ? UI.fmtBytes(task.min_chunk_size) : '-']);
      pairs.push([I18n.t('web.labelResume'), task.support_range ? I18n.t('detailsYes') : I18n.t('detailsNo')]);
      if (task.digest) pairs.push([I18n.t('web.labelDigest'), task.digest_algorithm + ':' + task.digest]);
      if (task.last_modified) pairs.push([I18n.t('web.labelLastModified'), task.last_modified]);
      if (task.etag) pairs.push([I18n.t('web.labelETag'), task.etag]);
    }
    pairs.push([I18n.t('web.labelCreatedAt'), UI.fmtDateTime(task.created_at)]);
    if (task.completed_at) pairs.push([I18n.t('web.labelCompletedAt'), UI.fmtDateTime(task.completed_at)]);
    if (task.group) pairs.push([I18n.t('addTaskGroupLabel'), task.group]);
    if (task.download_limit_kib) {
      pairs.push([I18n.t('addTaskDownloadLimitLabel'), task.download_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit')]);
    }
    if (task.upload_limit_kib) {
      pairs.push([I18n.t('addTaskUploadLimitLabel'), task.upload_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit')]);
    }
    if (task.error_message) {
      pairs.push([I18n.t('web.labelError'), UI.el('span', { class: 'error-text', text: task.error_message })]);
    }
    frag.appendChild(kv(pairs));

    if (!bt) {
      const map = chunkMap(task);
      if (map) {
        frag.appendChild(sectionTitle(I18n.t('web.chunkMap')));
        frag.appendChild(map);
      }
    }
    return frag;
  }

  // renderActions 按状态与协议互斥渲染主操作按钮，杜绝做种与重下并存冲突。
  function renderActions() {
    if (!footActions) return;
    UI.clear(footActions);
    if (!current) return;

    const addBtn = (label, onClick, cls) => {
      const btn = UI.el('button', { type: 'button', class: 'btn' + (cls ? ' ' + cls : ''), text: label, onclick: onClick });
      btn.disabled = busy;
      footActions.appendChild(btn);
    };

    const status = current.status;
    const bt = isBt(current);
    if (status === 'Downloading') {
      addBtn(I18n.t('taskRowActionPause'), () => runAction('pause'), 'primary');
    } else if (status === 'Seeding') {
      // 做种中只给「停止做种」，绝不在旁边放一个会清零进度的重置/重下按钮。
      addBtn(I18n.t('taskRowActionStopSeeding'), () => runAction('stop-seeding'), 'primary');
    } else if (status === 'Completed') {
      // 已完成：BT 主按钮是「恢复做种」，重下是显式次按钮；非 BT 只有「重新下载」。
      if (bt) addBtn(I18n.t('taskRowActionResumeSeeding'), () => runAction('resume-seeding'), 'primary');
      addBtn(I18n.t('taskRowActionRedownload'), () => runAction('redownload'), bt ? '' : 'primary');
    } else if (status === 'Pending' || status === 'Paused' || status === 'Failed' || status === 'FileLost') {
      addBtn(I18n.t('taskRowActionStart'), () => runAction('start'), 'primary');
    }

    // 状态操作与工具操作之间加分隔线，视觉上分组。
    footActions.appendChild(UI.el('span', { class: 'foot-sep' }));
    if (current.url) {
      addBtn(I18n.t('taskRowActionCopyLink'), copyLink);
    }
    if (bt) {
      addBtn(I18n.t('taskRowActionExportTorrent'), exportTorrent);
    }
  }

  function syncFromCache(id) {
    if (typeof App.getTask !== 'function') return;
    const fresh = App.getTask(id);
    if (fresh) current = fresh;
  }

  function renderContent() {
    if (!current || !body) return;
    UI.$('detail-title').textContent = I18n.t('detailsTitle', { name: UI.taskDisplayName(current) });
    renderActions();

    // 只替换两个内容容器，不清空整个 body，滚动位置保持不变。
    if (!basicHost || !basicHost.isConnected) {
      UI.clear(body);
      basicHost = UI.el('div', { class: 'detail-basic' });
      body.appendChild(basicHost);
    }
    UI.clear(basicHost);
    basicHost.appendChild(renderBasic(current));

    if (isBt(current)) {
      if (!btHost || !btHost.isConnected) {
        btHost = UI.el('div', { id: 'detail-bt' });
        body.appendChild(btHost);
      }
    } else {
      btHost = null;
      lastBtDetail = null;
    }
  }

  function renderBtMessage(lines) {
    if (!btHost) return;
    UI.clear(btHost);
    lastBtDetail = null;
    lines.forEach((text) => btHost.appendChild(UI.el('div', { class: 'hint', text: text })));
  }

  async function loadBt() {
    if (!current || !isBt(current) || !btHost) return;
    const seq = ++loadSeq;
    const taskId = current.id;
    try {
      // BTTaskDetail 对 Completed/Seeding 有离线快照回退，所以非活动完成态也能
      // 展示种子信息、tracker 与文件清单，而不是只留一句「暂无详情」。
      const detail = await API.call('bt_info', { task_id: taskId });
      if (seq !== loadSeq || !current || current.id !== taskId || !btHost) return;
      // 保留文件/peer 列表自身的滚动位置，避免每 2 秒轮询把用户正在看的位置跳回顶部。
      const prevLists = btHost.querySelectorAll('.file-list');
      const scrolls = Array.from(prevLists).map((n) => n.scrollTop);
      lastBtDetail = detail;
      UI.clear(btHost);
      btHost.appendChild(btSection(detail, current.status));
      btHost.querySelectorAll('.file-list').forEach((n, i) => {
        if (i < scrolls.length) n.scrollTop = scrolls[i];
      });
    } catch (e) {
      if (seq !== loadSeq || !current || current.id !== taskId || !btHost) return;
      if (current.status === 'Downloading' || current.status === 'Seeding') {
        renderBtMessage([I18n.t('commonError') + ': ' + e.message]);
      } else {
        renderBtMessage([I18n.t('detailsBtStateInactive'), I18n.t('web.btNotActive')]);
      }
    }
  }

  async function manualRefresh() {
    if (!current || busy) return;
    const id = current.id;
    busy = true;
    renderActions();
    try {
      await App.onTaskChanged();
      syncFromCache(id);
      renderContent();
      if (isBt(current)) await loadBt();
    } finally {
      busy = false;
      renderActions();
    }
  }

  function stopPolling() {
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
    if (renderThrottle) {
      clearTimeout(renderThrottle);
      renderThrottle = null;
    }
  }

  function startPolling() {
    stopPolling();
    timer = setInterval(() => {
      if (!dlg || !dlg.open || !current || busy) return;
      const id = current.id;
      // 流断开或外部修改时兜底同步一次状态；任务被删除则直接关掉详情。
      if (typeof App.getTask === 'function') {
        const fresh = App.getTask(id);
        if (!fresh) {
          dlg.close();
          return;
        }
        if (fresh !== current) {
          current = fresh;
          renderContent();
        }
      }
      if (isBt(current) && (current.status === 'Downloading' || current.status === 'Seeding')) {
        loadBt();
      }
    }, 2500);
  }

  // onTaskEvent 由主界面流事件驱动：实时刷新当前任务的状态、进度与操作按钮。
  function onTaskEvent(task, speed) {
    if (!dlg || !dlg.open || !current || !task || task.id !== current.id) return;
    current = task;
    if (typeof speed === 'number') currentSpeed = speed;
    if (busy || renderThrottle) return;
    // 流进度事件较密：节流到 400ms 一次，避免用户选中文本时界面抖动。
    renderThrottle = setTimeout(() => {
      renderThrottle = null;
      if (dlg && dlg.open && !busy) renderContent();
    }, 400);
  }

  function relocalize() {
    if (!dlg || !dlg.open || !current) return;
    renderContent();
    if (btHost && lastBtDetail) {
      UI.clear(btHost);
      btHost.appendChild(btSection(lastBtDetail, current.status));
    }
  }

  function open(task, speed) {
    ensure();
    current = task;
    currentSpeed = speed || 0;
    lastBtDetail = null;
    busy = false;
    loadSeq++;
    UI.clear(body);
    basicHost = null;
    btHost = null;
    renderContent();
    loadBtIfNeededInitial();
    startPolling();
    if (!dlg.open) dlg.showModal();
  }

  function loadBtIfNeededInitial() {
    if (!isBt(current)) return;
    loadBt();
  }

  return { open, onTaskEvent, relocalize };
})();
