#!/usr/bin/env node
/* Run the selected dashboard JS suites against the embedded HTML.
 *
 * The Go harness invokes this file after writing the embedded asset to a
 * temporary path (DASHBOARD_HTML). Each suite runs in its own process because
 * several of them install a global DOM stub and mutate module-level state.
 *
 * Usage: DASHBOARD_HTML=/tmp/dashboard.html node tests/dashboard/node/run.js
 */
'use strict';

const {spawnSync} = require('node:child_process');
const path = require('node:path');

const SUITES = [
  '_test_affinity_settings.js',
  '_test_proxy_slots.js',
  '_test_page_nav.js',
  '_test_panel_gate_first_paint.js',
  '_test_accounts_realm_switch.js',
  '_test_account_reserve_override.js',
  '_test_doubao_provider.js',
  '_test_raccoon_daily_refresh.js',
  '_test_raccoon_settings.js',
  '_test_codearts_oauth_ui.js',
  '_test_codearts_oauth_lifecycle.js',
  '_test_codearts_intl_panel.js',
  '_test_codearts_intl_settings.js',
  '_test_key_model_catalog.js',
  '_test_expiring_credits.js',
  '_test_realtime_credit_deduct.js',
  '_test_analytics_realm_scope.js',
  '_test_analytics_matrix_models.js',
  '_test_settings_load.js',
  '_test_notifications.js',
  '_test_site_icon.js',
  '_test_daily_chat_pending.js',
  '_test_intl_checkin.js',
  '_test_buddy_checkin_status.js',
  '_test_settings_update_ui.js',
  '_test_update_rollback_ui.js',
  '_test_model_reasoning_controls.js',
  '_test_checkin_pacing.js',
  '_test_usage_retention_ui.js',
  '_test_body_timeout_ui.js',
];

if (!process.env.DASHBOARD_HTML) {
  console.error('DASHBOARD_HTML is required');
  process.exit(2);
}

let failed = 0;
for (const suite of SUITES) {
  const result = spawnSync(process.execPath, [path.join(__dirname, suite)], {
    stdio: 'inherit',
    env: process.env,
  });
  if (result.error) {
    console.error(suite + ': ' + result.error.message);
    failed += 1;
  } else if (result.status !== 0) {
    failed += 1;
  }
}

if (failed) {
  console.error('dashboard JS suites failed: ' + failed + '/' + SUITES.length);
  process.exit(1);
}
console.log('dashboard JS suites passed: ' + SUITES.length + '/' + SUITES.length);
