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

  const LANGS = [
    { value: 'zh-Hans', labelKey: 'langZhHans' },
    { value: 'zh-Hant', labelKey: 'langZhHant' },
    { value: 'en', labelKey: 'langEn' },
    { value: 'ja', labelKey: 'langJa' },
    { value: 'de', labelKey: 'langDe' },
    { value: 'ru', labelKey: 'langRu' },
  ];

  const PROXY_MODES = [
    { value: 'system', labelKey: 'settingsProxyModeSystem' },
    { value: 'disabled', labelKey: 'settingsProxyModeDisabled' },
    { value: 'manual', labelKey: 'settingsProxyModeManual' },
  ];

  const LOG_LEVELS = [
    { value: 'debug', labelKey: 'settingsLogLevelDebug' },
    { value: 'info', labelKey: 'settingsLogLevelInfo' },
    { value: 'warn', labelKey: 'settingsLogLevelWarn' },
    { value: 'error', labelKey: 'settingsLogLevelError' },
  ];

  const POST_ACTIONS = [
    { value: '', labelKey: 'settingsPostDownloadActionNone' },
    { value: 'open_file', labelKey: 'settingsPostDownloadActionOpenFile' },
    { value: 'open_folder', labelKey: 'settingsPostDownloadActionOpenFolder' },
    { value: 'run_script', labelKey: 'settingsPostDownloadActionRunScript' },
    { value: 'play_sound', labelKey: 'settingsPostDownloadActionPlaySound' },
    { value: 'exit_app', labelKey: 'settingsPostDownloadActionExit' },
    { value: 'shutdown', labelKey: 'settingsPostDownloadActionShutdown' },
  ];

  const REMOTE_MODES = [
    { value: 'api', labelKey: 'settingsRemoteModeAPI' },
    { value: 'api_static', labelKey: 'settingsRemoteModeStatic' },
  ];

  const RPC_TRANSPORTS = [
    { value: 'grpc', labelKey: 'settingsRpcGrpc' },
    { value: 'http', labelKey: 'settingsRpcHttp' },
  ];

  const TABS = [
    { id: 'general', labelKey: 'settingsTabGeneral' },
    { id: 'download', labelKey: 'settingsTabDownload' },
    { id: 'limit', labelKey: 'settingsTabLimit' },
    { id: 'network', labelKey: 'settingsTabNetwork' },
    { id: 'bittorrent', labelKey: 'settingsTabBittorrent' },
    { id: 'adaptive', labelKey: 'settingsTabAdaptive' },
    { id: 'remote', labelKey: 'settingsTabRemote' },
  ];

  // FIELDS 是设置项清单。group 决定落在哪个分组盒子里。
  const FIELDS = [
    // 通用
    { key: 'default_save_dir', type: 'text', tab: 'general', group: 'paths', label: 'settingsLabelSaveDir' },
    { key: 'default_threads', type: 'number', tab: 'general', group: 'paths', label: 'settingsLabelThreads', min: 1 },
    { key: 'max_concurrent', type: 'number', tab: 'general', group: 'paths', label: 'settingsLabelMaxConcurrent', min: 1 },
    { key: 'min_chunk_size', type: 'number', tab: 'general', group: 'paths', label: 'settingsLabelMinChunk', unit: 'settingsLabelMinChunkUnit' },
    { key: 'user_agent', type: 'text', tab: 'general', group: 'net', label: 'settingsLabelUa', placeholder: 'settingsUaPlaceholder' },
    { key: 'cookies', type: 'text', tab: 'general', group: 'net', label: 'settingsLabelCookies', placeholder: 'settingsCookiesPlaceholder' },
    { key: 'light_mode', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelLightMode', hint: 'settingsLightModeDesc' },
    { key: 'auto_start', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelAutoStart', hint: 'settingsAutoStartDesc' },
    { key: 'start_minimized', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelStartMinimized' },
    { key: 'resume_on_startup', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelResumeOnStartup' },
    { key: 'confirm_before_exit', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelConfirmBeforeExit' },
    { key: 'desktop_notifications', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelDesktopNotifications' },
    { key: 'clipboard_watch', type: 'checkbox', tab: 'general', group: 'ui', label: 'settingsLabelClipboardWatch', hint: 'settingsClipboardWatchDesc' },
    { key: 'post_download_action', type: 'select', tab: 'general', group: 'ui', label: 'settingsLabelPostDownloadAction', options: POST_ACTIONS },
    { key: 'post_download_script', type: 'text', tab: 'general', group: 'ui', label: 'settingsLabelPostDownloadScript', placeholder: 'settingsPostDownloadScriptPlaceholder' },
    { key: 'log_level', type: 'select', tab: 'general', group: 'ui', label: 'settingsLogLevelLabel', options: LOG_LEVELS },
    { key: 'language', type: 'select', tab: 'general', group: 'ui', label: 'settingsLabelLanguage', options: LANGS, live: true },
    { key: 'rpc_transport', type: 'select', tab: 'general', group: 'ui', label: 'settingsLabelRpcTransport', options: RPC_TRANSPORTS },

    // 下载
    { key: 'max_retries', type: 'number', tab: 'download', group: 'core', label: 'settingsLabelMaxRetries', hint: 'settingsMaxRetriesDesc', min: 1 },
    { key: 'stall_timeout_sec', type: 'number', tab: 'download', group: 'core', label: 'settingsLabelStallTimeout', hint: 'settingsStallTimeoutDesc', min: 0 },

    // 限速
    { key: 'download_limit_kib', type: 'number', tab: 'limit', group: 'core', label: 'settingsLabelDownloadLimit', placeholder: 'settingsDownloadLimitPlaceholder', unit: 'settingsDownloadLimitUnit' },
    { key: 'upload_limit_kib', type: 'number', tab: 'limit', group: 'core', label: 'settingsLabelUploadLimit', placeholder: 'settingsDownloadLimitPlaceholder', unit: 'settingsDownloadLimitUnit' },

    // 网络
    { key: 'proxy_mode', type: 'select', tab: 'network', group: 'proxy', label: 'settingsLabelProxyMode', options: PROXY_MODES },
    { key: 'proxy_url', type: 'text', tab: 'network', group: 'proxy', label: 'settingsLabelProxyURL', placeholder: 'settingsProxyURLPlaceholder' },
    { key: 'proxy_bypass', type: 'text', tab: 'network', group: 'proxy', label: 'settingsLabelProxyBypass', placeholder: 'settingsProxyBypassPlaceholder' },
    { key: 'proxy_auto_config_url', type: 'text', tab: 'network', group: 'proxy', label: 'settingsLabelProxyPAC', placeholder: 'settingsProxyPACPlaceholder' },
    { key: 'ftp_passive', type: 'checkbox', tab: 'network', group: 'proxy', label: 'settingsFtpPasv' },

    // BitTorrent
    { key: 'bt_port', type: 'number', tab: 'bittorrent', group: 'core', label: 'settingsLabelBtPort', placeholder: 'settingsBtPortPlaceholder' },
    { key: 'bt_max_concurrent', type: 'number', tab: 'bittorrent', group: 'core', label: 'settingsLabelBtMaxConcurrent', placeholder: 'settingsBtMaxConcurrentPlaceholder' },
    { key: 'bt_max_peers', type: 'number', tab: 'bittorrent', group: 'core', label: 'settingsLabelBtPeers', placeholder: 'settingsBtPeersPlaceholder' },
    { key: 'bt_dht', type: 'checkbox', tab: 'bittorrent', group: 'core', label: 'settingsLabelBtDHT' },
    { key: 'bt_pex', type: 'checkbox', tab: 'bittorrent', group: 'core', label: 'settingsLabelBtPEX' },
    { key: 'bt_seed_ratio', type: 'number', tab: 'bittorrent', group: 'seed', label: 'settingsLabelBtSeeding', placeholder: 'settingsBtSeedingPlaceholder', step: '0.01' },
    { key: 'bt_seed_time_limit_min', type: 'number', tab: 'bittorrent', group: 'seed', label: 'settingsLabelBtSeedTimeLimit', placeholder: 'settingsBtSeedTimeLimitPlaceholder' },
    { key: 'bt_max_seeding', type: 'number', tab: 'bittorrent', group: 'seed', label: 'settingsLabelBtMaxSeeding', placeholder: 'settingsBtMaxSeedingPlaceholder' },
    { key: 'bt_trackers', type: 'textarea', tab: 'bittorrent', group: 'seed', label: 'settingsLabelBtTrackers', placeholder: 'settingsBtTrackersPlaceholder' },
    { key: 'bt_max_unverified_mib', type: 'number', tab: 'bittorrent', group: 'mem', label: 'settingsLabelBtMaxUnverified', placeholder: 'settingsBtMaxUnverifiedPlaceholder' },
    { key: 'bt_max_peer_req_kib', type: 'number', tab: 'bittorrent', group: 'mem', label: 'settingsLabelBtMaxPeerReq', placeholder: 'settingsBtMaxPeerReqPlaceholder' },
    { key: 'bt_peers_high_water', type: 'number', tab: 'bittorrent', group: 'mem', label: 'settingsLabelBtPeersHighWater', placeholder: 'settingsBtPeersHighWaterPlaceholder' },

    // 自适应
    { key: 'adaptive_enabled', type: 'checkbox', tab: 'adaptive', group: 'core', label: 'settingsLabelAdaptiveEnabled' },
    { key: 'adaptive_concurrency', type: 'checkbox', tab: 'adaptive', group: 'core', label: 'settingsLabelAdaptiveConcurrency' },
    { key: 'adaptive_retry', type: 'checkbox', tab: 'adaptive', group: 'core', label: 'settingsLabelAdaptiveRetry' },
    { key: 'multi_source', type: 'checkbox', tab: 'adaptive', group: 'core', label: 'settingsLabelMultiSource' },
    { key: 'bandwidth_broker', type: 'checkbox', tab: 'adaptive', group: 'core', label: 'settingsLabelBandwidthBroker' },
    { key: 'adaptive_min_concurrency', type: 'number', tab: 'adaptive', group: 'core', label: 'settingsLabelAdaptiveMinConcurrency', placeholder: 'settingsAdaptiveMinPlaceholder' },
    { key: 'adaptive_max_concurrency', type: 'number', tab: 'adaptive', group: 'core', label: 'settingsLabelAdaptiveMaxConcurrency', placeholder: 'settingsAdaptiveMaxPlaceholder' },
    { key: 'bandwidth_bt_download_weight', type: 'number', tab: 'adaptive', group: 'core', label: 'settingsLabelBandwidthBTDownloadWeight' },
    { key: 'bandwidth_bt_upload_weight', type: 'number', tab: 'adaptive', group: 'core', label: 'settingsLabelBandwidthBTUploadWeight' },
    { key: 'bandwidth_schedule', type: 'textarea', tab: 'adaptive', group: 'core', label: 'settingsLabelBandwidthSchedule', placeholder: 'settingsBandwidthSchedulePlaceholder', hint: 'settingsBandwidthScheduleHint' },

    // 远程服务
    { key: 'remote_enabled', type: 'checkbox', tab: 'remote', group: 'service', label: 'settingsRemoteEnableLabel' },
    { key: 'remote_mode', type: 'select', tab: 'remote', group: 'service', label: 'settingsRemoteModeLabel', options: REMOTE_MODES },
    { key: 'remote_host', type: 'text', tab: 'remote', group: 'service', label: 'settingsRemoteHostLabel' },
    { key: 'remote_port', type: 'number', tab: 'remote', group: 'service', label: 'settingsRemotePortLabel', min: 1, max: 65535 },
    { key: 'remote_static_dir', type: 'text', tab: 'remote', group: 'service', label: 'settingsRemoteStaticDirLabel', hint: 'settingsRemoteStaticDirHint' },
    { key: 'remote_tls_cert', type: 'text', tab: 'remote', group: 'service', label: 'settingsRemoteTLSCertLabel', hint: 'settingsRemoteTLSHint' },
    { key: 'remote_tls_key', type: 'text', tab: 'remote', group: 'service', label: 'settingsRemoteTLSKeyLabel' },
  ];

  // GROUP_LEGENDS 给每个分组一个标题。键不存在时回落到分组 id。
  const GROUP_LEGENDS = {
    paths: 'web.sectionBasic',
    net: 'web.sectionAuth',
    ui: 'web.sectionDisplay',
    core: 'web.sectionBasic',
    proxy: 'web.sectionAuth',
    seed: 'web.sectionBT',
    mem: 'web.sectionBasic',
    service: 'web.sectionRemote',
  };

  let settings = null;
  let activeTab = 'general';
  const inputs = {};

  function legendKey(group) {
    return GROUP_LEGENDS[group] || group;
  }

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

    TABS.forEach((tab) => {
      const pane = UI.el('div', { class: 'pane' + (tab.id === activeTab ? ' active' : '') });
      const groups = {};
      FIELDS.forEach((f) => {
        if (f.tab !== tab.id) return;
        (groups[f.group] = groups[f.group] || []).push(f);
      });

      Object.keys(groups).forEach((groupId) => {
        const box = UI.el('div', { class: 'group' }, [UI.el('h4', { text: I18n.t(legendKey(groupId)) })]);
        groups[groupId].forEach((spec) => {
          const built = UI.buildField(spec, settings ? settings[spec.key] : undefined);
          inputs[spec.key] = built.input;
          if (spec.live) built.input.addEventListener('change', onLiveChange);
          box.appendChild(built.row);
        });
        pane.appendChild(box);
      });

      if (tab.id === 'adaptive') pane.appendChild(adaptiveExtras());
      if (tab.id === 'remote') {
        pane.appendChild(remoteAccountBox());
        pane.appendChild(oauthBox());
      }

      host.appendChild(pane);
    });
  }

  // onLiveChange 处理「改了立刻生效」的字段（目前只有语言）。
  async function onLiveChange(ev) {
    const key = ev.target.dataset.key;
    if (key !== 'language') return;
    await App.setLanguage(ev.target.value);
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
          UI.toast(I18n.t('web.success'));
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
    const pathsInput = UI.el('textarea', { placeholder: I18n.t('settingsRemotePathsLabel') });
    const status = UI.el('div', { class: 'status-line', text: I18n.t('web.loading') });
    // 面板没有禁用开关，保存时必须回传当前禁用状态：否则「改用户名/目录」
    // 这种无关保存会把被禁用的账号悄悄恢复启用。
    let builtinDisabled = false;

    function row(label, control) {
      return UI.el('div', { class: 'row' }, [UI.el('label', { text: label }), UI.el('div', { class: 'control' }, [control])]);
    }

    box.appendChild(row(I18n.t('settingsRemoteUsernameLabel'), nameInput));
    box.appendChild(row(I18n.t('settingsRemotePasswordLabel'), passInput));
    box.appendChild(UI.el('div', { class: 'row stack' }, [
      UI.el('label', { text: I18n.t('settingsRemotePathsLabel') }),
      UI.el('div', { class: 'control' }, [pathsInput]),
    ]));

    const saveBtn = UI.el('button', {
      type: 'button', class: 'btn primary', text: I18n.t('settingsRemoteSaveUserBtn'),
      onclick: async () => {
        try {
          await API.call('remote_builtin_configure', {
            username: nameInput.value.trim(),
            password: passInput.value,
            paths: pathsInput.value.split('\n').map((s) => s.trim()).filter(Boolean),
            disabled: builtinDisabled,
          });
          passInput.value = '';
          UI.toast(I18n.t('settingsRemoteUserSaved'));
          loadBuiltinUser(nameInput, pathsInput, status, (d) => { builtinDisabled = d; });
        } catch (e) {
          UI.toast(e.message, 'bad');
        }
      },
    });
    box.appendChild(UI.el('div', { class: 'row' }, [UI.el('div'), UI.el('div', { class: 'control' }, [saveBtn])]));
    box.appendChild(UI.el('div', { class: 'row' }, [UI.el('div'), status]));

    loadBuiltinUser(nameInput, pathsInput, status, (d) => { builtinDisabled = d; });
    return box;
  }

  async function loadBuiltinUser(nameInput, pathsInput, status, onDisabled) {
    try {
      const cfg = await API.call('remote_builtin_get', {});
      if (onDisabled) onDisabled(!!(cfg && cfg.disabled));
      if (cfg && cfg.username) {
        nameInput.value = cfg.username;
        pathsInput.value = (cfg.paths || []).join('\n');
        status.textContent = I18n.t('settingsRemoteUserConfigured', { user: cfg.username });
        status.className = 'status-line ok';
      } else {
        nameInput.value = '';
        pathsInput.value = '';
        status.textContent = I18n.t('settingsRemoteUserMissing');
        status.className = 'status-line';
      }
    } catch (e) {
      status.textContent = e.message;
      status.className = 'status-line bad';
    }
  }

  // oauthBox 是 OAuth 配置与绑定列表。绑定列表走 oauth_binding_list。
  function oauthBox() {
    const box = UI.el('div', { class: 'group' }, [UI.el('h4', { text: I18n.t('settingsRemoteOAuthConfigLabel') })]);
    const area = UI.el('textarea', {
      placeholder: '{"provider":"oidc","issuer":"https://...","client_id":"..."}',
      style: { minHeight: '110px' },
    });
    const raw = (settings && settings.remote_oauth_config) || '';
    area.value = raw;
    // 把配置里的 provider 名记下来：登录页拿不到设置（get_settings 要鉴权），
    // 靠这份缓存才能在登录页找到自定义 provider 的 OAuth 入口。
    try {
      const parsed = JSON.parse(raw);
      if (parsed && parsed.provider) {
        localStorage.setItem('lgdm.oauth.provider', parsed.provider);
      }
    } catch (e) { /* 没配或不是合法 JSON：登录页会退回默认 provider */ }
    box.appendChild(area);
    box.appendChild(UI.el('div', { class: 'desc', text: I18n.t('settingsRemoteHint') }));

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
                UI.toast(I18n.t('web.success'));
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
    host.appendChild(UI.el('div', { class: 'hint', text: I18n.t('web.loading') }));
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

  async function save() {
    const btn = UI.$('btn-settings-save');
    btn.disabled = true;
    try {
      const patch = collect();
      // 合并回完整设置对象：save_settings 收的是整个 Settings，
      // 只发补丁会把没出现在表单里的字段清零。
      const payload = Object.assign({}, settings, patch);
      await API.call('save_settings', payload);
      settings = payload;
      UI.toast(I18n.t('web.settingsSaved'));
    } catch (e) {
      UI.toast(e.message || I18n.t('web.error'), 'bad');
    } finally {
      btn.disabled = false;
    }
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
      UI.toast(I18n.t('web.settingsSaved'));
    } catch (e) {
      UI.toast(e.message, 'bad');
    }
  }

  function open() {
    UI.$('view-app').hidden = true;
    UI.$('view-settings').hidden = false;
    UI.$('btn-settings-save').onclick = save;
    UI.$('btn-settings-reset').onclick = reset;
    load();
  }

  return { open, relocalize };
})();
