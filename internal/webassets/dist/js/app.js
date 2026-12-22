/* =====================================================================
   app.js —— 主界面装配
   ---------------------------------------------------------------------
   负责：登录、主题与语言、侧边栏筛选、任务表格、事件流、批量操作。
   任务对话框与设置页分别在 dialogs.js / settings.js 里。
   ===================================================================== */

const App = (() => {
  'use strict';

  const FILTERS = [
    { id: 'all', labelKey: 'mainFilterAll' },
    { id: 'downloading', labelKey: 'mainFilterDownloading' },
    { id: 'seeding', labelKey: 'mainFilterSeeding' },
    { id: 'paused', labelKey: 'mainFilterPaused' },
    { id: 'completed', labelKey: 'mainFilterCompleted' },
    { id: 'failed', labelKey: 'mainFilterFailed' },
    { id: 'pending', labelKey: 'mainFilterPending' },
    { id: 'filelost', labelKey: 'mainFilterFilelost' },
  ];

  const SORTS = [
    { value: 'created_desc', labelKey: 'settingsSortCreatedDesc' },
    { value: 'created_asc', labelKey: 'settingsSortCreatedAsc' },
    { value: 'name_asc', labelKey: 'settingsSortNameAsc' },
    { value: 'name_desc', labelKey: 'settingsSortNameDesc' },
    { value: 'completed_desc', labelKey: 'settingsSortCompletedDesc' },
    { value: 'completed_asc', labelKey: 'settingsSortCompletedAsc' },
  ];

  const THEME_KEY = 'lgdm.theme';
  const THEME_ORDER = ['auto', 'light', 'dark'];

  // LANG_LABELS 把语言标识映射到语言包里的键名。不能用字符串拼接——
  // 'zh-Hans'.replace('-','') 得到 'zhHans'，而语言包里的键是 'langZhHans'。
  const LANG_LABELS = {
    'zh-Hans': 'langZhHans',
    'zh-Hant': 'langZhHant',
    en: 'langEn',
    ja: 'langJa',
    de: 'langDe',
    ru: 'langRu',
  };

  let tasks = [];
  const speeds = Object.create(null);   // 任务 id -> 瞬时速度（字节/秒）
  const preparing = Object.create(null); // 任务 id -> 是否正在准备
  let filter = 'all';
  let group = '';
  let search = '';
  let sort = 'created_desc';
  let selection = new Set();
  let user = null;
  let connOk = false;   // 当前连接状态：换语言时要拿它重写状态栏的文案
  let streamController = null;
  let streamRetry = 0;
  let renderTimer = null;

  // ------------------------------------------------------------ 启动

  async function boot() {
    // 语言先加载：主题按钮的标题也要用文案，首屏才有正确字样。
    await I18n.setLang(I18n.detect());
    I18n.onChange(() => {
      I18n.apply();
      fillLangSelects();
      fillSortSelect();
      applyTheme();
      renderSidebar();
      renderTasks();
      updateStats();
      // 连接状态与用户名是两处独立写进去的文案，不在上面的重画范围里：
      // 连接状态只在流断开/重连时刷新，用户名只在登录时写一次。换语言后
      // 不补这两下，状态栏会留着一个旧语言的词。
      setConn(connOk);
      updateUserMenuName();
      // 设置页的页签、分组标题、字段标签都是 JS 渲染的，I18n.apply() 只管
      // 得到带 data-i18n 的静态文案，管不到它们——不重画的话设置页会一半
      // 新语言一半旧语言。
      SettingsPage.relocalize();
    });
    applyTheme();
    fillLangSelects();
    fillSortSelect();
    bindHeader();

    API.onUnauthorized(() => {
      stopStream();
      showLogin();
      UI.toast(I18n.t('web.sessionExpired'), 'bad');
    });

    if (API.loadToken()) {
      try {
        user = await API.me();
        await enterApp();
        return;
      } catch (e) {
        // 会话没了：回到登录页。
        API.storeToken(null);
      }
    }
    showLogin();
  }

  function showLogin() {
    UI.$('view-login').hidden = false;
    UI.$('view-app').hidden = true;
    UI.$('view-settings').hidden = true;
    UI.$('boot').hidden = true;
    const box = UI.$('login-error');
    box.hidden = true;
    box.textContent = '';
    initOauthButton();
  }

  async function enterApp() {
    UI.$('view-login').hidden = true;
    UI.$('view-app').hidden = false;
    UI.$('view-settings').hidden = true;
    UI.$('boot').hidden = true;
    updateUserMenuName();
    await loadTasks();
    startStream();
    syncLanguageFromServer();
  }

  // updateUserMenuName 刷新用户菜单里的「已登录：xxx」。这行只在登录时
  // 写过一次，不跟着语言变化更新。
  function updateUserMenuName() {
    const node = UI.$('user-menu-name');
    if (node) node.textContent = I18n.t('web.loggedInAs', { user: (user && user.username) || '' });
  }

  // syncLanguageFromServer 让界面语言跟着服务端设置走——语言是整个
  // 应用共用的设置，桌面端改了，这里也该跟着变。
  async function syncLanguageFromServer() {
    try {
      const s = await API.call('get_settings', {});
      if (s && s.language && s.language !== I18n.getLang()) {
        await I18n.setLang(s.language);
      }
      if (s && s.task_sort) {
        sort = s.task_sort;
        const sel = UI.$('sort-select');
        if (sel) sel.value = sort;
      }
    } catch (e) { /* 设置读不到不影响主流程 */ }
  }

  // ------------------------------------------------------------ 主题

  function currentTheme() {
    try {
      const t = localStorage.getItem(THEME_KEY);
      return THEME_ORDER.indexOf(t) >= 0 ? t : 'auto';
    } catch (e) {
      return 'auto';
    }
  }

  function applyTheme() {
    const theme = currentTheme();
    document.documentElement.dataset.theme = theme;
    const btn = UI.$('btn-theme');
    if (btn) {
      const label = theme === 'auto' ? I18n.t('web.themeAuto')
        : (theme === 'light' ? I18n.t('web.themeLight') : I18n.t('web.themeDark'));
      btn.textContent = theme === 'auto' ? '◐' : (theme === 'light' ? '☀' : '☾');
      btn.title = I18n.t('web.theme') + ': ' + label;
    }
  }

  function cycleTheme() {
    const next = THEME_ORDER[(THEME_ORDER.indexOf(currentTheme()) + 1) % THEME_ORDER.length];
    try { localStorage.setItem(THEME_KEY, next); } catch (e) { /* 忽略 */ }
    applyTheme();
  }

  // ------------------------------------------------------------ 语言

  function fillLangSelects() {
    ['login-lang', 'lang-select'].forEach((id) => {
      const sel = UI.$(id);
      if (!sel) return;
      const prev = sel.value;
      UI.clear(sel);
      I18n.LANGS.forEach((lang) => {
        sel.appendChild(UI.el('option', { value: lang, text: I18n.t(LANG_LABELS[lang] || 'langEn') }));
      });
      sel.value = prev && I18n.LANGS.indexOf(prev) >= 0 ? prev : I18n.getLang();
    });
  }

  function fillSortSelect() {
    const sel = UI.$('sort-select');
    if (!sel) return;
    UI.clear(sel);
    SORTS.forEach((s) => {
      sel.appendChild(UI.el('option', { value: s.value, text: I18n.t(s.labelKey) }));
    });
    sel.value = sort;
  }

  // setLanguage 切语言并把新值写回服务端设置（语言是共享设置）。
  async function setLanguage(lang) {
    await I18n.setLang(lang);
    try {
      const s = await API.call('get_settings', {});
      if (s && s.language !== lang) {
        s.language = lang;
        await API.call('save_settings', s);
      }
    } catch (e) { /* 同步失败只影响别的客户端，本地已经切了 */ }
  }

  // ------------------------------------------------------------ 顶栏

  function bindHeader() {
    UI.$('btn-theme').addEventListener('click', cycleTheme);
    UI.$('btn-settings').addEventListener('click', () => {
      stopStream();
      SettingsPage.open();
    });
    UI.$('btn-settings-back').addEventListener('click', () => {
      UI.$('view-settings').hidden = true;
      UI.$('view-app').hidden = false;
      startStream();
    });
    UI.$('btn-user').addEventListener('click', (ev) => {
      const menu = UI.$('user-menu');
      menu.hidden = !menu.hidden;
      ev.currentTarget.setAttribute('aria-expanded', menu.hidden ? 'false' : 'true');
    });
    UI.$('btn-logout').addEventListener('click', doLogout);
    UI.$('lang-select').addEventListener('change', (ev) => setLanguage(ev.target.value));
    UI.$('login-lang').addEventListener('change', (ev) => setLanguage(ev.target.value));

    // 变量名不能叫 search：模块级已经有一个 search 存查询词，
    // 同名局部变量会把它遮住——回调里给 const 赋值会直接抛 TypeError，
    // 搜索框就完全不响应。
    const searchInput = UI.$('search-input');
    searchInput.addEventListener('input', () => {
      search = searchInput.value.trim();
      UI.$('btn-search-clear').hidden = !search;
      renderTasks();
    });
    UI.$('btn-search-clear').addEventListener('click', () => {
      search = '';
      UI.$('search-input').value = '';
      UI.$('btn-search-clear').hidden = true;
      renderTasks();
    });

    UI.$('sort-select').addEventListener('change', (ev) => {
      sort = ev.target.value;
      renderTasks();
    });
    UI.$('check-all').addEventListener('change', (ev) => {
      const rows = visibleTasks();
      selection = new Set();
      if (ev.target.checked) rows.forEach((t) => selection.add(t.id));
      renderTasks();
    });

    UI.$('btn-new').addEventListener('click', () => TaskDialog.open('add'));
    UI.$('btn-pause-all').addEventListener('click', () => bulk('pause'));
    UI.$('btn-resume-all').addEventListener('click', () => bulk('resume'));
    UI.$('btn-retry-failed').addEventListener('click', () => bulk('retry'));
    UI.$('btn-clear-completed').addEventListener('click', () => bulk('clear-completed'));
    UI.$('btn-clear-failed').addEventListener('click', () => bulk('clear-failed'));
    UI.$('btn-sidebar').addEventListener('click', toggleSidebar);
    UI.$('sidebar-scrim').addEventListener('click', toggleSidebar);

    UI.$('login-form').addEventListener('submit', doLogin);
  }

  // closeDrawerIfNarrow 窄屏下选完筛选就把抽屉收起来：抽屉带着遮罩，
  // 不收的话用户看到的还是遮罩后面的旧列表，看不到筛选结果。
  // 断点与 app.css 里的 @media (max-width: 900px) 保持一致。
  function closeDrawerIfNarrow() {
    if (window.innerWidth > 900) return;
    const sb = UI.$('sidebar');
    const scrim = UI.$('sidebar-scrim');
    if (!sb || !sb.classList.contains('open')) return;
    sb.classList.remove('open');
    scrim.hidden = true;
  }

  function toggleSidebar() {
    const sb = UI.$('sidebar');
    const scrim = UI.$('sidebar-scrim');
    sb.classList.toggle('open');
    scrim.hidden = !sb.classList.contains('open');
  }

  // ------------------------------------------------------------ 登录

  async function doLogin(ev) {
    ev.preventDefault();
    const username = UI.$('login-username').value.trim();
    const password = UI.$('login-password').value;
    const remember = UI.$('login-remember').checked;
    const errBox = UI.$('login-error');
    const btn = UI.$('login-submit');

    if (!username || !password) {
      errBox.textContent = I18n.t('addTaskRequired');
      errBox.hidden = false;
      return;
    }

    btn.disabled = true;
    btn.textContent = I18n.t('web.loggingIn');
    errBox.hidden = true;
    try {
      const res = await API.login(username, password);
      API.storeToken(res.token, remember);
      user = res.user || null;
      UI.$('login-password').value = '';
      await enterApp();
    } catch (e) {
      errBox.textContent = e.message || I18n.t('commonError');
      errBox.hidden = false;
    } finally {
      btn.disabled = false;
      btn.textContent = I18n.t('web.loginBtn');
    }
  }

  async function doLogout() {
    try {
      await API.logout();
    } catch (e) { /* 登出失败也照常清本地状态 */ }
    API.storeToken(null);
    stopStream();
    user = null;
    tasks = [];
    selection = new Set();
    UI.$('user-menu').hidden = true;
    showLogin();
  }

  // OAuth 登录：服务端在 /auth/oauth/<provider>/start 返回授权地址。
  // provider 名取自设置里的 OAuth 配置；没配就藏起这个按钮。
  async function initOauthButton() {
    const btn = UI.$('login-oauth');
    try {
      const provider = await detectOauthProvider();
      if (!provider) {
        btn.hidden = true;
        return;
      }
      btn.textContent = I18n.t('web.oauthLogin', { provider: provider });
      btn.hidden = false;
      btn.onclick = async () => {
        try {
          const res = await API.oauthStart(provider);
          if (res && res.url) window.location.href = res.url;
        } catch (e) {
          UI.toast(e.message, 'bad');
        }
      };
    } catch (e) {
      btn.hidden = true;
    }
  }

  // detectOauthProvider 找出配置里的 provider 名。
  //
  // 首选问服务端 /auth/methods：自定义的 provider 名只有服务端知道，
  // 前端靠猜（探测 "oidc"）根本找不到，新浏览器上登录页就会少了 OAuth
  // 按钮。服务端明确说没开 OAuth 时直接收工，不再去探测——探测会留下一条
  // 404 错误日志。
  //
  // 老服务端没有 /auth/methods，退回「本地缓存 → 默认的 oidc」顺序探测：
  // 设置页在登录后会把真正的 provider 名写进缓存，自定义名字也能找到。
  async function detectOauthProvider() {
    const methods = await API.authMethods();
    if (methods) {
      if (!methods.oauth || !methods.oauth_provider) return null;
      try { localStorage.setItem('lgdm.oauth.provider', methods.oauth_provider); } catch (e) { /* 忽略 */ }
      return methods.oauth_provider;
    }

    const candidates = [];
    try {
      const cached = localStorage.getItem('lgdm.oauth.provider');
      if (cached) candidates.push(cached);
    } catch (e) { /* 忽略 */ }
    if (candidates.indexOf('oidc') < 0) candidates.push('oidc');

    for (const provider of candidates) {
      try {
        if (await API.oauthProbe(provider)) {
          try { localStorage.setItem('lgdm.oauth.provider', provider); } catch (e) { /* 忽略 */ }
          return provider;
        }
      } catch (e) { /* 试下一个候选 */ }
    }
    return null;
  }

  // ------------------------------------------------------------ 任务

  async function loadTasks() {
    try {
      const res = await API.call('list', { filter: 'all', sort: sort });
      tasks = (res && res.tasks) || [];
      refreshPreparing();
      renderSidebar();
      renderTasks();
    } catch (e) {
      UI.toast(I18n.t('taskListLoadError', { err: e.message }), 'bad');
    }
  }

  // refreshPreparing 问一次「正在准备」的任务。准备中是一次阻塞调用，
  // 所以只问 Pending 的任务，并且限制并发。
  async function refreshPreparing() {
    const pending = tasks.filter((t) => t.status === 'Pending').slice(0, 32);
    for (const task of pending) {
      preparing[task.id] = null;
      API.call('is_preparing', { id: task.id })
        .then((res) => { preparing[task.id] = !!(res && res.value); scheduleRender(); })
        .catch(() => { preparing[task.id] = false; });
    }
    scheduleRender();
  }

  function scheduleRender() {
    if (renderTimer) return;
    renderTimer = setTimeout(() => {
      renderTimer = null;
      renderTasks();
    }, 150);
  }

  function visibleTasks() {
    const query = search.toLowerCase();
    return tasks.filter((t) => {
      if (filter !== 'all' && t.status.toLowerCase() !== filter) return false;
      if (group === '@none' && t.group) return false;
      if (group && group !== '@none' && t.group !== group) return false;
      if (query) {
        const hay = (t.url + ' ' + (t.save_path || '') + ' ' + UI.taskDisplayName(t)).toLowerCase();
        if (hay.indexOf(query) < 0) return false;
      }
      return true;
    });
  }

  function taskSubtitle(t) {
    const bits = [];
    if (t.group) bits.push(I18n.t('taskRowGroupPrefix') + t.group);
    if (t.download_limit_kib) {
      bits.push(I18n.t('taskRowDownloadLimit', { limit: t.download_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit') }));
    }
    if (t.upload_limit_kib) {
      bits.push(I18n.t('taskRowUploadLimit', { limit: t.upload_limit_kib + ' ' + I18n.t('settingsDownloadLimitUnit') }));
    }
    // 定时时间要先转成可读形式再判空：Go 的零值时间是
    // "0001-01-01T00:00:00Z"，字符串非空但表示「没有定时」。
    const schedStart = UI.fmtLocalInput(t.scheduled_start_at);
    const schedStop = UI.fmtLocalInput(t.scheduled_stop_at);
    if (schedStart) bits.push(I18n.t('taskRowScheduledStart', { time: schedStart }));
    if (schedStop) bits.push(I18n.t('taskRowScheduledStop', { time: schedStop }));
    if (t.protocol) bits.push(t.protocol);
    return bits.join(' · ');
  }

  function sizeText(t) {
    if (!(t.total_size > 0)) return I18n.t('taskRowSizeUnknown');
    if (t.downloaded > 0 && t.downloaded < t.total_size) {
      return UI.fmtBytes(t.downloaded) + ' / ' + UI.fmtBytes(t.total_size);
    }
    return UI.fmtBytes(t.total_size);
  }

  function etaText(t) {
    if (t.status === 'Completed') return I18n.t('taskRowEtaDone');
    const sec = t.eta_seconds || 0;
    if (sec <= 0) return I18n.t('taskRowEtaUnknown');
    const time = UI.fmtDuration(sec);
    if (t.eta_low > 0 && t.eta_high > t.eta_low) {
      return I18n.t('taskRowEtaRangeFormat', {
        time: time, low: UI.fmtDuration(t.eta_low), high: UI.fmtDuration(t.eta_high),
      });
    }
    return I18n.t('taskRowEtaFormat', { time: time });
  }

  function renderTasks() {
    const body = UI.$('task-body');
    const rows = visibleTasks();
    UI.clear(body);

    const empty = UI.$('empty-state');
    if (!rows.length) {
      empty.hidden = false;
      empty.textContent = tasks.length ? I18n.t('taskListEmptyFiltered') : I18n.t('taskListEmpty');
      UI.$('check-all').checked = false;
    } else {
      empty.hidden = true;
    }

    rows.forEach((t) => body.appendChild(renderRow(t)));

    // 统计与选择信息
    const downloading = tasks.filter((x) => x.status === 'Downloading').length;
    const completed = tasks.filter((x) => x.status === 'Completed').length;
    UI.$('task-stats').textContent = I18n.t('mainStatusTaskStats', {
      total: String(tasks.length), downloading: String(downloading), completed: String(completed),
    });
    UI.$('selection-info').textContent = selection.size
      ? I18n.t('mainSelectionCount', { count: String(selection.size) })
      : '';
    UI.$('check-all').checked = rows.length > 0 && rows.every((t) => selection.has(t.id));
  }

  function renderRow(t) {
    const pct = UI.taskProgress(t);
    const isPreparing = preparing[t.id] === true;
    const statusLabel = isPreparing ? I18n.t('taskRowStatusPreparing') : UI.statusText(t.status);

    const check = UI.el('input', { type: 'checkbox' });
    check.checked = selection.has(t.id);
    check.addEventListener('change', () => {
      if (check.checked) selection.add(t.id);
      else selection.delete(t.id);
      renderTasks();
    });

    const nameCell = UI.el('td', { class: 'col-name' }, [
      UI.el('div', { class: 'task-name' }, [
        UI.el('span', { class: 'title', title: UI.taskDisplayName(t), text: UI.taskDisplayName(t) }),
        UI.el('span', { class: 'sub', title: t.url, text: taskSubtitle(t) }),
      ]),
    ]);

    const bar = UI.el('div', { class: 'bar' + (t.status === 'Completed' ? ' done' : '') }, [
      UI.el('i', { style: { width: (pct === null ? 0 : pct * 100).toFixed(1) + '%' } }),
    ]);
    const progressCell = UI.el('td', { class: 'col-progress' }, [
      UI.el('div', { class: 'progress' }, [
        bar,
        UI.el('span', { class: 'pct', text: pct === null ? '--' : (pct * 100).toFixed(0) + '%' }),
      ]),
    ]);

    const speed = speeds[t.id];
    const speedCell = UI.el('td', { class: 'col-speed', text: speed ? UI.fmtSpeed(speed) : I18n.t('taskRowSpeedNone') });
    const etaCell = UI.el('td', { class: 'col-eta', text: etaText(t) });
    const statusCell = UI.el('td', { class: 'col-status' }, [
      UI.el('span', { class: 'chip ' + UI.statusClass(t.status), text: statusLabel }),
    ]);

    const actions = UI.el('div', { class: 'row-actions' });
    // 已完成的任务没有「开始」可言：按钮是「重新下载」——清零进度再下，
    // 与桌面端一致（reset_task + start）。
    const redownload = t.status === 'Completed';
    const toggleLabel = redownload
      ? I18n.t('taskRowActionRedownload')
      : ((t.status === 'Downloading' || t.status === 'Pending')
        ? I18n.t('taskRowActionPause')
        : (t.status === 'Seeding' ? I18n.t('taskRowActionStopSeeding') : I18n.t('taskRowActionStart')));
    const toggle = UI.el('button', {
      type: 'button', class: 'btn', text: toggleLabel,
      onclick: () => {
        if (redownload) taskAction(t, 'redownload');
        else if (t.status === 'Downloading' || t.status === 'Pending') taskAction(t, 'pause');
        else if (t.status === 'Seeding') taskAction(t, 'stop-seeding');
        else taskAction(t, 'start');
      },
    });
    actions.appendChild(toggle);
    actions.appendChild(UI.el('button', {
      type: 'button', class: 'btn', text: I18n.t('taskRowActionDetails'),
      onclick: () => DetailDialog.open(t, speeds[t.id]),
    }));
    actions.appendChild(UI.el('button', {
      type: 'button', class: 'btn', text: I18n.t('taskRowActionEdit'),
      onclick: () => TaskDialog.open('edit', t),
    }));
    actions.appendChild(UI.el('button', {
      type: 'button', class: 'btn danger', text: I18n.t('taskRowActionDelete'),
      onclick: () => taskAction(t, 'delete'),
    }));

    const tr = UI.el('tr', { class: selection.has(t.id) ? 'selected' : '' }, [
      UI.el('td', { class: 'col-check' }, [check]),
      nameCell,
      UI.el('td', { class: 'col-size', text: sizeText(t) }),
      progressCell,
      speedCell,
      etaCell,
      statusCell,
      UI.el('td', { class: 'col-actions' }, [actions]),
    ]);
    tr.addEventListener('click', (ev) => {
      if (ev.target.closest('button') || ev.target.closest('input')) return;
      DetailDialog.open(t, speeds[t.id]);
    });
    return tr;
  }

  async function taskAction(t, action) {
    try {
      switch (action) {
        case 'start':
          await API.call('start', { id: t.id });
          break;
        case 'pause':
          await API.call('pause', { id: t.id });
          break;
        case 'reset':
          await API.call('reset_task', { id: t.id });
          break;
        case 'stop-seeding':
          await API.call('stop_seeding', { id: t.id });
          break;
        case 'resume-seeding':
          await API.call('resume_seeding', { id: t.id });
          break;
        case 'redownload':
          // 重新下载 = 清零进度 + 重新开始。
          await API.call('reset_task', { id: t.id });
          await API.call('start', { id: t.id });
          break;
        case 'delete':
          await deleteTask(t);
          break;
        default:
          return;
      }
      await loadTasks();
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
    }
  }

  async function deleteTask(t) {
    const choice = await UI.confirmDialog({
      title: I18n.t('taskRowDeleteTitle'),
      message: I18n.t('taskRowDeleteConfirm', { name: UI.taskDisplayName(t) }),
      buttons: [
        { value: 'cancel', label: I18n.t('commonCancel') },
        { value: 'keep', label: I18n.t('taskRowDeleteKeepFilesBtn') },
        { value: 'files', label: I18n.t('taskRowDeleteWithFilesBtn'), cls: 'danger' },
      ],
    });
    if (choice === 'cancel' || choice === null) return;
    await API.call('delete', { id: t.id, delete_files: choice === 'files' });
    UI.toast(I18n.t('web.taskDeleted'));
    await loadTasks();
  }

  // bulk 对当前可见范围做批量操作——与桌面端一致：批量动作只作用于
  // 当前筛选与搜索命中的任务。
  async function bulk(action) {
    const rows = visibleTasks();
    if (!rows.length) return;

    if (action === 'clear-completed' || action === 'clear-failed') {
      const want = action === 'clear-completed' ? 'Completed' : 'Failed';
      const message = action === 'clear-completed'
        ? I18n.t('mainClearCompletedConfirm')
        : I18n.t('mainClearFailedConfirm');
      const ok = await UI.confirmDialog({
        title: I18n.t(action === 'clear-completed' ? 'mainToolbarClearCompleted' : 'mainToolbarClearFailed'),
        message: message,
        buttons: [
          { value: 'cancel', label: I18n.t('commonCancel') },
          { value: 'ok', label: I18n.t('mainClearConfirmBtn'), cls: 'danger' },
        ],
      });
      if (ok !== 'ok') return;
      const victims = rows.filter((t) => t.status === want);
      for (const t of victims) {
        try {
          await API.call('delete', { id: t.id, delete_files: false });
        } catch (e) { /* 单个失败不打断整批 */ }
      }
      await loadTasks();
      return;
    }

    if (action === 'pause') {
      const victims = rows.filter((t) => t.status === 'Downloading' || t.status === 'Pending');
      for (const t of victims) {
        try { await API.call('pause', { id: t.id }); } catch (e) { /* 忽略单个失败 */ }
      }
    } else if (action === 'resume') {
      const victims = rows.filter((t) => t.status === 'Paused');
      for (const t of victims) {
        try { await API.call('start', { id: t.id }); } catch (e) { /* 忽略单个失败 */ }
      }
    } else if (action === 'retry') {
      const victims = rows.filter((t) => t.status === 'Failed');
      for (const t of victims) {
        try { await API.call('start', { id: t.id }); } catch (e) { /* 忽略单个失败 */ }
      }
    }
    await loadTasks();
  }

  // ------------------------------------------------------------ 侧边栏

  function renderSidebar() {
    const host = UI.$('filter-list');
    UI.clear(host);
    const counts = Object.create(null);
    tasks.forEach((t) => { counts[t.status.toLowerCase()] = (counts[t.status.toLowerCase()] || 0) + 1; });

    FILTERS.forEach((f) => {
      const count = f.id === 'all' ? tasks.length : (counts[f.id] || 0);
      const li = UI.el('li');
      li.appendChild(UI.el('button', {
        type: 'button',
        class: 'side-item' + (filter === f.id ? ' active' : ''),
        onclick: () => { filter = f.id; group = ''; renderSidebar(); renderTasks(); closeDrawerIfNarrow(); },
      }, [
        UI.el('span', { text: I18n.t(f.labelKey) }),
        UI.el('span', { class: 'count', text: String(count) }),
      ]));
      host.appendChild(li);
    });

    const groups = UI.$('group-list');
    UI.clear(groups);
    const byGroup = Object.create(null);
    tasks.forEach((t) => {
      const key = t.group || '';
      byGroup[key] = (byGroup[key] || 0) + 1;
    });
    const names = Object.keys(byGroup).sort();
    if (!names.length) {
      groups.appendChild(UI.el('li', {}, [UI.el('span', { class: 'hint', text: '-' })]));
      return;
    }
    names.forEach((name) => {
      const key = name || '@none';
      groups.appendChild(UI.el('li', {}, [
        UI.el('button', {
          type: 'button',
          class: 'side-item' + (group === key ? ' active' : ''),
          onclick: () => { group = key; filter = 'all'; renderSidebar(); renderTasks(); closeDrawerIfNarrow(); },
        }, [
          UI.el('span', { text: name || I18n.t('mainFilterUngrouped') }),
          UI.el('span', { class: 'count', text: String(byGroup[name]) }),
        ]),
      ]));
    });
  }

  // ------------------------------------------------------------ 状态栏

  let lastSpeed = { down: 0, up: 0, totalDown: 0, totalUp: 0 };

  function updateStats() {
    UI.$('stat-down').textContent = I18n.t('mainStatusSpeedDownFormat', { speed: UI.fmtSpeed(lastSpeed.down) });
    UI.$('stat-up').textContent = I18n.t('mainStatusSpeedUpFormat', { speed: UI.fmtSpeed(lastSpeed.up) });
    UI.$('stat-total-down').textContent = I18n.t('mainStatusTotalDownFormat', { size: UI.fmtBytes(lastSpeed.totalDown) });
    UI.$('stat-total-up').textContent = I18n.t('mainStatusTotalUpFormat', { size: UI.fmtBytes(lastSpeed.totalUp) });
  }

  function setConn(ok) {
    connOk = !!ok;
    const node = UI.$('conn-state');
    node.classList.toggle('off', !ok);
    node.textContent = ok ? I18n.t('web.connectionOk') : I18n.t('web.connectionLost');
  }

  // ------------------------------------------------------------ 事件流

  function onMessage(msg) {
    if (!msg) return;
    if (msg.kind === 'event') {
      const ev = msg.event;
      if (!ev) return;
      if (ev.why === 'speed') {
        lastSpeed = {
          down: ev.speed_bps || 0,
          up: ev.upload_bps || 0,
          totalDown: ev.total_downloaded || 0,
          totalUp: ev.total_uploaded || 0,
        };
        updateStats();
        return;
      }
      if (ev.task) {
        const idx = indexOfTask(ev.task.id);
        if (idx >= 0) tasks[idx] = ev.task;
        else tasks.push(ev.task);
        if (ev.why === 'progress' && typeof ev.speed_bps === 'number') {
          speeds[ev.task.id] = ev.speed_bps;
        }
        if (ev.task.status && ev.task.status !== 'Pending') preparing[ev.task.id] = false;
        scheduleRender();
        renderSidebar();
      }
      return;
    }
    if (msg.kind === 'language') {
      if (msg.language) I18n.setLang(msg.language);
      return;
    }
    if (msg.kind === 'show_add_task' && msg.show_add_task) {
      // 托盘或浏览器扩展要求弹新建任务框：把带来的 URL 预填进去。
      TaskDialog.open('add', null, { url: msg.show_add_task.url });
      return;
    }
  }

  function indexOfTask(id) {
    for (let i = 0; i < tasks.length; i++) {
      if (tasks[i].id === id) return i;
    }
    return -1;
  }

  function startStream() {
    stopStream();
    const controller = new AbortController();
    streamController = controller;
    streamRetry = 0;
    connect(controller);
  }

  async function connect(controller) {
    try {
      await API.openStream(onMessage, controller.signal, () => setConn(true));
      if (controller.signal.aborted) return;
      throw new Error('stream closed');
    } catch (e) {
      if (controller.signal.aborted) return;
      setConn(false);
      const delay = Math.min(1000 * Math.pow(2, streamRetry), 30000);
      streamRetry = Math.min(streamRetry + 1, 6);
      setTimeout(() => {
        if (!controller.signal.aborted) connect(controller);
      }, delay);
    }
  }

  function stopStream() {
    if (streamController) {
      streamController.abort();
      streamController = null;
    }
  }

  // onTaskChanged 供对话框在改动任务后回调：重载一次列表。
  async function onTaskChanged() {
    await loadTasks();
    renderSidebar();
  }

  return { boot, setLanguage, onTaskChanged, loadTasks };
})();

document.addEventListener('DOMContentLoaded', () => {
  App.boot();
});
