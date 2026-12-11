package rows

import (
	"math"
	"strconv"
	"strings"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
)

// commonKV shortens a long OTLP type name in signatures.
type commonKV = commonv1.KeyValue

// eventPrefix is stripped from event names so "claude_code.api_request"
// and "api_request" are the same event.
const eventPrefix = "claude_code."

// UnnamedEvent is the name reported for a log record without one.
const UnnamedEvent = "(unnamed)"

// keptEvents are the events the pipeline stores.
var keptEvents = map[string]bool{
	"api_error":          true,
	"api_request":        true,
	"assistant_response": true, // lengths only; text is never kept
	"compaction":         true,
	"tool_decision":      true,
	"tool_result":        true,
	"user_prompt":        true, // lengths only; text is never kept
}

// ignoredEvents are known events with no value for usage analysis.
var ignoredEvents = map[string]bool{
	"hook_execution_complete":   true,
	"hook_execution_start":      true,
	"hook_registered":           true,
	"managed_settings_resolved": true,
	"mcp_server_connection":     true,
	"plugin_loaded":             true,
}

// FlattenLogs turns a logs export request into one Event per kept log
// record. Ignored and unknown events are counted in Stats, never stored.
func FlattenLogs(req *collogs.ExportLogsServiceRequest, receivedAt time.Time) ([]Event, Stats) {
	stats := newStats()
	var out []Event
	for _, rl := range req.GetResourceLogs() {
		resAttrs := rl.GetResource().GetAttributes()
		resource := resourceLabels(resAttrs)
		for _, sl := range rl.GetScopeLogs() {
			for _, rec := range sl.GetLogRecords() {
				name := EventName(rec)
				switch {
				case ignoredEvents[name]:
					stats.Ignored[name]++
				case !keptEvents[name]:
					stats.Unknown[name]++
				default:
					out = append(out, eventRow(name, rec, resAttrs, resource, receivedAt, &stats))
				}
			}
		}
	}
	stats.Kept = len(out)
	return out, stats
}

// EventName returns a log record's event name without the "claude_code."
// prefix. It reads, in order: the event_name field, the "event.name"
// attribute, then a string body. Real Claude Code records leave
// event_name empty and set the attribute.
func EventName(rec *logsv1.LogRecord) string {
	name := rec.GetEventName()
	if name == "" {
		for _, attr := range rec.GetAttributes() {
			if attr.GetKey() == "event.name" {
				name = attr.GetValue().GetStringValue()
				break
			}
		}
	}
	if name == "" {
		name = rec.GetBody().GetStringValue()
	}
	if name == "" {
		return UnnamedEvent
	}
	return strings.TrimPrefix(name, eventPrefix)
}

func eventRow(name string, rec *logsv1.LogRecord, resAttrs []*commonKV, resource map[string]string,
	receivedAt time.Time, stats *Stats) Event {
	attrs := attrMap(resAttrs, rec.GetAttributes())
	t, suspect := readingTime(rec.GetTimeUnixNano(), rec.GetObservedTimeUnixNano(), receivedAt)
	if suspect {
		// Fall back to the ISO timestamp Claude Code also sends.
		if parsed, err := time.Parse(time.RFC3339Nano, attrs["event.timestamp"]); err == nil {
			t, suspect = readingTime(uint64(parsed.UnixNano()), 0, receivedAt)
		}
	}

	row := Event{
		SchemaVersion: SchemaVersion,
		Name:          name,
		Time:          t,
		ReceivedAt:    receivedAt.UTC(),
		TimeSuspect:   suspect,
		Identity:      identity(attrs),
		Attributes:    splitAttributes(attrs, isNumericKey, stats),
		Resource:      resource,
	}
	if seq, ok := parseInt(attrs["event.sequence"]); ok {
		row.Sequence = seq
	}
	for key, value := range attrs {
		if !isNumericKey(key) {
			continue
		}
		n, ok := parseInt(value)
		if !ok {
			stats.Rejected++
			continue
		}
		setNumber(&row, key, n)
	}
	if row.CostMicros == 0 {
		row.CostMicros = costMicrosFromUSD(attrs["cost_usd"])
	}
	row.DedupeKey = eventKey(&row)
	return row
}

// costMicrosFromUSD converts a cost in dollars to whole micro-dollars, for
// Claude Code versions that send cost_usd without cost_usd_micros. Invalid
// or negative input yields 0.
func costMicrosFromUSD(s string) int64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > math.MaxInt64/1e6 {
		return 0
	}
	return int64(math.Round(f * 1e6))
}

// numericFields maps attribute keys to the Event field they fill.
var numericFields = map[string]func(*Event) *int64{
	"input_tokens":             func(e *Event) *int64 { return &e.InputTokens },
	"output_tokens":            func(e *Event) *int64 { return &e.OutputTokens },
	"cache_read_tokens":        func(e *Event) *int64 { return &e.CacheReadTokens },
	"cache_creation_tokens":    func(e *Event) *int64 { return &e.CacheCreationTokens },
	"cache_creation_1h_tokens": func(e *Event) *int64 { return &e.CacheCreation1hTokens },
	"cache_creation_5m_tokens": func(e *Event) *int64 { return &e.CacheCreation5mTokens },
	"context_window_size":      func(e *Event) *int64 { return &e.ContextWindowSize },
	"cost_usd_micros":          func(e *Event) *int64 { return &e.CostMicros },
	"duration_ms":              func(e *Event) *int64 { return &e.DurationMS },
	"ttft_ms":                  func(e *Event) *int64 { return &e.TTFTMS },
	"tool_input_size_bytes":    func(e *Event) *int64 { return &e.ToolInputBytes },
	"tool_result_size_bytes":   func(e *Event) *int64 { return &e.ToolResultBytes },
	"prompt_length":            func(e *Event) *int64 { return &e.PromptLength },
	"response_length":          func(e *Event) *int64 { return &e.ResponseLength },
	"status_code":              func(e *Event) *int64 { return &e.StatusCode },
	"attempt":                  func(e *Event) *int64 { return &e.Attempt },
}

func isNumericKey(key string) bool {
	_, ok := numericFields[key]
	return ok
}

func setNumber(e *Event, key string, n int64) {
	if field, ok := numericFields[key]; ok {
		*field(e) = n
	}
}
