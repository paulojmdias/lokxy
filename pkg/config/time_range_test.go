package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLoadConfig_TimeRanges(t *testing.T) {
	june := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for name, tt := range map[string]struct {
		settings string
		wantErr  string
		check    func(*testing.T, ServerGroup)
	}{
		"none": {check: func(t *testing.T, sg ServerGroup) {
			require.Nil(t, sg.RelativeTimeRange)
			require.Nil(t, sg.AbsoluteTimeRange)
		}},
		"relative": {settings: "relative_time_range: {start: -720h, end: 0s}", check: func(t *testing.T, sg ServerGroup) {
			require.Equal(t, -720*time.Hour, *sg.RelativeTimeRange.Start)
			require.Zero(t, *sg.RelativeTimeRange.End)
		}},
		"only one bound": {settings: "relative_time_range: {end: -1h30m}", check: func(t *testing.T, sg ServerGroup) {
			require.Nil(t, sg.RelativeTimeRange.Start)
			require.Equal(t, -90*time.Minute, *sg.RelativeTimeRange.End)
		}},
		"absolute": {settings: "absolute_time_range: {start: 2026-06-01T00:00:00Z, end: '2026-06-01T03:00:00+02:00'}", check: func(t *testing.T, sg ServerGroup) {
			require.True(t, june.Equal(sg.AbsoluteTimeRange.Start))
			require.True(t, june.Add(time.Hour).Equal(sg.AbsoluteTimeRange.End))
		}},
		"date without a time": {settings: "absolute_time_range: {end: 2026-06-01}", check: func(t *testing.T, sg ServerGroup) {
			require.True(t, june.Equal(sg.AbsoluteTimeRange.End))
		}},
		"both":              {settings: "relative_time_range: {start: -1h}\n    absolute_time_range: {start: 2026-06-01T00:00:00Z}"},
		"positive start":    {settings: "relative_time_range: {start: 720h}", wantErr: "server_groups[0]: relative_time_range: start and end must be negative"},
		"positive end":      {settings: "relative_time_range: {end: 1h}", wantErr: "must be negative"},
		"relative swapped":  {settings: "relative_time_range: {start: -1h, end: -2h}", wantErr: "relative_time_range: start must be before end"},
		"absolute swapped":  {settings: "absolute_time_range: {start: 2026-06-02T00:00:00Z, end: 2026-06-01T00:00:00Z}", wantErr: "absolute_time_range: start must be before end"},
		"days":              {settings: "relative_time_range: {start: -30d}", wantErr: "-30d"},
		"not a time":        {settings: "absolute_time_range: {start: yesterday}", wantErr: "yesterday"},
		"number for a time": {settings: "relative_time_range: {start: abc}", wantErr: "abc"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(file, []byte("server_groups:\n  - name: a\n    url: http://a\n    "+tt.settings+"\n"), 0o600))
			config, err := LoadConfig(file)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			if tt.check != nil {
				tt.check(t, config.ServerGroups[0])
			}
		})
	}
}
