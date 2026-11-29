/* 通知设置页的前端契约。
 *
 * Task 4 adds the 「通知」 settings group between 自动化 and 稳定性 and one
 * notification section that consumes the masked /notifications/settings view.
 * The important safety property is the same as the Go side: raw secrets never
 * enter DOM values or go back on a blank save. Webhook is the strictest case
 * because the whole URL may be a bearer token, so the view only exposes
 * url_set/url_hint, never url.
 *
 * Run with Node:
 *   DASHBOARD_HTML=$PWD/internal/web/dashboard.html node tests/dashboard/node/_test_notifications.js
 */
'use strict';

const assert = require('node:assert');
const {dashboardHtml, dashboardScript} = require('./_dashboard_source.js');
const {loadDashboard} = require('./_dashboard_sandbox.js');
const dom = require('./_dom_stub.js');

const html = dashboardHtml();
const script = dashboardScript();

// ---- 1. Static section, group button and group mapping -------------------
const automationButton = html.indexOf('data-settings-group="automation"');
const notificationButton = html.indexOf('data-settings-group="notifications"');
const stabilityButton = html.indexOf('data-settings-group="stability"');
assert.ok(automationButton >= 0, 'automation settings group button is missing');
assert.ok(notificationButton > automationButton,
  'notifications settings group must come after automation');
assert.ok(stabilityButton > notificationButton,
  'notifications settings group must come before stability');

const sectionMatch = html.match(
  /<section[^>]*data-settings-group="notifications"[^>]*>[\s\S]*?<h2[^>]*>\s*([^<]*)/);
assert.ok(sectionMatch, 'notification settings section is missing');
assert.ok(sectionMatch[1].trim().indexOf('通知') === 0,
  'notification section h2 must begin with 通知, got: ' + sectionMatch[1].trim());

assert.ok(/'automation',\s*'notifications',\s*'stability'/.test(script),
  'NEXT_SETTINGS_GROUP_ORDER must place notifications between automation and stability');
