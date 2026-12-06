// check-bundle.js — бандл должен работать как обычный <script> (не модуль):
// IIFE создаёт глобальную VaultCM. Гоняется из теста Go, node нужен только
// для тестов.
const fs = require('fs');
const cp = require('child_process');
const path = require('path');

const file = process.argv[2];
const abs = path.resolve(file);
const src = fs.readFileSync(abs, 'utf8');
const tmp = path.join(path.dirname(abs), '.cm-probe.js');
fs.writeFileSync(tmp, src + '\n;globalThis.__out = JSON.stringify({ keys: Object.keys(window.VaultCM || {}) });\n');
const r = cp.spawnSync('node', ['-e', "global.window = global; require('" + tmp.replace(/\\/g, '/') + "'); console.log(global.__out);"], { encoding: 'utf8' });
fs.unlinkSync(tmp);
console.log(JSON.stringify({ status: r.status, out: (r.stdout || '').trim(), err: (r.stderr || '').trim().slice(0, 400) }));
