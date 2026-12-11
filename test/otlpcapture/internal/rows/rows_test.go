package rows

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// The testdata files are real Claude Code exports (v2.1.345) from a session
// that edited two files, committed and opened a PR. Identifiers were
// replaced with fake values; everything else is as sent.
const (
	realMetricsFile = "testdata/claude_code_metrics.json"
	realLogsFile    = "testdata/claude_code_logs.json"
	testEmail       = "dev@example.com"
)

// realReceivedAt is close to the captured readings' own timestamps.
var realReceivedAt = time.Date(2026, 12, 11, 10, 16, 30, 0, time.UTC)

func TestFlattenMetricsRealExport(t *testing.T) {
	req := &colmetrics.ExportMetricsServiceRequest{}
	loadJSON(t, realMetricsFile, req)

	got, stats := FlattenMetrics(req, realReceivedAt)

	sums := map[string]float64{}
	for _, m := range got {
		sums[m.Name+"|"+m.Attributes["type"]+m.Attributes["decision"]] += m.Value
		assertRealIdentity(t, m.Identity)
		if m.Temporality != "delta" {
			t.Errorf("%s temporality = %q, want delta", m.Name, m.Temporality)
		}
		if m.TimeSuspect {
			t.Errorf("%s TimeSuspect = true, want false", m.Name)
		}
		if m.Resource["service.version"] == "" {
			t.Errorf("%s has no service.version resource label", m.Name)
		}
	}
	want := map[string]float64{
		"claude_code.commit.count|":                  1,
		"claude_code.pull_request.count|":            1,
		"claude_code.lines_of_code.count|added":      2,
		"claude_code.lines_of_code.count|removed":    0,
		"claude_code.code_edit_tool.decision|accept": 2,
	}
	for key, wantSum := range want {
		if sums[key] != wantSum {
			t.Errorf("sum of %s = %v, want %v", key, sums[key], wantSum)
		}
	}
	if stats.Kept != len(got) || stats.Rejected != 0 {
		t.Errorf("stats = %+v, want Kept=%d Rejected=0", stats, len(got))
	}
	assertNoUnknowns(t, stats)
}

func TestFlattenLogsRealExport(t *testing.T) {
	req := &collogs.ExportLogsServiceRequest{}
	loadJSON(t, realLogsFile, req)

	got, stats := FlattenLogs(req, realReceivedAt)

	counts := map[string]int{}
	for _, e := range got {
		counts[e.Name]++
		assertRealIdentity(t, e.Identity)
		switch e.Name {
		case "api_request":
			if e.InputTokens+e.CacheReadTokens+e.CacheCreationTokens == 0 || e.OutputTokens == 0 {
				t.Errorf("api_request has no tokens: %+v", e)
			}
			if e.CostMicros <= 0 || e.DurationMS <= 0 {
				t.Errorf("api_request cost_micros=%d duration_ms=%d, want both > 0", e.CostMicros, e.DurationMS)
			}
			if e.Attributes["model"] == "" {
				t.Errorf("api_request has no model")
			}
		case "user_prompt":
			if e.PromptLength <= 0 {
				t.Errorf("user_prompt prompt_length = %d, want > 0", e.PromptLength)
			}
		case "tool_result":
			if e.Attributes["tool_name"] == "" || e.Attributes["success"] == "" {
				t.Errorf("tool_result missing tool_name or success: %v", e.Attributes)
			}
		}
	}
	wantCounts := map[string]int{
		"api_request": 2, "assistant_response": 1, "user_prompt": 1,
		"tool_decision": 2, "tool_result": 2,
	}
	for name, want := range wantCounts {
		if counts[name] != want {
			t.Errorf("kept %d %s events, want %d", counts[name], name, want)
		}
	}
	if stats.Ignored["plugin_loaded"] != 22 || stats.Ignored["mcp_server_connection"] != 10 {
		t.Errorf("stats.Ignored = %v, want plugin_loaded=22 mcp_server_connection=10", stats.Ignored)
	}
	assertNoUnknowns(t, stats)
	assertNoContent(t, got)
}

