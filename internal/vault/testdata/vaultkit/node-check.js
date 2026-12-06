'use strict';

// node-check.js — прогон чистых функций vaultkit.js в тестах Go.
//
//   node node-check.js <vaultkit.js> <cases.json>
//
// cases.json — массив случаев:
//   {"name","func","args","want"}   — kit[func](...args) === want
//   {"name","script","want"}        — new Function("kit", script)(kit)
//                                     (script — тело функции с return)
//   {"want":"ошибка"}               — вызов обязан бросить
// Если у случая есть note/map/edit, скрипт получает NOTE, parse (разбор
// инлайн-разметки как в vault.js), cm (карта блока) и out (результат
// правки editRange + applyEdit).
const fs = require('fs');

const kit = require(process.argv[2]);
const cases = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));

const PARSE = `
function parse(s, base) {
  var out = [], i = 0;
  function push(text, src) { if (text) out.push({ text: text, src: src }); }
  function rec(a, b) {
    var sub = parse(s.slice(a, b), base + a);
    if (!sub) return false;
    out = out.concat(sub);
    return true;
  }
  var NL = String.fromCharCode(10), BT = String.fromCharCode(96);
  while (i < s.length) {
    var ch = s[i];
    if (ch === '\\\\' && i + 1 < s.length) { push(s[i + 1], base + i + 1); i += 2; continue; }
    if (ch === BT) {
      var j = s.indexOf(BT, i + 1);
      if (j < 0) return null;
      push(s.slice(i + 1, j), base + i + 1); i = j + 1; continue;
    }
    if (ch === '=' && s[i + 1] === '=') {
      var j2 = s.indexOf('==', i + 2);
      if (j2 < 0) return null;
      var inner = s.slice(i + 2, j2), off = 0;
      var em = inner.match(/^([\\u{1F300}-\\u{1FAFF}\\u26AA\\u26AB])\\uFE0F?\\s?/u);
      if (em) { off = em[0].length; inner = inner.slice(off); }
      push(inner, base + i + 2 + off); i = j2 + 2; continue;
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
      var close = s.indexOf(']', i + 1);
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
    if (ch === '*' || ch === '_' || ch === '~') {
      var dbl = s.substr(i, 2) === ch + ch;
      var mark = dbl ? ch + ch : ch;
      var end = s.indexOf(mark, i + mark.length);
      if (end < 0) return null;
      if (!rec(i + mark.length, end)) return null;
      i = end + mark.length; continue;
    }
    push(ch, base + i); i++;
  }
  return out;
}
var NL = String.fromCharCode(10);
`;

function build(c) {
  let pre = PARSE;
  if (c.note != null) {
    pre += '\nvar NOTE = ' + JSON.stringify(c.note) + ';\n';
    pre += 'var lines = NOTE.split(NL);\n';
  }
  if (c.map) {
    pre += 'var cm = kit.blockMap({ lines: lines, offsets: kit.lineStarts(NOTE), start: ' +
      (c.map.start || 1) + ', end: ' + (c.map.end || 1) + ', parse: parse, caret: ' +
      (c.map.caret == null ? -1 : c.map.caret) +
      (c.map.kind ? ', kind: ' + JSON.stringify(c.map.kind) : '') +
      (c.map.heading ? ', isHeading: true' : '') + ' });\n';
  }
  if (c.edit) {
    if (c.edit.type === 'replace') {
      pre += 'var out = kit.applyEdit(NOTE, kit.editRange(cm, cm.plain, cm.plain.slice(0, ' + c.edit.at +
        ') + ' + JSON.stringify(c.edit.text) + ' + cm.plain.slice(' + c.edit.at + ')));\n';
    } else {
      pre += 'var out = kit.applyEdit(NOTE, kit.editRange(cm, cm.plain, cm.plain + ' + JSON.stringify(c.edit.text) + '));\n';
    }
  }
  return pre + '\n' + (c.script || 'return null;');
}

const results = cases.map((c) => {
  try {
    if (c.script != null || c.map) {
      const got = new Function('kit', build(c))(kit);
      return { name: c.name, ok: JSON.stringify(got) === JSON.stringify(c.want), got: got, want: c.want };
    }
    const fn = kit[c.func];
    if (typeof fn !== 'function') return { name: c.name, ok: false, got: 'нет функции ' + c.func, want: c.want };
    const got = fn.apply(null, c.args || []);
    return { name: c.name, ok: JSON.stringify(got) === JSON.stringify(c.want), got: got, want: c.want };
  } catch (e) {
    const msg = String((e && e.stack) || e);
    if (c.want === 'ошибка') return { name: c.name, ok: true, got: msg, want: c.want };
    return { name: c.name, ok: false, got: null, want: c.want, error: msg };
  }
});

process.stdout.write(JSON.stringify({ results: results }));
