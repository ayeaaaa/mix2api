package usage

import (
	"context"
	"errors"
	"sync"
	"time"
)

// RetentionCheckInterval is how often the background retention job runs.
const RetentionCheckInterval = 6 * time.Hour

// RetentionJob is the scheduler.Job that applies live retention settings every
// six hours. It shares the process scheduler runner with provider jobs.
type RetentionJob struct {
	Service  *Service
	Settings func() RetentionSettings
	Interval time.Duration
	Now      func() time.Time
	Logger   func(string)

	mu        sync.Mutex
	lastCheck time.Time
}

// NewRetentionJob builds the background usage retention job.
func NewRetentionJob(service *Service, settings func() RetentionSettings, logger func(string)) *RetentionJob {
	return &RetentionJob{Service: service, Settings: settings, Logger: logger}
}

// Name returns the job's stable scheduler name.
func (j *RetentionJob) Name() string { return "usage-retention" }

// Run checks the live settings at most once per interval (six hours by
// default). Disabled settings (0/0) are a no-op.
func (j *RetentionJob) Run(ctx context.Context) error {
	if j == nil || j.Service == nil {
		return nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	interval := j.Interval
	if interval <= 0 {
		interval = RetentionCheckInterval
	}
	now := time.Now()
	if j.Now != nil {
		now = j.Now()
	}
	j.mu.Lock()
	if !j.lastCheck.IsZero() && now.Sub(j.lastCheck) < interval {
		j.mu.Unlock()
		return nil
	}
	j.lastCheck = now
	j.mu.Unlock()

	settings := RetentionSettings{}
	if j.Settings != nil {
		settings = j.Settings()
	}
	if settings.Days <= 0 && settings.MaxRows <= 0 {
		return nil
	}
	_, err := j.Service.Prune(ctx, settings)
	if err != nil && !errors.Is(err, ErrPruneBusy) {
		if j.Logger != nil {
			j.Logger("usage-retention: " + err.Error())
			return nil
		}
		return err
	}
	return nil
}