func TestDedupeKeysAreStableAcrossRetries(t *testing.T) {
	req := &collogs.ExportLogsServiceRequest{}
	loadJSON(t, realLogsFile, req)
	metricsReq := &colmetrics.ExportMetricsServiceRequest{}
	loadJSON(t, realMetricsFile, metricsReq)

	first, _ := FlattenLogs(req, realReceivedAt)
	retry, _ := FlattenLogs(req, realReceivedAt.Add(30*time.Second))
	firstM, _ := FlattenMetrics(metricsReq, realReceivedAt)
	retryM, _ := FlattenMetrics(metricsReq, realReceivedAt.Add(30*time.Second))

	seen := map[string]bool{}
	for i := range first {
		if first[i].DedupeKey != retry[i].DedupeKey {
			t.Errorf("event %d key changed on retry", i)
		}
		seen[first[i].DedupeKey] = true
	}
	for i := range firstM {
		if firstM[i].DedupeKey != retryM[i].DedupeKey {
			t.Errorf("metric %d key changed on retry", i)
		}
		seen[firstM[i].DedupeKey] = true
	}
	if want := len(first) + len(firstM); len(seen) != want {
		t.Errorf("got %d distinct keys, want %d: distinct readings must not collide", len(seen), want)
	}
}

func TestFlattenLogsNeverStoresContent(t *testing.T) {
	secret := "SECRET-PROMPT-TEXT"
	req := logsRequest(&logsv1.LogRecord{
		TimeUnixNano: uint64(realReceivedAt.UnixNano()),
		Attributes: []*commonv1.KeyValue{
			strAttr("event.name", "user_prompt"),
			strAttr("user.email", testEmail),
			strAttr("prompt", secret),
			strAttr("prompt_text", secret),
			strAttr("tool_parameters", secret),
			strAttr("a_brand_new_field", secret),
			strAttr("model", strings.Repeat("x", maxValueLen+1)),
			strAttr("prompt_length", "18"),
		},
	})

	got, stats := FlattenLogs(req, realReceivedAt)

	if len(got) != 1 {
		t.Fatalf("kept %d events, want 1", len(got))
	}
	assertNoContent(t, got)
	if data, _ := json.Marshal(got); strings.Contains(string(data), secret) {
		t.Errorf("stored row contains secret text: %s", data)
	}
	if stats.UnknownAttributes["a_brand_new_field"] != 1 {
		t.Errorf("UnknownAttributes = %v, want a_brand_new_field counted", stats.UnknownAttributes)
	}
	if stats.Oversized != 1 || got[0].Attributes["model"] != "" {
		t.Errorf("oversized model value was kept (Oversized=%d)", stats.Oversized)
	}
	if got[0].PromptLength != 18 {
		t.Errorf("PromptLength = %d, want 18", got[0].PromptLength)
	}
}

func TestFlattenLogsSortsEventsIntoKeptIgnoredUnknown(t *testing.T) {
	req := logsRequest(
		&logsv1.LogRecord{Attributes: []*commonv1.KeyValue{strAttr("event.name", "api_request")}},
		&logsv1.LogRecord{EventName: "claude_code.api_error"},
		&logsv1.LogRecord{Body: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: "claude_code.plugin_loaded"}}},
		&logsv1.LogRecord{Attributes: []*commonv1.KeyValue{strAttr("event.name", "future_event")}},
		&logsv1.LogRecord{},
	)

	got, stats := FlattenLogs(req, realReceivedAt)

	if len(got) != 2 || got[0].Name != "api_request" || got[1].Name != "api_error" {
		t.Errorf("kept = %v, want [api_request api_error]", eventNames(got))
	}
	if stats.Ignored["plugin_loaded"] != 1 {
		t.Errorf("Ignored = %v, want plugin_loaded=1", stats.Ignored)
	}
	if stats.Unknown["future_event"] != 1 || stats.Unknown[UnnamedEvent] != 1 {
		t.Errorf("Unknown = %v, want future_event=1 and %s=1", stats.Unknown, UnnamedEvent)
	}
}

