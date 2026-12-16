/* 模型目录「思考档位」列的选择器与强制覆盖。
 *
 * Task 3 把 model_reasoning_efforts 接到面板模型目录：每个可选择的模型渲染
 * 档位下拉框（跟随客户端 / 可用档位 / 关闭思考）与「强制覆盖」复选框，
 * 保存只提交该模型的一条规则并合并服务端返回的完整规则表。
 *
 * Run with Node:
 *   DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_model_reasoning_controls.js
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

/* ---- 1. 静态契约：i18n 与 loadSettings 接线 ------------------------- */
check('EN 词条包含跟随客户端',
  script.includes("'跟随客户端': 'Follow client'"));
check('EN 词条包含关闭思考 (none)',
  script.includes("'关闭思考 (none)': 'Disable reasoning (none)'"));
check('EN 词条包含强制覆盖',
  script.includes("'强制覆盖': 'Override client'"));
check('EN 词条包含思考档位',
  script.includes("'思考档位': 'Reasoning levels'"));
check('正體中文词条包含思考档位',
  script.includes('"思考档位": "思考檔位"'));
check('正體中文词条包含跟随客户端',
  script.includes('"跟随客户端": "跟隨用戶端"'));
check('正體中文词条包含关闭思考 (none)',
  script.includes('"关闭思考 (none)": "關閉思考 (none)"'));
check('正體中文词条包含强制覆盖',
  script.includes('"强制覆盖": "強制覆寫"'));
check('loadSettings 从 /settings 写入 MODEL_REASONING_EFFORTS',
  /window\.MODEL_REASONING_EFFORTS\s*=\s*normalizeModelReasoningEffortRules\(data\.model_reasoning_efforts\)/.test(script));
check('renderAvailableModels 调用 renderModelReasoningControl(m)',
  /effort \+= renderModelReasoningControl\(m\)/.test(script));

/* ---- 2. 沙箱运行：读取、渲染、保存 ---------------------------------- */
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
  model_reasoning_efforts: {
    ' DeepSeek-V4 ': {effort: 'HIGH', override: true},
    other: {effort: 'low', override: false},
  },
  version: 'v-test',
  accounts_dir: '/data/accounts',
};

const tbody = dom.makeElement('tbody');
const calls = [];
let saveHandler = null;
const page = loadDashboard({
  querySelector: {'#modelsTable tbody': tbody},
  fetch: (url, opts) => {
    const target = String(url);
    const method = (opts && opts.method) || 'GET';
    calls.push({url: target, method, body: opts && opts.body});
    if(target === '/settings') return jsonResponse(SETTINGS);
    if(target === '/settings/save' && saveHandler) return saveHandler(opts);
    return jsonResponse({current: 'intl', accounts: [], slots: [], data: [],
      results: [], byAccount: [], rows: [], total: 0});
  },
});

const settle = () => new Promise(resolve => setImmediate(resolve));

