/* 签到平滑设置（延时区间 / 整点错峰）的面板读写契约。
 *
 * Run with Node:
 *   DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_checkin_pacing.js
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

/* ---- 1. 静态契约：任务/调度设置区的输入与保存入口 ------------------- */
check('HTML 包含签到最小延时输入', html.includes('id="setCheckinDelayMin"'));
check('HTML 包含签到最大延时输入', html.includes('id="setCheckinDelayMax"'));
check('HTML 包含整点错峰分钟输入', html.includes('id="setCheckinJitterMinutes"'));
check('HTML 包含签到平滑保存按钮',
  /onclick="saveCheckinPacing\(this\)"/.test(html));
check('脚本实现 saveCheckinPacing', /async function saveCheckinPacing\(/.test(script));
check('loadSettings 回填 checkin_delay_min',
  /data\.checkin_delay_min/.test(script));
check('loadSettings 回填 checkin_delay_max',
  /data\.checkin_delay_max/.test(script));
check('loadSettings 回填 checkin_jitter_minutes',
  /data\.checkin_jitter_minutes/.test(script));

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
  checkin_delay_min: 3.5,
  checkin_delay_max: 9,
  checkin_jitter_minutes: 12,
  version: 'v-test',
  accounts_dir: '/data/accounts',
};

const calls = [];
let saveReply = SETTINGS;
const page = loadDashboard({
  fetch: (url, opts) => {
    const target = String(url);
    const method = (opts && opts.method) || 'GET';
    calls.push({url: target, method, body: opts && opts.body});
    if(target === '/settings') return jsonResponse(SETTINGS);
    if(target === '/settings/save') return jsonResponse(saveReply);
    return jsonResponse({current: 'intl', accounts: [], slots: [], data: [],
      results: [], byAccount: [], rows: [], total: 0});
  },
});

const settle = () => new Promise(resolve => setImmediate(resolve));

(async () => {
  await settle();
  await page.loadSettings(false);
  await settle();

  check('loadSettings 回填最小延时',
    dom.byId('setCheckinDelayMin').value === '3.5',
    dom.byId('setCheckinDelayMin').value);
  check('loadSettings 回填最大延时',
    dom.byId('setCheckinDelayMax').value === '9',
    dom.byId('setCheckinDelayMax').value);
  check('loadSettings 回填整点错峰',
    dom.byId('setCheckinJitterMinutes').value === '12',
    dom.byId('setCheckinJitterMinutes').value);

  dom.byId('setCheckinDelayMin').value = '4.5';
  dom.byId('setCheckinDelayMax').value = '9';
  dom.byId('setCheckinJitterMinutes').value = '5';
  calls.length = 0;
  const btn = dom.makeElement('button');
  await page.saveCheckinPacing(btn);
  await settle();
  const posts = calls.filter(c => c.method === 'POST' && c.url === '/settings/save');
  check('保存提交一次 /settings/save', posts.length === 1, JSON.stringify(posts));
  check('保存请求体包含三个签到平滑字段',
    posts.length === 1 && JSON.stringify(JSON.parse(posts[0].body)) === JSON.stringify({
      checkin_delay_min: 4.5,
      checkin_delay_max: 9,
      checkin_jitter_minutes: 5,
    }), posts.length ? posts[0].body : 'no POST');
  check('保存完成后恢复按钮', btn.disabled === false);

  // 保存失败要提示错误且不静默成功。
  dom.byId('setCheckinDelayMin').value = '20';
  dom.byId('setCheckinDelayMax').value = '10';
  const toasts = [];
  page.toast = (msg, kind) => toasts.push([String(msg), kind]);
  calls.length = 0;
  const failedBtn = dom.makeElement('button');
  // The sandbox fetch is closed over by the page; use a bad numeric value to
  // trigger the client-side numeric check path.
  dom.byId('setCheckinDelayMin').value = 'abc';
  await page.saveCheckinPacing(failedBtn);
  await settle();
  const failedPosts = calls.filter(c => c.method === 'POST' && c.url === '/settings/save');
  check('非法输入不会提交请求', failedPosts.length === 0, JSON.stringify(failedPosts));
  check('非法输入给出错误提示',
    toasts.length === 1 && toasts[0][1] === 'bad', JSON.stringify(toasts));

  console.log('checkin pacing assertions passed (' + checks + ' checks)');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
