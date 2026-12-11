package rows

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"time"
)

// keyBuilder builds a dedupe key from a row's identifying fields. The same
// reading always yields the same key, so a reading that Claude Code resends
// after a failed export is stored once in effect.
//
// ReceivedAt is never part of the key: it differs between retries.
type keyBuilder struct {
	buf []byte
}

func (b *keyBuilder) add(name, value string) {
	b.buf = strconv.AppendQuote(b.buf, name)
	b.buf = append(b.buf, '=')
	b.buf = strconv.AppendQuote(b.buf, value)
	b.buf = append(b.buf, ';')
}

func (b *keyBuilder) addInt(name string, v int64) {
	b.add(name, strconv.FormatInt(v, 10))
}

func (b *keyBuilder) addTime(name string, t time.Time) {
	b.addInt(name, t.UnixNano())
}

// addMap adds every entry of m in sorted key order.
func (b *keyBuilder) addMap(prefix string, m map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		b.add(prefix+k, m[k])
	}
}

func (b *keyBuilder) addIdentity(id Identity) {
	b.add("user", id.UserKey)
	b.add("org", id.OrganizationID)
	b.add("session", id.SessionID)
}

func (b *keyBuilder) sum() string {
	h := sha256.Sum256(b.buf)
	return hex.EncodeToString(h[:])
}

func metricKey(m *Metric) string {
	var b keyBuilder
	b.add("kind", "metric")
	b.add("name", m.Name)
	b.addTime("start", m.StartTime)
	b.addTime("time", m.Time)
	b.add("value", strconv.FormatFloat(m.Value, 'g', -1, 64))
	b.addIdentity(m.Identity)
	b.addMap("a.", m.Attributes)
	return b.sum()
}

func eventKey(e *Event) string {
	var b keyBuilder
	b.add("kind", "event")
	b.add("name", e.Name)
	b.addTime("time", e.Time)
	b.addInt("seq", e.Sequence)
	b.addIdentity(e.Identity)
	b.addMap("a.", e.Attributes)
	for _, n := range []int64{
		e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheCreationTokens,
		e.CacheCreation1hTokens, e.CacheCreation5mTokens, e.ContextWindowSize,
		e.CostMicros, e.DurationMS, e.ToolInputBytes, e.ToolResultBytes,
		e.PromptLength, e.ResponseLength, e.StatusCode, e.Attempt,
	} {
		b.addInt("n", n)
	}
	return b.sum()
}
