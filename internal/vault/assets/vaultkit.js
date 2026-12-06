// vaultkit.js — чистые куски клиента vault без DOM и сети.
//
// Здесь живёт то, что проверяется тестом в Go (запуск node):
//   * blockMap()   — карта «видимый текст блока ↔ смещения в исходнике»:
//                    разбор инлайн-разметки, префиксы списков и цитат,
//                    ограждения блока кода, метка ^id;
//   * applyEdit()  — точечная правка исходника по карте (inlineApplyDiff);
//   * splitSides() — разрез блока по каретке для Ctrl/⌘+Enter: какая часть
//                    текста и разметки уходит в новый абзац;
//   * diffLines()  — построчное сравнение снимка с текущим текстом.
//
// У строки с кареткой теги показаны исходным текстом (маркер списка, знак
// цитаты, ограждение, открывающая и закрывающая разметка); остальные строки
// блока остаются отрисованными. Соседние строки стерегут незакрытую разметку,
// чтобы тег со знаком списка не превратил строку в пункт списка.
//
// Файл — обычный script без модулей: его отдаёт сервер вместе с vault.js и
// запускает node в тестах (internal/vault/vaultjs_test.go).
(function (root) {
  'use strict';

  // ---------- строки ----------

  // Абсолютные смещения начал всех строк: starts[i] — начало (i+1)-й строки.
  function lineStarts(text) {
    var starts = [0];
    for (var i = 0; i < text.length; i++) if (text.charAt(i) === '\n') starts.push(i + 1);
    return starts;
  }

  // Символ может открыть разметку (вокруг него ставится тег).
  function isOpenTag(ch, ch2) {
    return ch === '*' || ch === '_' || ch === '~' || ch === '=' || (ch === '[' && ch2 !== '[');
  }
  // Символ может закрыть разметку.
  function isCloseTag(ch, ch2) {
    return ch === '*' || ch === '_' || ch === '~' || ch === '=' || (ch === ']' && ch2 !== ']');
  }

  // ---------- куски строки, которые не правятся ----------

  // Начало строки исходника, которое остаётся тегом: ограждение блока кода
  // (``` и язык), маркер списка («- », «1. », «- [ ] »), знак цитаты ("> ").
  // end — где кончается тег, before — что видно перед остальной строкой.
  function affix(line, kind, isHeading) {
    if (isHeading) {
      var hm = /^(#{1,6}\s+)/.exec(line);
      return hm ? { start: 0, end: hm[1].length, before: hm[1] } : { start: 0, end: 0, before: '' };
    }
    if (kind === 'CODE') {
      var cm = /^(\s*)(`{3,}|~{3,})([^`]*)$/.exec(line);
      return cm ? { start: 0, end: cm[0].length, before: cm[0] } : { start: 0, end: 0, before: '' };
    }
    if (kind === 'LI') {
      var lm = /^(\s*)([-+*]|\d+[.)])(\s+)(\[[ xX]\]\s+)?/.exec(line);
      if (!lm) {
        var ind = /^\s*/.exec(line)[0];
        return { start: ind.length, end: ind.length, before: ind };
      }
      return { start: 0, end: lm[0].length, before: lm[0] };
    }
    if (kind === 'BQ') {
      var qm = /^(\s*(?:>\s?)+)/.exec(line);
      if (!qm) {
        var ind2 = /^\s*/.exec(line)[0];
        return { start: ind2.length, end: ind2.length, before: ind2 };
      }
      return { start: 0, end: qm[1].length, before: qm[1] };
    }
    return { start: 0, end: 0, before: '' };
  }

  // Хвост строки, который не текст: метка блока « ^id» и закрывающие решётки
  // заголовка. Возвращает длину видимой части (без хвоста).
  function tailCut(text) {
    var cut = text.length;
    var idm = /\s+\^[A-Za-z0-9_-]+\s*$/.exec(text);
    if (idm) cut = idm.index;
    var hs = /\s+#+\s*$/.exec(text);
    if (hs && hs.index < cut) cut = hs.index;
    return cut;
  }

  // ---------- блочная разметка ----------

  // Для каждой строки заметки — первая строка блока, в котором она лежит
  // (1-based): строки блока соединены одиночным \n, на границе блоков —
  // пустая строка. По этой нумерации решается, где тег открывает блок
  // и его можно снять (иначе «- » превратился бы в маркер списка)
  // или вставить (результат должен отрисоваться так же).
  function blockOwners(lines, start, end) {
    var owners = new Array(lines.length);
    var b;
    for (b = start - 2; b >= 0; b--) {
      var cutBefore = b + 1 <= end - 1 && lines[b].trim() === '';
      owners[b] = cutBefore ? b + 1 : owners[b + 1];
    }
    for (var f = end; f < lines.length; f++) {
      var cutAfter = f - 1 >= start - 1 && lines[f - 1].trim() === '';
      owners[f] = cutAfter ? f + 1 : owners[f - 1];
    }
    owners[start - 1] = start;
    owners[end - 1] = start;
    return owners;
  }

  function firstTok(e) { return e.tokens.length ? e.tokens[0] : null; }
  function lastTok(e) { return e.tokens.length ? e.tokens[e.tokens.length - 1] : null; }
  function body(e) { return e.line.slice(e.pre.end); }

  // Может ли строка открыть блочную разметку (список, цитату) в начале.
  function opensLine(e) {
    return !!body(e).trim() && isOpenTag(e.plain.charAt(0), e.plain.charAt(1));
  }

  // Карта блока. opt:
  //   lines            — все строки заметки;
  //   offsets          — lineStarts(текст файла);
  //   start, end       — data-line блока (1-based, включительно);
  //   kind             — 'LI' | 'BQ' | 'CODE' | 'P';
  //   isHeading        — блок — заголовок;
  //   parse(text,abs)  — разбор видимого текста: [{text,src[,raw]}] или null;
  //   dom              — видимый текст блока из DOM, строки;
  //   caret            — номер строки блока с кареткой (0-based) или -1;
  //   atoms, rawAtoms  — отрисованных формул/картинок и сколько их ожидает
  //                      разбор; при расхождении карту не строим.
  // Возвращает {plain, map, endSrc, raws, tags} или null:
  //   plain — видимый текст блока, \n между строками;
  //   map   — смещение в файле каждого символа plain;
  //   tags  — по строкам: сколько тегов открыто и закрыто вокруг неё; клиент
  //           рисует их исходным текстом только у строки с кареткой.
  function blockMap(opt) {
    var lines = opt.lines || [];
    var start = opt.start | 0, end = opt.end | 0;
    if (start < 1 || end < start || end > lines.length) return null;
    var offsets = opt.offsets || lineStarts(lines.join('\n'));
    var caret = opt.caret == null ? -1 : opt.caret;
    var kind = opt.kind || 'P';
    var entries = [], raws = [], i, k;
    for (var n = start; n <= end; n++) {
      var line = lines[n - 1];
      var abs = offsets[n - 1];
      if (abs == null) return null;
      var pre = affix(line, kind, !!opt.isHeading);
      var visible = line.slice(pre.end);
      var cut = tailCut(visible);
      visible = visible.slice(0, cut);
      var parsed = opt.parse(visible, abs + pre.end);
      if (!parsed) return null;
      var e = { line: line, abs: abs, pre: pre, plain: '', tokens: [] };
      for (i = 0; i < parsed.length; i++) {
        e.plain += parsed[i].text;
        e.tokens.push(parsed[i]);
        if (parsed[i].raw) raws.push(parsed[i].text);
      }
      entries.push(e);
    }
    if (opt.atoms != null && opt.atoms !== raws.length) return null;
    // DOM: строки блока в видимом тексте.
    var dom = opt.dom;
    if (dom) {
      if (dom.length !== entries.length) return null;
      for (i = 0; i < entries.length; i++) if (dom[i] !== entries[i].plain) return null;
    }

    // Теги по строкам: открывающие — в начале строки, закрывающие — в конце.
    var opens = [], closes = [];
    for (i = 0; i < entries.length; i++) { opens.push([]); closes.push([]); }
    var owners = blockOwners(lines, start, end);
    var shown = caret >= 0;
    for (i = 0; i < entries.length; i++) {
      var en = entries[i], lineNo = start + i;
      var isCaret = shown && i === caret;
      if (en.pre.before && (kind !== 'P' || opt.isHeading)) closes[i].push(en.pre.before);
      // Маркер блока («- », «1. », «- [ ] »): снимается только у первой
      // строки блока — у соседних он держит пункт в списке.
      if ((kind === 'LI' || opt.isHeading) && owners[lineNo - 1] === lineNo) {
        closes[i].push(en.line.slice(0, en.pre.end));
      }
      // Закрывающая разметка в начале строки, открытая в предыдущей: при
      // показе тегов её надо закрыть в начале строки с кареткой.
      if (isCaret && atStart && i > 0 && opensLine(entries[i - 1])) {
        var prevTail = entries[i - 1].plain;
        if (prevTail && /[*_~=]$/.test(prevTail.charAt(prevTail.length - 1))) {
          opens[i].push(prevTail.charAt(prevTail.length - 1));
        }
      }
      var indented = en.pre.before.length > 0 && en.pre.before.trim() === '';
      var atStart = opensLine(en);
      if (atStart && owners[lineNo - 1] === lineNo) {
        opens[i].push(en.plain.charAt(0));
      } else if (isCaret && atStart && (indented || owners[lineNo - 1] === lineNo)) {
        opens[i].push(en.plain.charAt(0));
      }
      if (en.plain.length && isCloseTag(en.plain.charAt(en.plain.length - 1), '')) {
        var closed = true;
        if (shown && !isCaret) {
          // Блочный тег между соседними строками: открыт слева — закрыть;
          // открыт справа — не закрывать, строка разметку не заканчивает.
          if (atStart) {
            var u = i - 1;
            while (u >= 0 && body(entries[u]).trim() !== '') u--;
            if (u >= 0) closed = false;
          }
        }
        if (closed) closes[i].push(en.plain.charAt(en.plain.length - 1));
      }
    }

    // Сборка plain и карты.
    var plain = '', map = [];
    for (i = 0; i < entries.length; i++) {
      var ei = entries[i];
      plain += ei.plain;
      for (k = 0; k < ei.tokens.length; k++) {
        for (var c = 0; c < ei.tokens[k].text.length; c++) map.push(ei.tokens[k].src + c);
      }
      if (i < entries.length - 1) {
        plain += '\n';
        map.push(ei.abs + ei.line.length);
      }
    }
    return {
      plain: plain, map: map, endSrc: offsets[end - 1] + lines[end - 1].length,
      raws: raws, opens: opens, closes: closes, entries: entries
    };
  }

  // ---------- точечная правка ----------

  function mapSrcAt(cm, idx) {
    if (idx < 0) return cm.map.length ? cm.map[0] : cm.endSrc;
    if (idx < cm.map.length) return cm.map[idx];
    return cm.endSrc;
  }
  function mapSrcEnd(cm, idx) {
    if (idx <= 0) return mapSrcAt(cm, 0);
    return mapSrcAt(cm, idx - 1) + 1;
  }

  // Правка: old — прежний видимый текст блока, next — новый. Разница считается
  // по общему началу/концу, в файл уходит только она; неизменённый текст
  // остаётся байт-в-байт. Возвращает {src, a, b, inserted} или null, если
  // текст не менялся.
  function editRange(cm, old, next) {
    if (!cm) return null;
    if (old === next) return null;
    var p = 0, s = 0;
    while (p < old.length && p < next.length && old.charAt(p) === next.charAt(p)) p++;
    while (s < old.length - p && s < next.length - p &&
      old.charAt(old.length - 1 - s) === next.charAt(next.length - 1 - s)) s++;
    var oldEnd = old.length - s, newEnd = next.length - s;
    var a = mapSrcAt(cm, p);
    var b = oldEnd > p ? mapSrcEnd(cm, oldEnd) : a;
    if (b < a) b = a;
    return { a: a, b: b, inserted: next.slice(p, newEnd) };
  }

  function applyEdit(src, range) {
    if (!range) return src;
    return src.slice(0, range.a) + range.inserted + src.slice(range.b);
  }

  // ---------- разрез блока по каретке ----------

  // Куда уйдёт граница разреза, если каретка стоит внутри тега: сразу после
  // закрывающего символа (для «[…](адрес)» и «*…*» и т.п.), чтобы разметка
  // осталась целой. tokens — разбор строки, pos — номер символа в plain.
  function boundary(tokens, pos) {
    var off = 0;
    for (var i = 0; i < tokens.length; i++) {
      var t = tokens[i];
      var end = off + t.text.length;
      if (pos > off && pos < end) return end;
      off = end;
    }
    return pos;
  }

  // Разрез строки на две части: до границы и после (без пробелов по краям).
  // Возвращает {left, right} в видимом тексте.
  function splitLine(text, pos) {
    var left = text.slice(0, pos).replace(/\s+$/, '');
    var right = text.slice(pos).replace(/^\s+/, '');
    return { left: left, right: right };
  }

  // ---------- сравнение ----------

  // Построчное сравнение: общий префикс и общий хвост, между ними — удалённые
  // и добавленные строки. Не квадратичный: на заметке в 5000 строк то же
  // время, что и на 50. Возвращает [{type:'same'|'del'|'add', text}] плюс
  // поля added/deleted с числами.
  function diffLines(base, cur) {
    var a = String(base == null ? '' : base).split('\n');
    var b = String(cur == null ? '' : cur).split('\n');
    var p = 0, s = 0;
    while (p < a.length && p < b.length && a[p] === b[p]) p++;
    while (s < a.length - p && s < b.length - p && a[a.length - 1 - s] === b[b.length - 1 - s]) s++;
    var out = [], i;
    for (i = 0; i < p; i++) out.push({ type: 'same', text: a[i] });
    var del = a.length - p - s, add = b.length - p - s;
    for (i = p; i < a.length - s; i++) out.push({ type: 'del', text: a[i] });
    for (i = p; i < b.length - s; i++) out.push({ type: 'add', text: b[i] });
    for (i = b.length - s; i < b.length; i++) out.push({ type: 'same', text: b[i] });
    out.added = add;
    out.deleted = del;
    return out;
  }

  var kit = {
    lineStarts: lineStarts, affix: affix, tailCut: tailCut, blockOwners: blockOwners,
    blockMap: blockMap, mapSrcAt: mapSrcAt, mapSrcEnd: mapSrcEnd, editRange: editRange,
    applyEdit: applyEdit, boundary: boundary, splitLine: splitLine, diffLines: diffLines
  };
  if (typeof module !== 'undefined' && module.exports) module.exports = kit;
  if (root) root.vaultkit = kit;
})(typeof window !== 'undefined' ? window : this);
