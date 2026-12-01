package ledger

import (
	"testing"
)

// opts returns enumerator-first options for deterministic small-ledger tests.
func testOpts() SolveOptions {
	return SolveOptions{MaxSolutions: 128, EnumStateCap: 500000}
}

// 1. Partial return: a recall naming a concrete lot may take back part of the
// credit; it reduces the balance but never extends validity.
func TestPartialRecall(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 10},
			{Seq: 2, AtTick: 5, Kind: KindRecall, Team: "red", RefLot: "L1",
				RefBatch: "B-1", Quantity: 4},
		},
		Balances: []FinalBalance{{Team: "red", Purpose: "alpha", Quantity: 6}},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("partial recall must be feasible: %+v", rep.Certificate)
	}
	if rep.Witness == nil || len(rep.Witness.Trace) != 2 {
		t.Fatal("witness must trace both events")
	}
	recall := rep.Witness.Trace[1]
	if recall.Kind != KindRecall || recall.Used[0].Quantity != 4 {
		t.Fatalf("partial recall not decomposed: %+v", recall)
	}
	if !rep.MandatoryLots[0].Mandatory {
		t.Fatal("the single lot must be mandatory")
	}
	// Force the block-exact engine too: both engines must solve this case.
	enumRep, err := Solve(l, SolveOptions{ForceEngine: "enumerator", MaxSolutions: 16, EnumStateCap: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if !enumRep.Feasible || enumRep.Engine != "enumerator" {
		t.Fatalf("enumerator must also solve partial recall: %+v engine=%s", enumRep.Certificate, enumRep.Engine)
	}
}

// 2. Over-recall is infeasible and produces an arithmetic time-gap certificate.
func TestOverRecallInfeasible(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 3},
			{Seq: 2, AtTick: 5, Kind: KindRecall, Team: "red", RefLot: "L1", Quantity: 8},
		},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible {
		t.Fatal("over-recall must be infeasible")
	}
	if rep.Certificate == nil {
		t.Fatal("infeasible ledger needs a verifiable certificate")
	}
	// The cut certificate embeds the independently checkable arithmetic gap.
	if rep.Certificate.Demand != 8 || rep.Certificate.Supply != 3 {
		t.Fatalf("certificate figures not independently checkable: %+v", rep.Certificate)
	}
	if rep.Certificate.Kind != "cut" && rep.Certificate.Kind != "timeGap" {
		t.Fatalf("want cut or timeGap certificate, got %s", rep.Certificate.Kind)
	}
	if len(rep.Certificate.CutEdges) == 0 && rep.Certificate.Kind == "cut" {
		t.Fatal("cut certificate must list crossing edges for re-verification")
	}
}

// 3. Same-tick allotment and cancellation: recorded order at one tick decides
// feasibility. The allot precedes the recall, so the recall can be honored.
func TestSameTickAllotAndCancel(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 7, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 7, ValidUntil: 200, Unit: 1, Quantity: 5},
			{Seq: 2, AtTick: 7, Kind: KindRecall, Team: "red", RefLot: "L1",
				RefBatch: "B-x", Quantity: 5},
		},
		Balances: []FinalBalance{{Team: "red", Purpose: "alpha", Quantity: 0}},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("same-tick allot-then-recall must be feasible: %+v", rep.Certificate)
	}
}

// 4. Same-tick move and allotment where the move depends on the new lot.
func TestSameTickAllotAndMove(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 9, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 9, ValidUntil: 200, Unit: 1, Quantity: 5},
			{Seq: 2, AtTick: 9, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 5, MovePurpose: "alpha"},
		},
		Balances: []FinalBalance{{Team: "blue", Purpose: "alpha", Quantity: 5}},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("same-tick allot-then-move must be feasible: %+v", rep.Certificate)
	}
}

