package synth_test

import (
	"testing"

	"example.invalid/local-fixture/internal/ledger"
	"example.invalid/local-fixture/internal/synth"
)

// TestCrossEngineAgreement runs both engines over a family of generated
// ledgers and asserts feasibility and mandatory-lot verdicts agree. The flow
// witness is additionally re-checked through the exact-semantics validator.
func TestCrossEngineAgreement(t *testing.T) {
	shapes := []synth.Params{
		{Teams: 2, Purposes: 1, LotsPerPurpose: 1, MovesPerLot: 3, RecallsPerPurpose: 1, Unit: 1, AuditTick: 10000, DisputedFraction: 1},
		{Teams: 3, Purposes: 2, LotsPerPurpose: 1, MovesPerLot: 4, RecallsPerPurpose: 1, Unit: 1, AuditTick: 10000, DisputedFraction: 1},
		{Teams: 4, Purposes: 3, LotsPerPurpose: 1, MovesPerLot: 5, RecallsPerPurpose: 0, Unit: 1, AuditTick: 10000, DisputedFraction: 1},
		{Teams: 3, Purposes: 2, LotsPerPurpose: 1, MovesPerLot: 6, RecallsPerPurpose: 1, Unit: 2, AuditTick: 10000, DisputedFraction: 1},
	}
	opts := ledger.SolveOptions{MaxSolutions: 32, EnumStateCap: 300000}
	for idx, p := range shapes {
		l := synth.Generate(p)
		enumRep, err := ledger.Solve(l, cloneOpts(opts, "enumerator"))
		if err != nil {
			t.Fatalf("shape %d: enumerator error: %v", idx, err)
		}
		flowRep, err := ledger.Solve(l, cloneOpts(opts, "maxflow"))
		if err != nil {
			t.Fatalf("shape %d: flow error: %v", idx, err)
		}
		if enumRep.Feasible != flowRep.Feasible {
			t.Fatalf("shape %d: feasibility disagreement enum=%v flow=%v", idx, enumRep.Feasible, flowRep.Feasible)
		}
		if !enumRep.Feasible {
			continue
		}
		if err := ledger.ValidateWitness(l, flowRep.Witness); err != nil {
			t.Fatalf("shape %d: flow witness failed exact validation: %v", idx, err)
		}
		if err := ledger.ValidateWitness(l, enumRep.Witness); err != nil {
			t.Fatalf("shape %d: enum witness failed exact validation: %v", idx, err)
		}
		enumMand := mandatorySet(enumRep)
		flowMand := mandatorySet(flowRep)
		if !sameSet(enumMand, flowMand) {
			t.Fatalf("shape %d: mandatory disagreement enum=%v flow=%v", idx, enumMand, flowMand)
		}
	}
}

// TestInfeasibleExamples certifies the two canonical infeasibility fixtures.
func TestInfeasibleExamples(t *testing.T) {
	for name, l := range map[string]*ledger.Ledger{
		"purpose": synth.InfeasiblePurposeMismatch(),
		"expired": synth.InfeasibleExpiredReuse(),
	} {
		rep, err := ledger.Solve(l, ledger.DefaultSolveOptions())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if rep.Feasible || rep.Certificate == nil {
			t.Fatalf("%s: expected infeasible with certificate, got %+v", name, rep)
		}
		if rep.Certificate.Kind != "cut" && rep.Certificate.Kind != "timeGap" {
			t.Fatalf("%s: unknown certificate kind %q", name, rep.Certificate.Kind)
		}
	}
}

func cloneOpts(o ledger.SolveOptions, engine string) ledger.SolveOptions {
	o.ForceEngine = engine
	return o
}

func mandatorySet(r *ledger.Report) map[string]bool {
	out := map[string]bool{}
	for _, v := range r.MandatoryLots {
		if v.Mandatory {
			out[v.LotID] = true
		}
	}
	return out
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}
