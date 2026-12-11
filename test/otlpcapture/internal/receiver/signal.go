package receiver

import (
	"slices"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"

	"claudetrack/otlpcapture/internal/rows"
)

// signal describes one OTLP signal type the receiver accepts.
type signal struct {
	// name is the OTLP signal name, used in logs and fixture filenames.
	name string
	// path is the OTLP/HTTP path the exporter posts to.
	path string
	// newRequest and newResponse return empty export messages.
	newRequest  func() proto.Message
	newResponse func() proto.Message
	// itemNames lists the distinct metric or event names in a request.
	itemNames func(proto.Message) []string
}

// signals are the OTLP signals Claude Code and Cowork send that the pipeline
// uses. Traces are not needed, so /v1/traces is not served.
var signals = []signal{
	{
		name:        "metrics",
		path:        "/v1/metrics",
		newRequest:  func() proto.Message { return &colmetrics.ExportMetricsServiceRequest{} },
		newResponse: func() proto.Message { return &colmetrics.ExportMetricsServiceResponse{} },
		itemNames:   metricNames,
	},
	{
		name:        "logs",
		path:        "/v1/logs",
		newRequest:  func() proto.Message { return &collogs.ExportLogsServiceRequest{} },
		newResponse: func() proto.Message { return &collogs.ExportLogsServiceResponse{} },
		itemNames:   eventNames,
	},
}

// metricNames returns the sorted, distinct metric names in a metrics request.
func metricNames(m proto.Message) []string {
	req, ok := m.(*colmetrics.ExportMetricsServiceRequest)
	if !ok {
		return nil
	}
	var names []string
	for _, rm := range req.GetResourceMetrics() {
		for _, sm := range rm.GetScopeMetrics() {
			for _, metric := range sm.GetMetrics() {
				names = append(names, metric.GetName())
			}
		}
	}
	return sortedUnique(names)
}

// eventNames returns the sorted, distinct event names in a logs request.
func eventNames(m proto.Message) []string {
	req, ok := m.(*collogs.ExportLogsServiceRequest)
	if !ok {
		return nil
	}
	var names []string
	for _, rl := range req.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, rec := range sl.GetLogRecords() {
				names = append(names, rows.EventName(rec))
			}
		}
	}
	return sortedUnique(names)
}

func sortedUnique(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}
