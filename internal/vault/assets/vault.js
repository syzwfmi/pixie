// vault.js — клиент веб-vault.
//
// Архитектура (важно для правок):
//   * одно состояние текущей заметки — currentNote (path, mod, rev, dirty,
//     conflict); всё, что показывает путь (URL, дерево, вкладки,
//     редактор, block-link), обновляется только через applyNote();
//   * сохранение — state machine: revision растёт на каждый ввод, ответ
//     применяется только если revision не изменился; иначе планируется
//     следующее сохранение (без потери последних символов);
//   * навигация — softLoad (если есть note-shell) с sequence-номером и
//     AbortController; устаревшие ответы игнорируются, при их отсутствии —
//     обычный переход;
//   * никаких «кнопок, которые ничего не делают»: у гостя write-действия
//     скрыты, а серверные проверки остаются.
(function () {
  'use strict';

  var body = document.body;
  var base = body.getAttribute('data-base') || '';
  // Права приходят с сервера и уточняются в /api/note и /api/tree:
  // write — правка, trash — удаление в корзину, purge/restore — работа с ней.
  var caps = {
    write: body.getAttribute('data-can-write') === '1',
    guest: body.getAttribute('data-guest') === '1',
    trash: body.getAttribute('data-can-trash') === '1',
    purge: body.getAttribute('data-can-purge') === '1',
    restore: false,
    readTrash: body.getAttribute('data-can-read-trash') === '1'
  };
  function applyCaps(c) {
    if (!c) return;
    caps.write = !!c.write;
    caps.trash = !!c.trash;
    caps.purge = !!c.purge;
    caps.restore = !!c.restore;
    caps.readTrash = !!c.read_trash;
    body.setAttribute('data-can-write', caps.write ? '1' : '0');
    body.setAttribute('data-can-trash', caps.trash ? '1' : '0');
    body.setAttribute('data-can-purge', caps.purge || caps.restore ? '1' : '0');
  }
  var activePath = body.getAttribute('data-active') || '';

  // ---------- утилиты ----------

  function $(sel, root) { return (root || document).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  function el(tag, attrs, kids) {
    var n = document.createElement(tag);
    if (attrs) Object.keys(attrs).forEach(function (k) {
      if (k === 'class') n.className = attrs[k];
      else if (k === 'text') n.textContent = attrs[k];
      else if (k === 'html') n.innerHTML = attrs[k];
      else if (attrs[k] === null || attrs[k] === undefined) return;
      else n.setAttribute(k, attrs[k]);
    });
    (kids || []).forEach(function (c) { if (c) n.appendChild(c); });
    return n;
  }

  function encPath(p) { return String(p).split('/').map(encodeURIComponent).join('/'); }
  function noteURL(p) { return base + '/n/' + encPath(p); }
  function fileName(p) { var a = String(p).split('/'); return a[a.length - 1]; }
  function titleOf(p) { return fileName(p).replace(/\.md$/i, ''); }

  var toastBox = null;
  function toast(msg, kind) {
    if (!toastBox) {
      toastBox = el('div', { id: 'toast', 'aria-live': 'polite' });
      document.body.appendChild(toastBox);
    }
    var t = el('div', { class: 'toast ' + (kind || 'ok'), role: 'status', text: msg });
    toastBox.appendChild(t);
    var life = kind === 'err' ? 6500 : 2600;
    setTimeout(function () { t.classList.add('out'); }, life);
    setTimeout(function () { if (t.parentNode) t.parentNode.removeChild(t); }, life + 600);
  }

  // Копирование: Clipboard API (secure context) → execCommand → диалог с
  // выделенным текстом. На iPhone первые два могут молча не сработать, поэтому
  // третий уровень обязателен.
  function copyText(text, label) {
    var name = label || 'Ссылка';
    function manual() {
      var input = el('input', { type: 'text', readonly: '', value: text, class: 'copyinput', 'aria-label': name });
      var d = dialog(name, input, [{ label: 'закрыть' }]);
      input.focus();
      try { input.select(); input.setSelectionRange(0, text.length); } catch (e) { /* старые Safari */ }
      toast('Выделите и скопируйте текст', 'err');
      return d;
    }
    function execCopy() {
      var ta = el('textarea', { class: 'copyarea', readonly: '' });
      ta.value = text;
      document.body.appendChild(ta);
      var ok = false;
      try {
        ta.focus(); ta.select(); ta.setSelectionRange(0, text.length);
        ok = document.execCommand('copy');
      } catch (e) { ok = false; }
      document.body.removeChild(ta);
      if (ok) { toast(name + ' скопирована'); return true; }
      manual();
      return false;
    }
    if (navigator.clipboard && navigator.clipboard.writeText && window.isSecureContext) {
      return navigator.clipboard.writeText(text).then(function () {
        toast(name + ' скопирована');
        return true;
      }, function () { return execCopy(); });
    }
    return Promise.resolve(execCopy());
  }

  // ---------- HTTP ----------

  function api(path, opts) {
    opts = opts || {};
    var init = { method: opts.method || 'GET', credentials: 'same-origin', headers: {} };
    if (opts.json !== undefined) {
      init.headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(opts.json);
    }
    if (opts.signal) init.signal = opts.signal;
    return fetch(base + path, init).then(function (r) {
      if (r.status === 401 && !opts.noAuthRedirect) {
        // cookie могли обновить в другой вкладке — спрашиваем /api/session.
        // Файловая операция, открытие заметки, поиск: без входа поведение
        // разное (навигация — форма входа на месте, API — диалог), поэтому
        // здесь только отдаём 401 наверх.
        return { code: 401, data: { ok: false, error: 'нужен вход', kind: 'auth' }, text: '' };
      }
      return r.text().then(function (txt) {
        var j = null;
        try { j = JSON.parse(txt); } catch (e) { /* не JSON */ }
        return { code: r.status, data: j, text: txt };
      });
    });
  }

  function apiError(res) {
    if (res && res.data && res.data.error) return res.data.error;
    if (res && res.text) return res.text.slice(0, 200);
    return 'сетевая ошибка';
  }

  function fail(res, what) {
    toast((what ? what + ': ' : '') + apiError(res), 'err');
  }

  // ---------- меню и диалоги ----------

  var ctxMenu = null;
  function closeCtx() {
    if (ctxMenu && ctxMenu.parentNode) ctxMenu.parentNode.removeChild(ctxMenu);
    ctxMenu = null;
  }

  function openCtx(items, x, y) {
    closeCtx();
    var opening = { x: x, y: y };
    ctxMenu = el('div', { class: 'ctxmenu', role: 'menu' });
    items.forEach(function (it) {
      if (it.sep) { ctxMenu.appendChild(el('div', { class: 'sep' })); return; }
      var b = el('button', {
        type: 'button', role: 'menuitem',
        class: 'mi' + (it.danger ? ' danger' : '') + (it.disabled ? ' disabled' : '')
      });
      b.textContent = it.label;
      if (it.disabled) { b.disabled = true; ctxMenu.appendChild(b); return; }
      b.addEventListener('click', function () { closeCtx(); it.run(); });
      ctxMenu.appendChild(b);
    });
    document.body.appendChild(ctxMenu);
    var r = ctxMenu.getBoundingClientRect();
    ctxMenu.style.left = Math.max(4, Math.min(opening.x, window.innerWidth - r.width - 8)) + 'px';
    ctxMenu.style.top = Math.max(4, Math.min(opening.y, window.innerHeight - r.height - 8)) + 'px';
    ctxMenu.addEventListener('keydown', function (e) {
      var items = $$('.mi:not([disabled])', ctxMenu);
      var i = items.indexOf(document.activeElement);
      if (e.key === 'ArrowDown') { e.preventDefault(); items[Math.min(i + 1, items.length - 1)].focus(); }
      else if (e.key === 'ArrowUp') { e.preventDefault(); items[Math.max(i - 1, 0)].focus(); }
      else if (e.key === 'Home') { e.preventDefault(); items[0].focus(); }
      else if (e.key === 'End') { e.preventDefault(); items[items.length - 1].focus(); }
      else if (e.key === 'Escape') { e.preventDefault(); closeCtx(); }
    });
    var first = ctxMenu.querySelector('.mi:not([disabled])');
    if (first) first.focus();
  }

  document.addEventListener('click', function (e) { if (ctxMenu && !ctxMenu.contains(e.target)) closeCtx(); });
  document.addEventListener('keydown', function (e) { if (e.key === 'Escape' && ctxMenu) { closeCtx(); e.stopPropagation(); } });

  var openDialogs = [];
  function dialog(title, content, buttons) {
    var opener = document.activeElement;
    var wrap = el('div', { class: 'dlgwrap' });
    var box = el('div', { class: 'dlg', role: 'dialog', 'aria-modal': 'true', 'aria-label': title });
    var head = el('div', { class: 'dlghead' }, [el('strong', { text: title })]);
    var bodyEl = el('div', { class: 'dlgbody' });
    if (content) bodyEl.appendChild(content);
    var foot = el('div', { class: 'dlgfoot' });
    function close() {
      if (wrap.parentNode) wrap.parentNode.removeChild(wrap);
      openDialogs = openDialogs.filter(function (d) { return d !== api0; });
      document.removeEventListener('keydown', trap, true);
      if (opener && opener.focus) { try { opener.focus(); } catch (e) { /* ушёл из DOM */ } }
    }
    var api0 = { close: close, box: box, body: bodyEl };
    (buttons || [{ label: 'закрыть' }]).forEach(function (b) {
      var btn = el('button', { type: 'button', class: 'btn' + (b.primary ? ' primary' : '') + (b.danger ? ' danger' : '') });
      btn.textContent = b.label;
      if (b.id) btn.id = b.id;
      btn.addEventListener('click', function () { if (b.run) b.run(close, box); else close(); });
      foot.appendChild(btn);
    });
    function trap(e) {
      if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); close(); return; }
      if (e.key !== 'Tab') return;
      var focusables = $$('a[href],button:not([disabled]),input,select,textarea,[tabindex]:not([tabindex="-1"])', box);
      if (!focusables.length) return;
      var first = focusables[0], last = focusables[focusables.length - 1];
      if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
      else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
    }
    box.appendChild(head); box.appendChild(bodyEl); box.appendChild(foot);
    wrap.appendChild(box);
    wrap.addEventListener('click', function (e) { if (e.target === wrap) close(); });
    document.addEventListener('keydown', trap, true);
    openDialogs.push(api0);
    document.body.appendChild(wrap);
    var autofocus = box.querySelector('[data-autofocus]') || box.querySelector('input,select,textarea,button');
    if (autofocus) autofocus.focus();
    return api0;
  }

  // Проверяем именно DOM: диалог мог быть удалён из разметки извне
  // (например, при отладке), и массив бы врал.
  function dialogsOpen() { return $$('.dlgwrap').length > 0; }

  // ---------- состояние заметки ----------

  var noteEl = $('#read');
  var editor = $('#editor');
  var shell = !!noteEl;                       // страница заметки
  var current = {
    path: activePath,
    mod: editor ? (editor.getAttribute('data-mod') || '0') : '0',
    rev: 0,
    dirty: false,
    saving: false,
    conflict: null,
    content: '',            // исходник заметки: нужен, когда нет textarea (гость)
    mode: 'read',
    source: false,          // правка исходником (textarea) вместо живой правки
    seq: 0,
    abort: null
  };
  var saveTimer = null, saveAgain = false;
  // Пользователь попросил правку: applyNote не сбрасывает режим в чтение.
  var wantEdit = false;
  try { current.source = localStorage.getItem('pixie.vault.source') === '1'; } catch (e) { /* приватный режим */ }

  var statusTimer = null;
  // Узел статуса живёт во вкладке активной заметки (в .tabt). Кэшируем его:
  // после перестройки вкладок он временно вне документа, и getElementById
  // вернул бы null.
  var statusNode = document.getElementById('status');
  function statusEl() { return statusNode; }
  function placeStatus() {
    if (!statusNode) return;
    if (!tabsEl) { statusNode.hidden = true; return; }
    var tabt = tabsEl.querySelector('.tab.active .tabt');
    if (!tabt) { statusNode.hidden = true; return; }
    if (statusNode.parentNode !== tabt) tabt.appendChild(statusNode);
    statusNode.hidden = false;
  }
  function setStatus(text, kind) {
    var s = statusEl();
    if (!s) return;
    s.textContent = text;
    s.className = 'status ' + (kind || '');
    // Ошибка держится до следующего успешного статуса, остальные гаснут
    // через 10 секунд. Элемент остаётся в DOM (role=status), меняется
    // только прозрачность.
    clearTimeout(statusTimer);
    if (kind !== 'err') {
      statusTimer = setTimeout(function () { s.classList.add('gone'); }, 10000);
    }
  }

  function canEdit() { return caps.write && !!editor; }

  // ---------- поле заголовка и переименование ----------
  // Заголовок — отдельное поле, а не строка markdown: в #editor его нет,
  // в файл он не пишется. Ширину подгоняем по скрытому зеркалу с тем же
  // шрифтом (field-sizing:content на iOS 15.8 не поддерживается).
  // У гостя и при read_only в разметке не input, а <h1 class="note-title">:
  // название нельзя нажать, сфокусировать и вызвать им клавиатуру.
  var titleInput = document.querySelector('input#note-title');
  var titleMirror = $('#title-mirror');
  var titleWrap = $('.title-wrap');
  var titleSaved = titleInput ? titleInput.value : '';
  var titleBusy = false;

  // Гость/read_only «на лету» (сессия сменилась после отрисовки): заменяем
  // поле обычным текстом, чтобы не оставалось каретки и рамки.
  function makeTitleStatic() {
    if (!titleInput) return;
    var h = document.createElement('h1');
    h.className = 'note-title';
    h.textContent = titleInput.value || titleSaved;
    titleInput.parentNode.replaceChild(h, titleInput);
    titleInput = null;
  }

  function syncTitleWidth() {
    if (!titleInput || !titleMirror || !titleWrap) return;
    titleMirror.textContent = titleInput.value || ' ';
    titleWrap.style.width = (titleMirror.offsetWidth + 2) + 'px';
  }

  function setTitleValue(v) {
    if (!titleInput) return;
    titleInput.value = v || '';
    titleSaved = titleInput.value;
    syncTitleWidth();
  }

  function utf8Len(s) {
    if (window.TextEncoder) return new TextEncoder().encode(s).length;
    return encodeURIComponent(s).replace(/%[0-9A-F]{2}/gi, 'x').length;
  }

  // Запретный список, а не разрешённый: файловая система телефона (APFS)
  // переживает почти всё, но имя должно открываться и на Windows, и в
  // Obsidian. Зарезервированные имена получают «_», как советует Microsoft.
  function normalizeName(raw) {
    var s = String(raw == null ? '' : raw);
    if (s.normalize) s = s.normalize('NFC');
    s = s.replace(/[\u0000-\u001F\u007F]/g, '');
    s = s.replace(/[\u200B-\u200F\u202A-\u202E\u2060\uFEFF]/g, '');
    s = s.replace(/[\/\\:*?"<>|]/g, '');
    s = s.replace(/^[\s.]+/, '').replace(/[\s.]+$/, '');
    if (/^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$/i.test(s)) s = '_' + s;
    if (s.length > 180) s = s.slice(0, 180);
    while (utf8Len(s) > 200) s = s.slice(0, -1);
    s = s.replace(/[\s.]+$/, '');
    return s;
  }

  function commitTitle() {
    if (!titleInput || !caps.write || titleBusy) return;
    var typed = titleInput.value;
    var name = normalizeName(typed);
    var old = titleSaved;
    if (!name) {
      titleInput.value = old;
      syncTitleWidth();
      toast('Имя не может быть пустым', 'err');
      return;
    }
    if (name !== typed) {
      titleInput.value = name;
      syncTitleWidth();
      toast('Имя изменено: ' + name);
    }
    if (name === old || name === titleOf(current.path)) {
      titleSaved = name;
      titleInput.value = name;
      syncTitleWidth();
      return;
    }
    var oldPath = current.path;
    titleBusy = true;
    api('/api/rename', { method: 'POST', json: { path: oldPath, name: name, fix_links: true } })
      .then(function (res) {
        titleBusy = false;
        // Пока шёл запрос, могли открыть другую заметку (blur фиксирует имя
        // при переходе). Тогда поле и состояние уже относятся к другой
        // заметке — их не трогаем, но вкладку переименованной поправим.
        var same = current.path === oldPath;
        if (res.code !== 200 || !res.data || !res.data.ok) {
          if (same) {
            titleInput.value = old;
            syncTitleWidth();
          }
          fail(res, 'переименование');
          return;
        }
        if (res.data.links) toast('Переименовано, ссылок обновлено: ' + res.data.links);
        renameTab(oldPath, res.data.path);
        refreshTree();
        if (!same) return;
        current.path = res.data.path;
        activePath = res.data.path;
        body.setAttribute('data-active', res.data.path);
        if (editor) editor.setAttribute('data-path', res.data.path);
        titleSaved = titleOf(res.data.path);
        titleInput.value = titleSaved;
        syncTitleWidth();
        var dot = document.title.indexOf(' · ');
        document.title = titleSaved + (dot >= 0 ? document.title.slice(dot) : '');
        try {
          history.replaceState({ path: res.data.path }, '', noteURL(res.data.path) +
            (current.mode === 'edit' ? '?edit=1' : '') + (location.hash || ''));
        } catch (e) { /* file:// */ }
      })
      .catch(function (e) {
        titleBusy = false;
        if (current.path === oldPath) {
          titleInput.value = old;
          syncTitleWidth();
        }
        toast('переименование: ' + e.message, 'err');
      });
  }

  function initTitle() {
    if (!titleInput) return;
    syncTitleWidth();
    titleInput.addEventListener('input', syncTitleWidth);
    titleInput.addEventListener('keydown', function (e) {
      if (e.isComposing) return;
      if (e.key === 'Enter') {
        e.preventDefault();
        commitTitle();
        titleInput.blur();
      } else if (e.key === 'Escape') {
        e.preventDefault();
        titleInput.value = titleSaved;
        syncTitleWidth();
        titleInput.blur();
      }
    });
    titleInput.addEventListener('blur', function () { if (!titleBusy) commitTitle(); });
    window.addEventListener('resize', syncTitleWidth);
  }

  // Единственная точка, меняющая «какая заметка открыта»: путь в состоянии,
  // URL, editor dataset, вкладки, дерево, block-link, linkcards.
  function applyNote(data, opts) {
    opts = opts || {};
    current.path = data.path;
    activePath = data.path;
    current.mod = data.mod || '0';
    current.rev = 0;
    current.dirty = false;
    current.conflict = null;
    current.content = data.content || '';
    applyCaps(data.capabilities);
    if (titleInput && !caps.write) makeTitleStatic();
    body.setAttribute('data-active', data.path);

    if (editor) {
      editor.value = data.content || '';
      editor.setAttribute('data-path', data.path);
      editor.setAttribute('data-mod', current.mod);
      editor.setAttribute('data-mode', 'read');
      autoGrowEditor();
      // Новая заметка — новая история отмены: чужие снимки не должны
      // откатывать только что открытый файл.
      undoReset(editor.value);
    }
    var dot = document.title.indexOf(' · ');
    document.title = titleOf(data.path) + (dot >= 0 ? document.title.slice(dot) : '');
    setTitleValue(titleOf(data.path));

    var banner = $('#conflict');
    if (banner) banner.remove();
    renderLinkCards(data);
    markTreeActive(data.path);
    openTab(data.path);
    updateStatusBar();
    if (!opts.keepMode && !wantEdit) showMode('read', true);
  }

  // ---------- отрисовка статьи ----------

  function renderPreview(content) {
    var fd = new URLSearchParams();
    fd.set('path', current.path);
    fd.set('content', content);
    return fetch(base + '/api/preview', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: fd
    }).then(function (r) { return r.json(); });
  }

  function renderRead(opts) {
    if (!noteEl) return Promise.resolve();
    var content = editor ? editor.value : current.content;
    return renderPreview(content).then(function (j) {
      noteEl.innerHTML = j.html;
      // В живой правке блоки не получают кнопку «ссылка на блок»: она
      // перехватывает тапы, которыми открывается markdown блока.
      if (!(opts && opts.live)) addBlockLinks(noteEl);
      if (window.enhance) window.enhance(noteEl);
      noteEl.setAttribute('data-src', content);
      updateStatusBar();
    }).catch(function () {
      setStatus('не отрисовалось', 'err');
    });
  }

  function renderLive() {
    return renderRead({ live: true });
  }

  // Режим: чтение — отрендеренная статья; правка — один CodeMirror на всю
  // заметку (whole-редактор). Ничего промежуточного: тап по тексту больше
  // не открывает правку от��ельного абзаца.
  function showMode(mode, silent) {
    if (mode === 'edit' && !canEdit()) mode = 'read';
    if (mode === 'edit') wantEdit = true;
    // Смена режима, пока открыт whole-редактор: он сам сохранит и закроется.
    if (mode !== 'edit' && wholeOpen()) { return closeWholeEditor(true, true); }
    if (mode === 'edit' && wholeOpen()) {
      if (noteEl) noteEl.style.display = 'none';
      var bar0 = $('#fmtbar'); if (bar0) bar0.hidden = false;
      finishChrome('edit');
      return Promise.resolve();
    }

    current.mode = mode;
    closeHLPalette();
    if (!editor) return Promise.resolve();

    if (mode === 'edit') {
      current.source = false;
      saveSourceFlag();
      wantEdit = true;
      if (!window.VaultCMWhole) {
        // Бандл редактора ещё не выполнился (defer). Ждём его и открываем
        // правку, как только он появится; через 3 с — запасной textarea.
        var tries = 0;
        var wait = setInterval(function () {
          tries++;
          if (window.VaultCMWhole) {
            clearInterval(wait);
            if (current.mode === 'edit' && !wholeOpen()) showMode('edit', true);
            return;
          }
          if (tries > 60) {
            clearInterval(wait);
            if (current.mode === 'edit' && !wholeOpen()) {
              noteEl.style.display = 'none';
              editor.style.display = 'block';
              autoGrowEditor();
              editor.focus();
            }
          }
        }, 50);
        var barWait = $('#fmtbar');
        if (barWait) barWait.hidden = false;
        finishChrome('edit');
        return Promise.resolve();
      }
      var ok = openWholeEditor();
      if (!ok) {
        // Запасной путь: поле-исходник, если редактор не поднялся.
        noteEl.style.display = 'none';
        editor.style.display = 'block';
        autoGrowEditor();
        editor.focus();
      }
      var bar = $('#fmtbar');
      if (bar) bar.hidden = false;
      finishChrome('edit');
      return Promise.resolve();
    }

    if (!silent) renderRead();
    if (noteEl) { noteEl.style.display = ''; noteEl.className = 'markdown'; }
    if (editor) editor.style.display = 'none';
    var f2 = $('#fmtbar'); if (f2) f2.hidden = true;
    finishChrome('read');
    return Promise.resolve();
  }

  // Кнопки внизу и видимость тулбара — в одном месте для обоих режимов.
  function finishChrome(mode) {
    // Класс на body: только в правке нужен отступ под плавающий тулбар.
    document.body.classList.toggle('edit-mode', mode === 'edit');
    var mb = $('#mode-btn');
    if (mb) {
      mb.hidden = !caps.write;
      var label = mode === 'edit' ? 'назад' : 'редактировать';
      mb.textContent = label;
      mb.title = label;
      mb.setAttribute('aria-label', label);
      mb.setAttribute('data-mode', mode === 'edit' ? 'edit' : 'read');
    }
    var sb = $('#save-btn');
    if (sb) sb.hidden = !caps.write || mode !== 'edit';
    try {
      var url = noteURL(current.path) + (mode === 'edit' ? '?edit=1' : '') + (location.hash || '');
      history.replaceState(history.state || null, '', url);
    } catch (e) { /* file:// */ }
    updateStatusBar();
    if (outlineOpen()) renderOutline();
  }

  // Один орган управления режимом — прозрачная надпись внизу экрана.
  // Цикл: чтение → правка на месте → «исходник» → чтение.
  function cycleMode() {
    if (!canEdit()) return;
    if (current.mode === 'read' && wholeOpen()) { closeWholeEditor(true, true); return; }
    if (current.mode === 'edit') {
      // «назад» — сохранить и вернуться в чтение.
      showMode('read');
      return;
    }
    showMode('edit');
  }

  function saveSourceFlag() {
    try { localStorage.setItem('pixie.vault.source', current.source ? '1' : '0'); } catch (e) { /* приватный режим */ }
  }

  // ---------- единый редактор на весь документ (эксперимент) ----------
  // Отдельный слой рядом с правкой по блокам: включается кнопкой режима,
  // когда уже открыта правка на месте. Всё замечание целиком в одном
  // CodeMirror, поэтому текст ведёт себя как файл, а не как набор <p>.
  var whole = null;

  function wholeOpen() { return !!whole; }

  // Формат в едином редакторе: обернуть/поставить префикс в CodeMirror.
  // Соответствует кнопкам #fmtbar; работаем с выделением, без него — каретка.
  function wholeFmt(view, kind) {
    if (!view) return;
    var st = view.state;
    var range = st.selection.main;
    var sel = st.sliceDoc(range.from, range.to);
    function wrap(l, r) {
      view.dispatch(st.update({
        changes: { from: range.from, to: range.to, insert: l + sel + r },
        selection: { anchor: range.from + (l + sel + r).length },
        userEvent: 'input'
      }));
    }
    function linePrefix(p) {
      var line = st.doc.lineAt(range.head);
      view.dispatch(st.update({
        changes: { from: line.from, insert: p },
        userEvent: 'input'
      }));
    }
    switch (kind) {
      case 'b': wrap('**', '**'); return;
      case 'i': wrap('*', '*'); return;
      case 's': wrap('~~', '~~'); return;
      case 'h': linePrefix('## '); return;
      case 'code': sel.indexOf('\n') >= 0 ? wrap('```\n', '\n```') : wrap('`', '`'); return;
      case 'link': wrap('[', '](https://)'); return;
      case 'highlight': wrap('==', '=='); return;
      case 'quote': linePrefix('> '); return;
      case 'ul': linePrefix('- '); return;
      case 'task': linePrefix('- [ ] '); return;
      default: return;
    }
  }

  function openWholeEditor() {
    if (!noteEl || !editor || !window.VaultCMWhole) return false;
    // Повторный вызов (двойное нажатие кнопки) не должен открывать второй
    // редактор: старый уже стоит, просто оставляем его.
    if (whole) return true;
    if (inlineEdit) commitInlineEdit(false, true);
    if (appendState) commitAppend(true);
    var host = document.createElement('div');
    host.className = 'whole-cm';
    host.setAttribute('role', 'textbox');
    host.setAttribute('aria-label', 'текст заметки');
    noteEl.style.display = 'none';
    noteEl.parentNode.insertBefore(host, noteEl.nextSibling);
    var bar = $('#fmtbar');
    if (bar) bar.hidden = false;
    var w = { host: host, cm: null, text: editor.value };
    w.cm = window.VaultCMWhole.create(host, editor.value, {
      onChange: function (t) {
        // Автосохранение на время набора не запускаем: сохраняется по Ctrl+S
        // или при выходе из режима.
        editor.value = t;
        if (saveTimer) { clearTimeout(saveTimer); saveTimer = null; }
        current.dirty = true;
      },
      onSave: function () { closeWholeEditor(true, true); }
    });
    whole = w;
    try {
      history.replaceState(history.state || null, '',
        noteURL(current.path) + '?edit=1&whole=1' + (location.hash || ''));
    } catch (e) { /* file:// */ }
    var modeBtn = $('#mode-btn');
    if (modeBtn) {
      modeBtn.classList.add('fab-whole');
      modeBtn.textContent = 'к тексту';
      modeBtn.title = 'к тексту';
      modeBtn.setAttribute('aria-label', 'к тексту');
      modeBtn.setAttribute('data-mode', 'whole');
    }
    return true;
  }

  // toRead = true — после закрытия уйти в чтение («назад», «сохранить», Ctrl+S).
  function closeWholeEditor(saveNow, toRead) {
    if (!whole) {
      if (toRead && current.mode !== 'read') showMode('read');
      return Promise.resolve();
    }
    var w = whole;
    whole = null;
    var t = w.cm ? w.cm.getText() : w.text;
    if (w.cm) { try { w.cm.destroy(); } catch (e) { /* уже удалён */ } }
    if (w.host && w.host.parentNode) w.host.parentNode.removeChild(w.host);
    editor.value = t;
    noteEl.style.display = '';
    current.dirty = true;
    if (saveTimer) { clearTimeout(saveTimer); saveTimer = null; }
    var bar = $('#fmtbar');
    if (bar) bar.hidden = true;
    var modeBtn = $('#mode-btn');
    if (modeBtn) modeBtn.classList.remove('fab-whole');
    var done = saveNow ? save(true) : Promise.resolve();
    return done.then(function () {
      if (toRead) return showMode('read');
      return;
    });
  }

  // ---------- сохранение ----------

  function scheduleSave(delay) {
    if (!canEdit()) return;
    clearTimeout(saveTimer);
    saveTimer = setTimeout(function () { save(); }, delay === undefined ? 1200 : delay);
  }

  function save(force) {
    if (!canEdit()) return Promise.resolve(false);
    // Ctrl+S при открытой правке блока: сначала переносим текст блока в
    // #editor.value, иначе сохранится версия без последней правки.
    if (liveState.ta) finishLiveEdit();
    // Открытую правку блока НЕ закрываем. Её текст уже в editor.value (его
    // пишет onChange/input), поэтому сохранять можно не трогая DOM. Раньше
    // здесь стоял commitInlineEdit: автосохранение через 1,2 с после фиксации
    // предыдущего блока закрывало только что открытый — «редактор открылся и
    // через секунду исчез».
    if (current.conflict && !force) { setStatus('конфликт версий', 'err'); return Promise.resolve(false); }
    if (current.saving) { saveAgain = true; return Promise.resolve(false); }
    if (!current.dirty && !force) return Promise.resolve(true);

    var rev = current.rev;
    var payload = editor.value;
    current.saving = true;
    setStatus('сохраняю…', 'saving');
    return api('/api/save', { method: 'POST', json: { path: current.path, content: payload, base_mod: current.mod } })
      .then(function (res) {
        current.saving = false;
        if (res.code === 409 && res.data && res.data.kind === 'conflict') {
          current.conflict = res.data;
          current.dirty = true;               // локальный текст всё ещё не сохранён
          setStatus('конфликт версий', 'err');
          showConflict();
          return false;
        }
        if (res.code !== 200 || !res.data || !res.data.ok) {
          current.dirty = true;
          setStatus('не удалось сохранить', 'err');
          fail(res, 'сохранение');
          return false;
        }
        current.mod = res.data.mod;
        if (rev === current.rev) {
          current.dirty = false;
          setStatus('сохранено', 'ok');
        } else {
          // Во время запроса набрали ещё текст — сохраняем снова.
          current.dirty = true;
          setStatus('есть изменения', 'dirty');
          scheduleSave(250);
        }
        if (saveAgain) { saveAgain = false; scheduleSave(50); }
        return true;
      })
      .catch(function (e) {
        current.saving = false;
        if (e && e.name === 'AbortError') return false;
        current.dirty = true;
        setStatus('не удалось сохранить', 'err');
        toast('сохранение: ' + (e && e.message ? e.message : 'сеть недоступна'), 'err');
        return false;
      });
  }

  function showConflict() {
    if ($('#conflict')) return;
    var local = editor ? editor.value : '';
    var remote = (current.conflict && current.conflict.content) || '';
    var box = el('div', { class: 'notice err', id: 'conflict' });
    box.appendChild(el('div', { text: 'Файл изменён снаружи. Ваш текст никуда не потерян — выберите, что делать.' }));
    box.appendChild(el('div', { class: 'muted small', text: 'моя версия: ' + local.length + ' симв. · версия с диска: ' + remote.length + ' симв.' }));
    var bar = el('div', { class: 'conflictbar' });
    function btn(label, cls, run) {
      var b = el('button', { type: 'button', class: 'btn ' + (cls || ''), text: label });
      b.addEventListener('click', run);
      bar.appendChild(b);
      return b;
    }
    btn('загрузить версию с диска', '', function () {
      backupLocal(local);
      if (editor) editor.value = remote;
      undoReset(remote);
      current.mod = current.conflict.mod || current.mod;
      current.conflict = null;
      current.dirty = false;
      box.remove();
      setStatus('загружено с диска', 'ok');
      renderRead();
    });
    btn('сохранить мою копию', '', function () {
      var dir = current.path.indexOf('/') >= 0 ? current.path.slice(0, current.path.lastIndexOf('/')) : '';
      var name = titleOf(current.path) + ' (моя копия)';
      api('/api/new', { method: 'POST', json: { dir: dir, kind: 'note', name: name } })
        .then(function (r1) {
          if (r1.code !== 200 || !r1.data || !r1.data.ok) { fail(r1, 'копия'); return; }
          return api('/api/save', { method: 'POST', json: { path: r1.data.path, content: local, base_mod: 0 } })
            .then(function (r2) {
              if (r2.code !== 200) { fail(r2, 'копия'); return; }
              toast('Сохранена копия: ' + r1.data.path);
              box.remove();
              loadNote(current.path, { force: true });
            });
        })
        .catch(function (e) { toast('копия: ' + e.message, 'err'); });
    });
    btn('перезаписать', 'danger', function () {
      backupLocal(local);
      current.conflict = null;
      current.dirty = true;
      current.mod = '0';                    // осознанная перезапись без проверки mtime
      box.remove();
      save(true);
    });
    box.appendChild(bar);
    var head = $('.note-head');
    if (head) head.insertAdjacentElement('afterend', box);
    else if (noteEl) noteEl.insertAdjacentElement('beforebegin', box);
  }

  function backupLocal(text) {
    if (!text) return;
    try { localStorage.setItem('pixie.vault.backup:' + current.path, text); } catch (e) { /* нет места */ }
  }

  window.addEventListener('beforeunload', function (e) {
    if (current.dirty || current.saving || current.conflict) {
      e.preventDefault();
      e.returnValue = '';
    }
  });

  // Уход со страницы (в т.ч. усыпление вкладки в iOS) не всегда даёт blur:
  // фиксируем открытый блок, чтобы набранный текст попал в сохранение.
  window.addEventListener('pagehide', function () {
    if (liveState.ta) finishLiveEdit();
    if (current.dirty) save(true);
  });

  // ---------- навигация ----------

  function scrollTop() {
    var scroller = $('main');
    if (scroller) scroller.scrollTop = 0;
    else window.scrollTo(0, 0);
  }

  // Нижняя граница того, что закрывает верх области заметки: липкая панель
  // форматирования в правке или шапка страницы в чтении. Раньше это был
  // #note-toolbar; теперь его нет.
  function topBarEl() {
    var f = $('#fmtbar');
    if (f && !f.hidden && getComputedStyle(f).position === 'sticky') return f;
    return document.querySelector('header');
  }

  // Прокрутить страницу так, чтобы верх el (плюс insideY пикселей внутри
  // него) встал под тулбар. 12px — воздух. Считаем от реального низа панели
  // и делаем второй проход: при прокрутке тулбар «прилипает» и становится ниже.
  function scrollPageBelowBar(el0, insideY) {
    if (!el0) return;
    var m = $('main'), gap = 12, inner = insideY || 0;
    function delta() {
      var bar = topBarEl();
      var barBottom = bar ? bar.getBoundingClientRect().bottom : m.getBoundingClientRect().top;
      return el0.getBoundingClientRect().top + inner - barBottom - gap;
    }
    if (m && m.scrollHeight > m.clientHeight + 1) {
      function place() { m.scrollTop = Math.max(0, m.scrollTop + delta()); }
      place();
      if (typeof requestAnimationFrame === 'function') requestAnimationFrame(place);
    } else {
      window.scrollTo(0, Math.max(0, (window.scrollY || 0) + delta()));
    }
  }

  // Редактор растягиваем по содержимому: так прокручивается страница, а не
  // сам textarea, и «заголовок под тулбаром» достижим для любой строки.
  function autoGrowEditor() {
    if (!editor) return;
    // Режим чтения: редактор скрыт (display:none из CSS), scrollHeight = 0.
    if (getComputedStyle(editor).display === 'none') return;
    editor.style.height = 'auto';
    var h = editor.scrollHeight;
    if (h > 0) editor.style.height = h + 'px';
  }

  // Строка исходника, к которой привязан блок (data-line="старт-конец").
  function lineOf(node) {
    var r = ((node && node.getAttribute && node.getAttribute('data-line')) || '').split('-');
    return r.length === 2 ? Number(r[0]) : 0;
  }

  // Прыжок в режиме правки: ставим каретку на строку заголовка/блока и
  // прокручиваем так, чтобы строка была сразу под тулбаром, как и в чтении.
  // Позицию строки в пикселях меряем зеркалом: перенос длинных строк иначе врёт,
  // а offsets по '\n' держат номер строки точным.
  function revealEditorLine(line) {
    if (!editor || !line) return;
    autoGrowEditor();
    var v = editor.value;
    var offsets = [0];
    for (var i = 0; i < v.length; i++) {
      if (v.charAt(i) === '\n') offsets.push(i + 1);
    }
    var idx = Math.min(Math.max(line - 1, 0), offsets.length - 1);
    var pos = offsets[idx];
    editor.focus();
    try { editor.setSelectionRange(pos, pos); } catch (e) { /* старые Safari */ }
    // Отступ каретки внутри textarea → прокрутка страницы до этой высоты.
    var cs = getComputedStyle(editor);
    var border = parseFloat(cs.borderTopWidth) || 0;
    scrollPageBelowBar(editor, editorCaretTop(v.slice(0, pos)) + border);
  }

  // Пиксельная высота текста до каретки с теми же шрифтом, шириной и
  // переносами, что у textarea (стандартный приём «mirror»).
  function editorCaretTop(text) {
    if (!editor) return 0;
    var cs = getComputedStyle(editor);
    var mirror = document.createElement('div');
    mirror.style.position = 'absolute';
    mirror.style.left = '-9999px';
    mirror.style.top = '0';
    mirror.style.visibility = 'hidden';
    mirror.style.boxSizing = 'border-box';
    mirror.style.width = editor.clientWidth + 'px';
    mirror.style.fontFamily = cs.fontFamily;
    mirror.style.fontSize = cs.fontSize;
    mirror.style.fontWeight = cs.fontWeight;
    mirror.style.lineHeight = cs.lineHeight;
    mirror.style.letterSpacing = cs.letterSpacing;
    mirror.style.padding = cs.padding;
    mirror.style.whiteSpace = 'pre-wrap';
    mirror.style.wordWrap = 'break-word';
    mirror.style.overflowWrap = 'break-word';
    mirror.textContent = text;
    var marker = document.createElement('span');
    marker.textContent = '\u200b';
    mirror.appendChild(marker);
    document.body.appendChild(mirror);
    var y = marker.offsetTop;
    document.body.removeChild(mirror);
    return y;
  }

  function flash(el0) {
    if (!el0) return;
    scrollPageBelowBar(el0);
    el0.classList.add('flash');
    setTimeout(function () { el0.classList.remove('flash'); }, 2000);
  }

  // ---------- живая правка (по мотивам Obsidian) ----------
  //
  // Вкладка «правка» показывает не textarea, а отрендеренную заметку. Тап по
  // блоку открывает на его месте markdown именно этого блока (data-line даёт
  // границы в исходнике), правки уходят в #editor.value — сохранение, конфликты
  // и автосохранение остаются прежними. Кнопка «исходник» возвращает textarea.

  var liveState = { ta: null, block: null, start: 0, end: 0, append: false, cancel: false, pending: 0, committing: false };

  function isSourceEdit() { return current.mode === 'edit' && current.source; }
  function isLiveEdit() { return current.mode === 'edit' && !current.source; }

  function sourceLines() { return editor ? editor.value.split('\n') : []; }

  // Блок статьи, в диапазон строк которого попадает строка line.
  function blockForLine(line) {
    if (!noteEl) return null;
    var all = $$('[data-line]', noteEl), hit = null, next = null, dist = Infinity;
    all.forEach(function (b) {
      var r = (b.getAttribute('data-line') || '').split('-');
      if (r.length !== 2) return;
      var a = Number(r[0]), z = Number(r[1]);
      if (line >= a && line <= z) {
        if (!hit || a > Number((hit.getAttribute('data-line') || '0-0').split('-')[0])) hit = b;
      }
      if (a >= line && a - line < dist) { dist = a - line; next = b; }
    });
    return hit || next;
  }

  // Таблица, которая начинается со строки line. После перерисовки узлы новые,
  // поэтому ячейку ищем заново по номеру строки таблицы, а не по ссылке на td.
  function tableForLine(line) {
    if (!noteEl) return null;
    var hit = null;
    $$('table[data-line]', noteEl).forEach(function (t) {
      var r = (t.getAttribute('data-line') || '').split('-');
      if (r.length !== 2) return;
      if (Number(r[0]) === line) hit = t;
    });
    return hit;
  }

  // Актуальный исходник блока по границам открытой правки. Нужен, чтобы не
  // оставлять блок пустым между фиксацией и перерисовкой.
  // Текст блока до перерисовки: актуальный исходник строк блока. Пустой
  // текст оставлять нельзя — блок выглядит пропавшим. Для CodeMirror берём
  // его текст, для старого пути — видимые строки блока.
  function blockSourceText(ie) {
    if (ie && ie.cm && typeof ie.cm.getText === 'function') return ie.cm.getText();
    if (!ie) return '';
    var lines = sourceLines();
    var start = Math.max(1, ie.start);
    var end = Math.min(lines.length, Math.max(start, ie.end));
    return lines.slice(start - 1, end).join('\n');
  }

  // После фиксации предыдущей правки noteEl перерисовывается, и все ссылки на
  // узлы становятся недействительными. Эти помощники ждут перерисовку и
  // открывают нужный блок/ячейку заново — по номерам строк, а не по узлам.
  function reopenBlockAfter(promise, block, ev) {
    var want = Number((block.getAttribute('data-line') || '0-0').split('-')[0]);
    var at = ev && ev.clientX != null ? { clientX: ev.clientX, clientY: ev.clientY } : null;
    promise.then(function () {
      if (!isLiveEdit()) return;               // режим успели сменить
      if (inlineEdit || appendState) return;   // уже открыли другую правку
      var again = want ? blockForLine(want) : null;
      if (again) beginInlineEdit(again, at);
    });
  }

  function reopenCellAfter(promise, table, td, ev) {
    var pos = cellPos(table, td);
    if (!pos) return;
    var row = pos.row, col = pos.col;
    var line = Number((table.getAttribute('data-line') || '0-0').split('-')[0]);
    var at = ev && ev.clientX != null ? { clientX: ev.clientX, clientY: ev.clientY } : null;
    promise.then(function () {
      if (!isLiveEdit()) return;               // режим успели сменить
      if (inlineEdit || appendState) return;
      var t = line ? tableForLine(line) : null;
      var rows = t ? tableCells(t) : [];
      var cell = rows[row] ? rows[row][col] : null;
      if (cell) beginCellEdit(cell, t, at);
    });
  }

  function scrollToLine(line) {
    var b = blockForLine(line);
    if (b) flash(b);
  }

  // Строка исходника, которая сейчас у верха в режиме исходника: бинарный
  // поиск по «зеркальной» высоте (она монотонна по смещению).
  function editorLineAtTop() {
    if (!editor) return 0;
    var bar = topBarEl();
    var top = (bar ? bar.getBoundingClientRect().bottom : 0) + 14;
    var v = editor.value, offsets = [0];
    for (var i = 0; i < v.length; i++) if (v.charAt(i) === '\n') offsets.push(i + 1);
    var base = editor.getBoundingClientRect().top;
    var lo = 0, hi = offsets.length - 1, best = 0;
    while (lo <= hi) {
      var mid = Math.floor((lo + hi) / 2);
      var y = editorCaretTop(v.slice(0, offsets[mid])) + base;
      if (y <= top) { best = mid; lo = mid + 1; } else { hi = mid - 1; }
    }
    return best + 1;
  }

  // Строка, которая видна у верха прямо сейчас (для сохранения позиции при
  // переключении «вид ↔ исходник»).
  function visibleLine() {
    if (isSourceEdit()) return editorLineAtTop();
    if (isLiveEdit()) {
      var bar = topBarEl();
      var y = (bar ? bar.getBoundingClientRect().bottom : 0) + 14;
      var all = $$('[data-line]', noteEl);
      for (var i = 0; i < all.length; i++) {
        if (all[i].getBoundingClientRect().bottom > y) {
          return Number((all[i].getAttribute('data-line') || '0-0').split('-')[0]);
        }
      }
      return 1;
    }
    return 0;
  }

  function autoGrowLive(ta) {
    ta.style.height = 'auto';
    var h = ta.scrollHeight;
    if (h > 0) ta.style.height = h + 'px';
  }

  // iOS иногда теряет фокус после программной прокрутки — возвращаем его,
  // иначе blur не придёт и правка блока останется «висеть».
  function focusLiveEditor(ta) {
    if (!ta) return;
    function again() {
      if (liveState.ta === ta && document.activeElement !== ta) {
        try { ta.focus(); } catch (e) { /* не вышло — не страшно */ }
      }
    }
    if (typeof requestAnimationFrame === 'function') requestAnimationFrame(again);
    setTimeout(again, 60);
  }

  function closeLiveEditor(discard) {
    var ta = liveState.ta, block = liveState.block;
    liveState.ta = null;
    liveState.block = null;
    liveState.append = false;
    if (ta && ta.parentNode) ta.parentNode.removeChild(ta);
    if (block) block.style.display = '';
    return { ta: ta, block: block };
  }

  // ---------- правка на месте (contenteditable) ----------
  //
  // В правке заметка выглядит как в чтении; по тапу блок становится
  // редактируемым, но без рамки, подложки и смены шрифта. Правки уходят в
  // #editor.value точечно: неизменённая разметка остаётся байт-в-байт.
  // Для блоков, которые нельзя безопасно сопоставить (формулы, картинки,
  // сырой HTML, таблицы, вложенные списки), блок показывается исходным
  // текстом строк — тоже без рамки.
  var inlineEdit = null;

  function textSkip(n) {
    return n.nodeType === 1 && (n.classList.contains('blocklink') ||
      n.classList.contains('katex') || n.classList.contains('math') ||
      n.tagName === 'INPUT' || n.tagName === 'SCRIPT' || n.tagName === 'STYLE');
  }

  function textWithBreaks(root) {
    var out = '';
    (function walk(n) {
      if (n.nodeType === 3) { out += n.nodeValue; return; }
      if (n.nodeType !== 1) return;
      if (textSkip(n)) return;
      if (n.tagName === 'BR') { out += '\n'; return; }
      for (var c = n.firstChild; c; c = c.nextSibling) walk(c);
    })(root);
    return out;
  }

  function liPlain(li) {
    var out = '';
    (function walk(n) {
      if (n.nodeType === 3) { out += n.nodeValue; return; }
      if (n.nodeType !== 1) return;
      if (textSkip(n)) return;
      if (n.tagName === 'UL' || n.tagName === 'OL') return; // вложенный список — не в этой строке
      if (n.tagName === 'BR') { out += '\n'; return; }
      for (var c = n.firstChild; c; c = c.nextSibling) walk(c);
    })(li);
    return out;
  }

  function blockPlainLines(block) {
    if (block.classList && block.classList.contains('inline-raw')) {
      return textWithBreaks(block).split('\n');
    }
    if (/^(UL|OL)$/.test(block.tagName)) {
      var out = [];
      for (var c = block.firstChild; c; c = c.nextSibling) {
        if (c.nodeType === 1 && c.tagName === 'LI') out.push(liPlain(c));
        else if (c.nodeType === 1 && /^(UL|OL)$/.test(c.tagName)) return null; // вложенность
      }
      return out;
    }
    // Цитата с несколькими абзацами не поддерживается: строки считаются
    // только по BR, иначе сопоставление «строка ↔ DOM» разъезжается.
    if (block.tagName === 'BLOCKQUOTE') {
      var ps = block.querySelectorAll(':scope > p');
      if (ps.length > 1) return null;
    }
    return textWithBreaks(block).split('\n');
  }

  function inlineUnsupported(block) {
    if (!block) return true;
    // Списки и цитаты с переносами строк показываются исходным текстом:
    // многострочный пункт ломает сопоставление «строка ↔ DOM».
    if (block.tagName === 'TABLE' || block.tagName === 'PRE' ||
      block.tagName === 'UL' || block.tagName === 'OL' || block.tagName === 'BLOCKQUOTE') return true;
    if (block.classList && block.classList.contains('math')) return true;
    if (block.querySelector('pre, table, .callout, iframe, video, audio, svg, script, style')) return true;
    var okTags = { P: 1, BR: 1, STRONG: 1, EM: 1, DEL: 1, CODE: 1, A: 1, MARK: 1, SPAN: 1, DIV: 1, UL: 1, OL: 1, LI: 1, INPUT: 1, IMG: 1, SUP: 1, BLOCKQUOTE: 1, H1: 1, H2: 1, H3: 1, H4: 1, H5: 1, H6: 1 };
    var bad = false;
    (function walk(n) {
      if (bad || n.nodeType !== 1) return;
      // Формулы, картинки и сноски — атомарные: их внутренности не проверяем.
      if (n.classList && (n.classList.contains('katex') || n.classList.contains('math') ||
        n.classList.contains('footnote-ref'))) return;
      if (!okTags[n.tagName] && n.tagName !== 'IMG') { bad = true; return; }
      for (var c = n.firstChild; c; c = c.nextSibling) walk(c);
    })(block);
    return bad;
  }

  // Разбор инлайн-разметки строки: видимый текст и абсолютные смещения
  // каждого его символа в #editor.value. Всё, что вне подмножества, — null
  // (блок уйдёт в режим исходного текста).
  var INLINE_ESC = /[\\`*_{}\[\]()#+\-.!>~|]/;
  function inlineParse(s, base) {
    var out = [], i = 0;
    function push(text, src) { if (text) out.push({ text: text, src: src }); }
    function rec(a, b) {
      var sub = inlineParse(s.slice(a, b), base + a);
      if (!sub) return false;
      out = out.concat(sub);
      return true;
    }
    while (i < s.length) {
      var ch = s[i];
      if (ch === '\\' && i + 1 < s.length && INLINE_ESC.test(s[i + 1])) {
        push(s[i + 1], base + i + 1); i += 2; continue;
      }
      if (ch === '`') {
        var j = s.indexOf('`', i + 1);
        if (j < 0) return null;
        push(s.slice(i + 1, j), base + i + 1); i = j + 1; continue;
      }
      if (ch === '=' && s[i + 1] === '=') {
        var j2 = s.indexOf('==', i + 2);
        if (j2 < 0) return null;
        var inner = s.slice(i + 2, j2), off = 0;
        var em = inner.match(/^([\u{1F300}-\u{1FAFF}\u26AA\u26AB])\uFE0F?\s?/u);
        if (em) { off = em[0].length; inner = inner.slice(off); }
        push(inner, base + i + 2 + off); i = j2 + 2; continue;
      }
      // Формулы, картинки и сноски показываем исходным текстом: на время
      // правки KaTeX/img заменяются своим markdown, символы совпадают с
      // исходником один к одному.
      if (ch === '$') {
        var dd = s.substr(i, 2) === '$$' ? '$$' : '$';
        var me = s.indexOf(dd, i + dd.length);
        if (me < 0) return null;
        push(s.slice(i, me + dd.length), base + i);
        out[out.length - 1].raw = true;
        i = me + dd.length; continue;
      }
      if (ch === '[' && s[i + 1] === '!') {
        var ic = s.indexOf(']', i + 2);
        if (ic < 0 || s[ic + 1] !== '(') return null;
        var idepth = 0, ik = ic + 1;
        for (; ik < s.length; ik++) {
          if (s[ik] === '(') idepth++;
          else if (s[ik] === ')') { idepth--; if (!idepth) break; }
        }
        if (idepth !== 0) return null;
        push(s.slice(i, ik + 1), base + i);
        out[out.length - 1].raw = true;
        i = ik + 1; continue;
      }
      if (ch === '[' && s[i + 1] === '^') {
        var fe = s.indexOf(']', i + 2);
        if (fe < 0) return null;
        push(s.slice(i, fe + 1), base + i);
        out[out.length - 1].raw = true;
        i = fe + 1; continue;
      }
      if (ch === '[') {
        if (s[i + 1] === '[') {
          var w = s.indexOf(']]', i + 2);
          if (w < 0) return null;
          var body = s.slice(i + 2, w), bar = body.indexOf('|');
          if (bar >= 0) push(body.slice(bar + 1), base + i + 2 + bar + 1);
          else push(body, base + i + 2);
          i = w + 2; continue;
        }
        if (s[i + 1] === '^' || s[i + 1] === '!') return null;        var close = s.indexOf(']', i + 1);
        if (close < 0 || s[close + 1] !== '(') return null;
        var depth = 0, k = close + 1;
        for (; k < s.length; k++) {
          if (s[k] === '(') depth++;
          else if (s[k] === ')') { depth--; if (!depth) break; }
        }
        if (depth !== 0) return null;
        if (!rec(i + 1, close)) return null;
        i = k + 1; continue;
      }
      if (ch === '<') return null;
      if ((ch === '*' || ch === '_') && s.substr(i, 3) === ch + ch + ch) {
        var t3 = s.indexOf(ch + ch + ch, i + 3);
        if (t3 < 0) return null;
        if (!rec(i + 3, t3)) return null;
        i = t3 + 3; continue;
      }
      if (ch === '*' || ch === '_' || ch === '~') {
        var dual = s.substr(i, 2) === ch + ch;
        var mark = dual ? ch + ch : ch;
        if (mark === '~' && !dual) return null;
        var end = s.indexOf(mark, i + mark.length);
        if (end < 0) return null;
        if (!rec(i + mark.length, end)) return null;
        i = end + mark.length; continue;
      }
      push(ch, base + i); i++;
    }
    return out;
  }

  function lineStartsOf(text) {
    var starts = [0];
    for (var i = 0; i < text.length; i++) if (text[i] === '\n') starts.push(i + 1);
    return starts;
  }

  function linePrefixOf(kind, line, isHeading) {
    if (isHeading) {
      var m = /^(#{1,6}\s+)/.exec(line);
      return m ? { len: m[1].length, cont: '' } : { len: 0, cont: '' };
    }
    if (kind === 'LI') {
      var lm = /^(\s*)([-+*]|\d+[.)])(\s+)(\[[ xX]\]\s+)?/.exec(line);
      if (!lm) return { len: 0, cont: '' };
      var ordered = /^\d/.test(lm[2]);
      var num = ordered ? String(Number(lm[2].replace(/\D/g, '')) + 1) + lm[2].replace(/^\d+/, '') : lm[2];
      var task = lm[4] ? '[ ] ' : '';
      return { len: lm[0].length, cont: lm[1] + num + lm[3] + task };
    }
    if (kind === 'BQ') {
      var qm = /^(\s*>\s?)/.exec(line);
      return qm ? { len: qm[1].length, cont: qm[1] } : { len: 0, cont: '' };
    }
    return { len: 0, cont: '' };
  }

  function blockKindOf(block) {
    if (/^H[1-6]$/.test(block.tagName)) return 'H';
    if (block.tagName === 'LI' || block.tagName === 'UL' || block.tagName === 'OL') return 'LI';
    if (block.tagName === 'BLOCKQUOTE') return 'BQ';
    return 'P';
  }

  function buildInlineMap(block, start, end) {
    var lines = sourceLines();
    if (start < 1 || end > lines.length) return null;
    var src = lines.slice(start - 1, end);
    var offsets = lineStartsOf(editor.value);
    var kind = blockKindOf(block);
    var entries = [], raws = [];
    for (var i = 0; i < src.length; i++) {
      var line = src[i];
      var abs = offsets[start - 1 + i];
      if (abs == null) return null;
      var pre = linePrefixOf(kind, line, /^H[1-6]$/.test(block.tagName));
      var content = line.slice(pre.len);
      var cut = content.length;
      if (/^H[1-6]$/.test(block.tagName)) {
        var h = /\s+#+\s*$/.exec(content);
        if (h) cut = h.index;
      }
      var idm = /\s+\^[A-Za-z0-9_-]+\s*$/.exec(content.slice(0, cut));
      if (idm) cut = idm.index;
      var body = content.slice(0, cut);
      var parsed = inlineParse(body, abs + pre.len);
      if (!parsed) return null;
      parsed.forEach(function (t) { if (t.raw) raws.push(t); });
      entries.push({ parsed: parsed, abs: abs, lineLen: line.length });
    }
    // Формулы/картинки/сноски: на время правки заменяем их отрисованные
    // узлы исходным текстом, чтобы каретка и карта работали по нему.
    var atoms = [];
    Array.prototype.forEach.call(block.querySelectorAll('.math, .katex, img, .footnote-ref'), function (n) {
      var host = n.parentElement && n.parentElement.closest ? n.parentElement.closest('.math, .katex') : null;
      if (host) return;
      atoms.push(n);
    });
    if (atoms.length) {
      if (atoms.length !== raws.length) return null;
      atoms.forEach(function (n, k) {
        n.parentNode.replaceChild(document.createTextNode(raws[k].text), n);
      });
    }
    var domLines = blockPlainLines(block);
    if (!domLines || domLines.length !== src.length) return null;
    var map = [], plain = '';
    for (var j = 0; j < entries.length; j++) {
      var visible = entries[j].parsed.map(function (t) { return t.text; }).join('');
      if (visible !== domLines[j]) return null;
      entries[j].parsed.forEach(function (t) {
        for (var k = 0; k < t.text.length; k++) { plain += t.text[k]; map.push(t.src + k); }
      });
      if (j < entries.length - 1) {
        plain += '\n';
        map.push(entries[j].abs + entries[j].lineLen);
      }
    }
    var lastAbs = offsets[end - 1];
    return { plain: plain, map: map, endSrc: lastAbs + src[src.length - 1].length };
  }

  // Смещение источника по карте блока. Оставлено для форматбара и ячеек
  // таблиц (у них своя карта); правка на месте теперь в CodeMirror и эти
  // функции не вызывает.
  function mapSrcAt(ie, idx) {
    if (idx < 0) return ie.map.length ? ie.map[0] : ie.endSrc;
    if (idx < ie.map.length) return ie.map[idx];
    return ie.endSrc;
  }

  // Конец диапазона: последний символ + 1, а не начало следующего токена —
  // иначе выделение текста ссылки захватывало бы «](адрес)».
  function mapSrcEnd(ie, idx) {
    if (idx <= 0) return mapSrcAt(ie, 0);
    return mapSrcAt(ie, idx - 1) + 1;
  }

  function pointToPlain(block, node, offset) {
    var before = 0, done = false, total = 0;
    if (/^(UL|OL)$/.test(block.tagName)) {
      var lis = [];
      for (var c = block.firstChild; c; c = c.nextSibling) if (c.nodeType === 1 && c.tagName === 'LI') lis.push(c);
      var target = null;
      for (var i = 0; i < lis.length; i++) {
        if (lis[i] === node || lis[i].contains(node)) { target = i; break; }
        before += liPlain(lis[i]).length + 1;
      }
      if (target == null) return before;
      return before + pointToPlain(lis[target], node, offset);
    }
    (function walk(n) {
      if (done) return;
      if (n.nodeType === 3) {
        if (n === node) { total += Math.min(offset, n.nodeValue.length); done = true; return; }
        total += n.nodeValue.length; return;
      }
      if (n.nodeType !== 1) return;
      if (textSkip(n)) return;
      if (n === node) {
        var kids = n.childNodes;
        for (var j = 0; j < offset && j < kids.length; j++) walk(kids[j]);
        done = true; return;
      }
      if (n.tagName === 'BR') { total += 1; return; }
      for (var k = n.firstChild; k; k = k.nextSibling) walk(k);
    })(block);
    return total;
  }

  function caretPlainIndex(ie) {
    var sel = window.getSelection && window.getSelection();
    if (!sel || !sel.anchorNode) return 0;
    return pointToPlain(ie.block, sel.anchorNode, sel.anchorOffset);
  }

  function setCaretAtPoint(x, y) {
    var r = null;
    if (document.caretRangeFromPoint) r = document.caretRangeFromPoint(x, y);
    else if (document.caretPositionFromPoint) {
      var p = document.caretPositionFromPoint(x, y);
      if (p) { r = document.createRange(); r.setStart(p.offsetNode, p.offset); r.collapse(true); }
    }
    if (!r) return;
    var sel = window.getSelection();
    sel.removeAllRanges(); sel.addRange(r);
  }

  function lineIndexAtPlain(ie, idx) {
    var n = 0;
    for (var i = 0; i < ie.plain.length; i++) {
      if (i === idx) return n;
      if (ie.plain[i] === '\n') n++;
    }
    return n;
  }

  function continuationPrefix(ie) {
    var idx = caretPlainIndex(ie);
    var li = lineIndexAtPlain(ie, idx);
    var lines = sourceLines().slice(ie.start - 1, ie.end);
    var line = lines[Math.min(li, lines.length - 1)] || '';
    if (/^H[1-6]$/.test(ie.block.tagName)) return '';
    return linePrefixOf(blockKindOf(ie.block), line, false).cont;
  }

  function inlineApplyDiff() {
    var ie = inlineEdit;
    if (!ie) return;
    var now = blockPlainLines(ie.block);
    if (!now) return;
    var text = now.join('\n');
    if (ie.skipOnce) {
      // Источник уже правили вручную (перевод строки) — только пересобрать
      // карту под новый текст.
      ie.skipOnce = false;
      var addedLines = text.split('\n').length - ie.plain.split('\n').length;
      ie.end += addedLines;
      if (ie.end < ie.start) ie.end = ie.start;
      if (ie.raw) { rebuildRawMap(); return; }
      var rb = buildInlineMap(ie.block, ie.start, ie.end);
      if (rb) {
        rb.block = ie.block; rb.start = ie.start; rb.end = ie.end;
        rb.snapshot = ie.snapshot; rb.raw = ie.raw;
        inlineEdit = rb;
      } else {
        ie.plain = text; ie.broken = true;
      }
      return;
    }
    if (text === ie.plain) return;
    var old = ie.plain, p = 0, s = 0;
    while (p < old.length && p < text.length && old[p] === text[p]) p++;
    while (s < old.length - p && s < text.length - p &&
      old[old.length - 1 - s] === text[text.length - 1 - s]) s++;
    var oldEnd = old.length - s, newEnd = text.length - s;
    if (ie.broken) {
      // Сопоставление уже разъехалось: не рискуем портить файл дальше.
      return;
    }
    var srcA = mapSrcAt(ie, p), srcB = oldEnd > p ? mapSrcEnd(ie, oldEnd) : srcA;
    if (srcB < srcA) srcB = srcA;
    var ins = text.slice(p, newEnd);
    var v = editor.value;
    editor.value = v.slice(0, srcA) + ins + v.slice(srcB);
    autoGrowEditor();
    // Вставка/удаление переводов строк меняет число строк блока — диапазон
    // data-line и конец карты должны уехать вместе с ним.
    var added = text.split('\n').length - old.split('\n').length;
    if (added) {
      ie.end += added;
      if (ie.end < ie.start) ie.end = ie.start;
    }
    if (ie.raw) { rebuildRawMap(); return; }
    var rebuilt = buildInlineMap(ie.block, ie.start, ie.end);
    if (rebuilt) {
      rebuilt.block = ie.block; rebuilt.start = ie.start; rebuilt.end = ie.end;
      rebuilt.snapshot = ie.snapshot; rebuilt.raw = ie.raw;
      inlineEdit = rebuilt;
    } else {
      ie.plain = text;
      ie.broken = true;
      inlineEdit = ie;
    }
  }

  function beginInlineEdit(block, ev) {
    if (!editor || !block || !isLiveEdit()) return;
    if (inlineEdit) {
      if (inlineEdit.block === block) return;
      // Другой блок. Фиксируем текущий и ждём перерисовку: новый редактор
      // нельзя открывать в DOM, который вот-вот заменят — он исчезнет вместе
      // со старым блоком, а сам старый блок останется пустым («текст пропал»).
      // После отрисовки берём нужный блок заново по номеру строки.
      reopenBlockAfter(commitInlineEdit(true), block, ev);
      return;
    }
    if (appendState) {
      // Так же с недописанным новым абзацем: сначала он должен попасть в
      // заметку и отрисоваться, иначе набранный текст исчезнет с экрана.
      reopenBlockAfter(commitAppend(), block, ev);
      return;
    }
    var r = (block.getAttribute('data-line') || '').split('-');
    if (r.length !== 2) return;
    var lines = sourceLines();
    var start = Math.max(1, Number(r[0]));
    var end = Math.min(lines.length, Math.max(start, Number(r[1])));
    if (start > lines.length) return;
    if (block.tagName === 'TABLE') return;
    var snapshot = editor.value;
    var originalHTML = block.innerHTML;
    var top = block.getBoundingClientRect().top;
    var text = lines.slice(start - 1, end).join('\n');

    // Правка на месте — редактор CodeMirror на строках блока (cm-vault.js).
    // Он работает с исходником: теги скрыты, кроме строки с кареткой; правка
    // байт-в-байт по построению. Если бандла нет (старый кэш) — остаётся
    // прежний сырой вид шрифтом чтения.
    // Двойной клик по ещё не редактируемому блоку: сразу в правку с кареткой
    // в месте клика (CodeMirror сам разберётся с точкой).
    block.classList.add('inline-edit');
    block.classList.add('inline-editing');
    block.setAttribute('role', 'textbox');
    block.setAttribute('aria-multiline', 'true');
    block.setAttribute('aria-label', 'текст заметки');
    // Запланированное автосохранение закрыло бы только что открытую правку
    // через секунду: save() фиксирует открытый блок. Пока блок правится,
    // таймер не нужен — текст уходит в файл по Ctrl+S, клику вне или фиксации.
    if (saveTimer) { clearTimeout(saveTimer); saveTimer = null; }
    var ie = {
      block: block, start: start, end: end, raw: false, cm: null, host: null,
      plain: text, map: null, endSrc: 0, snapshot: snapshot,
      originalHTML: originalHTML, top: top
    };
    if (window.VaultCM) {
      block.textContent = '';
      var host = el('div', { class: 'inline-cm' });
      block.appendChild(host);
      ie.host = host;
      ie.cm = window.VaultCM.create(host, text, {
        // Enter — перенос строки внутри блока; Ctrl/⌘+Enter — новый абзац
        // (режет блок по каретке, правую часть уводит в новый абзац);
        // Ctrl/⌘+S — сохранить и закрыть. Escape — отмена.
        onSave: function () { commitInlineEdit(true); },
        onEscape: function () { cancelInlineEdit(); },
        onChange: function (t) {
          var v = editor.value;
          var offsets = lineStartsOf(v);
          var from = offsets[start - 1];
          var to = offsets[end - 1] + lines[end - 1].length;
          var next = v.slice(0, from) + t + v.slice(to);
          if (next === v) return;
          editor.value = next;
          var added = t.split('\n').length - (end - start + 1);
          lines = sourceLines();
          end = start + t.split('\n').length - 1;
          if (added) {
            var mod = block.getAttribute('data-line').split('-');
            block.setAttribute('data-line', mod[0] + '-' + end);
            bumpLines(start, added);
          }
          // Пока блок правится, автосохранение не запускаем: иначе сервер
          // сохраняет текст прямо посреди набора и каретка/текст в поле
          // расходятся с файлом. Сохранение — по Ctrl+S или клику вне.
          if (saveTimer) { clearTimeout(saveTimer); saveTimer = null; }
          current.dirty = true;
        }
      });
      inlineEdit = ie;
      if (ev && ev.clientX != null) {
        try { caretAtClientPoint(ie, ev.clientX, ev.clientY); } catch (e1) { /* каретка в начале */ }
      }
      return;
    }
    ie.raw = true;
    block.classList.add('inline-raw');
    block.classList.toggle('inline-code', block.tagName === 'PRE');
    block.textContent = '';
    var rawEl = document.createElement('div');
    rawEl.setAttribute('data-raw', '1');
    rawEl.textContent = text;
    block.appendChild(rawEl);
    inlineEdit = ie;
    if (ev && ev.clientX != null) setCaretAtPoint(ev.clientX, ev.clientY);
    else {
      var rng = document.createRange();
      rng.selectNodeContents(block);
      rng.collapse(true);
      var sel = window.getSelection();
      sel.removeAllRanges(); sel.addRange(rng);
    }
    block.focus();
    if (ev && ev.clientX != null) setTimeout(function () { try { setCaretAtPoint(ev.clientX, ev.clientY); } catch (e2) { /* старые Safari */ } }, 0);
  }

  // Сдвиг data-line у блоков ниже правки: вставка/удаление строк в блоке
  // сдвигает диапазоны следующих блоков, иначе тап откроет не тот текст.
  function bumpLines(afterLine, added) {
    if (!added || !noteEl) return;
    $$('[data-line]', noteEl).forEach(function (b) {
      var r = (b.getAttribute('data-line') || '').split('-');
      if (r.length !== 2) return;
      var a = Number(r[0]), z = Number(r[1]);
      if (a <= afterLine) return;
      b.setAttribute('data-line', (a + added) + '-' + (z + added));
    });
  }

  // Куда попал тап: точка → строка/столбец в CodeMirror (через posAtCoords).
  // После перерисовки точка клика может оказаться уже вне редактора — тогда
  // просто фокусируем его, иначе блок откроется без каретки и клавиатуры.
  function caretAtClientPoint(ie, x, y) {
    var pos = null;
    try { pos = ie.cm.view.posAtCoords({ x: x, y: y }); } catch (e) { pos = null; }
    if (pos != null) ie.cm.view.dispatch({ selection: { anchor: pos } });
    ie.cm.focus();
  }

  function rebuildRawMap() {
    var ie = inlineEdit;
    if (!ie) return;
    var lines = sourceLines();
    var src = lines.slice(ie.start - 1, ie.end).join('\n');
    var offsets = lineStartsOf(editor.value);
    var base = offsets[ie.start - 1];
    var map = [];
    for (var i = 0; i < src.length; i++) map.push(base + i);
    ie.plain = src;
    ie.map = map;
    ie.endSrc = base + src.length;
  }

  function onInlineKeydown(e) {
    var ie = inlineEdit;
    if (!ie) return;
    if (e.isComposing) return;
    // Открытая палитра забирает клавиши сама (Enter выбирает кружок).
    if (hlPalette) return;
    if (e.key === 'Escape') {
      e.preventDefault(); e.stopPropagation();
      cancelInlineEdit();
      return;
    }
    if (e.key === 'Enter') {
      var physical = !!(window.matchMedia && window.matchMedia('(any-pointer: fine)').matches);
      // С точным указателем Enter сохраняет, Ctrl/⌘+Enter — перенос. На
      // тач-экране Enter всегда перенос, сохранение — потерей фокуса.
      if (physical && !(e.metaKey || e.ctrlKey)) {
        e.preventDefault(); e.stopPropagation();
        commitInlineEdit(true);
        return;
      }
      e.preventDefault();
      if (ie.raw) { document.execCommand('insertText', false, '\n'); return; }
      inlineNewline(continuationPrefix(ie));
      return;
    }
    if ((e.metaKey || e.ctrlKey) && (e.key === 's' || e.key === 'S')) {
      e.preventDefault(); e.stopPropagation();
      commitInlineEdit(true);
    }
  }

  // Один перевод строки: вставляем <br> и префикс сами, иначе Chrome в
  // plaintext-only добавляет лишние узлы, и в файл уходит два перевода.
  // Правку вносим в #editor.value сразу и просим обработчик input только
  // пересобрать карту — иначе на границе строк diff путает вставку «до» и
  // «после» перевода строки.
  function inlineNewline(prefix) {
    var ie = inlineEdit;
    if (!ie) return;
    var sel = window.getSelection && window.getSelection();
    if (!sel || !sel.rangeCount) return;
    var selRange = inlineSelectionSource();
    var srcA, srcB;
    if (selRange) { srcA = selRange.srcA; srcB = selRange.srcB; }
    else { srcA = mapSrcAt(ie, caretPlainIndex(ie)); srcB = srcA; }
    var v = editor.value;
    editor.value = v.slice(0, srcA) + '\n' + (prefix || '') + v.slice(srcB);

    var range = sel.getRangeAt(0);
    range.deleteContents();
    var br = document.createElement('br');
    range.insertNode(br);
    var after = br;
    if (prefix) {
      var t = document.createTextNode(prefix);
      br.parentNode.insertBefore(t, br.nextSibling);
      after = t;
    }
    range.setStartAfter(after);
    range.collapse(true);
    sel.removeAllRanges();
    sel.addRange(range);
    ie.skipOnce = true;
    inlineApplyDiff();
  }

  function commitInlineEdit(saveNow, noRender) {
    var ie = inlineEdit;
    if (!ie) return Promise.resolve();
    inlineEdit = null;
    var line = ie.start;
    if (ie.cm) {
      try { ie.cm.destroy(); } catch (e) { /* уже удалён */ }
      ie.cm = null;
      // CodeMirror убрал из блока своё содержимое. До перерисовки показываем
      // актуальный исходник блока: пустой блок выглядел как «текст пропал», а
      // при noRender её может не быть вовсе.
      ie.block.textContent = blockSourceText(ie);
    } else {
      ie.block.removeEventListener('input', inlineApplyDiff);
      ie.block.removeEventListener('keydown', onInlineKeydown);
      ie.block.removeAttribute('contenteditable');
    }
    ie.block.removeAttribute('role');
    ie.block.removeAttribute('aria-multiline');
    ie.block.classList.remove('inline-edit', 'inline-raw', 'inline-code', 'inline-editing');
    markDirty();
    var done = saveNow ? save(true) : Promise.resolve();
    if (noRender) return done;
    // После сохранения приходит новый mod и, главное, новая отрисовка:
    // без неё в блоке остаётся пустота, и следующий тап попадает в никуда.
    return done.then(function () {
      if (!isLiveEdit()) return;
      // Пока шло сохранение, могли открыть другую правку — её DOM не трогаем.
      if (inlineEdit) return;
      return renderLive().then(function () {
        // Восстанавливаем прокрутку по строке (блок заново создан).
        var b = blockForLine(line);
        if (b && ie.top != null) {
          var d = b.getBoundingClientRect().top - ie.top;
          var m = $('main');
          if (m && m.scrollHeight > m.clientHeight + 1) m.scrollTop = Math.max(0, m.scrollTop + d);
          else window.scrollTo(0, Math.max(0, (window.scrollY || 0) + d));
        }
      });
    });
  }

  function cancelInlineEdit() {
    var ie = inlineEdit;
    if (!ie) return;
    inlineEdit = null;
    editor.value = ie.snapshot;
    if (ie.cm) {
      try { ie.cm.destroy(); } catch (e) { /* уже удалён */ }
      ie.cm = null;
    } else {
      ie.block.removeAttribute('contenteditable');
    }
    ie.block.removeAttribute('role');
    ie.block.removeAttribute('aria-multiline');
    ie.block.classList.remove('inline-edit', 'inline-raw', 'inline-code', 'inline-editing');
    ie.block.innerHTML = ie.originalHTML;
    var blk = ie.block;
    var m = (blk.getAttribute('data-line') || '').split('-');
    if (m.length === 2) {
      var delta = Number(m[1]) - Number(m[0]) + 1 - (ie.end - ie.start + 1);
      if (delta) bumpLines(Number(m[0]) - 1, delta);
    }
    if (isLiveEdit()) renderLive().then(function () { keepBlockTop(ie.start, ie.top); });
  }

  // ---------- таблицы: правка по ячейкам ----------
  //
  // Таблица остаётся отрисованной; редактируется только выбранная ячейка.
  // Исходник ячейки ищется по номеру строки/столбца в таблице, правка уходит
  // в #editor.value точечно, `|` в тексте сохраняется как `\|`.
  var cellEdit = null;

  function tableCells(table) {
    var rows = [];
    Array.prototype.forEach.call(table.querySelectorAll('tr'), function (tr) {
      var cells = [];
      Array.prototype.forEach.call(tr.children, function (c) {
        if (c.tagName === 'TH' || c.tagName === 'TD') cells.push(c);
      });
      if (cells.length) rows.push(cells);
    });
    return rows;
  }

  function cellPos(table, td) {
    var rows = tableCells(table);
    for (var r = 0; r < rows.length; r++) {
      var c = rows[r].indexOf(td);
      if (c >= 0) return { row: r, col: c, rows: rows };
    }
    return null;
  }

  function tableLineNo(table, row) {
    var r = (table.getAttribute('data-line') || '').split('-');
    if (r.length !== 2) return 0;
    var start = Number(r[0]);
    return row === 0 ? start : start + 1 + row;
  }

  // Ячейки строки исходника с абсолютными смещениями; пробелы по краям не
  // входят в текст ячейки.
  function splitCells(line, abs) {
    var a = 0, b = line.length;
    if (line.charAt(0) === '|') a = 1;
    if (b > a && line.charAt(b - 1) === '|') b--;
    var out = [], buf = '', start = a, i = a;
    function push(s0, s1) {
      var leading = 0;
      while (leading < buf.length && buf.charAt(leading) === ' ') leading++;
      var trailing = 0;
      while (trailing < buf.length - leading && buf.charAt(buf.length - 1 - trailing) === ' ') trailing++;
      var text = buf.slice(leading, buf.length - trailing);
      out.push({ text: text, src: abs + s0 + leading, fullStart: abs + s0, fullEnd: abs + s1 });
    }
    for (; i < b; i++) {
      if (line.charAt(i) === '\\' && i + 1 < b) { buf += line.charAt(i) + line.charAt(i + 1); i++; continue; }
      if (line.charAt(i) === '|') { push(start, i); buf = ''; start = i + 1; continue; }
      buf += line.charAt(i);
    }
    push(start, b);
    return out;
  }

  function buildCellMap(td, table, row, col) {
    var lineNo = tableLineNo(table, row);
    if (!lineNo) return null;
    var lines = sourceLines();
    if (lineNo > lines.length) return null;
    var line = lines[lineNo - 1];
    var abs = lineStartsOf(editor.value)[lineNo - 1];
    var parts = splitCells(line, abs);
    if (!parts[col]) return null;
    var cell = parts[col];
    var dom = textWithBreaks(td);
    var parsed = inlineParse(cell.text, cell.src);
    if (!parsed) return null;
    var visible = parsed.map(function (t) { return t.text; }).join('');
    if (visible !== dom) return null;
    var map = [];
    parsed.forEach(function (t) {
      for (var k = 0; k < t.text.length; k++) map.push(t.src + k);
    });
    return { plain: visible, map: map, endSrc: cell.src + cell.text.length, srcStart: cell.src };
  }

  function cellRawMap(td, table, row, col) {
    var lineNo = tableLineNo(table, row);
    if (!lineNo) return null;
    var lines = sourceLines();
    var line = lines[lineNo - 1];
    var abs = lineStartsOf(editor.value)[lineNo - 1];
    var parts = splitCells(line, abs);
    if (!parts[col]) return null;
    var cell = parts[col];
    var map = [];
    for (var i = 0; i < cell.text.length; i++) map.push(cell.src + i);
    return { plain: cell.text, map: map, endSrc: cell.src + cell.text.length, srcStart: cell.src };
  }

  function beginCellEdit(td, table, ev) {
    if (!editor || !td) return;
    if (inlineEdit) {
      // Открыта правка блока: фиксируем её и ждём перерисовку. td/table после
      // неё новые, поэтому ячейку ищем заново по строке таблицы и номеру
      // строки/столбца.
      reopenCellAfter(commitInlineEdit(true), table, td, ev);
      return;
    }
    if (appendState) {
      // Недописанный новый абзац: сначала сохраняем и отрисовываем его.
      reopenCellAfter(commitAppend(), table, td, ev);
      return;
    }
    if (cellEdit && cellEdit.td !== td) commitCell(false);
    var pos = cellPos(table, td);
    if (!pos) return;
    var map = buildCellMap(td, table, pos.row, pos.col);
    var raw = !map;
    if (raw) map = cellRawMap(td, table, pos.row, pos.col);
    if (!map) return;
    var snapshot = editor.value;
    var html = td.innerHTML;
    td.classList.add('cell-edit');
    td.setAttribute('role', 'textbox');
    td.setAttribute('aria-label', 'ячейка таблицы');
    try { td.contentEditable = 'plaintext-only'; } catch (e) { td.contentEditable = 'true'; }
    if (raw) { td.classList.add('cell-raw'); td.textContent = map.plain; }
    cellEdit = {
      td: td, table: table, row: pos.row, col: pos.col, raw: raw,
      plain: map.plain, map: map.map, endSrc: map.endSrc,
      snapshot: snapshot, html: html, broken: false
    };
    td.addEventListener('input', cellApplyDiff);
    td.addEventListener('keydown', onCellKeydown);
    td.addEventListener('blur', function () {
      setTimeout(function () {
        if (!cellEdit || cellEdit.td !== td) return;
        if (document.activeElement === td) return;
        commitCell(false);
      }, 0);
    });
    td.focus();
    if (ev && ev.clientX != null) setTimeout(function () { try { setCaretAtPoint(ev.clientX, ev.clientY); } catch (e2) { /* старые Safari */ } }, 0);
    else {
      try {
        var r = document.createRange();
        r.selectNodeContents(td);
        r.collapse(false);
        var sel = window.getSelection();
        sel.removeAllRanges(); sel.addRange(r);
      } catch (e3) { /* старые Safari */ }
    }
    showTableTools(table);
  }

  function cellApplyDiff() {
    var ie = cellEdit;
    if (!ie || ie.broken) return;
    var text = textWithBreaks(ie.td);
    if (text === ie.plain) return;
    var old = ie.plain, p = 0, s = 0;
    while (p < old.length && p < text.length && old.charAt(p) === text.charAt(p)) p++;
    while (s < old.length - p && s < text.length - p &&
      old.charAt(old.length - 1 - s) === text.charAt(text.length - 1 - s)) s++;
    var oldEnd = old.length - s, newEnd = text.length - s;
    var srcA = mapSrcAt(ie, p);
    var srcB = oldEnd > p ? (ie.map[oldEnd - 1] + 1) : srcA;
    var ins = text.slice(p, newEnd);
    if (!ie.raw) ins = ins.replace(/\|/g, '\\|');
    var v = editor.value;
    editor.value = v.slice(0, srcA) + ins + v.slice(srcB);
    var rebuilt = ie.raw ? cellRawMap(ie.td, ie.table, ie.row, ie.col) : buildCellMap(ie.td, ie.table, ie.row, ie.col);
    if (rebuilt) {
      ie.plain = rebuilt.plain; ie.map = rebuilt.map; ie.endSrc = rebuilt.endSrc; ie.broken = false;
    } else {
      ie.plain = text; ie.broken = true;
    }
  }

  function onCellKeydown(e) {
    var ie = cellEdit;
    if (!ie || e.target !== ie.td) return;
    if (e.isComposing) return;
    if (e.key === 'Escape') {
      e.preventDefault(); e.stopPropagation();
      cancelCell();
      return;
    }
    if (e.key === 'Enter') {
      e.preventDefault(); e.stopPropagation();
      commitCell(true);
      return;
    }
    if (e.key === 'Tab') {
      e.preventDefault(); e.stopPropagation();
      var dir = e.shiftKey ? -1 : 1;
      var cells = [];
      tableCells(ie.table).forEach(function (row) { row.forEach(function (c) { cells.push(c); }); });
      var idx = cells.indexOf(ie.td), target = cells[idx + dir];
      var table = ie.table, row = ie.row;
      commitCell(false);
      if (target) { beginCellEdit(target, table); return; }
      if (dir > 0) addTableRow(table);
      else if (row > 0) beginCellEdit(cells[idx - 1], table);
      return;
    }
    if ((e.metaKey || e.ctrlKey) && (e.key === 's' || e.key === 'S')) {
      e.preventDefault(); e.stopPropagation();
      commitCell(true);
    }
  }

  function cellDetach() {
    var ie = cellEdit;
    if (!ie) return null;
    cellEdit = null;
    ie.td.removeEventListener('input', cellApplyDiff);
    ie.td.removeEventListener('keydown', onCellKeydown);
    ie.td.removeAttribute('contenteditable');
    ie.td.removeAttribute('role');
    ie.td.classList.remove('cell-edit', 'cell-raw');
    hideTableTools();
    return ie;
  }

  function commitCell(saveNow) {
    var ie = cellDetach();
    if (!ie) return;
    var changed = editor.value !== ie.snapshot;
    if (changed) markDirty();
    // Не затираем правку блока, которую могли открыть, пока ячейка теряла фокус.
    if (ie.raw && isLiveEdit() && !inlineEdit) renderLive();
    if (saveNow && changed) save(true);
  }

  function cancelCell() {
    var ie = cellDetach();
    if (!ie) return;
    editor.value = ie.snapshot;
    ie.td.innerHTML = ie.html;
  }

  // Панель под таблицей: строки/столбцы текущей ячейки.
  function showTableTools(table) {
    hideTableTools();
    var box = el('div', { class: 'table-tools', role: 'group', 'aria-label': 'таблица' });
    function b(label, title, run) {
      var btn = el('button', { type: 'button', class: 'btn sm', text: label, title: title, 'aria-label': title });
      btn.addEventListener('mousedown', function (e) { e.preventDefault(); });
      btn.addEventListener('click', function (e) { e.preventDefault(); run(); });
      box.appendChild(btn);
    }
    b('+ строка', 'добавить строку', function () { tableOp('row+'); });
    b('+ столбец', 'добавить столбец', function () { tableOp('col+'); });
    b('− строка', 'удалить строку', function () { tableOp('row-'); });
    b('− столбец', 'удалить столбец', function () { tableOp('col-'); });
    table.parentNode.insertBefore(box, table.nextSibling);
    box.setAttribute('data-table-start', (table.getAttribute('data-line') || '').split('-')[0]);
  }

  function hideTableTools() {
    var old = document.querySelector('.table-tools');
    if (old && old.parentNode) old.parentNode.removeChild(old);
  }

  function tableOp(kind) {
    var ie = cellEdit;
    if (!ie) return;
    var table = ie.table, row = ie.row, col = ie.col;
    var range = (table.getAttribute('data-line') || '').split('-');
    if (range.length !== 2) return;
    var start = Number(range[0]), end = Number(range[2 - 1]);
    var lines = sourceLines();
    var lo = start - 1, hi = end;
    var rowLine = tableLineNo(table, row) - 1;
    var cols = tableCells(table)[0] ? tableCells(table)[0].length : 0;

    function rebuildRowCells(line, fn) {
      var parts = splitCells(line, 0).map(function (c) { return c.text; });
      parts = fn(parts);
      return '| ' + parts.join(' | ') + ' |';
    }

    if (kind === 'row+' || kind === 'row-') {
      if (kind === 'row-' && row === 0) { toast('Строку заголовка не удалить', 'err'); return; }
      if (kind === 'row+') {
        lines.splice(hi, 0, '|' + new Array(cols + 1).join('  |'));
      } else {
        lines.splice(rowLine, 1);
      }
    } else if (kind === 'col+' || kind === 'col-') {
      if (kind === 'col-' && cols <= 1) { toast('Последний столбец не удалить', 'err'); return; }
      for (var i = lo; i < hi; i++) {
        if (kind === 'col+') {
          lines[i] = lines[i] + (i === lo + 1 ? '---|' : '  |');
        } else {
          lines[i] = rebuildRowCells(lines[i], function (parts) {
            parts.splice(col, 1);
            return parts;
          });
        }
      }
    }
    editor.value = lines.join('\n');
    markDirty();
    hideTableTools();
    cellDetach();
    save(true).then(function () {
      if (!isLiveEdit()) return;
      renderLive().then(function () {
        var t = null;
        Array.prototype.forEach.call(noteEl.querySelectorAll('table'), function (x) {
          if (Number((x.getAttribute('data-line') || '0-0').split('-')[0]) === start) t = x;
        });
        if (!t) return;
        var rows = tableCells(t);
        var r = kind === 'row+' ? rows.length - 1 : Math.min(row, rows.length - 1);
        if (kind === 'row-' || kind === 'col-') r = Math.min(row, rows.length - 1);
        if (kind === 'col+' && r === 0) r = 0;
        var c = kind === 'col+' ? Math.min(col, rows[r] ? rows[r].length - 1 : 0) : Math.min(col, rows[r] ? rows[r].length - 1 : 0);
        if (rows[r] && rows[r][c]) beginCellEdit(rows[r][c], t);
      });
    });
  }

  function addTableRow(table) {
    if (cellEdit) commitCell(false);
    var range = (table.getAttribute('data-line') || '').split('-');
    if (range.length !== 2) return;
    var start = Number(range[0]), end = Number(range[1]);
    var cols = tableCells(table)[0] ? tableCells(table)[0].length : 1;
    var lines = sourceLines();
    lines.splice(end, 0, '|' + new Array(cols + 1).join('  |'));
    editor.value = lines.join('\n');
    markDirty();
    save(true).then(function () {
      if (!isLiveEdit()) return;
      renderLive().then(function () {
        var t = null;
        Array.prototype.forEach.call(noteEl.querySelectorAll('table'), function (x) {
          if (Number((x.getAttribute('data-line') || '0-0').split('-')[0]) === start) t = x;
        });
        if (!t) return;
        var rows = tableCells(t);
        if (rows.length && rows[rows.length - 1][0]) beginCellEdit(rows[rows.length - 1][0], t);
      });
    });
  }

  // примерно там, куда тапнули (по вертикальной доле блока).
  function beginLiveEdit(block, ev) {
    if (!editor || !block) return;
    if (liveState.ta) {
      // Уже что-то правим: сначала фиксируем, потом откроем следующий блок.
      liveState.pending = Number((block.getAttribute('data-line') || '0-0').split('-')[0]);
      finishLiveEdit();
      return;
    }
    if (liveState.committing) {
      // Перерисовка после фиксации: откроем этот блок, когда приедет новый DOM.
      liveState.pending = Number((block.getAttribute('data-line') || '0-0').split('-')[0]);
      return;
    }
    var r = (block.getAttribute('data-line') || '').split('-');
    if (r.length !== 2) return;
    var lines = sourceLines();
    var start = Math.max(1, Number(r[0]));
    var end = Math.min(lines.length, Math.max(start, Number(r[1])));
    if (start > lines.length) return;
    var rect = block.getBoundingClientRect();
    var ta = document.createElement('textarea');
    ta.className = 'live-edit';
    ta.spellcheck = false;
    ta.setAttribute('autocapitalize', 'off');
    ta.setAttribute('autocorrect', 'off');
    ta.setAttribute('aria-label', 'markdown блока');
    ta.value = lines.slice(start - 1, end).join('\n');
    ta.style.minHeight = Math.max(26, Math.round(rect.height)) + 'px';
    block.style.display = 'none';
    block.parentNode.insertBefore(ta, block.nextSibling);
    liveState.ta = ta;
    liveState.block = block;
    liveState.start = start;
    liveState.end = end;
    liveState.append = false;
    liveState.cancel = false;
    // Каретка: доля высоты блока → строка исходника.
    var k = 0;
    if (ev && ev.clientY && rect.height > 0) {
      var frac = (ev.clientY - rect.top) / rect.height;
      k = Math.max(0, Math.min(end - start, Math.floor(frac * (end - start + 1))));
    }
    var sel = 0, ls = ta.value.split('\n');
    for (var i = 0; i < k && i < ls.length; i++) sel += ls[i].length + 1;
    autoGrowLive(ta);
    ta.focus();
    try { ta.setSelectionRange(sel, sel); } catch (e) { /* старые Safari */ }
    scrollPageBelowBar(ta);
    ta.addEventListener('input', function () { autoGrowLive(ta); });
    ta.addEventListener('blur', function () { if (!liveState.cancel) finishLiveEdit(); });
    ta.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { e.preventDefault(); liveState.cancel = true; cancelLiveEdit(); }
      else if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) { e.preventDefault(); ta.blur(); }
    });
  }

  // Новый абзац в конце заметки (тап по пустому месту под текстом).
  // Никакого поля: пустой отрендеренный абзац с кареткой; текст появляется
  // в файле только при фиксации, пустой абзац не сохраняется.
  var appendState = null;

  function beginAppend(ev) {
    if (!editor) return;
    if (inlineEdit) {
      // Открыта правка блока: фиксируем её и ждём перерисовку, иначе новый
      // абзац добавят в DOM, который заменят вместе с редактором.
      var at = ev && ev.clientX != null ? { clientX: ev.clientX, clientY: ev.clientY } : null;
      commitInlineEdit(true).then(function () {
        if (inlineEdit || appendState) return;
        beginAppend(at);
      });
      return;
    }
    if (appendState) {
      // Новый абзац уже открыт: сначала сохраняем его и ждём отрисовку, иначе
      // набранный текст исчезнет с экрана до следующей перерисовки.
      var at2 = ev && ev.clientX != null ? { clientX: ev.clientX, clientY: ev.clientY } : null;
      commitAppend().then(function () {
        if (inlineEdit || appendState) return;
        beginAppend(at2);
      });
      return;
    }
    var p = document.createElement('p');
    p.className = 'inline-edit inline-append';
    p.setAttribute('role', 'textbox');
    p.setAttribute('aria-multiline', 'true');
    p.setAttribute('aria-label', 'новый абзац');
    try { p.contentEditable = 'plaintext-only'; } catch (e) { p.contentEditable = 'true'; }
    noteEl.appendChild(p);
    appendState = { block: p, top: 0 };
    p.addEventListener('input', function () { /* текст читаем при фиксации */ });
    p.addEventListener('keydown', onAppendKeydown);
    p.addEventListener('blur', function () {
      setTimeout(function () {
        if (!appendState || appendState.block !== p) return;
        if (document.activeElement === p) return;
        commitAppend();
      }, 0);
    });
    p.focus();
    try {
      var r = document.createRange();
      r.selectNodeContents(p);
      r.collapse(true);
      var sel = window.getSelection();
      sel.removeAllRanges(); sel.addRange(r);
    } catch (e) { /* старые Safari */ }
    scrollPageBelowBar(p);
    if (ev && ev.preventDefault) ev.preventDefault();
  }

  function onAppendKeydown(e) {
    if (!appendState || e.target !== appendState.block) return;
    if (e.isComposing) return;
    if (e.key === 'Escape') {
      e.preventDefault(); e.stopPropagation();
      cancelAppend();
      return;
    }
    if (e.key === 'Enter') {
      var physical = !!(window.matchMedia && window.matchMedia('(any-pointer: fine)').matches);
      if (physical && !(e.metaKey || e.ctrlKey)) {
        e.preventDefault(); e.stopPropagation();
        commitAppend();
        return;
      }
      e.preventDefault();
      // Перенос внутри нового абзаца.
      var sel = window.getSelection();
      if (sel && sel.rangeCount) {
        var range = sel.getRangeAt(0);
        range.deleteContents();
        var br = document.createElement('br');
        range.insertNode(br);
        range.setStartAfter(br);
        range.collapse(true);
        sel.removeAllRanges();
        sel.addRange(range);
      }
      return;
    }
    if ((e.metaKey || e.ctrlKey) && (e.key === 's' || e.key === 'S')) {
      e.preventDefault(); e.stopPropagation();
      commitAppend();
    }
  }

  function appendText() {
    if (!appendState) return '';
    return textWithBreaks(appendState.block).replace(/\r\n?/g, '\n');
  }

  function commitAppend(noRender) {
    if (!appendState) return Promise.resolve();
    var st = appendState;
    var text = appendText();
    var p = st.block;
    appendState = null;
    if (p && p.parentNode) p.parentNode.removeChild(p);
    text = text.replace(/^\s+|\s+$/g, '');
    if (!text) return Promise.resolve();
    var base = editor.value.replace(/\n+$/, '');
    editor.value = (base ? base + '\n\n' : '') + text + '\n';
    markDirty();
    return save(true).then(function () {
      // Не затираем только что открытую правку блока или ячейки: их узлы
      // живут в том же DOM, который заменила бы перерисовка.
      if (!noRender && isLiveEdit() && !inlineEdit && !cellEdit && !appendState) {
        return renderLive();
      }
    });
  }

  function cancelAppend() {
    if (!appendState) return;
    var p = appendState.block;
    appendState = null;
    if (p && p.parentNode) p.parentNode.removeChild(p);
  }

  document.addEventListener('pointerdown', function (e) {
    if (!appendState) return;
    var t = e.target;
    if (!t || !t.closest) { commitAppend(); return; }
    if (t.closest('.inline-append')) return;
    // В статье фиксацию и перерисовку делает onLiveClick: блок, ссылка,
    // ячейка и пустое место внизу сами сохранят абзац и дождутся нового DOM,
    // иначе набранный текст исчезнет с экрана до следующей отрисовки.
    // Исключение — кнопки/чекбоксы (у них своя логика) и ссылка с Ctrl/⌘
    // (уводит со страницы): их фиксируем сразу.
    if (noteEl && noteEl.contains(t) && !t.closest('button, input, label, .blocklink')) {
      var link = t.closest('a[href]');
      if (!link || !(e.metaKey || e.ctrlKey)) return;
    }
    commitAppend();
  }, true);

  function cancelLiveEdit() {
    var done = closeLiveEditor(true);
    if (done.block) scrollPageBelowBar(done.block);
  }

  // Двойной клик/тап по блоку — открыть правку сразу со второй попытки.
  // Обработчик висит на статье: CodeMirror кладёт свой обработчик на свой
  // контент, и нам нужно поймать событие до входа в редактор.
  // vault.js подключается и на страницах без заметки (список файлов), там
  // #read нет — без проверки весь остальной init падал бы с исключением.
  if (noteEl) noteEl.addEventListener('dblclick', function (e) {
    // Правка идёт целым документом: двойной клик по тексту ничего не открывает.
    void e;
    return;
    var b = e.target && e.target.closest ? e.target.closest('[data-line]') : null;
    if (!b || b.tagName === 'TABLE') return;
    if (b.querySelector('.cm-editor')) return;   // уже в правке
    e.preventDefault();
    beginInlineEdit(b, { clientX: e.clientX, clientY: e.clientY, preventDefault: function () {} });
  });

  // Тап по блоку в живой правке. Ссылки, чекбоксы и кнопки не перехватываем —
  // они должны работать как в чтении.
  function onLiveClick(e) {
    // Правка теперь — один редактор на всю заметку; тап по отрендеренному
    // тексту правку блока не открывает.
    void e;
  }

  function onLiveClickLegacy(e) {
    if (!isLiveEdit() || !noteEl) return;
    var t = e.target;
    if (!t || !t.closest) return;
    if (t.closest('textarea.live-edit')) return;   // клик внутри правки блока
    // Ссылка в правке: обычный тап ставит каретку в её текст, Ctrl/⌘+клик
    // (и долгий тап на телефоне) идут по адресу.
    var link = t.closest('a[href]');
    if (link) {
      if (e.metaKey || e.ctrlKey) return;
      var lb = link.closest('[data-line]');
      if (!lb) return;
      e.preventDefault();
      beginInlineEdit(lb, e);
      return;
    }
    if (t.closest('button, input, label, .blocklink')) return;
    // Таблица: правится только ячейка, остальная таблица остаётся как в чтении.
    var cell = t.closest('td,th');
    var tbl = cell && cell.closest ? cell.closest('table[data-line]') : null;
    if (tbl) {
      e.preventDefault();
      beginCellEdit(cell, tbl, e);
      return;
    }
    var sel = '';
    try { sel = String(window.getSelection ? window.getSelection() : ''); } catch (err) { /* старые Safari */ }
    var block = t.closest('[data-line]');
    if (block) {
      // Клик внутри уже редактируемого блока — просто ставит каретку.
      if (inlineEdit && inlineEdit.block === block) return;
      if (sel) return;                 // выделяли текст — не открываем правку
      // Другой блок: beginInlineEdit сам зафиксирует текущую правку и после
      // перерисовки откроет этот блок. Здесь заранее не фиксируем — иначе в
      // старом блоке останется пустота до следующей отрисовки.
      beginInlineEdit(block, e);
      return;
    }
    // Пустое место ниже последнего видимого блока — новый абзац в конец.
    var all = $$('[data-line]', noteEl).filter(function (b) {
      return b.getBoundingClientRect().height > 0;
    });
    var last = all[all.length - 1];
    if (!last || e.clientY > last.getBoundingClientRect().bottom) beginAppend(e);
  }

  // Клик вне правки: сохранить блок и уйти в чтение. Правка на месте или
  // новый абзац открыты, а тап пришёлся мимо их редактора. Нажатия на
  // кнопки/меню не считаем «вне» — у них своя логика. Клик по блоку статьи
  // тоже не «вне»: там onLiveClick сам закроет текущую правку и откроет
  // нужный блок, без ухода в чтение.
  function onOutsideClick(e) {
    if (!isLiveEdit()) return;
    if (!inlineEdit && !appendState) return;
    var t = e.target;
    if (!t || !t.closest) return;
    // Пока правка открыта, режим не меняем ни при каком тапе — кроме
    // осознанных кнопок. Иначе на iOS тап по тексту (событие приходит с
    // другой целью, чем click, или без него) уводит в чтение и закрывает
    // только что открытую правку. Закрыть можно кнопкой режима, сохранением
    // по Ctrl+S или Escape.
    if (t.closest('button, a, input, label, .blocklink, .dlgwrap, .ctxmenu, .outline, .fmtbar, #mode-btn, #save-btn, #read, .markdown, .inline-cm, .inline-append')) return;
    if (inlineEdit) commitInlineEdit(true);
    if (appendState) commitAppend();
  }

  function finishLiveEdit() {
    var ta = liveState.ta;
    if (!ta || liveState.committing) return;
    var val = ta.value.replace(/\r\n?/g, '\n');
    var start = liveState.start, end = liveState.end, append = liveState.append;
    var pending = liveState.pending;
    liveState.pending = 0;
    var changed = false;
    if (append) {
      if (val.trim() === '') { cancelLiveEdit(); return; }
      var base = editor.value.replace(/\s*$/, '');
      var add = val.replace(/\s*$/, '');
      start = base ? base.split('\n').length + 2 : 1;
      editor.value = (base ? base + '\n\n' : '') + add + '\n';
      changed = true;
    } else {
      var lines = sourceLines();
      var next = lines.slice(0, start - 1).concat(val.split('\n'), lines.slice(end));
      var joined = next.join('\n');
      changed = joined !== editor.value;
      editor.value = joined;
    }
    var taTop = ta.getBoundingClientRect().top;
    closeLiveEditor(false);
    if (changed) markDirty();
    // Пока идёт перерисовка, тапы по новым блокам не должны открывать правку
    // на старом DOM: они лишь ставят pending выше (pointerdown capture).
    liveState.committing = true;
    (isLiveEdit() ? renderLive() : renderRead()).then(function () {
      liveState.committing = false;
      if (pending) {
        var b = blockForLine(pending);
        if (b) beginLiveEdit(b, null);
      } else {
        // Не прыгаем к блоку, а держим его на том же месте экрана: правка
        // блока не должна «дёргать» страницу.
        keepBlockTop(start, taTop);
      }
    }).catch(function () { liveState.committing = false; });
  }

  function keepBlockTop(line, oldTop) {
    var b = blockForLine(line);
    if (!b) return;
    var m = $('main');
    var d = b.getBoundingClientRect().top - oldTop;
    if (m && m.scrollHeight > m.clientHeight + 1) m.scrollTop = Math.max(0, m.scrollTop + d);
    else window.scrollTo(0, Math.max(0, (window.scrollY || 0) + d));
    b.classList.add('flash');
    setTimeout(function () { b.classList.remove('flash'); }, 1200);
  }

  // Якоря: #^block-id, #slug (заголовок), #L<строка> (поиск).
  function applyAnchor(hash) {
    if (!hash || !noteEl) return false;
    var h = hash.charAt(0) === '#' ? hash.slice(1) : hash;
    try { h = decodeURIComponent(h); } catch (e) { /* как есть */ }
    var target = null;
    if (h.indexOf('^') === 0) {
      var esc = h.replace(/"/g, '\\"');
      target = noteEl.querySelector('[data-block="' + esc + '"]') ||
               noteEl.querySelector('[data-anchor="' + esc + '"]');
    } else if (/^L\d+$/.test(h)) {
      var line = Number(h.slice(1));
      target = $$('[data-line]', noteEl).filter(function (b) {
        var r = (b.getAttribute('data-line') || '').split('-');
        return r.length === 2 && line >= Number(r[0]) && line <= Number(r[1]);
      })[0];
    } else target = document.getElementById(h);
    if (!target) return false;
    if (isSourceEdit()) {
      var ln = lineOf(target);
      if (ln) { revealEditorLine(ln); return true; }
    }
    flash(target);
    return true;
  }

  function loadNote(path, opts) {
    opts = opts || {};
    if (!shell) { location.href = noteURL(path) + (opts.hash || '') + (opts.edit ? '?edit=1' : ''); return; }
    if (inlineEdit) commitInlineEdit(true, true);
    if (current.dirty && current.rev > 0 && !opts.force) {
      if (!window.confirm('В заметке есть несохранённые изменения. Перейти и потерять их?')) return;
      backupLocal(editor ? editor.value : '');
      current.dirty = false;
    }
    if (current.abort) current.abort.abort();
    current.abort = (typeof AbortController !== 'undefined') ? new AbortController() : null;
    var seq = ++current.seq;
    var scroller = $('main');
    if (scroller) scroller.classList.add('loading');
    setStatus('загружаю…', 'saving');
    return api('/api/note?path=' + encodeURIComponent(path), { signal: current.abort ? current.abort.signal : undefined })
      .then(function (res) {
        if (seq !== current.seq) return;                 // устаревший ответ
        if (res.code !== 200 || !res.data || !res.data.ok) {
          setStatus('заметка недоступна', 'err');
          if (shell && noteEl) {
            noteEl.innerHTML = '';
            var box = el('div', { class: 'notice err', text: 'Заметка «' + path + '» не найдена или перемещена.' });
            var back = el('div', { class: 'blank' });
            back.appendChild(el('a', { href: base + '/', text: '← ко всем заметкам' }));
            noteEl.appendChild(box);
            noteEl.appendChild(back);
          }
          return;
        }
        applyNote(res.data);
        // В правке отрисовку делает showMode (живой вид через /api/preview,
        // исходник — textarea), второй раз рендерить не нужно.
        var ready = opts.edit ? Promise.resolve(showMode('edit', true)) : renderRead();
        return ready.then(function () {
          var hash = opts.hash || location.hash || '';
          if (hash) applyAnchor(hash);
          else scrollTop();
        });
      })
      .catch(function (e) {
        if (e && e.name === 'AbortError') return;
        setStatus('сеть недоступна', 'err');
        toast('не удалось открыть заметку: ' + e.message, 'err');
      })
      .then(function () {
        if (seq === current.seq) {
          if (scroller) scroller.classList.remove('loading');
          if (current.abort) current.abort = null;
          updateStatusBar();
        }
      });
  }

  function pushNoteURL(path, hash, edit) {
    try {
      history.pushState({ path: path }, '', noteURL(path) + (hash || '') + (edit ? '?edit=1' : ''));
    } catch (e) { /* file:// */ }
  }

  // Перехват внутренних переходов: только при наличии note-shell, иначе
  // отдаём браузеру обычную навигацию (главная, поиск, корзина).
  document.addEventListener('click', function (e) {
    if (e.defaultPrevented || e.button !== 0) return;
    if (e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    var a = e.target.closest('a[href]');
    if (!a) return;
    var href = a.getAttribute('href') || '';
    var marker = base + '/n/';
    if (href.indexOf(marker) !== 0) return;               // не заметка — нативно
    var rest = href.slice(marker.length);
    var hash = '';
    var qi = rest.indexOf('#');
    if (qi >= 0) { hash = rest.slice(qi); rest = rest.slice(0, qi); }
    var qq = rest.indexOf('?');
    if (qq >= 0) rest = rest.slice(0, qq);
    var path = decodeURIComponent(rest);
    if (!/\.md$/i.test(path)) return;
    if (!shell) return;                                   // нет note-shell — нативно
    e.preventDefault();
    if (hash && hash.indexOf('#^') !== 0 && document.getElementById(hash.slice(1))) {
      applyAnchor(hash);                                  // якорь в текущей заметке
      return;
    }
    loadNote(path, { hash: hash });
    pushNoteURL(path, hash, false);
  }, false);

  window.addEventListener('popstate', function (e) {
    if (!shell) return;
    var p = decodeURIComponent(location.pathname);
    var i = p.indexOf('/n/');
    if (i < 0) { location.reload(); return; }
    p = p.slice(i + 3);
    if (!/\.md$/i.test(p)) { location.reload(); return; }
    if (p === current.path) { applyAnchor(location.hash); scrollTop(); return; }
    loadNote(p, { hash: location.hash, force: true });
  });

  // ---------- карточки ссылок ----------

  function renderLinkCards(data) {
    var box = $('#linkcards');
    if (!box) return;
    box.innerHTML = '';
    var out = (data && data.outgoing) || [];
    var back = (data && data.backlinks) || [];
    function card(title, rows, cls) {
      if (!rows.length) return;
      var c = el('div', { class: 'card links-card' + (cls ? ' ' + cls : '') });
      c.appendChild(el('h3', { text: title }));
      rows.forEach(function (r) {
        var line = el('div', { class: 'lk' });
        if (r.missing) {
          var miss = el('span', { class: 'lk-missing', title: 'цель не найдена', text: r.title });
          line.appendChild(miss);
          if (caps.write) {
            var mk = el('button', { type: 'button', class: 'btn sm', text: 'создать' });
            mk.addEventListener('click', function () { createNote('', r.title); });
            line.appendChild(mk);
          }
        } else {
          line.appendChild(el('a', { href: r.url, text: r.title }));
        }
        if (r.embed) line.appendChild(el('span', { class: 'badge', text: 'вложение' }));
        c.appendChild(line);
      });
      box.appendChild(c);
    }
    card('Исходящие ссылки', out);
    card('Сюда ссылаются', back, 'backlinks');
  }

  // ---------- дерево ----------

  var treeEl = $('#tree');
  var openKey = 'pixie.vault.open';
  var openSet = {};
  try { (JSON.parse(localStorage.getItem(openKey) || '[]') || []).forEach(function (p) { openSet[p] = true; }); } catch (e) { openSet = {}; }
  function saveOpen() { try { localStorage.setItem(openKey, JSON.stringify(Object.keys(openSet))); } catch (e) { /* приватный режим */ } }

  var treeData = [];
  var treeFilter = '';

  function cssEscape(s) { return String(s).replace(/["\\]/g, '\\$&'); }

  function renderNodes(nodes) {
    var ul = el('ul', { class: 'tree' });
    nodes.forEach(function (n) {
      if (n.dir) {
        var isOpen = !!openSet[n.path] || !!n.open;
        var li = el('li', { class: 'folder' + (isOpen ? ' open' : ''), 'data-p': n.path, 'data-kind': 'dir' });
        var row = el('button', { type: 'button', class: 'row', 'aria-expanded': isOpen ? 'true' : 'false' });
        row.appendChild(el('span', { class: 'tw' }));
        row.appendChild(el('span', { class: 'nm', text: n.name, title: n.path }));
        if (n.files) row.appendChild(el('span', { class: 'cnt', text: String(n.files) }));
        li.appendChild(row);
        // «⋯» показываем и гостю: fileMenu для роли без записи отдаёт
        // только чтение (открыть/скопировать ссылку/путь).
        var fdots = el('button', { type: 'button', class: 'dots', title: 'действия', 'aria-label': 'действия с ' + n.name });
        fdots.textContent = '⋯';
        fdots.addEventListener('click', function (e) { e.stopPropagation(); fileMenu(nodeInfo(n), dots0); });
        var dots0 = fdots;
        li.appendChild(fdots);
        li.appendChild(renderNodes(n.kids || []));
        ul.appendChild(li);
      } else {
        var note0 = /\.md$/i.test(n.path);
        var li2 = el('li', { 'data-p': n.path, 'data-kind': note0 ? 'note' : 'file' });
        var a = el('a', {
          class: 'row' + (n.path === activePath ? ' active' : ''),
          href: n.url, 'data-p': n.path, draggable: 'false'
        });
        a.appendChild(el('span', { class: 'tw' }));
        a.appendChild(el('span', { class: 'nm', text: n.name, title: n.path }));
        li2.appendChild(a);
        var d = el('button', { type: 'button', class: 'dots', title: 'действия', 'aria-label': 'действия с ' + n.name });
        d.textContent = '⋯';
        d.addEventListener('click', function (e) { e.stopPropagation(); fileMenu(nodeInfo(n), d); });
        li2.appendChild(d);
        ul.appendChild(li2);
      }
    });
    return ul;
  }

  function nodeInfo(n) {
    return { path: n.path, dir: !!n.dir, name: n.name || titleOf(n.path), url: n.url || noteURL(n.path) };
  }

  function markTreeActive(path) {
    if (!treeEl) return;
    $$('a.row.active', treeEl).forEach(function (a) { a.classList.remove('active'); });
    var a = treeEl.querySelector('a.row[data-p="' + cssEscape(path) + '"]');
    if (!a) return;
    a.classList.add('active');
    for (var p = a.parentElement; p && p !== treeEl; p = p.parentElement) {
      if (p.tagName === 'LI' && p.classList.contains('folder')) {
        p.classList.add('open');
        var b = p.querySelector(':scope > .row');
        if (b) b.setAttribute('aria-expanded', 'true');
      }
    }
  }

  var treeLoaded = false;
  function loadTree() {
    return api('/api/tree' + (activePath ? '?active=' + encodeURIComponent(activePath) : ''))
      .then(function (res) {
        if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'дерево'); return; }
        applyCaps(res.data.capabilities);
        treeData = res.data.tree || [];
        var ul = renderNodes(treeData);
        if (treeEl && treeEl.parentNode) treeEl.parentNode.replaceChild(ul, treeEl);
        treeEl = ul;
        treeLoaded = true;
        applyTreeFilter();
        markTreeActive(activePath);
      })
      .catch(function (e) { toast('дерево: ' + e.message, 'err'); });
  }

  function applyTreeFilter() {
    if (!treeEl) return;
    var term = treeFilter.trim().toLowerCase();
    var any = false;
    $$('li[data-p]', treeEl).forEach(function (li) {
      if (li.closest('ul.tree') === treeEl && li.parentElement !== treeEl) return;
    });
    function walk(ul, depth) {
      var visible = false;
      $$(':scope > li', ul).forEach(function (li) {
        var row = li.querySelector(':scope > .row');
        var nm = row ? row.querySelector('.nm') : null;
        var p = li.getAttribute('data-p') || '';
        var hit = !term || (nm && nm.textContent.toLowerCase().indexOf(term) >= 0) || p.toLowerCase().indexOf(term) >= 0;
        var sub = li.querySelector(':scope > ul.tree');
        var childHit = sub ? walk(sub, depth + 1) : false;
        var show = hit || childHit;
        li.style.display = show ? '' : 'none';
        if (show) visible = true;
        if (term && childHit && li.classList.contains('folder')) {
          li.classList.add('open');
          if (row) row.setAttribute('aria-expanded', 'true');
        }
      });
      return visible;
    }
    if (treeEl) any = walk(treeEl, 0);
    var empty = $('#tree-empty');
    if (term && !any) {
      if (!empty) {
        empty = el('div', { class: 'sb-empty', id: 'tree-empty', text: 'Ничего не найдено' });
        treeEl.parentNode.insertBefore(empty, treeEl.nextSibling);
      }
    } else if (empty) empty.remove();
  }

  function refreshTree() { return loadTree(); }

  // ---------- операции с файлами ----------

  function afterMutation(j, opts) {
    opts = opts || {};
    invalidateQuick();
    if (opts.navigate && j && j.path) {
      location.href = noteURL(j.path) + (opts.edit ? '?edit=1' : '') + (opts.rename ? '&rename=1' : '');
      return;
    }
    refreshTree();
  }

  function createNote(dir, name) {
    if (!caps.write) return;
    api('/api/new', { method: 'POST', json: { dir: dir || '', kind: 'note', name: name || '' } })
      .then(function (res) {
        if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'создание'); return; }
        if (shell && !name) {
          afterMutation(res.data, {});
          loadNote(res.data.path, { edit: true, force: true });
          pushNoteURL(res.data.path, '', true);
          setTimeout(function () { var li = treeEl && treeEl.querySelector('li[data-p="' + cssEscape(res.data.path) + '"]'); if (li) startRename(li, res.data.path, false); }, 400);
        } else {
          afterMutation(res.data, { navigate: true, edit: true, rename: !name });
        }
      })
      .catch(function (e) { toast('создание: ' + e.message, 'err'); });
  }

  function createFolder(dir) {
    if (!caps.write) return;
    api('/api/new', { method: 'POST', json: { dir: dir || '', kind: 'folder' } })
      .then(function (res) {
        if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'создание папки'); return; }
        refreshTree().then(function () {
          var li = treeEl && treeEl.querySelector('li.folder[data-p="' + cssEscape(res.data.path) + '"]');
          if (li) startRename(li, res.data.path, true);
        });
      })
      .catch(function (e) { toast('папка: ' + e.message, 'err'); });
  }

  function startRename(li, path, isDir) {
    var row = li.querySelector(':scope > .row');
    if (!row) return;
    var nm = row.querySelector('.nm');
    if (!nm) return;
    var old = nm.textContent;
    var input = el('input', { class: 'rename', type: 'text', value: old, 'aria-label': 'новое имя' });
    row.replaceChild(input, nm);
    input.focus();
    input.select();
    var done = false;
    function finish(commit) {
      if (done) return;
      done = true;
      var val = input.value.trim();
      if (!commit || val === '' || val === old) { input.replaceWith(nm); return; }
      input.replaceWith(nm);
      api('/api/rename', { method: 'POST', json: { path: path, name: val, fix_links: true } })
        .then(function (res) {
          if (res.code !== 200 || !res.data || !res.data.ok) { nm.textContent = old; fail(res, 'переименование'); return; }
          if (res.data.links) toast('Переименовано, ссылок обновлено: ' + res.data.links);
          else toast('Переименовано');
          if (path === current.path) {
            current.path = res.data.path;
            activePath = res.data.path;
            body.setAttribute('data-active', res.data.path);
            if (editor) { editor.setAttribute('data-path', res.data.path); }
            var dot = document.title.indexOf(' · ');
            document.title = titleOf(res.data.path) + (dot >= 0 ? document.title.slice(dot) : '');
            setTitleValue(titleOf(res.data.path));
            renameTab(path, res.data.path);
            try { history.replaceState({ path: res.data.path }, '', noteURL(res.data.path) + (current.mode === 'edit' ? '?edit=1' : '')); } catch (e) { /* file:// */ }
          }
          refreshTree();
        })
        .catch(function (e) { nm.textContent = old; toast('переименование: ' + e.message, 'err'); });
    }
    input.addEventListener('keydown', function (e) {
      if (e.key === 'Enter') { e.preventDefault(); finish(true); }
      else if (e.key === 'Escape') { e.preventDefault(); finish(false); }
    });
    input.addEventListener('blur', function () { finish(true); });
    input.addEventListener('click', function (e) { e.stopPropagation(); });
  }

  function moveDialog(path, isDir) {
    var list = el('div', { class: 'movelist', role: 'listbox', 'aria-label': 'папка назначения' });
    var chosen = null;                                     // явный выбор обязателен
    function opt(label, value, depth) {
      var b = el('button', { type: 'button', class: 'moveopt', 'data-dir': value, role: 'option', 'aria-selected': 'false' });
      b.textContent = label;
      b.style.paddingLeft = (10 + depth * 16) + 'px';
      b.addEventListener('click', function () {
        chosen = value;
        $$('.moveopt', list).forEach(function (x) { x.classList.remove('sel'); x.setAttribute('aria-selected', 'false'); });
        b.classList.add('sel');
        b.setAttribute('aria-selected', 'true');
        var ok = $('#move-ok');
        if (ok) ok.disabled = false;
      });
      list.appendChild(b);
    }
    opt('корень хранилища', '', 0);
    (function walk(nodes, depth) {
      (nodes || []).forEach(function (n) {
        if (!n.dir) return;
        if (isDir && (n.path === path || n.path.indexOf(path + '/') === 0)) return;
        opt(n.name, n.path, depth + 1);
        walk(n.kids, depth + 1);
      });
    })(treeData, 0);
    if (!treeData.length) refreshTree().then(function () { dialog.close(); moveDialog(path, isDir); });
    var dialog0 = dialog(isDir ? 'Переместить папку' : 'Переместить заметку', list, [
      { label: 'отмена' },
      {
        label: 'переместить', primary: true, id: 'move-ok', run: function (close) {
          if (chosen === null) { toast('выберите папку', 'err'); return; }
          api('/api/move', { method: 'POST', json: { path: path, dir: chosen } })
            .then(function (res) {
              if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'перемещение'); return; }
              close();
              toast('Перемещено');
              if (path === current.path) {
                current.path = res.data.path;
                activePath = res.data.path;
                body.setAttribute('data-active', res.data.path);
                if (editor) editor.setAttribute('data-path', res.data.path);
                renameTab(path, res.data.path);
                try { history.replaceState({ path: res.data.path }, '', noteURL(res.data.path) + (current.mode === 'edit' ? '?edit=1' : '')); } catch (e) { /* file:// */ }
              }
              refreshTree();
            })
            .catch(function (e) { toast('перемещение: ' + e.message, 'err'); });
        }
      }
    ]);
    var ok = $('#move-ok');
    if (ok) ok.disabled = true;                            // корень не выбран по умолчанию
  }

  function duplicate(path) {
    if (!caps.write) return;
    api('/api/duplicate', { method: 'POST', json: { path: path } })
      .then(function (res) {
        if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'копирование'); return; }
        toast('Создана копия');
        refreshTree();
      })
      .catch(function (e) { toast('копирование: ' + e.message, 'err'); });
  }

  function copyLink(path) { copyText(location.origin + noteURL(path), 'Ссылка'); }
  function copyPath(path) { copyText(path, 'Путь'); }
  function downloadPath(path) { location.href = base + '/files/' + encPath(path) + '?download=1'; }

  function deletePath(path, isDir) {
    if (!caps.trash) return;
    function run(confirm) {
      api('/api/delete', { method: 'POST', json: { path: path, confirm: !!confirm } })
        .then(function (res) {
          if (res.code === 409 && res.data && res.data.kind === 'notempty') {
            dialog('Удалить папку?', el('div', { class: 'muted', text: res.data.error + '. Она переедет в корзину вместе с содержимым.' }), [
              { label: 'отмена' },
              { label: 'удалить', danger: true, run: function (close) { close(); run(true); } }
            ]);
            return;
          }
          if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'удаление'); return; }
          toast('Перемещено в корзину');
          if (path === current.path || (isDir && current.path.indexOf(path + '/') === 0)) {
            location.href = base + '/';
            return;
          }
          closeTab(path);
          refreshTree();
        })
        .catch(function (e) { toast('удаление: ' + e.message, 'err'); });
    }
    run(false);
  }

  function fileMenu(n, anchor) {
    var r = anchor.getBoundingClientRect();
    if (!caps.write) {
      // Меню только для чтения: «⋯» гостю тоже показываем, иначе ссылку и
      // путь с телефона не скопировать — hover-меню там нет.
      var ro = [];
      if (!n.dir) ro.push({ label: 'открыть', run: function () { loadNote(n.path); pushNoteURL(n.path, '', false); } });
      if (!n.dir) ro.push({ label: 'скачать', run: function () { downloadPath(n.path); } });
      if (/\.md$/i.test(n.path)) ro.push({ label: 'скопировать ссылку', run: function () { copyLink(n.path); } });
      ro.push({ label: 'скопировать путь', run: function () { copyPath(n.path); } });
      openCtx(ro, r.left, r.bottom + 4);
      return;
    }
    var isDir = n.dir, isNote = /\.md$/i.test(n.path);
    var items = [];
    if (!isDir) items.push({ label: 'открыть', run: function () { loadNote(n.path); pushNoteURL(n.path, '', false); } });
    if (isDir) {
      items.push({ label: 'создать заметку', run: function () { createNote(n.path); } });
      items.push({ label: 'создать папку', run: function () { createFolder(n.path); } });
      items.push({ sep: true });
    }
    items.push({ label: 'переименовать', run: function () {
      var li = treeEl.querySelector('li[data-p="' + cssEscape(n.path) + '"]');
      if (li) startRename(li, n.path, isDir);
    } });
    items.push({ label: 'переместить', run: function () { moveDialog(n.path, isDir); } });
    if (!isDir) items.push({ label: 'дублировать', run: function () { duplicate(n.path); } });
    if (!isDir) items.push({ label: 'скачать', run: function () { downloadPath(n.path); } });
    items.push({ sep: true });
    if (isNote) items.push({ label: 'скопировать ссылку', run: function () { copyLink(n.path); } });
    items.push({ label: 'скопировать путь', run: function () { copyPath(n.path); } });
    items.push({ sep: true });
    items.push({ label: 'удалить', danger: true, run: function () { deletePath(n.path, isDir); } });
    openCtx(items, r.left, r.bottom + 4);
  }

  function emptyAreaMenu(x, y) {
    // Создание — только при праве записи; обновление дерева и сворачивание
    // папок — операции чтения, они нужны и гостю.
    var items = [];
    if (caps.write) {
      items.push({ label: 'создать заметку', run: function () { createNote(''); } });
      items.push({ label: 'создать папку', run: function () { createFolder(''); } });
      items.push({ sep: true });
    }
    items.push({ label: 'обновить дерево', run: function () { refreshTree(); } });
    items.push({ label: 'свернуть все папки', run: function () { openSet = {}; saveOpen(); refreshTree(); } });
    openCtx(items, x, y);
  }

  // дерево: клики, фильтр, контекстные меню, DnD
  var sb = $('#sb');
  if (sb) {
    sb.addEventListener('click', function (e) {
      var row = e.target.closest('li.folder > .row');
      if (row) {
        var li = row.parentElement;
        li.classList.toggle('open');
        var open = li.classList.contains('open');
        row.setAttribute('aria-expanded', open ? 'true' : 'false');
        var p = li.getAttribute('data-p');
        if (open) openSet[p] = true; else delete openSet[p];
        saveOpen();
        return;
      }
    });
    // Делегация для «⋯»: серверное дерево приходит готовой разметкой, у её
    // кнопок нет индивидуальных обработчиков — без этого «⋯» мертва до
    // первого обновления дерева из JS.
    sb.addEventListener('click', function (e) {
      var d = e.target.closest('.dots');
      if (!d) return;
      e.preventDefault();
      e.stopPropagation();
      var li = d.closest('li[data-p]');
      if (!li) return;
      var nm = li.querySelector('.nm');
      fileMenu({ path: li.getAttribute('data-p'), dir: li.getAttribute('data-kind') === 'dir',
        name: nm ? nm.textContent : li.getAttribute('data-p'), url: noteURL(li.getAttribute('data-p')) }, d);
    });

    sb.addEventListener('contextmenu', function (e) {
      var li = e.target.closest('li[data-p]');
      if (!li) {
        if (e.target.closest('.sb-head input, input, textarea')) return;   // нативное меню поля
        e.preventDefault();
        emptyAreaMenu(e.clientX, e.clientY);
        return;
      }
      e.preventDefault();
      var p = li.getAttribute('data-p');
      var kind = li.getAttribute('data-kind');
      var nm = li.querySelector('.nm');
      fileMenu({ path: p, dir: kind === 'dir', name: nm ? nm.textContent : p, url: noteURL(p) },
        { getBoundingClientRect: function () { return { left: e.clientX, top: e.clientY, bottom: e.clientY }; } });
    });
    sb.addEventListener('keydown', function (e) {
      if (e.key !== 'ContextMenu' && !(e.shiftKey && e.key === 'F10')) return;
      var li = e.target.closest('li[data-p]');
      if (!li) return;
      e.preventDefault();
      var kind = li.getAttribute('data-kind');
      var p = li.getAttribute('data-p');
      fileMenu({ path: p, dir: kind === 'dir', name: (li.querySelector('.nm') || {}).textContent || p, url: noteURL(p) }, e.target);
    });
  }

  var q = $('#q');
  if (q) {
    q.addEventListener('input', function () { treeFilter = q.value; applyTreeFilter(); });
    q.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { q.value = ''; treeFilter = ''; applyTreeFilter(); }
    });
  }

  var sbNew = $('#sb-new');
  if (sbNew && caps.write) sbNew.addEventListener('click', function () { createNote(''); });

  // Drag & drop в дереве (Pointer Events: работает и пальцем)
  (function dragAndDrop() {
    if (!sb || !caps.write) return;
    var drag = null, ghost = null, hint = null, suppressClick = false;
    function dirOf(p) { var i = p.lastIndexOf('/'); return i < 0 ? '' : p.slice(0, i); }
    function targetAt(x, y) {
      var t = document.elementFromPoint(x, y);
      if (!t || !sb.contains(t) || t.closest('.sb-head')) return null;
      var li = t.closest('li[data-p]');
      if (!li) return '';
      return li.getAttribute('data-kind') === 'dir' ? li.getAttribute('data-p') : dirOf(li.getAttribute('data-p'));
    }
    function clearHint() { if (hint) { hint.classList.remove('drop-hint'); hint = null; } }
    function start() {
      if (!drag || drag.active) return;
      drag.active = true;
      var nm = drag.row.querySelector('.nm');
      ghost = el('div', { class: 'drag-ghost', text: nm ? nm.textContent : '' });
      document.body.appendChild(ghost);
      move();
    }
    function move() {
      if (!ghost || !drag) return;
      ghost.style.left = (drag.px - ghost.offsetWidth / 2) + 'px';
      ghost.style.top = (drag.py - ghost.offsetHeight / 2) + 'px';
      var to = targetAt(drag.px, drag.py);
      var li = null;
      if (to !== null && to !== dirOf(drag.path) && !(drag.isDir && (to === drag.path || to.indexOf(drag.path + '/') === 0))) {
        var t = document.elementFromPoint(drag.px, drag.py);
        li = t && t.closest('li.folder[data-p]');
      }
      if (li !== hint) { clearHint(); if (li) { hint = li; li.classList.add('drop-hint'); } }
    }
    function cleanup() {
      document.removeEventListener('pointermove', onMove);
      document.removeEventListener('pointerup', onUp);
      document.removeEventListener('pointercancel', onCancel);
      document.removeEventListener('touchmove', onTouch, { passive: false });
      if (drag) clearTimeout(drag.timer);
      if (ghost && ghost.parentNode) ghost.parentNode.removeChild(ghost);
      ghost = null; drag = null;
      clearHint();
    }
    function onTouch(e) { if (drag && drag.active) e.preventDefault(); }
    function onMove(e) {
      if (!drag) return;
      drag.px = e.clientX; drag.py = e.clientY;
      var dx = drag.px - drag.x0, dy = drag.py - drag.y0, d2 = dx * dx + dy * dy;
      if (!drag.active) {
        if (drag.mouse) { if (d2 < 25) return; start(); }
        else {
          if (d2 >= 100) { cleanup(); return; }
          if (Date.now() - drag.t0 < 250) return;
          start();
        }
      }
      if (drag) move();
    }
    function onUp(e) {
      if (!drag) return;
      if (!drag.active) { cleanup(); return; }
      e.preventDefault();
      suppressClick = true;
      var d = drag, to = targetAt(d.px, d.py);
      cleanup();
      if (to === null || to === dirOf(d.path)) return;
      if (d.isDir && (to === d.path || to.indexOf(d.path + '/') === 0)) { toast('Папку нельзя переместить внутрь себя', 'err'); return; }
      api('/api/move', { method: 'POST', json: { path: d.path, dir: to } })
        .then(function (res) {
          if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'перемещение'); return; }
          toast('Перемещено');
          if (d.path === current.path) {
            current.path = res.data.path;
            activePath = res.data.path;
            body.setAttribute('data-active', res.data.path);
            if (editor) editor.setAttribute('data-path', res.data.path);
            renameTab(d.path, res.data.path);
            try { history.replaceState({ path: res.data.path }, '', noteURL(res.data.path) + (current.mode === 'edit' ? '?edit=1' : '')); } catch (e) { /* file:// */ }
          }
          refreshTree();
        })
        .catch(function (e) { toast('перемещение: ' + e.message, 'err'); });
    }
    function onCancel() { cleanup(); }
    sb.addEventListener('dragstart', function (e) { e.preventDefault(); });
    sb.addEventListener('pointerdown', function (e) {
      if (drag || e.button !== 0) return;
      var row = e.target.closest('li[data-p] > .row');
      if (!row || e.target.closest('.dots')) return;
      var li = row.parentElement;
      drag = {
        row: row, path: li.getAttribute('data-p'), isDir: li.getAttribute('data-kind') === 'dir',
        x0: e.clientX, y0: e.clientY, px: e.clientX, py: e.clientY,
        t0: Date.now(), mouse: e.pointerType === 'mouse', active: false, timer: 0
      };
      if (!drag.mouse) {
        drag.timer = setTimeout(start, 250);
        document.addEventListener('touchmove', onTouch, { passive: false });
      }
      document.addEventListener('pointermove', onMove);
      document.addEventListener('pointerup', onUp);
      document.addEventListener('pointercancel', onCancel);
    });
    document.addEventListener('click', function (e) {
      if (suppressClick) { e.preventDefault(); e.stopPropagation(); suppressClick = false; }
    }, true);
  })();

  // ---------- вкладки ----------

  var tabsKey = 'pixie.vault.tabs';
  var closedKey = 'pixie.vault.tabs.closed';
  var tabsEl = $('#tabs');

  function readList(key) { try { return JSON.parse(localStorage.getItem(key) || '[]') || []; } catch (e) { return []; } }
  function writeList(key, v) { try { localStorage.setItem(key, JSON.stringify(v)); } catch (e) { /* приватный режим */ } }

  // Маска затухания на краях полосы вкладок: включается только там, где
  // вкладки реально срезаны. Считаем по фактическим размерам, поэтому после
  // renderTabs и смены ширины окна маску надо пересчитать.
  function updateTabsFade() {
    if (!tabsEl) return;
    var max = tabsEl.scrollWidth - tabsEl.clientWidth;
    tabsEl.classList.toggle('fade-l', tabsEl.scrollLeft > 1);
    tabsEl.classList.toggle('fade-r', max > 1 && tabsEl.scrollLeft < max - 1);
  }
  if (tabsEl) {
    tabsEl.addEventListener('scroll', updateTabsFade, { passive: true });
    if (typeof ResizeObserver !== 'undefined') {
      new ResizeObserver(updateTabsFade).observe(tabsEl);
    } else {
      window.addEventListener('resize', updateTabsFade);
    }
  }

  function renderTabs() {
    if (!tabsEl) return;
    var tabs = readList(tabsKey);
    tabsEl.innerHTML = '';
    document.body.classList.toggle('has-tabs', tabs.length > 0);
    if (!tabs.length) { tabsEl.hidden = true; updateTabsFade(); return; }
    tabsEl.hidden = false;
    tabs.forEach(function (t, i) {
      var chip = el('span', {
        class: 'tab' + (t.path === current.path ? ' active' : '') + (t.pinned ? ' pinned' : ''),
        title: t.path, 'data-href': noteURL(t.path), tabindex: '0', role: 'link'
      });
      chip.appendChild(el('span', { class: 'tabt' }, [
        el('span', { class: 'tab-name', text: t.title || titleOf(t.path) })
      ]));
      if (t.pinned) chip.appendChild(el('span', { class: 'pin', text: '⌾' }));
      chip.addEventListener('click', function (e) {
        if (e.target.closest('.x')) return;
        if (t.path === current.path) { renderRead(); scrollTop(); return; }
        loadNote(t.path);
        pushNoteURL(t.path, '', false);
      });
      chip.addEventListener('keydown', function (e) {
        if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); chip.click(); }
      });
      chip.addEventListener('contextmenu', function (e) {
        e.preventDefault();
        var r = chip.getBoundingClientRect();
        openCtx([
          { label: t.pinned ? 'открепить' : 'закрепить', run: function () {
            var l = readList(tabsKey); if (l[i]) { l[i].pinned = !l[i].pinned; writeList(tabsKey, l); renderTabs(); }
          } },
          { label: 'закрыть', run: function () { closeTab(t.path); } },
          { label: 'скопировать ссылку', run: function () { copyLink(t.path); } }
        ], r.left, r.bottom + 2);
      });
      if (!t.pinned) {
        var x = el('button', { type: 'button', class: 'x', 'aria-label': 'закрыть вкладку ' + (t.title || t.path), text: '×' });
        x.addEventListener('click', function (e) { e.stopPropagation(); closeTab(t.path); });
        chip.appendChild(x);
      }
      tabsEl.appendChild(chip);
      if (t.path === current.path) {
        try { chip.scrollIntoView({ block: 'nearest', inline: 'nearest' }); } catch (e) { /* старый браузер */ }
      }
    });
    updateTabsFade();
    placeStatus();
    if (typeof requestAnimationFrame === 'function') requestAnimationFrame(updateTabsFade);
  }

  function openTab(p) {
    if (!p) return;
    var tabs = readList(tabsKey);
    if (!tabs.some(function (t) { return t.path === p; })) {
      tabs.push({ path: p, title: titleOf(p) });
      writeList(tabsKey, tabs);
    }
    renderTabs();
  }

  function renameTab(oldPath, newPath) {
    var tabs = readList(tabsKey);
    var changed = false;
    tabs.forEach(function (t) {
      if (t.path === oldPath) { t.path = newPath; t.title = titleOf(newPath); changed = true; }
    });
    if (changed) writeList(tabsKey, tabs);
    renderTabs();
  }

  function closeTab(p) {
    var tabs = readList(tabsKey);
    var idx = -1;
    tabs.forEach(function (t, i) { if (t.path === p) idx = i; });
    if (idx < 0) return;
    var gone = tabs[idx];
    tabs.splice(idx, 1);
    writeList(tabsKey, tabs);
    var closed = readList(closedKey);
    closed.unshift(gone);
    writeList(closedKey, closed.slice(0, 20));
    if (p === current.path) {
      var next = tabs[Math.max(0, idx - 1)] || tabs[0];
      if (next) { loadNote(next.path); pushNoteURL(next.path, '', false); }
      else location.href = base + '/';
      return;
    }
    renderTabs();
  }

  function reopenTab() {
    var closed = readList(closedKey);
    if (!closed.length) { toast('нет закрытых вкладок', 'err'); return; }
    var last = closed.shift();
    writeList(closedKey, closed);
    openTab(last.path);
    loadNote(last.path);
    pushNoteURL(last.path, '', false);
  }

  // ---------- блоки и ссылки на них ----------

  function addBlockLinks(root) {
    if (!root) return;
    // Заголовки получают «⧉» всегда. Гостю добавляем кнопку и к абзацам с
    // хэш-якорем: без права записи POST /api/blocklink недоступен, и без
    // кнопки ссылку с телефона не получить (контекстное меню неочевидно).
    var sel = 'h1[id], h2[id], h3[id], h4[id], h5[id], h6[id]';
    if (!canEdit()) sel += ', p[data-anchor]';
    $$(sel, root).forEach(function (h) {
      if (h.querySelector(':scope > .blocklink')) return;
      var isHeading = /^H[1-6]$/.test(h.tagName);
      var label = isHeading ? 'скопировать ссылку на заголовок' : 'скопировать ссылку на блок';
      var btn = el('button', {
        type: 'button', class: 'blocklink', tabindex: '-1',
        title: label, 'aria-label': label
      });
      btn.textContent = '⧉';
      // Решение владельца: кнопка слева, перед началом блока. insertBefore
      // ставит её первым потомком, а left:-30px уводит в левое поле — текст
      // блока не сдвигается.
      // Кнопка кладётся перед первым настоящим символом первой строки:
      // у списка и цитаты — внутрь первого пункта, иначе «⧉» окажется
      // отдельной строкой перед маркером.
      if (/^(UL|OL|BLOCKQUOTE)$/.test(h.tagName) && h.firstElementChild) {
        h.firstElementChild.insertBefore(btn, h.firstElementChild.firstChild);
      } else {
        h.insertBefore(btn, h.firstChild);
      }
    });
  }

  function headingLink(host) {
    var block = host.getAttribute('data-block');
    if (block) return location.origin + noteURL(current.path) + '#' + encodeURIComponent(block);
    if (/^H[1-6]$/.test(host.tagName) && host.id) return location.origin + noteURL(current.path) + '#' + encodeURIComponent(host.id);
    // Хэш-якорь нужен тому, кто не может дописать ^id в файл: гостю и
    // read-only. Владелец по-прежнему получает настоящий block-id через
    // POST /api/blocklink, иначе ссылки перестанут открываться в Obsidian.
    var anchor = host.getAttribute('data-anchor');
    if (anchor && !canEdit()) return location.origin + noteURL(current.path) + '#' + encodeURIComponent(anchor);
    return '';
  }

  function blockLink(host, btn) {
    var direct = headingLink(host);
    if (direct) { copyText(direct, 'Ссылка'); return; }
    if (!canEdit()) { toast('у этого блока нет ссылки', 'err'); return; }
    var range = (host.getAttribute('data-line') || '').split('-');
    if (range.length !== 2) { toast('у этого блока нет диапазона строк', 'err'); return; }
    if (btn) btn.disabled = true;
    api('/api/blocklink', { method: 'POST', json: { path: current.path, start: Number(range[0]), end: Number(range[1]) } })
      .then(function (res) {
        if (btn) btn.disabled = false;
        if (res.code !== 200 || !res.data || !res.data.ok) { fail(res, 'ссылка на блок'); return; }
        // Диск изменился — синхронизируем буфер, иначе следующее сохранение
        // затрёт добавленный ^id.
        current.mod = res.data.mod;
        current.content = res.data.content || current.content;
        if (editor && typeof res.data.content === 'string') {
          if (!current.dirty) {
            editor.value = res.data.content;
            current.rev += 1;
            current.dirty = false;
            setStatus('сохранено', 'ok');
          } else {
            backupLocal(editor.value);
            editor.value = res.data.content;
            current.rev += 1;
            current.dirty = false;
            setStatus('буфер обновлён с диска', 'ok');
          }
        }
        if (!isSourceEdit()) renderRead();
        copyText(location.origin + noteURL(current.path) + res.data.anchor, 'Ссылка');
      })
      .catch(function (e) { if (btn) btn.disabled = false; toast('ссылка на блок: ' + e.message, 'err'); });
  }

  function addBlockLinkUI() {
    if (!noteEl) return;
    noteEl.addEventListener('click', function (e) {
      var b = e.target.closest('.blocklink');
      if (!b) return;
      e.preventDefault(); e.stopPropagation();
      blockLink(b.parentElement, b);
    });
    noteEl.addEventListener('contextmenu', function (e) {
      // Долгое нажатие/правый клик по выделенному фрагменту в правке —
      // палитра выделения, а не меню ссылки (п. 6 задания).
      var sel0 = window.getSelection && window.getSelection();
      var selText = '';
      try { selText = sel0 ? String(sel0) : ''; } catch (err) { selText = ''; }
      if (isLiveEdit() && selText && sel0 && noteEl.contains(sel0.anchorNode)) {
        var anchor = sel0.anchorNode.nodeType === 1 ? sel0.anchorNode : sel0.anchorNode.parentElement;
        var blk0 = anchor && anchor.closest ? anchor.closest('[data-line]') : null;
        if (blk0) {
          e.preventDefault();
          var range = sel0.rangeCount ? sel0.getRangeAt(0).cloneRange() : null;
          if (!inlineEdit || inlineEdit.block !== blk0) beginInlineEdit(blk0);
          if (range) { try { sel0.removeAllRanges(); sel0.addRange(range); } catch (err2) { /* DOM сменился */ } }
          openHLPalette({ getBoundingClientRect: function () { return { left: e.clientX, top: e.clientY, bottom: e.clientY }; } });
          return;
        }
      }
      // На телефоне долгое нажатие по выделенному тексту — это системное
      // выделение, а не запрос меню ссылки. Не перехватываем его.
      var sel = selText;
      if (sel && window.matchMedia && window.matchMedia('(pointer:coarse)').matches) return;
      var host = e.target.closest('[data-line], h1[id], h2[id], h3[id], h4[id], h5[id], h6[id]');
      if (!host || e.target.closest('.blocklink')) return;
      e.preventDefault();
      var isHeading = /^H[1-6]$/.test(host.tagName);
      var items = [{ label: isHeading ? 'скопировать ссылку на заголовок' : 'скопировать ссылку на блок', run: function () { blockLink(host, null); } }];
      if (canEdit() && !isHeading) items.push({ label: 'выделить всю заметку', run: function () {
        if (!editor) return;
        current.source = true;
        try { localStorage.setItem('pixie.vault.source', '1'); } catch (e) { /* приватный режим */ }
        var p = Promise.resolve(showMode('edit', true));
        p.then(function () { editor.select(); });
      } });
      openCtx(items, e.clientX, e.clientY);
    });
  }

  // ---------- вложения ----------

  function insertAtCaret(text) {
    if (!editor) return;
    var pos = editor.selectionStart;
    var before = editor.value.slice(0, pos);
    if (before && !/\n$/.test(before)) text = '\n' + text;
    editor.setRangeText(text, editor.selectionStart, editor.selectionEnd, 'end');
    editor.focus();
  }

  var uploading = 0;
  function uploadFiles(files) {
    if (!editor || !caps.write || !files || !files.length) return Promise.resolve();
    var chain = Promise.resolve();
    [].slice.call(files).forEach(function (f) {
      chain = chain.then(function () {
        uploading++;
        setStatus('загружаю вложение…', 'saving');
        var fd = new FormData();
        fd.append('path', current.path);
        fd.append('file', f, f.name || 'clipboard.png');
        return fetch(base + '/api/upload', { method: 'POST', credentials: 'same-origin', body: fd })
          .then(function (r) { return r.json(); })
          .then(function (j) {
            uploading--;
            if (!j || !j.ok) { setStatus('ошибка вложения', 'err'); toast((j && j.error) || 'вложение не загрузилось', 'err'); return; }
            insertAtCaret(j.md + '\n');
            markDirty();
            toast('Вложение вставлено: ' + j.name);
          })
          .catch(function (e) { uploading--; setStatus('ошибка вложения', 'err'); toast('вложение: ' + e.message, 'err'); });
      });
    });
    return chain;
  }

  function markDirty() {
    if (!canEdit()) return;
    undoRecord(editor ? editor.value : '');
    current.rev++;
    current.dirty = true;
    setStatus('есть изменения', 'dirty');
    scheduleSave();
    updateStatusBar();
  }

  // ---------- отмена и повтор (Ctrl/⌘+Z, Ctrl+Y, Ctrl/⌘+Shift+Z) ----------
  // Своя история, а не нативная: браузерная отмена ломается, когда текстarea
  // получает значение программно (живая правка переписывает editor.value при
  // фиксации блока, загрузка заметки, конфликт версий), и ведёт себя по-разному
  // в Safari, Chrome и на iOS. Здесь снимки хранит приложение, поэтому отмена
  // одинаково работает в «исходнике» и в «виде» и переживает автосохранение.
  var undoStack = [], undoPos = -1, undoAt = 0;
  var UNDO_LIMIT = 200;      // глубина: 200 снимков по ~размер заметки
  var UNDO_GROUP_MS = 450;   // непрерывный набор короче — одна отмена

  function undoReset(text) {
    undoStack = [String(text == null ? '' : text)];
    undoPos = 0;
    undoAt = 0;
  }

  function undoRecord(text) {
    if (!editor || undoPos < 0) return;
    text = String(text == null ? '' : text);
    if (undoStack[undoPos] === text) return;
    var now = Date.now();
    // Продолжение серии (быстрый набор): обновляем верхний снимок, иначе
    // отмена откатывала бы по одному символу.
    if (undoPos > 0 && now - undoAt < UNDO_GROUP_MS) {
      undoStack[undoPos] = text;
      undoAt = now;
      return;
    }
    if (undoPos < undoStack.length - 1) undoStack.length = undoPos + 1;
    undoStack.push(text);
    if (undoStack.length > UNDO_LIMIT) undoStack.shift();
    undoPos = undoStack.length - 1;
    undoAt = now;
  }

  // Показать снимок и, если нужно, перерисовать режим. markDirty не зовём:
  // он бы записал снимок в историю и сломал указатель.
  function undoApply(idx) {
    if (!editor || idx < 0 || idx >= undoStack.length) return false;
    undoPos = idx;
    undoAt = 0;
    var text = undoStack[idx];
    if (editor.value !== text) {
      var pos = editor.selectionStart;
      editor.value = text;
      var at = Math.min(pos == null ? text.length : pos, text.length);
      try { editor.setSelectionRange(at, at); } catch (e) { /* старые Safari */ }
      autoGrowEditor();
    }
    current.rev++;
    current.dirty = true;
    setStatus('есть изменения', 'dirty');
    scheduleSave();
    updateStatusBar();
    if (isLiveEdit()) renderLive();
    else if (current.mode === 'read') renderRead();
    return true;
  }

  function undoStep(dir) {
    if (!editor || undoPos < 0) return false;
    var idx = undoPos + dir;
    if (idx < 0 || idx >= undoStack.length) return false;
    return undoApply(idx);
  }

  document.addEventListener('keydown', function (e) {
    if (!canEdit() || !editor) return;
    if (current.mode !== 'edit') return;
    var mod = e.metaKey || e.ctrlKey;
    if (!mod || e.altKey) return;
    var t = e.target;
    // В живом редакторе блока и в других полях (заголовок, поиск, диалоги)
    // отмена остаётся нативной: это отдельный короткий сеанс ввода.
    if (t && t !== editor && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.isContentEditable)) return;
    var key = (e.key || '').toLowerCase();
    var redo = (key === 'z' && e.shiftKey) || (key === 'y' && !e.shiftKey);
    var undo = key === 'z' && !e.shiftKey;
    if (!undo && !redo) return;
    e.preventDefault();
    undoStep(redo ? 1 : -1);
  }, true);

  function dropOnRead(files) {
    if (!editor) return;
    editor.setSelectionRange(editor.value.length, editor.value.length);
    uploadFiles(files).then(function () { if (!isSourceEdit()) renderRead(); });
  }

  // ---------- палитра выделения ----------
  // Девять кружков в ряд. Это отдельный маленький компонент, а не openCtx():
  // там текстовые пункты и автофокус первого пункта, а здесь фокус остаётся
  // в редакторе, а стрелки двигают выбор по кружкам.
  var HL_COLORS = [
    ['🔴', 'красный'], ['🟠', 'оранжевый'], ['🟡', 'жёлтый'],
    ['🟢', 'зелёный'], ['🔵', 'синий'], ['🟣', 'фиолетовый'],
    ['🟤', 'коричневый'], ['⚪', 'белый'], ['⚫', 'чёрный']
  ];
  var hlPalette = null, hlSel = 0;

  function hlPaletteOpen() { return !!hlPalette; }

  function closeHLPalette() {
    if (hlPalette && hlPalette.parentNode) hlPalette.parentNode.removeChild(hlPalette);
    hlPalette = null;
  }

  function paintHL() {
    if (!hlPalette) return;
    $$('.hl', hlPalette).forEach(function (b, i) { b.classList.toggle('sel', i === hlSel); });
  }

  function hlInsert(i) {
    var pair = HL_COLORS[i];
    if (!pair || !editor) return;
    if (inlineEdit) { hlInsertInline(i, pair); return; }
    var pos = editor.selectionStart;
    editor.setRangeText(pair[0], pos, editor.selectionEnd, 'end');
    var at = pos + pair[0].length;
    editor.setSelectionRange(at, at);
    closeHLPalette();
    editor.focus();
    markDirty();
  }

  // Отсоединить contenteditable, оставив текст в #editor.value.
  function inlineDetach() {
    var ie = inlineEdit;
    if (!ie) return;
    inlineEdit = null;
    ie.block.removeEventListener('input', inlineApplyDiff);
    ie.block.removeEventListener('keydown', onInlineKeydown);
    ie.block.removeAttribute('contenteditable');
    ie.block.removeAttribute('role');
    ie.block.removeAttribute('aria-multiline');
    ie.block.classList.remove('inline-edit', 'inline-raw', 'inline-editing');
  }

  // Выделение в правке на месте → индексы видимого текста и смещения в
  // #editor.value.
  function inlineSelectionSource() {
    var ie = inlineEdit;
    if (!ie) return null;
    var sel = window.getSelection && window.getSelection();
    if (!sel || !sel.rangeCount) return null;
    var r = sel.getRangeAt(0);
    if (!ie.block.contains(r.startContainer) || !ie.block.contains(r.endContainer)) return null;
    var a = pointToPlain(ie.block, r.startContainer, r.startOffset);
    var b = pointToPlain(ie.block, r.endContainer, r.endOffset);
    if (a > b) { var t = a; a = b; b = t; }
    return { a: a, b: b, srcA: mapSrcAt(ie, a), srcB: b > a ? mapSrcEnd(ie, b) : mapSrcAt(ie, a) };
  }

  function behindInlineChange() {
    inlineDetach();
    markDirty();
    if (isLiveEdit()) renderLive();
  }

  var HL_EMOJI_RE = /^([\u{1F300}-\u{1FAFF}\u26AA\u26AB])\uFE0F?\s?/u;

  function hlInsertInline(i, pair) {
    var ie = inlineEdit;
    if (!ie || !pair) return;
    var r = inlineSelectionSource();
    var v = editor.value, a = r ? r.srcA : 0, b = r ? r.srcB : 0;
    if (!r) { closeHLPalette(); return; }
    if (b > a) {
      editor.value = v.slice(0, a) + '==' + pair[0] + v.slice(a, b) + '==' + v.slice(b);
    } else {
      // Каретка внутри готового ==…==: меняем цвет или снимаем выделение.
      var open = v.lastIndexOf('==', a);
      var close = v.indexOf('==', a);
      var around = open >= 0 && close > open + 2 && open + 2 <= a && v.slice(open + 2, close).indexOf('\n') < 0;
      if (around) {
        var inner = v.slice(open + 2, close);
        var em = inner.match(HL_EMOJI_RE);
        var rest = em ? inner.slice(em[0].length) : inner;
        if (em && em[0].indexOf(pair[0]) === 0) {
          editor.value = v.slice(0, open) + '==' + rest + '==' + v.slice(close + 2);
        } else {
          editor.value = v.slice(0, open + 2) + pair[0] + rest + '==' + v.slice(close + 2);
        }
      } else {
        editor.value = v.slice(0, a) + '==' + pair[0] + '==' + v.slice(a);
      }
    }
    closeHLPalette();
    behindInlineChange();
  }

  // Кнопки #fmtbar в правке на месте: оборачивают выделение в отрендеренном
  // тексте, а не в textarea.
  function inlineFmt(kind) {
    var ie = inlineEdit;
    if (!ie) return;
    var r = inlineSelectionSource();
    var v = editor.value;
    function wrap(o, c) {
      if (!r) return;
      editor.value = v.slice(0, r.srcA) + o + v.slice(r.srcA, r.srcB) + c + v.slice(r.srcB);
    }
    function blockPrefix(fn) {
      var lines = v.split('\n');
      for (var i = ie.start - 1; i < ie.end && i < lines.length; i++) lines[i] = fn(lines[i]);
      editor.value = lines.join('\n');
    }
    switch (kind) {
      case 'b': wrap('**', '**'); break;
      case 'i': wrap('*', '*'); break;
      case 's': wrap('~~', '~~'); break;
      case 'code': wrap('`', '`'); break;
      case 'link': wrap('[', '](url)'); break;
      case 'h': blockPrefix(function (ln) { return '## ' + ln.replace(/^#{1,6}\s+/, ''); }); break;
      case 'quote': blockPrefix(function (ln) { return '> ' + ln.replace(/^>\s?/, ''); }); break;
      case 'ul': blockPrefix(function (ln) { return '- ' + ln.replace(/^\s*(?:[-+*]|\d+[.)])\s+/, ''); }); break;
      case 'task': blockPrefix(function (ln) { return '- [ ] ' + ln.replace(/^\s*(?:[-+*]|\d+[.)])\s+(?:\[[ xX]\]\s+)?/, ''); }); break;
      default: return;
    }
    closeHLPalette();
    behindInlineChange();
  }

  function positionHL(anchorBtn) {
    if (!hlPalette || !editor) return;
    var r = hlPalette.getBoundingClientRect();
    var x, y;
    if (anchorBtn) {
      var a = anchorBtn.getBoundingClientRect();
      x = a.left;
      y = a.bottom + 6;
      if (y + r.height > window.innerHeight - 8) y = a.top - r.height - 6;
    } else {
      // Кнопка скрыта (хоткей): ставим палитру у каретки. Высоту текста до
      // каретки даёт то же зеркало, что и для прокрутки редактора.
      var er = editor.getBoundingClientRect();
      var top = editorCaretTop(editor.value.slice(0, editor.selectionStart));
      x = er.left + 14;
      y = er.top + top + 18;
      if (y + r.height > window.innerHeight - 8) y = Math.max(8, er.top + top - r.height - 6);
    }
    x = Math.max(4, Math.min(x, window.innerWidth - r.width - 8));
    y = Math.max(4, Math.min(y, window.innerHeight - r.height - 8));
    hlPalette.style.left = x + 'px';
    hlPalette.style.top = y + 'px';
  }

  function openHLPalette(anchorBtn) {
    if (!editor) return;
    closeHLPalette();
    hlSel = 0;
    hlPalette = el('div', { class: 'hlpalette', role: 'menu', 'aria-label': 'цвет выделения' });
    HL_COLORS.forEach(function (c, i) {
      var b = el('button', {
        type: 'button', class: 'hl' + (i === 7 ? ' white' : '') + (i === 8 ? ' black' : ''),
        role: 'menuitem', title: c[1], 'aria-label': c[1], tabindex: '-1'
      });
      b.textContent = c[0];
      // mousedown с preventDefault не даёт фокусу уйти из редактора.
      b.addEventListener('mousedown', function (e) { e.preventDefault(); });
      b.addEventListener('mouseenter', function () { hlSel = i; paintHL(); });
      b.addEventListener('click', function (e) { e.preventDefault(); hlInsert(i); });
      hlPalette.appendChild(b);
    });
    document.body.appendChild(hlPalette);
    paintHL();
    positionHL(anchorBtn);
    if (typeof requestAnimationFrame === 'function') {
      requestAnimationFrame(function () { if (hlPalette) hlPalette.classList.add('in'); });
    } else {
      hlPalette.classList.add('in');
    }
  }

  function applyHighlight(btn) {
    if (!editor) return;
    // Правка на месте: палитра красит выделение в отрендеренном тексте.
    if (inlineEdit) {
      if (hlPaletteOpen()) { closeHLPalette(); return; }
      openHLPalette(btn);
      return;
    }
    // Повторное нажатие «==» при открытой палитре просто закрывает её.
    if (hlPaletteOpen()) { closeHLPalette(); return; }
    var v = editor.value, a = editor.selectionStart, z = editor.selectionEnd;
    if (z > a) {
      var sel = v.slice(a, z);
      if (sel.length >= 4 && sel.slice(0, 2) === '==' && sel.slice(-2) === '==') {
        var inner = sel.slice(2, -2);
        editor.setRangeText(inner, a, z, 'end');
        editor.setSelectionRange(a, a + inner.length);
        closeHLPalette(); editor.focus(); markDirty(); return;
      }
      if (v.slice(Math.max(0, a - 2), a) === '==' && v.slice(z, z + 2) === '==') {
        editor.value = v.slice(0, a - 2) + sel + v.slice(z + 2);
        editor.setSelectionRange(a - 2, a - 2 + sel.length);
        closeHLPalette(); editor.focus(); markDirty(); return;
      }
      editor.setRangeText('==' + sel + '==', a, z, 'end');
    } else {
      editor.setRangeText('====', a, z, 'end');
    }
    // Каретка — сразу после открывающего «==», чтобы кружок встал в начало.
    editor.setSelectionRange(a + 2, a + 2);
    editor.focus();
    markDirty();
    openHLPalette(btn);
  }

  document.addEventListener('keydown', function (e) {
    if (!hlPalette) return;
    if (e.key === 'Escape') { e.preventDefault(); closeHLPalette(); if (inlineEdit) inlineEdit.block.focus(); else editor.focus(); return; }
    if (e.key === 'ArrowLeft') { e.preventDefault(); hlSel = (hlSel + HL_COLORS.length - 1) % HL_COLORS.length; paintHL(); return; }
    if (e.key === 'ArrowRight') { e.preventDefault(); hlSel = (hlSel + 1) % HL_COLORS.length; paintHL(); return; }
    if (e.key === 'Enter' || e.key === ' ' || e.key === 'Spacebar') { e.preventDefault(); hlInsert(hlSel); return; }
    if (/^[1-9]$/.test(e.key)) { e.preventDefault(); hlInsert(Number(e.key) - 1); return; }
    if (e.key.length === 1 || e.key === 'Backspace' || e.key === 'Delete') closeHLPalette();
  }, true);

  document.addEventListener('pointerdown', function (e) {
    if (!hlPalette) return;
    if (e.target.closest && (e.target.closest('.hlpalette') || e.target.closest('#fmtbar'))) return;
    closeHLPalette();
  }, true);

  // ---------- панель форматирования ----------

  function initFormatBar() {
    var bar = $('#fmtbar');
    if (!bar || !editor) return;
    bar.addEventListener('mousedown', function (e) { e.preventDefault(); });
    bar.addEventListener('click', function (e) {
      var b = e.target.closest('button[data-fmt]');
      if (!b) return;
      var kind = b.getAttribute('data-fmt');
      if (whole && whole.cm) {
        wholeFmt(whole.cm.view, kind);
        return;
      }
      if (kind !== 'highlight') closeHLPalette();
      var v = editor.value, a = editor.selectionStart, z = editor.selectionEnd;
      function wrap(l, r) {
        var sel = v.slice(a, z);
        editor.setRangeText(l + sel + r, a, z, 'end');
        if (!sel) { var at = a + l.length; editor.setSelectionRange(at, at); }
      }
      function prefix(p) {
        var start = v.lastIndexOf('\n', a - 1) + 1;
        var end = v.indexOf('\n', z);
        if (end < 0) end = v.length;
        var block = v.slice(start, end).split('\n').map(function (ln) { return ln.startsWith(p) ? ln : p + ln; }).join('\n');
        editor.setRangeText(block, start, end, 'end');
      }
      switch (b.getAttribute('data-fmt')) {
        case 'b': wrap('**', '**'); break;
        case 'i': wrap('*', '*'); break;
        case 's': wrap('~~', '~~'); break;
        case 'h': prefix('## '); break;
        case 'code': (v.slice(a, z).indexOf('\n') >= 0) ? wrap('```\n', '\n```') : wrap('`', '`'); break;
        case 'link': {
          var sel = v.slice(a, z);
          if (/^https?:\/\/\S+$/.test(sel)) { editor.setRangeText('[]( ' + sel + ' )'.replace(/\s/g, ''), a, z, 'end'); }
          else wrap('[', '](url)');
          break;
        }
        case 'highlight': applyHighlight(b); return;
        case 'quote': prefix('> '); break;
        case 'ul': prefix('- '); break;
        case 'task': prefix('- [ ] '); break;
      }
      editor.focus();
      markDirty();
    });
  }

  // ---------- строка состояния ----------

  var statusBar = null;
  function updateStatusBar() {
    if (!statusBar) return;
    var text = editor ? editor.value : '';
    var words = text.split(/\s+/).filter(Boolean).length;
    var minutes = Math.max(1, Math.round(words / 200));
    statusBar.textContent = words ? (words + ' слов · ~' + minutes + ' мин чтения') : '';
  }

  function initStatusBar() {
    var bar = el('div', { class: 'statusbar muted small', id: 'statusbar' });
    if (noteEl) noteEl.insertAdjacentElement('afterend', bar);
    statusBar = bar;
    updateStatusBar();
    if (localStorage.getItem('pixie.vault.statusbar') === 'off') bar.style.display = 'none';
  }

  // ---------- оглавление ----------

  var olObserver = null;
  function outlineOpen() {
    var panel = $('#outline');
    return !!panel && panel.classList.contains('show');
  }

  // Перестраивает содержимое панели под текущий режим: в чтении — по
  // заголовкам статьи, в правке — по исходнику (там живые номера строк).
  function headingText(h) {
    if (!h) return '';
    var c = h.cloneNode(true);
    $$('.blocklink', c).forEach(function (b) { b.remove(); });
    return c.textContent.trim();
  }

  function renderOutline() {
    var panel = $('#outline');
    if (!panel) return;
    if (olObserver) { olObserver.disconnect(); olObserver = null; }
    panel.innerHTML = '';
    var head = el('div', { class: 'ol-head' });
    head.appendChild(el('strong', { text: 'оглавление' }));
    var close = el('button', { type: 'button', class: 'btn icon ol-close', 'aria-label': 'закрыть оглавление', title: 'закрыть' });
    close.textContent = '×';
    close.addEventListener('click', function () { closeOutline(); });
    head.appendChild(close);
    panel.appendChild(head);
    if (!noteEl) return;
    var edit = current.mode === 'edit' && !!editor;
    var items = [];   // {level, text, line, node}
    if (edit) {
      var fence = '';
      editor.value.split('\n').forEach(function (ln, i) {
        var t = ln.replace(/^\s+/, '');
        if (fence) {
          if (t.indexOf(fence) === 0) fence = '';
          return;
        }
        if (t.indexOf('```') === 0 || t.indexOf('~~~') === 0) { fence = t.slice(0, 3); return; }
        var m = /^(#{1,6})\s+(.*?)(?:\s+#+)?\s*$/.exec(t);
        if (m) items.push({ level: m[1].length, text: m[2], line: i + 1 });
      });
    } else {
      $$('h1,h2,h3,h4,h5,h6', noteEl).forEach(function (h) {
        items.push({
          level: Number(h.tagName[1]),
          text: headingText(h),
          line: lineOf(h), node: h
        });
      });
    }
    if (!items.length) {
      panel.appendChild(el('div', { class: 'muted small', text: 'в заметке нет заголовков' }));
      return;
    }
    var domHeads = items.map(function (it) { return it.node; });
    items.forEach(function (it) {
      var b = el('button', { type: 'button', class: 'ol-item lvl' + it.level, text: it.text });
      // Решение владельца: без отступа по уровню — так смотрится лучше.
      b.style.paddingLeft = '8px';
      b.addEventListener('click', function () {
        // Режим проверяем в момент клика: панель могли открыть в чтении и
        // переключиться в правку, не закрывая её. Панель остаётся открытой:
        // пункт только переносит к заголовку.
        var line = it.line || lineOf(it.node);
        if (isSourceEdit()) revealEditorLine(line);
        else if (isLiveEdit()) { var blk = blockForLine(line); if (blk) flash(blk); }
        else flash(it.node);
      });
      panel.appendChild(b);
      if (!edit && it.node && 'IntersectionObserver' in window) {
        if (!olObserver) {
          olObserver = new IntersectionObserver(function (entries) {
            entries.forEach(function (en) {
              if (!en.isIntersecting) return;
              $$('.ol-item', panel).forEach(function (i) { i.classList.remove('active'); });
              var idx = domHeads.indexOf(en.target);
              var item = $$('.ol-item', panel)[idx];
              if (item) item.classList.add('active');
            });
          }, { rootMargin: '-80px 0px -70% 0px' });
        }
        olObserver.observe(it.node);
      }
    });
  }

  function closeOutline() {
    var panel = $('#outline');
    if (!panel) return;
    panel.classList.remove('show');
    var btn = $('#ol-btn');
    if (btn) btn.setAttribute('aria-expanded', 'false');
    if (olObserver) { olObserver.disconnect(); olObserver = null; }
  }

  function openOutline() {
    var panel = $('#outline');
    if (!panel) return;
    if (!panel.classList.contains('show')) panel.classList.add('show');
    var btn = $('#ol-btn');
    if (btn) btn.setAttribute('aria-expanded', 'true');
    renderOutline();
  }

  function toggleOutline() {
    var panel = $('#outline');
    if (!panel) return;
    if (panel.classList.contains('show')) closeOutline();
    else openOutline();
  }

  // Панель открывается только кнопкой и остаётся открытой: наведение,
  // прокрутка, смена режима и выбор пункта её не закрывают. Закрывают
  // крестик, повторный клик и клик в пустое место (не по тексту, ссылке
  // или элементу управления).
  var olBtn = $('#ol-btn');
  if (olBtn) olBtn.addEventListener('click', function (e) { e.stopPropagation(); toggleOutline(); });
  var olPanel = $('#outline');
  if (olPanel) {
    olPanel.addEventListener('click', function (e) { e.stopPropagation(); });
  }  document.addEventListener('click', function (e) {
    if (!outlineOpen()) return;
    var t = e.target;
    if (!t || !t.closest) return;
    if (t.closest('#outline,#ol-btn,.title-wrap')) return;
    // Клик по тексту, ссылке или элементу управления панель не закрывает:
    // закрывает только пустое место — фон, поля между блоками, пустой сайдбар.
    if (t.closest('a,button,input,textarea,select,label,.blocklink')) return;
    if (t.closest('p,li,h1,h2,h3,h4,h5,h6,pre,code,table,td,th,blockquote,figure,img,.card')) return;
    closeOutline();
  });
  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape' && outlineOpen()) closeOutline();
  });

  // Тач + экранная клавиатура: `position:fixed` на iOS уезжает вверх и
  // надпись режима может лечь поверх набираемого текста. Пока фокус в
  // тексте, прячем её; ушёл фокус — возвращаем.
  (function modeFabOnScreenKeyboard() {
    var fab = $('#mode-btn');
    if (!fab) return;
    function coarse() {
      return !!(window.matchMedia && window.matchMedia('(pointer:coarse)').matches);
    }
    function inText(t) {
      return !!t && (t === editor || (t.classList && t.classList.contains('live-edit')) || t.isContentEditable === true);
    }
    document.addEventListener('focusin', function (e) {
      if (coarse() && inText(e.target)) fab.classList.add('hidden-for-kb');
    }, true);
    document.addEventListener('focusout', function (e) {
      if (coarse() && inText(e.target)) fab.classList.remove('hidden-for-kb');
    }, true);
  })();

  // ---------- палитры: быстрый переход, поиск, команды ----------

  var quickCache = null;
  function invalidateQuick() { quickCache = null; }
  function getQuick() {
    if (quickCache) return Promise.resolve(quickCache);
    return api('/api/quick').then(function (res) {
      var notes = (res.data && res.data.notes) || [];
      var files = (res.data && res.data.files) || [];
      quickCache = notes.map(function (n) { return { title: n.title, path: n.path, kind: 'note' }; })
        .concat(files.map(function (f) { return { title: f.name, path: f.path, dir: f.dir, kind: 'file' }; }));
      return quickCache;
    });
  }

  function fuzzy(q, s) {
    q = q.toLowerCase(); s = s.toLowerCase();
    if (!q) return 1;
    if (s.indexOf(q) === 0) return 100;
    if (s.indexOf(q) > 0) return 60;
    var i = 0;
    for (var k = 0; k < s.length && i < q.length; k++) if (s[k] === q[i]) i++;
    return i === q.length ? 20 : 0;
  }

  function palette(title, placeholder, rowsProvider, onPick) {
    var input = el('input', { type: 'text', placeholder: placeholder, class: 'qs-input', 'aria-label': title, 'data-autofocus': '' });
    input.setAttribute('role', 'combobox');
    input.setAttribute('aria-expanded', 'true');
    input.setAttribute('aria-controls', 'qs-list');
    var list = el('div', { class: 'qs-list', id: 'qs-list', role: 'listbox', 'aria-label': 'результаты' });
    var footer = el('div', { class: 'qs-foot muted small', text: '↑↓ выбор · Enter открыть · Esc закрыть' });
    var box = el('div', { class: 'qs' }, [input, list, footer]);
    var d = dialog(title, box, [{ label: 'закрыть' }]);
    var items = [], sel = 0, seq = 0;

    function render() {
      list.innerHTML = '';
      if (!items.length) {
        list.appendChild(el('div', { class: 'muted small', text: 'ничего не найдено' }));
        input.removeAttribute('aria-activedescendant');
        return;
      }
      items.forEach(function (it, i) {
        var b = el('button', {
          type: 'button', role: 'option', id: 'qs-opt-' + i,
          class: 'qs-item' + (i === sel ? ' sel' : ''), 'aria-selected': i === sel ? 'true' : 'false'
        });
        b.appendChild(el('span', { class: 'qs-t', html: it.html || '' }));
        if (it.sub) b.appendChild(el('span', { class: 'qs-p muted small', text: it.sub }));
        b.addEventListener('mousemove', function () { sel = i; paint(); });
        b.addEventListener('click', function () { pick(i); });
        list.appendChild(b);
      });
      paint();
    }
    function paint() {
      $$('.qs-item', list).forEach(function (b, i) {
        b.classList.toggle('sel', i === sel);
        b.setAttribute('aria-selected', i === sel ? 'true' : 'false');
      });
      input.setAttribute('aria-activedescendant', 'qs-opt-' + sel);
      var cur = $$('.qs-item', list)[sel];
      if (cur && cur.scrollIntoView) cur.scrollIntoView({ block: 'nearest' });
    }
    function pick(i) {
      var it = items[i];
      if (!it) return;
      d.close();
      onPick(it);
    }
    function refresh() {
      var my = ++seq;
      rowsProvider(input.value.trim()).then(function (rows) {
        if (my !== seq) return;                        // устаревший ответ
        items = rows;
        sel = 0;
        render();
      }).catch(function (e) { toast(title + ': ' + e.message, 'err'); });
    }
    input.addEventListener('input', refresh);
    input.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown') { e.preventDefault(); sel = Math.min(sel + 1, items.length - 1); paint(); }
      else if (e.key === 'ArrowUp') { e.preventDefault(); sel = Math.max(sel - 1, 0); paint(); }
      else if (e.key === 'Home') { e.preventDefault(); sel = 0; paint(); }
      else if (e.key === 'End') { e.preventDefault(); sel = Math.max(0, items.length - 1); paint(); }
      else if (e.key === 'Enter') { e.preventDefault(); pick(sel); }
    });
    refresh();
    return d;
  }

  function highlightMatch(text, q) {
    if (!q) return document.createTextNode(text);
    var low = text.toLowerCase(), ql = q.toLowerCase();
    var at = low.indexOf(ql);
    if (at < 0) return document.createTextNode(text);
    var frag = document.createDocumentFragment();
    frag.appendChild(document.createTextNode(text.slice(0, at)));
    frag.appendChild(el('mark', { text: text.slice(at, at + q.length) }));
    frag.appendChild(document.createTextNode(text.slice(at + q.length)));
    return frag;
  }

  function rowWithTitle(title, q, sub) {
    var html = el('span');
    html.appendChild(highlightMatch(title, q));
    return { html: html.innerHTML, sub: sub };
  }

  function quickSwitcher() {
    palette('Быстрый переход', 'имя заметки или файла…', function (q) {
      return getQuick().then(function (all) {
        return all.map(function (n) {
          var s = Math.max(fuzzy(q, n.title), fuzzy(q, n.path));
          return { n: n, s: s };
        }).filter(function (x) { return x.s > 0; })
          .sort(function (a, b) { return b.s - a.s; })
          .slice(0, 30)
          .map(function (x) {
            return Object.assign(rowWithTitle(x.n.title, q, x.n.path + (x.n.kind === 'file' ? ' · вложение' : '')), { path: x.n.path, kind: x.n.kind });
          });
      });
    }, function (it) {
      if (it.kind === 'file') { location.href = base + '/files/' + encPath(it.path); return; }
      loadNote(it.path);
      pushNoteURL(it.path, '', false);
    });
  }

  function searchDialog() {
    palette('Поиск по хранилищу', 'слово или фраза…', function (q) {
      if (!q) return Promise.resolve([]);
      return api('/api/search?q=' + encodeURIComponent(q)).then(function (res) {
        var hits = (res.data && res.data.hits) || [];
        return hits.map(function (h) {
          var sub = h.file ? 'файл · ' + h.path : (h.line ? 'строка ' + h.line + ' · ' + h.text : h.path);
          return Object.assign(rowWithTitle(h.title, q, sub), { url: h.url, path: h.path, line: h.line, file: h.file });
        });
      });
    }, function (it) {
      if (it.file) { location.href = it.url; return; }
      loadNote(it.path, { hash: it.line ? '#L' + it.line : '' });
      pushNoteURL(it.path, it.line ? '#L' + it.line : '', false);
    });
  }

  var keymap = {
    KeyN: { label: 'Новая заметка', write: true, run: function () { createNote(''); } },
    KeyO: { label: 'Быстрый переход', run: quickSwitcher },
    KeyP: { label: 'Палитра команд', run: commandPalette },
    ShiftKeyF: { label: 'Поиск по хранилищу', run: searchDialog },
    // KeyS обрабатывается отдельно в общем обработчике: в правке блока это
    // «сохранить и закрыть», иначе — save(true).
    KeyE: { label: 'Чтение/правка', write: true, note: true, run: function () { showMode(current.mode === 'edit' ? 'read' : 'edit'); } },
    KeyB: { label: 'Жирный', write: true, note: true, edit: true, run: function () { fmt('b'); } },
    KeyI: { label: 'Курсив', write: true, note: true, edit: true, run: function () { fmt('i'); } },
    KeyK: { label: 'Ссылка', write: true, note: true, edit: true, run: function () { fmt('link'); } },
    KeyW: { label: 'Закрыть вкладку', note: true, run: function () { closeTab(current.path); } },
    Slash: { label: 'Поиск (Ctrl+/)', run: searchDialog }
  };

  function fmt(kind) {
    if (!canEdit()) return;
    if (current.mode !== 'edit') showMode('edit');
    var bar = $('#fmtbar');
    if (bar) {
      var b = bar.querySelector('button[data-fmt="' + (kind === 'link' ? 'link' : kind) + '"]');
      if (b) { b.click(); return; }
    }
    if (kind === 'highlight' && !bar) applyHighlight(null);
  }

  function commandPalette() {
    var acts = [
      { label: 'Новая заметка', write: true, run: function () { createNote(''); } },
      { label: 'Новая папка', write: true, run: function () { createFolder(''); } },
      { label: 'Переключить чтение/правку', write: true, note: true, run: function () { showMode(current.mode === 'edit' ? 'read' : 'edit'); } },
      { label: 'Переименовать текущую заметку', write: true, note: true, run: function () {
        var li = treeEl && treeEl.querySelector('li[data-p="' + cssEscape(current.path) + '"]');
        if (li) startRename(li, current.path, false);
      } },
      { label: 'Переместить текущую заметку', write: true, note: true, run: function () { moveDialog(current.path, false); } },
      { label: 'Дублировать текущую заметку', write: true, note: true, run: function () { duplicate(current.path); } },
      { label: 'Скачать текущую заметку', note: true, run: function () { downloadPath(current.path); } },
      { label: 'Скопировать ссылку на текущую заметку', note: true, run: function () { copyLink(current.path); } },
      { label: 'Скопировать путь', note: true, run: function () { copyPath(current.path); } },
      { label: 'Обновить дерево', run: function () { refreshTree(); } },
      { label: 'Свернуть все папки', run: function () { openSet = {}; saveOpen(); refreshTree(); } },
      { label: 'Быстрый переход (Ctrl+O)', run: quickSwitcher },
      { label: 'Поиск по тексту (Ctrl+Shift+F)', run: searchDialog },
      { label: 'Вернуть закрытую вкладку', run: reopenTab },
      { label: 'Закрыть текущую вкладку (Ctrl+W)', note: true, run: function () { closeTab(current.path); } },
      { label: 'Строка состояния: показать/скрыть', note: true, run: function () {
        var bar = $('#statusbar');
        if (!bar) return;
        var off = bar.style.display === 'none';
        bar.style.display = off ? '' : 'none';
        try { localStorage.setItem('pixie.vault.statusbar', off ? 'on' : 'off'); } catch (e) { /* приватный режим */ }
      } },
      { label: 'Корзина', trash: true, run: function () { location.href = base + '/trash'; } }
    ].filter(function (a) {
      if (a.write && !caps.write) return false;
      if (a.trash && !caps.readTrash) return false;
      if (a.note && !shell) return false;
      return true;
    });
    palette('Команды', 'что сделать…', function (q) {
      return Promise.resolve(acts.filter(function (a) {
        return !q || fuzzy(q, a.label) > 0;
      }).map(function (a) { return Object.assign(rowWithTitle(a.label, q, ''), { run: a.run }); }));
    }, function (it) { it.run(); });
  }

  // ---------- клавиатура ----------

  function shortcutLabel(code) {
    var mac = navigator.platform && /Mac|iPhone|iPad/.test(navigator.platform);
    return (mac ? '⌘' : 'Ctrl+') + code.replace(/^Key/, '').replace(/^Digit/, '');
  }

  document.addEventListener('keydown', function (e) {
    var mod = e.ctrlKey || e.metaKey;
    if (!mod) return;
    var code = (e.code || '');
    if (!code) return;
    var combo = e.shiftKey ? 'Shift' + code : code;
    var entry = keymap[combo] || keymap[code];
    if (!entry) return;
    if (entry.write && !caps.write) { e.preventDefault(); toast('Только чтение', 'err'); return; }
    if (entry.note && !shell) return;
    // Ctrl/⌘+S в правке блока: сохранить блок и вернуться в чтение.
    // CodeMirror свою привязку отправляет через onSave; здесь — страховка
    // на случай, когда фокус ушёл из редактора.
    if (code === 'KeyS' && !e.shiftKey && inlineEdit && current.mode === 'edit') {
      e.preventDefault();
      commitInlineEdit(true);
      return;
    }
    if (code === 'KeyS' && !e.shiftKey) {
      e.preventDefault();
      save(true);
      return;
    }
    if (entry.edit && (!canEdit() || current.mode !== 'edit')) {
      if (!canEdit()) { e.preventDefault(); toast('Только чтение', 'err'); return; }
    }
    e.preventDefault();
    entry.run();
  }, false);

  // ---------- сессия ----------

  // Спрашиваем сервер, кто мы. Нужно из-за вкладок: пока человек логинился в
  // соседней, эта осталась «гостем», и у него были бы кнопки, дающие 403.
  function syncSession() {
    return api('/api/session', { noAuthRedirect: true }).then(function (res) {
      if (res.code !== 200 || !res.data || !res.data.ok) return;
      applyCaps(res.data.capabilities);
      var c = res.data.capabilities || {};
      var writes = c.write;
      // Если сервер говорит «нельзя», убираем элементы правки, которые HTML
      // успел нарисовать по старым правам (гость → владелец и наоборот).
      if (!writes) {
        ['#mode-btn', '#fmtbar', '#sb-new'].forEach(function (sel) {
          var n = $(sel); if (n) n.remove();
        });
        makeTitleStatic();
        // «⋯» не убираем: у гостя это меню только для чтения
        // (открыть/скопировать ссылку/путь), а не действие записи.
        var st = statusEl && statusEl();
        if (st) setStatus('только чтение', 'readonly');
      } else if (titleInput) {
        titleInput.readOnly = false;
      }
    }).catch(function () { /* офлайн — работаем с тем, что дала разметка */ });
  }

  // ---------- инициализация ----------

  function init() {
    // Подтверждение опасных форм. Атрибут data-confirm вместо onsubmit:
    // инлайновые обработчики запрещены CSP (script-src без unsafe-inline),
    // поэтому прежний confirm() в корзине молча не срабатывал.
    document.addEventListener('submit', function (e) {
      var f = e.target;
      var msg = f && f.getAttribute && f.getAttribute('data-confirm');
      if (msg && !window.confirm(msg)) {
        e.preventDefault();
        e.stopPropagation();
      }
    }, true);

    if (noteEl) {
      addBlockLinks(noteEl);
      addBlockLinkUI();
      initTitle();
      initStatusBar();
      if (editor) undoReset(editor.value);
      if (current.path) openTab(current.path);
      var hash = location.hash, ready = Promise.resolve();
      if (editor) {
        ['input', 'change'].forEach(function (ev) { editor.addEventListener(ev, markDirty); });
        editor.addEventListener('input', autoGrowEditor);
        editor.addEventListener('input', closeHLPalette);
        editor.addEventListener('blur', closeHLPalette);
        window.addEventListener('resize', function () { if (isSourceEdit()) autoGrowEditor(); });
        editor.addEventListener('paste', function (e) {
          var files = e.clipboardData && e.clipboardData.files;
          if (files && files.length) { e.preventDefault(); uploadFiles(files); }
        });
        editor.addEventListener('dragover', function (e) {
          if (e.dataTransfer && [].indexOf.call(e.dataTransfer.types, 'Files') >= 0) { e.preventDefault(); editor.classList.add('dropzone'); }
        });
        editor.addEventListener('dragleave', function () { editor.classList.remove('dropzone'); });
        editor.addEventListener('drop', function (e) {
          if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
            e.preventDefault(); editor.classList.remove('dropzone'); uploadFiles(e.dataTransfer.files);
          }
        });
        editor.addEventListener('keydown', function (e) {
          if (e.key === 'Tab') {
            e.preventDefault();
            var v = editor.value, a = editor.selectionStart, z = editor.selectionEnd;
            if (e.shiftKey) {
              var before = v.lastIndexOf('\n', a - 1) + 1;
              if (v.substr(before, 2) === '  ') {
                editor.value = v.slice(0, before) + v.slice(before + 2);
                editor.selectionStart = editor.selectionEnd = Math.max(before, a - 2);
              }
            } else {
              editor.value = v.slice(0, a) + '  ' + v.slice(z);
              editor.selectionStart = editor.selectionEnd = a + 2;
            }
            markDirty();
          }
        });
      }
      noteEl.addEventListener('dragover', function (e) {
        if (e.dataTransfer && [].indexOf.call(e.dataTransfer.types, 'Files') >= 0) { e.preventDefault(); noteEl.classList.add('dropzone'); }
      });
      noteEl.addEventListener('dragleave', function () { noteEl.classList.remove('dropzone'); });
      noteEl.addEventListener('drop', function (e) {
        if (e.dataTransfer && e.dataTransfer.files && e.dataTransfer.files.length) {
          e.preventDefault(); noteEl.classList.remove('dropzone'); dropOnRead(e.dataTransfer.files);
        }
      });
      if (editor) {
        var modeBtn = $('#mode-btn');
        if (modeBtn) modeBtn.addEventListener('click', cycleMode);
        // «Сохранить»: сохранить текст и уйти в чтение.
        var saveBtn = $('#save-btn');
        if (saveBtn) {
          saveBtn.addEventListener('click', function (e) {
            e.preventDefault();
            if (!canEdit()) return;
            if (wholeOpen()) { closeWholeEditor(true, true); return; }
            save(true).then(function () { showMode('read'); });
          });
        }
        // Кнопки «сохранить» больше нет: сохранение автоматическое (debounce
        // 1.2 с) и по Ctrl+S; кнопка только дублировала статус.
        // Живая правка: тап по блоку открывает его markdown на месте.
        noteEl.addEventListener('click', onLiveClick);
        // Тап мимо открытой правки фиксирует её, даже если браузер не прислал
        // blur (iOS после программной прокрутки). Если тапнули по блоку —
        // после перерисовки сразу откроем именно его.
        document.addEventListener('pointerdown', function (e) {
          if (!liveState.ta) return;
          var t = e.target;
          if (t && t.closest && t.closest('textarea.live-edit')) return;
          if (t && t.closest && t.closest('[data-line]') && !t.closest('a, button, input, label')) {
            var blk = t.closest('[data-line]');
            liveState.pending = Number((blk.getAttribute('data-line') || '0-0').split('-')[0]);
          }
          finishLiveEdit();
        }, true);
        // Клик мимо правки (CodeMirror): сохранить и уйти в чтение.
        document.addEventListener('click', onOutsideClick);
        initFormatBar();
        var params = new URLSearchParams(location.search);
        if (params.get('edit') === '1') {
      document.body.classList.add('edit-mode');
      ready = Promise.resolve(showMode('edit', true));
    }
        if (params.get('rename') === '1' && treeEl) {
          var li = treeEl.querySelector('li[data-p="' + cssEscape(current.path) + '"]');
          if (li) startRename(li, current.path, false);
        }
      }
      // Якорь применяем после отрисовки: в живой правке разметка приходит
      // из /api/preview асинхронно, и flash по старому DOM терялся.
      if (hash) ready.then(function () { applyAnchor(hash); });
      setStatus(caps.write ? 'сохранено' : 'только чтение', caps.write ? 'ok' : 'readonly');
    }

    // вкладки: начальная синхронизация
    if (shell && current.path) renderTabs();

    // кнопка «☰», шторка, фильтр дерева
    (function drawer() {
      var btn = $('#navbtn'), scrim = $('#scrim');
      function narrow() { return window.matchMedia('(max-width:820px)').matches; }
      function visible() { return narrow() ? body.classList.contains('nav-open') : !body.classList.contains('sb-hidden'); }
      function syncAria() { if (btn) btn.setAttribute('aria-expanded', visible() ? 'true' : 'false'); }
      if (btn) btn.addEventListener('click', function () {
        if (narrow()) body.classList.toggle('nav-open');
        else body.classList.toggle('sb-hidden');
        syncAria();
        if (sb) sb.setAttribute('aria-hidden', visible() ? 'false' : 'true');
      });
      if (scrim) scrim.addEventListener('click', function () {
        body.classList.remove('nav-open');
        syncAria();
        if (sb) sb.setAttribute('aria-hidden', 'true');
      });
      if (sb) sb.addEventListener('click', function (e) {
        if (e.target.closest('a.row') && narrow()) { body.classList.remove('nav-open'); syncAria(); }
      });
    })();

    // Ширина сайдбара: тянем правую границу, значение живёт в cookie —
    // серверных записей нет, поэтому работает и у гостя. На телефоне
    // сайдбар — шторка, ресайз скрыт CSS.
    (function sidebarWidth() {
      var res = $('#sb-resizer');
      if (!res) return;
      function clamp(w) { return Math.max(200, Math.min(480, w)); }
      function apply(w) { document.documentElement.style.setProperty('--sbw', clamp(w) + 'px'); }
      function save(w) {
        try { document.cookie = 'pixie_sbw=' + clamp(w) + ';path=/;max-age=31536000;SameSite=Lax'; } catch (e) { /* cookie off */ }
      }
      function currentWidth() {
        return sb ? sb.getBoundingClientRect().width : 272;
      }
      var m = document.cookie.match(/(?:^|;\s*)pixie_sbw=(\d+)/);
      if (m) apply(Number(m[1]));
      var startX = 0, startW = 0, dragging = false;
      function onMove(e) {
        if (!dragging) return;
        apply(startW + (e.clientX - startX));
        e.preventDefault();
      }
      function onUp() {
        if (!dragging) return;
        dragging = false;
        document.removeEventListener('pointermove', onMove);
        document.removeEventListener('pointerup', onUp);
        document.removeEventListener('pointercancel', onUp);
        save(currentWidth());
      }
      res.addEventListener('pointerdown', function (e) {
        if (e.button !== 0) return;
        dragging = true;
        startX = e.clientX;
        startW = currentWidth();
        try { res.setPointerCapture(e.pointerId); } catch (err) { /* старые Safari */ }
        document.addEventListener('pointermove', onMove);
        document.addEventListener('pointerup', onUp);
        document.addEventListener('pointercancel', onUp);
        e.preventDefault();
      });
      res.addEventListener('keydown', function (e) {
        var w = currentWidth();
        if (e.key === 'ArrowLeft') apply(w - 16);
        else if (e.key === 'ArrowRight') apply(w + 16);
        else return;
        e.preventDefault();
        save(currentWidth());
      });
    })();

    // sticky-панель форматирования держится на CSS (#fmtbar), отдельный
    // обработчик прокрутки больше не нужен.

    if (treeEl && !treeLoaded) {
      // первичное дерево уже отрисовано сервером
      treeLoaded = true;
      applyTreeFilter();
      api('/api/tree' + (activePath ? '?active=' + encodeURIComponent(activePath) : ''))
        .then(function (res) { if (res.data && res.data.ok) treeData = res.data.tree || []; });
    }
  }

  // ---------- тема оформления ----------
  // Выбор уходит на сервер и привязан к аккаунту (theme.go), поэтому тема
  // переживает перезагрузку и доступна с другого устройства. Страницу
  // перекрашиваем сразу, без перезагрузки: data-theme + meta theme-color.
  (function themes() {
    var btn = $('#theme-btn'), menu = $('#theme-menu');
    if (!btn || !menu) return;

    function close() {
      menu.hidden = true;
      btn.setAttribute('aria-expanded', 'false');
    }
    // Цвет строки статуса берём у самой кнопки (data-theme-color из
    // themeDefs), чтобы список тем не дублировался ещё и в этом файле.
    function apply(theme) {
      document.documentElement.setAttribute('data-theme', theme);
      var color = '';
      $$('button[data-theme-opt]', menu).forEach(function (b) {
        var on = b.value === theme;
        b.setAttribute('aria-checked', on ? 'true' : 'false');
        if (on) color = b.getAttribute('data-theme-color') || '';
      });
      var meta = document.querySelector('meta[name="theme-color"]');
      if (meta && color) meta.setAttribute('content', color);
      close();
    }

    // Без JS форма отправится обычным POST и вернёт на ту же страницу;
    // с JS — fetch, чтобы не терять позицию в длинной заметке.
    var next = $('input[name="next"]', menu);
    if (next) next.value = location.pathname + location.search;

    btn.addEventListener('click', function (e) {
      e.stopPropagation();
      if (menu.hidden) {
        menu.hidden = false;
        btn.setAttribute('aria-expanded', 'true');
      } else {
        close();
      }
    });
    document.addEventListener('click', function (e) {
      if (!menu.hidden && !menu.contains(e.target) && e.target !== btn) close();
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape' && !menu.hidden) { close(); btn.focus(); }
    });

    menu.addEventListener('click', function (e) {
      var opt = e.target.closest('button[data-theme-opt]');
      if (!opt) return;
      e.preventDefault();
      var theme = opt.value;
      var body = new URLSearchParams();
      body.set('theme', theme);
      fetch(menu.getAttribute('action'), {
        method: 'POST', body: body, credentials: 'same-origin',
        headers: { 'X-Pixie-Async': '1' }
      }).then(function (res) {
        if (!res.ok) throw new Error('HTTP ' + res.status);
        apply(theme);
      }).catch(function () {
        try { HTMLFormElement.prototype.submit.call(menu); } catch (err) { menu.submit(); }
      });
    });
  })();

  init();
  syncSession();
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'visible') syncSession();
  });

  // ---------- экспорт для отладки и тестов ----------
  // Чекбокс задачи: в правке меняем один символ в #editor.value (дальше
  // обычное автосохранение), в чтении — /api/task, затем подтягиваем mod и
  // локальную копию, иначе следующее сохранение ловит ложный конфликт.
  function toggleTask(cb) {
    if (!cb || !editor) return false;
    var n = Number(cb.getAttribute('data-task'));
    if (!isFinite(n) || n < 0) return false;
    var want = !!cb.checked;
    if (!canEdit()) {
      cb.checked = !want;
      toast('Только чтение: задачу не изменить', 'err');
      return true;
    }
    var lines = editor.value.split('\n'), count = 0, idx = -1;
    for (var i = 0; i < lines.length; i++) {
      if (/^\s*(?:[-+*]|\d+[.)])\s+\[[ xX]\]/.test(lines[i])) {
        if (count === n) { idx = i; break; }
        count++;
      }
    }
    if (idx < 0) return false;
    function applyLocal() {
      lines[idx] = lines[idx].replace(/\[[ xX]\]/, want ? '[x]' : '[ ]');
      editor.value = lines.join('\n');
    }
    if (current.mode === 'edit' || inlineEdit) {
      applyLocal();
      markDirty();
      return true;
    }
    var fd = new URLSearchParams();
    fd.set('path', current.path);
    fd.set('n', String(n));
    fd.set('checked', want ? '1' : '0');
    fetch(base + '/api/task', {
      method: 'POST', credentials: 'same-origin',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: fd
    }).then(function (r) {
      if (!r.ok) throw new Error('HTTP ' + r.status);
      return r.json();
    }).then(function (j) {
      if (j && j.mod) {
        current.mod = String(j.mod);
        if (editor) editor.setAttribute('data-mod', current.mod);
      }
      applyLocal();
      setStatus('сохранено', 'ok');
    }).catch(function () {
      cb.checked = !want;
      toast('задача: не удалось сохранить', 'err');
    });
    return true;
  }

  window.vault = {
    api: api, toast: toast, copyText: copyText, dialog: dialog, openCtx: openCtx,
    loadNote: loadNote, save: save, renderRead: renderRead, showMode: showMode,
    createNote: createNote, createFolder: createFolder, refreshTree: refreshTree,
    quickSwitcher: quickSwitcher, searchDialog: searchDialog, commandPalette: commandPalette,
    openTab: openTab, closeTab: closeTab, reopenTab: reopenTab, uploadFiles: uploadFiles,
    toggleTask: toggleTask,
    state: function () {
      return {
        path: current.path, mod: current.mod, rev: current.rev, dirty: current.dirty,
        saving: current.saving, conflict: !!current.conflict, mode: current.mode, seq: current.seq
      };
    },
    keymap: keymap
  };
})();
