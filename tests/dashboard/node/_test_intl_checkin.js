/* 国际版每日签到：手动按钮、自动开关、今日签到卡片与活动状态。
 *
 * Run with Node:
 *   DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_intl_checkin.js
 */
'use strict';
const assert = require('assert');
const {dashboardHtml} = require('./_dashboard_source.js');
const {loadDashboard} = require('./_dashboard_sandbox.js');

const PLATFORM_SET_TIMEOUT = setTimeout;
const html = dashboardHtml();

let checks = 0;
function check(label, ok, detail){
  assert.ok(ok, label + (detail === undefined ? '' : '  -> ' + detail));
  checks += 1;
}

/* ---- 1. Static contract: controls, ids and i18n ---------------------- */
check('HTML 包含国际版签到按钮',
  /<button class="primary" id="btnPageIntlCheckin" onclick="doIntlCheckin\(this\)">一键国际版签到<\/button>/.test(html));
check('HTML 包含默认勾选的定时自动签到开关',
  /<input type="checkbox" id="setIntlCheckin" checked[^>]*onchange="saveIntlCheckin\(this\)">/.test(html));
check('HTML 包含自动签到状态位', html.includes('id="setIntlCheckinState"'));
check('HTML 包含今日签到卡片与状态位',
  /<div class="card accent2" id="cardIntlTodayCheckin">[\s\S]{0,200}?id="intlTodayCheckinState"/.test(html));
check('HTML 保留国际版每日活跃按钮', html.includes('id="btnPageDailyChat"'));

const pad = n => String(n).padStart(2, '0');
const d = new Date();
const TODAY = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate());

let SETTINGS = {intl_checkin: false, panel_password_is_default: false, api_keys: [], limits: {}};
let SAVE_REPLY = null;
let POSTS = [];
let HISTORY = {rows: []};
let SERVER_ACCOUNTS = [];
const logs = [];
const realLog = console.log;
console.log = (...args) => logs.push(args.join(' '));

function jsonResponse(payload){
  return Promise.resolve({
    ok: true, status: 200,
    json: () => Promise.resolve(payload),
    text: () => Promise.resolve(JSON.stringify(payload)),
  });
}

const page = loadDashboard({
  fetch: (url, opts) => {
    const u = String(url);
    const method = (opts && opts.method) || 'GET';
    if(method === 'POST'){
      const body = JSON.parse(String((opts && opts.body) || '{}'));
      POSTS.push({url: u, body});
      if(u === '/settings/save'){
        if(SAVE_REPLY) return jsonResponse(SAVE_REPLY);
        return jsonResponse({ok: true, ...body});
      }
      return jsonResponse({results: [], accounts: SERVER_ACCOUNTS, slots: []});
    }
    if(u === '/settings') return jsonResponse(SETTINGS);
    if(u.indexOf('/activity/history') === 0) return jsonResponse(HISTORY);
    if(u === '/realm') return jsonResponse({current: 'intl', options: ['intl', 'cn']});
    if(u.indexOf('/accounts') === 0) return jsonResponse({accounts: SERVER_ACCOUNTS, slots: [], data: [], results: []});
    return jsonResponse({rows: [], data: [], results: [], accounts: SERVER_ACCOUNTS, slots: []});
  },
});
page.updateUI = page.updateUI || (() => {});
const settle = () => new Promise(r => PLATFORM_SET_TIMEOUT(r, 0));
const setAccounts = list => {
  SERVER_ACCOUNTS.length = 0;
  list.forEach(a => SERVER_ACCOUNTS.push(a));
  page.ACCOUNTS = SERVER_ACCOUNTS;
};