func TestEventNumbers(t *testing.T) {
	tests := []struct {
		name         string
		attrs        []*commonv1.KeyValue
		wantMicros   int64
		wantTokens   int64
		wantRejected int
	}{
		{
			name:       "numbers sent as strings",
			attrs:      []*commonv1.KeyValue{strAttr("cost_usd_micros", "237163"), strAttr("input_tokens", "12")},
			wantMicros: 237163, wantTokens: 12,
		},
		{
			name:       "numbers sent as ints and doubles",
			attrs:      []*commonv1.KeyValue{intAttr("cost_usd_micros", 5), doubleAttr("input_tokens", 7)},
			wantMicros: 5, wantTokens: 7,
		},
		{
			name:       "cost_usd fallback when micros missing",
			attrs:      []*commonv1.KeyValue{strAttr("cost_usd", "0.2371634")},
			wantMicros: 237163,
		},
		{
			name:         "invalid numbers are rejected, not guessed",
			attrs:        []*commonv1.KeyValue{strAttr("input_tokens", "abc"), strAttr("output_tokens", "-5"), doubleAttr("cache_read_tokens", 1.5)},
			wantRejected: 3,
		},
		{
			name:  "negative and NaN cost_usd are ignored",
			attrs: []*commonv1.KeyValue{doubleAttr("cost_usd", math.NaN())},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			attrs := append([]*commonv1.KeyValue{strAttr("event.name", "api_request")}, tc.attrs...)
			got, stats := FlattenLogs(logsRequest(&logsv1.LogRecord{Attributes: attrs}), realReceivedAt)
			if len(got) != 1 {
				t.Fatalf("kept %d events, want 1", len(got))
			}
			if got[0].CostMicros != tc.wantMicros || got[0].InputTokens != tc.wantTokens {
				t.Errorf("CostMicros=%d InputTokens=%d, want %d %d", got[0].CostMicros, got[0].InputTokens, tc.wantMicros, tc.wantTokens)
			}
			if stats.Rejected != tc.wantRejected {
				t.Errorf("Rejected = %d, want %d", stats.Rejected, tc.wantRejected)
			}
		})
	}
}

