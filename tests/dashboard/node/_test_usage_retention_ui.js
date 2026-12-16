/* 用量明细保留策略与最近请求上限的面板契约。
 *
 * Task 9 把 Task 8 的后端能力接到面板：
 *   - 设置页「用量明细保留策略」读取 /settings 的 usage 对象，保存只提交
 *     recent_max_rows / retention_days / retention_max_rows（不覆盖已有的
 *     hour_keep_hours / day_keep_days）；
 *   - 「立即裁剪」调用 POST /usage/prune，展示结果并回读 GET /usage/retention；
 *   - 最近请求页的条数选项不超过配置的 recent_max_rows，0 表示不限，同时保留
 *     WB_RECENT_LIMIT 的本地偏好。
 *
 * Run with Node:
 *   DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_usage_retention_ui.js
 */
'use strict';
const assert = require('assert');
const {dashboardHtml, dashboardScript} = require('./_dashboard_source.js');
const {loadDashboard} = require('./_dashboard_sandbox.js');
const dom = require('./_dom_stub.js');

const html = dashboardHtml();
const script = dashboardScript();

let checks = 0;
function check(label, ok, detail){
  assert.ok(ok, label + (detail === undefined ? '' : '  -> ' + detail));
  checks += 1;
}

/* ---- 1. 静态契约：设置卡片、按钮、请求页提示与 i18n ----------------- */
check('HTML 包含用量明细保留策略卡片', html.includes('用量明细保留策略'));
check('HTML 包含最近请求上限输入', html.includes('id="setUsageRecentMaxRows"'));
check('HTML 包含按天保留输入', html.includes('id="setUsageRetentionDays"'));
check('HTML 包含按行保留输入', html.includes('id="setUsageRetentionMaxRows"'));
check('HTML 包含保存保留策略按钮',
  /onclick="saveUsageRetention\(this\)"/.test(html));
