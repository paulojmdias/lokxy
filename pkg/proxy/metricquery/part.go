package metricquery

import (
	"fmt"
	"math"

	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
)

// missing marks a time without a sample. NaN is a valid sample.
var missing = math.Float64frombits(value.StaleNaN)

// steps are the times that a query is evaluated at.
type steps struct {
	start, step model.Time
	count       int
}

func (s steps) index(t model.Time) (int, bool) {
	i := (t - s.start) / s.step
	return int(i), t >= s.start && int(i) < s.count && s.start+i*s.step == t
}

// series has the samples of one series, per backend and step.
type series struct {
	metric   model.Metric
	backends [][]float64 // nil for a backend without the series.
}

// at returns the sample of a backend.
func (s *series) at(backend, step int) (float64, bool) {
	if s == nil || s.backends[backend] == nil {
		return 0, false
	}
	v := s.backends[backend][step]
	return v, !value.IsStaleNaN(v)
}

// part has what every backend answered to one part of the query.
type part struct {
	steps    steps
	backends int
	series   map[model.Fingerprint]*series
}

func newPart(s steps, results []loghttp.ResultValue) (*part, error) {
	p := &part{steps: s, backends: len(results), series: map[model.Fingerprint]*series{}}
	for b, result := range results {
		switch r := result.(type) {
		case loghttp.Vector:
			for _, sample := range r {
				if err := p.add(b, sample.Metric, model.SamplePair{Timestamp: sample.Timestamp, Value: sample.Value}); err != nil {
					return nil, err
				}
			}
		case loghttp.Matrix:
			for _, stream := range r {
				if err := p.add(b, stream.Metric, stream.Values...); err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("unexpected result type %T", result)
		}
	}
	return p, nil
}

func (p *part) add(backend int, metric model.Metric, samples ...model.SamplePair) error {
	fp := metric.Fingerprint()
	s := p.series[fp]
	if s == nil {
		s = &series{metric: metric, backends: make([][]float64, p.backends)}
		p.series[fp] = s
	}
	if s.backends[backend] == nil {
		values := make([]float64, p.steps.count)
		for i := range values {
			values[i] = missing
		}
		s.backends[backend] = values
	}
	for _, sample := range samples {
		i, ok := p.steps.index(sample.Timestamp)
		if !ok {
			return fmt.Errorf("unexpected time %s in a backend response", sample.Timestamp)
		}
		s.backends[backend][i] = float64(sample.Value)
	}
	return nil
}

// combine calculates each sample from the ones that the backends returned.
// fn returns the missing marker to leave a sample out.
func (p *part) combine(fn func(fp model.Fingerprint, step int, values []float64, backends []int) float64) promql.Matrix {
	matrix := make(promql.Matrix, 0, len(p.series))
	values, backends := make([]float64, 0, p.backends), make([]int, 0, p.backends)
	for fp, s := range p.series {
		var points []promql.FPoint
		for i := range p.steps.count {
			values, backends = values[:0], backends[:0]
			for b := range s.backends {
				if v, ok := s.at(b, i); ok {
					values, backends = append(values, v), append(backends, b)
				}
			}
			if len(values) == 0 {
				continue
			}
			if v := fn(fp, i, values, backends); !value.IsStaleNaN(v) {
				points = append(points, promql.FPoint{T: int64(p.steps.start + model.Time(i)*p.steps.step), F: v})
			}
		}
		if len(points) == 0 {
			continue
		}
		b := labels.NewScratchBuilder(len(s.metric))
		for name, v := range s.metric {
			b.Add(string(name), string(v))
		}
		b.Sort()
		matrix = append(matrix, promql.Series{Metric: b.Labels(), Floats: points})
	}
	return matrix
}

func (p *part) merge(fn mergeFunc) promql.Matrix {
	return p.combine(func(_ model.Fingerprint, _ int, values []float64, _ []int) float64 { return fn(values) })
}

// inAll keeps the samples that every backend returned.
func (p *part) inAll() promql.Matrix {
	return p.merge(func(values []float64) float64 {
		if len(values) < p.backends {
			return missing
		}
		return values[0]
	})
}

// deviation merges variances. It uses the difference between the averages, to
// stay exact when they are much larger than the deviation.
func deviation(variance, sum, count *part, operation string) promql.Matrix {
	return variance.combine(func(fp model.Fingerprint, step int, values []float64, backends []int) float64 {
		var n, mean, squares float64
		for i, b := range backends {
			total, okSum := sum.series[fp].at(b, step)
			lines, okCount := count.series[fp].at(b, step)
			if !okSum || !okCount || lines == 0 {
				return missing
			}
			delta := total/lines - mean
			squares += values[i]*lines + delta*delta*n*lines/(n+lines)
			n += lines
			mean += delta * lines / n
		}
		if operation == syntax.OpRangeTypeStddev {
			return math.Sqrt(squares / n)
		}
		return squares / n
	})
}

// edge keeps the value of the earliest or latest line.
func edge(value, lineTime *part, operation string) promql.Matrix {
	return value.combine(func(fp model.Fingerprint, step int, values []float64, backends []int) float64 {
		best, bestTime := missing, 0.0
		for i, b := range backends {
			t, ok := lineTime.series[fp].at(b, step)
			if !ok {
				continue
			}
			if operation == syntax.OpRangeTypeFirst {
				t = -t
			}
			if bestTime == 0 || t > bestTime {
				best, bestTime = values[i], t
			}
		}
		return best
	})
}

// toValue returns what Loki's engine expects from a backend.
func toValue(matrix promql.Matrix, instant bool) parser.Value {
	if !instant {
		return matrix
	}
	vector := make(promql.Vector, len(matrix))
	for i, s := range matrix {
		vector[i] = promql.Sample{Metric: s.Metric, T: s.Floats[0].T, F: s.Floats[0].F}
	}
	return vector
}
