package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-kit/log"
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
	logger := log.NewNopLogger()
	body := `{
		"fields":[
			{"label":"app","type":"string","cardinality":3,"parsers":["json"],"jsonPath":["kubernetes","app"]},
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

	require.Equal(t, []string{"kubernetes", "app"}, out.Fields[0].JSONPath)

	// ensure sort by label
	for i := 1; i < len(out.Fields); i++ {
		require.LessOrEqual(t, out.Fields[i-1].Label, out.Fields[i].Label, "fields not sorted")
	}
}

func TestDetectedFields_VariantB_Merge(t *testing.T) {
	logger := log.NewNopLogger()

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
	logger := log.NewNopLogger()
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
	logger := log.NewNopLogger()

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

func TestDetectedFieldValues_MergeAcrossBackends(t *testing.T) {
	// Responses as returned by Loki 3.7; a backend without the field returns an empty object.
	responses := []string{
		`{"limit":1000,"values":["worker","api"]}`,
		`{}`,
		`{"limit":1000,"values":["scheduler","api"]}`,
	}

	results := make(chan *proxyresponse.BackendResponse, len(responses))
	for _, s := range responses {
		rec := httptest.NewRecorder()
		rec.WriteString(s)
		results <- wrapResponse(rec.Result())
	}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, results, "job", log.NewNopLogger())

	require.JSONEq(t, `{"field":"job","values":["api","scheduler","worker"],"limit":1000}`, w.Body.String())
}

func TestDetectedFields_LimitAppliesToMergedResult(t *testing.T) {
	backends := func(bodies ...string) <-chan *proxyresponse.BackendResponse {
		results := make(chan *proxyresponse.BackendResponse, len(bodies))
		for _, body := range bodies {
			rec := httptest.NewRecorder()
			rec.WriteString(body)
			results <- wrapResponse(rec.Result())
		}
		close(results)
		return results
	}

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, backends(
		`{"limit":2,"values":["d","a"]}`,
		`{"limit":2,"values":["c","b"]}`,
	), "job", log.NewNopLogger())
	require.JSONEq(t, `{"field":"job","values":["a","b"],"limit":2}`, w.Body.String())

	w = httptest.NewRecorder()
	HandleLokiDetectedFields(t.Context(), w, backends(
		`{"limit":2,"fields":[{"label":"d","type":"string","cardinality":1,"parsers":null},{"label":"a","type":"string","cardinality":1,"parsers":null}]}`,
		`{"limit":2,"fields":[{"label":"c","type":"string","cardinality":1,"parsers":null},{"label":"b","type":"string","cardinality":1,"parsers":null}]}`,
	), nil, log.NewNopLogger())
	var out LokiDetectedFieldsOut
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Len(t, out.Fields, 2)
	require.Equal(t, "a", out.Fields[0].Label)
	require.Equal(t, "b", out.Fields[1].Label)
}

func TestDetectedFieldValues_InvalidJSONAndReaderErr(t *testing.T) {
	logger := log.NewNopLogger()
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
	addDetectedField(merged, "", "keyword", 10, []string{"json"}, nil)
	require.Empty(t, merged, "empty label should not be added to merged map")
}

func TestAddDetectedField_AccumulatesCardinality(t *testing.T) {
	merged := make(map[string]*fieldAgg)
	addDetectedField(merged, "level", "keyword", 5, []string{"json"}, nil)
	addDetectedField(merged, "level", "", 3, []string{"logfmt"}, []string{"log", "level"})

	agg, ok := merged["level"]
	require.True(t, ok)
	require.Equal(t, 8, agg.cardinality)
	require.Equal(t, "keyword", agg.typ) // first non-empty type is kept
	require.Contains(t, agg.pset, "json")
	require.Contains(t, agg.pset, "logfmt")
	require.Equal(t, []string{"log", "level"}, agg.jsonPath) // first non-empty path is kept
}

func TestHandleLokiDetectedFields_NilResponse(t *testing.T) {
	logger := log.NewNopLogger()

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
	logger := log.NewNopLogger()

	results := make(chan *proxyresponse.BackendResponse, 1)
	results <- &proxyresponse.BackendResponse{Response: nil, BackendName: "loki1"}
	close(results)

	w := httptest.NewRecorder()
	HandleLokiDetectedFieldValues(t.Context(), w, results, "myfield", logger)

	var out LokiDetectedFieldValuesResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Empty(t, out.Values)
}
