package raccoon

import (
	"context"
	"math"
	"math/rand"
	"time"
)

const (
	// Rate retry backoff mirrors upstream v2.5.2 _rate_retry_backoff:
	// 250ms doubling to 2s with +/-20% jitter before switching on 429.
	rateRetryBackoffBase = 250 * time.Millisecond
	rateRetryBackoffMax  = 2 * time.Second
)

// weightedRequestDensity is upstream v2.5.2's credit-weighted 1-minute RPM
// key: higher remaining credits lower the effective request density, bounded
// to a 0.5x..2.0x credit factor around the pool average.
func weightedRequestDensity(rpm int, credit float64, creditKnown bool, avgCredit float64) float64 {
	factor := 1.0
	if creditKnown && credit > 0 && avgCredit > 0 {
		factor = credit / avgCredit
		if factor < 0.5 {
			factor = 0.5
		} else if factor > 2.0 {
			factor = 2.0
		}
	}
	return math.Round((float64(rpm)+1.0)/factor*10000) / 10000
}

// softCooldownCap returns the effective repeated-429 account backoff ceiling,
// never below the base soft cooldown.
func softCooldownCap(cfg Config) time.Duration {
	seconds := cfg.effectiveSoftCooldownMaxSeconds()
	if seconds <= 0 {
		return softCooldown
	}
	cap := time.Duration(seconds * float64(time.Second))
	if cap < softCooldown {
		return softCooldown
	}
	return cap
}

func clampUnit(value float64) float64 {
	if math.IsNaN(value) || value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func (p *Pool) rateJitter() float64 {
	if p != nil {
		if p.rateJitterFloat64 != nil {
			return clampUnit(p.rateJitterFloat64())
		}
		if p.pacingFloat64 != nil {
			return clampUnit(p.pacingFloat64())
		}
	}
	return rand.Float64()
}

func (p *Pool) rateRetryRandom() float64 {
	if p != nil {
		if p.rateRetryFloat64 != nil {
			return clampUnit(p.rateRetryFloat64())
		}
		if p.pacingFloat64 != nil {
			return clampUnit(p.pacingFloat64())
		}
	}
	return rand.Float64()
}

// rateRetryBackoff sleeps a short randomized delay before switching accounts
// on 429. attempt starts at 1.
func (p *Pool) rateRetryBackoff(ctx context.Context, attempt int) (time.Duration, error) {
	if attempt < 1 {
		attempt = 1
	}
	exponent := attempt - 1
	if exponent > 3 {
		exponent = 3
	}
	base := rateRetryBackoffBase * time.Duration(1<<uint(exponent))
	if base > rateRetryBackoffMax {
		base = rateRetryBackoffMax
	}
	delay := time.Duration(float64(base) * (0.8 + 0.4*p.rateRetryRandom()))
	if delay <= 0 {
		return 0, nil
	}
	sleep := sleepContext
	if p != nil {
		if p.rateRetrySleep != nil {
			sleep = p.rateRetrySleep
		} else if p.pacingSleep != nil {
			sleep = p.pacingSleep
		}
	}
	return delay, sleep(ctx, delay)
}
