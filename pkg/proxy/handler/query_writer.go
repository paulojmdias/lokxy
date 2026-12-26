package handler

import (
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"

	"github.com/grafana/loki/v3/pkg/loghttp"
	"github.com/grafana/loki/v3/pkg/logproto"
	"github.com/grafana/loki/v3/pkg/logqlmodel/stats"
	"github.com/prometheus/common/model"
)

// flushSize is how much of a response is buffered before it is written out.
const flushSize = 32 << 10

var bufferPool = sync.Pool{New: func() any { return new([]byte) }}

// queryResponse is a merged query or query_range response. Only the result
// that matches resultType is written.
type queryResponse struct {
	resultType    loghttp.ResultType
	streams       []loghttp.Stream
	matrix        loghttp.Matrix
	vector        loghttp.Vector
	stats         stats.Result
	warnings      []string
	encodingFlags map[string]struct{}
}

// writeQueryResponse writes r as JSON. Large results have too many values to
// build maps for encoding/json, so it appends them to a buffer. The output is
// the same as that of a json.Encoder, with sorted keys and HTML escaping.
func writeQueryResponse(w io.Writer, r queryResponse) error {
	// First, so that an error does not leave a partial response.
	statsJSON, err := json.Marshal(r.stats)
	if err != nil {
		return err
	}

	pooled := bufferPool.Get().(*[]byte)
	j := &jsonWriter{w: w, buf: (*pooled)[:0]}
	defer func() {
		if cap(j.buf) <= 4*flushSize { // a very long line does not stay in memory
			*pooled = j.buf
		}
		bufferPool.Put(pooled)
	}()

	j.raw(`{"data":{`)
	if len(r.encodingFlags) > 0 {
		j.raw(`"encodingFlags":`)
		j.strings(slices.Sorted(maps.Keys(r.encodingFlags)))
		j.raw(`,`)
	}
	j.raw(`"result":[`)
	switch r.resultType {
	case loghttp.ResultTypeStream:
		// With categorize-labels, clients expect a metadata object on every
		// line, even when it is empty.
		_, categorized := r.encodingFlags["categorize-labels"]
		for i, stream := range r.streams {
			j.comma(i)
			j.raw(`{"stream":`)
			writeStringMap(j, stream.Labels)
			j.raw(`,"values":[`)
			for i, entry := range stream.Entries {
				j.comma(i)
				j.entry(entry, categorized)
				j.flush(flushSize)
			}
			j.raw(`]}`)
		}
	case loghttp.ResultTypeMatrix:
		for i, series := range r.matrix {
			j.comma(i)
			j.raw(`{"metric":`)
			writeStringMap(j, series.Metric)
			j.raw(`,"values":[`)
			for i, value := range series.Values {
				j.comma(i)
				j.sample(value.Timestamp, value.Value)
				j.flush(flushSize)
			}
			j.raw(`]}`)
		}
	case loghttp.ResultTypeVector:
		for i, sample := range r.vector {
			j.comma(i)
			j.raw(`{"metric":`)
			writeStringMap(j, sample.Metric)
			j.raw(`,"value":`)
			j.sample(sample.Timestamp, sample.Value)
			j.raw(`}`)
			j.flush(flushSize)
		}
	}
	j.raw(`],"resultType":`)
	j.string(string(r.resultType))
	j.raw(`,"stats":`)
	j.buf = append(j.buf, statsJSON...)
	j.raw(`},"status":"success"`)
	if len(r.warnings) > 0 {
		j.raw(`,"warnings":`)
		j.strings(r.warnings)
	}
	j.raw("}\n")
	j.flush(0)
	return j.err
}

// jsonWriter appends JSON to buf and writes it to w in pieces. After an error
// it writes nothing more.
type jsonWriter struct {
	w        io.Writer
	buf      []byte
	err      error
	adapters []logproto.LabelAdapter // reused for every line
}

// flush writes the buffer out if it holds at least minSize bytes.
func (j *jsonWriter) flush(minSize int) {
	if len(j.buf) < minSize {
		return
	}
	if j.err == nil {
		_, j.err = j.w.Write(j.buf)
	}
	j.buf = j.buf[:0]
}

func (j *jsonWriter) raw(s string) { j.buf = append(j.buf, s...) }

// comma separates element i of a list from the one before it.
func (j *jsonWriter) comma(i int) {
	if i > 0 {
		j.buf = append(j.buf, ',')
	}
}

func (j *jsonWriter) string(s string) { j.buf = appendJSONString(j.buf, s) }

func (j *jsonWriter) strings(list []string) {
	j.raw(`[`)
	for i, s := range list {
		j.comma(i)
		j.string(s)
	}
	j.raw(`]`)
}

func (j *jsonWriter) field(i int, key, value string) {
	j.comma(i)
	j.string(key)
	j.raw(`:`)
	j.string(value)
}

// labels writes the labels in adapters.
func (j *jsonWriter) labels() {
	j.raw(`{`)
	for i, label := range j.adapters {
		j.field(i, label.Name, label.Value)
	}
	j.raw(`}`)
}

func (j *jsonWriter) entry(e loghttp.Entry, categorized bool) {
	j.raw(`["`)
	j.buf = strconv.AppendInt(j.buf, e.Timestamp.UnixNano(), 10)
	j.raw(`",`)
	j.string(e.Line)
	parsed, metadata := !e.Parsed.IsEmpty(), !e.StructuredMetadata.IsEmpty()
	if categorized || parsed || metadata {
		j.raw(`,{`)
		if parsed {
			j.raw(`"parsed":`)
			j.adapters = logproto.CopyToLabelAdapters(j.adapters, e.Parsed)
			j.labels()
		}
		if metadata {
			if parsed {
				j.raw(`,`)
			}
			j.raw(`"structuredMetadata":`)
			j.adapters = logproto.CopyToLabelAdapters(j.adapters, e.StructuredMetadata)
			j.labels()
		}
		j.raw(`}`)
	}
	j.raw(`]`)
}

func (j *jsonWriter) sample(t model.Time, v model.SampleValue) {
	j.raw(`[`)
	j.raw(t.String())
	j.raw(`,"`)
	j.buf = strconv.AppendFloat(j.buf, float64(v), 'f', -1, 64)
	j.raw(`"]`)
}

func writeStringMap[M ~map[K]V, K, V ~string](j *jsonWriter, m M) {
	if m == nil {
		j.raw(`null`)
		return
	}
	j.raw(`{`)
	for i, key := range slices.Sorted(maps.Keys(m)) {
		j.field(i, string(key), string(m[key]))
	}
	j.raw(`}`)
}

// appendJSONString appends s as json.Marshal writes it. Only strings that are
// not plain ASCII pay for json.Marshal itself.
func appendJSONString(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	begin, start := len(buf), 0
	buf = append(buf, '"')
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 0x80:
			quoted, _ := json.Marshal(s) // cannot fail for a string
			return append(buf[:begin], quoted...)
		case c >= ' ' && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&':
			continue
		}
		buf = append(buf, s[start:i]...)
		start = i + 1
		switch c {
		case '"', '\\':
			buf = append(buf, '\\', c)
		case '\b':
			buf = append(buf, '\\', 'b')
		case '\f':
			buf = append(buf, '\\', 'f')
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		default:
			buf = append(buf, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
	}
	buf = append(buf, s[start:]...)
	return append(buf, '"')
}
