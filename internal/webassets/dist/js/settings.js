/* =====================================================================
   settings.js —— 设置页
   ---------------------------------------------------------------------
   设置项很多，但形状高度一致（文本/数字/开关/下拉/多行文本）。所以这里
   用一张**字段表**驱动：每个字段写清楚 key、类型、标签、所属页签与分组，
   渲染与取值都从表里走。加一个设置项只要往表里加一行。

   保存时把表单值**合并回完整设置对象**再提交：契约里的 save_settings
   接收的是整个 Settings，只提交部分字段会把没提交的那些清零。
   ===================================================================== */

const SettingsPage = (() => {
  'use strict';

  const OPT = UI.OPTIONS;

  // TABS 与桌面端设置页的页签集合、顺序、标题完全一致（settings_dialog.go）。
  const TABS = [
    { id: 'general', labelKey: 'settingsTabGeneral' },
    { id: 'download', labelKey: 'settingsTabDownload' },
    { id: 'limit', labelKey: 'settingsTabLimit' },
    { id: 'network', labelKey: 'settingsTabNetwork' },
    { id: 'bittorrent', labelKey: 'settingsTabBittorrent' },
    { id: 'adaptive', labelKey: 'settingsTabAdaptive' },
    { id: 'remote', labelKey: 'settingsTabRemote' },
    { id: 'about', labelKey: 'settingsTabAbout' },
  ];

  // FIELDS 是设置项清单，页签归属、字段顺序、label/placeholder/hint/unit、
  // min/max/step 与桌面端 settings_dialog.go 对齐；所有文案都取共享语言包
  // 里桌面端同款 key，不另造 Web 同义标签。
  // when(values) 对应桌面端 ui.Show(...) 的条件显隐：隐藏的字段不销毁，
  // collect() 仍会带上原值，保存时不会把未展示字段清零。
  const FIELDS = [
    // 通用
    { key: 'language', type: 'select', tab: 'general', label: 'settingsLabelLanguage', options: I18n.LANG_OPTIONS, live: true },
    { key: 'rpc_transport', type: 'select', tab: 'general', label: 'settingsLabelRpcTransport', options: OPT.rpcTransports },
    { key: 'auto_start', type: 'checkbox', tab: 'general', label: 'settingsLabelAutoStart' },
    { key: 'start_minimized', type: 'checkbox', tab: 'general', label: 'settingsLabelStartMinimized' },
    { key: 'light_mode', type: 'checkbox', tab: 'general', label: 'settingsLabelLightMode' },
    { key: 'resume_on_startup', type: 'checkbox', tab: 'general', label: 'settingsLabelResumeOnStartup' },
    { key: 'confirm_before_exit', type: 'checkbox', tab: 'general', label: 'settingsLabelConfirmBeforeExit' },
    { key: 'desktop_notifications', type: 'checkbox', tab: 'general', label: 'settingsLabelDesktopNotifications' },
    { key: 'clipboard_watch', type: 'checkbox', tab: 'general', label: 'settingsLabelClipboardWatch', hint: 'settingsClipboardWatchDesc' },
    { key: 'post_download_action', type: 'select', tab: 'general', label: 'settingsLabelPostDownloadAction', options: OPT.postActions },
    {
      key: 'post_download_script', type: 'text', tab: 'general', label: 'settingsLabelPostDownloadScript',
      placeholder: 'settingsPostDownloadScriptPlaceholder',
      when: (v) => v.post_download_action === 'run_script',
    },
    { key: 'task_sort', type: 'select', tab: 'general', label: 'settingsLabelSort', options: OPT.sorts },

    // 下载
    { key: 'default_save_dir', type: 'text', tab: 'download', label: 'settingsLabelSaveDir' },
    { key: 'default_threads', type: 'number', tab: 'download', label: 'settingsLabelThreads', min: 1, max: 64 },
    { key: 'max_concurrent', type: 'number', tab: 'download', label: 'settingsLabelMaxConcurrent', min: 1, max: 64 },
    { key: 'min_chunk_size', type: 'number', tab: 'download', label: 'settingsLabelMinChunk', unit: 'settingsLabelMinChunkUnit', min: 1, max: 1024, scale: 1048576 },
    { key: 'max_retries', type: 'number', tab: 'download', label: 'settingsLabelMaxRetries', hint: 'settingsMaxRetriesDesc', min: 1, max: 32 },
    { key: 'stall_timeout_sec', type: 'number', tab: 'download', label: 'settingsLabelStallTimeout', hint: 'settingsStallTimeoutDesc', min: 5, max: 3600 },
    { key: 'ftp_passive', type: 'checkbox', tab: 'download', label: 'settingsLabelFtp' },
    { key: 'prealloc', type: 'checkbox', tab: 'download', label: 'settingsLabelPrealloc' },

    // 限速
    { key: 'limit_enabled', type: 'checkbox', tab: 'limit', label: 'trayMenuLimit', hint: 'trayMenuLimitTooltip' },
    { key: 'download_limit_kib', type: 'number', tab: 'limit', label: 'settingsLabelDownloadLimit', placeholder: 'settingsDownloadLimitPlaceholder', unit: 'settingsDownloadLimitUnit', min: 0, max: 10485760 },
    { key: 'upload_limit_kib', type: 'number', tab: 'limit', label: 'settingsLabelUploadLimit', placeholder: 'settingsDownloadLimitPlaceholder', unit: 'settingsDownloadLimitUnit', min: 0, max: 10485760 },
    { key: 'bandwidth_broker', type: 'checkbox', tab: 'limit', label: 'settingsLabelBandwidthBroker', when: (v) => !!v.adaptive_enabled },
    {
      key: 'bandwidth_bt_download_weight', type: 'number', tab: 'limit', label: 'settingsLabelBandwidthBTDownloadWeight', min: 1, max: 16,
      when: (v) => !!(v.adaptive_enabled && v.bandwidth_broker),
    },

    // 网络
    { key: 'user_agent', type: 'text', tab: 'network', label: 'settingsLabelUa', placeholder: 'settingsUaPlaceholder' },
    { key: 'cookies', type: 'text', tab: 'network', label: 'settingsLabelCookies', placeholder: 'settingsCookiesPlaceholder' },
    { key: 'proxy_mode', type: 'select', tab: 'network', label: 'settingsLabelProxyMode', options: OPT.proxyModes },
    {
      key: 'proxy_auto_config_url', type: 'text', tab: 'network', label: 'settingsLabelProxyPAC', placeholder: 'settingsProxyPACPlaceholder',
      when: (v) => v.proxy_mode === 'system',
    },
    {
      key: 'proxy_url', type: 'text', tab: 'network', label: 'settingsLabelProxyURL', placeholder: 'settingsProxyURLPlaceholder',
      when: (v) => v.proxy_mode === 'manual',
    },
    {
      key: 'proxy_bypass', type: 'text', tab: 'network', label: 'settingsLabelProxyBypass', placeholder: 'settingsProxyBypassPlaceholder',
      when: (v) => v.proxy_mode === 'manual',
    },

    // BitTorrent（顺序与桌面 bittorrentPane 一致）
    { key: 'bt_port', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtPort', placeholder: 'settingsBtPortPlaceholder', min: 0, max: 65535 },
    { key: 'bt_max_concurrent', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtMaxConcurrent', placeholder: 'settingsBtMaxConcurrentPlaceholder', min: 1, max: 64 },
    { key: 'bt_max_seeding', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtMaxSeeding', placeholder: 'settingsBtMaxSeedingPlaceholder', min: 1, max: 64 },
    { key: 'bt_max_uploading', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtMaxUploading', placeholder: 'settingsBtMaxUploadingPlaceholder', min: 1, max: 64 },
    { key: 'bt_seed_rotate_min', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtSeedRotate', placeholder: 'settingsBtSeedRotatePlaceholder', min: 0, max: 1440 },
    { key: 'bt_seed_min_dwell_min', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtSeedMinDwell', placeholder: 'settingsBtSeedMinDwellPlaceholder', min: 0, max: 60 },
    { key: 'bt_max_peers', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtPeers', placeholder: 'settingsBtPeersPlaceholder', min: 1, max: 1000 },
    { key: 'bt_max_unverified_mib', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtMaxUnverified', placeholder: 'settingsBtMaxUnverifiedPlaceholder', min: 16, max: 4096 },
    { key: 'bt_max_peer_req_kib', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtMaxPeerReq', placeholder: 'settingsBtMaxPeerReqPlaceholder', min: 256, max: 65536 },
    { key: 'bt_peers_high_water', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtPeersHighWater', placeholder: 'settingsBtPeersHighWaterPlaceholder', min: 100, max: 10000 },
    { key: 'bt_dht', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtDHT' },
    { key: 'bt_pex', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtPEX' },
    { key: 'bt_encryption', type: 'select', tab: 'bittorrent', label: 'settingsLabelBtEncryption', hint: 'settingsBtNetworkRestartHint', options: OPT.btEncryptionModes },
    { key: 'bt_ipv6_mode', type: 'select', tab: 'bittorrent', label: 'settingsLabelBtIPv6Mode', options: OPT.btIPv6Modes },
    { key: 'bt_http_tracker', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtHTTPTracker' },
    { key: 'bt_udp_tracker', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtUDPTracker' },
    { key: 'bt_local_discovery', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtLSD' },
    { key: 'bt_utp', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtUTP' },
    { key: 'bt_upnp', type: 'checkbox', tab: 'bittorrent', label: 'settingsLabelBtUPnP' },
    { key: 'bt_seed_ratio', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtSeeding', placeholder: 'settingsBtSeedingPlaceholder', min: 0, step: '0.01' },
    { key: 'bt_seed_time_limit_min', type: 'number', tab: 'bittorrent', label: 'settingsLabelBtSeedTimeLimit', placeholder: 'settingsBtSeedTimeLimitPlaceholder', min: 0, max: 525600 },
    { key: 'bt_trackers', type: 'textarea', tab: 'bittorrent', label: 'settingsLabelBtTrackers', placeholder: 'settingsBtTrackersPlaceholder' },

    // 自适应
    { key: 'adaptive_enabled', type: 'checkbox', tab: 'adaptive', label: 'settingsLabelAdaptiveEnabled' },
    { key: 'adaptive_concurrency', type: 'checkbox', tab: 'adaptive', label: 'settingsLabelAdaptiveConcurrency', when: (v) => !!v.adaptive_enabled },
    {
      key: 'adaptive_min_concurrency', type: 'number', tab: 'adaptive', label: 'settingsLabelAdaptiveMinConcurrency',
      placeholder: 'settingsAdaptiveMinPlaceholder', min: 1, max: 64,
      when: (v) => !!(v.adaptive_enabled && v.adaptive_concurrency),
    },
    {
      key: 'adaptive_max_concurrency', type: 'number', tab: 'adaptive', label: 'settingsLabelAdaptiveMaxConcurrency',
      placeholder: 'settingsAdaptiveMaxPlaceholder', min: 1, max: 64,
      when: (v) => !!(v.adaptive_enabled && v.adaptive_concurrency),
    },
    { key: 'adaptive_retry', type: 'checkbox', tab: 'adaptive', label: 'settingsLabelAdaptiveRetry', when: (v) => !!v.adaptive_enabled },
    { key: 'multi_source', type: 'checkbox', tab: 'adaptive', label: 'settingsLabelMultiSource', when: (v) => !!v.adaptive_enabled },

    // 远程服务
    { key: 'remote_enabled', type: 'checkbox', tab: 'remote', label: 'settingsRemoteEnableLabel' },
    { key: 'remote_mode', type: 'select', tab: 'remote', label: 'settingsRemoteModeLabel', options: OPT.remoteModes },
    { key: 'remote_host', type: 'text', tab: 'remote', label: 'settingsRemoteHostLabel' },
    { key: 'remote_port', type: 'number', tab: 'remote', label: 'settingsRemotePortLabel', min: 1, max: 65535 },
    {
      key: 'remote_static_dir', type: 'text', tab: 'remote', label: 'settingsRemoteStaticDirLabel', hint: 'settingsRemoteStaticDirHint',
      when: (v) => v.remote_mode === 'api_static',
    },
    { key: 'remote_tls_cert', type: 'text', tab: 'remote', label: 'settingsRemoteTLSCertLabel', hint: 'settingsRemoteTLSHint' },
    { key: 'remote_tls_key', type: 'text', tab: 'remote', label: 'settingsRemoteTLSKeyLabel' },

    // 关于（桌面 aboutPane 里的设置项）
    { key: 'log_level', type: 'select', tab: 'about', label: 'settingsLogLevelLabel', options: OPT.logLevels },
  ];

  let settings = null;
  let activeTab = 'general';
  const inputs = {};
  const specsByKey = {};
  let fieldRows = []; // { spec, row }，用于按条件显隐切换隐藏状态

  // lastPersistErr 记录上一次已经提示过的保存错误：同一条错误只提示一次，
  // 避免连续输入时被同一个对话框反复打断（与桌面端 settingsPersist 的
  // lastPersistErr 同一套做法）。
  let lastPersistErr = '';

  function renderTabs() {
    const host = UI.$('settings-tabs');
    UI.clear(host);
    TABS.forEach((tab) => {
      const btn = UI.el('button', {
        type: 'button',
        class: 'tab-btn' + (tab.id === activeTab ? ' active' : ''),
        text: I18n.t(tab.labelKey),
        onclick: () => { activeTab = tab.id; renderTabs(); renderPanes(); },
      });
      host.appendChild(btn);
    });
  }

  function renderPanes() {
    const host = UI.$('settings-panes');
    UI.clear(host);
    Object.keys(inputs).forEach((k) => delete inputs[k]);
    fieldRows = [];

    TABS.forEach((tab) => {
      const pane = UI.el('div', { class: 'pane' + (tab.id === activeTab ? ' active' : '') });
      const box = UI.el('div', { class: 'group' });
      FIELDS.forEach((spec) => {
        if (spec.tab !== tab.id) return;
        // 带 scale 的字段（分块大小）在表单里以 MiB 显示，存库是字节：
        // 桌面端 settings_dialog.go 同样在界面值上乘除 1<<20。
        let initial = settings ? settings[spec.key] : undefined;
        if (spec.scale && initial !== undefined && initial !== null) {
          initial = Math.round(Number(initial) / spec.scale);
        }
        const built = UI.buildField(spec, initial);
        inputs[spec.key] = built.input;
        fieldRows.push({ spec: spec, row: built.row });
        if (spec.live) built.input.addEventListener('change', onLiveChange);
        else built.input.addEventListener('change', onFieldChange);
        built.input.addEventListener('change', applyVisibility);
        built.input.addEventListener('input', applyVisibility);
        // 与桌面端一致：设置项改完立即落盘，没有「保存」按钮。
        specsByKey[spec.key] = spec;
        box.appendChild(built.row);
      });
      pane.appendChild(box);

      if (tab.id === 'general') {
        pane.appendChild(backupBox());
        pane.appendChild(resetBox());
      }
      if (tab.id === 'limit') pane.appendChild(bandwidthScheduleBox());
      if (tab.id === 'adaptive') pane.appendChild(adaptiveExtras());
      if (tab.id === 'about') pane.appendChild(aboutBox());
      if (tab.id === 'remote') {
        pane.appendChild(remoteAccountBox());
        pane.appendChild(oauthBox());
      }

      host.appendChild(pane);
    });
    applyVisibility();
  }

  // onFieldChange 在某个设置项改动后立即把整份设置写回服务端。
  //
  // 桌面端是「每次修改立即 persist()」——这里同样不设保存按钮。写回的是
  // 合并后的完整设置对象：契约里的 save_settings 收的是整个 Settings，
  // 只提交部分字段会把没提交的那些清零。
  //
  // 数字项越界或非法时与桌面端 bindIntSetting 一样不采纳：保留上一个
  // 有效值（把控件弹回去），不发请求。
  async function onFieldChange(ev) {
    const key = ev.target.dataset.key;
    if (!key || !settings) return;
    const spec = specsByKey[key];
    const value = readValue(ev.target);
    if (value === undefined) return;
    if (spec && spec.type === 'number') {
      const n = Number(value);
      const min = spec.min !== undefined ? Number(spec.min) : -Infinity;
      const max = spec.max !== undefined ? Number(spec.max) : Infinity;
      if (!Number.isFinite(n) || n < min || n > max) {
        ev.target.value = settings[key] !== undefined ? settings[key] : '';
        return;
      }
    }
    if (settings[key] === value) return;
    const stored = spec && spec.scale ? Number(value) * spec.scale : value;
    if (settings[key] === stored) return;
    const payload = Object.assign({}, settings, { [key]: stored });
    try {
      await API.call('save_settings', payload);
      settings = payload;
      lastPersistErr = '';
      if (App && App.onSettingsChanged) App.onSettingsChanged(payload);
    } catch (e) {
      const msg = e.message || I18n.t('commonError');
      if (msg !== lastPersistErr) {
        lastPersistErr = msg;
        UI.toast(msg, 'bad');
      }
    }
  }

  // readValue 按控件类型读出值（与 collect 同一套规则）。
  function readValue(input) {
    if (!input) return undefined;
    if (input.type === 'checkbox') return input.checked;
    if (input.type === 'number') return input.value === '' ? 0 : Number(input.value);
    return input.value;
  }


  // applyVisibility 按桌面端条件显隐规则切换行显示；隐藏行的值仍保留在
  // inputs 里，collect() 照常读取，保存不会把未展示字段清零。
  function applyVisibility() {
    if (!fieldRows.length) return;
    const values = collect();
    fieldRows.forEach((entry) => {
      entry.row.hidden = entry.spec.when ? !entry.spec.when(values) : false;
    });
    // 时段限速编辑器与带宽权重同条件（自适应 + 带宽代理都开才显示）。
    const sched = UI.$('bw-schedule-box');
    if (sched) sched.hidden = !(values.adaptive_enabled && values.bandwidth_broker);
  }

  // onLiveChange 处理「改了立刻生效」的字段（目前只有语言）。
  async function onLiveChange(ev) {
    const key = ev.target.dataset.key;
    if (key !== 'language') return;
    const value = ev.target.value;
    await App.setLanguage(value);
    // 语言不在 onFieldChange 里走，这里同步页面本地快照，免得下次
    // 保存别的字段时把语言改回旧值。
    if (settings) settings.language = value;
  }

  function adaptiveExtras() {
    const box = UI.el('div', { class: 'group' }, [UI.el('h4', { text: I18n.t('settingsLabelResetSourceProfiles') })]);
    const btn = UI.el('button', {
      type: 'button', class: 'btn', text: I18n.t('settingsResetSourceProfilesBtn'),
      onclick: async () => {
        const ok = await UI.confirmDialog({
          title: I18n.t('settingsResetSourceProfilesConfirmTitle'),
          message: I18n.t('settingsResetSourceProfilesConfirmMessage'),
          buttons: [
            { value: 'cancel', label: I18n.t('commonCancel') },
            { value: 'ok', label: I18n.t('commonOk'), cls: 'primary' },
          ],
        });
        if (ok !== 'ok') return;
        try {
          await API.call('reset_source_profiles', {});
          UI.toast(I18n.t('webSuccess'));
        } catch (e) {
          UI.toast(e.message, 'bad');
        }
      },
    });
    box.appendChild(UI.el('div', { class: 'row' }, [UI.el('div'), UI.el('div', { class: 'control' }, [btn])]));
    return box;
  }

  // remoteAccountBox 是内置用户配置面板——它走的是另一组契约方法
  // （remote_builtin_get / remote_builtin_configure），不随设置整体保存。
  function remoteAccountBox() {
    const box = UI.el('div', { class: 'group' }, [UI.el('h4', { text: I18n.t('settingsRemoteUserGroup') })]);
    const nameInput = UI.el('input', { type: 'text' });
    const passInput = UI.el('input', { type: 'password', placeholder: I18n.t('settingsRemotePasswordLabel') });
    const status = UI.el('div', { class: 'status-line', text: I18n.t('taskListLoading') });
    // 面板没有禁用开关，保存时必须回传当前禁用状态：否则「改用户名/密码」
    // 这种无关保存会把被禁用的账号悄悄恢复启用。
    let builtinDisabled = false;

    function row(label, control) {
      return UI.el('div', { class: 'row' }, [UI.el('label', { text: label }), UI.el('div', { class: 'control' }, [control])]);
    }

    box.appendChild(row(I18n.t('settingsRemoteUsernameLabel'), nameInput));
    box.appendChild(row(I18n.t('settingsRemotePasswordLabel'), passInput));

    const saveBtn = UI.el('button', {
      type: 'button', class: 'btn primary', text: I18n.t('settingsRemoteSaveUserBtn'),
      onclick: async () => {
        try {
          await API.call('remote_builtin_configure', {
            username: nameInput.value.trim(),
            password: passInput.value,
            disabled: builtinDisabled,
          });
          passInput.value = '';
          UI.toast(I18n.t('settingsRemoteUserSaved'));
          loadBuiltinUser(nameInput, status, (d) => { builtinDisabled = d; });
        } catch (e) {
          UI.toast(e.message, 'bad');
        }
      },
    });
    box.appendChild(UI.el('div', { class: 'row' }, [UI.el('div'), UI.el('div', { class: 'control' }, [saveBtn])]));
    box.appendChild(UI.el('div', { class: 'row' }, [UI.el('div'), status]));

    loadBuiltinUser(nameInput, status, (d) => { builtinDisabled = d; });
    return box;
  }

  async function loadBuiltinUser(nameInput, status, onDisabled) {
    try {
      const cfg = await API.call('remote_builtin_get', {});
      if (onDisabled) onDisabled(!!(cfg && cfg.disabled));
      if (cfg && cfg.username) {
        nameInput.value = cfg.username;
        status.textContent = I18n.t('settingsRemoteUserConfigured', { user: cfg.username });
        status.className = 'status-line ok';
      } else {
        nameInput.value = '';
        status.textContent = I18n.t('settingsRemoteUserMissing');
        status.className = 'status-line';
      }
    } catch (e) {
      status.textContent = e.message;
      status.className = 'status-line bad';
    }
  }

  // oauthBox 用表单字段编辑 OAuth 配置（不再让用户手写 JSON），存回
  // settings.remote_oauth_config 时仍序列化成后端契约要求的 JSON 字符串。
  function oauthBox() {
    const box = UI.el('div', { class: 'group' }, [UI.el('h4', { text: I18n.t('settingsRemoteOAuthConfigLabel') })]);
    const raw = (settings && settings.remote_oauth_config) || '';
    let parsed = null;
    if (raw.trim()) {
      try { parsed = JSON.parse(raw); } catch (e) { parsed = null; }
    }
    if (parsed && parsed.provider) {
      // 把配置里的 provider 名记下来：登录页拿不到设置（get_settings 要鉴权），
      // 靠这份缓存才能在登录页找到自定义 provider 的 OAuth 入口。
      try { localStorage.setItem('lgdm.oauth.provider', parsed.provider); } catch (e) { /* 忽略 */ }
    }

    function row(label, control) {
      return UI.el('div', { class: 'row' }, [UI.el('label', { text: label }), UI.el('div', { class: 'control' }, [control])]);
    }

    const enableInput = UI.el('input', { type: 'checkbox' });
    enableInput.checked = !!raw.trim();
    const fieldsWrap = UI.el('div');

    const providerInput = UI.el('input', { type: 'text', placeholder: 'oidc' });
    providerInput.value = (parsed && parsed.provider) || 'oidc';
    const issuerInput = UI.el('input', { type: 'text', placeholder: 'https://idp.example.com' });
    issuerInput.value = (parsed && parsed.issuer) || '';
    const clientIdInput = UI.el('input', { type: 'text' });
    clientIdInput.value = (parsed && parsed.client_id) || '';
    const clientSecretInput = UI.el('input', { type: 'password' });
    clientSecretInput.value = (parsed && parsed.client_secret) || '';
    const scopesInput = UI.el('input', { type: 'text', placeholder: 'openid profile' });
    scopesInput.value = (parsed && Array.isArray(parsed.scopes) && parsed.scopes.length)
      ? parsed.scopes.join(' ') : 'openid profile';
    const usernameClaimInput = UI.el('input', { type: 'text', placeholder: 'preferred_username' });
    usernameClaimInput.value = (parsed && parsed.username_claim) || 'preferred_username';
    const authEPInput = UI.el('input', { type: 'text' });
    authEPInput.value = (parsed && parsed.authorization_endpoint) || '';
    const tokenEPInput = UI.el('input', { type: 'text' });
    tokenEPInput.value = (parsed && parsed.token_endpoint) || '';
    const userinfoEPInput = UI.el('input', { type: 'text' });
    userinfoEPInput.value = (parsed && parsed.userinfo_endpoint) || '';

    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthProviderLabel'), providerInput));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthIssuerLabel'), issuerInput));
    fieldsWrap.appendChild(UI.el('div', { class: 'desc', text: I18n.t('settingsRemoteOAuthIssuerHint') }));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthClientIDLabel'), clientIdInput));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthClientSecretLabel'), clientSecretInput));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthScopesLabel'), scopesInput));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthUsernameClaimLabel'), usernameClaimInput));
    fieldsWrap.appendChild(UI.el('div', { class: 'desc', text: I18n.t('settingsRemoteOAuthEndpointsLabel') }));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthAuthEndpointLabel'), authEPInput));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthTokenEndpointLabel'), tokenEPInput));
    fieldsWrap.appendChild(row(I18n.t('settingsRemoteOAuthUserinfoEndpointLabel'), userinfoEPInput));

    const callbackHint = UI.el('div', { class: 'desc' });
    function refreshOAuthVisibility() {
      fieldsWrap.hidden = !enableInput.checked;
      const provider = providerInput.value.trim() || 'oidc';
      callbackHint.textContent = I18n.t('settingsRemoteOAuthCallbackHint', {
        url: window.location.origin + '/auth/oauth/' + encodeURIComponent(provider) + '/callback',
      });
    }
    enableInput.addEventListener('change', refreshOAuthVisibility);
    providerInput.addEventListener('input', refreshOAuthVisibility);
    refreshOAuthVisibility();

    box.appendChild(row(I18n.t('settingsRemoteOAuthEnableLabel'), enableInput));
    box.appendChild(fieldsWrap);

    const buildRaw = () => {
      if (!enableInput.checked) return '';
      const clientId = clientIdInput.value.trim();
      if (!clientId) throw new Error(I18n.t('settingsRemoteOAuthClientIDRequired'));
      const issuer = issuerInput.value.trim();
      const authEP = authEPInput.value.trim();
      const tokenEP = tokenEPInput.value.trim();
      const userinfoEP = userinfoEPInput.value.trim();
      if (!issuer && (!authEP || !tokenEP || !userinfoEP)) {
        throw new Error(I18n.t('settingsRemoteOAuthIssuerRequired'));
      }
      const scopes = scopesInput.value.split(/[\s,]+/).filter(Boolean);
      return JSON.stringify({
        provider: providerInput.value.trim() || 'oidc',
        issuer: issuer || undefined,
        client_id: clientId,
        client_secret: clientSecretInput.value || undefined,
        authorization_endpoint: authEP || undefined,
        token_endpoint: tokenEP || undefined,
        userinfo_endpoint: userinfoEP || undefined,
        scopes: scopes.length ? scopes : ['openid', 'profile'],
        username_claim: usernameClaimInput.value.trim() || 'preferred_username',
      });
    };

    const saveBtn = UI.el('button', {
      type: 'button', class: 'btn primary', text: I18n.t('settingsRemoteSaveOAuthBtn'),
      onclick: async () => {
        try {
          const nextRaw = buildRaw();
          // save_settings 收整个 Settings；同步更新本地 settings，避免之后
          // 再点页面底部「保存」时把旧 remote_oauth_config 覆盖回去。
          const payload = Object.assign({}, settings, { remote_oauth_config: nextRaw });
          await API.call('save_settings', payload);
          settings = payload;
          try {
            if (nextRaw) localStorage.setItem('lgdm.oauth.provider', JSON.parse(nextRaw).provider);
            else localStorage.removeItem('lgdm.oauth.provider');
          } catch (e) { /* 忽略 */ }
          UI.toast(I18n.t('settingsRemoteOAuthSaved'));
        } catch (e) {
          UI.toast(e.message || I18n.t('webError'), 'bad');
        }
      },
    });
    box.appendChild(row('', saveBtn));
    box.appendChild(callbackHint);

    const listBox = UI.el('div', { class: 'group', style: { marginTop: '14px', marginBottom: '0' } }, [
      UI.el('h4', { text: I18n.t('settingsRemoteBindingsLabel') }),
    ]);
    box.appendChild(listBox);
    loadBindings(listBox);
    return box;
  }

  async function loadBindings(host) {
    const old = UI.$('bindings-list');
    if (old && old.parentNode) old.parentNode.removeChild(old);
    const list = UI.el('div', { id: 'bindings-list' });
    host.appendChild(list);
    try {
      const res = await API.call('oauth_binding_list', {});
      const bindings = (res && res.bindings) || [];
      if (!bindings.length) {
        list.appendChild(UI.el('div', { class: 'hint', text: I18n.t('settingsRemoteBindingNone') }));
        return;
      }
      const table = UI.el('div', { class: 'file-list' });
      bindings.forEach((b) => {
        table.appendChild(UI.el('div', { class: 'file-row' }, [
          UI.el('span', { class: 'p', text: b.provider + ' · ' + (b.username || b.subject) }),
          UI.el('button', {
            type: 'button', class: 'btn', text: I18n.t('settingsRemoteUnbindBtn'),
            onclick: async () => {
              try {
                await API.call('oauth_binding_delete', { provider: b.provider, subject: b.subject });
                UI.toast(I18n.t('webSuccess'));
                loadBindings(host);
              } catch (e) {
                UI.toast(e.message, 'bad');
              }
            },
          }),
        ]));
      });
      list.appendChild(table);
    } catch (e) {
      list.appendChild(UI.el('div', { class: 'hint', text: e.message }));
    }
  }

  // collect 把表单值读成一份**补丁**。只包含表里出现过的键。
  function collect() {
    const patch = {};
    Object.keys(inputs).forEach((key) => {
      const input = inputs[key];
      if (input.type === 'checkbox') patch[key] = input.checked;
      else if (input.type === 'number') patch[key] = input.value === '' ? 0 : Number(input.value);
      else patch[key] = input.value;
    });
    return patch;
  }

  // applyValues 把一份表单补丁写回控件——collect 的逆操作。
  function applyValues(patch) {
    Object.keys(inputs).forEach((key) => {
      if (!Object.prototype.hasOwnProperty.call(patch, key)) return;
      const input = inputs[key];
      const v = patch[key];
      if (input.type === 'checkbox') input.checked = !!v;
      else input.value = v;
    });
    applyVisibility();
  }

  // relocalize 语言切换后重画设置页。
  //
  // 页签标题、分组标题、字段标签都是 JS 渲染出来的：I18n.apply() 只刷新
  // 带 data-i18n 的静态文案，管不到它们，于是切完语言设置页会一半新一半旧。
  // 重画前先把表单当前值存下来——用户多半是在设置页里顺手改语言，别的字段
  // 还没保存，不能给冲掉。
  function relocalize() {
    if (UI.$('view-settings').hidden) return;
    const patch = collect();
    renderTabs();
    renderPanes();
    applyValues(patch);
  }

  async function load() {
    const host = UI.$('settings-panes');
    UI.clear(host);
    host.appendChild(UI.el('div', { class: 'hint', text: I18n.t('taskListLoading') }));
    try {
      settings = await API.call('get_settings', {});
    } catch (e) {
      UI.clear(host);
      host.appendChild(UI.el('div', { class: 'hint', text: e.message }));
      return;
    }
    renderTabs();
    renderPanes();
  }

  // backupBox 是「任务列表导入/导出」与「配置导入/导出」两组按钮。
  //
  // 桌面端把备份写成本地文件（internal/ui/backup.go）；Web 端没有桌面
  // 文件系统可用，但浏览器能下载与上传文件，因此这里用同样的备份格式
  // （任务备份是 {version, exported_at, tasks}，配置备份是
  // {version, exported_at, settings}）在浏览器侧完成导入导出：导出的
  // 文件与桌面端互相兼容。
  function backupBox() {
    const box = UI.el('div', { class: 'group' });

    const tasksBox = UI.el('div', {}, [UI.el('h4', { text: I18n.t('settingsLabelTaskBackup') })]);
    tasksBox.appendChild(UI.el('div', { class: 'control' }, [
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('settingsExportTasksBtn'),
        onclick: exportTasks,
      }),
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('settingsImportTasksBtn'),
        onclick: importTasks,
      }),
    ]));
    box.appendChild(tasksBox);

    const configBox = UI.el('div', {}, [UI.el('h4', { text: I18n.t('settingsLabelConfigBackup') })]);
    configBox.appendChild(UI.el('div', { class: 'control' }, [
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('settingsExportConfigBtn'),
        onclick: exportConfig,
      }),
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('settingsImportConfigBtn'),
        onclick: importConfig,
      }),
    ]));
    box.appendChild(configBox);

    return box;
  }

  // resetBox 是「恢复默认设置」按钮（桌面端通用页的同名按钮）。
  function resetBox() {
    const box = UI.el('div', { class: 'group' }, [UI.el('h4', { text: I18n.t('settingsLabelResetDefaults') })]);
    box.appendChild(UI.el('div', { class: 'control' }, [
      UI.el('button', {
        type: 'button', class: 'btn danger', text: I18n.t('settingsResetDefaultsBtn'),
        onclick: reset,
      }),
    ]));
    return box;
  }

  // bandwidthScheduleBox 是时段限速的逐行编辑器（桌面端
  // internal/ui/bandwidth_schedule.go 的同一套交互）：每行是开始小时、
  // 结束小时与限速，下方可添加、每行可移除。
  function bandwidthScheduleBox() {
    const box = UI.el('div', { class: 'group', id: 'bw-schedule-box' }, [UI.el('h4', { text: I18n.t('settingsLabelBandwidthSchedule') })]);
    const list = UI.el('div', { class: 'sched-list' });
    const rows = [];

    const readRows = () => rows.map((r) => ({
      start_hour: Number(r.start.value),
      end_hour: Number(r.end.value),
      limit_kib: Number(r.limit.value),
    }));

    const persist = () => {
      const entries = readRows();
      const valid = entries.every((e) => Number.isInteger(e.start_hour) && e.start_hour >= 0 &&
        e.start_hour <= 23 && Number.isInteger(e.end_hour) && e.end_hour >= 0 && e.end_hour <= 24 &&
        Number.isInteger(e.limit_kib) && e.limit_kib >= 0);
      if (!valid || !settings) return;
      const raw = entries.length ? JSON.stringify(entries) : '';
      if (settings.bandwidth_schedule === raw) return;
      const payload = Object.assign({}, settings, { bandwidth_schedule: raw });
      API.call('save_settings', payload).then(() => {
        settings = payload;
        if (App && App.onSettingsChanged) App.onSettingsChanged(payload);
      }).catch((e) => {
        UI.toast(e.message || I18n.t('commonError'), 'bad');
      });
    };

    const render = () => {
      UI.clear(list);
      if (!rows.length) {
        list.appendChild(UI.el('div', { class: 'hint', text: I18n.t('settingsBandwidthScheduleEmpty') }));
      }
      rows.forEach((r, idx) => {
        const remove = UI.el('button', {
          type: 'button', class: 'btn', text: I18n.t('settingsBandwidthScheduleRemove'),
          onclick: () => { rows.splice(idx, 1); persist(); render(); },
        });
        // 起止小时改用自绘整点选择器（与桌面端 TimeInput 对齐）；选择即保存。
        const startPick = Picker.createHour({
          value: r.start.value,
          label: I18n.t('settingsBandwidthScheduleStart'),
          onChange: (h) => { r.start.value = h; persist(); },
        });
        const endPick = Picker.createHour({
          value: r.end.value,
          label: I18n.t('settingsBandwidthScheduleEnd'),
          onChange: (h) => { r.end.value = h; persist(); },
        });
        list.appendChild(UI.el('div', { class: 'sched-row' }, [
          startPick.el,
          UI.el('span', { class: 'sched-sep', text: '~' }),
          endPick.el,
          UI.el('input', {
            type: 'number', class: 'sched-limit', min: 0, value: String(r.limit.value),
            placeholder: I18n.t('settingsBandwidthScheduleLimit'),
            onchange: (ev) => { r.limit.value = ev.target.value; persist(); },
          }),
          remove,
        ]));
      });
    };

    // 从设置里读回已有的时段（JSON 数组），坏数据当作没有时段。
    let entries = [];
    try {
      const raw = settings ? String(settings.bandwidth_schedule || '') : '';
      if (raw.trim()) {
        const parsed = JSON.parse(raw);
        if (Array.isArray(parsed)) entries = parsed;
      }
    } catch (e) {
      entries = [];
    }
    entries.forEach((e) => {
      // end_hour=24 表示午夜结束，与 end_hour=0 在引擎匹配语义上等价；
      // TimeInput 的小时只到 23，故归一为 0（00:00）。
      const endHour = e.end_hour === undefined || e.end_hour === 24 ? 0 : e.end_hour;
      rows.push({
        start: { value: e.start_hour === undefined ? 0 : e.start_hour },
        end: { value: endHour },
        limit: { value: e.limit_kib === undefined ? 0 : e.limit_kib },
      });
    });

    box.appendChild(list);
    box.appendChild(UI.el('div', { class: 'control' }, [
      UI.el('button', {
        type: 'button', class: 'btn', text: I18n.t('settingsBandwidthScheduleAdd'),
        onclick: () => {
          rows.push({ start: { value: 0 }, end: { value: 7 }, limit: { value: 0 } });
          persist();
          render();
        },
      }),
    ]));
    box.appendChild(UI.el('div', { class: 'desc', text: I18n.t('settingsBandwidthScheduleHint') }));
    render();
    return box;
  }

  // aboutBox 是「关于」页：版本、提交、构建时间与最近日志。
  //
  // 与桌面端一致：版本信息与日志都来自运行中的程序本身，桌面端直接读
  // 链接期变量与本地日志文件，Web 端通过服务端的 /version 与 /logs
  // 只读端点拿同样的内容。
  function aboutBox() {
    const box = UI.el('div', { class: 'group' });
    const versionRow = UI.el('div', { class: 'row' }, [
      UI.el('label', { text: I18n.t('settingsAboutVersionLabel') }),
      UI.el('div', { class: 'control' }, [UI.el('span', { class: 'mono', text: '-' })]),
    ]);
    const commitRow = UI.el('div', { class: 'row' }, [
      UI.el('label', { text: I18n.t('settingsAboutCommitLabel') }),
      UI.el('div', { class: 'control' }, [UI.el('span', { class: 'mono', text: '-' })]),
    ]);
    const dateRow = UI.el('div', { class: 'row' }, [
      UI.el('label', { text: I18n.t('settingsAboutBuildDateLabel') }),
      UI.el('div', { class: 'control' }, [UI.el('span', { class: 'mono', text: '-' })]),
    ]);
    box.appendChild(versionRow);
    box.appendChild(commitRow);
    box.appendChild(dateRow);

    API.versionInfo().then((info) => {
      if (!info) return;
      versionRow.querySelector('.mono').textContent = info.version || '-';
      commitRow.querySelector('.mono').textContent = info.commit || '-';
      dateRow.querySelector('.mono').textContent = info.date || '-';
    });

    const logText = UI.el('textarea', { class: 'log-view', readonly: true, rows: 10 });
    const refreshLog = () => {
      API.logTail().then((res) => {
        if (!res || res.unset) {
          logText.value = I18n.t('settingsAboutLogUnavailable');
          return;
        }
        logText.value = res.lines || I18n.t('settingsLogViewerEmpty');
      });
    };
    refreshLog();
    box.appendChild(UI.el('div', { class: 'row stack' }, [
      UI.el('label', { text: I18n.t('settingsLogViewerLabel') }),
      UI.el('div', { class: 'control' }, [logText]),
    ]));
    box.appendChild(UI.el('div', { class: 'row' }, [
      UI.el('div'),
      UI.el('div', { class: 'control' }, [
        UI.el('button', {
          type: 'button', class: 'btn', text: I18n.t('settingsLogViewerRefreshBtn'),
          onclick: refreshLog,
        }),
      ]),
    ]));
    return box;
  }

  // exportTasks 导出任务列表备份（与桌面端 lgom-tasks.json 同格式）。
  async function exportTasks() {
    try {
      const res = await API.call('list', { filter: 'all', sort: 'created_asc' });
      const all = (res && res.tasks) || [];
      const doc = {
        version: 1,
        exported_at: new Date().toISOString(),
        tasks: all.map((t) => ({
          url: t.url,
          save_path: t.save_path,
          protocol: t.protocol,
          chunk_count: t.chunk_count,
          min_chunk_size: t.min_chunk_size,
          priority: t.priority,
          mirrors: t.mirrors || [],
          bt_sequential: !!t.bt_sequential,
          bt_files: t.bt_files || [],
          bt_trackers: t.bt_trackers || [],
          auth: authOptionsOf(t),
          scheduled_start_at: t.scheduled_start_at || '',
          scheduled_stop_at: t.scheduled_stop_at || '',
          group: t.group || '',
          download_limit_kib: t.download_limit_kib || 0,
          upload_limit_kib: t.upload_limit_kib || 0,
        })),
      };
      downloadJSON('lgom-tasks.json', doc);
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
    }
  }

  // authOptionsOf 把任务上的 auth_data 还原成契约层的 AuthOptions。
  function authOptionsOf(t) {
    let parsed = {};
    try {
      parsed = t.auth_data ? JSON.parse(t.auth_data) : {};
    } catch (e) {
      parsed = {};
    }
    const pick = (a, b) => (parsed[a] !== undefined ? parsed[a] : parsed[b]);
    return {
      username: pick('Username', 'username') || '',
      password: pick('Password', 'password') || '',
      user_agent: pick('UserAgent', 'user_agent') || '',
      cookies: pick('Cookies', 'cookies') || '',
      referer: pick('Referer', 'referer') || '',
      headers: pick('Headers', 'headers') || '',
      insecure_skip_verify: !!pick('InsecureSkipVerify', 'insecure_skip_verify'),
      ftp_passive: !!pick('FTPPassive', 'ftp_passive'),
      proxy_mode: 'system',
      proxy_url: pick('ProxyURL', 'proxy_url') || '',
      proxy_bypass: pick('ProxyBypass', 'proxy_bypass') || '',
      proxy_auto_config_url: pick('ProxyAutoConfigURL', 'proxy_auto_config_url') || '',
    };
  }

  // importTasks 导入任务列表备份：重复任务自动跳过，新任务以待下载状态加入
  // （与桌面端 importTaskBackups 同一套语义）。
  function importTasks() {
    pickJSONFile((doc) => {
      const entries = doc && Array.isArray(doc.tasks) ? doc.tasks : null;
      if (!entries) {
        UI.toast(I18n.t('commonError'), 'bad');
        return;
      }
      const ok = UI.confirmDialog({
        title: I18n.t('settingsImportTasksConfirmTitle'),
        message: I18n.t('settingsImportTasksConfirmMessage', { count: String(entries.length) }),
        buttons: [
          { value: 'cancel', label: I18n.t('commonCancel') },
          { value: 'ok', label: I18n.t('settingsImportTasksConfirmBtn'), cls: 'primary' },
        ],
      });
      ok.then((choice) => {
        if (choice !== 'ok') return;
        doImportTasks(entries);
      });
    });
  }

  // doImportTasks 逐条重建任务，跳过 URL 重复的已有任务。
  async function doImportTasks(entries) {
    let imported = 0;
    let skipped = 0;
    const failures = [];
    try {
      const res = await API.call('list', { filter: 'all', sort: 'created_asc' });
      const existing = (res && res.tasks) || [];
      const seen = Object.create(null);
      existing.forEach((t) => { seen[String(t.url || '').trim()] = true; });

      for (let i = 0; i < entries.length; i++) {
        const e = entries[i] || {};
        const url = String(e.url || '').trim();
        if (!url) continue;
        if (seen[url]) {
          skipped++;
          continue;
        }
        try {
          const task = await API.call('add', {
            url: url,
            save_path: e.save_path || '',
            protocol: e.protocol || '',
            chunk_count: Number(e.chunk_count) || 0,
            priority: Number(e.priority) || 0,
            mirrors: e.mirrors || [],
            bt_sequential: !!e.bt_sequential,
            bt_files: e.bt_files || [],
            auth: e.auth || {},
            group: e.group || '',
            download_limit_kib: Number(e.download_limit_kib) || 0,
            upload_limit_kib: Number(e.upload_limit_kib) || 0,
          });
          if (task && task.id) {
            imported++;
            seen[url] = true;
            // 任务级 tracker 不在 add 的入参里，导入后再补一次。
            if (Array.isArray(e.bt_trackers) && e.bt_trackers.length) {
              await API.call('edit_task', {
                id: task.id,
                save_path: task.save_path || '',
                chunk_count: Number(e.chunk_count) || 0,
                priority: Number(e.priority) || 0,
                mirrors: e.mirrors || [],
                bt_trackers: e.bt_trackers,
                auth: e.auth || {},
                group: e.group || '',
                download_limit_kib: Number(e.download_limit_kib) || 0,
                upload_limit_kib: Number(e.upload_limit_kib) || 0,
              });
            }
          }
        } catch (err) {
          failures.push(url + ': ' + (err.message || err));
        }
      }
      UI.toast(I18n.t('settingsImportTasksSummary', {
        imported: String(imported), skipped: String(skipped), failed: String(failures.length),
      }), failures.length ? 'bad' : 'ok');
      if (failures.length) console.warn(failures.join('\n'));
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
    }
  }

  // exportConfig 导出配置备份（与桌面端 lgom-config.json 同格式）。
  async function exportConfig() {
    try {
      const s = await API.call('get_settings', {});
      downloadJSON('lgom-config.json', {
        version: 1,
        exported_at: new Date().toISOString(),
        settings: s || {},
      });
    } catch (e) {
      UI.toast(e.message || I18n.t('commonError'), 'bad');
    }
  }

  // importConfig 导入配置备份：覆盖当前全部设置。
  function importConfig() {
    pickJSONFile((doc) => {
      const s = doc && doc.settings;
      if (!s || typeof s !== 'object') {
        UI.toast(I18n.t('commonError'), 'bad');
        return;
      }
      const ok = UI.confirmDialog({
        title: I18n.t('settingsImportConfigConfirmTitle'),
        message: I18n.t('settingsImportConfigConfirmMessage'),
        buttons: [
          { value: 'cancel', label: I18n.t('commonCancel') },
          { value: 'ok', label: I18n.t('settingsImportConfigConfirmBtn'), cls: 'primary' },
        ],
      });
      ok.then((choice) => {
        if (choice !== 'ok') return;
        API.call('save_settings', s).then(() => {
          settings = s;
          renderTabs();
          renderPanes();
          UI.toast(I18n.t('settingsImportConfigDoneMessage'), 'ok');
        }).catch((e) => {
          UI.toast(e.message || I18n.t('commonError'), 'bad');
        });
      });
    });
  }

  // downloadJSON 触发浏览器下载一个 JSON 文件。
  function downloadJSON(filename, doc) {
    const blob = new Blob([JSON.stringify(doc, null, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const a = UI.el('a', { href: url, download: filename });
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
  }

  // pickJSONFile 让用户挑一个 JSON 文件并解析它。
  function pickJSONFile(onLoaded) {
    const picker = UI.el('input', { type: 'file', accept: '.json,application/json' });
    picker.addEventListener('change', () => {
      const file = picker.files && picker.files[0];
      if (!file) return;
      const reader = new FileReader();
      reader.onload = () => {
        try {
          onLoaded(JSON.parse(String(reader.result || '')));
        } catch (e) {
          UI.toast(I18n.t('commonError'), 'bad');
        }
      };
      reader.readAsText(file);
    });
    picker.click();
  }

  async function reset() {
    const ok = await UI.confirmDialog({
      title: I18n.t('settingsResetDefaultsConfirmTitle'),
      message: I18n.t('settingsResetDefaultsConfirmMessage'),
      buttons: [
        { value: 'cancel', label: I18n.t('commonCancel') },
        { value: 'ok', label: I18n.t('settingsResetDefaultsBtn'), cls: 'danger' },
      ],
    });
    if (ok !== 'ok') return;
    try {
      settings = await API.call('reset_settings', {});
      renderTabs();
      renderPanes();
      UI.toast(I18n.t('webSettingsSaved'));
    } catch (e) {
      UI.toast(e.message, 'bad');
    }
  }

  function open() {
    UI.$('view-app').hidden = true;
    UI.$('view-settings').hidden = false;
    load();
  }

  return { open, relocalize };
})();
