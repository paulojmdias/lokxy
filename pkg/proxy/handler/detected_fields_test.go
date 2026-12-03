package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/paulojmdias/lokxy/pkg/proxy/proxyresponse"
)

// ---- Helpers ----
// Renamed to avoid collision with failingReader in other tests
type failingDFReader struct{}

func (f *failingDFReader) Read([]byte) (int, error) {
	return 0, errors.New("read error")
}

func (f *failingDFReader) Close() error {
	return nil
}

// ----------------- /detected_fields tests -----------------

func TestDetectedFields_VariantA_Single(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	body := `{
		"fields":[
			{"label":"app","type":"string","cardinality":3,"parsers":["logfmt"]},
			{"label":"instance","type":"string","cardinality":2,"parsers":null}
		],
		"limit": 1000
	}`

	results := make(chan *proxyresponse.BackendResponse, 1)
	rec := httptest.NewRecorder()
	rec.WriteString(body)
	results <- wrapResponse(rec.Result())
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFields(t.Context(), w, results, nil, logger)

	var out LokiDetectedFieldsOut
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	require.NotNil(t, out.Limit)
	require.Equal(t, 1000, *out.Limit)
	require.Len(t, out.Fields, 2)

	// ensure sort by label
	for i := 1; i < len(out.Fields); i++ {
		require.LessOrEqual(t, out.Fields[i-1].Label, out.Fields[i].Label, "fields not sorted")
	}
}

func TestDetectedFields_VariantB_Merge(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	responses := []string{
		`{"detectedFields":[{"field":"job","cardinality":2},{"field":"instance","cardinality":1}]}`,
		`{"detectedFields":[{"label":"job","cardinality":3},{"field":"service","cardinality":4}]}`,
	}

	results := make(chan *proxyresponse.BackendResponse, len(responses))
	for _, s := range responses {
		rec := httptest.NewRecorder()
		rec.WriteString(s)
		results <- wrapResponse(rec.Result())
	}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFields(t.Context(), w, results, nil, logger)

	var out LokiDetectedFieldsOut
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	want := map[string]int{"job": 5, "instance": 1, "service": 4}
	require.Len(t, out.Fields, len(want))
	got := map[string]int{}
	for _, f := range out.Fields {
		got[f.Label] = f.Cardinality
	}
	require.Equal(t, want, got)
}

func TestDetectedFields_ParsersUnionAndType(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	responses := []string{
		`{"fields":[{"label":"app","type":"string","cardinality":2,"parsers":["logfmt"]}]}`,
		`{"fields":[{"label":"app","type":"","cardinality":3,"parsers":["json","logfmt"]}]}`,
	}

	results := make(chan *proxyresponse.BackendResponse, len(responses))
	for _, s := range responses {
		rec := httptest.NewRecorder()
		rec.WriteString(s)
		results <- wrapResponse(rec.Result())
	}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFields(t.Context(), w, results, nil, logger)

	var out LokiDetectedFieldsOut
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	require.Len(t, out.Fields, 1)
	app := out.Fields[0]
	require.Equal(t, 5, app.Cardinality)
	require.Equal(t, "string", app.Type)
	// union of parsers = ["json","logfmt"] sorted
	require.Equal(t, []string{"json", "logfmt"}, app.Parsers)
}

func TestDetectedFields_InvalidJSONAndReaderErr(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	results := make(chan *proxyresponse.BackendResponse, 2)
	rec1 := httptest.NewRecorder()
	rec1.WriteString(`not-json`)
	results <- wrapResponse(rec1.Result())
	results <- wrapResponse(&http.Response{StatusCode: 200, Body: &failingDFReader{}})
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFields(t.Context(), w, results, nil, logger)

	var out LokiDetectedFieldsOut
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Empty(t, out.Fields)
}

// ----------------- /detected_field/{name}/values tests -----------------

func TestDetectedFieldValues_SingleAndSorted(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	fieldName := "job"

	body := `{
		"label":"job",
		"values":[
			{"value":"api","count":2},
			{"value":"worker","count":1}
		]
	}`

	results := make(chan *proxyresponse.BackendResponse, 1)
	rec := httptest.NewRecorder()
	rec.WriteString(body)
	results <- wrapResponse(rec.Result())
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, results, fieldName, logger)

	var out LokiDetectedFieldValuesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	require.Equal(t, fieldName, out.Field)
	for i := 1; i < len(out.Values); i++ {
		require.LessOrEqual(t, out.Values[i-1].Value, out.Values[i].Value, "values not sorted")
	}
}

func TestDetectedFieldValues_MergeAcrossBackends(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	fieldName := "job"

	responses := []string{
		`{"field":"job","values":[{"value":"api","count":2},{"value":"worker","count":1}]}`,
		`{"label":"job","values":[{"value":"api","count":3},{"value":"scheduler","count":4}]}`,
	}

	results := make(chan *proxyresponse.BackendResponse, len(responses))
	for _, s := range responses {
		rec := httptest.NewRecorder()
		rec.WriteString(s)
		results <- wrapResponse(rec.Result())
	}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, results, fieldName, logger)

	var out LokiDetectedFieldValuesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))

	want := map[string]int{"api": 5, "worker": 1, "scheduler": 4}
	require.Len(t, out.Values, len(want))
	got := map[string]int{}
	for _, v := range out.Values {
		got[v.Value] = v.Count
	}
	require.Equal(t, want, got)
}

func TestDetectedFieldValues_InvalidJSONAndReaderErr(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	fieldName := "env"

	results := make(chan *proxyresponse.BackendResponse, 2)
	rec1 := httptest.NewRecorder()
	rec1.WriteString(`oops`)
	results <- wrapResponse(rec1.Result())
	results <- wrapResponse(&http.Response{StatusCode: 200, Body: &failingDFReader{}})
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, results, fieldName, logger)

	var out LokiDetectedFieldValuesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Empty(t, out.Values)
}

func TestAddDetectedField_EmptyLabel(t *testing.T) {
	// addDetectedField should silently skip entries with an empty label.
	merged := make(map[string]*fieldAgg)
	addDetectedField(merged, "", "keyword", 10, []string{"json"})
	require.Empty(t, merged, "empty label should not be added to merged map")
}

func TestAddDetectedField_AccumulatesCardinality(t *testing.T) {
	merged := make(map[string]*fieldAgg)
	addDetectedField(merged, "level", "keyword", 5, []string{"json"})
	addDetectedField(merged, "level", "", 3, []string{"logfmt"})

	agg, ok := merged["level"]
	require.True(t, ok)
	require.Equal(t, 8, agg.cardinality)
	require.Equal(t, "keyword", agg.typ) // first non-empty type is kept
	require.Contains(t, agg.pset, "json")
	require.Contains(t, agg.pset, "logfmt")
}

func TestHandleLokiDetectedFields_NilResponse(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	results := make(chan *proxyresponse.BackendResponse, 1)
	results <- &proxyresponse.BackendResponse{Response: nil, BackendName: "loki1"}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFields(t.Context(), w, results, nil, logger)

	var out LokiDetectedFieldsOut
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Empty(t, out.Fields)
}

func TestHandleLokiDetectedFieldValues_NilResponse(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	results := make(chan *proxyresponse.BackendResponse, 1)
	results <- &proxyresponse.BackendResponse{Response: nil, BackendName: "loki1"}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, results, "myfield", logger)

	var out LokiDetectedFieldValuesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Empty(t, out.Values)
}
