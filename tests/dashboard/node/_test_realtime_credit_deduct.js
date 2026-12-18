/* 实时积分扣减开关契约。
 *
 * 设置页必须有 #setRealtimeCreditDeduct，/settings 缺失或非 false 时勾上，
 * 保存时 POST /settings/save {realtime_credit_deduct: enabled}，并带简中/英文/繁中译文。
 * Run with Node.
 */
'use strict';
const assert = require('assert');
const {dashboardHtml, dashboardScript} = require('./_dashboard_source.js');
const {loadDashboard} = require('./_dashboard_sandbox.js');
const dom = require('./_dom_stub.js');

const html = dashboardHtml();
const script = dashboardScript();

assert.ok(html.includes('id="setRealtimeCreditDeduct"'),
  'dashboard missing #setRealtimeCreditDeduct');
assert.ok(html.includes('saveRealtimeCreditDeduct(this)'),
  'dashboard missing saveRealtimeCreditDeduct button');
assert.ok(html.includes('实时积分扣减'), 'dashboard missing Chinese label');
assert.ok(script.includes("'实时积分扣减': 'Real-time credit deduction'"),
  'dashboard missing English label translation');
assert.ok(script.includes('"实时积分扣减": "即時積分扣減"'),
  'dashboard missing Traditional Chinese label translation');
assert.ok(script.includes("'已保存实时积分扣减设置': 'Real-time credit deduction setting saved'"),
  'dashboard missing English toast translation');
assert.ok(script.includes('"已保存实时积分扣减设置": "已儲存即時積分扣減設定"'),
  'dashboard missing Traditional Chinese toast translation');

const SETTINGS = {
  ui_language: 'zh',
  api_keys: [],
  limits: {},
  realtime_credit_deduct: false,
};
const calls = [];
function fakeFetch(url) {
  calls.push(url);
  const payload = url === '/settings' ? SETTINGS
    : url === '/pricing' ? {models: 0, policies: 0, current: {}}
    : {current: 'intl', accounts: [], slots: [], data: [], results: [], byAccount: []};
  return Promise.resolve({
    status: 200, ok: true,
    json: () => Promise.resolve(payload),
    text: () => Promise.resolve(JSON.stringify(payload)),
  });
}

const page = loadDashboard({fetch: fakeFetch});

(async () => {
  await page.loadSettings(true);
  assert.equal(dom.byId('setRealtimeCreditDeduct').checked, false,
    'realtime_credit_deduct=false did not uncheck the toggle');

  SETTINGS.realtime_credit_deduct = true;
  await page.loadSettings(true);
  assert.equal(dom.byId('setRealtimeCreditDeduct').checked, true,
    'realtime_credit_deduct=true did not check the toggle');

  delete SETTINGS.realtime_credit_deduct;
  await page.loadSettings(true);
  assert.equal(dom.byId('setRealtimeCreditDeduct').checked, true,
    'missing realtime_credit_deduct should default to checked');

  const posts = [];
  page.postJSON = async (url, body) => {
    posts.push({url, body: JSON.parse(JSON.stringify(body))});
    return {ok: true};
  };
  page.loadSettings = async () => {};
  page.toast = () => {};

  dom.byId('setRealtimeCreditDeduct').checked = true;
  await page.saveRealtimeCreditDeduct(null);
  assert.equal(posts.length, 1);
  assert.equal(posts[0].url, '/settings/save');
  assert.equal(posts[0].body.realtime_credit_deduct, true);

  dom.byId('setRealtimeCreditDeduct').checked = false;
  await page.saveRealtimeCreditDeduct(null);
  assert.equal(posts.length, 2);
  assert.equal(posts[1].url, '/settings/save');
  assert.equal(posts[1].body.realtime_credit_deduct, false);

  console.log('realtime credit deduct settings assertions passed');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
