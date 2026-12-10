package usage

import (
	"context"
	"fmt"
)

// Board returns the dashboard's combined overview: the analytics fold plus the
// token/credit series for the same window and exit. Both halves are cached by
// the existing per-view result caches; the board itself adds one cache entry
// keyed by (range, realm) so a 5-second poll does not recompose them.
func (s *Service) Board(ctx context.Context, opts BoardOptions) (map[string]any, error) {
	if s == nil || s.Store == nil {
		return nil, fmt.Errorf("usage: nil service")
	}
	window := ParseRange(opts.Range, opts.Since, opts.Until)
	realm := boardRealm(opts.Realm)
	cacheKey := fmt.Sprintf("%s|%s|%s|%s|%s", realm,
		boundKey(window.Since), boundKey(window.Until),
		CacheFingerprint(s.statsAliasesFingerprint()), CacheFingerprint(s.pricingFingerprint()))
	if value, _, ok := s.resultGet("board", cacheKey); ok {
		return value.(map[string]any), nil
	}

	analytics, err := s.Analytics(ctx, AnalyticsOptions{
		Realm: realm, Range: opts.Range, Since: opts.Since, Until: opts.Until,
	})
	if err != nil {
		return nil, err
	}
	series, err := s.Timeseries(ctx, SeriesOptions{
		Realm: realm, Range: opts.Range, Since: opts.Since, Until: opts.Until,
	})
	if err != nil {
		return nil, err
	}

	windowSince := any(nil)
	windowUntil := any(nil)
	if window.Since != nil {
		windowSince = float64(window.Since.Unix())
	}
	if window.Until != nil {
		windowUntil = float64(window.Until.Unix())
	}
	realmLabel := "all"
	if realm != "" {
		realmLabel = realm
	}
	payload := map[string]any{
		"realm":     realmLabel,
		"window":    map[string]any{"since": windowSince, "until": windowUntil},
		"analytics": analytics,
		"series":    series,
	}
	s.resultPutQuery("board", cacheKey, BoardETagKey(opts.Realm, window), payload, s.statsTTL())
	return payload, nil
}
