package ledger

import "sort"

// ValidateWitness re-checks a witness against exact ledger semantics using the
// lot table derived from l. It is exported so tests and callers can
// independently re-verify any decomposition produced by either engine.
func ValidateWitness(l *Ledger, w *Witness) error {
	lots, _, err := Validate(l)
	if err != nil {
		return err
	}
	a := &auditor{ledger: l, lots: lots}
	return a.validateWitness(w)
}

// identitySafe reports whether every move can draw from at most one originating
// lot. The flow relaxation routes through shared move task nodes, which can
// relabel lot identity when several lots are eligible. When each move has a
// single eligible lot no relabeling is possible and the flow model is exact.
// Ledgers that fail this check are routed to the block-exact enumerator.
func (a *auditor) identitySafe() bool {
	// Reachable lot set per team, propagated through the actual event stream so
	// that only lots genuinely deliverable to a team are counted.
	reach := map[string]map[string]bool{}
	add := func(team, lot string) {
		if reach[team] == nil {
			reach[team] = map[string]bool{}
		}
		reach[team][lot] = true
	}
	for _, e := range a.ledger.Events {
		if e.Kind == KindAllot {
			add(e.Team, e.LotID)
			continue
		}
		if e.Kind != KindMove {
			continue
		}
		eligible := map[string]bool{}
		for lotID := range reach[e.Team] {
			if a.lots[lotID].Purpose == e.MovePurpose {
				eligible[lotID] = true
			}
		}
		if len(eligible) > 1 {
			return false
		}
		dst := e.ToTeam
		if dst == "" {
			dst = e.Team
		}
		// Only lots that actually fund the move can appear at the destination;
		// with a single eligible lot the propagation is exact.
		for lotID := range eligible {
			add(dst, lotID)
		}
	}
	return true
}

