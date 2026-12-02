import { createServer } from 'node:http';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test, expect } from '@playwright/test';

const dir = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(dir, 'dashboard.html'));

function schedule() {
  return {
    success: true,
    data: {
      date: '2026-11-06',
      branches: [{ branch_id: 106, branch_code: '106', name: 'Каширка', appointments: [] }],
    },
  };
}

function pilotList(parts, search) {
  return {
    success: true,
    data: {
      participants: parts,
      note: 'Доступ в личный кабинет настраивается отдельно (AUTH_PILOT_WHITELIST).',
      ...(search ? { search } : {}),
    },
  };
}

function gate() {
  let release;
  const promise = new Promise(resolve => { release = resolve; });
  return { promise, release };
}

let server;
let base;

test.beforeAll(async () => {
  server = createServer((req, res) => {
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
    res.end(html);
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  base = `http://127.0.0.1:${server.address().port}/dashboard`;
});

test.afterAll(async () => {
  await new Promise(resolve => server.close(resolve));
});

async function openPilotBoard(page, pilotState) {
  const parts = pilotState.parts || [{
    patient_id: 42,
    full_name: 'Участник',
    birth_year: 1985,
    from_env: false,
    notifications_disabled: false,
  }];
  const state = {
    parts: parts.map(p => ({ ...p })),
    posts: [],
    searchByQ: pilotState.searchByQ || null,
    searchGates: pilotState.searchGates || [],
    searchN: 0,
  };
  await page.route('**/dashboard/me', route => route.fulfill({
    json: {
      success: true,
      data: {
        login: 'admin',
        full_name: 'Администратор',
        role: 'admin',
        branches: [{ id: 106, name: 'Каширка' }],
        must_change_password: false,
      },
    },
  }));
  await page.route('**/dashboard/data**', route => route.fulfill({ json: schedule() }));
  await page.route('**/dashboard/waitlist**', route => route.fulfill({
    json: { success: true, data: { open_total: 0, page: 1, total: 0, per_page: 50, items: [] } },
  }));
  await page.route('**/dashboard/pilot**', async route => {
    const url = route.request().url();
    if (route.request().method() === 'GET') {
      const q = new URL(url).searchParams.get('q');
      let search;
      if (q) {
        const gate = state.searchGates[state.searchN];
        state.searchN++;
        if (gate) await gate;
        if (state.searchByQ) search = state.searchByQ[q] || [];
      }
      await route.fulfill({ json: pilotList(state.parts.map(p => ({ ...p })), search) });
      return;
    }
    if (route.request().method() === 'PATCH') {
      const id = Number(url.split('/').pop());
      const patch = route.request().postDataJSON();
      state.posts.push({ id, patch });
      const row = state.parts.find(p => p.patient_id === id);
      if (row && patch.notifications_disabled != null) row.notifications_disabled = patch.notifications_disabled;
      await route.fulfill({ json: { success: true, data: { participant: row } } });
      return;
    }
    await route.fallback();
  });
  await page.goto(base);
  await expect(page.locator('#tabPilot')).toBeVisible();
  await page.locator('#tabPilot').click();
  await expect(page.locator('#pilotPanel')).toBeVisible();
  return state;
}

test('pilot tab lists participants', async ({ page }) => {
  await openPilotBoard(page, { parts: [{ patient_id: 101, full_name: 'Пилот Тест', birth_year: 1990, from_env: false, notifications_disabled: false }] });
  await expect(page.locator('#pilotTable')).toContainText('101');
  await expect(page.locator('#pilotTable')).toContainText('Пилот Тест');
});

test('notifications_disabled toggle sends patch', async ({ page }) => {
  const state = await openPilotBoard(page, {});
  await page.locator('#pilotTable button', { hasText: 'вкл' }).click();
  await expect.poll(() => state.posts.length).toBe(1);
  expect(state.posts[0].patch.notifications_disabled).toBe(true);
  await expect(page.locator('#pilotTable button', { hasText: 'запрещены' })).toBeVisible();
});

test('from_env delete button is disabled', async ({ page }) => {
  await openPilotBoard(page, {
    parts: [{ patient_id: 10, full_name: 'Из env', birth_year: 1980, from_env: true, notifications_disabled: false }],
  });
  const remove = page.locator('#pilotTable button', { hasText: 'Убрать' });
  await expect(remove).toBeDisabled();
});

test('stale pilot search does not overwrite a newer response', async ({ page }) => {
  const stale = gate();
  await openPilotBoard(page, {
    parts: [{ patient_id: 1, full_name: 'Актуальный', birth_year: 1981, from_env: false, notifications_disabled: false }],
    searchByQ: {
      a: [{ patient_id: 9, full_name: 'Поздний', birth_year: 1982 }],
      b: [{ patient_id: 2, full_name: 'Свежий', birth_year: 1983 }],
    },
    searchGates: [stale.promise],
  });
  await page.locator('#pilotQuery').fill('a');
  await page.locator('#pilotSearchBtn').click();
  await page.locator('#pilotQuery').fill('b');
  await page.locator('#pilotSearchBtn').click();
  const hits = page.locator('#pilotSearchHits');
  await expect(hits).toContainText('Свежий');
  await expect(hits).not.toContainText('Поздний');
  stale.release();
  await new Promise(resolve => setTimeout(resolve, 200));
  await expect(hits).toContainText('Свежий');
  await expect(hits).not.toContainText('Поздний');
});