assert.ok(/notifications:\s*\{[\s\S]{0,220}?items:\s*\['通知/.test(script),
  'NEXT_SETTINGS_GROUPS.notifications is missing its 通知 item');
assert.ok(html.includes(
  'html[data-ui="next"] #pageSettings:not(.page-nav-on) > .page-nav-body{display:block!important}'),
  'single-section settings groups must keep the settings content visible');

const testAllMatch = html.match(
  /<button[^>]*onclick="testNotificationChannel\('all', this\)"[^>]*>([^<]*)</);
assert.ok(testAllMatch, 'notification section must offer a test-all-channels button');
assert.equal(testAllMatch[1].trim(), '测试全部渠道', 'test-all button label');

// ---- 2. loadNotificationSettings fills the masked view --------------------
const VIEW = {
  enabled: true,
  node_name: 'edge-1',
  channels: {
    telegram: {enabled: true, chat_id: '-100123', token_set: true, token_hint: '********'},
    email: {enabled: false, host: 'smtp.example.com', port: 587,
            username: 'bot@example.com', password_set: true, password_hint: '********',
            from: 'bot@example.com', to: 'a@example.com, b@example.com', tls: 'starttls'},
    webhook: {enabled: true, url_set: true, url_hint: 'https://hooks.example.com/...',
              secret_set: true, secret_hint: '********'},
    pushplus: {enabled: false, topic: 'ops', token_set: true, token_hint: '********'},
  },
  events: {
    account_offline: {enabled: true, dedupe_minutes: 30},
    job_failed: {enabled: false, dedupe_minutes: 1440},
    low_credits: {enabled: true, dedupe_minutes: 720},
    request_errors: {enabled: true, dedupe_minutes: 15},
    account_abnormal: {enabled: false, dedupe_minutes: 45},
    usage_summary: {enabled: true, dedupe_minutes: 0},
  },
  thresholds: {low_credit_percent: 12.5, error_rate_percent: 25,
               min_requests: 30, window_minutes: 10},
  summaries: {
    daily: {enabled: true, time: '08:30'},
    weekly: {enabled: false, time: '10:00'},
    monthly: {enabled: true, time: '09:15'},
  },
};

const STATUS = {
  enabled: true,
  queue_len: 2,
  channels: {telegram: true, email: false, webhook: true, pushplus: false},
  last_deliveries: [
    {at: '2026-11-29 09:00:00', event: 'usage_summary', title: '每日汇总',
     severity: 'info', channel: 'telegram', ok: true, error: ''},
  ],
};

const calls = [];
const responses = {
  '/notifications/settings': VIEW,
  '/notifications/status': STATUS,
};
const page = loadDashboard({
  fetch: (url, options) => {
    const target = String(url);
    calls.push({url: target, method: (options && options.method) || 'GET',
                body: options && options.body});
    if(target === '/notifications/save') {
      return Promise.resolve({status: 200, ok: true,
        json: () => Promise.resolve(VIEW), text: () => Promise.resolve(JSON.stringify(VIEW))});
    }
    if(target === '/notifications/test') {
      return Promise.resolve({status: 200, ok: true,
        json: () => Promise.resolve({ok: true}), text: () => Promise.resolve('{"ok":true}')});
    }
    const payload = responses[target] || {};
    return Promise.resolve({status: 200, ok: true,
      json: () => Promise.resolve(payload), text: () => Promise.resolve(JSON.stringify(payload))});
  },
});

const element = id => dom.byId(id);
const settled = () => new Promise(resolve => process.nextTick(resolve));

(async () => {
  await page.loadNotificationSettings();
  await settled();

  // ---- 1b. The settings group itself is translated in EN and Hant -------
  assert.equal(page.WB_I18N.translate('通知'), 'Notifications',
    'notification group button/title must translate to English');
  assert.equal(page.WB_I18N.translate('账号异常、任务失败、额度与请求错误的推送渠道和用量汇总时间。'),
    'Notification channels for account abnormalities, job failures, quota and request errors, plus usage summary times.',
    'notification group description must translate to English');
  assert.equal(page.WB_I18N.translateHant('通知'), '通知',
    'notification group button/title must exist in Hant');
  assert.equal(page.WB_I18N.translateHant('账号异常、任务失败、额度与请求错误的推送渠道和用量汇总时间。'),
    '帳號異常、任務失敗、額度與請求錯誤的推送渠道和用量彙總時間。',
    'notification group description must translate to Hant');

  assert.equal(element('setNotifyEnabled').checked, true, 'master switch not filled');
  assert.equal(element('setNotifyNodeName').value, 'edge-1', 'node name not filled');

  assert.equal(element('setNotifyTelegramEnabled').checked, true, 'telegram toggle not filled');
  assert.equal(element('setNotifyTelegramChatID').value, '-100123', 'telegram chat id not filled');
  assert.equal(element('setNotifyTelegramToken').value, '', 'telegram token must never be written to the DOM');
  assert.equal(element('setNotifyTelegramToken').placeholder, '********',
    'telegram token placeholder should show the mask hint');
  assert.ok(element('setNotifyTelegramTokenState').textContent.indexOf('已设置') === 0,
    'telegram token state should say 已设置');
  assert.equal(element('setNotifyTelegramClearToken').checked, false,
    'clear-token checkbox must start unchecked');

  assert.equal(element('setNotifyEmailEnabled').checked, false, 'email toggle not filled');
  assert.equal(element('setNotifyEmailHost').value, 'smtp.example.com', 'smtp host not filled');
  assert.equal(element('setNotifyEmailPort').value, '587', 'smtp port not filled');
  assert.equal(element('setNotifyEmailUsername').value, 'bot@example.com', 'smtp username not filled');
  assert.equal(element('setNotifyEmailPassword').value, '', 'smtp password must never be written to the DOM');
  assert.equal(element('setNotifyEmailPassword').placeholder, '********', 'smtp password hint missing');
  assert.equal(element('setNotifyEmailFrom').value, 'bot@example.com', 'smtp from not filled');
  assert.equal(element('setNotifyEmailTo').value, 'a@example.com, b@example.com', 'smtp to not filled');
  assert.equal(element('setNotifyEmailTLS').value, 'starttls', 'smtp tls not filled');
  assert.ok(element('setNotifyEmailPasswordState').textContent.indexOf('已设置') === 0,
    'smtp password state should say 已设置');

  assert.equal(element('setNotifyWebhookEnabled').checked, true, 'webhook toggle not filled');
  assert.equal(element('setNotifyWebhookURL').value, '', 'webhook URL must never be written to the DOM');
  assert.equal(element('setNotifyWebhookURL').placeholder, 'https://hooks.example.com/...',
    'webhook URL placeholder should be the host-only hint');
  assert.ok(element('setNotifyWebhookURLState').textContent.indexOf('已设置') === 0,
    'webhook URL state should say 已设置');
  assert.equal(element('setNotifyWebhookSecret').value, '', 'webhook secret must never be written to the DOM');
  assert.equal(element('setNotifyWebhookSecret').placeholder, '********', 'webhook secret hint missing');

  assert.equal(element('setNotifyPushPlusEnabled').checked, false, 'pushplus toggle not filled');
  assert.equal(element('setNotifyPushPlusToken').value, '', 'pushplus token must never be written to the DOM');
  assert.equal(element('setNotifyPushPlusTopic').value, 'ops', 'pushplus topic not filled');

  assert.equal(element('setNotifyEventAccountOffline').checked, true, 'account_offline toggle not filled');
  assert.equal(element('setNotifyEventJobFailed').checked, false, 'job_failed toggle not filled');
  assert.equal(element('setNotifyEventLowCredits').checked, true, 'low_credits toggle not filled');
  assert.equal(element('setNotifyEventRequestErrors').checked, true, 'request_errors toggle not filled');
  assert.equal(element('setNotifyEventAccountAbnormal').checked, false, 'account_abnormal toggle not filled');
  assert.equal(element('setNotifyEventUsageSummary').checked, true, 'usage_summary toggle not filled');
  assert.equal(element('setNotifyDedupeAccountOffline').value, '30', 'account_offline dedupe not filled');
  assert.equal(element('setNotifyDedupeJobFailed').value, '1440', 'job_failed dedupe not filled');

  assert.equal(element('setNotifyLowCreditPercent').value, '12.5', 'low credit percent not filled');
  assert.equal(element('setNotifyErrorRatePercent').value, '25', 'error rate percent not filled');
  assert.equal(element('setNotifyMinRequests').value, '30', 'min requests not filled');
  assert.equal(element('setNotifyWindowMinutes').value, '10', 'window minutes not filled');

  assert.equal(element('setNotifyDailyEnabled').checked, true, 'daily summary toggle not filled');
  assert.equal(element('setNotifyDailyTime').value, '08:30', 'daily summary time not filled');
  assert.equal(element('setNotifyWeeklyEnabled').checked, false, 'weekly summary toggle not filled');
  assert.equal(element('setNotifyWeeklyTime').value, '10:00', 'weekly summary time not filled');
  assert.equal(element('setNotifyMonthlyEnabled').checked, true, 'monthly summary toggle not filled');
  assert.equal(element('setNotifyMonthlyTime').value, '09:15', 'monthly summary time not filled');

  // ---- 3. Blank secrets never go back on save ----------------------------
  calls.length = 0;
  element('setNotifyEnabled').checked = false;
  element('setNotifyNodeName').value = 'edge-2';
  element('setNotifyEventJobFailed').checked = true;
  element('setNotifyDedupeJobFailed').value = '90';
  element('setNotifyLowCreditPercent').value = '15';
  element('setNotifyErrorRatePercent').value = '30';
  element('setNotifyMinRequests').value = '40';
  element('setNotifyWindowMinutes').value = '12';
  await page.saveNotificationSettings({disabled: false});
  await settled();

  const saveCalls = calls.filter(c => c.method === 'POST' && c.url === '/notifications/save');
  assert.equal(saveCalls.length, 1, 'save should POST /notifications/save exactly once');
  const saved = JSON.parse(saveCalls[0].body);

  assert.equal(saved.enabled, false, 'master switch not saved');
  assert.equal(saved.node_name, 'edge-2', 'node name not saved');
  assert.equal(saved.channels.telegram.enabled, true, 'telegram enabled not saved');
  assert.equal(saved.channels.telegram.chat_id, '-100123', 'telegram chat id not saved');
  assert.ok(!Object.prototype.hasOwnProperty.call(saved.channels.telegram, 'token'),
    'blank telegram token must not be sent back');
  assert.equal(saved.channels.email.host, 'smtp.example.com', 'smtp host not saved');
  assert.equal(saved.channels.email.port, 587, 'smtp port should be a number');
  assert.equal(saved.channels.email.tls, 'starttls', 'smtp tls not saved');
  assert.ok(!Object.prototype.hasOwnProperty.call(saved.channels.email, 'password'),
    'blank smtp password must not be sent back');
  assert.ok(!Object.prototype.hasOwnProperty.call(saved.channels.webhook, 'url'),
    'blank webhook URL must not be sent back');
  assert.ok(!Object.prototype.hasOwnProperty.call(saved.channels.webhook, 'secret'),
    'blank webhook secret must not be sent back');
  assert.ok(!Object.prototype.hasOwnProperty.call(saved.channels.pushplus, 'token'),
    'blank pushplus token must not be sent back');
  assert.ok(!saved.channels.telegram.clear_token && !saved.channels.email.clear_password &&
            !saved.channels.webhook.clear_url && !saved.channels.webhook.clear_secret &&
            !saved.channels.pushplus.clear_token,
    'clear flags must stay unset when no clear box is checked');
  assert.equal(saved.events.account_offline.enabled, true, 'event switch not saved');
  assert.equal(saved.events.job_failed.enabled, true, 'job_failed switch not saved');
  assert.equal(saved.events.job_failed.dedupe_minutes, 90, 'job_failed dedupe not saved');
  assert.equal(saved.thresholds.low_credit_percent, 15, 'low credit percent not saved');
  assert.equal(saved.thresholds.error_rate_percent, 30, 'error rate percent not saved');
  assert.equal(saved.thresholds.min_requests, 40, 'min requests not saved');
  assert.equal(saved.thresholds.window_minutes, 12, 'window minutes not saved');
  assert.equal(saved.summaries.daily.enabled, true, 'daily summary not saved');
  assert.equal(saved.summaries.daily.time, '08:30', 'daily summary time not saved');
  assert.equal(saved.summaries.weekly.enabled, false, 'weekly summary not saved');
  assert.equal(saved.summaries.monthly.time, '09:15', 'monthly summary time not saved');

  // ---- 4. Typed secrets and explicit clear flags are forwarded -----------
  calls.length = 0;
  element('setNotifyTelegramToken').value = '999:new-token';
  element('setNotifyWebhookURL').value = 'https://hooks.example.com/new?token=abc';
  element('setNotifyWebhookClearSecret').checked = true;
  await page.saveNotificationSettings({disabled: false});
  await settled();
  const secretSave = calls.filter(c => c.method === 'POST' && c.url === '/notifications/save');
  assert.equal(secretSave.length, 1);
  const secretBody = JSON.parse(secretSave[0].body);
  assert.equal(secretBody.channels.telegram.token, '999:new-token',
    'typed telegram token should be sent');
  assert.equal(secretBody.channels.webhook.url, 'https://hooks.example.com/new?token=abc',
    'typed webhook URL should be sent');
  assert.equal(secretBody.channels.webhook.clear_secret, true,
    'checked clear box should be sent as true');
  assert.ok(!Object.prototype.hasOwnProperty.call(secretBody.channels.webhook, 'secret'),
    'clearing must not send the old or a blank secret value');

  // ---- 5. Test button targets the selected channel ----------------------
  calls.length = 0;
  const testButton = {disabled: false, textContent: '发送测试'};
  await page.testNotificationChannel('webhook', testButton);
  await settled();
  const testCalls = calls.filter(c => c.method === 'POST' && c.url === '/notifications/test');
  assert.equal(testCalls.length, 1, 'test should POST /notifications/test once');
  assert.deepStrictEqual(JSON.parse(testCalls[0].body), {channel: 'webhook'},
    'test should name the selected channel');
  assert.equal(testButton.disabled, false, 'test button should be re-enabled');
  assert.equal(testButton.textContent, '发送测试', 'test button label should be restored');

  // ---- 5b. Test-all action sends channel "all" --------------------------
  calls.length = 0;
  const testAllButton = {disabled: false, textContent: '测试全部渠道'};
  await page.testNotificationChannel('all', testAllButton);
  await settled();
  const allCalls = calls.filter(c => c.method === 'POST' && c.url === '/notifications/test');
  assert.equal(allCalls.length, 1, 'test-all should POST /notifications/test once');
  assert.deepStrictEqual(JSON.parse(allCalls[0].body), {channel: 'all'},
    'test-all should request every enabled channel');
  assert.equal(testAllButton.disabled, false, 'test-all button should be re-enabled');
  assert.equal(testAllButton.textContent, '测试全部渠道', 'test-all label should be restored');

  // ---- 6. Section belongs to NEXT_SETTINGS_GROUPS.notifications ---------
  const notifySection = dom.makeElement('section');
  notifySection.setAttribute('data-settings-group', 'notifications');
  const basicSection = dom.makeElement('section');
  basicSection.setAttribute('data-settings-group', 'basic');
  dom.byId('pageSettings').querySelectorAll = () => [notifySection, basicSection];
  page.nextSettingsGroup('notifications', null, {noScroll: true, noUrl: true});
  assert.equal(notifySection.hidden, false,
    'notification section should be visible in the notifications group');
  assert.equal(basicSection.hidden, true,
    'non-notification section should be hidden in the notifications group');

  console.log('notification settings tests passed');
})().catch(e => {
  console.error(e && e.stack || e);
  process.exit(1);
});
