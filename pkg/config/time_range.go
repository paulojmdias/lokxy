package config

import (
	"errors"
	"time"
)

// RelativeTimeRange is the period that a backend has data for, relative to now.
// A missing bound is open.
type RelativeTimeRange struct {
	Start *time.Duration `yaml:"start"`
	End   *time.Duration `yaml:"end"`
}

// AbsoluteTimeRange is the period that a backend has data for. A missing bound
// is open.
type AbsoluteTimeRange struct {
	Start time.Time `yaml:"start"`
	End   time.Time `yaml:"end"`
}

// validateTimeRanges rejects ranges that would hide a backend's logs.
func validateTimeRanges(relative *RelativeTimeRange, absolute *AbsoluteTimeRange) error {
	if relative != nil {
		for _, bound := range []*time.Duration{relative.Start, relative.End} {
			if bound != nil && *bound > 0 {
				return errors.New("relative_time_range: start and end must be negative or 0, such as -720h")
			}
		}
		if relative.Start != nil && relative.End != nil && *relative.Start > *relative.End {
			return errors.New("relative_time_range: start must be before end")
		}
	}
	if absolute != nil && !absolute.End.IsZero() && absolute.Start.After(absolute.End) {
		return errors.New("absolute_time_range: start must be before end")
	}
	return nil
}
