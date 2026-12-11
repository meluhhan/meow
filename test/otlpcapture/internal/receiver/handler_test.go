package receiver

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

const (
	testMetric = "claude_code.token.usage"
	testEvent  = "claude_code.api_request"
)

var testTime = time.Date(2026, 12, 11, 8, 30, 0, 0, time.UTC)

const testToken = "s3cret-token"

// fakeSink records accepted requests in memory, or fails if err is set.
type fakeSink struct {
	requests []Request
	err      error
}

func (s *fakeSink) Accept(_ context.Context, r Request) error {
	if s.err != nil {
		return s.err
	}
	s.requests = append(s.requests, r)
	return nil
}

func newTestHandler(sink Sink, maxBodyBytes int64) http.Handler {
	return newTestHandlerWithToken(sink, maxBodyBytes, "")
}

func newTestHandlerWithToken(sink Sink, maxBodyBytes int64, token string) http.Handler {
	return NewHandler(sink, Config{
		Token:        token,
		MaxBodyBytes: maxBodyBytes,
		Logger:       slog.New(slog.DiscardHandler),
		Now:          func() time.Time { return testTime },
	})
}

func TestHandlerAcceptsValidRequests(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		contentType string
		gzip        bool
		msg         proto.Message
		response    proto.Message
		wantSignal  string
		wantFormat  string
	}{
		{
			name:        "metrics protobuf",
			path:        "/v1/metrics",
			contentType: contentTypeProtobuf,
			msg:         metricsRequest(),
			response:    &colmetrics.ExportMetricsServiceResponse{},
			wantSignal:  "metrics",
			wantFormat:  "pb",
		},
		{
			name:        "metrics json",
			path:        "/v1/metrics",
			contentType: contentTypeJSON,
			msg:         metricsRequest(),
			response:    &colmetrics.ExportMetricsServiceResponse{},
			wantSignal:  "metrics",
			wantFormat:  "json",
		},
		{
			name:        "logs protobuf",
			path:        "/v1/logs",
			contentType: contentTypeProtobuf,
			msg:         logsRequest(),
			response:    &collogs.ExportLogsServiceResponse{},
			wantSignal:  "logs",
			wantFormat:  "pb",
		},
		{
			name:        "logs json with charset",
			path:        "/v1/logs",
			contentType: contentTypeJSON + "; charset=utf-8",
			msg:         logsRequest(),
			response:    &collogs.ExportLogsServiceResponse{},
			wantSignal:  "logs",
			wantFormat:  "json",
		},
		{
			name:        "gzipped metrics protobuf",
			path:        "/v1/metrics",
			contentType: contentTypeProtobuf,
			gzip:        true,
			msg:         metricsRequest(),
			response:    &colmetrics.ExportMetricsServiceResponse{},
			wantSignal:  "metrics",
			wantFormat:  "pb",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parseFormat(tc.contentType)
			if err != nil {
				t.Fatalf("parseFormat(%q) error = %v", tc.contentType, err)
			}
			body := mustMarshal(t, f, tc.msg)
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(maybeGzip(t, body, tc.gzip)))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.gzip {
				req.Header.Set("Content-Encoding", "gzip")
			}
			sink := &fakeSink{}
			rec := httptest.NewRecorder()

			newTestHandler(sink, 0).ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d; body = %q", rec.Code, http.StatusOK, rec.Body)
			}
			if got, want := rec.Header().Get("Content-Type"), f.contentType(); got != want {
				t.Errorf("response Content-Type = %q, want %q", got, want)
			}
			if err := f.unmarshal(rec.Body.Bytes(), tc.response); err != nil {
				t.Errorf("response is not a valid %T: %v", tc.response, err)
			}

			if len(sink.requests) != 1 {
				t.Fatalf("sink got %d requests, want 1", len(sink.requests))
			}
			got := sink.requests[0]
			if got.Signal != tc.wantSignal || got.Format != tc.wantFormat {
				t.Errorf("request signal/format = %s/%s, want %s/%s", got.Signal, got.Format, tc.wantSignal, tc.wantFormat)
			}
			if !bytes.Equal(got.Raw, body) {
				t.Errorf("request raw body differs from the decompressed request body")
			}
			if !got.ReceivedAt.Equal(testTime) {
				t.Errorf("request ReceivedAt = %v, want %v", got.ReceivedAt, testTime)
			}
			if !proto.Equal(got.Message, tc.msg) {
				t.Errorf("decoded message differs from the one sent")
			}
		})
	}
}

