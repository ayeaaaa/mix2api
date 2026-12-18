/* 上游正文响应超时设置卡片：加载 / 解析 / 保存 / 三语翻译契约。
 *
 * Run with Node:
 *   DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_body_timeout_ui.js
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

/* ---- 1. 静态契约：卡片、输入、按钮与实现函数 ----------------------- */
check('HTML 包含上游正文响应超时标题', html.includes('上游正文响应超时'));
check('HTML 包含全局正文超时输入', html.includes('id="setBodyTimeout"'));
check('HTML 包含 low 强度输入', html.includes('id="setBodyTimeoutLow"'));
check('HTML 包含 medium 强度输入', html.includes('id="setBodyTimeoutMedium"'));
check('HTML 包含 high 强度输入', html.includes('id="setBodyTimeoutHigh"'));
check('HTML 包含 max 强度输入', html.includes('id="setBodyTimeoutMax"'));
check('HTML 包含按模型输入', html.includes('id="setBodyTimeoutModels"'));
check('HTML 包含模型×强度输入', html.includes('id="setBodyTimeoutCross"'));
check('HTML 包含保存正文超时按钮', /onclick="saveBodyTimeout\(this\)"/.test(html));
check('脚本实现 parseBodyTimeoutLines', /function parseBodyTimeoutLines\(/.test(script));
check('脚本实现 saveBodyTimeout', /async function saveBodyTimeout\(/.test(script));
check('脚本校验交叉项必须是非空 model|effort',
  /parts\.length !== 2/.test(script) && /parts\[0\]\.trim\(\) === ''/.test(script));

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
  upstream: {
    body_timeout_seconds: 240,
    body_timeout_by_effort: {high: 420},
    body_timeout_by_model: {'hy4flash-free': 180},
    body_timeout_by_model_effort: {'hy4flash-free|max': 600},
  },
};

const calls = [];
const page = loadDashboard({
  fetch: (url, opts) => {
    const target = String(url);
    const method = (opts && opts.method) || 'GET';
    calls.push({url: target, method, body: opts && opts.body});
    if(target === '/settings') return jsonResponse(SETTINGS);
    if(target === '/settings/save') return jsonResponse({ok: true});
    return jsonResponse({current: 'intl', accounts: [], slots: [], data: [],
      results: [], byAccount: [], rows: [], total: 0});
  },
});

const settle = () => new Promise(resolve => setImmediate(resolve));

(async () => {
  await settle();
  await page.loadSettings(false);
  await settle();

  /* ---- 2. 加载：全局、强度、模型、模型×强度与状态文本 ---------------- */
  check('loadSettings 回填全局正文超时', String(dom.byId('setBodyTimeout').value) === '240',
    String(dom.byId('setBodyTimeout').value));
  check('loadSettings 显示非默认状态', dom.byId('setBodyTimeoutState').textContent === '(240 秒)',
    dom.byId('setBodyTimeoutState').textContent);
  check('loadSettings 回填 high 强度', String(dom.byId('setBodyTimeoutHigh').value) === '420',
    String(dom.byId('setBodyTimeoutHigh').value));
  check('loadSettings 未配置强度留空', dom.byId('setBodyTimeoutLow').value === '',
    dom.byId('setBodyTimeoutLow').value);
  check('loadSettings 回填按模型表',
    dom.byId('setBodyTimeoutModels').value === 'hy4flash-free=180',
    dom.byId('setBodyTimeoutModels').value);
  check('loadSettings 回填模型×强度表',
    dom.byId('setBodyTimeoutCross').value === 'hy4flash-free|max=600',
    dom.byId('setBodyTimeoutCross').value);

  SETTINGS.upstream = {body_timeout_seconds: 300};
  await page.loadSettings(false);
  await settle();
  check('默认 300 时显示默认状态',
    String(dom.byId('setBodyTimeout').value) === '300' &&
    dom.byId('setBodyTimeoutState').textContent === '(默认 300 秒)',
    String(dom.byId('setBodyTimeout').value) + ' / ' + dom.byId('setBodyTimeoutState').textContent);
  check('未配置覆盖表时清空输入',
    dom.byId('setBodyTimeoutHigh').value === '' &&
    dom.byId('setBodyTimeoutModels').value === '' &&
    dom.byId('setBodyTimeoutCross').value === '',
    JSON.stringify({
      high: dom.byId('setBodyTimeoutHigh').value,
      models: dom.byId('setBodyTimeoutModels').value,
      cross: dom.byId('setBodyTimeoutCross').value,
    }));

  /* ---- 3. 行解析：合法输入与非法输入 --------------------------------- */
  const parsedModel = page.parseBodyTimeoutLines(
    'hy4flash-free=300\n\n deepseek-v4.1-flash = 180 ', false);
  check('按模型行解析 trim 键与值',
    JSON.stringify(parsedModel) === JSON.stringify({
      'hy4flash-free': 300, 'deepseek-v4.1-flash': 180,
    }), JSON.stringify(parsedModel));
  const parsedCross = page.parseBodyTimeoutLines(
    'hy4flash-free|high=420\nm|max = 600', true);
  check('模型×强度行解析',
    JSON.stringify(parsedCross) === JSON.stringify({
      'hy4flash-free|high': 420, 'm|max': 600,
    }), JSON.stringify(parsedCross));

  const badModelLines = ['noequals', '=30', 'm=0', 'm=86401', 'm=1.5', 'm=abc', 'm='];
  badModelLines.forEach(line => {
    let threw = false;
    try { page.parseBodyTimeoutLines(line, false); } catch(e) { threw = true; }
    check('非法按模型行被拒绝: ' + line, threw);
  });
  const badCrossLines = [
    'm=30', '|high=30', 'm|=30', 'm|high|max=30', 'm||high=30', ' | =30', 'm| =30',
  ];
  badCrossLines.forEach(line => {
    let threw = false;
    try { page.parseBodyTimeoutLines(line, true); } catch(e) { threw = true; }
    check('非法模型×强度行被拒绝: ' + line, threw);
  });

  /* ---- 4. 保存：请求体形状与按钮状态 --------------------------------- */
  const posts = [];
  const toasts = [];
  page.postJSON = async (url, body) => {
    posts.push({url, body: JSON.parse(JSON.stringify(body))});
    return {ok: true};
  };
  page.loadSettings = async () => {};
  page.toast = (msg, kind) => toasts.push([String(msg), kind]);

  dom.byId('setBodyTimeout').value = '300';
  dom.byId('setBodyTimeoutLow').value = '';
  dom.byId('setBodyTimeoutMedium').value = '120';
  dom.byId('setBodyTimeoutHigh').value = '420';
  dom.byId('setBodyTimeoutMax').value = '';
  dom.byId('setBodyTimeoutModels').value = 'hy4flash-free=180\ndeepseek-v4.1-flash=300';
  dom.byId('setBodyTimeoutCross').value = 'hy4flash-free|max=600\nm|high=30';
  const btn = dom.makeElement('button');
  await page.saveBodyTimeout(btn);
  check('保存提交一次 /settings/save',
    posts.length === 1 && posts[0].url === '/settings/save', JSON.stringify(posts));
  check('保存请求体只包含正文超时四个字段',
    posts.length === 1 && JSON.stringify(posts[0].body) === JSON.stringify({
      upstream: {
        body_timeout_seconds: 300,
        body_timeout_by_effort: {medium: 120, high: 420},
        body_timeout_by_model: {'hy4flash-free': 180, 'deepseek-v4.1-flash': 300},
        body_timeout_by_model_effort: {'hy4flash-free|max': 600, 'm|high': 30},
      },
    }), posts.length ? JSON.stringify(posts[0].body) : 'no POST');
  check('保存完成后恢复按钮', btn.disabled === false);
  check('保存成功提示为 ok', toasts.length === 1 && toasts[0][1] === 'ok',
    JSON.stringify(toasts));

  /* ---- 5. 非法输入不提交且给出 bad 提示 ------------------------------ */
  async function expectRejected(label, mutate, expectText){
    posts.length = 0;
    toasts.length = 0;
    mutate();
    const badBtn = dom.makeElement('button');
    await page.saveBodyTimeout(badBtn);
    check(label + ' 不提交请求', posts.length === 0, JSON.stringify(posts));
    check(label + ' 给出 bad 提示',
      toasts.length === 1 && toasts[0][1] === 'bad', JSON.stringify(toasts));
    if(expectText){
      check(label + ' 提示内容', toasts.length === 1 && toasts[0][0].includes(expectText),
        toasts.length ? toasts[0][0] : 'no toast');
    }
  }
  await expectRejected('全局 0 秒被拒绝', () => {
    dom.byId('setBodyTimeout').value = '0';
  }, '1–86400');
  await expectRejected('全局 86401 秒被拒绝', () => {
    dom.byId('setBodyTimeout').value = '86401';
  }, '1–86400');
  await expectRejected('全局非数字被拒绝', () => {
    dom.byId('setBodyTimeout').value = 'abc';
  }, '1–86400');
  dom.byId('setBodyTimeout').value = '300';
  await expectRejected('强度 0 秒被拒绝', () => {
    dom.byId('setBodyTimeoutLow').value = '0';
  }, 'low');
  dom.byId('setBodyTimeoutLow').value = '';
  await expectRejected('交叉项缺少分隔符被拒绝', () => {
    dom.byId('setBodyTimeoutCross').value = 'm=30';
  }, 'model|effort');
  await expectRejected('交叉项 effort 为空被拒绝', () => {
    dom.byId('setBodyTimeoutCross').value = 'm|=30';
  }, 'model|effort');
  await expectRejected('交叉项多余分隔符被拒绝', () => {
    dom.byId('setBodyTimeoutCross').value = 'm|high|max=30';
  }, 'model|effort');
  dom.byId('setBodyTimeoutCross').value = '';

  /* ---- 6. 三语翻译：新标签、说明、状态与 toast ----------------------- */
  const tr = s => page.WB_I18N.translate(s);
  const hant = s => page.WB_I18N.translateHant(s);
  function checkBoth(label, zh, en, hantText){
    const gotEn = tr(zh);
    const gotHant = hant(zh);
    check(label + ' EN 完整翻译', gotEn === en, gotEn);
    check(label + ' 正體中文完整翻译', gotHant === hantText, gotHant);
  }
  checkBoth('正文超时标题', '上游正文响应超时',
    'Upstream response-body timeout', '上游正文回應逾時');
  checkBoth('正文超时说明',
    '流式请求：首包后相邻数据之间的最大空闲；非流式请求：拿到响应头后等待正文读完的总上限（秒）。超时后先同账号、同模型重试一次，仍超时再换账号、同模型重试。默认 300。',
    'Streaming: the maximum idle gap between adjacent data chunks after the first chunk; non-streaming: the total limit for finishing the body after response headers (seconds). On timeout, retry once on the same account and model, then once on another account with the same model. Default 300.',
    '流式請求：首包後相鄰資料之間的最大空閒；非流式請求：拿到回應標頭後等待正文讀完的總上限（秒）。逾時後先同帳號、同模型重試一次，仍逾時再換帳號、同模型重試。預設 300。');
  checkBoth('覆盖优先级说明',
    '覆盖优先级：模型×思考强度 > 模型 > 思考强度 > 全局。留空表示跟随上一级。',
    'Override priority: model x effort > model > effort > global. Leave blank to inherit the next level.',
    '覆蓋優先順序：模型×思考強度 > 模型 > 思考強度 > 全域。留空表示跟隨上一級。');
  checkBoth('按强度标签', '按思考强度（秒，留空跟随全局）',
    'By reasoning effort (seconds, blank follows global)',
    '按思考強度（秒，留空跟隨全域）');
  checkBoth('按模型标签', '按模型（每行 model=秒）',
    'By model (one model=seconds per line)', '按模型（每行 model=秒）');
  checkBoth('模型×强度标签', '模型×思考强度（每行 model|effort=秒）',
    'Model x effort (one model|effort=seconds per line)',
    '模型×思考強度（每行 model|effort=秒）');
  checkBoth('自动重试徽章', '上游中断自动重试',
    'Auto-retried after upstream interruption', '上游中斷自動重試');
  checkBoth('自动重试徽章提示',
    '上游中断（正文超时，无正文），网关已自动同模型重试',
    'Upstream interrupted (body timeout before any content); the gateway automatically retried the same model',
    '上游中斷（正文逾時，無正文），閘道已自動同模型重試');
  checkBoth('正文超时秒数校验', '请输入 1–86400 的整数秒',
    'Enter a whole number of seconds from 1 to 86400', '請輸入 1–86400 的整數秒');
  checkBoth('键值格式错误前缀', '格式应为 key=秒：',
    'Format must be key=seconds: ', '格式應為 key=秒：');
  checkBoth('缺少键名错误', '缺少键名：',
    'Missing key name: ', '缺少鍵名：');
  checkBoth('秒数范围错误前缀', '秒数应为 1–86400 的整数：',
    'Seconds must be an integer from 1 to 86400: ', '秒數應為 1–86400 的整數：');
  checkBoth('交叉项格式错误前缀', '交叉项格式应为 model|effort=秒：',
    'Cross entry must be model|effort=seconds: ', '交叉項格式應為 model|effort=秒：');
  checkBoth('强度秒数错误', '思考强度 high 的秒数应为 1–86400 的整数',
    'Reasoning effort high seconds must be an integer from 1 to 86400',
    '思考強度 high 的秒數應為 1–86400 的整數');
  checkBoth('保存成功 toast', '已保存：上游正文响应超时 240 秒',
    'Saved: upstream response-body timeout 240 seconds',
    '已儲存：上游正文回應逾時 240 秒');
  checkBoth('默认状态文本', '(默认 300 秒)', '(default 300s)', '(預設 300 秒)');
  checkBoth('自定义状态文本', '(180 秒)', '(180s)', '(180 秒)');

  console.log('body timeout settings assertions passed: ' + checks + ' checks');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