func TestIdentity(t *testing.T) {
	tests := []struct {
		name  string
		attrs map[string]string
		want  string
	}{
		{name: "email is normalised", attrs: map[string]string{"user.email": "  Dev@Example.COM "}, want: testEmail},
		{name: "account fallback", attrs: map[string]string{"user.account_uuid": "abc"}, want: "account:abc"},
		{name: "nothing known", attrs: map[string]string{}, want: unknownUser},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := identity(tc.attrs).UserKey; got != tc.want {
				t.Errorf("UserKey = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadingTime(t *testing.T) {
	recv := realReceivedAt
	tests := []struct {
		name        string
		primary     uint64
		fallback    uint64
		want        time.Time
		wantSuspect bool
	}{
		{name: "primary used", primary: ns(recv.Add(-time.Minute)), want: recv.Add(-time.Minute)},
		{name: "fallback used", fallback: ns(recv.Add(-time.Second)), want: recv.Add(-time.Second)},
		{name: "missing uses receive time", want: recv, wantSuspect: true},
		{name: "far future is suspect", primary: ns(recv.Add(48 * time.Hour)), want: recv.Add(48 * time.Hour), wantSuspect: true},
		{name: "far past is suspect", primary: ns(recv.Add(-48 * time.Hour)), want: recv.Add(-48 * time.Hour), wantSuspect: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, suspect := readingTime(tc.primary, tc.fallback, recv)
			if !got.Equal(tc.want) || suspect != tc.wantSuspect {
				t.Errorf("readingTime() = %v, %v; want %v, %v", got, suspect, tc.want, tc.wantSuspect)
			}
		})
	}
}

func TestFlattenMetricsRejectsBadPoints(t *testing.T) {
	sum := func(monotonic bool, points ...*metricsv1.NumberDataPoint) *metricsv1.Metric {
		return &metricsv1.Metric{Name: "claude_code.cost.usage", Data: &metricsv1.Metric_Sum{Sum: &metricsv1.Sum{
			AggregationTemporality: metricsv1.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA,
			IsMonotonic:            monotonic,
			DataPoints:             points,
		}}}
	}
	point := func(v float64) *metricsv1.NumberDataPoint {
		return &metricsv1.NumberDataPoint{
			TimeUnixNano: ns(realReceivedAt),
			Value:        &metricsv1.NumberDataPoint_AsDouble{AsDouble: v},
		}
	}
	req := &colmetrics.ExportMetricsServiceRequest{ResourceMetrics: []*metricsv1.ResourceMetrics{{
		ScopeMetrics: []*metricsv1.ScopeMetrics{{Metrics: []*metricsv1.Metric{
			sum(true, point(1.5), point(math.NaN()), point(math.Inf(1)), point(-1)),
			sum(false, point(-1)), // a non-monotonic sum may go down
			{Name: "claude_code.some_histogram", Data: &metricsv1.Metric_Histogram{Histogram: &metricsv1.Histogram{}}},
		}}},
	}}}

	got, stats := FlattenMetrics(req, realReceivedAt)

	if len(got) != 2 || got[0].Value != 1.5 || got[1].Value != -1 {
		t.Errorf("kept values = %v, want [1.5 -1]", metricValues(got))
	}
	if stats.Rejected != 3 {
		t.Errorf("Rejected = %d, want 3 (NaN, +Inf, negative monotonic)", stats.Rejected)
	}
	if stats.Unknown["claude_code.some_histogram:unsupported_type"] != 1 {
		t.Errorf("Unknown = %v, want the histogram reported", stats.Unknown)
	}
}

// --- helpers ---

func loadJSON(t *testing.T, path string, m proto.Message) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := protojson.Unmarshal(data, m); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func assertRealIdentity(t *testing.T, id Identity) {
	t.Helper()
	if id.UserKey != testEmail || id.Plan != "team" || id.SeatType != "standard" {
		t.Errorf("identity = %+v, want user %s on team/standard", id, testEmail)
	}
}

func assertNoUnknowns(t *testing.T, stats Stats) {
	t.Helper()
	if len(stats.Unknown) != 0 || len(stats.UnknownAttributes) != 0 {
		t.Errorf("unexpected unknowns: events/types=%v attributes=%v; add them to an allowlist on purpose",
			stats.Unknown, stats.UnknownAttributes)
	}
}

// assertNoContent fails if any stored row carries a content field or the
// redaction marker that stands in for content.
func assertNoContent(t *testing.T, events []Event) {
	t.Helper()
	data, err := json.Marshal(events)
	if err != nil {
		t.Fatalf("marshal rows: %v", err)
	}
	for _, banned := range []string{`"prompt"`, `"prompt_text"`, `"response"`, `"tool_parameters"`, "REDACTED"} {
		if strings.Contains(string(data), banned) {
			t.Errorf("stored rows contain %s", banned)
		}
	}
}

func logsRequest(records ...*logsv1.LogRecord) *collogs.ExportLogsServiceRequest {
	return &collogs.ExportLogsServiceRequest{ResourceLogs: []*logsv1.ResourceLogs{{
		ScopeLogs: []*logsv1.ScopeLogs{{LogRecords: records}},
	}}}
}

func strAttr(k, v string) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: k, Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: v}}}
}

func intAttr(k string, v int64) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: k, Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_IntValue{IntValue: v}}}
}

func doubleAttr(k string, v float64) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: k, Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_DoubleValue{DoubleValue: v}}}
}

func ns(t time.Time) uint64 { return uint64(t.UnixNano()) }

func eventNames(events []Event) []string {
	var names []string
	for _, e := range events {
		names = append(names, e.Name)
	}
	return names
}

func metricValues(metrics []Metric) []float64 {
	var values []float64
	for _, m := range metrics {
		values = append(values, m.Value)
	}
	return values
}
