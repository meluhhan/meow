// Package rows turns decoded Claude Code OTLP requests into flat,
// privacy-safe rows ready for storage.
//
// Privacy is enforced by allowlists, not denylists. Only known attribute keys
// survive and only known event names are kept. Anything new is counted in
// Stats but never stored, so a future Claude Code release cannot leak prompt
// or code text through this package.
package rows

import "time"

// SchemaVersion is written on every row. Bump it when a row's shape changes,
// so stored data can be read back correctly.
const SchemaVersion = 1

// maxSkew is how far a reading's own timestamp may differ from the time it
// was received before the row is flagged as having an untrustworthy time.
const maxSkew = 24 * time.Hour

// maxValueLen caps stored attribute values. Longer values are dropped, since
// no legitimate label is that long and long text could be content.
const maxValueLen = 256

// unknownUser is the UserKey of a row with neither an email nor an account.
const unknownUser = "unknown"

// Identity says who produced a row.
type Identity struct {
	// UserKey is the lowercased email, else "account:<uuid>", else "unknown".
	UserKey        string `json:"user_key"`
	UserEmail      string `json:"user_email,omitempty"`
	AccountUUID    string `json:"account_uuid,omitempty"`
	OrganizationID string `json:"organization_id,omitempty"`
	// Plan and SeatType are the Claude subscription, e.g. "team", "standard".
	Plan      string `json:"plan,omitempty"`
	SeatType  string `json:"seat_type,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// Metric is one metric data point.
type Metric struct {
	SchemaVersion int     `json:"schema_version"`
	DedupeKey     string  `json:"dedupe_key"`
	Name          string  `json:"name"`
	Value         float64 `json:"value"`
	// Temporality is "delta", "cumulative", "unspecified" or "gauge".
	Temporality string    `json:"temporality"`
	StartTime   time.Time `json:"start_time,omitzero"`
	Time        time.Time `json:"time"`
	ReceivedAt  time.Time `json:"received_at"`
	// TimeSuspect is set when Time was missing or far from ReceivedAt.
	TimeSuspect bool `json:"time_suspect,omitempty"`
	Identity
	Attributes map[string]string `json:"attributes,omitempty"`
	Resource   map[string]string `json:"resource,omitempty"`
}

// Event is one Claude Code event, such as an API request or a tool decision.
type Event struct {
	SchemaVersion int       `json:"schema_version"`
	DedupeKey     string    `json:"dedupe_key"`
	Name          string    `json:"name"`
	Time          time.Time `json:"time"`
	ReceivedAt    time.Time `json:"received_at"`
	TimeSuspect   bool      `json:"time_suspect,omitempty"`
	Sequence      int64     `json:"sequence,omitempty"`
	Identity

	// Numeric fields. Zero means absent or zero; SQL treats both alike.
	InputTokens         int64 `json:"input_tokens,omitempty"`
	OutputTokens        int64 `json:"output_tokens,omitempty"`
	CacheReadTokens     int64 `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64 `json:"cache_creation_tokens,omitempty"`
	// Cache writes split by cache lifetime (1 hour vs 5 minutes).
	CacheCreation1hTokens int64 `json:"cache_creation_1h_tokens,omitempty"`
	CacheCreation5mTokens int64 `json:"cache_creation_5m_tokens,omitempty"`
	// ContextWindowSize is the model's maximum context, e.g. 1,000,000.
	ContextWindowSize int64 `json:"context_window_size,omitempty"`
	CostMicros        int64 `json:"cost_micros,omitempty"`
	DurationMS        int64 `json:"duration_ms,omitempty"`
	TTFTMS            int64 `json:"ttft_ms,omitempty"`
	ToolInputBytes    int64 `json:"tool_input_bytes,omitempty"`
	ToolResultBytes   int64 `json:"tool_result_bytes,omitempty"`
	PromptLength      int64 `json:"prompt_length,omitempty"`
	ResponseLength    int64 `json:"response_length,omitempty"`
	StatusCode        int64 `json:"status_code,omitempty"`
	Attempt           int64 `json:"attempt,omitempty"`

	Attributes map[string]string `json:"attributes,omitempty"`
	Resource   map[string]string `json:"resource,omitempty"`
}

// Stats describes what flattening kept and what it left out. Unknown and
// UnknownAttributes are the early warning that Claude Code changed.
type Stats struct {
	// Kept is the number of rows produced.
	Kept int
	// Ignored counts known, deliberately skipped events by name.
	Ignored map[string]int
	// Unknown counts unrecognised events and metric types by name.
	Unknown map[string]int
	// UnknownAttributes counts attribute keys not on any list, by key.
	UnknownAttributes map[string]int
	// Rejected counts readings with invalid values, such as NaN.
	Rejected int
	// Oversized counts attribute values dropped for exceeding maxValueLen.
	Oversized int
}

func newStats() Stats {
	return Stats{
		Ignored:           map[string]int{},
		Unknown:           map[string]int{},
		UnknownAttributes: map[string]int{},
	}
}
