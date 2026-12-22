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
  let current = null;
  let currentSpeed = 0;
  let timer = null;

  function ensure() {
    if (dlg) return;
    dlg = UI.$('dlg-detail');
    body = UI.$('detail-body');
    UI.$('btn-detail-close').addEventListener('click', () => dlg.close());
    UI.$('btn-detail-refresh').addEventListener('click', () => refresh());
    dlg.addEventListener('close', stopPolling);
    // 底部左侧放任务级操作，右侧放刷新与关闭。
    const foot = dlg.querySelector('.dlg-foot');
    const actions = UI.el('div', { class: 'foot-actions' });
    actions.appendChild(UI.el('button', {
      type: 'button', class: 'btn', text: I18n.t('taskRowActionCopyLink'),
      onclick: copyLink,
    }));
    actions.appendChild(UI.el('button', {
      type: 'button', class: 'btn', text: I18n.t('web.taskReset'),
      onclick: resetTask,
    }));
    actions.appendChild(UI.el('button', {
      type: 'button', class: 'btn', id: 'btn-export-torrent', text: I18n.t('taskRowActionExportTorrent'),
      onclick: exportTorrent,
    }));
    foot.insertBefore(actions, foot.firstChild);
  }

  async function copyLink() {
    if (!current) return;
    const ok = await UI.copyText(current.url || '');
    UI.toast(ok ? I18n.t('web.copied') : I18n.t('web.copyFailed'), ok ? 'ok' : 'bad');
  }

  // resetTask 清零进度后重新开始——与桌面端的「重新下载」语义一致。
  async function resetTask() {
    if (!current) return;
    const ok = await UI.confirmDialog({
      title: I18n.t('web.taskReset'),
      message: I18n.t('web.taskResetConfirm'),
      buttons: [
        { value: 'cancel', label: I18n.t('commonCancel') },
        { value: 'ok', label: I18n.t('commonOk'), cls: 'primary' },
      ],
    });
    if (ok !== 'ok') return;
    try {
      await API.call('reset_task', { id: current.id });
      await API.call('start', { id: current.id });
      UI.toast(I18n.t('web.success'));
      refresh();
    } catch (e) {
      UI.toast(e.message, 'bad');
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
      const a = UI.el('a', { href: url, download: (UI.baseName(current.save_path) || current.id) + '.torrent' });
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
      dl.appendChild(UI.el('dd', p[2] ? { class: p[2] } : null, p[1]));
    });
    return dl;
  }

  function sectionTitle(text) {
    return UI.el('h4', { class: 'section-title', text: text });
  }

  // chunkMap 画分块进度。chunk_ranges 是 [start,end) 的成对数组，
  // 没有区间信息就按总大小均分。
  function chunkMap(task) {
    const progress = task.chunk_progress || [];
    if (!progress.length) return null;
    const ranges = task.chunk_ranges || [];
    const wrap = UI.el('div', { class: 'chunks' });
    const total = task.total_size || 0;
    progress.forEach((done, i) => {
      let span = 0;
      if (ranges.length === progress.length * 2) span = Math.max(0, ranges[i * 2 + 1] - ranges[i * 2]);
      else if (total > 0) span = total / progress.length;
      const ratio = span > 0 ? Math.min(1, Math.max(0, done / span)) : 0;
      const cell = UI.el('i', { class: 'chunk' + (ratio >= 1 ? ' done' : '') });
      cell.style.opacity = ratio >= 1 ? '1' : String(0.25 + 0.75 * ratio);
      wrap.appendChild(cell);
    });
    return wrap;
  }

  // pieceMosaic 画 BT 分片热力图。桶值 0-255：0 未开始，255 完整，
  // 中间值是桶内已下载的占比。
  function pieceMosaic(detail) {
    const buckets = detail.piece_buckets || [];
    if (!buckets.length) return null;
    const verified = detail.complete_piece_buckets || [];
    const wrap = UI.el('div', { class: 'pieces' });
    buckets.forEach((v, i) => {
      const value = Number(v) || 0;
      const cell = UI.el('i', { class: 'piece' });
      if (value >= 255) cell.classList.add('full');
      else if (value > 0) {
        cell.classList.add('half');
        cell.style.opacity = String(0.3 + 0.7 * (value / 255));
      }
      if (verified.length && (Number(verified[i]) || 0) >= 255) {
        cell.style.background = 'var(--ok)';
      }
      wrap.appendChild(cell);
    });
    return wrap;
  }

  // BT_STATE_KEYS 把契约里的状态取值映射到语言包里的文案。
  // 不能拼 key 名——语言包里的键是 detailsBtState* 前缀，拼出来的键取不到，
  // 界面上会直接显示 "btState_metadata"。
  const BT_STATE_KEYS = {
    metadata: 'detailsBtStateMetadata',
    searching: 'detailsBtStateSearching',
    stalled: 'detailsBtStateStalled',
    downloading: 'detailsBtStateDownloading',
    seeding: 'detailsBtStateSeeding',
    completed: 'detailsBtStateComplete',
    inactive: 'detailsBtStateInactive',
  };

  function btSection(detail) {
    const frag = document.createDocumentFragment();
    frag.appendChild(sectionTitle(I18n.t('detailsBtSection')));

    const ratio = detail.downloaded > 0 ? (detail.uploaded / detail.downloaded) : 0;
    const stateKey = BT_STATE_KEYS[detail.state] || 'detailsBtStateInactive';
    frag.appendChild(kv([
      [I18n.t('detailsBtState'), I18n.t(stateKey)],
      [I18n.t('detailsBtInfoHash'), UI.el('span', { class: 'mono', text: detail.info_hash || '-' })],
      [I18n.t('detailsBtTotal'), UI.fmtBytes(detail.total)],
      [I18n.t('detailsBtDownloaded'), UI.fmtBytes(detail.downloaded)],
      [I18n.t('detailsBtUploaded'), UI.fmtBytes(detail.uploaded)],
      [I18n.t('detailsBtRatio'), ratio.toFixed(2)],
      [I18n.t('detailsBtDownloadSpeed'), UI.fmtSpeed(detail.speed_bps)],
      [I18n.t('detailsBtUploadSpeed'), UI.fmtSpeed(detail.upload_bps)],
      [I18n.t('detailsBtPeers'), String(detail.peers || 0)],
      [I18n.t('detailsBtTotalPeers'), String(detail.total_peers || 0)],
      [I18n.t('detailsBtSeeders'), String(detail.seeders || 0)],
      [I18n.t('detailsBtLeechers'), String(detail.leechers || 0)],
      [I18n.t('detailsBtPieceLength'), UI.fmtBytes(detail.piece_length)],
      [I18n.t('detailsBtPieces'), String(detail.pieces || 0)],
      [I18n.t('detailsBtPiecesDone'), String(detail.pieces_done || 0)],
    ]));

    const mosaic = pieceMosaic(detail);
    if (mosaic) {
      frag.appendChild(sectionTitle(I18n.t('detailsBtSectionPieces')));
      frag.appendChild(mosaic);
    }

    frag.appendChild(sectionTitle(I18n.t('detailsBtSectionTrackers')));
    const trackers = detail.tracker_statuses || [];
    if (!trackers.length) {
      frag.appendChild(UI.el('div', { class: 'hint', text: I18n.t('detailsBtTrackersEmpty') }));
    } else {
      const list = UI.el('div', { class: 'file-list' });
      trackers.forEach((t) => {
        let state = I18n.t('detailsBtTrackerIdle');
        if (t.status === 'working' || t.status === 'ok') {
          state = I18n.t('detailsBtTrackerWorking', { successes: t.successes || 0, failures: t.failures || 0 });
        } else if (t.status === 'error') {
          state = I18n.t('detailsBtTrackerError', {
            message: t.message || '', successes: t.successes || 0, failures: t.failures || 0,
          });
        }
        list.appendChild(UI.el('div', { class: 'file-row' }, [
          UI.el('span', { class: 'p', title: t.url, text: t.url }),
          UI.el('span', { class: 's', text: state }),
        ]));
      });
      frag.appendChild(list);
    }

    frag.appendChild(sectionTitle(I18n.t('detailsBtSectionPeers')));
    const peers = detail.peer_list || [];
    if (!peers.length) {
      frag.appendChild(UI.el('div', { class: 'hint', text: I18n.t('detailsBtPeersEmpty') }));
    } else {
      peers.forEach((p) => {
        frag.appendChild(UI.el('div', { class: 'peer-row' }, [
          UI.el('span', { class: 'addr', title: p.addr, text: p.addr }),
          UI.el('span', { text: I18n.t('detailsBtPeerInfo', {
            down: UI.fmtSpeed(p.down_bps),
            up: UI.fmtSpeed(p.up_bps),
            pieces: String(p.pieces || 0),
            total: String(p.pieces || 0),
            source: p.source || '',
          }) }),
        ]));
      });
    }

    frag.appendChild(sectionTitle(I18n.t('detailsBtSectionFiles')));
    const files = detail.files || [];
    const fileList = UI.el('div', { class: 'file-list' });
    files.forEach((f) => {
      const pct = f.length > 0 ? Math.floor((f.completed / f.length) * 100) : 0;
      fileList.appendChild(UI.el('div', { class: 'file-row' }, [
        UI.el('span', { class: 'p', title: f.path, text: f.path }),
        UI.el('span', { class: 's', text: I18n.t('detailsBtFileProgress', {
          done: UI.fmtBytes(f.completed), total: UI.fmtBytes(f.length), pct: pct,
        }) }),
      ]));
    });
    frag.appendChild(fileList);

    return frag;
  }

  function renderBasic(task) {
    const frag = document.createDocumentFragment();
    const pct = UI.taskProgress(task);
    const eta = task.eta_seconds > 0
      ? UI.fmtDuration(task.eta_seconds)
      : I18n.t('taskRowEtaUnknown');
    // 详情面板是「标签 + 值」两列，所以这里必须用**不含占位符**的纯标签；
    // "状态: {status}" 这类整句式文案只能整句用，不能拆成标签和值。
    frag.appendChild(kv([
      [I18n.t('web.labelUrl'), UI.el('span', { class: 'mono', text: task.url || '-' })],
      [I18n.t('web.labelProtocol'), task.protocol || '-'],
      [I18n.t('web.labelPath'), UI.el('span', { class: 'mono', text: task.save_path || '-' })],
      [I18n.t('web.labelTotal'), task.total_size > 0 ? UI.fmtBytes(task.total_size) : I18n.t('taskRowSizeUnknown')],
      [I18n.t('taskListHeaderStatus'), UI.statusText(task.status)],
      [I18n.t('web.taskProgress'), pct === null ? '-' : I18n.t('detailsProgress', {
        progress: (pct * 100).toFixed(1) + '%',
        downloaded: UI.fmtBytes(task.downloaded),
        total: UI.fmtBytes(task.total_size),
      })],
      [I18n.t('web.taskSpeed'), UI.fmtSpeed(currentSpeed)],
      [I18n.t('web.taskEta'), eta],
      [I18n.t('web.labelChunks'), String(task.chunk_count || 0)],
      [I18n.t('web.labelMinChunk'), UI.fmtBytes(task.min_chunk_size || 0)],
      [I18n.t('web.labelResume'), task.support_range ? I18n.t('detailsYes') : I18n.t('detailsNo')],
      [I18n.t('web.labelCreatedAt'), UI.fmtDateTime(task.created_at)],
      [I18n.t('web.labelCompletedAt'), UI.fmtDateTime(task.completed_at)],
      task.digest ? [I18n.t('web.labelDigest'), task.digest_algorithm + ':' + task.digest] : null,
      task.last_modified ? [I18n.t('web.labelLastModified'), task.last_modified] : null,
      task.etag ? [I18n.t('detailsETag'), task.etag] : null,
      task.error_message ? [I18n.t('web.labelError'), UI.el('span', { text: task.error_message })] : null,
      task.group ? [I18n.t('addTaskGroupLabel'), task.group] : null,
      task.download_limit_kib ? [I18n.t('addTaskDownloadLimitLabel'), task.download_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit')] : null,
      task.upload_limit_kib ? [I18n.t('addTaskUploadLimitLabel'), task.upload_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit')] : null,
    ]));

    const map = chunkMap(task);
    if (map) {
      frag.appendChild(sectionTitle(I18n.t('web.chunkMap')));
      frag.appendChild(map);
    }
    return frag;
  }

  async function refresh() {
    if (!current) return;
    UI.clear(body);
    body.appendChild(UI.el('div', { class: 'hint', text: I18n.t('web.loading') }));
    try {
      const fresh = await API.call('list', { filter: 'all', sort: 'created_desc' });
      const found = (fresh.tasks || []).filter((t) => t.id === current.id)[0];
      if (found) current = found;
      render();
      loadBtIfPossible();
    } catch (e) {
      UI.clear(body);
      body.appendChild(UI.el('div', { class: 'hint', text: e.message }));
    }
  }

  function isBt(task) {
    return !!task && (task.protocol === 'BT' || !!task.bt_file);
  }

  // btInfoAvailable 判断这个 BT 任务是不是在运行。调度器只为活动任务提供
  // 种子详情：不活动时调 bt_info 会拿到 500，界面上只剩一句英文报错。
  function btInfoAvailable(task) {
    if (!task) return false;
    return task.status === 'Downloading' || task.status === 'Seeding';
  }

  // loadBtIfPossible 按任务状态决定给不给种子详情：活动就真去查，不活动
  // 就写一句说明——查不到是正常状态，不该当成错误报给用户。
  function loadBtIfPossible() {
    const host = UI.$('detail-bt');
    if (!host) return;
    if (!isBt(current)) {
      UI.clear(host);
      return;
    }
    if (!btInfoAvailable(current)) {
      UI.clear(host);
      host.appendChild(UI.el('div', { class: 'hint', text: I18n.t('web.btNotActive') }));
      return;
    }
    loadBt();
  }

  async function loadBt() {
    if (!current) return;
    try {
      const detail = await API.call('bt_info', { task_id: current.id });
      const host = UI.$('detail-bt');
      if (!host) return;
      UI.clear(host);
      host.appendChild(btSection(detail));
    } catch (e) {
      const host = UI.$('detail-bt');
      if (host) {
        UI.clear(host);
        host.appendChild(UI.el('div', { class: 'hint', text: I18n.t('commonError') + ': ' + e.message }));
      }
    }
  }

  function render() {
    if (!current) return;
    UI.$('detail-title').textContent = I18n.t('detailsTitle', { name: UI.taskDisplayName(current) });
    UI.clear(body);
    body.appendChild(renderBasic(current));
    const host = UI.el('div', { id: 'detail-bt' });
    body.appendChild(host);
  }

  function stopPolling() {
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
  }

  function open(task, speed) {
    ensure();
    current = task;
    // 速度不在任务快照里（契约的 Task 没有速度字段），由调用方一并带进来。
    currentSpeed = speed || 0;
    render();
    // 非 BT 任务没有种子详情；没在运行的 BT 任务调度器也不给详情。
    loadBtIfPossible();
    const exportBtn = UI.$('btn-export-torrent');
    if (exportBtn) exportBtn.hidden = !isBt(current);
    stopPolling();
    // BT 详情是会变的：开着面板时定期刷新一次。
    timer = setInterval(() => {
      if (dlg.open && isBt(current) && btInfoAvailable(current)) loadBt();
    }, 3000);
    if (!dlg.open) dlg.showModal();
  }

  return { open };
})();