// 5. Total credit is sufficient but the purpose does not match the demand.
func TestTotalEnoughButPurposeMismatch(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L-A",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 50},
			{Seq: 2, AtTick: 4, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 50, MovePurpose: "beta"},
		},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible {
		t.Fatal("purpose-mismatched move must be infeasible despite ample total credit")
	}
	if rep.Certificate == nil {
		t.Fatal("infeasible ledger needs a verifiable certificate")
	}
}

// 6. Reusing an expired authorization behind a correct-looking balance fails.
func TestExpiredReuseRejected(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L-E",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 10, Unit: 1, Quantity: 20},
			{Seq: 2, AtTick: 12, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 20, MovePurpose: "alpha"},
		},
		Balances: []FinalBalance{{Team: "blue", Purpose: "alpha", Quantity: 20}},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible {
		t.Fatal("move after expiry must be rejected")
	}
	if rep.Certificate == nil {
		t.Fatal("expected a gap/cut certificate for expired reuse")
	}
}

// 7. A move combining two lots inherits the earliest expiry, which then blocks
// a later move even though the longer-lived contributor would still be valid.
func TestInheritedEarliestExpiry(t *testing.T) {
	// L1 expires at 12, L2 expires at 40. A move at tick 5 combining both stamps
	// every moved piece with expiry 12; a further move at tick 20 is impossible.
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 12, Unit: 1, Quantity: 5},
			{Seq: 2, AtTick: 2, Kind: KindAllot, Team: "red", LotID: "L2",
				Purpose: "alpha", ValidFrom: 2, ValidUntil: 40, Unit: 1, Quantity: 5},
			{Seq: 3, AtTick: 5, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 8, MovePurpose: "alpha"},
			{Seq: 4, AtTick: 20, Kind: KindMove, Team: "blue", ToTeam: "green",
				Amount: 8, MovePurpose: "alpha"},
		},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible {
		t.Fatal("inherited earliest expiry must invalidate the late move")
	}
}

// 8. Missing source details admit multiple decompositions; the report must not
// present one witness as unique history, and must still identify mandatory lots.
func TestDisputedProvenanceNonUnique(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 5},
			{Seq: 2, AtTick: 2, Kind: KindAllot, Team: "red", LotID: "L2",
				Purpose: "alpha", ValidFrom: 2, ValidUntil: 200, Unit: 1, Quantity: 5},
			{Seq: 3, AtTick: 5, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 6, MovePurpose: "alpha"}, // no sources => disputed
		},
		Balances: []FinalBalance{
			{Team: "blue", Purpose: "alpha", Quantity: 6},
			{Team: "red", Purpose: "alpha", Quantity: 4},
		},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible {
		t.Fatalf("feasible split expected: %+v", rep.Certificate)
	}
	if !rep.NonUnique || rep.Stats.SolutionsFound < 2 {
		t.Fatalf("multiple decompositions must be reported, got nonUnique=%v count=%d",
			rep.NonUnique, rep.Stats.SolutionsFound)
	}
	// Both lots are optional: either alone could supply up to 5 of the 6, so the
	// 6-unit move cannot be served by one lot. Both are mandatory together.
	names := map[string]bool{}
	for _, v := range rep.MandatoryLots {
		names[v.LotID] = v.Mandatory
	}
	if !names["L1"] || !names["L2"] {
		t.Fatalf("both lots are needed for a 6-unit move, verdicts=%v", names)
	}
}

