package metricquery

import (
	"fmt"
	"math"
	"strings"

	"github.com/grafana/loki/v3/pkg/logql"
	"github.com/grafana/loki/v3/pkg/logql/syntax"
)

// mergeFunc combines the values of the backends that returned a series.
type mergeFunc func(values []float64) float64

func add(values []float64) float64 {
	total := 0.0
	for _, v := range values {
		total += v
	}
	return total
}

func highest(values []float64) float64 {
	return fold(values, func(a, b float64) bool { return b > a })
}

func lowest(values []float64) float64 {
	return fold(values, func(a, b float64) bool { return b < a })
}

// fold returns the best value. NaN only wins when there is nothing else, as in Loki.
func fold(values []float64, better func(a, b float64) bool) float64 {
	best := values[0]
	for _, v := range values[1:] {
		if math.IsNaN(best) || better(best, v) {
			best = v
		}
	}
	return best
}

// directMerge returns how to merge an expression that every backend can answer
// on its own, or nil if there is no such way.
func directMerge(expr syntax.SampleExpr) mergeFunc {
	switch directOperation(expr) {
	case syntax.OpTypeSum:
		return add
	case syntax.OpTypeMax:
		return highest
	case syntax.OpTypeMin:
		return lowest
	}
	return nil
}

func directOperation(expr syntax.SampleExpr) string {
	switch e := expr.(type) {
	case *syntax.RangeAggregationExpr:
		switch e.Operation {
		case syntax.OpRangeTypeCount, syntax.OpRangeTypeRate, syntax.OpRangeTypeBytes,
			syntax.OpRangeTypeBytesRate, syntax.OpRangeTypeSum:
			return syntax.OpTypeSum
		case syntax.OpRangeTypeMax:
			return syntax.OpTypeMax
		case syntax.OpRangeTypeMin:
			return syntax.OpTypeMin
		}
	case *syntax.VectorAggregationExpr:
		// The sum of sums is a sum, but the highest sum is not.
		switch e.Operation {
		case syntax.OpTypeSum, syntax.OpTypeMax, syntax.OpTypeMin:
			if directOperation(e.Left) == e.Operation {
				return e.Operation
			}
		}
	}
	return ""
}

// split marks the largest parts of a query to fetch from the backends. Loki's
// engine evaluates the rest from the merged parts.
func split(expr syntax.SampleExpr) syntax.SampleExpr {
	part := logql.DownstreamSampleExpr{SampleExpr: expr}
	if directMerge(expr) != nil {
		return part
	}
	switch e := expr.(type) {
	case *syntax.LiteralExpr, *syntax.VectorExpr:
		return e
	case *syntax.RangeAggregationExpr:
		if e.Operation == syntax.OpRangeTypeAvg {
			if avg := splitAverage(e); avg != nil {
				return avg
			}
		}
	case *syntax.VectorAggregationExpr:
		if e.Operation != syntax.OpTypeApproxTopK {
			c := *e
			c.Left = split(e.Left)
			return &c
		}
	case *syntax.BinOpExpr:
		c := *e
		c.SampleExpr, c.RHS = split(e.SampleExpr), split(e.RHS)
		return &c
	case *syntax.LabelReplaceExpr:
		c := *e
		c.Left = split(e.Left)
		return &c
	}
	return part
}

// splitAverage rewrites avg_over_time as a sum divided by a count.
func splitAverage(e *syntax.RangeAggregationExpr) syntax.SampleExpr {
	u := newUnwrapped(e)
	if u == nil {
		return nil
	}
	expr, err := syntax.ParseSampleExpr(u.sum() + " / " + u.count())
	if err != nil {
		return nil
	}
	return split(expr)
}

// unwrapped builds the queries that an aggregation over a label value needs.
type unwrapped struct {
	expr  *syntax.RangeAggregationExpr
	lines string // The log lines that have a value.
	group string
	span  string
}

func newUnwrapped(e *syntax.RangeAggregationExpr) *unwrapped {
	unwrap := e.Left.Unwrap
	if unwrap == nil {
		return nil
	}
	label, value := unwrap.Identifier, "0"
	switch unwrap.Operation {
	case "":
	case syntax.OpConvDuration, syntax.OpConvDurationSeconds:
		value = "1s"
	case syntax.OpConvBytes:
		value = "1B"
	default:
		return nil
	}

	u := &unwrapped{expr: e, span: "[" + e.Left.Interval.String() + "]"}
	if e.Left.Offset != 0 {
		u.span += " offset " + e.Left.Offset.String()
	}
	// Like unwrap, skip lines without the label and fail on a value that cannot
	// be converted. The comparison is always true for the others.
	u.lines = fmt.Sprintf(`%s | %s!="" | (%s == %s or %s != %s)`, e.Left.Left, label, label, value, label, value)
	for _, f := range unwrap.PostFilters {
		u.lines += " | " + f.String()
	}
	// Without a grouping, the series keep every label except the unwrapped one.
	switch g := e.Grouping; {
	case g == nil:
		u.group = "without (" + label + ")"
	case g.Without:
		u.group = "without (" + strings.Join(append([]string{label}, g.Groups...), ",") + ")"
	default:
		u.group = "by (" + strings.Join(g.Groups, ",") + ")"
	}
	return u
}

func (u *unwrapped) count() string {
	return fmt.Sprintf("sum %s (count_over_time(%s %s))", u.group, u.lines, u.span)
}

// sum groups outside, because Loki refuses sum_over_time(...) by (...).
func (u *unwrapped) sum() string {
	e := *u.expr
	e.Operation, e.Grouping = syntax.OpRangeTypeSum, nil
	return fmt.Sprintf("sum %s (%s)", u.group, e.String())
}

func (u *unwrapped) variance() string {
	e := *u.expr
	e.Operation = syntax.OpRangeTypeStdvar
	return e.String()
}

// lineTime returns the time of the line that first_over_time or
// last_over_time takes its value from.
func (u *unwrapped) lineTime() string {
	fn := syntax.OpRangeTypeMax
	if u.expr.Operation == syntax.OpRangeTypeFirst {
		fn = syntax.OpRangeTypeMin
	}
	return fmt.Sprintf("%s(%s | label_format lokxy_time=`{{ __timestamp__ | unixEpochNanos }}` | unwrap lokxy_time %s) %s",
		fn, u.lines, u.span, u.group)
}
