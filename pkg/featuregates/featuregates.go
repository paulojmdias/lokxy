// Package featuregates holds the feature gates of Lokxy. A gate lets users try
// or turn off a change in behavior while it is new, and is removed later.
package featuregates

import (
	"context"
	"errors"
	"flag"
	"strings"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/paulojmdias/lokxy/pkg/o11y/metrics"
)

// Registry has every gate of Lokxy. The global registry of the library also has
// the gates of the OpenTelemetry Collector.
var Registry = featuregate.NewRegistry()

// QueryAwareMerge evaluates metric queries across backends, instead of merging
// the answers without looking at the query.
var QueryAwareMerge = Registry.MustRegister("query.awareMerge", featuregate.StageAlpha,
	featuregate.WithRegisterDescription("Merge metric queries by what they calculate"),
	featuregate.WithRegisterReferenceURL("https://github.com/paulojmdias/lokxy/pull/285"),
)

// RegisterFlag adds the flag that turns the gates on or off.
func RegisterFlag(flags *flag.FlagSet, registry *featuregate.Registry) {
	flags.Func("feature-gates", "Comma-separated list of feature gates to turn on, or off with a - prefix", func(list string) error {
		return set(registry, list)
	})
}

// set turns gates on, or off with a "-" prefix, from a comma-separated list.
func set(registry *featuregate.Registry, list string) error {
	var errs []error
	for gate := range strings.SplitSeq(list, ",") {
		// The flag of the library panics on an empty name.
		gate = strings.TrimSpace(gate)
		if gate == "" {
			continue
		}
		id, off := strings.CutPrefix(gate, "-")
		errs = append(errs, registry.Set(strings.TrimPrefix(id, "+"), !off))
	}
	return errors.Join(errs...)
}

// Report records the state of every gate as a metric, and logs the ones that
// differ from their default.
func Report(ctx context.Context, registry *featuregate.Registry, logger log.Logger) {
	registry.VisitAll(func(gate *featuregate.Gate) {
		value := int64(0)
		if gate.IsEnabled() {
			value = 1
		}
		metrics.FeatureGateEnabled.Record(ctx, value, metric.WithAttributes(
			attribute.String("gate", gate.ID()),
			attribute.String("stage", strings.ToLower(gate.Stage().String())),
		))

		byDefault := gate.Stage() == featuregate.StageBeta || gate.Stage() == featuregate.StageStable
		if gate.IsEnabled() != byDefault {
			level.Info(logger).Log("msg", "Feature gate changed from its default", "gate", gate.ID(), "enabled", gate.IsEnabled())
		}
	})
}
