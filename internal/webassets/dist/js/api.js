/* =====================================================================
   api.js —— 远程服务 API 客户端
   ---------------------------------------------------------------------
   两套端点：

     业务 API  POST /lgdm.v1.DownloadService/<方法>   JSON 请求/响应
     认证 API  POST /auth/login | /auth/logout，GET /auth/me

   业务端点一律带 "Authorization: Bearer <会话 token>"。会话 token 由
   /auth/login 签发，存在 localStorage（勾选「记住我」）或 sessionStorage。

   消息流 stream_messages 也是 POST，所以不能用 EventSource——用 fetch +
   ReadableStream 逐行拆 NDJSON。
   ===================================================================== */

const API = (() => {
  'use strict';

  const PREFIX = '/lgdm.v1.DownloadService/';
  const TOKEN_KEY = 'lgdm.token';

  let token = null;
  let unauthorizedHandler = null;

  function loadToken() {
    try {
      token = localStorage.getItem(TOKEN_KEY) || sessionStorage.getItem(TOKEN_KEY) || null;
    } catch (e) {
      token = null;
    }
    return token;
  }

  function storeToken(value, remember) {
    token = value;
    try {
      localStorage.removeItem(TOKEN_KEY);
      sessionStorage.removeItem(TOKEN_KEY);
      if (!value) return;
      if (remember) localStorage.setItem(TOKEN_KEY, value);
      else sessionStorage.setItem(TOKEN_KEY, value);
    } catch (e) { /* 存储不可用时只在内存里保留 */ }
  }

  function getToken() { return token; }

  function onUnauthorized(fn) { unauthorizedHandler = fn; }

  // httpError 把错误响应体翻译成一句人话。服务端统一用
  // {"ok":false,"error":"..."} 形状；解析不出来就退回状态码。
  async function httpError(res) {
    let text = '';
    try { text = await res.text(); } catch (e) { text = ''; }
    let message = '';
    try {
      const parsed = JSON.parse(text);
      if (parsed && parsed.error) message = parsed.error;
    } catch (e) { /* 不是 JSON，按状态码兜底 */ }
    if (!message) message = 'HTTP ' + res.status;
    const err = new Error(message);
    err.status = res.status;
    return err;
  }

  async function request(path, options) {
    const opts = Object.assign({ method: 'GET' }, options || {});
    if (token) {
      opts.headers = Object.assign({ Authorization: 'Bearer ' + token }, opts.headers || {});
    }
    const res = await fetch(path, opts);
    if (res.status === 401) {
      // 会话失效：清掉本地 token 并把界面切回登录页。
      storeToken(null);
      if (unauthorizedHandler) unauthorizedHandler();
      throw await httpError(res);
    }
    if (!res.ok) throw await httpError(res);
    if (res.status === 204) return null;
    const text = await res.text();
    if (!text) return null;
    try {
      return JSON.parse(text);
    } catch (e) {
      throw new Error('响应不是合法 JSON');
    }
  }

  // call 调一次业务方法。空 body 也会发 "{}"——服务端对空 POST 是容忍的，
  // 但显式发出去更省得服务端猜。
  function call(method, body) {
    return request(PREFIX + method, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    });
  }

  function login(username, password) {
    return request('/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username: username, password: password }),
    });
  }

  function logout() {
    return request('/auth/logout', { method: 'POST' });
  }

  function me() {
    return request('/auth/me', { method: 'GET' });
  }

  // authMethods 问服务端有哪些登录方式。
  //
  // 新端点返回 {"password":true,"oauth":true,"oauth_provider":"myidp"}；
  // 老服务端没有这个端点会回 404，这里返回 null，由调用方退回探测。
  async function authMethods() {
    try {
      const res = await fetch('/auth/methods', { method: 'GET', cache: 'no-store' });
      if (!res.ok) return null;
      return await res.json();
    } catch (e) {
      return null;
    }
  }

  // diskInfo 问服务端磁盘占用。桌面端状态栏有这一格，Web 端靠它对齐。
  //
  // 老服务端没有 /disk 这个端点，会回 404；这里吞掉错误返回 null，调用方
  // 按「不可用」显示，不弹错误提示。
  async function diskInfo() {
    try {
      return await request('/disk', { method: 'GET' });
    } catch (e) {
      return null;
    }
  }

  // versionInfo 问服务端构建版本信息（版本号/提交号/构建时间）。
  //
  // 桌面端设置页的「关于」直接读链接期变量，Web 前端拿不到；服务端补了
  // /version 只读端点。老服务端没有它时返回 null，调用方按「未知」显示。
  async function versionInfo() {
    try {
      return await request('/version', { method: 'GET' });
    } catch (e) {
      return null;
    }
  }

  // logTail 取服务端最近日志（末尾若干行）。
  //
  // 服务端以 --debug 运行时日志只输出到标准错误，没有文件可读，此时服务端
  // 回 unset，调用方按桌面端同样的「未配置日志目录」文案显示。
  async function logTail() {
    try {
      return await request('/logs', { method: 'GET' });
    } catch (e) {
      return null;
    }
  }

  // uploadTorrent 把浏览器里的 .torrent 文件传到服务端，返回它在服务端
  // 的本地路径。
  //
  // 桌面端工具栏的「添加种子」按钮直接挑本机上的 .torrent 文件；Web 端的
  // 文件在客户端机器上，引擎读不到，因此必须先传上去。服务端存好后返回
  // 绝对路径，引擎按本地路径读取它（与桌面端的行为一致）。
  async function uploadTorrent(file) {
    const form = new FormData();
    form.append('file', file, file.name);
    return request('/torrent', { method: 'POST', body: form });
  }

  // oauthStart 换取授权地址。服务端返回 {"url": ...}，浏览器直接跳过去。
  function oauthStart(provider) {
    return request('/auth/oauth/' + encodeURIComponent(provider) + '/start', { method: 'POST' });
  }

  // oauthProbe 探测某个 provider 是否已配置。
  //
  // 用 callback 端点探测而不是 start：callback 在 provider 不匹配时回 404、
  // 匹配但缺 state/code 时回 400，据此就能分辨；而 start 会在服务端留下一条
  // 一次性 state，登录页每探测一次就多一条垃圾。
  async function oauthProbe(provider) {
    const res = await fetch('/auth/oauth/' + encodeURIComponent(provider) + '/callback', {
      method: 'GET',
      cache: 'no-store',
    });
    return res.status === 400;
  }

  // openStream 打开消息流，逐条回调 api.Message。
  //
  // 服务端把事件流与控制流合并成一条 NDJSON：每行一个 JSON 对象。
  // 断流由调用方负责重连，这里只在连接断开时抛错。
  async function openStream(onMessage, signal, onOpen) {
    const res = await fetch(PREFIX + 'stream_messages', {
      method: 'POST',
      headers: {
        Authorization: 'Bearer ' + token,
        Accept: 'application/x-ndjson',
      },
      cache: 'no-store',
      signal: signal,
    });
    if (res.status === 401) {
      storeToken(null);
      if (unauthorizedHandler) unauthorizedHandler();
      throw await httpError(res);
    }
    if (!res.ok) throw await httpError(res);
    if (!res.body) throw new Error('当前浏览器不支持流式响应');
    if (onOpen) onOpen();

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) break;
      buffer += decoder.decode(chunk.value, { stream: true });
      let nl;
      while ((nl = buffer.indexOf('\n')) >= 0) {
        const line = buffer.slice(0, nl).trim();
        buffer = buffer.slice(nl + 1);
        if (!line) continue;
        let msg;
        try {
          msg = JSON.parse(line);
        } catch (e) {
          continue; // 半行或非法行：跳过，不中断整条流
        }
        onMessage(msg);
      }
    }
  }

  return {
    call, login, logout, me, authMethods, diskInfo, versionInfo, logTail, uploadTorrent,
    oauthStart, oauthProbe, openStream,
    loadToken, storeToken, getToken, onUnauthorized,
  };
})();
