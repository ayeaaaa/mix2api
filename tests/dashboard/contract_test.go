package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/web"
)

// TestDashboardContract pins the Gate E surface: the embedded asset matches
// the documented v1.6.5 provenance plus the total-quota, daily-active and branding deltas, the
// static aliases are public and non-CORS, the API route inventory is complete,
// and the management gate fails closed.
func TestDashboardContract(t *testing.T) {
	body := web.DashboardHTML()
	if got := web.BodyHash(body); got != web.DashboardSHA256 {
		t.Fatalf("embedded dashboard SHA-256 = %s, want %s", got, web.DashboardSHA256)
	}
	html := string(body)
	for _, marker := range []string{
		"<!doctype html>",
		`<html lang="zh-CN" data-ui-language="__WB_UI_LANGUAGE__">`,
		"mix2api 控制台",
		"const PANEL_STORE = 'wb-proxy-panel-token'",
		"async function getJSON(url, opts)",
		"async function postJSON(url, body)",
		"tabIntlTotal",
		"tabCnTotal",
		"tabIntlExpiringLine",
		"tabCnExpiringLine",
		"analyticsScopeSeg",
		"intlSize",
		"cnSize",
		"sectionProviderSchedules",
		"scheduleCardWorkbuddy",
		"scheduleCardCodearts",
		"scheduleCardRaccoon",
		"scheduleCardDoubao",
		"scheduleCardCheckinPacing",
		"setCheckinDelayMin",
		"setCheckinDelayMax",
		"setCheckinJitterMinutes",
		"saveCheckinPacing",
		"raccoonDailyActive",
		"raccoonDailyCell",
		"/raccoon/accounts/daily-active",
		"siteFavicon",
		"setSiteTitle",
		"setSiteIconFile",
		"applyBranding",
		"tabDoubao",
		"doubaoAccountsSection",
		"setDoubaoState",
		"/doubao/overview",
		"sectionNotifications",
		"setNotifyTestAll",
		"loadNotificationSettings",
		"saveNotificationSettings",
		"testNotificationChannel",
		"resetNotificationSettings",
		"用量明细保留策略",
		"setUsageRecentMaxRows",
		"setUsageRetentionDays",
		"setUsageRetentionMaxRows",
		"saveUsageRetention",
		"pruneUsageNow",
		"recentLimitHint",
		"setRealtimeCreditDeduct",
		"saveRealtimeCreditDeduct",
		"btnPageIntlCheckin",
		"doIntlCheckin",
		"saveIntlCheckin",
		"applyIntlCheckin",
		"cardIntlTodayCheckin",
		"intlTodayCheckinState",
		"setBodyTimeout",
		"setBodyTimeoutState",
		"body_timeout_by_effort",
		"body_timeout_by_model_effort",
		"saveBodyTimeout",
		"parseBodyTimeoutLines",
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("embedded dashboard is missing marker %q", marker)
		}
	}

	// Provider schedule switches belong to the Automation page, not the
	// provider connection cards in Settings.
	tasksStart := strings.Index(html, `id="pageTasks"`)
	tasksEnd := strings.Index(html[tasksStart:], "</div><!-- /pageTasks -->")
	if tasksStart < 0 || tasksEnd < 0 {
		t.Fatal("dashboard task page boundary is missing")
	}
	tasksEnd += tasksStart
	for _, id := range []string{
		"setDailyActivity",
		"setIntlCheckin",
		"setIntlCheckinState",
		"setCodeartsAutoCheckin",
		"raccoonDailyActive",
		"setDoubaoCheckinEnabled",
		"setDoubaoCheckinTime",
	} {
		index := strings.Index(html, `id="`+id+`"`)
		if index < tasksStart || index > tasksEnd {
			t.Fatalf("schedule switch %q is outside the Automation page", id)
		}
	}
	if len(dashboardRoutes()) == 0 {
		t.Fatal("dashboard route inventory is empty")
	}

	// The runner and the selected suites are test-only artifacts. Production
	// builds never import or execute Node.
	root := repositoryRoot(t)
	for _, path := range []string{
		filepath.Join(root, "tests", "dashboard", "node", "run.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_dashboard_source.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_dom_stub.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_dashboard_sandbox.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_page_nav.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_panel_gate_first_paint.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_accounts_realm_switch.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_account_reserve_override.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_doubao_provider.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_raccoon_settings.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_key_model_catalog.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_expiring_credits.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_realtime_credit_deduct.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_analytics_realm_scope.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_settings_load.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_notifications.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_site_icon.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_daily_chat_pending.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_intl_checkin.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_buddy_checkin_status.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_settings_update_ui.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_update_rollback_ui.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_codearts_intl_panel.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_codearts_oauth_lifecycle.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_codearts_intl_settings.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_model_reasoning_controls.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_checkin_pacing.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_usage_retention_ui.js"),
		filepath.Join(root, "tests", "dashboard", "node", "_test_body_timeout_ui.js"),
		filepath.Join(root, "tests", "oracle", "dashboard.md"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("contract artifact missing: %v", err)
		}
	}
}

