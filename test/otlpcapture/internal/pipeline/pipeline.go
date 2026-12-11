// Package pipeline connects the receiver to storage: it flattens each
// decoded request into rows and stores them durably.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"claudetrack/otlpcapture/internal/fixture"
	"claudetrack/otlpcapture/internal/receiver"
	"claudetrack/otlpcapture/internal/rows"
	"claudetrack/otlpcapture/internal/store"
)

// Table names in the store.
const (
	MetricsTable = "metrics"
	EventsTable  = "events"
)

// Tracker is a receiver.Sink that flattens requests and stores the rows.
type Tracker struct {
	store  *store.Store
	logger *slog.Logger
	// capture, if set, also keeps each raw request as a fixture. Failure
	// to capture is logged but never fails the request.
	capture *fixture.Store
}

var _ receiver.Sink = (*Tracker)(nil)

// NewTracker returns a Tracker writing to s. capture may be nil.
func NewTracker(s *store.Store, capture *fixture.Store, logger *slog.Logger) *Tracker {
	if logger == nil {
		logger = slog.Default()
	}
	return &Tracker{store: s, capture: capture, logger: logger}
}

// Accept flattens req and stores its rows. It returns an error only when
// the rows are not safely stored, so the client knows to retry.
func (t *Tracker) Accept(_ context.Context, req receiver.Request) error {
	var stats rows.Stats
	var err error
	switch msg := req.Message.(type) {
	case *colmetrics.ExportMetricsServiceRequest:
		var out []rows.Metric
		out, stats = rows.FlattenMetrics(msg, req.ReceivedAt)
		err = store.Append(t.store, MetricsTable, req.ReceivedAt, out)
	case *collogs.ExportLogsServiceRequest:
		var out []rows.Event
		out, stats = rows.FlattenLogs(msg, req.ReceivedAt)
		err = store.Append(t.store, EventsTable, req.ReceivedAt, out)
	default:
		return fmt.Errorf("unsupported message type %T", req.Message)
	}
	if err != nil {
		return fmt.Errorf("store %s rows: %w", req.Signal, err)
	}

	t.report(req.Signal, stats)
	t.keepFixture(req)
	return nil
}

// report logs flattening results. Anything unknown or rejected is a warning:
// it means Claude Code changed or sent bad data, and needs a look.
func (t *Tracker) report(signal string, stats rows.Stats) {
	log := t.logger.With("signal", signal, "kept", stats.Kept)
	if len(stats.Unknown) > 0 || len(stats.UnknownAttributes) > 0 || stats.Rejected > 0 || stats.Oversized > 0 {
		log.Warn("flattened with surprises",
			"unknown", stats.Unknown,
			"unknown_attributes", stats.UnknownAttributes,
			"rejected", stats.Rejected,
			"oversized", stats.Oversized)
		return
	}
	log.Debug("flattened", "ignored", stats.Ignored)
}

func (t *Tracker) keepFixture(req receiver.Request) {
	if t.capture == nil {
		return
	}
	decoded, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(req.Message)
	if err == nil {
		_, err = t.capture.Save(fixture.Record{
			Signal:     req.Signal,
			Format:     req.Format,
			Raw:        req.Raw,
			Decoded:    decoded,
			ReceivedAt: req.ReceivedAt,
		})
	}
	if err != nil {
		t.logger.Warn("capture fixture", "signal", req.Signal, "err", err)
	}
}