(async () => {
  await settle();
  await page.loadSettings(false);
  await settle();

  const normalized = page.MODEL_REASONING_EFFORTS || {};
  check('loadSettings 归一化模型 ID 为小写并保留规则',
    JSON.stringify(normalized) === JSON.stringify({
      'deepseek-v4': {effort: 'high', override: true},
      other: {effort: 'low', override: false},
    }), JSON.stringify(normalized));

  /* ---- 2a. 选择器渲染规则 ------------------------------------------ */
  const selectable = page.renderModelReasoningControl({
    id: 'DeepSeek-V4',
    reasoning_efforts: ['low', 'high', 'none'],
    reasoning_can_disable: true,
  });
  check('可选择模型渲染选择器',
    selectable.includes('<select') && selectable.includes('data-model-effort-id="deepseek-v4"'),
    selectable);
  check('空选项为跟随客户端',
    selectable.includes('<option value="">跟随客户端</option>'), selectable);
  check('档位包含 low/high 且 none 不重复',
    selectable.includes('value="low"') && selectable.includes('value="high"')
      && (selectable.match(/value="none"/g) || []).length === 1,
    selectable);
  check('可关闭模型渲染关闭思考 (none)',
    selectable.includes('value="none"') && selectable.includes('关闭思考 (none)'), selectable);
  check('当前规则高亮 high 并勾选强制覆盖',
    /<option value="high" selected>high<\/option>/.test(selectable)
      && /<input type="checkbox" checked/.test(selectable)
      && selectable.includes('强制覆盖'),
    selectable);

  const noDisable = page.renderModelReasoningControl({
    id: 'm-no-disable',
    reasoning_efforts: ['low', 'high'],
    reasoning_can_disable: false,
  });
  check('不可关闭模型不渲染 none 选项',
    noDisable.includes('<select') && !noDisable.includes('value="none"')
      && !noDisable.includes('关闭思考 (none)'),
    noDisable);

  const fixed = page.renderModelReasoningControl({
    id: 'm-fixed',
    reasoning_fixed_effort: 'high',
    reasoning_efforts: ['high'],
  });
  check('固定档位模型不渲染选择器', fixed === '', fixed);

  const single = page.renderModelReasoningControl({
    id: 'm-single',
    reasoning_efforts: ['high'],
    reasoning_can_disable: false,
  });
  check('只有一个档位且不可关闭时不渲染选择器', single === '', single);

  const onlyDisable = page.renderModelReasoningControl({
    id: 'm-only-disable',
    reasoning_efforts: ['none'],
    reasoning_can_disable: true,
  });
  check('只有 none 但可关闭时仍渲染关闭选项',
    onlyDisable.includes('<select') && onlyDisable.includes('value="none"'),
    onlyDisable);

  /* ---- 2b. renderAvailableModels 把控件挂进思考档位列 -------------- */
  page.MODEL_REASONING_EFFORTS = {'deepseek-v4': {effort: 'high', override: true}};
  page.MODELS_DATA = [{
    id: 'DeepSeek-V4',
    name: 'DeepSeek V4',
    reasoning_efforts: ['low', 'high', 'none'],
    reasoning_can_disable: true,
    reasoning_default_effort: 'high',
  }];
  page.renderAvailableModels();
  check('模型目录行包含思考档位选择器',
    tbody.innerHTML.includes('data-model-effort-id="deepseek-v4"')
      && tbody.innerHTML.includes('强制覆盖'),
    tbody.innerHTML);

  /* ---- 2c. 保存局部规则、禁用控件、合并返回、归一化 ----------------- */
  page.MODEL_REASONING_EFFORTS = {other: {effort: 'low', override: false}};
  calls.length = 0;
  let renderCalls = 0;
  page.renderAvailableModels = () => { renderCalls += 1; };
  let resolveSave;
  saveHandler = () => new Promise(resolve => {
    resolveSave = () => resolve(jsonResponse({
      model_reasoning_efforts: {
        Other: {effort: 'low', override: false},
        'DeepSeek-V4': {effort: 'high', override: true},
      },
    }));
  });
  const row = dom.makeElement('div');
  row.dataset.modelEffortId = 'deepseek-v4';
  const selectEl = dom.makeElement('select');
  selectEl.value = 'high';
  const boxEl = dom.makeElement('input');
  boxEl.type = 'checkbox';
  boxEl.checked = true;
  row.querySelector = selector => selector === 'select' ? selectEl
    : (selector === 'input[type="checkbox"]' ? boxEl : null);
  const control = dom.makeElement('select');
  control.closest = () => row;

  const saving = page.saveModelReasoningControl(control);
  await settle();
  const posts = calls.filter(c => c.method === 'POST' && c.url === '/settings/save');
  check('保存只提交一个模型的规则',
    posts.length === 1
      && JSON.stringify(JSON.parse(posts[0].body)) === JSON.stringify({
        model_reasoning_efforts: {'deepseek-v4': {effort: 'high', override: true}},
      }), posts.length ? posts[0].body : 'no POST');
  check('保存期间禁用选择器与复选框',
    selectEl.disabled === true && boxEl.disabled === true && control.disabled === true);
  check('保存完成前不重绘', renderCalls === 0, String(renderCalls));

  const duplicate = page.saveModelReasoningControl(control);
  await settle();
  check('保存进行中忽略重复提交',
    calls.filter(c => c.method === 'POST' && c.url === '/settings/save').length === 1);
  await duplicate;

  resolveSave();
  await saving;
  check('保存后重绘模型目录', renderCalls === 1, String(renderCalls));
  check('保存后合并规则并归一化模型 ID/档位',
    JSON.stringify(page.MODEL_REASONING_EFFORTS) === JSON.stringify({
      other: {effort: 'low', override: false},
      'deepseek-v4': {effort: 'high', override: true},
    }), JSON.stringify(page.MODEL_REASONING_EFFORTS));

  /* ---- 2d. 清空档位即删除规则 ------------------------------------- */
  page.MODEL_REASONING_EFFORTS = {
    'deepseek-v4': {effort: 'high', override: true},
    other: {effort: 'low', override: false},
  };
  let removalBody = null;
  saveHandler = opts => {
    removalBody = JSON.parse(String(opts.body || '{}'));
    return jsonResponse({model_reasoning_efforts: {
      other: {effort: 'low', override: false},
    }});
  };
  const row2 = dom.makeElement('div');
  row2.dataset.modelEffortId = 'deepseek-v4';
  const select2 = dom.makeElement('select');
  select2.value = '';
  row2.querySelector = selector => selector === 'select' ? select2 : null;
  const control2 = dom.makeElement('select');
  control2.closest = () => row2;
  await page.saveModelReasoningControl(control2);
  check('清空档位提交空 effort 且 override=false',
    removalBody && JSON.stringify(removalBody) === JSON.stringify({
      model_reasoning_efforts: {'deepseek-v4': {effort: '', override: false}},
    }), JSON.stringify(removalBody));
  check('服务端返回无该模型时删除本地规则',
    JSON.stringify(page.MODEL_REASONING_EFFORTS) === JSON.stringify({
      other: {effort: 'low', override: false},
    }), JSON.stringify(page.MODEL_REASONING_EFFORTS));

  /* ---- 2e. 保存失败提示且不改本地规则 ----------------------------- */
  page.MODEL_REASONING_EFFORTS = {other: {effort: 'low', override: false}};
  const toasts = [];
  page.toast = (msg, kind) => toasts.push([String(msg), kind]);
  saveHandler = () => jsonResponse({error: {message: 'unsupported effort'}}, 500);
  renderCalls = 0;
  const row3 = dom.makeElement('div');
  row3.dataset.modelEffortId = 'deepseek-v4';
  const select3 = dom.makeElement('select');
  select3.value = 'high';
  const box3 = dom.makeElement('input');
  box3.type = 'checkbox';
  box3.checked = false;
  row3.querySelector = selector => selector === 'select' ? select3
    : (selector === 'input[type="checkbox"]' ? box3 : null);
  const control3 = dom.makeElement('select');
  control3.closest = () => row3;
  await page.saveModelReasoningControl(control3);
  check('保存失败弹出错误 toast',
    toasts.length === 1 && toasts[0][0].indexOf('保存失败') >= 0
      && toasts[0][0].indexOf('unsupported effort') >= 0 && toasts[0][1] === 'bad',
    JSON.stringify(toasts));
  check('保存失败不改本地规则',
    JSON.stringify(page.MODEL_REASONING_EFFORTS) === JSON.stringify({
      other: {effort: 'low', override: false},
    }), JSON.stringify(page.MODEL_REASONING_EFFORTS));
  check('保存失败后恢复控件并重绘',
    select3.disabled === false && box3.disabled === false && renderCalls === 1,
    JSON.stringify({selectDisabled: select3.disabled, boxDisabled: box3.disabled, renderCalls}));

  console.log('model reasoning control assertions passed (' + checks + ' checks)');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
