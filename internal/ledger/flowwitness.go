package ledger

import (
	"sort"
	"time"
)

// stitchFlowWitness reads realized flows back out of every solved partition and
// produces one concrete, fully traced decomposition. It is a witness: the
// report separately states whether the history is unique.
func (a *auditor) stitchFlowWitness(results map[string]*flowResult) *Witness {
	w := &Witness{LotUsage: map[string]int64{}}
	// Reconstruct one TraceStep per event by reading the source edges that carry
	// flow. Partitions are independent, so per-event picks are concatenated.
	stepBySeq := map[int]*TraceStep{}
	var seqs []int
	// Allotments need no source picks but must appear in the chain as entries.
	for i := range a.ledger.Events {
		e := &a.ledger.Events[i]
		if e.Kind == KindAllot {
			ensureStep(stepBySeq, &seqs, e)
		}
	}
	for _, fr := range results {
		net := fr.net
		unit := net.unit
		for i, refs := range net.moveSrc {
			e := &a.ledger.Events[i]
			step := ensureStep(stepBySeq, &seqs, e)
			step.Amount = e.Amount
			step.Purpose = e.MovePurpose
			step.ToTeam = e.ToTeam
			for _, ref := range refs {
				blocks := net.d.FlowOn(ref.fromNode, ref.edgeIdx)
				if blocks <= 0 {
					continue
				}
				step.Used = append(step.Used, PieceUse{
					LotID:    ref.class.lot,
					Expiry:   ref.class.expiry,
					Unit:     unit,
					Blocks:   blocks,
					Quantity: blocks * unit,
				})
				w.LotUsage[ref.class.lot] += blocks * unit
			}
		}
		for i, refs := range net.recallSrc {
			e := &a.ledger.Events[i]
			step := ensureStep(stepBySeq, &seqs, e)
			step.Amount = e.Quantity
			step.RefLot = e.RefLot
			step.RefBatch = e.RefBatch
			for _, ref := range refs {
				blocks := net.d.FlowOn(ref.fromNode, ref.edgeIdx)
				if blocks <= 0 {
					continue
				}
				step.Used = append(step.Used, PieceUse{
					LotID:    ref.class.lot,
					Expiry:   ref.class.expiry,
					Unit:     unit,
					Blocks:   blocks,
					Quantity: blocks * unit,
				})
				w.LotUsage[ref.class.lot] += blocks * unit
			}
		}
		// Surviving credit: flow on terminal balance-src edges.
		for c, node := range net.terminal {
			// Find the balance-src edge of this node (single outgoing edge to a z node).
			for _, edge := range net.d.g[node] {
				if len(edge.label) >= 4 && edge.label[:4] == "rev:" {
					continue
				}
				if edge.label != "balance-src" {
					continue
				}
				ei := indexOfEdge(net.d, node, edge)
				blocks := net.d.FlowOn(node, ei)
				if blocks <= 0 {
					continue
				}
				lot := a.lots[c.lot]
				w.Surviving = append(w.Surviving, SurvivingBlock{
					Team:       c.team,
					Purpose:    lot.Purpose,
					LotID:      c.lot,
					ValidUntil: c.expiry,
					Unit:       unit,
					Quantity:   blocks * unit,
				})
			}
		}
	}
	sort.Ints(seqs)
	eventBySeq := map[int]*Event{}
	for i := range a.ledger.Events {
		eventBySeq[a.ledger.Events[i].Seq] = &a.ledger.Events[i]
	}
	for _, s := range seqs {
		step := stepBySeq[s]
		if step.Kind == KindAllot {
			if e, ok := eventBySeq[s]; ok {
				step.Purpose = e.Purpose
				step.Amount = e.Quantity
			}
		}
		sort.Slice(step.Used, func(x, y int) bool {
			if step.Used[x].LotID != step.Used[y].LotID {
				return step.Used[x].LotID < step.Used[y].LotID
			}
			return step.Used[x].Expiry < step.Used[y].Expiry
		})
		w.Trace = append(w.Trace, *step)
	}
	sort.Slice(w.Surviving, func(x, y int) bool {
		if w.Surviving[x].Team != w.Surviving[y].Team {
			return w.Surviving[x].Team < w.Surviving[y].Team
		}
		if w.Surviving[x].LotID != w.Surviving[y].LotID {
			return w.Surviving[x].LotID < w.Surviving[y].LotID
		}
		return w.Surviving[x].ValidUntil < w.Surviving[y].ValidUntil
	})
	return w
}

func ensureStep(m map[int]*TraceStep, seqs *[]int, e *Event) *TraceStep {
	if s, ok := m[e.Seq]; ok {
		return s
	}
	s := &TraceStep{Seq: e.Seq, Kind: e.Kind, AtTick: e.AtTick, Team: e.Team}
	m[e.Seq] = s
	*seqs = append(*seqs, e.Seq)
	return s
}

// indexOfEdge recovers an adjacency index for a discovered edge value.
func indexOfEdge(d *Dinic, node int, edge dinicEdge) int {
	for i := range d.g[node] {
		if d.g[node][i] == edge {
			return i
		}
	}
	return -1
}

// lotMandatoryFlow applies the exclusion test on the flow engine: rebuild the
// purpose partition with the lot removed and check whether the lower-bound
// circulation still has a feasible solution.
func (a *auditor) lotMandatoryFlow(purpose, lotID string, base *flowResult) bool {
	fr := a.solvePartition(purpose, &partitionConstraint{skipLot: lotID, blockMove: -1})
	return !fr.feasible
}

// flowNonUniqueness probes whether every disputed move's observed contributor
// set is forced. For each disputed move, each contributor class actually used
// in the witness is forbidden in turn; if any such perturbation stays feasible,
// a second decomposition exists and the witness is not unique.
func (a *auditor) flowNonUniqueness(results map[string]*flowResult) bool {
	for purpose, fr := range results {
		net := fr.net
		for _, i := range fr.disputedIdx {
			usedClasses := map[class]bool{}
			for _, ref := range net.moveSrc[i] {
				if net.d.FlowOn(ref.fromNode, ref.edgeIdx) > 0 {
					usedClasses[ref.class] = true
				}
			}
			classes := make([]class, 0, len(usedClasses))
			for c := range usedClasses {
				classes = append(classes, c)
			}
			sort.Slice(classes, func(x, y int) bool {
				if classes[x].lot != classes[y].lot {
					return classes[x].lot < classes[y].lot
				}
				return classes[x].expiry < classes[y].expiry
			})
			for _, c := range classes {
				probe := a.solvePartition(purpose, &partitionConstraint{
					blockMove:   i,
					blockClass:  c,
					forbidClass: true,
				})
				if probe.feasible {
					return true
				}
			}
		}
	}
	return false
}

// disputedElapsed measures only the partitions containing moves whose source
// details are missing; it is surfaced in the scale report.
func disputedElapsed(results map[string]*flowResult) time.Duration {
	var total time.Duration
	for _, fr := range results {
		if fr.hasDisputed {
			total += fr.elapsed
		}
	}
	return total
}
