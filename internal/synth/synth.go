// Package synth generates deterministic synthetic ledgers for scale testing.
// All data is fabricated; no real authorization material is involved.
package synth

import (
	"fmt"

	"example.invalid/local-fixture/internal/ledger"
)

// Params controls a generated ledger.
type Params struct {
	Teams             int
	Purposes          int
	LotsPerPurpose    int
	MovesPerLot       int
	RecallsPerPurpose int
	Unit              int64
	AuditTick         int64
	DisputedFraction  float64
}

// Generate builds a feasible ledger with the requested shape. Holdings are
// replayed while generating so every recall names a team that actually holds
// the lot, and final balances equal the surviving (still-live) credit.
func Generate(p Params) *ledger.Ledger {
	if p.Teams < 2 {
		p.Teams = 2
	}
	if p.Purposes < 1 {
		p.Purposes = 1
	}
	if p.LotsPerPurpose < 1 {
		p.LotsPerPurpose = 1
	}
	if p.Unit <= 0 {
		p.Unit = 1
	}
	if p.AuditTick <= 0 {
		p.AuditTick = 1000
	}
	l := &ledger.Ledger{Synthetic: true, AuditTick: p.AuditTick}
	seq := 0
	tick := int64(0)
	type holdKey struct {
		team    int
		purpose int
	}
	hold := map[holdKey]int64{}
	// lotOwner tracks the current holder team of each lot for recall targeting.
	lotOwner := map[string]int{}
	teamOf := func(i int) string { return fmt.Sprintf("team-%d", i%p.Teams) }
	step := func() int64 {
		tick += 5
		return tick
	}
	totalMoves := p.Purposes * p.LotsPerPurpose * p.MovesPerLot
	moveNo := 0
	recallPlanned := map[string]int{} // lot -> recalls still to emit
	for pu := 0; pu < p.Purposes; pu++ {
		for r := 0; r < p.RecallsPerPurpose; r++ {
			li := r % p.LotsPerPurpose
			recallPlanned[fmt.Sprintf("lot-%d-%d", pu, li)]++
		}
	}
	for pu := 0; pu < p.Purposes; pu++ {
		purpose := fmt.Sprintf("purpose-%d", pu)
		for li := 0; li < p.LotsPerPurpose; li++ {
			seq++
			owner := (li + pu) % p.Teams
			lotID := fmt.Sprintf("lot-%d-%d", pu, li)
			qty := p.Unit * int64(10+li*3)
			from := step()
			until := p.AuditTick + int64(100+li*10) // all credit stays live at audit
			l.Events = append(l.Events, ledger.Event{
				Seq: seq, AtTick: from, Kind: ledger.KindAllot, Team: teamOf(owner),
				LotID: lotID, Purpose: purpose, ValidFrom: from, ValidUntil: until,
				Unit: p.Unit, Quantity: qty,
			})
			hold[holdKey{owner, pu}] += qty
			lotOwner[lotID] = owner
			for mi := 0; mi < p.MovesPerLot; mi++ {
				moveNo++
				if hold[holdKey{owner, pu}] < p.Unit {
					break
				}
				dst := (owner + 1 + mi) % p.Teams
				amount := p.Unit * int64(2+((li+mi)%4))
				if amount > hold[holdKey{owner, pu}] {
					amount = (hold[holdKey{owner, pu}] / p.Unit) * p.Unit
				}
				if amount <= 0 {
					break
				}
				seq++
				disputed := p.DisputedFraction > 0 &&
					float64(moveNo) <= p.DisputedFraction*float64(totalMoves)
				ev := ledger.Event{
					Seq: seq, AtTick: step(), Kind: ledger.KindMove, Team: teamOf(owner),
					ToTeam: teamOf(dst), Amount: amount, MovePurpose: purpose,
				}
				if !disputed {
					ev.Sources = []ledger.SourceHint{{LotID: lotID, Quantity: amount}}
				}
				l.Events = append(l.Events, ev)
				hold[holdKey{owner, pu}] -= amount
				hold[holdKey{dst, pu}] += amount
				owner = dst
				lotOwner[lotID] = owner
			}
			// Partial recalls for this lot, emitted while the current owner holds it.
			for r := 0; r < recallPlanned[lotID]; r++ {
				owner = lotOwner[lotID]
				if hold[holdKey{owner, pu}] < p.Unit {
					break
				}
				seq++
				amount := p.Unit
				l.Events = append(l.Events, ledger.Event{
					Seq: seq, AtTick: step(), Kind: ledger.KindRecall, Team: teamOf(owner),
					RefLot: lotID, RefBatch: fmt.Sprintf("batch-%d-%d", pu, r), Quantity: amount,
				})
				hold[holdKey{owner, pu}] -= amount
			}
		}
	}
	for k, q := range hold {
		if q <= 0 {
			continue
		}
		l.Balances = append(l.Balances, ledger.FinalBalance{
			Team: teamOf(k.team), Purpose: fmt.Sprintf("purpose-%d", k.purpose), Quantity: q,
		})
	}
	return l
}

// InfeasiblePurposeMismatch builds the canonical "enough total credit, wrong
// purpose" example: one lot of purpose A must back a move/balance under B.
func InfeasiblePurposeMismatch() *ledger.Ledger {
	return &ledger.Ledger{
		Synthetic: true,
		AuditTick: 100,
		Events: []ledger.Event{
			{Seq: 1, AtTick: 1, Kind: ledger.KindAllot, Team: "red", LotID: "L-A",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 200, Unit: 1, Quantity: 50},
			{Seq: 2, AtTick: 4, Kind: ledger.KindMove, Team: "red", ToTeam: "blue",
				Amount: 50, MovePurpose: "beta"},
		},
	}
}

// InfeasibleExpiredReuse builds a ledger whose only lot expires before a late
// move, which would require reusing a dead authorization.
func InfeasibleExpiredReuse() *ledger.Ledger {
	return &ledger.Ledger{
		Synthetic: true,
		AuditTick: 100,
		Events: []ledger.Event{
			{Seq: 1, AtTick: 1, Kind: ledger.KindAllot, Team: "red", LotID: "L-E",
				Purpose: "alpha", ValidFrom: 1, ValidUntil: 10, Unit: 1, Quantity: 20},
			{Seq: 2, AtTick: 12, Kind: ledger.KindMove, Team: "red", ToTeam: "blue",
				Amount: 20, MovePurpose: "alpha"},
		},
		Balances: []ledger.FinalBalance{
			{Team: "blue", Purpose: "alpha", Quantity: 20},
		},
	}
}
