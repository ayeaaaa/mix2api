// Package checkinpacing owns the shared check-in smoothing settings and the
// shuffle/sample/sleep helpers used by settings and every provider.
package checkinpacing

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	SettingKeyDelayMin      = "checkin_delay_min"
	SettingKeyDelayMax      = "checkin_delay_max"
	SettingKeyJitterMinutes = "checkin_jitter_minutes"

	DefaultDelayMin      = 3.0
	DefaultDelayMax      = 8.0
	MaxDelayMin          = 300.0
	MaxDelayMax          = 600.0
	DefaultJitterMinutes = 0
	MaxJitterMinutes     = 59
)

// DelayRange is the sampled inter-account delay window in seconds. A zero Max
// disables delays entirely.
type DelayRange struct {
	Min float64
	Max float64
}

// ParseDelay parses one stored/patch delay value and rounds it to 2 decimals.
// Booleans, nil, non-finite values, negatives, and values above cap are invalid.
func ParseDelay(value any, cap float64) (float64, bool) {
	if value == nil {
		return 0, false
	}
	var number float64
	switch typed := value.(type) {
	case bool:
		return 0, false
	case float64:
		number = typed
	case float32:
		number = float64(typed)
	case int:
		number = float64(typed)
	case int8:
		number = float64(typed)
	case int16:
		number = float64(typed)
	case int32:
		number = float64(typed)
	case int64:
		number = float64(typed)
	case uint:
		number = float64(typed)
	case uint8:
		number = float64(typed)
	case uint16:
		number = float64(typed)
	case uint32:
		number = float64(typed)
	case uint64:
		number = float64(typed)
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || number > cap {
		return 0, false
	}
	return round2(number), true
}

func round2(value float64) float64 {
	return math.Round(value*100) / 100
}

// DelayRangeFromSettings mirrors v1's lenient reader: invalid stored values
// fall back to defaults, a raised minimum raises a missing/smaller maximum, and
// min is never greater than max.
func DelayRangeFromSettings(data map[string]any) DelayRange {
	lo, ok := ParseDelay(data[SettingKeyDelayMin], MaxDelayMin)
	if !ok {
		lo = DefaultDelayMin
	}
	hi, ok := ParseDelay(data[SettingKeyDelayMax], MaxDelayMax)
	if !ok {
		hi = math.Max(DefaultDelayMax, lo)
	}
	if hi < lo {
		hi = lo
	}
	return DelayRange{Min: lo, Max: hi}
}

// ValidateDelayMin validates a panel patch value for checkin_delay_min.
func ValidateDelayMin(value any) (float64, error) {
	number, ok := ParseDelay(value, MaxDelayMin)
	if !ok {
		return 0, fmt.Errorf("%s must be a number between 0 and %g", SettingKeyDelayMin, MaxDelayMin)
	}
	return number, nil
}

// ValidateDelayMax validates a panel patch value for checkin_delay_max.
func ValidateDelayMax(value any) (float64, error) {
	number, ok := ParseDelay(value, MaxDelayMax)
	if !ok {
		return 0, fmt.Errorf("%s must be a number between 0 and %g", SettingKeyDelayMax, MaxDelayMax)
	}
	return number, nil
}

// ValidateDelayRange enforces min <= max.
func ValidateDelayRange(r DelayRange) error {
	if r.Max < r.Min {
		return fmt.Errorf("%s must be >= %s", SettingKeyDelayMax, SettingKeyDelayMin)
	}
	return nil
}

// ParseJitter mirrors v1's lenient stored-value reader for
// checkin_jitter_minutes: only a whole integer in 0..59 is accepted.
func ParseJitter(value any) (int, bool) {
	if value == nil {
		return 0, false
	}
	var number int
	switch typed := value.(type) {
	case bool:
		return 0, false
	case int:
		number = typed
	case int8:
		number = int(typed)
	case int16:
		number = int(typed)
	case int32:
		number = int(typed)
	case int64:
		number = int(typed)
	case uint:
		if uint64(typed) > uint64(^uint(0)>>1) {
			return 0, false
		}
		number = int(typed)
	case uint8:
		number = int(typed)
	case uint16:
		number = int(typed)
	case uint32:
		number = int(typed)
	case uint64:
		if typed > uint64(^uint(0)>>1) {
			return 0, false
		}
		number = int(typed)
	case float32:
		if float64(typed) != math.Trunc(float64(typed)) {
			return 0, false
		}
		number = int(typed)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed != math.Trunc(typed) {
			return 0, false
		}
		number = int(typed)
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, false
		}
		number = int(parsed)
	case string:
		text := strings.TrimSpace(typed)
		parsed, err := strconv.Atoi(text)
		if err != nil || strconv.Itoa(parsed) != text {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}
	if number < 0 || number > MaxJitterMinutes {
		return 0, false
	}
	return number, true
}

// JitterMinutesFromSettings returns the stored whole-minute jitter window.
func JitterMinutesFromSettings(data map[string]any) int {
	value, ok := ParseJitter(data[SettingKeyJitterMinutes])
	if !ok {
		return DefaultJitterMinutes
	}
	return value
}

// ValidateJitterMinutes validates a panel patch value for
// checkin_jitter_minutes.
func ValidateJitterMinutes(value any) (int, error) {
	minutes, ok := ParseJitter(value)
	if !ok {
		return 0, fmt.Errorf("%s must be an integer between 0 and %d", SettingKeyJitterMinutes, MaxJitterMinutes)
	}
	return minutes, nil
}

// Sleep waits for delay or returns ctx.Err() when the context is canceled first.
func Sleep(ctx context.Context, delay time.Duration) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PacerOptions lets tests replace randomness and sleeping. Nil fields use a
// concurrency-safe default.
type PacerOptions struct {
	Seed    int64
	Float64 func() float64
	IntN    func(int) int
	Sleep   func(context.Context, time.Duration) error
}

// Pacer samples delays and shuffles slices. It is safe for concurrent use.
type Pacer struct {
	mu      sync.Mutex
	rng     *rand.Rand
	float64 func() float64
	intN    func(int) int
	sleep   func(context.Context, time.Duration) error
}

// NewPacer builds a pacer from optional test seams.
func NewPacer(opts PacerOptions) *Pacer {
	p := &Pacer{float64: opts.Float64, intN: opts.IntN, sleep: opts.Sleep}
	if p.float64 == nil || p.intN == nil {
		seed := opts.Seed
		if seed == 0 {
			seed = time.Now().UnixNano()
		}
		p.rng = rand.New(rand.NewSource(seed))
		if p.float64 == nil {
			p.float64 = p.rng.Float64
		}
		if p.intN == nil {
			p.intN = p.rng.Intn
		}
	}
	if p.sleep == nil {
		p.sleep = Sleep
	}
	return p
}

// Shuffle applies Fisher-Yates using swap.
func (p *Pacer) Shuffle(n int, swap func(i, j int)) {
	if p == nil || n < 2 || swap == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := n - 1; i > 0; i-- {
		j := p.intN(i + 1)
		if j < 0 || j > i {
			j = 0
		}
		swap(i, j)
	}
}

// Sample returns a duration inside r. A zero maximum means no delay.
func (p *Pacer) Sample(r DelayRange) time.Duration {
	if r.Max <= 0 {
		return 0
	}
	if r.Max <= r.Min {
		return secondsToDuration(r.Min)
	}
	fraction := 0.0
	if p != nil && p.float64 != nil {
		p.mu.Lock()
		fraction = p.float64()
		p.mu.Unlock()
	}
	if math.IsNaN(fraction) || fraction < 0 {
		fraction = 0
	}
	if fraction > 1 {
		fraction = 1
	}
	return secondsToDuration(r.Min + (r.Max-r.Min)*fraction)
}

func secondsToDuration(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds * float64(time.Second))
}

