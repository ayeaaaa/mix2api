package codearts

import (
	"context"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func codeArtsSettings(store *config.Store) map[string]any {
	if store == nil {
		return nil
	}
	data, err := store.Load()
	if err != nil {
		return nil
	}
	return data
}

func delayRangeFromStore(store *config.Store) checkinpacing.DelayRange {
	return checkinpacing.DelayRangeFromSettings(codeArtsSettings(store))
}

func jitterFromStore(store *config.Store) int {
	return checkinpacing.JitterMinutesFromSettings(codeArtsSettings(store))
}

func newCodeArtsPacer(
	sleep func(context.Context, time.Duration) error,
	float64Fn func() float64,
	intNFn func(int) int,
) *checkinpacing.Pacer {
	return checkinpacing.NewPacer(checkinpacing.PacerOptions{
		Float64: float64Fn,
		IntN:    intNFn,
		Sleep:   sleep,
	})
}

func (p *Provider) checkinDelayRange() checkinpacing.DelayRange {
	if p == nil {
		return checkinpacing.DelayRangeFromSettings(nil)
	}
	return delayRangeFromStore(p.store)
}

func (p *Provider) checkinJitterMinutes() int {
	if p == nil {
		return checkinpacing.DefaultJitterMinutes
	}
	return jitterFromStore(p.store)
}

func (p *Provider) newCheckinPacer() *checkinpacing.Pacer {
	if p == nil {
		return newCodeArtsPacer(nil, nil, nil)
	}
	return newCodeArtsPacer(p.pacingSleep, p.pacingFloat64, p.pacingIntN)
}

func (m *TokenManager) checkinDelayRange() checkinpacing.DelayRange {
	if m == nil {
		return checkinpacing.DelayRangeFromSettings(nil)
	}
	return delayRangeFromStore(m.store)
}

func (m *TokenManager) newCheckinPacer() *checkinpacing.Pacer {
	if m == nil {
		return newCodeArtsPacer(nil, nil, nil)
	}
	return newCodeArtsPacer(m.pacingSleep, m.pacingFloat64, m.pacingIntN)
}
