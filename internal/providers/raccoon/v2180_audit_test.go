package raccoon

import "testing"

func TestDailyPointClaimRequiresStrictBooleanEnabled(t *testing.T) {
	payload := map[string]any{"data": map[string]any{
		"daily_point_claim": map[string]any{"enabled": "true", "status": "claimable"},
	}}
	if claim := dailyActiveClaim(payload); claim != nil {
		t.Fatalf("non-boolean enabled was accepted: %#v", claim)
	}
	payload["data"].(map[string]any)["daily_point_claim"] = map[string]any{
		"enabled": true, "status": "claimable",
	}
	if claim := dailyActiveClaim(payload); claim == nil || claim["status"] != "claimable" {
		t.Fatalf("boolean enabled claim = %#v", claim)
	}
}
