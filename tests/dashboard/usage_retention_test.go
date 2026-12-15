package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestDashboardUsageRetentionRoutes drives the UI-facing usage retention
// contract through the composed server: settings save updates the recent cap
// and retention rules, /usage/retention reports them, /usage/recent clamps the
// page size, and /usage/prune records a last_prune result.
func TestDashboardUsageRetentionRoutes(t *testing.T) {
	fixture := newDashboardFixture(t)
	token := fixture.login("admin")

	saved := fixture.post("/settings/save", `{"usage":{"recent_max_rows":50,"retention_days":7,"retention_max_rows":100}}`, token)
	if saved.Status != http.StatusOK {
		t.Fatalf("settings save = %d body=%s", saved.Status, saved.RawText)
	}
	usage, _ := saved.JSON["usage"].(map[string]any)
	if usage == nil ||
		usage["recent_max_rows"].(json.Number).String() != "50" ||
		usage["retention_days"].(json.Number).String() != "7" ||
		usage["retention_max_rows"].(json.Number).String() != "100" {
		t.Fatalf("saved usage settings = %#v", saved.JSON["usage"])
	}

	status := fixture.get("/usage/retention", token)
	if status.Status != http.StatusOK {
		t.Fatalf("retention status = %d body=%s", status.Status, status.RawText)
	}
	if status.JSON["recent_max_rows"].(json.Number).String() != "50" ||
		status.JSON["retention_days"].(json.Number).String() != "7" ||
		status.JSON["retention_max_rows"].(json.Number).String() != "100" {
		t.Fatalf("retention status body = %#v", status.JSON)
	}
	if _, ok := status.JSON["last_prune"]; !ok {
		t.Fatalf("retention status missing last_prune: %#v", status.JSON)
	}

	recent := fixture.get("/usage/recent?limit=100&page=1", token)
	if recent.Status != http.StatusOK {
		t.Fatalf("recent = %d body=%s", recent.Status, recent.RawText)
	}
	if recent.JSON["limit"].(json.Number).String() != "50" ||
		recent.JSON["recent_max_rows"].(json.Number).String() != "50" {
		t.Fatalf("recent metadata = %#v", recent.JSON)
	}

	pruned := fixture.post("/usage/prune", "", token)
	if pruned.Status != http.StatusOK {
		t.Fatalf("prune = %d body=%s", pruned.Status, pruned.RawText)
	}
	if _, ok := pruned.JSON["skipped"].(bool); !ok {
		t.Fatalf("prune body missing skipped: %#v", pruned.JSON)
	}
	after := fixture.get("/usage/retention", token)
	if after.Status != http.StatusOK {
		t.Fatalf("retention after prune = %d body=%s", after.Status, after.RawText)
	}
	if last, _ := after.JSON["last_prune"].(map[string]any); last == nil {
		t.Fatalf("last_prune not recorded after prune: %#v", after.JSON)
	}
}