check('HTML 包含立即裁剪按钮', /onclick="pruneUsageNow\(this\)"/.test(html));
check('HTML 包含裁剪状态行', html.includes('id="setUsageRetentionPruneState"'));
check('HTML 包含最近请求上限提示', html.includes('id="recentLimitHint"'));
check('脚本实现 saveUsageRetention', /async function saveUsageRetention\(/.test(script));
check('脚本实现 pruneUsageNow', /async function pruneUsageNow\(/.test(script));
check('脚本实现 loadUsageRetentionStatus', /async function loadUsageRetentionStatus\(/.test(script));
check('脚本实现 recentLimitOptions', /function recentLimitOptions\(/.test(script));
check('EN 词条包含用量明细保留策略',
  script.includes("'用量明细保留策略': 'Usage detail retention policy'"));
check('EN 词条包含立即裁剪', script.includes("'立即裁剪': 'Prune now'"));
check('EN 词条包含保存保留策略', script.includes("'保存保留策略': 'Save retention policy'"));
check('正體中文词条包含用量明细保留策略',
  script.includes('"用量明细保留策略": "用量明細保留策略"'));
check('正體中文词条包含立即裁剪',
  script.includes('"立即裁剪": "立即裁剪"'));

function jsonResponse(payload, status){
  const code = status || 200;
  return Promise.resolve({
    status: code, ok: code >= 200 && code < 300,
    json: () => Promise.resolve(payload),
    text: () => Promise.resolve(JSON.stringify(payload)),
  });
}

const SETTINGS = {
  panel_password_is_default: false,
  api_keys: [],
  deleted_api_keys: [],
  limits: {},
  pricing_enabled: false,
  pricing_refresh_minutes: 5,
  auto_switch_product: false,
  daily_chat_web: false,
  local_web_tools: false,
  version: 'v-test',
  accounts_dir: '/data/accounts',
  usage: {
    hour_keep_hours: 48,
    day_keep_days: 32,
    recent_max_rows: 50,
    retention_days: 7,
    retention_max_rows: 5000,
  },
};

const calls = [];
let saveHandler = null;
let pruneHandler = null;
let retentionStatus = {
  recent_max_rows: 50,
  retention_days: 7,
  retention_max_rows: 5000,
  last_prune: {
    ok: true, skipped: false, pruned: 2, removed: 2, kept: 8, total: 10,
    duration_ms: 14, finished_at: '2026-12-15T12:00:00Z',
  },
};

const page = loadDashboard({
  fetch: (url, opts) => {
    const target = String(url);
    const method = (opts && opts.method) || 'GET';
    calls.push({url: target, method, body: opts && opts.body});
    if(target === '/settings') return jsonResponse(SETTINGS);
    if(target === '/settings/save' && saveHandler) return saveHandler(opts);
    if(target === '/usage/retention') return jsonResponse(retentionStatus);
    if(target === '/usage/prune' && pruneHandler) return pruneHandler(opts);
    return jsonResponse({current: 'intl', accounts: [], slots: [], data: [],
      results: [], byAccount: [], rows: [], total: 0});
  },
});

const settle = () => new Promise(resolve => setImmediate(resolve));
const toasts = [];
page.toast = (msg, kind) => toasts.push([String(msg), kind]);

(async () => {
  await settle();
  await page.loadSettings(false);
  await settle();

  /* ---- 2. 设置加载：从 /settings usage 回填并保持已有窗口字段 -------- */
  check('loadSettings 回填 recent_max_rows',
    dom.byId('setUsageRecentMaxRows').value === '50',
    dom.byId('setUsageRecentMaxRows').value);
  check('loadSettings 回填 retention_days',
    dom.byId('setUsageRetentionDays').value === '7',
    dom.byId('setUsageRetentionDays').value);
  check('loadSettings 回填 retention_max_rows',
    dom.byId('setUsageRetentionMaxRows').value === '5000',
    dom.byId('setUsageRetentionMaxRows').value);
  check('loadSettings 保留已有小时层窗口',
    String(dom.byId('setUsageHourKeep').value) === '48',
    String(dom.byId('setUsageHourKeep').value));
  check('loadSettings 保留已有日桶窗口',
    String(dom.byId('setUsageDayKeep').value) === '32',
    String(dom.byId('setUsageDayKeep').value));
  check('loadSettings 回读 retention 状态',
    calls.some(c => c.method === 'GET' && c.url === '/usage/retention'),
    JSON.stringify(calls.map(c => c.method + ' ' + c.url)));
  check('裁剪状态显示上次结果',
    /删除 2 条/.test(dom.byId('setUsageRetentionPruneState').textContent)
      && /保留 8 条/.test(dom.byId('setUsageRetentionPruneState').textContent),
    dom.byId('setUsageRetentionPruneState').textContent);
  check('配置的 recent_max_rows 写入前端状态',
    page.USAGE_RECENT_MAX_ROWS === 50, String(page.USAGE_RECENT_MAX_ROWS));

  /* ---- 3. 请求页条数选项不超过配置上限，且保留本地偏好 ------------- */
  check('上限 50 时选项为 10/20/50',
    JSON.stringify(page.recentLimitOptions()) === JSON.stringify([10, 20, 50]),
    JSON.stringify(page.recentLimitOptions()));
  check('上限 50 时 100 选项不可用',
    dom.byId('btnRecentLimit100').disabled === true
      && dom.byId('btnRecentLimit100').hidden === true,
    JSON.stringify({disabled: dom.byId('btnRecentLimit100').disabled,
      hidden: dom.byId('btnRecentLimit100').hidden}));
  check('上限 50 时提示显示上限',
    dom.byId('recentLimitHint').textContent.includes('50'),
    dom.byId('recentLimitHint').textContent);

  page.applyUsageRecentMaxRows(0);
  check('上限 0 表示不限，恢复全部选项',
    JSON.stringify(page.recentLimitOptions()) === JSON.stringify([10, 20, 50, 100]),
    JSON.stringify(page.recentLimitOptions()));
  check('不限时提示说明不限',
    dom.byId('recentLimitHint').textContent.includes('不限'),
    dom.byId('recentLimitHint').textContent);

  page.applyUsageRecentMaxRows(1000);
  check('默认 1000 保持全部选项',
    JSON.stringify(page.recentLimitOptions()) === JSON.stringify([10, 20, 50, 100]),
    JSON.stringify(page.recentLimitOptions()));

  // 本地偏好：允许的值照常持久化；超过上限时仅收敛当前值，不破坏本地存储。
  page.setRecentLimit(100);
  check('合法条数选择写入 WB_RECENT_LIMIT',
    page.localStorage.getItem('WB_RECENT_LIMIT') === '100',
    String(page.localStorage.getItem('WB_RECENT_LIMIT')));
  page.applyUsageRecentMaxRows(50);
  check('上限降低时当前条数收敛到允许值',
    page.currentRecentLimit() === 50, String(page.currentRecentLimit()));
  check('收敛当前值不会改写本地偏好',
    page.localStorage.getItem('WB_RECENT_LIMIT') === '100',
    String(page.localStorage.getItem('WB_RECENT_LIMIT')));
  page.setRecentLimit(100);
  check('超过上限的 setRecentLimit 被忽略',
    page.currentRecentLimit() === 50, String(page.currentRecentLimit()));

  // 上限小于最小预设（例如 5）时仍提供等于上限的选项。
  page.applyUsageRecentMaxRows(5);
  check('上限 5 时提供 5 作为唯一选项',
    JSON.stringify(page.recentLimitOptions()) === JSON.stringify([5])
      && dom.byId('recentLimitExtra').innerHTML.includes('setRecentLimit(5)'),
    JSON.stringify(page.recentLimitOptions()) + ' / ' + dom.byId('recentLimitExtra').innerHTML);
  check('上限 5 时预设按钮全部隐藏',
    [10, 20, 50, 100].every(n => dom.byId('btnRecentLimit' + n).disabled === true));
  page.setRecentLimit(5);
  check('上限 5 时可以选择 5 并持久化',
    page.currentRecentLimit() === 5
      && page.localStorage.getItem('WB_RECENT_LIMIT') === '5',
    page.currentRecentLimit() + ' / ' + page.localStorage.getItem('WB_RECENT_LIMIT'));

  /* ---- 4. 保存保留策略：只提交三个字段，校验范围 -------------------- */
  page.applyUsageRecentMaxRows(50);
  dom.byId('setUsageRecentMaxRows').value = '100';
  dom.byId('setUsageRetentionDays').value = '14';
  dom.byId('setUsageRetentionMaxRows').value = '9000';
  let savedBody = null;
  saveHandler = opts => {
    savedBody = JSON.parse(String(opts.body || '{}'));
    return jsonResponse({
      ok: true,
      usage: {
        hour_keep_hours: 48,
        day_keep_days: 32,
        recent_max_rows: 100,
        retention_days: 14,
        retention_max_rows: 9000,
      },
    });
  };
  calls.length = 0;
  toasts.length = 0;
  const saveBtn = dom.makeElement('button');
  await page.saveUsageRetention(saveBtn);
  await settle();
  const posts = calls.filter(c => c.method === 'POST' && c.url === '/settings/save');
  check('保存保留策略提交一次 /settings/save', posts.length === 1, JSON.stringify(posts));
  check('保存只提交三个保留字段，不覆盖窗口设置',
    savedBody && JSON.stringify(savedBody) === JSON.stringify({
      usage: {
        recent_max_rows: 100,
        retention_days: 14,
        retention_max_rows: 9000,
      },
    }), JSON.stringify(savedBody));
  check('保存成功给出 ok 提示',
    toasts.some(t => t[1] === 'ok'), JSON.stringify(toasts));
  check('保存完成后恢复按钮', saveBtn.disabled === false);
  check('保存后更新最近请求上限', page.USAGE_RECENT_MAX_ROWS === 100,
    String(page.USAGE_RECENT_MAX_ROWS));

  const invalidCases = [
    ['-1', '0', '0'],
    ['100001', '0', '0'],
    ['10', '3651', '0'],
    ['10', '0', '2000001'],
    ['1.5', '0', '0'],
    ['', '0', '0'],
  ];
  for (const [recent, days, maxRows] of invalidCases) {
    dom.byId('setUsageRecentMaxRows').value = recent;
    dom.byId('setUsageRetentionDays').value = days;
    dom.byId('setUsageRetentionMaxRows').value = maxRows;
    calls.length = 0;
    toasts.length = 0;
    const invalidBtn = dom.makeElement('button');
    await page.saveUsageRetention(invalidBtn);
    await settle();
    const invalidPosts = calls.filter(c => c.method === 'POST' && c.url === '/settings/save');
    check('非法保留值不提交请求 (' + recent + '/' + days + '/' + maxRows + ')',
      invalidPosts.length === 0, JSON.stringify(invalidPosts));
    check('非法保留值给出 bad 提示 (' + recent + '/' + days + '/' + maxRows + ')',
      toasts.length === 1 && toasts[0][1] === 'bad', JSON.stringify(toasts));
  }

  /* ---- 5. 立即裁剪：调用 prune、展示结果并回读 retention 状态 -------- */
  pruneHandler = () => jsonResponse({
    ok: true, skipped: false, pruned: 3, removed: 3, kept: 7, total: 10,
    archive: '/data/usage/usage.jsonl.pruned.gz', duration_ms: 21,
    finished_at: '2026-12-15T12:30:00Z',
  });
  retentionStatus = {
    recent_max_rows: 100,
    retention_days: 14,
    retention_max_rows: 9000,
    last_prune: {
      ok: true, skipped: false, pruned: 3, removed: 3, kept: 7, total: 10,
      archive: '/data/usage/usage.jsonl.pruned.gz', duration_ms: 21,
      finished_at: '2026-12-15T12:30:00Z',
    },
  };
  calls.length = 0;
  toasts.length = 0;
  const pruneBtn = dom.makeElement('button');
  await page.pruneUsageNow(pruneBtn);
  await settle();
  const prunePosts = calls.filter(c => c.method === 'POST' && c.url === '/usage/prune');
  check('立即裁剪调用 POST /usage/prune', prunePosts.length === 1, JSON.stringify(calls));
  check('裁剪后回读 GET /usage/retention',
    calls.some(c => c.method === 'GET' && c.url === '/usage/retention'),
    JSON.stringify(calls.map(c => c.method + ' ' + c.url)));
  check('裁剪成功给出 ok 提示',
    toasts.some(t => t[1] === 'ok' && /3/.test(t[0]) && /7/.test(t[0])),
    JSON.stringify(toasts));
  check('裁剪结果写入状态行',
    /删除 3 条/.test(dom.byId('setUsageRetentionPruneState').textContent)
      && /保留 7 条/.test(dom.byId('setUsageRetentionPruneState').textContent),
    dom.byId('setUsageRetentionPruneState').textContent);
  check('裁剪完成后恢复按钮', pruneBtn.disabled === false);

  // 跳过（没有可裁剪记录）也给出明确提示。
  pruneHandler = () => jsonResponse({
    ok: true, skipped: true, pruned: 0, removed: 0, kept: 10, total: 10,
    reason: 'no rows matched retention', duration_ms: 1,
  });
  toasts.length = 0;
  const skipBtn = dom.makeElement('button');
  await page.pruneUsageNow(skipBtn);
  await settle();
  check('裁剪跳过给出 warn 提示',
    toasts.length === 1 && toasts[0][1] === 'warn', JSON.stringify(toasts));

  // busy (409) 与普通错误都要提示失败并恢复按钮。
  pruneHandler = () => jsonResponse({error: {message: 'usage prune is already running'}}, 409);
  toasts.length = 0;
  const busyBtn = dom.makeElement('button');
  await page.pruneUsageNow(busyBtn);
  await settle();
  check('裁剪 busy (409) 给出非成功提示',
    toasts.length === 1 && toasts[0][1] !== 'ok' && /运行|忙/.test(toasts[0][0]),
    JSON.stringify(toasts));
  check('裁剪 busy 后恢复按钮', busyBtn.disabled === false);

  pruneHandler = () => jsonResponse({error: {message: 'usage prune failed'}}, 500);
  toasts.length = 0;
  const errBtn = dom.makeElement('button');
  await page.pruneUsageNow(errBtn);
  await settle();
  check('裁剪失败给出 bad 提示',
    toasts.length === 1 && toasts[0][1] === 'bad', JSON.stringify(toasts));
  check('裁剪失败后恢复按钮', errBtn.disabled === false);

  /* ---- 6. i18n：新增动态文案在 EN / 正體中文下整段翻译，无混排 ---- */
  const tr = s => page.WB_I18N.translate(s);
  const hant = s => page.WB_I18N.translateHant(s);
  function checkBoth(label, zh, en, hantText){
    const gotEn = tr(zh);
    const gotHant = hant(zh);
    check(label + ' EN 完整翻译', gotEn === en, gotEn);
    check(label + ' 正體中文完整翻译', gotHant === hantText, gotHant);
  }

  checkBoth('最近请求上限初始提示', '上限：1000 条/页（在设置中调整）',
    'Limit: 1000 rows/page (adjust in settings)',
    '上限：1000 條/頁（在設定中調整）');
  checkBoth('最近请求上限动态提示', '上限：50 条/页（在设置中调整）',
    'Limit: 50 rows/page (adjust in settings)',
    '上限：50 條/頁（在設定中調整）');
  checkBoth('最近请求上限不限提示', '上限：不限（在设置中调整）',
    'Limit: unlimited (adjust in settings)',
    '上限：不限（在設定中調整）');
  checkBoth('保留状态默认文案', '(默认：最近 1000 条，不裁剪明细)',
    '(Default: recent 1000 rows, no detail pruning)',
    '(預設：最近 1000 條，不裁剪明細)');
  checkBoth('保留状态动态文案', '(最近 50 条 / 按天 7 / 按行 5000)',
    '(recent 50 rows / keep 7 days / keep 5000 rows)',
    '(最近 50 條 / 按天 7 / 按行 5000)');
  checkBoth('尚无裁剪记录', '尚无裁剪记录',
    'No prune runs yet',
    '尚無裁剪記錄');
  checkBoth('裁剪摘要失败', '上次裁剪失败：usage prune failed',
    'Last prune failed: usage prune failed',
    '上次裁剪失敗：usage prune failed');
  checkBoth('裁剪摘要跳过（默认原因）', '上次裁剪：跳过（没有符合条件的记录）',
    'Last prune: skipped (no rows matched retention)',
    '上次裁剪：跳過（沒有符合條件的記錄）');
  checkBoth('裁剪摘要跳过（后端原因）', '上次裁剪：跳过（usage log not found）',
    'Last prune: skipped (usage log not found)',
    '上次裁剪：跳過（usage log not found）');
  const successSummary = page.usagePruneSummary({
    ok: true, skipped: false, pruned: 3, removed: 3, kept: 7, total: 10,
    duration_ms: 21, finished_at: '2026-12-15T12:30:00Z',
  });
  checkBoth('裁剪摘要成功', successSummary,
    'Last prune: removed 3 rows / kept 7 rows / total 10 rows (took 21 ms) · 2026-12-15T12:30:00Z',
    '上次裁剪：刪除 3 條 / 保留 7 條 / 總計 10 條（耗時 21 ms） · 2026-12-15T12:30:00Z');
  checkBoth('最近请求上限校验消息', '保存失败: 最近请求上限必须是 0-100000 的整数',
    'Save failed: Recent request limit must be an integer between 0 and 100000',
    '儲存失敗: 最近請求上限必須是 0-100000 的整數');
  checkBoth('保留天数校验消息', '保留天数必须是 0-3650 的整数',
    'Retention days must be an integer between 0 and 3650',
    '保留天數必須是 0-3650 的整數');
  checkBoth('保留行数校验消息', '保留行数必须是 0-2000000 的整数',
    'Retention rows must be an integer between 0 and 2000000',
    '保留行數必須是 0-2000000 的整數');
  checkBoth('保存成功提示', '用量明细保留策略已保存',
    'Usage detail retention policy saved',
    '用量明細保留策略已儲存');
  checkBoth('裁剪完成提示', '裁剪完成：删除 3 条，保留 7 条',
    'Prune complete: removed 3 rows, kept 7 rows',
    '裁剪完成：刪除 3 條，保留 7 條');
  checkBoth('未裁剪提示', '未裁剪：没有符合条件的记录',
    'Not pruned: no rows matched retention',
    '未裁剪：沒有符合條件的記錄');
  checkBoth('裁剪失败提示（带原因）', '裁剪失败: usage prune failed',
    'Prune failed: usage prune failed',
    '裁剪失敗: usage prune failed');
  checkBoth('裁剪失败提示（无原因）', '裁剪失败',
    'Prune failed',
    '裁剪失敗');
  checkBoth('裁剪运行中提示', '裁剪任务正在运行，请稍后再试',
    'Prune is already running; please try again later',
    '裁剪任務正在執行，請稍後再試');

  console.log('usage retention UI assertions passed (' + checks + ' checks)');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
