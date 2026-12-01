package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func loadFixture(t *testing.T, name string) *Ledger {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var l Ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	return &l
}

func TestFixturePartialRecall(t *testing.T) {
	rep, err := Solve(loadFixture(t, "partial_recall.json"), testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("partial recall fixture must be feasible: %+v", rep.Certificate)
	}
}

func TestFixtureSameTick(t *testing.T) {
	rep, err := Solve(loadFixture(t, "same_tick_allot_cancel.json"), testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("same-tick fixture must be feasible: %+v", rep.Certificate)
	}
}

func TestFixturePurposeMismatch(t *testing.T) {
	rep, err := Solve(loadFixture(t, "purpose_mismatch.json"), testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible || rep.Certificate == nil {
		t.Fatalf("purpose mismatch must be infeasible with a certificate: %+v", rep)
	}
}

func TestFixtureExpiredReuse(t *testing.T) {
	rep, err := Solve(loadFixture(t, "expired_reuse.json"), testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible || rep.Certificate == nil {
		t.Fatalf("expired reuse must be infeasible with a certificate: %+v", rep)
	}
}

func TestFixtureDisputedSplit(t *testing.T) {
	rep, err := Solve(loadFixture(t, "disputed_split.json"), testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("disputed split must be feasible: %+v", rep.Certificate)
	}
	if !rep.NonUnique {
		t.Fatal("a 6-unit split across two 5-unit lots has multiple histories")
	}
}
