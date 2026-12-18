package app

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/core/scheduler"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
	"github.com/ayeaaaa/mix2api-v2/internal/providers/workbuddy"
)

func newRealtimeCreditWorkBuddyPlatform(t *testing.T) (*Platform, *workbuddy.Provider, string) {
	t.Helper()
	root := t.TempDir()
	accountsDir := filepath.Join(root, "accounts")
	if err := os.MkdirAll(accountsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	uid := "u1"
	payload := map[string]any{
		"uid":          uid,
		"accessToken":  "access-" + uid,
		"refreshToken": "refresh-" + uid,
		"realm":        "intl",
		"platform":     "CLI",
		"source":       "oauth",
		"expiresAt":    time.Now().Add(time.Hour).Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accountsDir, uid+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store := config.New(filepath.Join(accountsDir, "settings.json"))
	provider, err := workbuddy.New("intl", store)
	if err != nil {
		t.Fatalf("workbuddy.New: %v", err)
	}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	usagePaths, err := usage.ResolvePaths(accountsDir, filepath.Join(root, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	if err := usagePaths.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	platform := &Platform{
		Store:         store,
		Registry:      registry,
		Providers:     []providers.Provider{provider},
		UsageRecorder: &usage.Recorder{Store: usage.New(usagePaths)},
	}
	return platform, provider, uid
}

func setWorkBuddyCredits(t *testing.T, provider *workbuddy.Provider, uid string, remain, used float64) {
	t.Helper()
	if err := provider.Pool().SetCredits(uid, &workbuddy.CreditSnapshot{
		Remain: remain, Used: used, Size: remain + used,
	}); err != nil {
		t.Fatalf("SetCredits: %v", err)
	}
}

func lastUsageRow(t *testing.T, platform *Platform) usage.Row {
	t.Helper()
	rows, err := platform.UsageRecorder.Store.ReadRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no usage rows recorded")
	}
	return rows[len(rows)-1]
}

func TestRecordUsageRealtimeCreditDeductWorkBuddy(t *testing.T) {
	platform, provider, uid := newRealtimeCreditWorkBuddyPlatform(t)
	ctx := context.Background()

	setWorkBuddyCredits(t, provider, uid, 10, 2)
	in := usage.RecordInput{
		Model: "m", Realm: "intl", Account: uid, Kind: "chat", Outcome: "completed",
		Usage: map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "credit": 1.25},
	}
	if err := platform.RecordUsage(ctx, in); err != nil {
		t.Fatalf("RecordUsage: %v", err)
	}
	account := provider.Pool().Get(uid)
	if account.Credits.Remain != 8.75 || account.Credits.Used != 3.25 {
		t.Fatalf("credits after realtime deduct = %+v", account.Credits)
	}
	row := lastUsageRow(t, platform)
	if row["credit_applied"] != true || row["credit_source"] != "upstream_response" {
		t.Fatalf("row fields = %+v", row)
	}

	// The same row marked credit_applied is not deducted twice.
	in.CreditApplied = true
	in.CreditSource = "upstream_response"
	if err := platform.RecordUsage(ctx, in); err != nil {
		t.Fatalf("second RecordUsage: %v", err)
	}
	if account.Credits.Remain != 8.75 || account.Credits.Used != 3.25 {
		t.Fatalf("idempotent replay changed credits = %+v", account.Credits)
	}
	in.CreditApplied = false
	in.CreditSource = ""

	// Disabled setting leaves the balance untouched and writes no applied fields.
	if _, err := platform.Store.Merge(map[string]any{"realtime_credit_deduct": false}); err != nil {
		t.Fatal(err)
	}
	setWorkBuddyCredits(t, provider, uid, 10, 2)
	if err := platform.RecordUsage(ctx, in); err != nil {
		t.Fatalf("disabled RecordUsage: %v", err)
	}
	if account.Credits.Remain != 10 || account.Credits.Used != 2 {
		t.Fatalf("disabled setting still deducted = %+v", account.Credits)
	}
	row = lastUsageRow(t, platform)
	if _, ok := row["credit_applied"]; ok {
		t.Fatalf("disabled row has credit_applied = %+v", row)
	}
	if _, ok := row["credit_source"]; ok {
		t.Fatalf("disabled row has credit_source = %+v", row)
	}
	if _, err := platform.Store.Merge(map[string]any{"realtime_credit_deduct": true}); err != nil {
		t.Fatal(err)
	}

	// Error rows, failed outcomes, media kinds, and invalid credits never deduct.
	base := usage.RecordInput{
		Model: "m", Realm: "intl", Account: uid, Kind: "chat", Outcome: "completed",
		Usage: map[string]any{"credit": 1.25},
	}
	cases := []struct {
		name   string
		mutate func(*usage.RecordInput)
	}{
		{"error flag", func(in *usage.RecordInput) { in.Error = true }},
		{"status failure", func(in *usage.RecordInput) { in.Status = 500 }},
		{"failed outcome", func(in *usage.RecordInput) { in.Outcome = "failed" }},
		{"image kind", func(in *usage.RecordInput) { in.Kind = "image" }},
		{"video kind", func(in *usage.RecordInput) { in.Kind = "video" }},
		{"zero credit", func(in *usage.RecordInput) { in.Usage["credit"] = 0.0 }},
		{"negative credit", func(in *usage.RecordInput) { in.Usage["credit"] = -1.0 }},
		{"nan credit", func(in *usage.RecordInput) { in.Usage["credit"] = math.NaN() }},
		{"over cap credit", func(in *usage.RecordInput) { in.Usage["credit"] = 5000.01 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setWorkBuddyCredits(t, provider, uid, 10, 2)
			in := base
			in.Usage = map[string]any{"credit": 1.25}
			tc.mutate(&in)
			// NaN cannot be encoded into a JSON row; the balance check is what
			// matters here.
			_ = platform.RecordUsage(ctx, in)
			if account.Credits.Remain != 10 || account.Credits.Used != 2 {
				t.Fatalf("ineligible row deducted = %+v", account.Credits)
			}
		})
	}

	// Unknown account or unknown cached credits are recorded normally without
	// applied fields.
	setWorkBuddyCredits(t, provider, uid, 10, 2)
	unknown := base
	unknown.Account = "missing"
	if err := platform.RecordUsage(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	row = lastUsageRow(t, platform)
	if _, ok := row["credit_applied"]; ok {
		t.Fatalf("unknown account row has credit_applied = %+v", row)
	}
	if account.Credits.Remain != 10 || account.Credits.Used != 2 {
		t.Fatalf("unknown account deducted = %+v", account.Credits)
	}
}

type creditTestProvider struct {
	realm   string
	uid     string
	balance float64
	calls   int
}

func (p *creditTestProvider) ID() string                                  { return "credit-" + p.realm }
func (p *creditTestProvider) Realm() string                               { return p.realm }
func (p *creditTestProvider) Overview(context.Context, bool) (any, error) { return nil, nil }
func (p *creditTestProvider) Health(context.Context, bool) (providers.Health, error) {
	return providers.Health{"ok": true}, nil
}
func (p *creditTestProvider) Models(context.Context, bool) ([]providers.Model, error) {
	return nil, nil
}
func (p *creditTestProvider) OpenChat(context.Context, providers.ChatRequest) (providers.ChatStream, error) {
	return nil, nil
}
func (p *creditTestProvider) Routes() []providers.Route { return nil }
func (p *creditTestProvider) Jobs() []scheduler.Job     { return nil }
func (p *creditTestProvider) ConsumeAccountCredit(uid string, amount float64) bool {
	if uid != p.uid || p.balance <= 0 {
		return false
	}
	p.calls++
	p.balance -= amount
	if p.balance < 0 {
		p.balance = 0
	}
	return true
}

func TestRecordUsageRealtimeCreditDeductRaccoonRealm(t *testing.T) {
	root := t.TempDir()
	accountsDir := filepath.Join(root, "accounts")
	if err := os.MkdirAll(accountsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := config.New(filepath.Join(accountsDir, "settings.json"))
	provider := &creditTestProvider{realm: "raccoon", uid: "r1", balance: 20}
	registry := providers.NewRegistry()
	if err := registry.Register(provider); err != nil {
		t.Fatal(err)
	}
	usagePaths, err := usage.ResolvePaths(accountsDir, filepath.Join(root, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	if err := usagePaths.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	platform := &Platform{
		Store:         store,
		Registry:      registry,
		Providers:     []providers.Provider{provider},
		UsageRecorder: &usage.Recorder{Store: usage.New(usagePaths)},
	}
	if err := platform.RecordUsage(context.Background(), usage.RecordInput{
		Model: "raccoon-model", Realm: "raccoon", Account: "r1", Kind: "chat", Outcome: "completed",
		Usage: map[string]any{"credit": 3.5},
	}); err != nil {
		t.Fatal(err)
	}
	if provider.balance != 16.5 || provider.calls != 1 {
		t.Fatalf("raccoon credit balance = %v calls=%d, want 16.5/1", provider.balance, provider.calls)
	}
	row := lastUsageRow(t, platform)
	if row["credit_applied"] != true || row["credit_source"] != "upstream_response" {
		t.Fatalf("raccoon row fields = %+v", row)
	}
}

func newRealtimeCreditTestPlatform(t *testing.T, list ...providers.Provider) *Platform {
	t.Helper()
	root := t.TempDir()
	accountsDir := filepath.Join(root, "accounts")
	if err := os.MkdirAll(accountsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := config.New(filepath.Join(accountsDir, "settings.json"))
	registry := providers.NewRegistry()
	for _, provider := range list {
		if err := registry.Register(provider); err != nil {
			t.Fatal(err)
		}
	}
	usagePaths, err := usage.ResolvePaths(accountsDir, filepath.Join(root, "usage"))
	if err != nil {
		t.Fatal(err)
	}
	if err := usagePaths.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	return &Platform{
		Store:         store,
		Registry:      registry,
		Providers:     append([]providers.Provider(nil), list...),
		UsageRecorder: &usage.Recorder{Store: usage.New(usagePaths)},
	}
}

func TestRecordUsageRealtimeCreditDeductCrossExitFallback(t *testing.T) {
	intl := &creditTestProvider{realm: "intl", uid: "intl-1", balance: 10}
	cn := &creditTestProvider{realm: "cn", uid: "cn-1", balance: 20}
	platform := newRealtimeCreditTestPlatform(t, intl, cn)
	// A cross-exit fallback row may keep the original provider realm while the
	// final account belongs to the fallback provider.
	if err := platform.RecordUsage(context.Background(), usage.RecordInput{
		Model: "deepseek-v4.1-flash", Realm: "intl", Account: "cn-1",
		Kind: "chat", Outcome: "completed",
		Usage: map[string]any{"credit": 2.5},
	}); err != nil {
		t.Fatal(err)
	}
	if intl.calls != 0 || intl.balance != 10 {
		t.Fatalf("original realm provider was charged: calls=%d balance=%v", intl.calls, intl.balance)
	}
	if cn.calls != 1 || cn.balance != 17.5 {
		t.Fatalf("fallback provider credit = calls:%d balance:%v, want 1/17.5", cn.calls, cn.balance)
	}
	row := lastUsageRow(t, platform)
	if row["credit_applied"] != true || row["credit_source"] != "upstream_response" {
		t.Fatalf("fallback row fields = %+v", row)
	}
}

func TestRecordUsageRealtimeCreditPrefersRealmConsumer(t *testing.T) {
	intl := &creditTestProvider{realm: "intl", uid: "shared", balance: 10}
	cn := &creditTestProvider{realm: "cn", uid: "shared", balance: 20}
	platform := newRealtimeCreditTestPlatform(t, intl, cn)
	if err := platform.RecordUsage(context.Background(), usage.RecordInput{
		Model: "m", Realm: "intl", Account: "shared", Kind: "chat", Outcome: "completed",
		Usage: map[string]any{"credit": 1.5},
	}); err != nil {
		t.Fatal(err)
	}
	if intl.calls != 1 || intl.balance != 8.5 {
		t.Fatalf("realm provider = calls:%d balance:%v, want 1/8.5", intl.calls, intl.balance)
	}
	if cn.calls != 0 || cn.balance != 20 {
		t.Fatalf("second consumer was charged: calls=%d balance=%v", cn.calls, cn.balance)
	}
}
