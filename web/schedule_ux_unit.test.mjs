import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const dir = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(dir, 'dashboard.html'), 'utf8');

function loadFn(name) {
  const re = new RegExp(`function ${name}\\([^)]*\\) \\{[\\s\\S]*?\\n\\}`);
  const m = html.match(re);
  if (!m) throw new Error(`missing ${name}`);
  return new Function(`${m[0]}; return ${name};`)();
}

const phoneHref = loadFn('phoneHref');
const doctorFilterKey = loadFn('doctorFilterKey');

test('phoneHref normalizes 8… and 10 digits to +7', () => {
  assert.equal(phoneHref('89001112233'), 'tel:+79001112233');
  assert.equal(phoneHref('9001112233'), 'tel:+79001112233');
  assert.equal(phoneHref('+7 (900) 111-22-33'), 'tel:+79001112233');
  assert.equal(phoneHref('79001112233'), 'tel:+79001112233');
  assert.equal(phoneHref(''), '');
  assert.equal(phoneHref('123'), '');
});

test('doctorFilterKey prefers doctor_id over identical names', () => {
  assert.equal(doctorFilterKey({ doctor_id: 10, doctor_name: 'Иванов И.' }), 'id:10');
  assert.equal(doctorFilterKey({ doctor_id: 11, doctor_name: 'Иванов И.' }), 'id:11');
  assert.equal(doctorFilterKey({ doctor_name: 'Иванов И.' }), 'n:Иванов И.');
  assert.equal(doctorFilterKey({}), '');
});
