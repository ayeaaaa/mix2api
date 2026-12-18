package api

import (
	"io"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

type hookTestStream struct {
	snapshot providers.UsageSnapshot
}

func (s *hookTestStream) Next() ([]byte, error) { return nil, io.EOF }
func (s *hookTestStream) Close() error          { return nil }
func (s *hookTestStream) UsageSnapshot() providers.UsageSnapshot {
	return s.snapshot
}

type bareTestStream struct{}

func (bareTestStream) Next() ([]byte, error) { return nil, io.EOF }
func (bareTestStream) Close() error          { return nil }

func TestProviderUsageSnapshots(t *testing.T) {
	bare := newUsageTracker(withAttribution(bareTestStream{}, "codearts"), time.Now())
	snapshot := bare.Snapshot()
	if snapshot.Account != "" {
		t.Fatalf("provider without a hook fabricated an account: %+v", snapshot)
	}
	if snapshot.Realm != "codearts" {
		t.Fatalf("provider realm = %q", snapshot.Realm)
	}

	reported := newUsageTracker(withAttribution(&hookTestStream{snapshot: providers.UsageSnapshot{
		Account: "uid-1", Model: "m1", TotalTokens: 9, Credit: 1.25, CreditKnown: true,
	}}, "intl"), time.Now())
	snapshot = reported.Snapshot()
	if snapshot.Account != "uid-1" || snapshot.Realm != "intl" || snapshot.TotalTokens != 9 {
		t.Fatalf("reported snapshot = %+v", snapshot)
	}
	if !snapshot.CreditKnown || snapshot.Credit != 1.25 {
		t.Fatalf("reported credit = %+v", snapshot)
	}
}

func TestApplyTrackerPropagatesAutoRetry(t *testing.T) {
	retried := newUsageTracker(&hookTestStream{snapshot: providers.UsageSnapshot{
		Account: "uid-final", AutoRetry: true,
	}}, time.Now())
	observation := ProtocolObservation{Model: "m"}
	applyTracker(&observation, retried)
	if !observation.AutoRetry || observation.Account != "uid-final" {
		t.Fatalf("observation = %+v, want auto_retry and final account", observation)
	}

	normal := newUsageTracker(&hookTestStream{snapshot: providers.UsageSnapshot{
		Account: "uid-normal",
	}}, time.Now())
	observation = ProtocolObservation{Model: "m"}
	applyTracker(&observation, normal)
	if observation.AutoRetry {
		t.Fatalf("non-retried observation marked auto_retry: %+v", observation)
	}
}

// TestApplyTrackerKeepsCanonicalRequestedModel pins that a provider-reported
// alias replaces only the billed Model, never the protocol's canonical
// RequestedModel (which may differ from both the request model and the alias).
func TestApplyTrackerKeepsCanonicalRequestedModel(t *testing.T) {
	stream := newUsageTracker(&hookTestStream{snapshot: providers.UsageSnapshot{
		Model: "upstream-alias",
	}}, time.Now())
	observation := ProtocolObservation{Model: "shared", RequestedModel: "cn/shared"}

	applyTracker(&observation, stream)

	if observation.Model != "upstream-alias" {
		t.Fatalf("Model = %q, want upstream-alias", observation.Model)
	}
	if observation.RequestedModel != "cn/shared" {
		t.Fatalf("RequestedModel = %q, want cn/shared", observation.RequestedModel)
	}
}

// TestApplyTrackerFillsRequestedModelWhenEmpty preserves the older behavior for
// observations that carry no requested ID: the pre-alias model is used.
func TestApplyTrackerFillsRequestedModelWhenEmpty(t *testing.T) {
	stream := newUsageTracker(&hookTestStream{snapshot: providers.UsageSnapshot{
		Model: "upstream-alias",
	}}, time.Now())
	observation := ProtocolObservation{Model: "shared"}

	applyTracker(&observation, stream)

	if observation.Model != "upstream-alias" {
		t.Fatalf("Model = %q, want upstream-alias", observation.Model)
	}
	if observation.RequestedModel != "shared" {
		t.Fatalf("RequestedModel = %q, want shared", observation.RequestedModel)
	}
}

func TestApplyTrackerFinalRealmOverridesFallbackOrigin(t *testing.T) {
	stream := newUsageTracker(withAttribution(&hookTestStream{snapshot: providers.UsageSnapshot{
		Realm: "cn", Account: "cn-a",
	}}, "intl"), time.Now())
	observation := ProtocolObservation{Model: "m", Realm: "intl"}
	applyTracker(&observation, stream)
	if observation.Realm != "cn" || observation.Account != "cn-a" {
		t.Fatalf("observation = realm:%q account:%q, want cn/cn-a", observation.Realm, observation.Account)
	}
}