// TestDashboardNotificationRoutesGated pins the new notification panel
// surface before the dashboard UI consumes it: every /notifications route is
// panel-gated and fails closed with the standard v1 error envelope.
func TestDashboardNotificationRoutesGated(t *testing.T) {
	fixture := newDashboardFixture(t)
	paths := []string{
		"/notifications/settings",
		"/notifications/save",
		"/notifications/test",
		"/notifications/status",
	}
	for _, path := range paths {
		reply := fixture.do(http.MethodPatch, path, "", "")
		assertAuthError(t, reply, http.MethodPatch+" "+path)
	}

	// Authenticated method-mismatch probes separate "route exists" (405) from
	// the panel subtree's unknown-path 404 without executing handlers.
	token := fixture.login("admin")
	for _, path := range paths {
		reply := fixture.do(http.MethodPatch, path, "", token)
		if reply.Status != http.StatusMethodNotAllowed {
			t.Fatalf("PATCH %s = %d body=%s", path, reply.Status, reply.RawText)
		}
	}
	unknown := fixture.get("/notifications/unknown", token)
	if unknown.Status != http.StatusNotFound {
		t.Fatalf("unknown notification path = %d body=%s", unknown.Status, unknown.RawText)
	}
}

func TestDashboardStaticContract(t *testing.T) {
	fixture := newDashboardFixture(t)
	for _, path := range []string{"/", "/dashboard.html", "/dashboard", "/ui", "/classic", "/classic/"} {
		reply := fixture.get(path, "")
		if reply.Status != http.StatusOK {
			t.Fatalf("%s status = %d", path, reply.Status)
		}
		if got := web.BodyHash(reply.Body); got != web.DashboardSHA256 {
			t.Fatalf("%s body hash = %s", path, got)
		}
		if reply.Header.Get("Content-Type") != "text/html; charset=utf-8" {
			t.Fatalf("%s content-type = %q", path, reply.Header.Get("Content-Type"))
		}
		if reply.Header.Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s cache-control = %q", path, reply.Header.Get("Cache-Control"))
		}
		if reply.Header.Get("ETag") == "" {
			t.Fatalf("%s missing ETag", path)
		}
		if reply.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s is CORS-readable: %q", path, reply.Header.Get("Access-Control-Allow-Origin"))
		}
		if reply.Header.Get("Server") != "mix2api/"+dashboardVersion {
			t.Fatalf("%s Server = %q", path, reply.Header.Get("Server"))
		}
	}

	conditional := fixture.do(http.MethodGet, "/dashboard.html", "", "", map[string]string{
		"If-None-Match": web.DashboardETag(),
	})
	if conditional.Status != http.StatusNotModified || len(conditional.Body) != 0 {
		t.Fatalf("conditional GET = %d body=%d", conditional.Status, len(conditional.Body))
	}

	method := fixture.do(http.MethodPost, "/dashboard.html", "{}", "")
	if method.Status != http.StatusMethodNotAllowed {
		t.Fatalf("POST dashboard = %d", method.Status)
	}
	if method.Header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST dashboard Allow = %q", method.Header.Get("Allow"))
	}

	for _, icon := range []struct {
		path        string
		contentType string
	}{
		{"/favicon.ico", "image/x-icon"},
		{"/favicon.svg", "image/svg+xml"},
	} {
		favicon := fixture.get(icon.path, "")
		if favicon.Status != http.StatusOK {
			t.Fatalf("%s = %d", icon.path, favicon.Status)
		}
		if got := favicon.Header.Get("Content-Type"); got != icon.contentType {
			t.Fatalf("%s content-type = %q", icon.path, got)
		}
		if got := favicon.Header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s cache-control = %q", icon.path, got)
		}
	}
}

func TestDashboardAuthContract(t *testing.T) {
	fixture := newDashboardFixture(t)

	// Management routes fail closed with a structured v1 envelope.
	for _, target := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/settings"},
		{http.MethodGet, "/accounts?realm=all"},
		{http.MethodGet, "/usage"},
		{http.MethodGet, "/raccoon/overview"},
		{http.MethodPost, "/pricing/refresh"},
		{http.MethodPost, "/shutdown"},
		{http.MethodGet, "/v1/models"},
	} {
		reply := fixture.do(target.method, target.path, "", "")
		assertAuthError(t, reply, target.method+" "+target.path)
	}

	// The first-paint status and health checks stay reachable; neither contains
	// a credential or session token.
	status := fixture.get("/panel/status", "")
	if status.Status != http.StatusOK {
		t.Fatalf("status = %d", status.Status)
	}
	if strings.Contains(status.RawText, "MIX2API_API_KEY") || strings.Contains(status.RawText, "Bearer ") {
		t.Fatalf("status contains credential material: %s", status.RawText)
	}
	health := fixture.get("/health", "")
	if health.Status != http.StatusOK || health.JSON["ok"] != true {
		t.Fatalf("health = %d %#v", health.Status, health.JSON)
	}

	token := fixture.login("admin")
	settings := fixture.get("/settings", token)
	if settings.Status != http.StatusOK {
		t.Fatalf("authenticated settings = %d", settings.Status)
	}
	if strings.Contains(settings.RawText, token) {
		t.Fatalf("settings leaked the session token")
	}
}