// 9. A recorded source hint is honored as a lower bound; a hint exceeding
// availability makes the ledger infeasible.
func TestSourceHintEnforced(t *testing.T) {
	good := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 5},
			{Seq: 2, AtTick: 2, Kind: KindAllot, Team: "red", LotID: "L2",
				Purpose: "alpha", ValidFrom: 2, ValidUntil: 200, Unit: 1, Quantity: 5},
			{Seq: 3, AtTick: 5, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 6, MovePurpose: "alpha",
				Sources: []SourceHint{{LotID: "L1", Quantity: 4}}},
		},
		Balances: []FinalBalance{
			{Team: "blue", Purpose: "alpha", Quantity: 6},
			{Team: "red", Purpose: "alpha", Quantity: 4},
		},
	}
	if rep, err := Solve(good, testOpts()); err != nil || !rep.Feasible {
		t.Fatalf("hinted ledger should be feasible: %v %+v", err, rep)
	}
	bad := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			good.Events[0], good.Events[1],
			{Seq: 3, AtTick: 5, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 6, MovePurpose: "alpha",
				Sources: []SourceHint{{LotID: "L1", Quantity: 6}}},
		},
		Balances: good.Balances,
	}
	rep, err := Solve(bad, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Feasible {
		t.Fatal("hint beyond L1's 5 units must be infeasible")
	}
}

// 10. Enumerator and max-flow engines agree on every small fixture (cross-check).
func TestEngineAgreement(t *testing.T) {
	// Identity-safe: each move has a single eligible lot.
	ledger := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 10},
			{Seq: 2, AtTick: 3, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 4, MovePurpose: "alpha"},
			{Seq: 3, AtTick: 6, Kind: KindRecall, Team: "blue", RefLot: "L1",
				RefBatch: "b", Quantity: 1},
		},
		Balances: []FinalBalance{
			{Team: "blue", Purpose: "alpha", Quantity: 3},
			{Team: "red", Purpose: "alpha", Quantity: 6},
		},
	}
	enumRep, err := Solve(ledger, SolveOptions{ForceEngine: "enumerator", MaxSolutions: 16, EnumStateCap: 100000})
	if err != nil {
		t.Fatal(err)
	}
	flowRep, err := Solve(ledger, SolveOptions{ForceEngine: "maxflow", MaxSolutions: 16, EnumStateCap: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if enumRep.Feasible != flowRep.Feasible {
		t.Fatalf("engine disagreement enum=%v flow=%v", enumRep.Feasible, flowRep.Feasible)
	}
	if flowRep.Engine != "maxflow" || enumRep.Engine != "enumerator" {
		t.Fatalf("engine labels wrong: %s vs %s", enumRep.Engine, flowRep.Engine)
	}
	// The flow witness must survive exact-semantics validation.
	if err := ValidateWitness(ledger, flowRep.Witness); err != nil {
		t.Fatalf("flow witness failed exact validation: %v", err)
	}
	for i := range enumRep.MandatoryLots {
		if enumRep.MandatoryLots[i].Mandatory != flowRep.MandatoryLots[i].Mandatory {
			t.Fatalf("mandatory disagreement on %s: enum=%v flow=%v",
				enumRep.MandatoryLots[i].LotID,
				enumRep.MandatoryLots[i].Mandatory, flowRep.MandatoryLots[i].Mandatory)
		}
	}
}

// 11. Minimum-unit indivisibility: a move needing an amount not expressible in
// the lot unit is rejected at validation, and heterogeneous units use the
// enumerator rather than the continuous flow relaxation.
func TestMinimumUnitIndivisibility(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 5, Quantity: 20},
			{Seq: 2, AtTick: 3, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 7, MovePurpose: "alpha"}, // not a multiple of unit 5
		},
	}
	if _, err := Solve(l, testOpts()); err == nil {
		t.Fatal("non-multiple move amount must fail static validation")
	}
	hetero := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 5, Quantity: 20},
			{Seq: 2, AtTick: 2, Kind: KindAllot, Team: "red", LotID: "L2",
				Purpose: "alpha", ValidFrom: 2, ValidUntil: 200, Unit: 2, Quantity: 8},
			{Seq: 3, AtTick: 4, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 7, MovePurpose: "alpha",
				Sources: []SourceHint{{LotID: "L2", Quantity: 2}}},
		},
		Balances: []FinalBalance{
			{Team: "blue", Purpose: "alpha", Quantity: 7},
			{Team: "red", Purpose: "alpha", Quantity: 21},
		},
	}
	rep, err := Solve(hetero, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Engine != "enumerator" {
		t.Fatalf("heterogeneous units require the enumerator, got %s", rep.Engine)
	}
	if !rep.Feasible {
		t.Fatalf("5+2 block split should be feasible: %+v", rep.Certificate)
	}
}