// Pause samples r and sleeps, aborting when ctx is canceled.
func (p *Pacer) Pause(ctx context.Context, r DelayRange) error {
	if ctx == nil {
		ctx = context.Background()
	}
	delay := p.Sample(r)
	if delay <= 0 {
		return ctx.Err()
	}
	sleep := Sleep
	if p != nil && p.sleep != nil {
		sleep = p.sleep
	}
	return sleep(ctx, delay)
}

// JitterCache caches one deterministic minute per local date+hour. The cache
// is cleared when the configured jitter window changes or the local day moves.
type JitterCache struct {
	mu         sync.Mutex
	lastJitter int
	day        string
	entries    map[string]int
}

// Minute returns a deterministic minute in 0..jitterMinutes for now's local
// date+hour. Jitter 0 (or any non-positive value) returns 0 immediately.
func (c *JitterCache) Minute(now time.Time, jitterMinutes int) int {
	if jitterMinutes <= 0 {
		if c != nil {
			c.mu.Lock()
			if c.lastJitter != 0 || len(c.entries) != 0 {
				c.entries = nil
				c.day = ""
			}
			c.lastJitter = 0
			c.mu.Unlock()
		}
		return 0
	}
	if jitterMinutes > MaxJitterMinutes {
		jitterMinutes = MaxJitterMinutes
	}
	if c == nil {
		return deterministicMinute(now, jitterMinutes)
	}
	local := now.In(time.Local)
	day := local.Format("2006-01-02")
	hour := local.Hour()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastJitter != jitterMinutes {
		c.entries = make(map[string]int)
		c.day = ""
		c.lastJitter = jitterMinutes
	}
	if c.day != day {
		c.entries = make(map[string]int)
		c.day = day
	}
	if c.entries == nil {
		c.entries = make(map[string]int)
	}
	key := fmt.Sprintf("%02d", hour)
	if minute, ok := c.entries[key]; ok {
		return minute
	}
	minute := deterministicMinute(now, jitterMinutes)
	c.entries[key] = minute
	return minute
}

// Clear discards every cached minute.
func (c *JitterCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = nil
	c.day = ""
	c.lastJitter = 0
	c.mu.Unlock()
}

func deterministicMinute(now time.Time, jitterMinutes int) int {
	if jitterMinutes <= 0 {
		return 0
	}
	if jitterMinutes > MaxJitterMinutes {
		jitterMinutes = MaxJitterMinutes
	}
	local := now.In(time.Local)
	key := fmt.Sprintf("%s|%02d|%d", local.Format("2006-01-02"), local.Hour(), jitterMinutes)
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key))
	return int(hash.Sum32() % uint32(jitterMinutes+1))
}
