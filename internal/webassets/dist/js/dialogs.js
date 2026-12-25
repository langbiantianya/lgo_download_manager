/* =====================================================================
   dialogs.js —— 新建/编辑任务对话框与任务详情面板
   ---------------------------------------------------------------------
   表单是**schema 驱动**的：字段规格写成一张表，渲染与取值都从表里走。
   加一个字段只要往表里加一行，不必改渲染逻辑；编辑态与新建态也只是
   字段集合不同。

   行为与桌面端（internal/ui/add_task_dialog.go、edit_task_dialog.go）
   对齐的关键点：
     - URL 变化后延迟 400ms 自动探测大小；批量（多链接）时不探测；
     - BT 源解析出文件清单供勾选；
     - 重复任务与同名文件冲突时给出「跳过 / 续传 / 覆盖」等选择；
     - 运行中、做种中或已有下载进度时锁定保存路径与线程数；
     - 按任务状态启用/禁用定时开始与定时暂停；运行中保存编辑不改任务状态；
     - 改动后的定时时间必须晚于当前时间，暂停时间必须晚于开始时间；
   ===================================================================== */

const TaskDialog = (() => {
  'use strict';

  // probeDebounce 是 URL 变化后等待多久才真正发起探测。连续键击时每敲
  // 一个字符就发一次探测请求，会在网络上打出一串无用的请求——这里等到
  // 用户停下来再探一次（与桌面端 probeDebounce 一致）。
  const probeDebounce = 400;

  // PRIORITIES 是调度优先级选项：0 普通 / 1 高 / 2 紧急。
  const PRIORITIES = [
    { value: 0, labelKey: 'addTaskPriorityNormal' },
    { value: 1, labelKey: 'addTaskPriorityHigh' },
    { value: 2, labelKey: 'addTaskPriorityUrgent' },
  ];

  // ADD_FIELDS 是「新建任务」对话框的字段，顺序与桌面端
  // internal/ui/add_task_dialog.go 的表单顺序一致：URL、大小预览、优先级、
  // 立即开始下载、定时开始/暂停、分组、上下行限速、镜像源、BT 选项、
  // 保存路径、认证信息。
  //
  // 桌面端新建对话框**没有**协议选择、UA/Cookies、代理与 FTP 被动模式
  // 输入框：协议由服务端按 URL 识别，UA/Cookies 取全局设置，代理与 FTP
  // 被动模式是全局设置项。这里同样不提供，避免两端语义分叉。
  const ADD_FIELDS = [
    { key: 'url', type: 'textarea', label: 'addTaskUrlLabel', placeholder: 'addTaskUrlPlaceholder', rows: 3 },
    { key: 'priority', type: 'select', label: 'addTaskPriorityLabel', options: PRIORITIES },
    { key: 'start_now', type: 'checkbox', label: 'addTaskStartNowCheck', hint: 'addTaskStartNowLabel' },
    { key: 'scheduled_start_at', type: 'datetime', label: 'addTaskScheduleStartLabel', hint: 'addTaskSchedulePickerHint' },
    { key: 'scheduled_stop_at', type: 'datetime', label: 'addTaskScheduleStopLabel', defaultValue: defaultScheduleStop },
    { key: 'group', type: 'text', label: 'addTaskGroupLabel', placeholder: 'addTaskGroupPlaceholder' },
    { key: 'download_limit_kib', type: 'number', label: 'addTaskDownloadLimitLabel', placeholder: 'addTaskLimitPlaceholder', unit: 'settingsDownloadLimitUnit' },
    { key: 'upload_limit_kib', type: 'number', label: 'addTaskUploadLimitLabel', placeholder: 'addTaskLimitPlaceholder', unit: 'settingsDownloadLimitUnit', hint: 'addTaskLimitHint' },
    { key: 'mirrors', type: 'textarea', label: 'addTaskMirrorsLabel', placeholder: 'addTaskMirrorsPlaceholder', rows: 2 },
    { key: 'bt_sequential', type: 'checkbox', label: 'addTaskBtSequentialCheck' },
    { key: 'bt_files', type: 'textarea', label: 'addTaskBtFilesLabel', placeholder: 'addTaskBtFilesPlaceholder', rows: 2 },
    { key: 'save_path', type: 'text', label: 'addTaskSavePathLabel' },
    { key: 'auth.username', type: 'text', label: 'taskAuthUsernameLabel' },
    { key: 'auth.password', type: 'password', label: 'taskAuthPasswordLabel' },
    { key: 'auth.referer', type: 'text', label: 'taskAuthRefererLabel' },
    { key: 'auth.headers', type: 'textarea', label: 'taskAuthHeadersLabel', placeholder: 'taskAuthHeadersPlaceholder', rows: 2 },
    { key: 'auth.insecure_skip_verify', type: 'checkbox', label: 'taskAuthInsecureTLSLabel' },
  ];

  // EDIT_FIELDS 是「编辑任务」对话框的字段，顺序与桌面端
  // internal/ui/edit_task_dialog.go 一致：保存路径、线程数、优先级、定时
  // 开始/暂停、分组、上下行限速、镜像源、UA/Cookies、认证信息。
  //
  // 与桌面端一致，编辑态不暴露协议与代理：协议不可改，代理字段从任务
  // 原有的认证信息里保留（提交时原样带回）。
  const EDIT_FIELDS = [
    { key: 'save_path', type: 'text', label: 'addTaskSavePathLabel' },
    { key: 'chunk_count', type: 'number', label: 'editTaskThreadsLabel', min: 1 },
    { key: 'priority', type: 'select', label: 'addTaskPriorityLabel', options: PRIORITIES },
    { key: 'scheduled_start_at', type: 'datetime', label: 'addTaskScheduleStartLabel', hint: 'addTaskSchedulePickerHint' },
    { key: 'scheduled_stop_at', type: 'datetime', label: 'addTaskScheduleStopLabel', defaultValue: defaultScheduleStop },
    { key: 'group', type: 'text', label: 'addTaskGroupLabel', placeholder: 'addTaskGroupPlaceholder' },
    { key: 'download_limit_kib', type: 'number', label: 'addTaskDownloadLimitLabel', placeholder: 'addTaskLimitPlaceholder', unit: 'settingsDownloadLimitUnit' },
    { key: 'upload_limit_kib', type: 'number', label: 'addTaskUploadLimitLabel', placeholder: 'addTaskLimitPlaceholder', unit: 'settingsDownloadLimitUnit', hint: 'addTaskLimitHint' },
    { key: 'mirrors', type: 'textarea', label: 'addTaskMirrorsLabel', placeholder: 'addTaskMirrorsPlaceholder', rows: 2 },
    { key: 'bt_trackers', type: 'textarea', label: 'editTaskTrackersLabel', placeholder: 'editTaskTrackersPlaceholder', rows: 2 },
    { key: 'auth.user_agent', type: 'text', label: 'editTaskUserAgentLabel' },
    { key: 'auth.cookies', type: 'text', label: 'editTaskCookiesLabel' },
    { key: 'auth.username', type: 'text', label: 'taskAuthUsernameLabel' },
    { key: 'auth.password', type: 'password', label: 'taskAuthPasswordLabel' },
    { key: 'auth.referer', type: 'text', label: 'taskAuthRefererLabel' },
    { key: 'auth.headers', type: 'textarea', label: 'taskAuthHeadersLabel', placeholder: 'taskAuthHeadersPlaceholder', rows: 2 },
    { key: 'auth.insecure_skip_verify', type: 'checkbox', label: 'taskAuthInsecureTLSLabel' },
  ];

  // fieldVisible 判断某字段在当前形态下是否显示。桌面端用 ui.Show 做
  // 同样的事情：镜像源只在「单条非 BT」时出现，BT 选项只在「单条 BT 链
  // 接」时出现，线程数与镜像源只在非 BT 任务里出现。
  function fieldVisible(key, ctx) {
    switch (key) {
      case 'mirrors':
        return ctx.mode === 'add' ? (ctx.urlCount === 1 && !ctx.isBT) : !ctx.isBT;
      case 'bt_sequential':
      case 'bt_files':
        return ctx.mode === 'add' && ctx.urlCount === 1 && ctx.isBT;
      case 'bt_trackers':
        return ctx.mode === 'edit' && ctx.isBT;
      case 'chunk_count':
        return ctx.mode === 'edit' && !ctx.isBT;
      default:
        return true;
    }
  }


  let dlg = null;
  let form = null;
  let fieldsHost = null;
  let footHost = null;
  let mode = 'add';
  let current = null;
  const inputs = {};
  const controls = {};

  // probeTimer 是 URL 变化后等待多久才真正发起探测的定时器；probeSeq 给
  // 每次探测编号，只有最后一次探测的结果会被采纳（慢响应不能覆盖新值）。
  let probeTimer = null;
  let probeSeq = 0;

  // btPreview 是探测出的 BT 文件清单（路径 + 字节数 + 勾选状态）。
  let btPreview = null;
  let sizeText = null;
  let submitText = null;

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

  // onFormSubmit 按被点按钮的 value 分派：cancel / add / edit。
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
    return mode === 'add' ? 'add' : 'edit';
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

  // parseURLs 解析 URL 输入框：每行一个链接，去掉空行与重复项（与桌面端
  // parseDownloadURLs 一致）。
  function parseURLs(raw) {
    const seen = Object.create(null);
    const out = [];
    String(raw || '').split('\n').forEach((line) => {
      const text = line.trim();
      if (!text) return;
      if (seen[text]) return;
      seen[text] = true;
      out.push(text);
    });
    return out;
  }

  // isBTUrl 报告链接是否是 BitTorrent 来源（磁力链接或 .torrent）。
  function isBTUrl(url) {
    const text = String(url || '').trim();
    if (/^magnet:/i.test(text)) return true;
    return /\.torrent(\?|#|$)/i.test(text);
  }

  // buildAuth 从表单值拼出契约里的 AuthOptions。
  //
  // 代理相关字段不在任务对话框里暴露（桌面端同样如此）：新建时用全局
  // 设置的空值（服务端按全局代理配置生效），编辑时保留任务原有的代理
  // 设置——桌面端 decodeTaskAuth 也是保留原值、只覆盖可见的那几项。
  function buildAuth(v, base) {
    const prev = base || {};
    return {
      username: v['auth.username'] || '',
      password: v['auth.password'] || '',
      user_agent: v['auth.user_agent'] || '',
      cookies: v['auth.cookies'] || '',
      referer: v['auth.referer'] || '',
      headers: v['auth.headers'] || '',
      insecure_skip_verify: !!v['auth.insecure_skip_verify'],
      ftp_passive: !!prev.ftp_passive,
      proxy_mode: prev.proxy_mode || 'system',
      proxy_url: prev.proxy_url || '',
      proxy_bypass: prev.proxy_bypass || '',
      proxy_auto_config_url: prev.proxy_auto_config_url || '',
    };
  }

  // defaultScheduleStop 返回定时暂停勾选「启用」时的默认本地时间：已设定时
  // 开始时取开始后 1 小时，否则取当前时间后 2 小时（对齐桌面端 fallback）。
  function defaultScheduleStop() {
    const startRaw = inputs.scheduled_start_at && inputs.scheduled_start_at.value;
    const startIso = startRaw ? UI.parseLocalInput(startRaw) : null;
    const baseMs = startIso ? new Date(startIso).getTime() + 3600000 : Date.now() + 2 * 3600000;
    return UI.fmtLocalInput(new Date(baseMs).toISOString());
  }

  // buildSchedule 解析定时字段并做与桌面端 parseTaskScheduleFields 相同
  // 的校验：改动后的非空时间必须晚于当前时间，暂停时间必须晚于开始时间。
  // 编辑任务时，未改动的原计划直接沿用原值（窗口打开后原计划刚好过期也
  // 不会阻断其它字段保存；被状态禁用而原样提交的计划同样不受影响）。
  function buildSchedule(v, task) {
    const out = {};
    const now = Date.now();
    const start = String(v.scheduled_start_at || '').trim();
    const stop = String(v.scheduled_stop_at || '').trim();
    const origStart = task ? UI.fmtLocalInput(task.scheduled_start_at) : '';
    const origStop = task ? UI.fmtLocalInput(task.scheduled_stop_at) : '';
    const startChanged = start !== origStart;
    const stopChanged = stop !== origStop;
    let startAt = null;
    let stopAt = null;
    if (start) {
      startAt = startChanged ? UI.parseLocalInput(start) : (task && task.scheduled_start_at);
      if (!startAt) throw new Error(I18n.t('taskScheduleInvalidFormat'));
      if (startChanged && new Date(startAt).getTime() <= now) throw new Error(I18n.t('taskScheduleStartPast'));
      out.scheduled_start_at = startChanged ? startAt : task.scheduled_start_at;
    }
    if (stop) {
      stopAt = stopChanged ? UI.parseLocalInput(stop) : (task && task.scheduled_stop_at);
      if (!stopAt) throw new Error(I18n.t('taskScheduleInvalidFormat'));
      if (stopChanged && new Date(stopAt).getTime() <= now) throw new Error(I18n.t('taskScheduleStopPast'));
      if (startAt && new Date(stopAt).getTime() <= new Date(startAt).getTime()) {
        throw new Error(I18n.t('taskScheduleStopBeforeStart'));
      }
      out.scheduled_stop_at = stopChanged ? stopAt : task.scheduled_stop_at;
    }
    return out;
  }


  // rows 记录每个字段对应的 DOM 行，供条件显隐时切换。
  const rows = {};

  // renderFields 渲染对话框的全部字段。
  //
  // 新建与编辑用同一套渲染逻辑，字段集合不同（ADD_FIELDS / EDIT_FIELDS）。
  // 与桌面端一致：新建时按 URL 形态条件显隐（镜像源只在单条非 BT 时出现、
  // BT 选项只在单条 BT 链接时出现），编辑时按任务类型显隐（线程数与镜像
  // 源只在非 BT 任务出现、任务级 tracker 只在 BT 任务出现）。
  function renderFields() {
    UI.clear(fieldsHost);
    UI.clear(footHost);
    Object.keys(inputs).forEach((k) => delete inputs[k]);
    Object.keys(controls).forEach((k) => delete controls[k]);
    Object.keys(rows).forEach((k) => delete rows[k]);
    btPreview = null;
    sizeText = null;
    submitText = null;

    const task = current || {};
    const specs = mode === 'add' ? ADD_FIELDS : EDIT_FIELDS;

    const basic = specs.filter((s) => s.key.indexOf('auth.') !== 0);
    const auth = specs.filter((s) => s.key.indexOf('auth.') === 0);

    const basicBox = UI.el('fieldset', {}, [UI.el('legend', { text: I18n.t('webSectionBasic') })]);
    basic.forEach((spec) => {
      const built = buildField(spec, readTaskValue(task, spec.key));
      inputs[spec.key] = built.input;
      controls[spec.key] = built.setDisabled;
      rows[spec.key] = built.row;
      basicBox.appendChild(built.row);
    });

    // 「文件大小」是探测结果预览（桌面端 add_task_dialog 的 sizeText 行）。
    if (mode === 'add') {
      sizeText = UI.el('span', { class: 'muted', text: '' });
      basicBox.appendChild(UI.el('div', { class: 'row' }, [
        UI.el('label', { text: I18n.t('addTaskSizeLabel') }),
        UI.el('div', { class: 'control' }, [sizeText]),
      ]));
    }

    const authBox = UI.el('fieldset', {}, [UI.el('legend', { text: I18n.t('webSectionAuth') })]);
    auth.forEach((spec) => {
      const built = buildField(spec, readTaskValue(task, spec.key));
      inputs[spec.key] = built.input;
      controls[spec.key] = built.setDisabled;
      rows[spec.key] = built.row;
      authBox.appendChild(built.row);
    });

    fieldsHost.appendChild(basicBox);
    fieldsHost.appendChild(authBox);

    // 底部按钮：取消 + 主按钮。主按钮的文案随「立即开始下载」与定时开始
    // 变化（桌面端 add_task_dialog 的 PrimaryButton 同一套规则）。
    footHost.appendChild(UI.el('button', {
      type: 'submit', class: 'btn', value: 'cancel', text: I18n.t('addTaskCancel'),
    }));
    if (mode === 'add') {
      footHost.appendChild(UI.el('button', {
        type: 'submit', class: 'btn primary', value: 'add', text: I18n.t('addTaskAddOnly'),
      }));
      submitText = UI.el('div', { class: 'submit-text' });
    } else {
      footHost.appendChild(UI.el('button', {
        type: 'submit', class: 'btn primary', value: 'edit', text: I18n.t('editTaskSave'),
      }));
    }
    if (submitText) fieldsHost.appendChild(submitText);

    applyVisibility();
    updatePrimaryLabel();

    if (mode === 'add' && inputs.url) {
      // URL 变化后延迟自动探测：连续键击时只探最后一次（桌面端同样是
      // 400ms 防抖 + 只采纳最后一次结果）。
      inputs.url.addEventListener('input', scheduleProbe);
      // 「选择本地种子…」：桌面端在 URL 旁边有这个按钮，挑的是**服务端**
      // 上的种子文件；Web 端的文件在客户端机器上，引擎读不到，因此改成
      // 上传到服务端后把返回的本地路径填进 URL 输入框——后续的 BT 预览、
      // 勾选文件等流程与桌面端完全一致。
      const pickBtn = UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('addTaskPickTorrent'),
        onclick: pickLocalTorrent,
      });
      const urlRow = rows['url'];
      if (urlRow) {
        urlRow.querySelector('.control').appendChild(pickBtn);
      }
    }
    if (inputs.start_now) {
      inputs.start_now.addEventListener('change', updatePrimaryLabel);
    }
    if (inputs.scheduled_start_at) {
      inputs.scheduled_start_at.addEventListener('input', updatePrimaryLabel);
    }
  }

  // updatePrimaryLabel 按「立即开始下载」与定时开始刷新主按钮文案：
  // 勾了立即开始且没设定时开始时是「开始下载」，否则是「仅添加」。
  function updatePrimaryLabel() {
    if (mode !== 'add') return;
    const btn = footHost.querySelector('button[value="add"]');
    if (!btn) return;
    const startNow = inputs.start_now ? inputs.start_now.checked : false;
    const scheduled = inputs.scheduled_start_at ? String(inputs.scheduled_start_at.value || '').trim() : '';
    btn.textContent = (startNow && !scheduled) ? I18n.t('addTaskStart') : I18n.t('addTaskAddOnly');
  }

  // ctx 返回当前对话框的形态上下文：URL 条数与是否 BT。
  function ctx() {
    const urls = mode === 'add' ? parseURLs(inputs.url ? inputs.url.value : '') : [];
    return {
      mode: mode,
      urlCount: urls.length,
      isBT: mode === 'add'
        ? (urls.length === 1 && isBTUrl(urls[0]))
        : UI.isBTTask(current || {}),
    };
  }

  // applyVisibility 按当前形态切换字段行的显隐。隐藏的行仍留在 DOM 里，
  // 提交时按「当前形态」决定是否带出对应值。
  function applyVisibility() {
    const c = ctx();
    Object.keys(rows).forEach((key) => {
      rows[key].hidden = !fieldVisible(key, c);
    });
  }

  // readTaskValue 从任务对象里取出字段初值。
  function readTaskValue(task, key) {
    if (key.indexOf('auth.') === 0) {
      const auth = task.auth_data ? parseAuthData(task.auth_data) : {};
      const name = key.slice(5);
      return auth[name] !== undefined && auth[name] !== null ? auth[name] : '';
    }
    if (key === 'scheduled_start_at') return UI.fmtLocalInput(task.scheduled_start_at);
    if (key === 'scheduled_stop_at') return UI.fmtLocalInput(task.scheduled_stop_at);
    if (key === 'bt_files') return (task.bt_files || []).join('\n');
    if (key === 'bt_trackers') return (task.bt_trackers || []).join('\n');
    if (key === 'mirrors') return (task.mirrors || []).join('\n');
    if (key === 'priority') return task.priority || 0;
    return task[key] !== undefined ? task[key] : '';
  }

  // parseAuthData 解析任务上的 auth_data。
  //
  // 存进库里的是 internal/protocol.AuthOptions 的 JSON：那个结构体没有
  // json tag，键是 Go 字段名（Username / UserAgent / ProxyMode …），其中
  // ProxyMode 还是整数枚举。桌面端 decodeTaskAuth 同样按这套键名解析，
  // 这里必须一致——按小写键名解析会读不到任何值，编辑任务时就会把原有
  // 的 UA、Cookies 与账号信息清空。
  function parseAuthData(raw) {
    if (!raw) return {};
    let parsed;
    try {
      parsed = JSON.parse(raw);
    } catch (e) {
      return {};
    }
    if (!parsed || typeof parsed !== 'object') return {};

    const pick = (...names) => {
      for (let i = 0; i < names.length; i++) {
        const v = parsed[names[i]];
        if (v !== undefined && v !== null) return v;
      }
      return '';
    };

    const mode = pick('ProxyMode', 'proxy_mode');
    return {
      username: pick('Username', 'username'),
      password: pick('Password', 'password'),
      user_agent: pick('UserAgent', 'user_agent'),
      cookies: pick('Cookies', 'cookies'),
      referer: pick('Referer', 'referer'),
      headers: pick('Headers', 'headers'),
      ftp_passive: !!pick('FTPPassive', 'ftp_passive'),
      insecure_skip_verify: !!pick('InsecureSkipVerify', 'insecure_skip_verify'),
      proxy_mode: proxyModeText(mode),
      proxy_url: pick('ProxyURL', 'proxy_url'),
      proxy_bypass: pick('ProxyBypass', 'proxy_bypass'),
      proxy_auto_config_url: pick('ProxyAutoConfigURL', 'proxy_auto_config_url'),
    };
  }

  // proxyModeText 把代理模式归一成契约里的字符串取值。
  // 库里存的是整数枚举（0 系统 / 1 关闭 / 2 手动），契约层用字符串。
  function proxyModeText(value) {
    if (typeof value === 'number') {
      if (value === 1) return 'disabled';
      if (value === 2) return 'manual';
      return 'system';
    }
    const text = String(value || '').toLowerCase();
    if (text === 'disabled' || text === 'off' || text === 'none') return 'disabled';
    if (text === 'manual' || text === 'custom') return 'manual';
    return 'system';
  }

  // pickLocalTorrent 让用户挑一个本地 .torrent 文件：上传到服务端后把
  // 返回的本地路径填进 URL 输入框，随后的自动探测会解析出种子文件清单。
  function pickLocalTorrent() {
    const picker = UI.el('input', { type: 'file', accept: '.torrent,application/x-bittorrent' });
    picker.addEventListener('change', async () => {
      const file = picker.files && picker.files[0];
      if (!file) return;
      try {
        const res = await API.uploadTorrent(file);
        if (!res || !res.path) {
          UI.toast(I18n.t('webError'), 'bad');
          return;
        }
        inputs.url.value = res.path;
        scheduleProbe();
      } catch (e) {
        UI.toast(e.message || I18n.t('webError'), 'bad');
      }
    });
    picker.click();
  }

  // scheduleProbe 在 URL 变化后安排一次探测：等用户停下来再探，避免连续
  // 键击时打出一串无用请求（桌面端 probeDebounce 同一套做法）。
  function scheduleProbe() {
    applyVisibility();
    if (probeTimer) clearTimeout(probeTimer);
    probeTimer = setTimeout(() => {
      probeTimer = null;
      runProbe();
    }, probeDebounce);
  }

  // runProbe 探测当前 URL：拿到总大小与（BT 的）文件清单。
  //
  // 与桌面端一致：批量（多链接）时不探测——一次探测只能覆盖一条链接，
  // 批量场景探测结果没有意义。
  async function runProbe() {
    const urls = parseURLs(inputs.url ? inputs.url.value : '');
    if (urls.length !== 1) {
      setSizeText(urls.length > 1 ? I18n.t('addTaskMultiple', { count: String(urls.length) }) : '');
      btPreview = null;
      renderBtPreview();
      return;
    }
    const seq = ++probeSeq;
    const url = urls[0];
    try {
      const res = await API.call('probe', { url: url });
      if (seq !== probeSeq) return;   // 早先发起的探测可能回来得更晚
      if (res.total_size > 0) setSizeText(UI.fmtBytes(res.total_size));
      else setSizeText('');
      // 与桌面端一致：探测拿到文件名后，如果保存路径还是空的，就用
      // 「默认保存目录 + 文件名」回填。
      if (mode === 'add' && inputs.save_path && !String(inputs.save_path.value || '').trim()) {
        const name = res.filename || res.bt_name || '';
        if (name) {
          const dir = (App && App.getSettings && App.getSettings()) ?
            String(App.getSettings().default_save_dir || '').replace(/\/+$/, '') : '';
          inputs.save_path.value = dir ? dir + '/' + name : name;
        }
      }
      btPreview = (res.bt_files && res.bt_files.length) ? res.bt_files : null;
      renderBtPreview();
    } catch (e) {
      if (seq !== probeSeq) return;
      setSizeText('');
      btPreview = null;
      renderBtPreview();
    }
  }

  // setSizeText 写「文件大小」那一行。
  function setSizeText(text) {
    if (sizeText) sizeText.textContent = text || '';
  }

  // renderBtPreview 渲染种子文件清单（可勾选）与全选/全不选按钮。
  //
  // 桌面端 btFilesField 有三种状态：解析中 / 就绪（可勾选）/ 不可用（退回
  // 手动填写路径）。这里对应三种：没有预览数据时显示手动输入框，有预览时
  // 显示勾选列表。
  function renderBtPreview() {
    const old = UI.$('bt-preview');
    if (old && old.parentNode) old.parentNode.removeChild(old);
    if (mode !== 'add') return;
    if (!rows['bt_files']) return;
    // 非 BT 链接没有文件清单预览：保持隐藏，也不画「不可用」那一块，
    // 免得普通 HTTP 任务下面多出一段种子相关的提示。
    if (!ctx().isBT) {
      rows['bt_files'].hidden = true;
      btPreview = null;
      return;
    }

    const box = UI.el('div', { class: 'row stack', id: 'bt-preview' });
    if (!btPreview || !btPreview.length) {
      // 没有预览数据：让用户手动填要下载的文件路径（桌面端的不可用态）。
      const input = inputs.bt_files;
      box.appendChild(UI.el('label', { text: I18n.t('addTaskBtFilesLabel') }));
      box.appendChild(UI.el('div', { class: 'control' }, [input]));
      box.appendChild(UI.el('div', { class: 'desc', text: I18n.t('addTaskBtPreviewUnavailable') }));
      rows['bt_files'].hidden = true;
      fieldsHost.appendChild(box);
      return;
    }

    rows['bt_files'].hidden = true;
    const list = UI.el('div', { class: 'file-list' });
    const boxes = [];
    btPreview.forEach((f) => {
      const box = UI.el('input', { type: 'checkbox' });
      box.checked = true;
      boxes.push({ box: box, path: f.path });
      list.appendChild(UI.el('div', { class: 'file-row' }, [
        box,
        UI.el('span', { class: 'p', title: f.path, text: f.path }),
        UI.el('span', { class: 's', text: UI.fmtBytes(f.length) }),
      ]));
    });

    const sync = () => {
      const picked = boxes.filter((b) => b.box.checked).map((b) => b.path);
      inputs.bt_files.value = picked.join('\n');
    };
    const setAll = (on) => {
      boxes.forEach((b) => { b.box.checked = on; });
      sync();
    };
    boxes.forEach((b) => b.box.addEventListener('change', sync));

    const total = btPreview.reduce((sum, f) => sum + (f.length || 0), 0);
    box.appendChild(UI.el('label', {
      text: I18n.t('addTaskBtPreviewSummary', { count: String(btPreview.length), size: UI.fmtBytes(total) }),
    }));
    box.appendChild(UI.el('div', { class: 'control' }, [
      UI.el('button', { type: 'button', class: 'btn', text: I18n.t('addTaskBtSelectAll'), onclick: () => setAll(true) }),
      UI.el('button', { type: 'button', class: 'btn', text: I18n.t('addTaskBtSelectNone'), onclick: () => setAll(false) }),
    ]));
    box.appendChild(list);
    fieldsHost.appendChild(box);
    sync();
  }

  // selectedBtFiles 返回本次提交要下载的种子内文件列表。
  //
  // 与桌面端 selectedBTFiles 一致：全部勾选时返回空列表（表示下载种子内
  // 全部文件），一个都没勾时报错。
  function selectedBtFiles() {
    if (!btPreview || !btPreview.length) {
      return splitLines(inputs.bt_files ? inputs.bt_files.value : '');
    }
    // 勾选状态保存在 DOM 里的复选框上，这里按顺序读回来。
    const list = UI.$('bt-preview');
    const rowsIn = list ? list.querySelectorAll('.file-row') : [];
    const chosen = [];
    btPreview.forEach((f, i) => {
      const row = rowsIn[i];
      const box = row && row.querySelector('input[type="checkbox"]');
      if (box && box.checked) chosen.push(f.path);
    });
    if (!chosen.length) throw new Error(I18n.t('addTaskBtFilesRequired'));
    if (chosen.length === btPreview.length) return [];
    return chosen;
  }

  // taskEditLocked 报告保存路径/线程数是否锁定：任务运行、准备中、做种中
  // 或已有下载进度时不可修改（与桌面端 taskEditLocked 同一套判定）。
  function taskIsPreparing(task) {
    if (!task || task.status !== 'Pending') return false;
    return typeof App !== 'undefined' && App && typeof App.isPreparing === 'function' && !!App.isPreparing(task.id);
  }

  function taskEditLocked(task) {
    if (!task) return false;
    if (task.status === 'Downloading' || task.status === 'Seeding') return true;
    if (taskIsPreparing(task)) return true;
    if (task.downloaded > 0) return true;
    const chunks = task.chunk_progress || [];
    for (let i = 0; i < chunks.length; i++) {
      if (chunks[i] > 0) return true;
    }
    return false;
  }

  // scheduleStartAllowed / scheduleStopAllowed 与桌面端同一套状态判定：
  // 定时开始只对等待中/暂停任务生效；定时暂停对等待中、下载中、暂停中与
  // 做种中任务有实际语义。
  function scheduleStartAllowed(task) {
    const st = task && task.status;
    return st === 'Pending' || st === 'Paused';
  }

  function scheduleStopAllowed(task) {
    const st = task && task.status;
    return st === 'Pending' || st === 'Downloading' || st === 'Paused' || st === 'Seeding';
  }

  // setFieldDisabled 切换字段控件可用状态，并按需显示状态说明。
  function setFieldDisabled(key, disabled, hintKey) {
    if (controls[key]) controls[key](disabled);
    const row = rows[key];
    if (!row) return;
    let hint = row.querySelector('.edit-disabled-hint');
    if (disabled && hintKey) {
      if (!hint) {
        hint = UI.el('div', { class: 'desc edit-disabled-hint' });
        row.appendChild(hint);
      }
      hint.textContent = I18n.t(hintKey);
    } else if (hint) {
      hint.parentNode.removeChild(hint);
    }
  }

  // applyEditCapabilities 按任务状态动态启用/禁用编辑项；禁用项保持原值，
  // 保存时不会改动对应字段，也不会影响任务当前状态。
  function applyEditCapabilities(task) {
    const locked = taskEditLocked(task);
    setFieldDisabled('save_path', locked);
    setFieldDisabled('chunk_count', locked);
    setFieldDisabled('scheduled_start_at', !scheduleStartAllowed(task), 'editTaskScheduleStartLockedHint');
    setFieldDisabled('scheduled_stop_at', !scheduleStopAllowed(task), 'editTaskScheduleStopLockedHint');
    if (locked) {
      fieldsHost.appendChild(UI.el('div', { class: 'desc', text: I18n.t('editTaskLockedHint') }));
    }
  }

  // submit 提交表单。
  //
  // 新建：支持一次填多个链接（批量添加），逐条建任务；「立即开始下载」勾
  // 选且没有定时开始时才创建后立刻开始下载（桌面端同一套规则）。
  // 编辑：运行中的任务也能保存可编辑字段，但不会改变任务当前状态；不可
  // 编辑项已按状态禁用并按原值带回。
  async function submit(action) {
    const v = readValues();

    if (mode === 'add') {
      const urls = parseURLs(v.url);
      if (!urls.length) {
        UI.toast(I18n.t('addTaskRequired'), 'bad');
        return;
      }
      if (!String(v.save_path || '').trim()) {
        UI.toast(I18n.t('editTaskEmptyPath'), 'bad');
        return;
      }
      let schedule;
      try {
        schedule = buildSchedule(v);
      } catch (e) {
        UI.toast(e.message, 'bad');
        return;
      }

      const startNow = !!v.start_now && !schedule.scheduled_start_at;
      const isBT = urls.length === 1 && isBTUrl(urls[0]);
      let btFiles = [];
      if (isBT) {
        try {
          btFiles = selectedBtFiles();
        } catch (e) {
          UI.toast(e.message, 'bad');
          return;
        }
      }

      const base = {
        save_path: String(v.save_path || '').trim(),
        priority: Number(v.priority) || 0,
        mirrors: isBT ? [] : splitLines(v.mirrors),
        bt_files: btFiles,
        bt_sequential: isBT ? !!v.bt_sequential : false,
        auth: buildAuth(v),
        group: String(v.group || '').trim(),
        download_limit_kib: Number(v.download_limit_kib) || 0,
        upload_limit_kib: Number(v.upload_limit_kib) || 0,
      };
      Object.keys(schedule).forEach((k) => { base[k] = schedule[k]; });

      try {
        const failures = [];
        let added = 0;
        for (let i = 0; i < urls.length; i++) {
          const url = urls[i];
          if (submitText) {
            submitText.textContent = I18n.t('addTaskSubmitting', {
              done: String(i + 1), total: String(urls.length),
            });
          }
          const payload = Object.assign({}, base, { url: url });
          const task = await API.call('add', payload);
          added++;
          if (startNow && task && task.id) {
            await API.call('start', { id: task.id });
          }
        }
        if (failures.length) {
          UI.toast(failures.join('\n'), 'bad');
          return;
        }
        UI.toast(I18n.t('webTaskAdded'));
        submitResult = true;
        dlg.close();
        if (App && App.onTaskChanged) App.onTaskChanged();
      } catch (e) {
        UI.toast(e.message || I18n.t('webError'), 'bad');
      }
      return;
    }

    // ---- 编辑 ----
    const task = current || {};
    const savePath = String(v.save_path || '').trim();
    if (!savePath) {
      UI.toast(I18n.t('editTaskEmptyPath'), 'bad');
      return;
    }
    const isBT = UI.isBTTask(task);
    let chunkCount = Number(task.chunk_count) || 0;
    if (!isBT) {
      chunkCount = Number(v.chunk_count) || 0;
      if (chunkCount <= 0) {
        UI.toast(I18n.t('editTaskThreadsInvalid'), 'bad');
        return;
      }
    }
    let schedule;
    try {
      schedule = buildSchedule(v, task);
    } catch (e) {
      UI.toast(e.message, 'bad');
      return;
    }

    try {
      const payload = {
        id: task.id,
        save_path: savePath,
        chunk_count: chunkCount,
        priority: Number(v.priority) || 0,
        mirrors: isBT ? [] : splitLines(v.mirrors),
        bt_trackers: isBT ? splitLines(v.bt_trackers) : [],
        auth: buildAuth(v, parseAuthData(task.auth_data)),
        group: String(v.group || '').trim(),
        download_limit_kib: Number(v.download_limit_kib) || 0,
        upload_limit_kib: Number(v.upload_limit_kib) || 0,
      };
      Object.keys(schedule).forEach((k) => { payload[k] = schedule[k]; });
      await API.call('edit_task', payload);
      UI.toast(I18n.t('webSuccess'));
      submitResult = true;
      dlg.close();
      if (App && App.onTaskChanged) App.onTaskChanged();
    } catch (e) {
      UI.toast(e.message || I18n.t('webError'), 'bad');
    }
  }

  let resolveOpen = null;
  let submitResult = false;

  function open(m, task, prefill) {
    ensure();
    mode = m || 'add';
    current = task || null;
    UI.$('task-dlg-title').textContent = mode === 'add'
      ? I18n.t('addTaskWindowTitle')
      : I18n.t('editTaskTitle');
    renderFields();
    if (mode === 'edit') applyEditCapabilities(current || {});

    if (prefill && prefill.url && inputs.url) {
      inputs.url.value = prefill.url;
      scheduleProbe();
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
    dlg.addEventListener('close', clearPieceObservers);
    // 底部左侧放任务操作（状态操作互斥 + 复制/导出工具），右侧放刷新与关闭。
    const foot = dlg.querySelector('.dlg-foot');
    footActions = UI.el('div', { class: 'foot-actions' });
    foot.insertBefore(footActions, foot.firstChild);
  }

  async function copyLink() {
    if (!current) return;
    const ok = await UI.copyText(current.url || '');
    UI.toast(ok ? I18n.t('webCopied') : I18n.t('webCopyFailed'), ok ? 'ok' : 'bad');
  }

  async function runAction(action) {
    if (!current || busy) return;
    const id = current.id;
    if (action === 'redownload') {
      const choice = await UI.confirmDialog({
        title: I18n.t('taskRowActionRedownload'),
        message: I18n.t('webTaskRedownloadConfirm'),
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
  async function exportTorrent(task) {
    if (!task) return;
    try {
      const res = await API.call('export_torrent', { id: task.id });
      const bin = atob(res.data || '');
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      const blob = new Blob([bytes], { type: 'application/x-bittorrent' });
      const url = URL.createObjectURL(blob);
      // save_path 可能已带 .torrent 后缀，先剥掉再拼，避免出现 foo.torrent.torrent。
      const base = (UI.baseName(task.save_path) || task.id || 'task').replace(/\.torrent$/i, '');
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

  // 与桌面端 pieceMosaic 一致：基准格子 16 DIP、缝隙取步距的 1/5、高度上限 180px。
  const PIECE_BASE_CELL = 16;
  const PIECE_MAX_HEIGHT = 180;
  const pieceObservers = new Set();

  function clearPieceObservers() {
    pieceObservers.forEach((ro) => ro.disconnect());
    pieceObservers.clear();
  }

  // pieceGridLayout 与桌面端 layoutPieceGrid 同一套几何：每行从左往右铺满宽度，
  // 格子保持正方形；高度不够时二分最大可容纳行数来缩小格子，而不是裁掉尾部。
  function pieceGridLayout(w, n) {
    const maxH = PIECE_MAX_HEIGHT - 1; // 留 1px 余量给浏览器子像素行高取整
    const makeGrid = (cols, rows) => {
      const pitch = w / (cols - 0.2);
      const gap = pitch / 5;
      return { cols, rows, gap, height: rows * pitch - gap };
    };
    if (n <= 0 || w <= 0) return { cols: 1, rows: 0, gap: 0, height: 0 };
    const cols0 = Math.max(1, Math.round(w / (PIECE_BASE_CELL * 1.25)));
    const rows0 = Math.ceil(n / cols0);
    const initial = makeGrid(cols0, rows0);
    if (initial.height <= maxH) return initial;
    let lo = 1;
    let hi = rows0;
    while (lo < hi) {
      const mid = Math.floor((lo + hi + 1) / 2);
      const cols = Math.ceil(n / mid);
      if (makeGrid(cols, mid).height <= maxH) lo = mid;
      else hi = mid - 1;
    }
    return makeGrid(Math.ceil(n / lo), lo);
  }

  function applyPieceGrid(wrap) {
    const w = wrap.clientWidth;
    if (w <= 0) return;
    const g = pieceGridLayout(w, Number(wrap.dataset.count) || 0);
    const gap = g.gap.toFixed(3) + 'px';
    wrap.style.gridTemplateColumns = 'repeat(' + g.cols + ', minmax(0, 1fr))';
    wrap.style.columnGap = gap;
    wrap.style.rowGap = gap;
  }

  function observePieceGrid(wrap) {
    if (typeof ResizeObserver !== 'function') {
      applyPieceGrid(wrap);
      return;
    }
    const ro = new ResizeObserver(() => {
      if (!wrap.isConnected) {
        ro.disconnect();
        pieceObservers.delete(ro);
        return;
      }
      applyPieceGrid(wrap);
    });
    ro.observe(wrap);
    pieceObservers.add(ro);
  }

  // heatMap 画 BT 分片热力图（值 0-255）。后端最多传 1024 个聚合桶，
  // 这里按真实分片总数 totalPieces 展开成「一片一格」，与桌面端格子数一致。
  // verified 模式画已校验完整分片，配色用 --ok 与进度热力图区分。
  function heatMap(buckets, verified, totalPieces) {
    // []uint8 经 Go encoding/json 序列化为 base64 字符串，先解码回字节数组。
    if (typeof buckets === 'string') {
      if (!buckets) return null;
      try {
        buckets = Array.from(atob(buckets), (ch) => ch.charCodeAt(0));
      } catch (_) {
        return null;
      }
    }
    if (!buckets || !buckets.length) return null;
    const total = Number(totalPieces) || 0;
    let cells = buckets;
    if (total > 0 && total !== buckets.length) {
      cells = new Array(total);
      for (let i = 0; i < total; i++) {
        cells[i] = buckets[Math.floor((i * buckets.length) / total)];
      }
    }
    const wrap = UI.el('div', { class: 'pieces' + (verified ? ' verified' : '') });
    wrap.dataset.count = String(cells.length);
    cells.forEach((v) => {
      const value = Number(v) || 0;
      const cell = UI.el('i', { class: 'piece' });
      if (value >= 255) cell.classList.add('full');
      else if (value > 0) {
        cell.classList.add('half');
        cell.style.opacity = String(0.3 + 0.7 * (value / 255));
      }
      wrap.appendChild(cell);
    });
    applyPieceGrid(wrap);
    observePieceGrid(wrap);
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

    // 进度分片与已校验完整分片上下排两张热力图，宽度铺满详情面板（与桌面端一致）。
    const progressMap = heatMap(detail.piece_buckets, false, detail.pieces);
    const completeMap = heatMap(detail.complete_piece_buckets, true, detail.pieces);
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

  // taskUserAgent 返回任务下载时实际使用的 User-Agent。
  //
  // 桌面端 uaForTask 从 auth_data 里取 UserAgent，取不到就用默认那一条。
  // 这里读的是同一份 auth_data（键名是 Go 字段名，见 TaskDialog 的解析）。
  function taskUserAgent(task) {
    const raw = task && task.auth_data;
    if (!raw) return '';
    try {
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== 'object') return '';
      const ua = parsed.UserAgent !== undefined ? parsed.UserAgent : parsed.user_agent;
      return ua ? String(ua) : '';
    } catch (e) {
      return '';
    }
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
      [I18n.t('webLabelUrl'), UI.el('span', { class: 'mono', text: task.url || '-' })],
      [I18n.t('webProtocol'), task.protocol || '-'],
      [I18n.t('webLabelPath'), UI.el('span', { class: 'mono', text: task.save_path || '-' })],
      [I18n.t('taskListHeaderStatus'), statusChip(task.status)],
    ];
    if (!bt) {
      pairs.push([I18n.t('webLabelTotal'), task.total_size > 0 ? UI.fmtBytes(task.total_size) : I18n.t('taskRowSizeUnknown')]);
      pairs.push([I18n.t('webTaskProgress'), progressText]);
      if (task.status === 'Downloading') {
        pairs.push([I18n.t('webTaskSpeed'), UI.fmtSpeed(currentSpeed)]);
        pairs.push([I18n.t('webTaskEta'), task.eta_seconds > 0 ? UI.fmtDuration(task.eta_seconds) : I18n.t('taskRowEtaUnknown')]);
      }
      pairs.push([I18n.t('webLabelChunks'), String(task.chunk_count || (task.chunk_progress || []).length || 0)]);
      pairs.push([I18n.t('webLabelMinChunk'), task.min_chunk_size > 0 ? UI.fmtBytes(task.min_chunk_size) : '-']);
      pairs.push([I18n.t('webLabelResume'), task.support_range ? I18n.t('detailsYes') : I18n.t('detailsNo')]);
      if (task.digest) pairs.push([I18n.t('webLabelDigest'), task.digest_algorithm + ':' + task.digest]);
      if (task.last_modified) pairs.push([I18n.t('webLabelLastModified'), task.last_modified]);
      if (task.etag) pairs.push([I18n.t('webLabelETag'), task.etag]);
    }
    pairs.push([I18n.t('webLabelCreatedAt'), UI.fmtDateTime(task.created_at)]);
    if (task.completed_at) pairs.push([I18n.t('webLabelCompletedAt'), UI.fmtDateTime(task.completed_at)]);
    // UA：与桌面端 uaForTask 一致——任务自带的 UA，没有就用默认那一条。
    pairs.push([I18n.t('detailsUaUsed', { uA: taskUserAgent(task) || '-' }), '']);
    if (task.group) pairs.push([I18n.t('addTaskGroupLabel'), task.group]);
    if (task.download_limit_kib) {
      pairs.push([I18n.t('addTaskDownloadLimitLabel'), task.download_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit')]);
    }
    if (task.upload_limit_kib) {
      pairs.push([I18n.t('addTaskUploadLimitLabel'), task.upload_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit')]);
    }
    if (task.error_message) {
      pairs.push([I18n.t('webError'), UI.el('span', { class: 'error-text', text: task.error_message })]);
    }
    frag.appendChild(kv(pairs));

    if (!bt) {
      const map = chunkMap(task);
      if (map) {
        frag.appendChild(sectionTitle(I18n.t('webChunkMap')));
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
      addBtn(I18n.t('taskRowActionExportTorrent'), () => exportTorrent(current));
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
    clearPieceObservers();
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
      clearPieceObservers();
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
        renderBtMessage([I18n.t('detailsBtStateInactive'), I18n.t('webBtNotActive')]);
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
    // 轮询周期与桌面端 btPollInterval 一致（2 秒）：peer 数与上下行速度
    // 在变，2s 足够看清变化；再密只是徒增业务进程的采样开销。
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
    }, 2000);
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
      clearPieceObservers();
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

  return { open, onTaskEvent, relocalize, exportTorrent };
})();
