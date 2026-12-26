package proxyresponse

import (
	"errors"
	"fmt"
	"math"

	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/prometheus/common/model"
	"google.golang.org/protobuf/encoding/protowire"
)

// ProtobufType is the content type of Loki's protobuf responses.
const ProtobufType = "application/vnd.google.protobuf"

var errLayout = errors.New("unknown protobuf layout")

// DecodeProtobuf decodes a metric query response of Loki 3, which is a
// QueryResponse of its queryrange package. That package does not compile with
// the dependency versions of Lokxy. Loki 2 numbers the fields in another way,
// so its responses return an error.
func DecodeProtobuf(b []byte) (*loghttp.QueryResponse, error) {
	response := &loghttp.QueryResponse{}
	var resultType loghttp.ResultType
	var series []model.SampleStream

	data := func(f field) error {
		switch f.num {
		case 1:
			resultType = loghttp.ResultType(f.bytes)
		case 2:
			s, err := decodeSeries(f.bytes)
			if err != nil {
				return err
			}
			series = append(series, s)
		}
		return nil
	}
	prometheusResponse := func(f field) error {
		switch f.num {
		case 1:
			response.Status = string(f.bytes)
		case 2:
			return eachField(f.bytes, data)
		case 6:
			response.Warnings = append(response.Warnings, string(f.bytes))
		}
		return nil
	}
	lokiPromResponse := func(f field) error {
		switch f.num {
		case 1:
			return eachField(f.bytes, prometheusResponse)
		case 2:
			return response.Data.Statistics.Unmarshal(f.bytes)
		}
		return nil
	}
	err := eachField(b, func(f field) error {
		if f.num == 5 {
			return eachField(f.bytes, lokiPromResponse)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	response.Data.ResultType = resultType
	switch resultType {
	case loghttp.ResultTypeMatrix:
		response.Data.Result = loghttp.Matrix(series)
	case loghttp.ResultTypeScalar:
		if len(series) != 1 || len(series[0].Values) != 1 {
			return nil, fmt.Errorf("%w: a scalar without one sample", errLayout)
		}
		sample := series[0].Values[0]
		response.Data.Result = loghttp.Scalar{Value: sample.Value, Timestamp: sample.Timestamp}
	case loghttp.ResultTypeVector:
		vector := make(loghttp.Vector, 0, len(series))
		for _, s := range series {
			if len(s.Values) != 1 {
				return nil, fmt.Errorf("%w: %d samples in a vector", errLayout, len(s.Values))
			}
			vector = append(vector, model.Sample{Metric: s.Metric, Value: s.Values[0].Value, Timestamp: s.Values[0].Timestamp})
		}
		response.Data.Result = vector
	default:
		return nil, fmt.Errorf("%w: result type %q", errLayout, resultType)
	}
	return response, nil
}

func decodeSeries(b []byte) (model.SampleStream, error) {
	// A sample takes about 18 bytes.
	series := model.SampleStream{Metric: model.Metric{}, Values: make([]model.SamplePair, 0, len(b)/18+1)}
	err := eachField(b, func(f field) error {
		switch f.num {
		case 1:
			var name, value string
			err := eachField(f.bytes, func(f field) error {
				switch f.num {
				case 1:
					name = string(f.bytes)
				case 2:
					value = string(f.bytes)
				}
				return nil
			})
			series.Metric[model.LabelName(name)] = model.LabelValue(value)
			return err
		case 2:
			var sample model.SamplePair
			err := eachField(f.bytes, func(f field) error {
				switch {
				case f.num == 1 && f.wire == protowire.Fixed64Type:
					sample.Value = model.SampleValue(math.Float64frombits(f.number))
				case f.num == 2 && f.wire == protowire.VarintType:
					sample.Timestamp = model.Time(int64(f.number))
				default:
					return fmt.Errorf("%w: field %d in a sample", errLayout, f.num)
				}
				return nil
			})
			series.Values = append(series.Values, sample)
			return err
		}
		return nil
	})
	return series, err
}

// field is one field of a protobuf message. It has bytes or a number,
// depending on its wire type.
type field struct {
	num    protowire.Number
	wire   protowire.Type
	bytes  []byte
	number uint64
}

func eachField(b []byte, fn func(field) error) error {
	for len(b) > 0 {
		num, wire, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		f := field{num: num, wire: wire}
		switch wire {
		case protowire.BytesType:
			f.bytes, n = protowire.ConsumeBytes(b)
		case protowire.VarintType:
			f.number, n = protowire.ConsumeVarint(b)
		case protowire.Fixed64Type:
			f.number, n = protowire.ConsumeFixed64(b)
		default:
			n = protowire.ConsumeFieldValue(num, wire, b)
		}
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}