func TestHandlerRejectsInvalidRequests(t *testing.T) {
	validMetrics := mustMarshal(t, formatProtobuf, metricsRequest())
	tests := []struct {
		name            string
		method          string
		path            string
		contentType     string
		contentEncoding string
		body            []byte
		maxBodyBytes    int64
		wantStatus      int
	}{
		{
			name:        "unknown path",
			method:      http.MethodPost,
			path:        "/v1/traces",
			contentType: contentTypeProtobuf,
			body:        validMetrics,
			wantStatus:  http.StatusNotFound,
		},
		{
			name:        "wrong method",
			method:      http.MethodGet,
			path:        "/v1/metrics",
			contentType: contentTypeProtobuf,
			wantStatus:  http.StatusMethodNotAllowed,
		},
		{
			name:        "unsupported content type",
			method:      http.MethodPost,
			path:        "/v1/metrics",
			contentType: "text/plain",
			body:        validMetrics,
			wantStatus:  http.StatusUnsupportedMediaType,
		},
		{
			name:       "missing content type",
			method:     http.MethodPost,
			path:       "/v1/metrics",
			body:       validMetrics,
			wantStatus: http.StatusUnsupportedMediaType,
		},
		{
			name:            "unsupported content encoding",
			method:          http.MethodPost,
			path:            "/v1/metrics",
			contentType:     contentTypeProtobuf,
			contentEncoding: "br",
			body:            validMetrics,
			wantStatus:      http.StatusUnsupportedMediaType,
		},
		{
			name:            "corrupt gzip",
			method:          http.MethodPost,
			path:            "/v1/metrics",
			contentType:     contentTypeProtobuf,
			contentEncoding: "gzip",
			body:            []byte("not gzip"),
			wantStatus:      http.StatusBadRequest,
		},
		{
			name:        "malformed protobuf",
			method:      http.MethodPost,
			path:        "/v1/metrics",
			contentType: contentTypeProtobuf,
			body:        []byte{0xff, 0xff, 0xff},
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:        "malformed json",
			method:      http.MethodPost,
			path:        "/v1/logs",
			contentType: contentTypeJSON,
			body:        []byte(`{"resourceLogs": "nope"}`),
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:         "body over limit",
			method:       http.MethodPost,
			path:         "/v1/metrics",
			contentType:  contentTypeProtobuf,
			body:         validMetrics,
			maxBodyBytes: 8,
			wantStatus:   http.StatusRequestEntityTooLarge,
		},
		{
			name:            "decompressed body over limit",
			method:          http.MethodPost,
			path:            "/v1/metrics",
			contentType:     contentTypeProtobuf,
			contentEncoding: "gzip",
			body:            maybeGzip(t, make([]byte, 64<<10), true),
			maxBodyBytes:    4 << 10,
			wantStatus:      http.StatusRequestEntityTooLarge,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			if tc.contentEncoding != "" {
				req.Header.Set("Content-Encoding", tc.contentEncoding)
			}
			sink := &fakeSink{}
			rec := httptest.NewRecorder()

			newTestHandler(sink, tc.maxBodyBytes).ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if len(sink.requests) != 0 {
				t.Errorf("sink got %d requests, want 0", len(sink.requests))
			}
		})
	}
}

func TestHandlerAsksForRetryWhenSinkFails(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/metrics", bytes.NewReader(mustMarshal(t, formatProtobuf, metricsRequest())))
	req.Header.Set("Content-Type", contentTypeProtobuf)
	rec := httptest.NewRecorder()

	newTestHandler(&fakeSink{err: errors.New("disk full")}, 0).ServeHTTP(rec, req)

	// 503 is retryable under the OTLP spec; data must never be
	// acknowledged unless it was stored.
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if got := rec.Header().Get("Retry-After"); got == "" {
		t.Errorf("Retry-After header missing")
	}
}

