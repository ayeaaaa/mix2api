/* Raccoon 看板与设置的契约。
 *
 * Task 4 把 Task 1–3 的后端能力接到面板上：媒体能力开关、媒体出口选项、
 * 直接粘贴 auth.json 的导入控件，以及 session_capped / needs_relogin 状态。
 * 这里钉住设置区确实有这些控件、保存 payload 带 media_enabled，并且账号状态
 * 在「已停用」之前优先显示「需要重新登录」。
 */
'use strict';
const assert = require('assert');
const {dashboardHtml, dashboardScript} = require('./_dashboard_source.js');
const {loadDashboard} = require('./_dashboard_sandbox.js');
const dom = require('./_dom_stub.js');

const html = dashboardHtml();
const script = dashboardScript();

const sectionStart = html.indexOf('id="raccoonSettingsSection"');
const sectionEnd = html.indexOf('id="doubaoSettingsSection"');
assert.ok(sectionStart > 0 && sectionEnd > sectionStart, '找不到小浣熊设置区块');
const settingsSection = html.slice(sectionStart, sectionEnd);

assert.ok(settingsSection.includes('id="raccoonMediaEnabled"'),
  '小浣熊设置区应有媒体能力开关');
assert.ok(settingsSection.includes('启用小浣熊媒体能力'),
  '媒体开关应有明确中文标签');
assert.ok(settingsSection.includes('id="raccoonSettingsAuthInput"'),
  '小浣熊设置区应有粘贴 auth.json 的输入框');
assert.ok(settingsSection.includes('importRaccoonSettingsAuth(this)'),
  '设置区导入按钮应复用 auth.json 导入流程');

const realmStart = html.indexOf('id="setMediaRealm"');
const realmEnd = html.indexOf('</select>', realmStart);
assert.ok(realmStart > 0 && realmEnd > realmStart, '找不到媒体出口下拉框');
const realmSelect = html.slice(realmStart, realmEnd);
assert.ok(realmSelect.includes('<option value="raccoon">'),
  '媒体出口下拉框应能选择小浣熊');

assert.ok(script.includes('media_enabled: !!(document.getElementById("raccoonMediaEnabled")'),
  'saveRaccoonSettings 应把媒体开关写进 payload');
assert.ok(script.includes("'需要重新登录'"),
  '需要重新登录应有独立英文翻译');
assert.ok(script.includes("'启用小浣熊媒体能力'"),
  '媒体开关应有英文翻译');

const calls = [];
const page = loadDashboard({
  fetch: (url, options) => {
    calls.push({url: url, options: options || {}});
    const payload = url === '/realm' ? {current: 'raccoon', options: ['raccoon']} : {};
    return Promise.resolve({
      status: 200, ok: true,
      json: () => Promise.resolve(payload),
      text: () => Promise.resolve(JSON.stringify(payload)),
    });
  },
});

// 回填：设置视图里的 media_enabled 要落到复选框。
page.renderRaccoonSettings({
  enabled: true, media_enabled: true, daily_active: false,
  timeout_seconds: 60, stream_timeout_seconds: 900, max_concurrent: 1,
  accounts: 1, healthy: 1,
});
assert.equal(dom.byId('raccoonMediaEnabled').checked, true,
  'media_enabled=true 没有回填到复选框');

// 保存：复选框状态必须原样提交到既有 /settings/save。
dom.byId('raccoonEnabled').checked = true;
dom.byId('raccoonMediaEnabled').checked = true;
dom.byId('raccoonTimeout').value = '60';
dom.byId('raccoonStreamTimeout').value = '900';
dom.byId('raccoonMaxConcurrent').value = '1';

(async () => {
  await page.saveRaccoonSettings(null);
  const save = calls.find(c => c.url === '/settings/save');
  assert.ok(save, '保存小浣熊设置没有请求 /settings/save');
  const body = JSON.parse(save.options.body);
  assert.equal(body.raccoon.media_enabled, true,
    '保存 payload 的 media_enabled 不是复选框状态');

  // 解析失败时保留用户粘贴的内容，避免一次误点就清空输入。
  const inlineInput = page.document.getElementById('raccoonSettingsAuthInput');
  inlineInput.value = 'not json';
  await page.importRaccoonSettingsAuth(null);
  assert.equal(inlineInput.value, 'not json', '导入失败不应清空粘贴框');

  // 账号状态：needs_relogin 优先于 disabled；session_capped 给出 30 天说明。
  page.renderRaccoonAccounts({accounts: [
    {uid: 'capped', nickname: 'capped', disabled: true, needs_relogin: true,
     session_capped: true, cooling: false, credits: {}},
    {uid: 'disabled', nickname: 'disabled', disabled: true, needs_relogin: false,
     session_capped: false, cooling: false, credits: {}},
    {uid: 'cooling', nickname: 'cooling', disabled: false, needs_relogin: false,
     session_capped: false, cooling: true, credits: {}},
  ]});
  const rows = dom.byId('raccoonAccounts').innerHTML;
  const rowOf = uid => rows.split('<tr>').find(row => row.includes('>' + uid + '<')) || '';
  assert.ok(rows.includes('需要重新登录'), 'session_capped 账号应显示需要重新登录');
  assert.ok(rows.includes('30 天'), 'session_capped 账号应说明 30 天上限');
  assert.ok(!rowOf('capped').includes('已停用'),
    '需要重新登录的账号不应同时显示通用的已停用');
  assert.ok(rowOf('disabled').includes('已停用'), '普通停用账号仍应显示已停用');
  assert.ok(rowOf('cooling').includes('冷却中'), '冷却账号仍应显示冷却中');

  console.log('raccoon settings/media/auth assertions passed');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
