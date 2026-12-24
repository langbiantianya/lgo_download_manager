/* =====================================================================
   i18n.js —— 语言包运行时
   ---------------------------------------------------------------------
   语言包从 /locales/<lang>.json 加载，服务端直接返回共享的 locales/
   （桌面端与 Web 端共用同一份源文件，不另存 Web 副本）；Web 端独有的
   文案以 "web" 前缀开头（如 webLoginTitle）。

   翻译在 HTML 上有两种挂法：
     <span data-i18n="taskListHeaderName"></span>        —— 替换文本内容
     <input data-i18n-attr="placeholder:addTaskUrlPlaceholder">
                                                       —— 替换属性（可写多条，
                                                          用分号分隔）
   ===================================================================== */

const I18n = (() => {
  'use strict';

  // LANG_OPTIONS 是唯一一份「语言代码 → 自译名 key」映射，顺序与桌面
  // i18n.Languages() 一致；labelKey 指向语言包里的 lang* 自译名（如 langZhHans），
  // 与桌面设置页「语言」下拉的显示方式一致。下拉框直接用 labelKey 取文案。
  const LANG_OPTIONS = [
    { value: 'zh-Hans', labelKey: 'langZhHans' },
    { value: 'zh-Hant', labelKey: 'langZhHant' },
    { value: 'en', labelKey: 'langEn' },
    { value: 'ja', labelKey: 'langJa' },
    { value: 'de', labelKey: 'langDe' },
    { value: 'ru', labelKey: 'langRu' },
  ];
  const LANGS = LANG_OPTIONS.map((o) => o.value);
  const FALLBACK = 'zh-Hans';
  const STORAGE_KEY = 'lgdm.lang';

  // catalogs 按语言缓存已加载的语言包，current 是当前生效的语言。
  //
  // current 初始必须是 null 而不是 FALLBACK：首次 setLang(检测出的语言)
  // 时若「当前语言 == 目标语言」就跳过加载，界面上会全是 key 而不是文案。
  const catalogs = {};
  let current = null;
  let catalog = {};
  const listeners = [];

  // interpolate 把 {name} 占位符换成实际值。找不到的占位符原样保留，
  // 免得把一句完整的提示语吃掉一半。
  function interpolate(text, params) {
    if (!params) return text;
    return String(text).replace(/\{(\w+)\}/g, (m, key) => {
      const v = params[key];
      return v === undefined || v === null ? m : String(v);
    });
  }

  // t 取一条文案。当前语言没有就退回源语言，再没有就返回 key 本身
  // （key 是可搜索的标识，比空串好排查）。
  function t(key, params) {
    let text = catalog[key];
    if (text === undefined) {
      const base = catalogs[FALLBACK];
      text = base ? base[key] : undefined;
    }
    if (text === undefined) return key;
    return interpolate(text, params);
  }

  // apply 把作用域内的 data-i18n / data-i18n-attr 刷成当前语言的文案。
  function apply(root) {
    const scope = root || document;
    scope.querySelectorAll('[data-i18n]').forEach((el) => {
      el.textContent = t(el.getAttribute('data-i18n'));
    });
    scope.querySelectorAll('[data-i18n-attr]').forEach((el) => {
      el.getAttribute('data-i18n-attr').split(';').forEach((pair) => {
        const sep = pair.indexOf(':');
        if (sep < 0) return;
        const attr = pair.slice(0, sep).trim();
        const key = pair.slice(sep + 1).trim();
        const value = t(key);
        if (value !== key) el.setAttribute(attr, value);
      });
    });
  }

  // detect 猜一个初始语言：本地偏好优先，其次浏览器语言，最后源语言。
  function detect() {
    let saved = null;
    try { saved = localStorage.getItem(STORAGE_KEY); } catch (e) { saved = null; }
    if (saved && LANGS.indexOf(saved) >= 0) return saved;
    const nav = (navigator.language || '').toLowerCase();
    if (nav.indexOf('zh') === 0) {
      return /hant|tw|hk|mo/.test(nav) ? 'zh-Hant' : 'zh-Hans';
    }
    const short = nav.split('-')[0];
    const hit = LANGS.find((l) => l.toLowerCase() === short);
    return hit || FALLBACK;
  }

  async function load(lang) {
    const res = await fetch('/locales/' + encodeURIComponent(lang) + '.json', {
      cache: 'no-cache',
    });
    if (!res.ok) throw new Error('HTTP ' + res.status);
    return res.json();
  }

  // ensureCatalog 加载并缓存一种语言的文案。已经加载过就直接复用。
  async function ensureCatalog(lang) {
    if (catalogs[lang]) return catalogs[lang];
    const data = await load(lang);
    catalogs[lang] = data || {};
    return catalogs[lang];
  }

  // setLang 切语言。加载失败时保持原语言不动——半屏中文半屏英文比
  // 保持旧语言更难用。
  async function setLang(lang, opts) {
    const options = opts || {};
    if (LANGS.indexOf(lang) < 0) return false;
    try {
      await ensureCatalog(lang);
    } catch (e) {
      return false;
    }
    // 源语言一并加载：当前语言缺键时能回落到源语言，而不是显示 key。
    if (lang !== FALLBACK) ensureCatalog(FALLBACK).catch(() => {});

    current = lang;
    catalog = catalogs[lang];
    try { localStorage.setItem(STORAGE_KEY, lang); } catch (e) { /* 隐私模式忽略 */ }
    document.documentElement.lang = lang;
    apply();
    listeners.forEach((fn) => {
      try { fn(lang); } catch (e) { /* 单个订阅者出错不影响其它 */ }
    });
    return true;
  }

  function onChange(fn) { listeners.push(fn); }

  function getLang() { return current; }

  return { t, apply, setLang, detect, onChange, getLang, LANGS, LANG_OPTIONS, FALLBACK };
})();