func TestHandlerAuthentication(t *testing.T) {
	tests := []struct {
		name       string
		header     string
		wantStatus int
	}{
		{name: "correct token", header: "Bearer " + testToken, wantStatus: http.StatusOK},
		{name: "missing header", header: "", wantStatus: http.StatusUnauthorized},
		{name: "wrong token", header: "Bearer nope", wantStatus: http.StatusUnauthorized},
		{name: "token prefix only", header: "Bearer " + testToken[:4], wantStatus: http.StatusUnauthorized},
		{name: "wrong scheme", header: "Basic " + testToken, wantStatus: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/metrics", bytes.NewReader(mustMarshal(t, formatProtobuf, metricsRequest())))
			req.Header.Set("Content-Type", contentTypeProtobuf)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			sink := &fakeSink{}
			rec := httptest.NewRecorder()

			newTestHandlerWithToken(sink, 0, testToken).ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if wantStored := tc.wantStatus == http.StatusOK; (len(sink.requests) == 1) != wantStored {
				t.Errorf("sink got %d requests, want stored=%v", len(sink.requests), wantStored)
			}
		})
	}
}

func TestMetricNamesAreSortedAndUnique(t *testing.T) {
	req := &colmetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricsv1.ResourceMetrics{{
			ScopeMetrics: []*metricsv1.ScopeMetrics{{
				Metrics: []*metricsv1.Metric{{Name: "b"}, {Name: "a"}, {Name: "b"}},
			}},
		}},
	}
	if got, want := metricNames(req), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("metricNames() = %v, want %v", got, want)
	}
}

// metricsRequest returns a request shaped like Claude Code's token metric.
func metricsRequest() *colmetrics.ExportMetricsServiceRequest {
	return &colmetrics.ExportMetricsServiceRequest{
		ResourceMetrics: []*metricsv1.ResourceMetrics{{
			ScopeMetrics: []*metricsv1.ScopeMetrics{{
				Metrics: []*metricsv1.Metric{{
					Name: testMetric,
					Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{
						AggregationTemporality: metricsv1.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
						IsMonotonic:            true,
						DataPoints: []*metricsv1.NumberDataPoint{{
							Attributes: []*commonv1.KeyValue{
								stringAttr("user.email", "dev@example.com"),
								stringAttr("type", "input"),
							},
							TimeUnixNano: uint64(testTime.UnixNano()),
							Value:        &metricsv1.NumberDataPoint_AsDouble{AsDouble: 1234},
						}},
					}},
				}},
			}},
		}},
	}
}

// logsRequest returns a request shaped like Claude Code's api_request event.
func logsRequest() *collogs.ExportLogsServiceRequest {
	return &collogs.ExportLogsServiceRequest{
		ResourceLogs: []*logsv1.ResourceLogs{{
			ScopeLogs: []*logsv1.ScopeLogs{{
				LogRecords: []*logsv1.LogRecord{{
					TimeUnixNano: uint64(testTime.UnixNano()),
					Body:         stringValue(testEvent),
					Attributes: []*commonv1.KeyValue{
						stringAttr("event.name", testEvent),
						stringAttr("user.email", "dev@example.com"),
						stringAttr("model", "claude-sonnet-5-5"),
					},
				}},
			}},
		}},
	}
}

func stringAttr(key, value string) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: key, Value: stringValue(value)}
}

func stringValue(s string) *commonv1.AnyValue {
	return &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: s}}
}

func mustMarshal(t *testing.T, f format, m proto.Message) []byte {
	t.Helper()
	data, err := f.marshal(m)
	if err != nil {
		t.Fatalf("marshal %T: %v", m, err)
	}
	return data
}

func maybeGzip(t *testing.T, data []byte, compress bool) []byte {
	t.Helper()
	if !compress {
		return data
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}
