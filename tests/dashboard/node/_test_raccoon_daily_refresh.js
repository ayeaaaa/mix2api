/* Raccoon 每日活跃的 Web 触发契约。
 *
 * 上游在 Web 端设置请求后异步记 daily_grant；面板不再发“hi”对话，也不消耗
 * 积分。这里钉住按钮/文案和每日活跃单元格的四种状态。
 */
'use strict';
const assert = require('assert');
const {dashboardHtml, dashboardScript} = require('./_dashboard_source.js');
const {loadDashboard} = require('./_dashboard_sandbox.js');

const html = dashboardHtml();
const script = dashboardScript();
const page = loadDashboard();

assert.ok(html.includes('每日积分探测（Web）'), '设置页应说明 Web 探测');
assert.ok(html.includes('探测每日积分</button>'), '账号行应提供探测每日积分按钮');
assert.ok(!script.includes('发一次最小对话触发当日活跃'),
  '每日积分仍保留发对话的旧文案');
assert.ok(script.includes('每日积分探测完成'), '手动探测应有独立完成文案');
assert.ok(script.includes("one.status === 'already'"), '手动探测结果应识别已领取状态');

const today = (() => {
  const d = new Date();
  return d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' +
    String(d.getDate()).padStart(2, '0');
})();

const granted = page.raccoonDailyCell({
  daily_active: {date: today, ok: true, granted: true, points: 300, refreshed: false, attempts: 1},
});
assert.ok(granted.includes('已到账 300'), granted);

const claimed = page.raccoonDailyCell({
  daily_active: {date: today, ok: true, granted: false, status: 'already', points: 0, attempts: 1},
});
assert.ok(claimed.includes('已领取'), claimed);

const claimable = page.raccoonDailyCell({
  daily_active: {date: today, ok: false, granted: false, status: 'claimable', points: 0, attempts: 1},
});
assert.ok(claimable.includes('待领取'), claimable);

const pending = page.raccoonDailyCell({
  daily_active: {date: today, ok: false, granted: false, status: 'pending', points: 0, refreshed: false, attempts: 1},
});
assert.ok(pending.includes('未到账') && pending.includes('已探测 1 次'), pending);

const idle = page.raccoonDailyCell({daily_active: {}});
assert.ok(idle.includes('今日未触发'), idle);

console.log('raccoon daily probe assertions passed');
