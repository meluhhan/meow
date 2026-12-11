package rows

import (
	"math"
	"strconv"
	"strings"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
)

// keptAttributes are labels stored as-is in Attributes.
var keptAttributes = map[string]bool{
	"anthropic.provider": true,
	"cache_outcome":      true,
	"cache_ttl":          true,
	"canonical_model":    true,
	"decision":           true,
	"effort":             true,
	"language":           true,
	"model":              true,
	"permission_mode":    true,
	"query_source":       true,
	"request_id":         true,
	"source":             true,
	"speed":              true,
	"start_type":         true,
	"success":            true,
	"terminal.type":      true,
	"tool_name":          true,
	"tool_source":        true,
	"type":               true,
}

// resourceAttributes are resource labels stored in Resource.
var resourceAttributes = map[string]bool{
	"host.arch":       true,
	"os.type":         true,
	"os.version":      true,
	"service.name":    true,
	"service.version": true,
}

// droppedAttributes are known keys we deliberately never store: content
// (prompt, response), per-message ids we do not need, and values captured
// elsewhere. Listing them keeps them out of Stats.UnknownAttributes.
var droppedAttributes = map[string]bool{
	"anthropic.custom_base_url": true,
	"assistant_response":        true,
	"client_request_id":         true,
	"cost_usd":                  true, // cost_usd_micros is used instead
	"error":                     true, // free text; status_code is kept
	"event.name":                true,
	"event.sequence":            true,
	"event.timestamp":           true,
	"message.uuid":              true,
	"prompt":                    true,
	"prompt.id":                 true,
	"prompt_text":               true,
	"response":                  true,
	"tool_parameters":           true,
	"tool_use_id":               true,
	"user.account_id":           true,
	"user.id":                   true,
}

// attrMap flattens OTLP key-values into strings. Later lists override
// earlier ones, so pass resource attributes first and record ones last.
func attrMap(lists ...[]*commonv1.KeyValue) map[string]string {
	m := map[string]string{}
	for _, list := range lists {
		for _, kv := range list {
			if s, ok := stringify(kv.GetValue()); ok {
				m[kv.GetKey()] = s
			}
		}
	}
	return m
}

// stringify renders a scalar OTLP value as a string. Arrays, maps and bytes
// are not rendered: no label we keep uses them.
func stringify(v *commonv1.AnyValue) (string, bool) {
	switch x := v.GetValue().(type) {
	case *commonv1.AnyValue_StringValue:
		return x.StringValue, true
	case *commonv1.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10), true
	case *commonv1.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'g', -1, 64), true
	case *commonv1.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue), true
	default:
		return "", false
	}
}

// parseInt reads a whole number that Claude Code may send as a string, an
// int or a double. It rejects negatives, NaN, infinities and fractions
// that are not whole.
func parseInt(s string) (int64, bool) {
	if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
		return n, n >= 0
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > math.MaxInt64 || f != math.Trunc(f) {
		return 0, false
	}
	return int64(f), true
}

// identity extracts who produced a reading from its attributes.
func identity(attrs map[string]string) Identity {
	id := Identity{
		UserEmail:      strings.ToLower(strings.TrimSpace(attrs["user.email"])),
		AccountUUID:    strings.TrimSpace(attrs["user.account_uuid"]),
		OrganizationID: attrs["organization.id"],
		Plan:           attrs["anthropic.plan"],
		SeatType:       attrs["anthropic.seat_type"],
		SessionID:      attrs["session.id"],
	}
	switch {
	case id.UserEmail != "":
		id.UserKey = id.UserEmail
	case id.AccountUUID != "":
		id.UserKey = "account:" + id.AccountUUID
	default:
		id.UserKey = unknownUser
	}
	return id
}

// isIdentityKey reports whether key is consumed by identity.
func isIdentityKey(key string) bool {
	switch key {
	case "user.email", "user.account_uuid", "organization.id",
		"anthropic.plan", "anthropic.seat_type", "session.id":
		return true
	}
	return false
}

// splitAttributes sorts record attributes into kept labels, counting
// unknown keys and oversized values in stats. numeric reports keys the
// caller consumes as numbers; those are neither kept nor unknown.
func splitAttributes(attrs map[string]string, numeric func(string) bool, stats *Stats) map[string]string {
	kept := map[string]string{}
	for k, v := range attrs {
		switch {
		case keptAttributes[k]:
			if len(v) > maxValueLen {
				stats.Oversized++
				continue
			}
			kept[k] = v
		case isIdentityKey(k), resourceAttributes[k], droppedAttributes[k], numeric(k):
		default:
			stats.UnknownAttributes[k]++
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// resourceLabels returns the allowlisted resource attributes.
func resourceLabels(attrs []*commonv1.KeyValue) map[string]string {
	out := map[string]string{}
	for k, v := range attrMap(attrs) {
		if resourceAttributes[k] && len(v) <= maxValueLen {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