// validateWitness replays a fully-specified decomposition against the exact
// ledger semantics. It is the soundness gate for the flow relaxation: only a
// validated witness proves feasibility. Returns the first violation found.
func (a *auditor) validateWitness(w *Witness) error {
	if w == nil {
		return errMissingWitness
	}
	steps := map[int]*TraceStep{}
	for i := range w.Trace {
		s := &w.Trace[i]
		steps[s.Seq] = s
	}
	// Holdings: (team, lot, expiry) -> blocks.
	hold := map[stateKey]int64{}
	events := a.ledger.Events
	for i := range events {
		e := &events[i]
		switch e.Kind {
		case KindAllot:
			lot := a.lots[e.LotID]
			hold[stateKey{e.Team, e.LotID, lot.ValidUntil}] += lot.Blocks
			s := steps[e.Seq]
			if s == nil || len(s.Used) != 0 {
				return violation(e.Seq, "allotment must not carry source picks")
			}
		case KindMove:
			s := steps[e.Seq]
			if s == nil {
				return violation(e.Seq, "missing decomposition step")
			}
			var total int64
			minExp := int64(1 << 62)
			hintNeed := map[string]int64{}
			for _, h := range e.Sources {
				hintNeed[h.LotID] = h.Quantity
			}
			hintGot := map[string]int64{}
			dest := e.ToTeam
			if dest == "" {
				dest = e.Team
			}
			for _, u := range s.Used {
				lot := a.lots[u.LotID]
				if lot.Purpose != e.MovePurpose {
					return violation(e.Seq, "move uses purpose-mismatched lot "+u.LotID)
				}
				if u.Unit != lot.Unit || u.Quantity != u.Blocks*u.Unit {
					return violation(e.Seq, "unit/block inconsistency for "+u.LotID)
				}
				if u.Expiry <= e.AtTick {
					return violation(e.Seq, "move reuses expired authorization of "+u.LotID)
				}
				k := stateKey{e.Team, u.LotID, u.Expiry}
				if hold[k] < u.Blocks {
					return violation(e.Seq, "move exceeds live holdings of "+u.LotID)
				}
				hold[k] -= u.Blocks
				if hold[k] == 0 {
					delete(hold, k)
				}
				total += u.Quantity
				hintGot[u.LotID] += u.Quantity
				if u.Expiry < minExp {
					minExp = u.Expiry
				}
			}
			if total != e.Amount {
				return violation(e.Seq, "decomposed move total != recorded amount")
			}
			for lotID, need := range hintNeed {
				if hintGot[lotID] < need {
					return violation(e.Seq, "source hint not honored for "+lotID)
				}
			}
			// Re-add destination pieces with the inherited earliest expiry.
			for _, u := range s.Used {
				dk := stateKey{dest, u.LotID, minExp}
				hold[dk] += u.Blocks
			}
		case KindRecall:
			s := steps[e.Seq]
			if s == nil {
				return violation(e.Seq, "missing decomposition step")
			}
			var total int64
			for _, u := range s.Used {
				if u.LotID != e.RefLot {
					return violation(e.Seq, "recall touches a lot other than the referenced one")
				}
				if u.Expiry <= e.AtTick {
					return violation(e.Seq, "recall reuses expired authorization")
				}
				k := stateKey{e.Team, u.LotID, u.Expiry}
				if hold[k] < u.Blocks {
					return violation(e.Seq, "recall exceeds live holdings")
				}
				hold[k] -= u.Blocks
				if hold[k] == 0 {
					delete(hold, k)
				}
				total += u.Quantity
			}
			if total != e.Quantity {
				return violation(e.Seq, "decomposed recall total != recorded quantity")
			}
		}
	}
	// Final balances, including expiry enforcement at the audit tick.
	got := map[string]int64{}
	for k, blocks := range hold {
		if blocks <= 0 || k.expiry <= a.ledger.AuditTick {
			continue
		}
		lot := a.lots[k.lot]
		got[k.team+"|"+lot.Purpose] += blocks * lot.Unit
	}
	want := map[string]int64{}
	for _, b := range a.ledger.Balances {
		want[b.Team+"|"+b.Purpose] += b.Quantity
	}
	keys := map[string]bool{}
	for k, v := range got {
		if v > 0 {
			keys[k] = true
		}
	}
	for k, v := range want {
		if v > 0 {
			keys[k] = true
		}
	}
	all := make([]string, 0, len(keys))
	for k := range keys {
		all = append(all, k)
	}
	sort.Strings(all)
	for _, k := range all {
		if got[k] != want[k] {
			return violation(-1, "final balance mismatch at "+k)
		}
	}
	// Surviving blocks in the witness must agree with positive surviving holdings;
	// all-expiry or fully-recalled ledgers legitimately have an empty evidence set.
	surv := map[stateKey]int64{}
	for _, sb := range w.Surviving {
		lot := a.lots[sb.LotID]
		surv[stateKey{sb.Team, sb.LotID, sb.ValidUntil}] += sb.Quantity / lot.Unit
	}
	for k, blocks := range hold {
		if blocks <= 0 || k.expiry <= a.ledger.AuditTick {
			continue
		}
		if surv[k] != blocks {
			return violation(-1, "surviving-block evidence disagrees with replayed holdings")
		}
	}
	return nil
}

// errMissingWitness and violation keep validation errors self-describing.
var (
	errMissingWitness = ledgerViolation("flow engine produced no witness")
	errFlowUnsafe     = ledgerViolation("flow relaxation produced an identity-unsafe routing; use the enumerator")
)

// FlowUnsafeError wraps errFlowUnsafe with the exact validation failure for
// diagnostics; callers match with errors.Is against errFlowUnsafe semantics
// through equality of the base message.
type FlowUnsafeError struct{ Detail string }

func (e FlowUnsafeError) Error() string { return errFlowUnsafe.Error() + ": " + e.Detail }

type ledgerViolation string

func (v ledgerViolation) Error() string { return string(v) }

func violation(seq int, msg string) error {
	if seq < 0 {
		return ledgerViolation(msg)
	}
	return ledgerViolation("event " + itoa(seq) + ": " + msg)
}
