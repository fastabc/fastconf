// Package feature evaluates configuration-backed feature flags using ordered targets and
// deterministic percentage rollouts, without a remote service.
package feature

import (
	"crypto/sha256"
	"encoding/binary"
)

// EvalContext supplies request attributes for targeting and rollout hashing.
type EvalContext map[string]string

// Rule is a configuration-backed flag with defaults, targets and rollouts.
type Rule struct {
	// Key identifies this rule (e.g. "features.darkMode") and salts rollout
	// bucket hashing so independent flags do not share identical user cohorts.
	// When evaluated via Eval(rules, key, ...), an empty Key defaults to key.
	Key string `json:"key,omitempty" yaml:"key,omitempty"`
	// Default is the value returned when no Target / Rollout matches.
	Default any `json:"default" yaml:"default"`
	// Targets are deterministic equality matches evaluated in order.
	// The first Target whose When clauses all match wins.
	Targets []Target `json:"targets,omitempty" yaml:"targets,omitempty"`
	// Rollouts evaluate in order after Targets. A request lands in a
	// rollout bucket when HashKey is present in ctx and its hash
	// modulo 100 falls below Percent.
	Rollouts []Rollout `json:"rollouts,omitempty" yaml:"rollouts,omitempty"`
}

// Target matches when every key in When is present in the evaluation context
// with the same value. A missing key differs from a present empty string.
// An empty When never matches.
type Target struct {
	When  map[string]string `json:"when" yaml:"when"`
	Value any               `json:"value" yaml:"value"`
}

// Rollout deterministically buckets a context attribute into a 0-99 space. When HashKey is missing
// from ctx the rollout is skipped (it cannot decide deterministically without an anchor).
type Rollout struct {
	Percent int    `json:"percent" yaml:"percent"`
	HashKey string `json:"hashKey" yaml:"hashKey"`
	Value   any    `json:"value" yaml:"value"`
}

// Evaluate returns Value for the first matching Target or Rollout, or Default when nothing
// matches. Rollouts occupy cumulative percentage ranges in declaration order ([0, p1),
// [p1, p1+p2), ...) and salt the hash with Rule.Key so independent flags do not share
// identical rollout cohorts.
func (r Rule) Evaluate(ctx EvalContext) any {
	for _, t := range r.Targets {
		if matches(t.When, ctx) {
			return t.Value
		}
	}
	var (
		cursor     int
		lastKey    string
		lastBucket int
		hasBucket  bool
	)
	for _, ro := range r.Rollouts {
		if ro.HashKey == "" || ro.Percent <= 0 {
			continue
		}
		anchor, ok := ctx[ro.HashKey]
		if !ok || anchor == "" {
			continue
		}
		next := min(cursor+ro.Percent, 100)
		var b int
		if hasBucket && ro.HashKey == lastKey {
			b = lastBucket
		} else {
			b = bucketOf(r.Key, anchor)
			lastKey, lastBucket, hasBucket = ro.HashKey, b, true
		}
		if b >= cursor && b < next {
			return ro.Value
		}
		cursor = next
		if cursor >= 100 {
			break
		}
	}
	return r.Default
}

// matches requires a non-empty target whose attributes all match the context.
func matches(want, have EvalContext) bool {
	if len(want) == 0 {
		return false
	}
	for k, v := range want {
		if got, ok := have[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// bucketOf hashes (ruleKey, anchor) into [0, 99]. Salting with ruleKey ensures
// distinct feature flags roll out to independent cohorts.
func bucketOf(ruleKey, anchor string) int {
	need := len(anchor)
	if ruleKey != "" {
		need += len(ruleKey) + 1
	}
	var sum [sha256.Size]byte
	if need <= 256 {
		var buf [256]byte
		n := 0
		if ruleKey != "" {
			n += copy(buf[n:], ruleKey)
			buf[n] = 0
			n++
		}
		n += copy(buf[n:], anchor)
		sum = sha256.Sum256(buf[:n])
	} else {
		h := sha256.New()
		if ruleKey != "" {
			_, _ = h.Write([]byte(ruleKey))
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(anchor))
		h.Sum(sum[:0])
	}
	return int(binary.BigEndian.Uint64(sum[:8]) % 100)
}

// Eval evaluates a named rule, returning def when the key is missing.
// When the matched Rule has an empty Key, key is used as its rollout hash salt.
func Eval(rules map[string]Rule, key string, ctx EvalContext, def any) any {
	if rules == nil {
		return def
	}
	r, ok := rules[key]
	if !ok {
		return def
	}
	if r.Key == "" {
		r.Key = key
	}
	return r.Evaluate(ctx)
}
