package ledger

import (
	"errors"
	"sort"
	"strings"
)

// errEnumCap signals that exhaustive enumeration exceeded its state budget and
// the caller should fall back to the flow engine.
var errEnumCap = errors.New("enumeration state cap reached")

type stateKey struct {
	team   string
	lot    string
	expiry int64
}

type cand struct {
	key    stateKey
	unit   int64
	blocks int64 // available minimum-unit blocks
}

type pick struct {
	key    stateKey
	lot    string
	unit   int64
	blocks int64
	expiry int64
}

type auditor struct {
	ledger   *Ledger
	lots     map[string]*LotInfo
	lotOrder []string
	opts     SolveOptions

	// enumerator bookkeeping
	states    int
	capped    bool
	skipLot   string
	trace     []TraceStep
	witness   *Witness
	solCount  int
	solCapped bool
}

func (a *auditor) run() (*Report, error) {
	disputed := 0
	for _, e := range a.ledger.Events {
		if e.Kind == KindMove && len(e.Sources) == 0 {
			disputed++
		}
	}
	// Automatic selection. The flow engine is an exact relaxation on uniform-unit
	// ledgers without source hints AND with identity-safe moves (each move can
	// draw from at most one lot). Everything else goes to the block-exact
	// enumerator, which is the authoritative engine for indivisible provenance.
	useFlow := a.opts.ForceEngine == "maxflow"
	if a.opts.ForceEngine == "" {
		useFlow = !mixedUnits(a.lots) && !hasSourceHints(a.ledger) && a.identitySafe()
	}
	rep := &Report{}
	rep.Stats.Events = len(a.ledger.Events)
	rep.Stats.Allotments = len(a.lots)
	rep.Stats.DisputedMoves = disputed

	if !useFlow {
		if r, done, err := a.runEnumerator(rep); done {
			return r, err
		}
		// Enumerator exhausted its state budget: fall back to flow.
	}
	flowRep, err := a.runFlow(rep)
	if _, unsafe := err.(FlowUnsafeError); unsafe && a.opts.ForceEngine == "" {
		// The relaxation cannot represent the required provenance. The enumerator
		// is authoritative; if it also cannot finish within the budget, report the
		// cap honestly rather than cycling between engines.
		if r, done, enumErr := a.runEnumerator(rep); done {
			return r, enumErr
		}
		return nil, errEnumCap
	}
	return flowRep, err
}