// 13. Regression: the lower-bound circulation must not push more than an event's
// fixed throughput through its move/recall task edge. A residual network that
// fails to subtract the lower bound would over-satisfy consecutive moves and
// produce a witness whose decomposed totals exceed the recorded amounts.
func TestFixedThroughputNotExceeded(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 10000,
		Events: []Event{
			{Seq: 1, AtTick: 5, Kind: KindAllot, Team: "t0", LotID: "L1",
				Purpose: "p", ValidFrom: 5, ValidUntil: 10100, Unit: 2, Quantity: 20},
			{Seq: 2, AtTick: 10, Kind: KindMove, Team: "t0", ToTeam: "t1", Amount: 4, MovePurpose: "p"},
			{Seq: 3, AtTick: 15, Kind: KindMove, Team: "t1", ToTeam: "t0", Amount: 4, MovePurpose: "p"},
			{Seq: 4, AtTick: 20, Kind: KindMove, Team: "t0", ToTeam: "t0", Amount: 8, MovePurpose: "p"},
			{Seq: 5, AtTick: 25, Kind: KindMove, Team: "t0", ToTeam: "t1", Amount: 10, MovePurpose: "p"},
			{Seq: 6, AtTick: 30, Kind: KindMove, Team: "t1", ToTeam: "t0", Amount: 4, MovePurpose: "p"},
		},
		Balances: []FinalBalance{
			{Team: "t0", Purpose: "p", Quantity: 14},
			{Team: "t1", Purpose: "p", Quantity: 6},
		},
	}
	rep, err := Solve(l, SolveOptions{ForceEngine: "maxflow", MaxSolutions: 16, EnumStateCap: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible || rep.Witness == nil {
		t.Fatalf("expected feasible flow solution: %+v", rep)
	}
	for _, step := range rep.Witness.Trace {
		if step.Kind != KindMove {
			continue
		}
		var sum int64
		for _, u := range step.Used {
			sum += u.Quantity
		}
		if sum != step.Amount {
			t.Fatalf("move %d decomposed total %d exceeds recorded %d", step.Seq, sum, step.Amount)
		}
	}
	if err := ValidateWitness(l, rep.Witness); err != nil {
		t.Fatalf("exact validation must accept the flow witness: %v", err)
	}
}

// 12. The witness provenance chain links each move back to concrete lots.
func TestWitnessLineage(t *testing.T) {
	l := &Ledger{
		Synthetic: true, AuditTick: 100,
		Events: []Event{
			{Seq: 1, AtTick: 1, Kind: KindAllot, Team: "red", LotID: "L1",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 10},
			{Seq: 2, AtTick: 3, Kind: KindMove, Team: "red", ToTeam: "blue",
				Amount: 4, MovePurpose: "alpha"},
			{Seq: 3, AtTick: 4, Kind: KindMove, Team: "blue", ToTeam: "green",
				Amount: 4, MovePurpose: "alpha"},
		},
		Balances: []FinalBalance{
			{Team: "green", Purpose: "alpha", Quantity: 4},
			{Team: "red", Purpose: "alpha", Quantity: 6},
		},
	}
	rep, err := Solve(l, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Feasible || rep.Witness == nil {
		t.Fatal("feasible lineage expected")
	}
	for _, step := range rep.Witness.Trace {
		if step.Kind == KindMove && len(step.Used) == 0 {
			t.Fatalf("move step %d has no provenance picks", step.Seq)
		}
	}
	if len(rep.Witness.Surviving) != 2 {
		t.Fatalf("want two surviving blocks (red L1 and green L1), got %+v", rep.Witness.Surviving)
	}
}
