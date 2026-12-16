package workbuddy

import (
	"context"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func (p *Provider) checkinDelayRange() checkinpacing.DelayRange {
	if p == nil {
		return checkinpacing.DelayRange{Min: checkinpacing.DefaultDelayMin, Max: checkinpacing.DefaultDelayMax}
	}
	return checkinpacing.DelayRangeFromSettings(p.settingsSnapshot())
}

func (p *Provider) checkinJitterMinutes() int {
	if p == nil {
		return checkinpacing.DefaultJitterMinutes
	}
	return checkinpacing.JitterMinutesFromSettings(p.settingsSnapshot())
}

func (p *Provider) newCheckinPacer() *checkinpacing.Pacer {
	opts := checkinpacing.PacerOptions{}
	if p != nil {
		opts.Float64 = p.tasksRandFloat
		opts.IntN = p.tasksRandInt
		switch {
		case p.tasksSleepContext != nil:
			opts.Sleep = p.tasksSleepContext
		case p.tasksSleep != nil:
			sleep := p.tasksSleep
			opts.Sleep = func(ctx context.Context, delay time.Duration) error {
				sleep(delay)
				if ctx == nil {
					return nil
				}
				return ctx.Err()
			}
		}
	}
	return checkinpacing.NewPacer(opts)
}