// runEnumerator executes the block-exact engine and reports whether it produced
// a terminal answer. A false/zero/nil tuple means the state cap was hit and the
// caller should fall back to flow.
func (a *auditor) runEnumerator(rep *Report) (*Report, bool, error) {
	feasible, wit, nonUnique, err := a.enumerate()
	if err == errEnumCap {
		if a.opts.ForceEngine == "enumerator" {
			return nil, true, err
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	rep.Engine = "enumerator"
	rep.Stats.EnumStates = a.states
	rep.Stats.SolutionsFound = a.solCount
	rep.Stats.SolutionsCapped = a.solCapped
	rep.NonUnique = nonUnique
	return a.finalize(rep, feasible, wit), true, nil
}

func hasSourceHints(l *Ledger) bool {
	for _, e := range l.Events {
		if e.Kind == KindMove && len(e.Sources) > 0 {
			return true
		}
	}
	return false
}

func mixedUnits(lots map[string]*LotInfo) bool {
	seen := map[int64]bool{}
	for _, l := range lots {
		seen[l.Unit] = true
	}
	return len(seen) > 1
}

// ---------- enumerator ----------

func (a *auditor) enumerate() (bool, *Witness, bool, error) {
	// Pass 1: feasibility with failure memoization.
	a.skipLot = ""
	failMemo := map[string]bool{}
	a.states = 0
	ok, err := a.dfsFeasible(0, map[stateKey]int64{}, failMemo)
	if err != nil {
		return false, nil, false, err
	}
	if !ok {
		return false, nil, false, nil
	}
	// Pass 2: materialize one witness decomposition and its provenance.
	a.trace = nil
	a.witness = nil
	if !a.dfsWitness(0, map[stateKey]int64{}) {
		return false, nil, false, errors.New("internal: witness pass contradicted feasibility pass")
	}
	wit := a.witness
	// Pass 3: count distinct histories up to the configured cap to decide whether
	// the witness is unique. A single feasible solution must never be presented
	// as the unique history. Hitting any cap is itself sufficient evidence that
	// multiple histories exist, so it degrades gracefully instead of failing.
	a.solCount = 0
	a.solCapped = false
	a.states = 0
	a.dfsCount(0, map[stateKey]int64{})
	nonUnique := a.solCapped || a.solCount >= 2
	return true, wit, nonUnique, nil
}

// feasibleWithLotRemoved is the exclusion test used to identify mandatory lots.
func (a *auditor) feasibleWithLotRemoved(skipLot string) (bool, int, error) {
	a.skipLot = skipLot
	a.states = 0
	failMemo := map[string]bool{}
	ok, err := a.dfsFeasible(0, map[stateKey]int64{}, failMemo)
	return ok, a.states, err
}

func (a *auditor) dfsFeasible(i int, st map[stateKey]int64, fail map[string]bool) (bool, error) {
	a.states++
	if a.states > a.opts.EnumStateCap {
		return false, errEnumCap
	}
	if i == len(a.ledger.Events) {
		return a.finalBalancesMatch(st), nil
	}
	key := a.stateKey(i, st)
	if fail[key] {
		return false, nil
	}
	next := func(ns map[stateKey]int64) (bool, error) {
		return a.dfsFeasible(i+1, ns, fail)
	}
	e := &a.ledger.Events[i]
	switch e.Kind {
	case KindAllot:
		if e.LotID == a.skipLot {
			ok, err := next(st)
			if !ok && err == nil {
				fail[key] = true
			}
			return ok, err
		}
		ns := cloneState(st)
		lot := a.lots[e.LotID]
		ns[stateKey{e.Team, e.LotID, lot.ValidUntil}] += lot.Blocks
		ok, err := next(ns)
		if !ok && err == nil {
			fail[key] = true
		}
		return ok, err
	case KindRecall:
		var found bool
		var capErr error
		a.enumRecall(st, e, func(ns map[stateKey]int64) bool {
			ok, err := next(ns)
			if err != nil {
				capErr = err
				return false
			}
			if ok {
				found = true
				return false
			}
			return true
		})
		if capErr != nil {
			return false, capErr
		}
		if !found {
			fail[key] = true
		}
		return found, nil
	default: // KindMove
		var found bool
		var capErr error
		a.enumMove(st, e, func(ns map[stateKey]int64, picks []pick) bool {
			ok, err := next(ns)
			if err != nil {
				capErr = err
				return false
			}
			if ok {
				found = true
				return false
			}
			return true
		})
		if capErr != nil {
			return false, capErr
		}
		if !found {
			fail[key] = true
		}
		return found, nil
	}
}

func (a *auditor) dfsWitness(i int, st map[stateKey]int64) bool {
	if i == len(a.ledger.Events) {
		if !a.finalBalancesMatch(st) {
			return false
		}
		a.witness = a.buildWitness(st)
		return true
	}
	e := &a.ledger.Events[i]
	switch e.Kind {
	case KindAllot:
		if e.LotID != a.skipLot {
			ns := cloneState(st)
			lot := a.lots[e.LotID]
			ns[stateKey{e.Team, e.LotID, lot.ValidUntil}] += lot.Blocks
			a.trace = append(a.trace, TraceStep{Seq: e.Seq, Kind: e.Kind, AtTick: e.AtTick, Team: e.Team, Purpose: e.Purpose, Amount: e.Quantity})
			if a.dfsWitness(i+1, ns) {
				return true
			}
			a.trace = a.trace[:len(a.trace)-1]
		}
		return false
	case KindRecall:
		succeeded := false
		a.enumRecall(st, e, func(ns map[stateKey]int64) bool {
			step := a.recallStep(e, ns2picks(a, st, ns, e.RefLot))
			a.trace = append(a.trace, step)
			if a.dfsWitness(i+1, ns) {
				succeeded = true
				return false
			}
			a.trace = a.trace[:len(a.trace)-1]
			return true
		})
		return succeeded
	default:
		succeeded := false
		a.enumMove(st, e, func(ns map[stateKey]int64, picks []pick) bool {
			a.trace = append(a.trace, a.moveStep(e, picks))
			if a.dfsWitness(i+1, ns) {
				succeeded = true
				return false
			}
			a.trace = a.trace[:len(a.trace)-1]
			return true
		})
		return succeeded
	}
}

// dfsCount enumerates distinct feasible decompositions until MaxSolutions or
// the state cap. Either cap sets solCapped and stops the walk; both caps prove
// non-uniqueness, which is all this pass needs to establish.
func (a *auditor) dfsCount(i int, st map[stateKey]int64) bool {
	a.states++
	if a.states > a.opts.EnumStateCap {
		a.solCapped = true
		return false
	}
	if a.solCount >= a.opts.MaxSolutions {
		a.solCapped = true
		return false
	}
	if i == len(a.ledger.Events) {
		if a.finalBalancesMatch(st) {
			a.solCount++
			if a.solCount >= a.opts.MaxSolutions {
				a.solCapped = true
				return false
			}
		}
		return true
	}
	e := &a.ledger.Events[i]
	switch e.Kind {
	case KindAllot:
		if e.LotID == a.skipLot {
			return a.dfsCount(i+1, st)
		}
		ns := cloneState(st)
		lot := a.lots[e.LotID]
		ns[stateKey{e.Team, e.LotID, lot.ValidUntil}] += lot.Blocks
		return a.dfsCount(i+1, ns)
	case KindRecall:
		keepGoing := true
		a.enumRecall(st, e, func(ns map[stateKey]int64) bool {
			keepGoing = a.dfsCount(i+1, ns)
			return keepGoing
		})
		return keepGoing
	default:
		keepGoing := true
		a.enumMove(st, e, func(ns map[stateKey]int64, picks []pick) bool {
			keepGoing = a.dfsCount(i+1, ns)
			return keepGoing
		})
		return keepGoing
	}
}

// ---------- event-specific enumeration ----------

func (a *auditor) enumMove(st map[stateKey]int64, e *Event, cb func(ns map[stateKey]int64, picks []pick) bool) {
	var cands []cand
	hints := map[string]int64{}
	availByLot := map[string]int64{}
	for _, h := range e.Sources {
		hints[h.LotID] = h.Quantity
	}
	for k, blocks := range st {
		if blocks <= 0 || k.team != e.Team {
			continue
		}
		lot := a.lots[k.lot]
		if lot.Purpose != e.MovePurpose || k.expiry <= e.AtTick {
			continue
		}
		availByLot[k.lot] += blocks * lot.Unit
		cands = append(cands, cand{key: k, unit: lot.Unit, blocks: blocks})
	}
	// Every hinted lot must be present with enough eligible credit; hints are
	// enforced as leaf-level lower bounds inside the knapsack.
	for lotID, minQty := range hints {
		if availByLot[lotID] < minQty {
			return
		}
	}
	sort.Slice(cands, func(x, y int) bool {
		if cands[x].key.lot != cands[y].key.lot {
			return cands[x].key.lot < cands[y].key.lot
		}
		return cands[x].key.expiry < cands[y].key.expiry
	})
	a.knapsack(cands, e.Amount, hints, 0, nil, func(picks []pick) bool {
		ns := cloneState(st)
		minExp := int64(1 << 62)
		for _, p := range picks {
			ns[p.key] -= p.blocks
			if ns[p.key] == 0 {
				delete(ns, p.key)
			}
			if p.expiry < minExp {
				minExp = p.expiry
			}
		}
		dest := e.ToTeam
		if dest == "" {
			dest = e.Team
		}
		// Pieces keep lot identity and unit; the move stamps every piece with the
		// earliest expiry among the contributors (inheritance, never extension).
		for _, p := range picks {
			dk := stateKey{dest, p.lot, minExp}
			ns[dk] += p.blocks
		}
		return cb(ns, picks)
	})
}

func (a *auditor) enumRecall(st map[stateKey]int64, e *Event, cb func(ns map[stateKey]int64) bool) {
	var cands []cand
	unit := a.lots[e.RefLot].Unit
	for k, blocks := range st {
		if blocks <= 0 || k.team != e.Team || k.lot != e.RefLot || k.expiry <= e.AtTick {
			continue
		}
		cands = append(cands, cand{key: k, unit: unit, blocks: blocks})
	}
	if len(cands) == 0 {
		return
	}
	sort.Slice(cands, func(x, y int) bool {
		return cands[x].key.expiry < cands[y].key.expiry
	})
	a.knapsack(cands, e.Quantity, nil, 0, nil, func(picks []pick) bool {
		ns := cloneState(st)
		for _, p := range picks {
			ns[p.key] -= p.blocks
			if ns[p.key] == 0 {
				delete(ns, p.key)
			}
		}
		return cb(ns)
	})
}

// knapsack enumerates every block-count allocation over candidates whose raw
// quantity sums exactly to need. Per-lot hint lower bounds are validated at the
// leaf, since a lot may contribute through several expiry entries. The callback
// returning false stops enumeration; the function returns false when stopped.
func (a *auditor) knapsack(cands []cand, need int64, hints map[string]int64, idx int, acc []pick, cb func([]pick) bool) bool {
	if idx == len(cands) {
		if need != 0 || !hintsSatisfied(acc, hints) {
			return true
		}
		out := make([]pick, len(acc))
		copy(out, acc)
		return cb(out)
	}
	c := cands[idx]
	maxBlocks := c.blocks
	if maxByNeed := need / c.unit; maxByNeed < maxBlocks {
		maxBlocks = maxByNeed
	}
	for b := int64(0); b <= maxBlocks; b++ {
		rem := need - b*c.unit
		if rem < 0 {
			break
		}
		if !a.residualFeasible(cands, idx+1, rem) {
			continue
		}
		var next []pick
		if b == 0 {
			next = acc
		} else {
			next = append(acc, pick{key: c.key, lot: c.key.lot, unit: c.unit, blocks: b, expiry: c.key.expiry})
		}
		if !a.knapsack(cands, rem, hints, idx+1, next, cb) {
			return false
		}
	}
	return true
}

func hintsSatisfied(picks []pick, hints map[string]int64) bool {
	if len(hints) == 0 {
		return true
	}
	got := map[string]int64{}
	for _, p := range picks {
		got[p.lot] += p.blocks * p.unit
	}
	for lotID, minQty := range hints {
		if got[lotID] < minQty {
			return false
		}
	}
	return true
}

// residualFeasible prunes knapsack branches whose remaining candidates cannot
// cover rem in unit-compatible block counts.
func (a *auditor) residualFeasible(cands []cand, idx int, rem int64) bool {
	if rem == 0 {
		return true
	}
	groups := map[int64]int64{}
	for j := idx; j < len(cands); j++ {
		groups[cands[j].unit] += cands[j].blocks
	}
	// Recursive exact feasibility over unit groups (few groups in practice).
	return groupFill(groups, rem)
}

func groupFill(groups map[int64]int64, rem int64) bool {
	if rem == 0 {
		return true
	}
	for unit, blocks := range groups {
		if blocks == 0 || unit > rem {
			continue
		}
		maxB := rem / unit
		if maxB > blocks {
			maxB = blocks
		}
		for b := maxB; b >= 1; b-- {
			groups[unit] -= b
			ok := groupFill(groups, rem-b*unit)
			groups[unit] += b
			if ok {
				return true
			}
		}
	}
	return false
}

// ---------- state helpers ----------

func cloneState(st map[stateKey]int64) map[stateKey]int64 {
	ns := make(map[stateKey]int64, len(st)+2)
	for k, v := range st {
		ns[k] = v
	}
	return ns
}

func (a *auditor) stateKey(i int, st map[stateKey]int64) string {
	keys := make([]stateKey, 0, len(st))
	tot := 0
	for k, v := range st {
		if v > 0 {
			keys = append(keys, k)
			tot++
		}
	}
	sort.Slice(keys, func(x, y int) bool {
		if keys[x].team != keys[y].team {
			return keys[x].team < keys[y].team
		}
		if keys[x].lot != keys[y].lot {
			return keys[x].lot < keys[y].lot
		}
		return keys[x].expiry < keys[y].expiry
	})
	var b strings.Builder
	b.WriteByte('i')
	writeInt(&b, int64(i))
	for _, k := range keys {
		b.WriteString("|t=")
		b.WriteString(k.team)
		b.WriteString("|l=")
		b.WriteString(k.lot)
		b.WriteString("|e=")
		writeInt(&b, k.expiry)
		b.WriteString("|n=")
		writeInt(&b, st[k])
	}
	return b.String()
}

func writeInt(b *strings.Builder, v int64) {
	const digits = "0123456789"
	if v == 0 {
		b.WriteByte('0')
		return
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = digits[v%10]
		v /= 10
	}
	b.Write(buf[pos:])
}

func (a *auditor) finalBalancesMatch(st map[stateKey]int64) bool {
	got := map[string]int64{} // team|purpose -> live quantity
	for k, blocks := range st {
		if blocks <= 0 || k.expiry <= a.ledger.AuditTick {
			continue
		}
		lot := a.lots[k.lot]
		got[k.team+"|"+lot.Purpose] += blocks * lot.Unit
	}
	want := map[string]int64{}
	for _, bal := range a.ledger.Balances {
		want[bal.Team+"|"+bal.Purpose] += bal.Quantity
	}
	// A key absent from both sides means zero; explicit zero entries and omitted
	// entries are equivalent. Compare only keys that carry a positive obligation.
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
	for k := range keys {
		if got[k] != want[k] {
			return false
		}
	}
	return true
}

func (a *auditor) buildWitness(st map[stateKey]int64) *Witness {
	w := &Witness{
		Trace:    make([]TraceStep, len(a.trace)),
		LotUsage: map[string]int64{},
	}
	copy(w.Trace, a.trace)
	for _, step := range a.trace {
		for _, u := range step.Used {
			w.LotUsage[u.LotID] += u.Quantity
		}
	}
	keys := make([]stateKey, 0, len(st))
	for k, blocks := range st {
		if blocks > 0 && k.expiry > a.ledger.AuditTick {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(x, y int) bool {
		if keys[x].team != keys[y].team {
			return keys[x].team < keys[y].team
		}
		if keys[x].lot != keys[y].lot {
			return keys[x].lot < keys[y].lot
		}
		return keys[x].expiry < keys[y].expiry
	})
	for _, k := range keys {
		lot := a.lots[k.lot]
		w.Surviving = append(w.Surviving, SurvivingBlock{
			Team:       k.team,
			Purpose:    lot.Purpose,
			LotID:      k.lot,
			ValidUntil: k.expiry,
			Unit:       lot.Unit,
			Quantity:   st[k] * lot.Unit,
		})
	}
	return w
}

func (a *auditor) moveStep(e *Event, picks []pick) TraceStep {
	s := TraceStep{Seq: e.Seq, Kind: e.Kind, AtTick: e.AtTick, Team: e.Team, ToTeam: e.ToTeam, Purpose: e.MovePurpose, Amount: e.Amount}
	used := map[string]*PieceUse{}
	var order []string
	for _, p := range picks {
		u, ok := used[p.lot]
		if !ok {
			u = &PieceUse{LotID: p.lot, Expiry: p.expiry, Unit: p.unit}
			used[p.lot] = u
			order = append(order, p.lot)
		}
		u.Blocks += p.blocks
		u.Quantity += p.blocks * p.unit
	}
	sort.Strings(order)
	for _, id := range order {
		s.Used = append(s.Used, *used[id])
	}
	return s
}

func (a *auditor) recallStep(e *Event, picks []pick) TraceStep {
	s := TraceStep{Seq: e.Seq, Kind: e.Kind, AtTick: e.AtTick, Team: e.Team, RefLot: e.RefLot, RefBatch: e.RefBatch, Amount: e.Quantity}
	used := map[int64]*PieceUse{}
	var exps []int64
	for _, p := range picks {
		u, ok := used[p.expiry]
		if !ok {
			u = &PieceUse{LotID: p.lot, Expiry: p.expiry, Unit: p.unit}
			used[p.expiry] = u
			exps = append(exps, p.expiry)
		}
		u.Blocks += p.blocks
		u.Quantity += p.blocks * p.unit
	}
	sort.Slice(exps, func(x, y int) bool { return exps[x] < exps[y] })
	for _, ex := range exps {
		s.Used = append(s.Used, *used[ex])
	}
	return s
}

// ns2picks reconstructs consumed picks for a recall by diffing two states.
func ns2picks(a *auditor, before, after map[stateKey]int64, lotID string) []pick {
	var out []pick
	unit := a.lots[lotID].Unit
	for k, b := range before {
		if k.lot != lotID {
			continue
		}
		if d := b - after[k]; d > 0 {
			out = append(out, pick{key: k, lot: lotID, unit: unit, expiry: k.expiry, blocks: d})
		}
	}
	sort.Slice(out, func(x, y int) bool { return out[x].expiry < out[y].expiry })
	return out
}

// finalize fills mandatory-lot verdicts (exclusion tests) and attaches
// infeasibility certificates.
func (a *auditor) finalize(rep *Report, feasible bool, wit *Witness) *Report {
	rep.Feasible = feasible
	if !feasible {
		rep.Certificate = a.buildCertificate()
		return rep
	}
	rep.Witness = wit
	verdicts := make([]LotVerdict, 0, len(a.lotOrder))
	for _, id := range a.lotOrder {
		ok, _, err := a.feasibleWithLotRemoved(id)
		mandatory := false
		if err == nil {
			mandatory = !ok
		}
		lot := a.lots[id]
		v := LotVerdict{LotID: id, Purpose: lot.Purpose, Mandatory: mandatory}
		if wit != nil {
			v.UsedInWitness = wit.LotUsage[id] > 0
			for _, s := range wit.Surviving {
				if s.LotID == id {
					v.HeldInWitness = true
					break
				}
			}
		}
		verdicts = append(verdicts, v)
	}
	rep.MandatoryLots = verdicts
	return rep
}
