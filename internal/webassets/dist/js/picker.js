/* =====================================================================
   picker.js —— 纯手写时间 / 日期选择器
   ---------------------------------------------------------------------
   替代手输时间文本，对齐桌面端 mygo 的选择器形态：
     - Picker.createDateTime：「启用」勾选 + 日期按钮（月历弹窗）+ 时间按钮
       （时/分滚动列表弹窗），对应桌面端的 Checkbox + DateInput + TimeInput；
       隐藏 input.value 暴露 "YYYY-MM-DD HH:MM"（未启用为空串），每次变更
       派发 input/change 事件，可直接接入 UI.buildField 与现有表单读取。
     - Picker.createHour：整点时间选择按钮（0~23 点列表弹窗），对应桌面端
       时段限速的整小时 TimeInput。

   弹层使用 position: fixed 并挂到最近的 <dialog>（处于 top layer，不会被
   dialog 遮住或受 .dlg-body 滚动裁剪）或 document.body；Esc 在捕获阶段拦截，
   只关弹层、不误关外层 <dialog>。
   ===================================================================== */

const Picker = (() => {
  'use strict';

  const pad = (n) => String(n).padStart(2, '0');

  function formatDate(d) {
    return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate());
  }

  function formatTime(d) {
    return pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function formatLocalDateTime(d) {
    return formatDate(d) + ' ' + formatTime(d);
  }

  // parseLocalDateTime 解析本地 "YYYY-MM-DD HH:MM"（兼容 / 与 T 分隔）；严格
  // 拒绝越界日期（如 2 月 30 日），空或非法返回 null。
  function parseLocalDateTime(raw) {
    const m = String(raw || '').trim().match(/^(\d{4})[-/](\d{1,2})[-/](\d{1,2})[T ](\d{1,2}):(\d{2})(?::(\d{2}))?$/);
    if (!m) return null;
    const y = Number(m[1]);
    const mo = Number(m[2]) - 1;
    const day = Number(m[3]);
    const h = Number(m[4]);
    const mi = Number(m[5]);
    if (mo < 0 || mo > 11 || day < 1 || day > 31 || h > 23 || mi > 59) return null;
    const d = new Date(y, mo, day, h, mi, 0, 0);
    if (d.getFullYear() !== y || d.getMonth() !== mo || d.getDate() !== day) return null;
    return d;
  }

  // defaultLocal 返回「开启定时」时的默认本地时间（一小时后，精确到分钟）。
  function defaultLocal() {
    const now = new Date();
    return new Date(now.getFullYear(), now.getMonth(), now.getDate(), now.getHours(), now.getMinutes() + 60, 0, 0);
  }

  function withClock(d, h, mi) {
    return new Date(d.getFullYear(), d.getMonth(), d.getDate(), h, mi, 0, 0);
  }

  function sameDay(a, b) {
    return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
  }

  // svg 用 createElementNS 画线性图标，与 icons.js 同一套 Lucide 风格。
  function svg(shapes, size) {
    const NS = 'http://www.w3.org/2000/svg';
    const s = document.createElementNS(NS, 'svg');
    s.setAttribute('viewBox', '0 0 24 24');
    s.setAttribute('width', String(size || 14));
    s.setAttribute('height', String(size || 14));
    s.setAttribute('fill', 'none');
    s.setAttribute('stroke', 'currentColor');
    s.setAttribute('stroke-width', '1.8');
    s.setAttribute('stroke-linecap', 'round');
    s.setAttribute('stroke-linejoin', 'round');
    s.setAttribute('aria-hidden', 'true');
    shapes.forEach((pair) => {
      const el = document.createElementNS(NS, pair[0]);
      Object.keys(pair[1]).forEach((k) => el.setAttribute(k, pair[1][k]));
      s.appendChild(el);
    });
    return s;
  }

  function iconCalendar() {
    return svg([
      ['rect', { x: '3', y: '4', width: '18', height: '17', rx: '2' }],
      ['path', { d: 'M3 9h18M8 2v4M16 2v4' }],
    ], 13);
  }

  function iconClock() {
    return svg([
      ['circle', { cx: '12', cy: '12', r: '9' }],
      ['path', { d: 'M12 7v5l3 2' }],
    ], 13);
  }

  function iconChevron(back) {
    return svg([['path', { d: back ? 'm15 18-6-6 6-6' : 'm9 18 6-6-6-6' }]], 14);
  }

  // --------------------------------------------------------- 弹层管理

  let openPop = null;

  function closeOpenPop() {
    if (openPop) openPop.dispose();
  }

  function positionPop(panel, anchor) {
    panel.style.left = '0px';
    panel.style.top = '0px';
    panel.style.visibility = 'hidden';
    const rect = anchor.getBoundingClientRect();
    const w = panel.offsetWidth || 250;
    const h = panel.offsetHeight || 300;
    const vw = window.innerWidth || document.documentElement.clientWidth || 1024;
    const vh = window.innerHeight || document.documentElement.clientHeight || 768;
    let left = Math.max(8, Math.min(rect.left, vw - w - 8));
    let top = rect.bottom + 4;
    // 下方放不下且上方更宽裕时翻到上方，避免被窗口底边截断。
    if (top + h > vh - 8 && rect.top - h - 4 >= 8) top = rect.top - h - 4;
    top = Math.max(8, top);
    panel.style.left = Math.round(left) + 'px';
    panel.style.top = Math.round(top) + 'px';
    panel.style.visibility = '';
  }

  // showPop 打开弹层；点击同一触发按钮再次打开表示收起。
  function showPop(anchor, build) {
    if (openPop && openPop.anchor === anchor) {
      closeOpenPop();
      return null;
    }
    closeOpenPop();
    const panel = UI.el('div', { class: 'picker-pop' });
    const host = anchor.closest('dialog') || document.body;
    host.appendChild(panel);
    build(panel);
    positionPop(panel, anchor);

    const onPointerDown = (ev) => {
      if (panel.contains(ev.target) || anchor.contains(ev.target)) return;
      closeOpenPop();
    };
    const onKeyDown = (ev) => {
      if (ev.key === 'Escape') {
        // 捕获阶段拦截：只关弹层，不触发外层 <dialog> 的 Esc 关闭。
        ev.preventDefault();
        ev.stopPropagation();
        closeOpenPop();
      }
    };
    const onScroll = (ev) => {
      if (panel.contains(ev.target)) return;
      closeOpenPop();
    };
    const onResize = () => closeOpenPop();

    document.addEventListener('pointerdown', onPointerDown, true);
    document.addEventListener('keydown', onKeyDown, true);
    document.addEventListener('scroll', onScroll, true);
    window.addEventListener('resize', onResize);

    openPop = {
      panel: panel,
      anchor: anchor,
      dispose() {
        document.removeEventListener('pointerdown', onPointerDown, true);
        document.removeEventListener('keydown', onKeyDown, true);
        document.removeEventListener('scroll', onScroll, true);
        window.removeEventListener('resize', onResize);
        if (panel.parentNode) panel.parentNode.removeChild(panel);
        openPop = null;
      },
    };
    return panel;
  }

  function scrollSelectedIntoList(list) {
    const selected = list.querySelector('.selected');
    if (!selected) return;
    list.scrollTop = Math.max(0, selected.offsetTop - list.clientHeight / 2 + selected.offsetHeight / 2);
  }

  function optionButton(text, selected, dataset, onClick) {
    return UI.el('button', {
      type: 'button',
      class: selected ? 'picker-opt selected' : 'picker-opt',
      text: text,
      dataset: dataset,
      'aria-pressed': selected ? 'true' : 'false',
      onclick: onClick,
    });
  }

  // --------------------------------------------------------- 日期弹窗内容

  function monthTitle(y, m) {
    try {
      return new Intl.DateTimeFormat(I18n.getLang() || undefined, { year: 'numeric', month: 'long' }).format(new Date(y, m, 1));
    } catch (e) {
      return y + '-' + pad(m + 1);
    }
  }

  function weekdayLabels() {
    const fallback = ['一', '二', '三', '四', '五', '六', '日'];
    const out = [];
    for (let i = 0; i < 7; i++) {
      try {
        // 2024-01-01 是周一。
        out.push(new Intl.DateTimeFormat(I18n.getLang() || undefined, { weekday: 'narrow' }).format(new Date(2024, 0, 1 + i)));
      } catch (e) {
        out.push(fallback[i]);
      }
    }
    return out;
  }

  // monthCells 返回以周一开头的 6×7 日历格子（含前后月补位），供渲染与单测。
  function monthCells(year, month, today) {
    const first = new Date(year, month, 1);
    const offset = (first.getDay() + 6) % 7;
    const cells = [];
    for (let i = 0; i < 42; i++) {
      const d = new Date(year, month, 1 - offset + i);
      cells.push({
        year: d.getFullYear(), month: d.getMonth(), day: d.getDate(),
        inMonth: d.getMonth() === month,
        isToday: today ? sameDay(d, today) : false,
      });
    }
    return cells;
  }

  // buildCalendar 渲染月历到 container；返回刷新函数，月份切换或外部改动时重画。
  // opts: { getDate, onPick(date), onClose() }
  function buildCalendar(container, opts) {
    const init = opts.getDate();
    let viewYear = init.getFullYear();
    let viewMonth = init.getMonth();
    let cursor = new Date(viewYear, viewMonth, init.getDate());

    const prevBtn = UI.el('button', {
      type: 'button', class: 'picker-nav', title: I18n.t('webPickerPrevMonth'), 'aria-label': I18n.t('webPickerPrevMonth'),
      onclick: () => { shiftMonth(-1); },
    }, [iconChevron(true)]);
    const nextBtn = UI.el('button', {
      type: 'button', class: 'picker-nav', title: I18n.t('webPickerNextMonth'), 'aria-label': I18n.t('webPickerNextMonth'),
      onclick: () => { shiftMonth(1); },
    }, [iconChevron(false)]);
    const titleEl = UI.el('span', { class: 'picker-cal-title' });
    const weekEl = UI.el('div', { class: 'picker-week' });
    weekdayLabels().forEach((w) => weekEl.appendChild(UI.el('span', { text: w })));
    const gridEl = UI.el('div', { class: 'picker-grid' });
    gridEl.setAttribute('role', 'grid');
    gridEl.tabIndex = 0;

    function shiftMonth(delta) {
      const m = new Date(viewYear, viewMonth + delta, 1);
      viewYear = m.getFullYear();
      viewMonth = m.getMonth();
      cursor = new Date(viewYear, viewMonth, 1);
      render();
    }

    function chooseDay(y, m, d) {
      const cur = opts.getDate();
      opts.onPick(withClock(new Date(y, m, d), cur.getHours(), cur.getMinutes()));
      opts.onClose();
    }

    function render() {
      titleEl.textContent = monthTitle(viewYear, viewMonth);
      UI.clear(gridEl);
      const selected = opts.getDate();
      const today = new Date();
      monthCells(viewYear, viewMonth, today).forEach((c) => {
        const cls = ['picker-day'];
        if (!c.inMonth) cls.push('muted');
        if (c.isToday) cls.push('today');
        if (selected.getFullYear() === c.year && selected.getMonth() === c.month && selected.getDate() === c.day) cls.push('selected');
        if (cursor.getFullYear() === c.year && cursor.getMonth() === c.month && cursor.getDate() === c.day) cls.push('cursor');
        gridEl.appendChild(UI.el('button', {
          type: 'button', class: cls.join(' '), text: String(c.day),
          dataset: { date: c.year + '-' + pad(c.month + 1) + '-' + pad(c.day) },
          tabindex: -1,
          onclick: () => chooseDay(c.year, c.month, c.day),
        }));
      });
    }

    gridEl.addEventListener('keydown', (ev) => {
      let next = new Date(cursor.getFullYear(), cursor.getMonth(), cursor.getDate());
      switch (ev.key) {
        case 'ArrowLeft': next.setDate(next.getDate() - 1); break;
        case 'ArrowRight': next.setDate(next.getDate() + 1); break;
        case 'ArrowUp': next.setDate(next.getDate() - 7); break;
        case 'ArrowDown': next.setDate(next.getDate() + 7); break;
        case 'Home': next.setDate(next.getDate() - ((next.getDay() + 6) % 7)); break;
        case 'End': next.setDate(next.getDate() + (6 - (next.getDay() + 6) % 7)); break;
        case 'Enter':
          ev.preventDefault();
          chooseDay(cursor.getFullYear(), cursor.getMonth(), cursor.getDate());
          return;
        default:
          return;
      }
      ev.preventDefault();
      cursor = next;
      if (viewYear !== next.getFullYear() || viewMonth !== next.getMonth()) {
        viewYear = next.getFullYear();
        viewMonth = next.getMonth();
      }
      render();
    });

    const todayBtn = UI.el('button', {
      type: 'button', class: 'btn picker-foot-btn', text: I18n.t('webPickerToday'),
      onclick: () => {
        const now = new Date();
        chooseDay(now.getFullYear(), now.getMonth(), now.getDate());
      },
    });
    const okBtn = UI.el('button', {
      type: 'button', class: 'btn picker-foot-btn', text: I18n.t('commonOk'),
      onclick: () => opts.onClose(),
    });

    container.classList.add('picker-cal-pop');
    container.appendChild(UI.el('div', { class: 'picker-cal-head' }, [
      prevBtn, titleEl, nextBtn,
    ]));
    container.appendChild(weekEl);
    container.appendChild(gridEl);
    container.appendChild(UI.el('div', { class: 'picker-foot' }, [todayBtn, okBtn]));
    render();
    return { focus: () => gridEl.focus() };
  }

  // buildTimePanel 渲染时间弹窗：hourOnly 为 true 时单列整点（0~23 点），
  // 否则双列时（0~23）/分（0~59）滚动列表。
  // opts: { hourOnly, getTime(), onTime(h, m), onClose() }
  function buildTimePanel(container, opts) {
    container.classList.add('picker-time-pop');
    const cur = opts.getTime();

    const makeList = (count, selectedVal, fmt, onPick) => {
      const list = UI.el('div', { class: 'picker-list' });
      for (let v = 0; v < count; v++) {
        const itemVal = v;
        list.appendChild(optionButton(fmt(v), v === selectedVal, { val: String(v) }, () => {
          // 只切高亮类、不重建列表，保留当前滚动位置。
          Array.from(list.children).forEach((node) => {
            const isSel = node.dataset.val === String(itemVal);
            node.classList.toggle('selected', isSel);
            node.setAttribute('aria-pressed', isSel ? 'true' : 'false');
          });
          onPick(itemVal);
        }));
      }
      return list;
    };

    if (opts.hourOnly) {
      const hList = makeList(24, cur.getHours(), (h) => pad(h) + ':00', (h) => {
        opts.onTime(h, 0);
        opts.onClose();
      });
      container.appendChild(hList);
      requestAnimationFrame(() => scrollSelectedIntoList(hList));
      return;
    }

    const hList = makeList(24, cur.getHours(), (h) => pad(h), (h) => {
      opts.onTime(h, opts.getTime().getMinutes());
    });
    const mList = makeList(60, cur.getMinutes(), (m) => pad(m), (m) => {
      opts.onTime(opts.getTime().getHours(), m);
    });
    container.appendChild(UI.el('div', { class: 'picker-time-cols' }, [
      UI.el('div', { class: 'picker-col' }, [
        UI.el('div', { class: 'picker-col-title', text: I18n.t('webPickerHours') }), hList,
      ]),
      UI.el('div', { class: 'picker-col' }, [
        UI.el('div', { class: 'picker-col-title', text: I18n.t('webPickerMinutes') }), mList,
      ]),
    ]));
    container.appendChild(UI.el('div', { class: 'picker-foot' }, [
      UI.el('button', {
        type: 'button', class: 'btn picker-foot-btn', text: I18n.t('commonOk'),
        onclick: () => opts.onClose(),
      }),
    ]));
    requestAnimationFrame(() => {
      scrollSelectedIntoList(hList);
      scrollSelectedIntoList(mList);
    });
  }

  // --------------------------------------------------------- 公开组件

  // createDateTime 创建日期+时间选择器。
  // opts: { value: "YYYY-MM-DD HH:MM"|"", defaultValue?: () => string, label?: string, disabled?: boolean }
  // 返回 { el, input, getValue, setValue, refresh, setDisabled }：input 为隐藏 input。
  function createDateTime(opts) {
    const options = opts || {};
    let value = parseLocalDateTime(options.value) || defaultLocal();
    let enabled = !!parseLocalDateTime(options.value);
    let disabled = !!options.disabled;

    const hidden = UI.el('input', { type: 'hidden', class: 'picker-hidden' });
    const check = UI.el('input', { type: 'checkbox', class: 'picker-check' });
    check.checked = enabled;
    check.addEventListener('change', () => {
      if (disabled) return;
      enabled = check.checked;
      if (enabled && value.getTime() <= Date.now()) {
        value = parseLocalDateTime(resolveDefault()) || defaultLocal();
      }
      refresh();
      emit();
    });

    const enableLabel = UI.el('span', { text: I18n.t('addTaskScheduleEnable') });
    const dateText = UI.el('span', { class: 'picker-text picker-date-text' });
    const timeText = UI.el('span', { class: 'picker-text picker-time-text' });

    const dateBtn = UI.el('button', {
      type: 'button', class: 'picker-btn picker-date-btn',
      onclick: () => {
        if (disabled || !enabled) return;
        const cal = showPop(dateBtn, (panel) => {
          const api = buildCalendar(panel, {
            getDate: () => value,
            onPick: (next) => { value = next; refresh(); emit(); },
            onClose: () => closeOpenPop(),
          });
          requestAnimationFrame(() => api.focus());
        });
        if (!cal) return;
      },
    }, [iconCalendar(), dateText]);

    const timeBtn = UI.el('button', {
      type: 'button', class: 'picker-btn picker-time-btn',
      onclick: () => {
        if (disabled || !enabled) return;
        showPop(timeBtn, (panel) => {
          buildTimePanel(panel, {
            hourOnly: false,
            getTime: () => value,
            onTime: (h, m) => { value = withClock(value, h, m); refresh(); emit(); },
            onClose: () => closeOpenPop(),
          });
        });
      },
    }, [iconClock(), timeText]);

    function resolveDefault() {
      if (typeof options.defaultValue === 'function') return options.defaultValue();
      return '';
    }

    function emit() {
      hidden.value = enabled ? formatLocalDateTime(value) : '';
      hidden.dispatchEvent(new Event('input', { bubbles: true }));
      hidden.dispatchEvent(new Event('change', { bubbles: true }));
    }

    function refresh() {
      check.checked = enabled;
      check.disabled = disabled;
      dateBtn.disabled = disabled || !enabled;
      timeBtn.disabled = disabled || !enabled;
      root.classList.toggle('disabled', disabled || !enabled);
      dateText.textContent = formatDate(value);
      timeText.textContent = formatTime(value);
      hidden.value = enabled ? formatLocalDateTime(value) : '';
    }

    const root = UI.el('div', { class: 'picker-dt' }, [
      UI.el('label', { class: 'picker-enable' }, [check, enableLabel]),
      dateBtn,
      timeBtn,
      hidden,
    ]);
    if (options.label) root.setAttribute('aria-label', options.label);
    refresh();

    return {
      el: root,
      input: hidden,
      getValue: () => hidden.value,
      setValue(raw) {
        const parsed = parseLocalDateTime(raw);
        if (parsed) value = parsed;
        enabled = !!parsed;
        refresh();
      },
      setDisabled(d) {
        disabled = !!d;
        refresh();
      },
      refresh,
    };
  }

  // createHour 创建整点时间选择器（0~23 点）。
  // opts: { value: number, label?: string, onChange?: (hour:number)=>void }
  // 返回 { el, input, getValue, setValue }；input.value 为 "0"~"23"。
  function createHour(opts) {
    const options = opts || {};
    let hour = Math.min(23, Math.max(0, Math.trunc(Number(options.value) || 0)));
    const hidden = UI.el('input', { type: 'hidden', class: 'picker-hidden' });
    const text = UI.el('span', { class: 'picker-text picker-time-text' });
    const btn = UI.el('button', {
      type: 'button', class: 'picker-btn picker-hour-btn',
      title: options.label || '',
      'aria-label': options.label || '',
      onclick: () => {
        showPop(btn, (panel) => {
          buildTimePanel(panel, {
            hourOnly: true,
            getTime: () => {
              const d = new Date();
              d.setHours(hour, 0, 0, 0);
              return d;
            },
            onTime: (h) => {
              hour = h;
              refresh();
              if (typeof options.onChange === 'function') options.onChange(hour);
              emit();
            },
            onClose: () => closeOpenPop(),
          });
        });
      },
    }, [iconClock(), text]);

    function emit() {
      hidden.value = String(hour);
      hidden.dispatchEvent(new Event('input', { bubbles: true }));
      hidden.dispatchEvent(new Event('change', { bubbles: true }));
    }

    function refresh() {
      text.textContent = pad(hour) + ':00';
      hidden.value = String(hour);
    }

    const root = UI.el('div', { class: 'picker-hour' }, [btn, hidden]);
    refresh();
    return {
      el: root,
      input: hidden,
      getValue: () => hour,
      setValue(h) {
        hour = Math.min(23, Math.max(0, Math.trunc(Number(h) || 0)));
        refresh();
      },
    };
  }

  return {
    createDateTime, createHour, closeOpenPop,
    formatDate, formatTime, formatLocalDateTime, parseLocalDateTime, monthCells,
  };
})();
