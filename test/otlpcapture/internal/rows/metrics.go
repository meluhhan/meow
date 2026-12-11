package rows

import (
	"math"
	"time"

	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
)

// FlattenMetrics turns a metrics export request into one Metric per data
// point. Data points with invalid values are skipped and counted, never
// guessed at. receivedAt is when the request arrived.
func FlattenMetrics(req *colmetrics.ExportMetricsServiceRequest, receivedAt time.Time) ([]Metric, Stats) {
	stats := newStats()
	var out []Metric
	for _, rm := range req.GetResourceMetrics() {
		resAttrs := rm.GetResource().GetAttributes()
		resource := resourceLabels(resAttrs)
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				points, temporality, monotonic, ok := numberPoints(m)
				if !ok {
					stats.Unknown[m.GetName()+":unsupported_type"]++
					continue
				}
				for _, dp := range points {
					row, ok := metricRow(m.GetName(), dp, temporality, monotonic, resAttrs, resource, receivedAt, &stats)
					if !ok {
						stats.Rejected++
						continue
					}
					out = append(out, row)
				}
			}
		}
	}
	stats.Kept = len(out)
	return out, stats
}

// numberPoints returns a metric's data points if it is a sum or a gauge.
// Claude Code sends no histograms or summaries; any that appear are
// reported as unknown rather than misread.
func numberPoints(m *metricsv1.Metric) (points []*metricsv1.NumberDataPoint, temporality string, monotonic, ok bool) {
	switch data := m.GetData().(type) {
	case *metricsv1.Metric_Sum:
		return data.Sum.GetDataPoints(), temporalityName(data.Sum.GetAggregationTemporality()), data.Sum.GetIsMonotonic(), true
	case *metricsv1.Metric_Gauge:
		return data.Gauge.GetDataPoints(), "gauge", false, true
	default:
		return nil, "", false, false
	}
}

func temporalityName(t metricsv1.AggregationTemporality) string {
	switch t {
	case metricsv1.AggregationTemporality_AGGREGATION_TEMPORALITY_DELTA:
		return "delta"
	case metricsv1.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE:
		return "cumulative"
	default:
		return "unspecified"
	}
}

func metricRow(name string, dp *metricsv1.NumberDataPoint, temporality string, monotonic bool,
	resAttrs []*commonKV, resource map[string]string, receivedAt time.Time, stats *Stats) (Metric, bool) {
	value, ok := pointValue(dp)
	if !ok || (monotonic && value < 0) {
		return Metric{}, false
	}

	attrs := attrMap(resAttrs, dp.GetAttributes())
	t, suspect := readingTime(dp.GetTimeUnixNano(), 0, receivedAt)
	row := Metric{
		SchemaVersion: SchemaVersion,
		Name:          name,
		Value:         value,
		Temporality:   temporality,
		Time:          t,
		ReceivedAt:    receivedAt.UTC(),
		TimeSuspect:   suspect,
		Identity:      identity(attrs),
		Attributes:    splitAttributes(attrs, noNumbers, stats),
		Resource:      resource,
	}
	if start := dp.GetStartTimeUnixNano(); start != 0 {
		row.StartTime = time.Unix(0, int64(start)).UTC()
	}
	row.DedupeKey = metricKey(&row)
	return row, true
}

// pointValue returns a data point's value, rejecting NaN and infinities.
func pointValue(dp *metricsv1.NumberDataPoint) (float64, bool) {
	var v float64
	switch x := dp.GetValue().(type) {
	case *metricsv1.NumberDataPoint_AsDouble:
		v = x.AsDouble
	case *metricsv1.NumberDataPoint_AsInt:
		v = float64(x.AsInt)
	default:
		return 0, false
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func noNumbers(string) bool { return false }

// readingTime picks a reading's timestamp: the first non-zero of primary
// and fallback, else receivedAt. It reports the time as suspect when it had
// to fall back to receivedAt or when it is more than maxSkew away from it.
func readingTime(primary, fallback uint64, receivedAt time.Time) (time.Time, bool) {
	for _, ns := range []uint64{primary, fallback} {
		if ns != 0 && ns <= math.MaxInt64 {
			t := time.Unix(0, int64(ns)).UTC()
			d := t.Sub(receivedAt)
			return t, d > maxSkew || d < -maxSkew
		}
	}
	return receivedAt.UTC(), true
}
