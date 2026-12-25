/* =====================================================================
   app.js —— 主界面装配
   ---------------------------------------------------------------------
   负责：登录、主题与语言、侧边栏筛选、任务表格、事件流、批量操作。
   任务对话框与设置页分别在 dialogs.js / settings.js 里。
   ===================================================================== */

const App = (() => {
  'use strict';

  // FILTERS 是侧栏的状态筛选项，顺序与桌面端 internal/ui/main_window.go 的
  // sidebarFilters 一致（全部 / 等待中 / 下载中 / 做种中 / 已暂停 / 已完成 /
  // 失败 / 文件丢失）。
  const FILTERS = [
    { id: 'all', labelKey: 'mainFilterAll' },
    { id: 'pending', labelKey: 'mainFilterPending' },
    { id: 'downloading', labelKey: 'mainFilterDownloading' },
    { id: 'seeding', labelKey: 'mainFilterSeeding' },
    { id: 'paused', labelKey: 'mainFilterPaused' },
    { id: 'completed', labelKey: 'mainFilterCompleted' },
    { id: 'failed', labelKey: 'mainFilterFailed' },
    { id: 'filelost', labelKey: 'mainFilterFilelost' },
  ];

  const THEME_KEY = 'lgdm.theme';
  const THEME_ORDER = ['auto', 'light', 'dark'];

  // searchDebounceDelay 是搜索框的输入合并窗口，与桌面端
  // searchDebounceDelay 一致：每敲一个字符就过滤一次列表会明显卡顿。
  const searchDebounceDelay = 200;

  let tasks = [];
  const speeds = Object.create(null);   // 任务 id -> 瞬时速度（字节/秒）
  const preparing = Object.create(null); // 任务 id -> 是否正在准备
  let filter = 'all';
  let group = '';
  let search = '';
  let searchTimer = null;
  let sort = 'created_desc';
  let settings = null;      // 服务端设置快照：并发上限等要显示在状态栏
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
      // 工具栏的图标按钮带语言文案（title），磁盘那一格也是拼出来的句子，
      // 两者都不在 I18n.apply() 的射程里，得自己重画/重取。
      renderToolbar();
      refreshDisk();
      // 连接状态与用户名是两处独立写进去的文案，不在上面的重画范围里：
      // 连接状态只在流断开/重连时刷新，用户名只在登录时写一次。换语言后
      // 不补这两下，状态栏会留着一个旧语言的词。
      setConn(connOk);
      updateUserMenuName();
      // 设置页的页签、分组标题、字段标签都是 JS 渲染的，I18n.apply() 只管
      // 得到带 data-i18n 的静态文案，管不到它们——不重画的话设置页会一半
      // 新语言一半旧语言。
      SettingsPage.relocalize();
      DetailDialog.relocalize();
    });
    applyTheme();
    fillLangSelects();
    fillSortSelect();
    bindHeader();

    API.onUnauthorized(() => {
      stopStream();
      showLogin();
      UI.toast(I18n.t('webSessionExpired'), 'bad');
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
    startDiskWatch();
    syncLanguageFromServer();
  }

  // updateUserMenuName 刷新用户菜单里的「已登录：xxx」。这行只在登录时
  // 写过一次，不跟着语言变化更新。
  function updateUserMenuName() {
    const node = UI.$('user-menu-name');
    if (node) node.textContent = I18n.t('webLoggedInAs', { user: (user && user.username) || '' });
  }

  // syncLanguageFromServer 让界面语言跟着服务端设置走——语言是整个
  // 应用共用的设置，桌面端改了，这里也该跟着变。
  async function syncLanguageFromServer() {
    try {
      const s = await API.call('get_settings', {});
      settings = s || null;
      if (s && s.language && s.language !== I18n.getLang()) {
        await I18n.setLang(s.language);
      }
      if (s && s.task_sort) {
        sort = s.task_sort;
        const sel = UI.$('sort-select');
        if (sel) sel.value = sort;
      }
      updateStats();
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
      const label = theme === 'auto' ? I18n.t('webThemeAuto')
        : (theme === 'light' ? I18n.t('webThemeLight') : I18n.t('webThemeDark'));
      UI.clear(btn);
      const svg = ICONS.svg(theme === 'auto' ? 'monitor' : (theme === 'light' ? 'sun' : 'moon'));
      if (svg) btn.appendChild(svg);
      btn.title = I18n.t('webTheme') + ': ' + label;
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
      I18n.LANG_OPTIONS.forEach((opt) => {
        sel.appendChild(UI.el('option', { value: opt.value, text: I18n.t(opt.labelKey) }));
      });
      sel.value = prev && I18n.LANGS.indexOf(prev) >= 0 ? prev : I18n.getLang();
    });
  }

  function fillSortSelect() {
    const sel = UI.$('sort-select');
    if (!sel) return;
    UI.clear(sel);
    UI.OPTIONS.sorts.forEach((s) => {
      sel.appendChild(UI.el('option', { value: s.value, text: I18n.t(s.labelKey) }));
    });
    sel.value = sort;
  }

  // setLanguage 切语言并把新值写回服务端设置（语言是共享设置）。
  async function setLanguage(lang) {
    await I18n.setLang(lang);
    try {
      const s = await API.call('get_settings', {});
      if (s) {
        if (s.language !== lang) {
          s.language = lang;
          await API.call('save_settings', s);
        }
        settings = s;
      }
    } catch (e) { /* 同步失败只影响别的客户端，本地已经切了 */ }
  }

  // ------------------------------------------------------------ 顶栏

  // TOOLBAR_BUTTONS 是工具栏左侧的图标按钮。图标与桌面端同一套 lucide
  // 图形（js/icons.js），文案取同一套语言键，两端看起来是同一个应用。
  //
  // 顺序与桌面端 viewToolbar 一致：新建 / 添加种子 / 暂停全部 / 恢复全部 /
  // 重试失败。
  const TOOLBAR_BUTTONS = [
    { icon: 'plus', labelKey: 'mainToolbarNew', action: () => TaskDialog.open('add') },
    { icon: 'file', labelKey: 'mainToolbarAddTorrent', action: addTorrentFromFile },
    { icon: 'pause', labelKey: 'mainToolbarPauseAll', action: () => bulk('pause') },
    { icon: 'play', labelKey: 'mainToolbarResumeAll', action: () => bulk('resume') },
    { icon: 'rotate-ccw', labelKey: 'mainToolbarRetryFailed', action: () => bulk('retry') },
  ];

  // addTorrentFromFile 让用户挑一个本地 .torrent 文件并直接建任务。
  //
  // 桌面端这个按钮挑的是**服务端**上的种子文件；Web 端浏览器里的文件在
  // 客户端机器上，引擎读不到，所以先上传到服务端，再按本地路径建任务
  // （引擎支持本地 .torrent 路径作为 BT 来源）。行为与桌面端一致：直接
  // 创建并开始下载，不再走对话框。
  function addTorrentFromFile() {
    const picker = UI.el('input', { type: 'file', accept: '.torrent,application/x-bittorrent' });
    picker.addEventListener('change', async () => {
      const file = picker.files && picker.files[0];
      if (!file) return;
      try {
        const res = await API.uploadTorrent(file);
        const path = res && res.path;
        if (!path) {
          UI.toast(I18n.t('webError'), 'bad');
          return;
        }
        // 保存目录沿用设置里的默认目录；种子任务的内容落在该目录下。
        const dir = (settings && settings.default_save_dir) || '';
        const name = UI.baseName(path).replace(/\.torrent$/i, '');
        const savePath = dir ? dir + '/' + name : path;
        const task = await API.call('add', {
          url: path,
          save_path: savePath,
          protocol: 'BT',
          chunk_count: (settings && settings.default_threads) || 0,
          min_chunk_size: (settings && settings.min_chunk_size) || 0,
        });
        if (task && task.id) {
          await API.call('start', { id: task.id });
        }
        UI.toast(I18n.t('webTaskAdded'));
        await loadTasks();
      } catch (e) {
        UI.toast(e.message || I18n.t('webError'), 'bad');
      }
    });
    picker.click();
  }

  // iconButton 造一个纯图标按钮：桌面端的工具栏与任务行用的就是这种，
  // 文字靠 title 与 aria-label 给出。
  function iconButton(iconName, label, onClick, cls) {
    const btn = UI.el('button', {
      type: 'button',
      class: 'icon-btn' + (cls ? ' ' + cls : ''),
      title: label,
      'aria-label': label,
      onClick: onClick,
    });
    const svg = ICONS.svg(iconName);
    if (svg) btn.appendChild(svg);
    return btn;
  }

  // renderToolbar 画工具栏左侧的图标按钮组。「清理」在桌面端是一个带菜单
  // 的按钮（清除已完成 / 清除失败），这里照搬。
  function renderToolbar() {
    const host = UI.$('tb-actions');
    if (!host) return;
    UI.clear(host);

    TOOLBAR_BUTTONS.forEach((spec) => {
      host.appendChild(iconButton(spec.icon, I18n.t(spec.labelKey), spec.action));
    });

    const wrap = UI.el('div', { class: 'menu-wrap' });
    const menu = UI.el('div', { class: 'menu left' });
    menu.hidden = true;

    const btn = iconButton('trash-2', I18n.t('mainToolbarCleanup'), (ev) => {
      ev.stopPropagation();
      toggleMenu(menu, menu.hidden);
    });
    const caret = ICONS.svg('chevron-down');
    if (caret) {
      caret.classList.add('caret');
      btn.appendChild(caret);
    }
    wrap.appendChild(btn);

    menu.appendChild(UI.el('button', {
      type: 'button', class: 'menu-item', text: I18n.t('mainToolbarClearCompleted'),
      onClick: () => { menu.hidden = true; bulk('clear-completed'); },
    }));
    menu.appendChild(UI.el('button', {
      type: 'button', class: 'menu-item', text: I18n.t('mainToolbarClearFailed'),
      onClick: () => { menu.hidden = true; bulk('clear-failed'); },
    }));
    wrap.appendChild(menu);
    host.appendChild(wrap);
  }

  // toggleMenu 开合一个下拉菜单，顺手把别的菜单收起来。
  function toggleMenu(menu, show) {
    closeMenus(menu);
    menu.hidden = !show;
  }

  function closeMenus(except) {
    const menus = document.querySelectorAll('.menu');
    for (let i = 0; i < menus.length; i++) {
      if (menus[i] !== except) menus[i].hidden = true;
    }
  }

  // paintStaticIcons 给写死在 HTML 里的纯图标按钮装上图形。
  function paintStaticIcons() {
    [['btn-sidebar', 'menu'], ['btn-settings-back', 'arrow-left'], ['btn-search-clear', 'x'],
      ['btn-settings', 'settings'], ['btn-user', 'user']].forEach((pair) => {
      const btn = UI.$(pair[0]);
      if (!btn) return;
      const svg = ICONS.svg(pair[1]);
      if (!svg) return;
      UI.clear(btn);
      btn.appendChild(svg);
    });
  }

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
      ev.stopPropagation();
      const menu = UI.$('user-menu');
      toggleMenu(menu, menu.hidden);
      ev.currentTarget.setAttribute('aria-expanded', menu.hidden ? 'false' : 'true');
    });
    // 点到别处就收起下拉菜单。
    document.addEventListener('click', () => {
      closeMenus(null);
      const user = UI.$('btn-user');
      if (user) user.setAttribute('aria-expanded', 'false');
    });
    UI.$('btn-logout').addEventListener('click', doLogout);
    UI.$('lang-select').addEventListener('change', (ev) => setLanguage(ev.target.value));
    UI.$('login-lang').addEventListener('change', (ev) => setLanguage(ev.target.value));

    // 变量名不能叫 search：模块级已经有一个 search 存查询词，
    // 同名局部变量会把它遮住——回调里给 const 赋值会直接抛 TypeError，
    // 搜索框就完全不响应。
    const searchInput = UI.$('search-input');
    searchInput.addEventListener('input', () => {
      UI.$('btn-search-clear').hidden = !searchInput.value.trim();
      // 与桌面端一致：输入合并 200ms 后再过滤，避免每敲一个字符就重排列表。
      if (searchTimer) clearTimeout(searchTimer);
      searchTimer = setTimeout(() => {
        searchTimer = null;
        search = searchInput.value.trim();
        renderTasks();
      }, searchDebounceDelay);
    });
    UI.$('btn-search-clear').addEventListener('click', () => {
      if (searchTimer) {
        clearTimeout(searchTimer);
        searchTimer = null;
      }
      search = '';
      UI.$('search-input').value = '';
      UI.$('btn-search-clear').hidden = true;
      renderTasks();
    });

    UI.$('sort-select').addEventListener('change', async (ev) => {
      sort = ev.target.value;
      // 排序是两端共享的设置：写回服务端，桌面端随后也会用同一套排序。
      await persistSort(sort);
      await loadTasks();
    });

    // 快捷键与桌面端一致：Cmd/Ctrl+N 新建任务、Cmd/Ctrl+F 聚焦搜索、
    // Esc 清搜索或退出设置页；粘贴文本直接打开新建任务窗口（桌面端的
    // Cmd+V 同样是「粘贴即新建」）。
    document.addEventListener('keydown', (ev) => {
      const mod = ev.ctrlKey || ev.metaKey;
      if (mod && (ev.key === 'n' || ev.key === 'N')) {
        ev.preventDefault();
        TaskDialog.open('add');
        return;
      }
      if (mod && (ev.key === 'f' || ev.key === 'F')) {
        ev.preventDefault();
        searchInput.focus();
        searchInput.select();
        return;
      }
      if (ev.key === 'Escape') {
        if (!UI.$('view-settings').hidden) {
          UI.$('btn-settings-back').click();
          return;
        }
        if (searchInput.value) {
          UI.$('btn-search-clear').click();
        }
      }
    });
    document.addEventListener('paste', (ev) => {
      if (UI.$('view-app').hidden) return;
      const target = ev.target;
      if (target && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA')) return;
      const text = ev.clipboardData && ev.clipboardData.getData('text');
      if (!text || !text.trim()) return;
      ev.preventDefault();
      TaskDialog.open('add', null, { url: text.trim() });
    });

    paintStaticIcons();
    renderToolbar();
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
    btn.textContent = I18n.t('webLoggingIn');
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
      btn.textContent = I18n.t('webLoginBtn');
    }
  }

  async function doLogout() {
    try {
      await API.logout();
    } catch (e) { /* 登出失败也照常清本地状态 */ }
    API.storeToken(null);
    stopStream();
    stopDiskWatch();
    user = null;
    tasks = [];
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
      btn.textContent = I18n.t('webOauthLogin', { provider: provider });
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

  // loadTasks 取一次任务列表。
  //
  // 取全量、由服务端排序（排序是 SQL 侧的 ORDER BY，与桌面端一致），
  // 状态筛选、分组与搜索在本地做：侧栏的计数要按全量算，分组过滤不是
  // 后端的状态筛选，搜索还要匹配 URL 之外的多个字段。本地过滤不改变
  // 相对顺序，因此排序结果与服务端按同一套规则过滤后一致。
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

  // persistSort 把排序写回服务端设置：排序是两端共享的设置项。
  async function persistSort(value) {
    try {
      const s = await API.call('get_settings', {});
      if (!s) return;
      s.task_sort = value;
      await API.call('save_settings', s);
      settings = s;
    } catch (e) { /* 写回失败不影响本地排序 */ }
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

  // visibleTasks 返回当前筛选范围内的任务。
  //
  // 状态筛选、分组与搜索都在本地做：侧栏计数要按全量算（服务端只提供
  // 一种筛选维度），分组过滤不是后端的状态筛选，搜索要匹配 URL 之外的
  // 多个字段。匹配字段与桌面端 internal/ui/task_list.go 的 matchesSearch
  // 一致：URL、保存路径、显示名、最终重定向地址、错误信息、校验摘要与
  // 分组名。
  function visibleTasks() {
    const query = search.toLowerCase();
    return tasks.filter((t) => {
      if (filter !== 'all' && t.status.toLowerCase() !== filter) return false;
      if (group === '@none' && t.group) return false;
      if (group && group !== '@none' && t.group !== group) return false;
      if (query && !matchesSearch(t, query)) return false;
      return true;
    });
  }

  // matchesSearch 报告任务是否匹配已小写的搜索关键字。
  function matchesSearch(t, needle) {
    const fields = [t.url, t.save_path, UI.taskDisplayName(t), t.final_url,
      t.error_message, t.digest, t.group];
    for (let i = 0; i < fields.length; i++) {
      if (fields[i] && String(fields[i]).toLowerCase().indexOf(needle) >= 0) return true;
    }
    return false;
  }

  // taskSubtitle 组装任务行的副标题：分组、限速、定时与协议。
  //
  // 字段与桌面端 task_row.go 的 rowValues 一致（分组/限速/定时三段），
  // 协议是 Web 端表格特有的列，单独并入同一行展示。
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

  // sizeText 返回任务大小的显示文本：已下载 / 总大小，BT 任务额外附
  // 分享率（与桌面端 taskRowSizeText 一致）。
  function sizeText(t) {
    if (!(t.total_size > 0)) return I18n.t('taskRowSizeUnknown');
    let text = UI.fmtBytes(t.total_size);
    if (t.downloaded > 0 && t.downloaded < t.total_size) {
      text = UI.fmtBytes(t.downloaded) + ' / ' + text;
    }
    if (UI.isBTTask(t) && t.downloaded > 0) {
      text += ' · ' + I18n.t('detailsBtRatio') + ' ' + UI.btRatio(t.bt_uploaded, t.downloaded);
    }
    return text;
  }

  // etaText 返回剩余时间文案。与桌面端 etaText 一致：拿不到总大小就说
  // 「未知」，已下完显示「完成」，否则用事件里的 ETA（带区间时给区间）。
  function etaText(t) {
    if (!(t.total_size > 0)) return I18n.t('taskRowEtaUnknown');
    if (t.downloaded >= t.total_size) return I18n.t('taskRowEtaDone');
    if (t.eta_seconds > 0) {
      const time = UI.fmtDuration(t.eta_seconds);
      if (t.eta_low > 0 && t.eta_high > t.eta_low) {
        return I18n.t('taskRowEtaRangeFormat', {
          time: time, low: UI.fmtDuration(t.eta_low), high: UI.fmtDuration(t.eta_high),
        });
      }
      return I18n.t('taskRowEtaFormat', { time: time });
    }
    return I18n.t('taskRowEtaUnknown');
  }

  function renderTasks() {
    const body = UI.$('task-body');
    const rows = visibleTasks();
    UI.clear(body);

    const empty = UI.$('empty-state');
    if (!rows.length) {
      empty.hidden = false;
      empty.textContent = tasks.length ? I18n.t('taskListEmptyFiltered') : I18n.t('taskListEmpty');
    } else {
      empty.hidden = true;
    }

    rows.forEach((t) => body.appendChild(renderRow(t)));

    // 统计信息
    const downloading = tasks.filter((x) => x.status === 'Downloading').length;
    const completed = tasks.filter((x) => x.status === 'Completed').length;
    UI.$('task-stats').textContent = I18n.t('mainStatusTaskStats', {
      total: String(tasks.length), downloading: String(downloading), completed: String(completed),
    });

    // 搜索命中数：与桌面端一致，只有搜索词非空时才显示。
    const countNode = UI.$('search-count');
    if (countNode) {
      countNode.hidden = !search;
      if (search) countNode.textContent = I18n.t('mainToolbarSearchResults', { count: String(rows.length) });
    }
  }

  function renderRow(t) {
    const pct = UI.taskProgress(t);
    const isPreparing = preparing[t.id] === true;
    const statusLabel = isPreparing ? I18n.t('taskRowStatusPreparing') : UI.taskStatusText(t);

    // 名称列：标题 + 副标题。优先级与桌面端一致，只在高/紧急时显示。
    const titleBits = [UI.el('span', { class: 'title', title: UI.taskDisplayName(t), text: UI.taskDisplayName(t) })];
    if (t.priority > 0) {
      titleBits.push(UI.el('span', {
        class: 'pri',
        text: UI.priorityText(t.priority),
      }));
    }
    const nameCell = UI.el('td', { class: 'col-name' }, [
      UI.el('div', { class: 'task-name' }, titleBits),
      UI.el('div', { class: 'task-sub' }, [
        UI.el('span', { class: 'sub', title: t.url, text: taskSubtitle(t) }),
        // 添加时间：桌面端任务行末尾固定显示这一项。
        UI.el('span', { class: 'created', text: I18n.t('taskRowCreatedAtPrefix') + UI.fmtDateTime(t.created_at) }),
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

    // 行内操作与桌面端一样是纯图标按钮：图形来自同一套 lucide 矢量，
    // 文字靠 title 给出，鼠标悬停能看到。
    const actions = UI.el('div', { class: 'row-actions' });
    // 与桌面端 task_row.go 的状态映射一致：「恢复做种」与「重新下载」是
    // 两个独立动作（图标与 API 都不同），不能把已完成的 BT 任务只给一个
    // 「重新下载」按钮——否则想做种的用户一点就会把进度清零重下。
    const bt = UI.isBTTask(t);
    if (t.status === 'Downloading' || (t.status === 'Pending' && isPreparing)) {
      actions.appendChild(iconButton('pause', I18n.t('taskRowActionPause'),
        () => taskAction(t, 'pause')));
    } else if (t.status === 'Seeding') {
      actions.appendChild(iconButton('pause', I18n.t('taskRowActionStopSeeding'),
        () => taskAction(t, 'stop-seeding')));
    } else if (t.status === 'Completed') {
      if (bt) {
        actions.appendChild(iconButton('play', I18n.t('taskRowActionResumeSeeding'),
          () => taskAction(t, 'resume-seeding')));
      }
      actions.appendChild(iconButton('rotate-ccw', I18n.t('taskRowActionRedownload'),
        () => taskAction(t, 'redownload')));
    } else {
      const startIcon = t.status === 'FileLost' ? 'download' : (t.status === 'Failed' ? 'rotate-ccw' : 'play');
      actions.appendChild(iconButton(startIcon, I18n.t('taskRowActionStart'),
        () => taskAction(t, 'start')));
    }
    actions.appendChild(iconButton('info', I18n.t('taskRowActionDetails'),
      () => DetailDialog.open(t, speeds[t.id])));
    actions.appendChild(iconButton('pencil', I18n.t('taskRowActionEdit'),
      () => TaskDialog.open('edit', t)));
    actions.appendChild(iconButton('trash-2', I18n.t('taskRowActionDelete'),
      () => taskAction(t, 'delete'), 'danger'));

    const tr = UI.el('tr', null, [
      nameCell,
      UI.el('td', { class: 'col-size', text: sizeText(t) }),
      progressCell,
      speedCell,
      etaCell,
      statusCell,
      UI.el('td', { class: 'col-actions' }, [actions]),
    ]);
    tr.addEventListener('click', (ev) => {
      if (ev.target.closest('button')) return;
      DetailDialog.open(t, speeds[t.id]);
    });
    // 右键菜单：与桌面端 task_row.go 的 buildContextMenu 相对应。
    // 桌面端还有「打开文件夹 / 打开文件」——它们唤起的是**服务器**上的
    // 文件管理器，浏览器端无法代劳，因此不提供；其余条目都有对应实现。
    tr.addEventListener('contextmenu', (ev) => {
      ev.preventDefault();
      openRowMenu(t, ev.clientX, ev.clientY);
    });
    return tr;
  }

  // openRowMenu 在指定位置弹出任务行的右键菜单。
  function openRowMenu(t, x, y) {
    closeMenus(null);
    const menu = UI.el('div', { class: 'menu row-menu' });
    menu.hidden = false;

    const item = (label, onClick, cls) => {
      const btn = UI.el('button', {
        type: 'button', class: 'menu-item' + (cls ? ' ' + cls : ''), text: label,
        onclick: () => { closeMenus(null); onClick(); },
      });
      menu.appendChild(btn);
      return btn;
    };

    item(I18n.t('taskRowActionCopyLink'), async () => {
      const ok = await UI.copyText(t.url || '');
      UI.toast(ok ? I18n.t('webCopied') : I18n.t('webCopyFailed'), ok ? 'ok' : 'bad');
    });
    const infohash = UI.magnetInfoHash(t.url);
    if (infohash) {
      item(I18n.t('taskRowActionCopyInfoHash'), async () => {
        const ok = await UI.copyText(infohash);
        UI.toast(ok ? I18n.t('webCopied') : I18n.t('webCopyFailed'), ok ? 'ok' : 'bad');
      });
    }
    if (UI.isBTTask(t)) {
      item(I18n.t('taskRowActionExportTorrent'), () => DetailDialog.exportTorrent(t));
    }

    menu.appendChild(UI.el('div', { class: 'menu-sep' }));

    // 状态操作：与桌面端上下文菜单的状态分支一致。
    const statusAction = (label, action) => item(label, () => taskAction(t, action));
    switch (t.status) {
      case 'Downloading':
      case 'Pending':
        statusAction(I18n.t('taskRowActionPause'), 'pause');
        break;
      case 'Paused':
      case 'Failed':
      case 'FileLost':
        statusAction(I18n.t('taskRowActionStart'), 'start');
        break;
      case 'Seeding':
        statusAction(I18n.t('taskRowActionStopSeeding'), 'stop-seeding');
        break;
      case 'Completed':
        statusAction(I18n.t('taskRowActionRedownload'), 'redownload');
        if (UI.isBTTask(t)) {
          statusAction(I18n.t('taskRowActionResumeSeeding'), 'resume-seeding');
        }
        break;
      default:
        break;
    }

    menu.appendChild(UI.el('div', { class: 'menu-sep' }));

    // 优先级子菜单：桌面端是子菜单，这里用同一组选项平铺（行为等价）。
    const prioLabel = UI.el('div', { class: 'menu-head', text: I18n.t('taskRowActionSetPriority') });
    menu.appendChild(prioLabel);
    [0, 1, 2].forEach((value) => {
      const label = UI.priorityText(value);
      const btn = item(label, () => setPriority(t, value));
      if (t.priority === value) btn.classList.add('checked');
    });

    menu.appendChild(UI.el('div', { class: 'menu-sep' }));
    item(I18n.t('taskRowActionEdit'), () => TaskDialog.open('edit', t));
    item(I18n.t('taskRowActionDetails'), () => DetailDialog.open(t, speeds[t.id]));
    item(I18n.t('taskRowActionDelete'), () => taskAction(t, 'delete'), 'danger');

    document.body.appendChild(menu);
    positionMenu(menu, x, y);
  }

  // positionMenu 把菜单放到点击处，并保证不超出视口。
  function positionMenu(menu, x, y) {
    const rect = menu.getBoundingClientRect();
    const left = Math.max(6, Math.min(x, window.innerWidth - rect.width - 6));
    const top = Math.max(6, Math.min(y, window.innerHeight - rect.height - 6));
    menu.style.left = left + 'px';
    menu.style.top = top + 'px';
  }

  // setPriority 设置任务调度优先级（0 普通 / 1 高 / 2 紧急）。
  async function setPriority(t, value) {
    try {
      await API.call('set_priority', { id: t.id, priority: value });
      await loadTasks();
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
    }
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
          // 与桌面端 taskRowSignals.redownload 一致：直接清零进度并重新开始，
          // 不额外弹确认。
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
    UI.toast(I18n.t('webTaskDeleted'));
    await loadTasks();
  }

  // reportBulkFailures 把批量操作中单条任务的失败汇总提示，不再静默丢弃
  // （与桌面端 reportBulkFailures 同一套：每条失败带任务名）。
  function reportBulkFailures(failures) {
    if (!failures.length) return;
    UI.toast(failures.join('\n'), 'bad');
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
      const failures = [];
      for (const t of rows.filter((x) => x.status === want)) {
        try {
          await API.call('delete', { id: t.id, delete_files: false });
        } catch (e) {
          failures.push(UI.taskDisplayName(t) + ': ' + (e.message || e));
        }
      }
      reportBulkFailures(failures);
      await loadTasks();
      return;
    }

    const failures = [];
    const run = async (t, call, payload) => {
      try {
        await API.call(call, payload);
      } catch (e) {
        failures.push(UI.taskDisplayName(t) + ': ' + (e.message || e));
      }
    };
    if (action === 'pause') {
      for (const t of rows) {
        if (t.status !== 'Downloading' && t.status !== 'Pending') continue;
        await run(t, 'pause', { id: t.id });
      }
    } else if (action === 'resume') {
      for (const t of rows) {
        if (t.status !== 'Paused') continue;
        await run(t, 'start', { id: t.id });
      }
    } else if (action === 'retry') {
      for (const t of rows) {
        if (t.status !== 'Failed') continue;
        await run(t, 'start', { id: t.id });
      }
    }
    reportBulkFailures(failures);
    await loadTasks();
  }

  // ------------------------------------------------------------ 侧边栏

  // renderSidebar 画侧边栏：状态筛选 + 分组。
  //
  // 与桌面端一致：分组区固定先列「全部」，再列「未分组」，最后按名称排序
  // 列各分组；计数为 0 时不显示徽标（桌面端此时把计数信号置空，Badge 随之隐藏）。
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
        onclick: () => { filter = f.id; renderSidebar(); renderTasks(); closeDrawerIfNarrow(); },
      }, [
        UI.el('span', { text: I18n.t(f.labelKey) }),
        count > 0 ? UI.el('span', { class: 'count', text: String(count) }) : null,
      ]));
      host.appendChild(li);
    });

    const groups = UI.$('group-list');
    UI.clear(groups);
    const byGroup = Object.create(null);
    let ungrouped = 0;
    tasks.forEach((t) => {
      const name = (t.group || '').trim();
      if (!name) {
        ungrouped++;
        return;
      }
      byGroup[name] = (byGroup[name] || 0) + 1;
    });
    const names = Object.keys(byGroup).sort();

    // 「全部」是分组区的固定条目：点击后清除分组过滤，查看全部分组。
    groups.appendChild(UI.el('li', {}, [
      UI.el('button', {
        type: 'button',
        class: 'side-item' + (!group ? ' active' : ''),
        onclick: () => { group = ''; renderSidebar(); renderTasks(); closeDrawerIfNarrow(); },
      }, [
        UI.el('span', { text: I18n.t('mainFilterAll') }),
        tasks.length > 0 ? UI.el('span', { class: 'count', text: String(tasks.length) }) : null,
      ]),
    ]));

    // 「未分组」是固定条目：桌面端即使没有未分组任务也列出它。
    groups.appendChild(UI.el('li', {}, [
      UI.el('button', {
        type: 'button',
        class: 'side-item' + (group === '@none' ? ' active' : ''),
        onclick: () => { group = '@none'; renderSidebar(); renderTasks(); closeDrawerIfNarrow(); },
      }, [
        UI.el('span', { text: I18n.t('mainFilterUngrouped') }),
        ungrouped > 0 ? UI.el('span', { class: 'count', text: String(ungrouped) }) : null,
      ]),
    ]));

    names.forEach((name) => {
      groups.appendChild(UI.el('li', {}, [
        UI.el('button', {
          type: 'button',
          class: 'side-item' + (group === name ? ' active' : ''),
          onclick: () => { group = name; renderSidebar(); renderTasks(); closeDrawerIfNarrow(); },
        }, [
          UI.el('span', { text: name }),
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
    node.textContent = ok ? I18n.t('webConnectionOk') : I18n.t('webConnectionLost');
  }

  // ------------------------------------------------------------ 磁盘占用

  let diskTimer = null;

  // refreshDisk 拉一次磁盘占用。桌面端的状态栏有这一格，Web 端靠 /disk
  // 端点补齐：契约里没有磁盘信息的方法，业务 API 也代理不到。
  async function refreshDisk() {
    const label = UI.$('disk-label');
    if (!label) return;
    const res = await API.diskInfo();
    if (!res) {
      label.textContent = I18n.t('mainStatusDiskUnavailable');
      setDiskPct(0);
      return;
    }
    if (res.unset) {
      label.textContent = I18n.t('mainStatusDiskUnset');
      setDiskPct(0);
      return;
    }
    if (!res.total) {
      label.textContent = I18n.t('mainStatusDiskUnavailable');
      setDiskPct(0);
      return;
    }
    const frac = 1 - Number(res.free) / Number(res.total);
    label.textContent = I18n.t('mainStatusDiskFormat', {
      free: UI.fmtBytes(res.free), total: UI.fmtBytes(res.total),
    });
    setDiskPct(frac);
  }

  // setDiskPct 画占用条：85% 起转黄，95% 起转红。
  function setDiskPct(frac) {
    const bar = UI.$('disk-bar');
    if (!bar) return;
    const fill = bar.querySelector('i');
    const value = Math.max(0, Math.min(1, frac || 0));
    if (fill) fill.style.width = (value * 100).toFixed(1) + '%';
    bar.classList.toggle('warn', value >= 0.85 && value < 0.95);
    bar.classList.toggle('danger', value >= 0.95);
  }

  // startDiskWatch 定时刷新磁盘占用。桌面端也是定时刷的（30 秒一刷）。
  function startDiskWatch() {
    stopDiskWatch();
    refreshDisk();
    diskTimer = setInterval(refreshDisk, 30000);
  }

  function stopDiskWatch() {
    if (diskTimer) {
      clearInterval(diskTimer);
      diskTimer = null;
    }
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
        // 详情面板开着时直接把流事件喂给它：状态/进度/速度实时更新，
        // 不必在面板里再定时全量拉 list。
        DetailDialog.onTaskEvent(ev.task, typeof ev.speed_bps === 'number' ? ev.speed_bps : undefined);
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

  // getTask 返回本地缓存里该任务的最新快照（由 list 与事件流共同维护），
  // 供详情面板在轮询 BT 详情时顺带同步任务状态，避免再发一次 list。
  function getTask(id) {
    for (let i = 0; i < tasks.length; i++) {
      if (tasks[i].id === id) return tasks[i];
    }
    return null;
  }

  // onSettingsChanged 供设置页在保存成功后回调：缓存最新的设置快照，
  // 工具栏与新建任务对话框都从这份快照里读默认保存目录等字段。
  function onSettingsChanged(next) {
    if (next && typeof next === 'object') settings = next;
  }

  // getSettings 返回当前缓存的设置快照，供任务对话框读默认保存目录等项。
  function getSettings() { return settings; }

  // isPreparing 供任务编辑对话框判断 Pending 任务是否处于准备阶段（需要锁定
  // 保存路径与线程数，与桌面端 IsPreparing 判定一致）。
  function isPreparing(id) { return preparing[id] === true; }

  return { boot, setLanguage, onTaskChanged, onSettingsChanged, getSettings, loadTasks, getTask, isPreparing };
})();

document.addEventListener('DOMContentLoaded', () => {
  App.boot();
});
