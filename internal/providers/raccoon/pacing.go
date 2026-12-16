package raccoon

import (
	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func (p *Pool) checkinDelayRange() checkinpacing.DelayRange {
	if p == nil || p.store == nil {
		return checkinpacing.DelayRangeFromSettings(nil)
	}
	settings, err := p.store.Load()
	if err != nil {
		return checkinpacing.DelayRangeFromSettings(nil)
	}
	return checkinpacing.DelayRangeFromSettings(settings)
}

func (p *Pool) newCheckinPacer() *checkinpacing.Pacer {
	if p == nil {
		return checkinpacing.NewPacer(checkinpacing.PacerOptions{})
	}
	return checkinpacing.NewPacer(checkinpacing.PacerOptions{
		Float64: p.pacingFloat64,
		IntN:    p.pacingIntN,
		Sleep:   p.pacingSleep,
	})
}

func (p *Provider) checkinJitterMinutes() int {
	if p == nil || p.store == nil {
		return checkinpacing.DefaultJitterMinutes
	}
	settings, err := p.store.Load()
	if err != nil {
		return checkinpacing.DefaultJitterMinutes
	}
	return checkinpacing.JitterMinutesFromSettings(settings)
}
