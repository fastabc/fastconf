package feature_test

import (
	"testing"

	"github.com/fastabc/fastconf/feature"
)

func TestRule_DefaultWhenNoMatch(t *testing.T) {
	r := feature.Rule{Default: false}
	if v := r.Evaluate(feature.EvalContext{"region": "us"}); v != false {
		t.Fatalf("got %v", v)
	}
}

func TestRule_TargetWins(t *testing.T) {
	r := feature.Rule{
		Default: false,
		Targets: []feature.Target{
			{When: feature.EvalContext{"region": "eu-west"}, Value: true},
		},
	}
	if v := r.Evaluate(feature.EvalContext{"region": "eu-west"}); v != true {
		t.Fatalf("eu-west should match: got %v", v)
	}
	if v := r.Evaluate(feature.EvalContext{"region": "us"}); v != false {
		t.Fatalf("us should fall through to default: got %v", v)
	}
}

func TestRule_TargetOrderFirstMatchWins(t *testing.T) {
	r := feature.Rule{
		Default: "x",
		Targets: []feature.Target{
			{When: feature.EvalContext{"tier": "gold"}, Value: "g"},
			{When: feature.EvalContext{"tier": "gold"}, Value: "g2"},
		},
	}
	if v := r.Evaluate(feature.EvalContext{"tier": "gold"}); v != "g" {
		t.Fatalf("first match must win: got %v", v)
	}
}

func TestRule_TargetRequiresPresentAttribute(t *testing.T) {
	r := feature.Rule{
		Default: false,
		Targets: []feature.Target{{When: feature.EvalContext{"tier": ""}, Value: true}},
	}
	for _, tc := range []struct {
		name string
		ctx  feature.EvalContext
		want bool
	}{
		{"nil context", nil, false},
		{"missing attribute", feature.EvalContext{"region": "eu"}, false},
		{"present empty attribute", feature.EvalContext{"tier": ""}, true},
		{"different attribute", feature.EvalContext{"tier": "gold"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := r.Evaluate(tc.ctx); got != tc.want {
				t.Fatalf("Evaluate(%v) = %v; want %v", tc.ctx, got, tc.want)
			}
		})
	}
}

func TestRule_RolloutBucket(t *testing.T) {
	r := feature.Rule{
		Default:  false,
		Rollouts: []feature.Rollout{{Percent: 50, HashKey: "user.id", Value: true}},
	}
	hits := 0
	for i := 0; i < 1000; i++ {
		// crude distribution check: ~50% of users fall in
		anchor := []byte{byte(i % 256), byte(i / 256)}
		if v := r.Evaluate(feature.EvalContext{"user.id": string(anchor)}); v == true {
			hits++
		}
	}
	if hits < 400 || hits > 600 {
		t.Fatalf("rollout distribution outside tolerance: %d/1000", hits)
	}
}

func TestRule_RolloutZeroAndHundred(t *testing.T) {
	zero := feature.Rule{Default: false, Rollouts: []feature.Rollout{{Percent: 0, HashKey: "u", Value: true}}}
	full := feature.Rule{Default: false, Rollouts: []feature.Rollout{{Percent: 100, HashKey: "u", Value: true}}}
	if zero.Evaluate(feature.EvalContext{"u": "x"}) != false {
		t.Fatalf("percent=0 should always miss")
	}
	if full.Evaluate(feature.EvalContext{"u": "x"}) != true {
		t.Fatalf("percent=100 should always hit")
	}
}

func TestRule_RolloutMissingAnchor(t *testing.T) {
	r := feature.Rule{
		Default:  "def",
		Rollouts: []feature.Rollout{{Percent: 50, HashKey: "user.id", Value: "on"}},
	}
	if v := r.Evaluate(feature.EvalContext{}); v != "def" {
		t.Fatalf("missing anchor should skip rollout: got %v", v)
	}
}

func TestEval_MissingKeyReturnsDefault(t *testing.T) {
	rules := map[string]feature.Rule{"a": {Default: 1}}
	if v := feature.Eval(rules, "b", feature.EvalContext{}, "fallback"); v != "fallback" {
		t.Fatalf("missing key should return def: got %v", v)
	}
}

func TestRule_CumulativeMultiRolloutAndKeySalt(t *testing.T) {
	r := feature.Rule{
		Key:     "exp.ab",
		Default: "control",
		Rollouts: []feature.Rollout{
			{Percent: 30, HashKey: "u", Value: "A"},
			{Percent: 30, HashKey: "u", Value: "B"},
		},
	}
	counts := map[any]int{}
	for i := range 1000 {
		anchor := string([]byte{byte(i % 256), byte(i / 256)})
		counts[r.Evaluate(feature.EvalContext{"u": anchor})]++
	}
	if counts["A"] < 220 || counts["B"] < 220 || counts["control"] < 300 {
		t.Fatalf("unexpected cumulative distribution: %+v", counts)
	}

	r1 := feature.Rule{Key: "flag.one", Default: false, Rollouts: []feature.Rollout{{Percent: 20, HashKey: "u", Value: true}}}
	r2 := feature.Rule{Key: "flag.two", Default: false, Rollouts: []feature.Rollout{{Percent: 20, HashKey: "u", Value: true}}}
	same := 0
	for i := range 500 {
		anchor := string([]byte{byte(i % 256), byte(i / 256)})
		if r1.Evaluate(feature.EvalContext{"u": anchor}) == r2.Evaluate(feature.EvalContext{"u": anchor}) {
			same++
		}
	}
	if same == 500 {
		t.Fatal("distinct rule keys produced identical cohorts")
	}

	rules := map[string]feature.Rule{
		"flag.alpha": {Default: false, Rollouts: []feature.Rollout{{Percent: 20, HashKey: "u", Value: true}}},
		"flag.beta":  {Default: false, Rollouts: []feature.Rollout{{Percent: 20, HashKey: "u", Value: true}}},
	}
	sameMap := 0
	for i := range 500 {
		anchor := string([]byte{byte(i % 256), byte(i / 256)})
		ctx := feature.EvalContext{"u": anchor}
		if feature.Eval(rules, "flag.alpha", ctx, false) == feature.Eval(rules, "flag.beta", ctx, false) {
			sameMap++
		}
	}
	if sameMap == 500 {
		t.Fatal("Eval with empty Rule.Key did not salt by map key")
	}
}