(async () => {
  // i18n entries for all new UI strings (EN + zh-Hant).
  const tr = s => page.WB_I18N.translate(s);
  const hant = s => page.WB_I18N.translateHant(s);
  check('EN 国际版每日签到', tr('国际版每日签到') === 'Daily check-in (Global)', tr('国际版每日签到'));
  check('EN 一键国际版签到', tr('一键国际版签到') === 'One-click Global check-in', tr('一键国际版签到'));
  check('EN 定时自动签到', tr('定时自动签到') === 'Automatic daily check-in', tr('定时自动签到'));
  check('EN 今日签到状态', tr('今日签到状态') === "Today's check-in", tr('今日签到状态'));
  check('EN 今日已签', tr('今日已签') === 'Checked in today', tr('今日已签'));
  check('EN 部分已签', tr('部分已签') === 'Partially checked in', tr('部分已签'));
  check('EN 今日未签', tr('今日未签') === 'Not checked in today', tr('今日未签'));
  check('EN 无国际账号', tr('无国际账号') === 'No Global account', tr('无国际账号'));
  check('EN 国际版签到', tr('国际版签到') === 'Global check-in', tr('国际版签到'));
  check('Hant 国际版每日签到', hant('国际版每日签到') === '國際版每日簽到', hant('国际版每日签到'));
  check('Hant 一键国际版签到', hant('一键国际版签到') === '一鍵國際版簽到', hant('一键国际版签到'));
  check('Hant 定时自动签到', hant('定时自动签到') === '定時自動簽到', hant('定时自动签到'));
  check('Hant 今日签到状态', hant('今日签到状态') === '今日簽到狀態', hant('今日签到状态'));
  check('EN 已签', tr('已签') === 'Checked in', tr('已签'));
  check('EN 无记录', tr('无记录') === 'No record', tr('无记录'));

  // loadSettings applies intl_checkin (default true when absent).
  await page.loadSettings(false);
  await settle();
  check('loadSettings 回填 intl_checkin=false',
    document.getElementById('setIntlCheckin').checked === false);
  check('intl_checkin=false 状态显示未启用',
    document.getElementById('setIntlCheckinState').textContent === '(未启用)');
  SETTINGS = {panel_password_is_default: false, api_keys: [], limits: {}};
  await page.loadSettings(false);
  await settle();
  check('缺失 intl_checkin 默认按开启回填',
    document.getElementById('setIntlCheckin').checked === true);
  check('默认开启状态显示已启用',
    document.getElementById('setIntlCheckinState').textContent === '(已启用)');

  // Toggle saves {intl_checkin: bool} to /settings/save and applies server reply.
  POSTS = [];
  const toggle = document.getElementById('setIntlCheckin');
  toggle.checked = false;
  SAVE_REPLY = {ok: true, intl_checkin: false};
  await page.saveIntlCheckin(toggle);
  await settle();
  const savePost = POSTS.find(p => p.url === '/settings/save');
  check('保存国际版签到开关 POST /settings/save', !!savePost, JSON.stringify(POSTS));
  check('保存请求体为 {intl_checkin: false}',
    savePost && JSON.stringify(savePost.body) === JSON.stringify({intl_checkin: false}),
    savePost && JSON.stringify(savePost.body));
  check('保存后回填未启用', toggle.checked === false &&
    document.getElementById('setIntlCheckinState').textContent === '(未启用)');
  check('保存后恢复开关可用', toggle.disabled === false);

  check('saveIntlCheckin 已定义', typeof page.saveIntlCheckin === 'function');

  // Manual button posts {realm:'intl'} and restores the button.
  POSTS = [];
  logs.length = 0;
  SERVER_ACCOUNTS.length = 0;
  SERVER_ACCOUNTS.push(
    {uid: 'i1', nickname: '国际一', realm: 'intl', enabled: true, tasksEnabled: true},
  );
  const btn = {disabled: false, textContent: '一键国际版签到'};
  await page.doIntlCheckin(btn);
  await settle();
  const checkinPost = POSTS.find(p => p.url === '/accounts/checkin');
  check('国际版签到按钮 POST /accounts/checkin', !!checkinPost, JSON.stringify(POSTS));
  check('请求体带 realm=intl',
    checkinPost && JSON.stringify(checkinPost.body) === JSON.stringify({realm: 'intl'}),
    checkinPost && JSON.stringify(checkinPost.body));
  check('按钮结束后恢复可用与文案',
    btn.disabled === false && btn.textContent === '一键国际版签到');

  // Activity status tracks intl daily_chat (kind) and checkin (s.checkin) separately.
  HISTORY = {rows: [
    {uid: 'a1', task: 'daily_chat', ok: true, ts: TODAY + 'T08:00:00', message: 'ok'},
    {uid: 'a2', task: 'checkin', ok: true, ts: TODAY + 'T07:00:00', message: 'ok'},
    {uid: 'a3', task: 'checkin', ok: false, ts: TODAY + 'T07:00:00', message: 'fail'},
  ]};
  await page.loadActivityToday();
  const a1 = {uid: 'a1', realm: 'intl', enabled: true, tasksEnabled: true};
  const a2 = {uid: 'a2', realm: 'intl', enabled: true, tasksEnabled: true};
  const a3 = {uid: 'a3', realm: 'intl', enabled: true, tasksEnabled: true};
  const a4 = {uid: 'a4', realm: 'intl', enabled: true, tasksEnabled: true,
    lastCheckin: TODAY + ' 06:00:00', lastDailyChat: TODAY + ' 09:00:00'};
  const s1 = page.activityStatusOf(a1);
  const s2 = page.activityStatusOf(a2);
  const s3 = page.activityStatusOf(a3);
  const s4 = page.activityStatusOf(a4);
  check('国际版 daily_chat 保留顶层 kind',
    s1.kind === 'ok' && s1.checkin.kind === 'none', JSON.stringify(s1));
  check('国际版 checkin 记录进入 s.checkin 且不冒充 daily_chat',
    s2.checkin.kind === 'ok' && s2.kind === 'none', JSON.stringify(s2));
  check('国际版签到失败记录为 failed', s3.checkin.kind === 'failed', JSON.stringify(s3));
  check('国际版 lastCheckin/lastDailyChat 当日回落',
    s4.checkin.kind === 'done' && s4.kind === 'done', JSON.stringify(s4));
  const chip2 = page.activityStatusChip(a2);
  check('国际版账号行同时显示今日签到与今日活跃徽章',
    chip2.includes('今日签到 · 成功') && chip2.includes('今日活跃 · 无记录'), chip2);
  const chip4 = page.activityStatusChip(a4);
  check('国际版活跃完成徽章保持兼容',
    chip4.includes('今日活跃 · 已完成') && chip4.includes('今日签到 · 已完成'), chip4);

  // pendingDailyChatAccounts still only depends on daily_chat status.
  setAccounts([
    {uid: 'a1', nickname: '活跃已完成', realm: 'intl', enabled: true, tasksEnabled: true},
    {uid: 'a2', nickname: '仅签到', realm: 'intl', enabled: true, tasksEnabled: true},
  ]);
  page.updateTaskPageCheckinCards();
  const pending = page.pendingDailyChatAccounts().map(a => a.uid);
  check('pendingDailyChatAccounts 不受签到状态影响',
    JSON.stringify(pending) === JSON.stringify(['a2']), JSON.stringify(pending));

  // Intl checkin card counts eligible personal accounts only.
  const chkEl = document.getElementById('intlTodayCheckinState');
  const chkCard = document.getElementById('cardIntlTodayCheckin');
  setAccounts([
    {uid: 'a1', nickname: '已签活跃', realm: 'intl', enabled: true, tasksEnabled: true, lastCheckin: TODAY + ' 08:00:00'},
    {uid: 'a2', nickname: '流水已签', realm: 'intl', enabled: true, tasksEnabled: true},
    {uid: 'a5', nickname: '还没签', realm: 'intl', enabled: true, tasksEnabled: true},
    {uid: 'k1', nickname: 'APIKey', realm: 'intl', enabled: true, tasksEnabled: true, apiKey: true},
    {uid: 'e1', nickname: '企业号', realm: 'intl', enabled: true, tasksEnabled: true, enterpriseId: 'ent-1'},
    {uid: 'b1', nickname: '封禁号', realm: 'intl', enabled: true, tasksEnabled: true, accountBanned: true},
    {uid: 'off', nickname: '停用', realm: 'intl', enabled: false, tasksEnabled: false},
    {uid: 'cn1', nickname: '国内', realm: 'cn', enabled: true, tasksEnabled: true},
  ]);
  page.updateTaskPageCheckinCards();
  check('国际版签到卡片统计部分已签 (2/3)', chkEl.innerHTML.includes('部分已签 (2/3)'), chkEl.innerHTML);
  check('国际版签到卡片 title 列出未签到账号',
    chkEl.title.includes('还没签') && !chkEl.title.includes('已签活跃') &&
    !chkEl.title.includes('APIKey') && !chkEl.title.includes('企业号') &&
    !chkEl.title.includes('封禁号'), JSON.stringify(chkEl.title));
  check('整个签到卡片挂上同一份 title', chkCard.title === chkEl.title, JSON.stringify(chkCard.title));

  // All done / none done / no accounts states.
  setAccounts([
    {uid: 'a1', nickname: '已签一', realm: 'intl', enabled: true, tasksEnabled: true, lastCheckin: TODAY + ' 08:00:00'},
    {uid: 'a2', nickname: '已签二', realm: 'intl', enabled: true, tasksEnabled: true, lastCheckin: TODAY + ' 08:30:00'},
  ]);
  page.updateTaskPageCheckinCards();
  check('全部签到显示今日已签 (2/2)', chkEl.innerHTML.includes('今日已签 (2/2)'), chkEl.innerHTML);
  check('全部签到 title 提示都已签到', chkEl.title.includes('都已签到'), chkEl.title);
  setAccounts([
    {uid: 'a1', nickname: '未签一', realm: 'intl', enabled: true, tasksEnabled: true},
  ]);
  page.updateTaskPageCheckinCards();
  check('全部未签显示今日未签 (0/1)', chkEl.innerHTML.includes('今日未签 (0/1)'), chkEl.innerHTML);
  setAccounts([{uid: 'cn1', nickname: '国内', realm: 'cn', enabled: true, tasksEnabled: true}]);
  page.updateTaskPageCheckinCards();
  check('无国际账号显示无国际账号', chkEl.textContent === '无国际账号', chkEl.textContent);
  check('无国际账号时清空 title', chkEl.title === '' && chkCard.title === '', JSON.stringify(chkEl.title));

  // Activity history labels: intl checkin vs CN checkin.
  check('activityTaskLabel 国际版签到',
    page.activityTaskLabel({task: 'checkin', realm: 'intl'}) === '国际版签到',
    page.activityTaskLabel({task: 'checkin', realm: 'intl'}));
  check('activityTaskLabel 国内版签到保持',
    page.activityTaskLabel({task: 'checkin', realm: 'cn'}) === '国内版签到',
    page.activityTaskLabel({task: 'checkin', realm: 'cn'}));
  check('activityHistoryRow 显示国际版签到',
    page.activityHistoryRow({uid: 'i1', realm: 'intl', task: 'checkin', ok: true, ts: TODAY + 'T08:00:00'})
      .includes('国际版签到'));

  console.log = realLog;
  console.log('intl check-in assertions passed (' + checks + ' checks)');
})().catch(e => { console.log = realLog; console.error(e); process.exit(1); });
