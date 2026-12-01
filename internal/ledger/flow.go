package ledger

import (
	"sort"
	"time"
)

// class is a holder bucket: credit of one lot held by one team under one
// current expiry stamp. Moves that combine expiries create new classes; the
// bucket identity itself carries the expiry, so gating a move/recall at tick t
// is simply excluding classes with expiry <= t.
type class struct {
	team   string
	lot    string
	expiry int64
}

// supportInfo is the abstract-interpretation result used to size the network
// and to compute a sound (never longer than reality) expiry cap per move/lot.
type supportInfo struct {
	birth   map[class]int             // first event index that can create the class
	expiry  map[class]map[int64]bool  // class -> possible expiries (set)
	lotExp  map[string]map[int64]bool // lot -> possible expiries anywhere
	moveCap map[int]map[string]int64  // move event index -> lot -> sound expiry cap
}

// runFlow audits the ledger purpose-by-purpose with lower-bounded time-expanded
// flow networks. It is exact on uniform-unit ledgers; on heterogeneous units
// the enumerator is the authoritative engine and this path is not selected.
func (a *auditor) runFlow(rep *Report) (*Report, error) {
	start := time.Now()
	// Partition events/lots by purpose. Every partition is an independent
	// feasibility problem because purpose never changes along a lineage.
	purposes := map[string]bool{}
	for _, l := range a.lots {
		purposes[l.Purpose] = true
	}
	pList := make([]string, 0, len(purposes))
	for p := range purposes {
		pList = append(pList, p)
	}
	sort.Strings(pList)
	rep.Stats.Partitions = len(pList)

	var firstBad *flowResult
	results := map[string]*flowResult{}
	var disputedTotal time.Duration
	for _, p := range pList {
		fr := a.solvePartition(p, nil)
		results[p] = fr
		rep.Stats.NetworkNodes += fr.nodes
		rep.Stats.NetworkEdges += fr.edges
		if fr.hasDisputed {
			disputedTotal += fr.elapsed
		}
		if !fr.feasible && firstBad == nil {
			firstBad = fr
		}
	}
	rep.Stats.DisputedElapsed = disputedTotal
	if firstBad != nil {
		rep.Engine = "maxflow"
		rep.Feasible = false
		rep.Certificate = a.cutCertificate(firstBad)
		rep.Stats.Elapsed = time.Since(start)
		return rep, nil
	}
	// Feasible: stitch one witness across partitions, then validate it against
	// the exact semantics before trusting the relaxation.
	wit := a.stitchFlowWitness(results)
	if verr := a.validateWitness(wit); verr != nil {
		// The relaxation admitted a routing the exact rules reject. Hand the
		// ledger back to the block-exact enumerator rather than overclaim.
		return nil, FlowUnsafeError{Detail: verr.Error()}
	}
	rep.Engine = "maxflow"
	rep.Feasible = true
	rep.Witness = wit
	rep.NonUnique = a.flowNonUniqueness(results)
	verdicts := make([]LotVerdict, 0, len(a.lotOrder))
	for _, id := range a.lotOrder {
		lot := a.lots[id]
		mandatory := a.lotMandatoryFlow(lot.Purpose, id, results[lot.Purpose])
		v := LotVerdict{LotID: id, Purpose: lot.Purpose, Mandatory: mandatory}
		v.UsedInWitness = wit.LotUsage[id] > 0
		for _, s := range wit.Surviving {
			if s.LotID == id {
				v.HeldInWitness = true
				break
			}
		}
		verdicts = append(verdicts, v)
	}
	rep.MandatoryLots = verdicts
	rep.Stats.SolutionsFound = 1
	rep.Stats.Elapsed = time.Since(start)
	return rep, nil
}

// partitionConstraint perturbs a partition rebuild for exclusion tests
// (mandatory lots) and non-uniqueness probes.
type partitionConstraint struct {
	skipLot     string // lot whose all injection/source edges are removed
	blockMove   int    // event index of a disputed move to constrain (-1 = none)
	blockClass  class  // source class to forbid on blockMove
	forbidClass bool   // true: force flow on blockMove off blockClass
}

// flowResult holds one partition's network and solution data.
type flowResult struct {
	purpose      string
	feasible     bool
	hasDisputed  bool
	nodes, edges int
	elapsed      time.Duration
	net          *partitionNet
	cutSide      map[int]bool
	cutNeed      int64
	disputedIdx  []int // move event indices with no source details
}

// sourceEdgeRef locates one move/recall source edge so its realized flow can be
// read back when reconstructing the witness decomposition.
type sourceEdgeRef struct {
	fromNode int
	edgeIdx  int
	class    class
}

// partitionNet retains node mappings so flows can be read back into a witness.
type partitionNet struct {
	unit       int64
	d          *Dinic
	s, t       int
	boundary   map[class][]int // class -> boundary node per event index
	moveIn     map[int]int
	moveOut    map[int]int
	recallIn   map[int]int
	recallOut  map[int]int
	moveMeta   map[int]*Event
	recallMeta map[int]*Event
	moveSrc    map[int][]sourceEdgeRef
	recallSrc  map[int][]sourceEdgeRef
	terminal   map[class]int
	info       *supportInfo
	inf        int64
}

func (a *auditor) solvePartition(purpose string, cons *partitionConstraint) *flowResult {
	t0 := time.Now()
	fr := &flowResult{purpose: purpose}
	events := a.ledger.Events
	for i, e := range events {
		if e.Kind == KindMove && e.MovePurpose == purpose && len(e.Sources) == 0 {
			fr.hasDisputed = true
			fr.disputedIdx = append(fr.disputedIdx, i)
		}
	}
	unit, ok := a.partitionUnit(purpose)
	if !ok {
		// Mixed units inside a purpose partition cannot be relaxed to continuous
		// block flow; the enumerator is authoritative in that case.
		fr.feasible = false
		fr.elapsed = time.Since(t0)
		return fr
	}
	info := a.analyzeSupport(purpose)
	net := a.buildPartitionNet(purpose, unit, info, cons)
	fr.net = net
	fr.nodes = net.d.n
	fr.edges = net.edgeCount()
	circ := BuildCirculation(net.d, net.s, net.t, net.inf)
	fr.feasible = circ.Solve()
	if !fr.feasible {
		fr.cutSide = circ.CutSide()
		fr.cutNeed = circ.required
	}
	fr.elapsed = time.Since(t0)
	return fr
}

func (a *auditor) partitionUnit(purpose string) (int64, bool) {
	var unit int64
	first := true
	for _, l := range a.lots {
		if l.Purpose != purpose {
			continue
		}
		if first {
			unit = l.Unit
			first = false
		} else if l.Unit != unit {
			return 0, false
		}
	}
	return unit, true
}

// analyzeSupport performs the set-based abstract interpretation described in
// the design notes. All quantities are ignored; only reachable expiries matter.
func (a *auditor) analyzeSupport(purpose string) *supportInfo {
	info := &supportInfo{
		birth:   map[class]int{},
		expiry:  map[class]map[int64]bool{},
		lotExp:  map[string]map[int64]bool{},
		moveCap: map[int]map[string]int64{},
	}
	events := a.ledger.Events
	noteBirth := func(c class, i int) {
		if _, ok := info.birth[c]; !ok {
			info.birth[c] = i
			info.expiry[c] = map[int64]bool{}
		}
	}
	addExpiry := func(c class, e int64) {
		info.expiry[c][e] = true
	}
	for i, e := range events {
		switch e.Kind {
		case KindAllot:
			lot := a.lots[e.LotID]
			if lot.Purpose != purpose {
				continue
			}
			c := class{team: e.Team, lot: e.LotID, expiry: lot.ValidUntil}
			noteBirth(c, i)
			addExpiry(c, lot.ValidUntil)
			if info.lotExp[e.LotID] == nil {
				info.lotExp[e.LotID] = map[int64]bool{}
			}
			info.lotExp[e.LotID][lot.ValidUntil] = true
		case KindRecall:
			lot := a.lots[e.RefLot]
			if lot.Purpose != purpose {
				continue
			}
			// Set-wise removal cannot shrink the possible-expiry over-approximation.
		case KindMove:
			if e.MovePurpose != purpose {
				continue
			}
			dst := e.ToTeam
			if dst == "" {
				dst = e.Team
			}
			// Eligible source classes: same team, right purpose, still live.
			minEligible := int64(1 << 62)
			eligibleLots := map[string]bool{}
			for c, exps := range info.expiry {
				if c.team != e.Team || a.lots[c.lot].Purpose != purpose {
					continue
				}
				live := false
				for ex := range exps {
					if ex > e.AtTick {
						live = true
						if ex < minEligible {
							minEligible = ex
						}
					}
				}
				if live {
					eligibleLots[c.lot] = true
				}
			}
			if len(eligibleLots) == 0 {
				continue
			}
			caps := map[string]int64{}
			for lotID := range eligibleLots {
				// Sound cap: the earliest expiry across ALL eligible classes. The
				// real stamped expiry is the minimum over actual contributors, which
				// cannot be earlier than this; using the smaller value only rejects
				// routings, never admits an invalid one.
				caps[lotID] = minEligible
				c := class{team: dst, lot: lotID, expiry: minEligible}
				noteBirth(c, i)
				addExpiry(c, minEligible)
				if info.lotExp[lotID] == nil {
					info.lotExp[lotID] = map[int64]bool{}
				}
				info.lotExp[lotID][minEligible] = true
			}
			info.moveCap[i] = caps
		}
	}
	return info
}

func (a *auditor) buildPartitionNet(purpose string, unit int64, info *supportInfo, cons *partitionConstraint) *partitionNet {
	if cons == nil {
		cons = &partitionConstraint{blockMove: -1}
	}
	events := a.ledger.Events
	n := len(events)
	// Collect every class that appears in this partition.
	var classes []class
	for c := range info.birth {
		classes = append(classes, c)
	}
	sort.Slice(classes, func(x, y int) bool {
		if classes[x].team != classes[y].team {
			return classes[x].team < classes[y].team
		}
		if classes[x].lot != classes[y].lot {
			return classes[x].lot < classes[y].lot
		}
		return classes[x].expiry < classes[y].expiry
	})
	// Node layout: S, T, then boundary nodes, then event nodes, then balance z nodes.
	// All nodes are allocated BEFORE the Dinic instance is created so indices and
	// the label slice never drift apart.
	net := &partitionNet{
		unit:       unit,
		moveIn:     map[int]int{},
		moveOut:    map[int]int{},
		recallIn:   map[int]int{},
		recallOut:  map[int]int{},
		moveMeta:   map[int]*Event{},
		recallMeta: map[int]*Event{},
		moveSrc:    map[int][]sourceEdgeRef{},
		recallSrc:  map[int][]sourceEdgeRef{},
		terminal:   map[class]int{},
		info:       info,
	}
	labels := []string{"SOURCE", "SINK"}
	next := 2
	net.boundary = map[class][]int{}
	for _, c := range classes {
		birth := info.birth[c]
		nodes := make([]int, n+1)
		for i := 0; i <= n; i++ {
			if i < birth {
				nodes[i] = -1
				continue
			}
			label := "B|" + c.team + "|" + c.lot + "|exp" + itoa(int(c.expiry)) + "|i" + itoa(i)
			labels = append(labels, label)
			nodes[i] = next
			next++
		}
		net.boundary[c] = nodes
	}
	eventNodes := func(label string) (int, int) {
		in, out := next, next+1
		labels = append(labels, label+"|in", label+"|out")
		next += 2
		return in, out
	}
	for i, e := range events {
		switch {
		case e.Kind == KindMove && e.MovePurpose == purpose:
			in, out := eventNodes("M" + itoa(e.Seq))
			net.moveIn[i], net.moveOut[i] = in, out
			net.moveMeta[i] = &events[i]
		case e.Kind == KindRecall && a.lots[e.RefLot].Purpose == purpose:
			in, out := eventNodes("R" + itoa(e.Seq))
			net.recallIn[i], net.recallOut[i] = in, out
			net.recallMeta[i] = &events[i]
		}
	}
	// Balance z-nodes: one per team that participates in this purpose.
	teams := map[string]bool{}
	for _, c := range classes {
		teams[c.team] = true
	}
	zNode := map[string]int{}
	teamList := make([]string, 0, len(teams))
	for tm := range teams {
		teamList = append(teamList, tm)
	}
	sort.Strings(teamList)
	for _, tm := range teamList {
		labels = append(labels, "Z|"+tm+"|"+purpose)
		zNode[tm] = next
		next++
	}
	totalBlocks := int64(0)
	for _, l := range a.lots {
		if l.Purpose == purpose {
			totalBlocks += l.Blocks
		}
	}
	net.inf = totalBlocks + 1
	net.d = NewDinic(next, labels)

	lotBlocks := func(lotID string) int64 { return a.lots[lotID].Blocks }

	// Carry edges between consecutive boundaries of each class.
	for _, c := range classes {
		nodes := net.boundary[c]
		capB := lotBlocks(c.lot)
		for i := info.birth[c]; i < n; i++ {
			net.d.AddEdge(nodes[i], nodes[i+1], 0, capB,
				"carry", "hold credit across tick; expiry is fixed by class identity")
		}
	}
	// Event wiring.
	for i, e := range events {
		switch e.Kind {
		case KindAllot:
			lot := a.lots[e.LotID]
			if lot.Purpose != purpose {
				continue
			}
			if cons.skipLot == e.LotID {
				continue // exclusion test: pretend this lot was never allotted
			}
			c := class{team: e.Team, lot: e.LotID, expiry: lot.ValidUntil}
			to := net.boundary[c][i+1]
			// Fixed injection: every allotted block enters the network.
			net.d.AddEdge(net.s, to, lot.Blocks, lot.Blocks,
				"allot:"+e.LotID, "entitlement lot injection (fixed)")
		case KindRecall:
			lot := a.lots[e.RefLot]
			if lot.Purpose != purpose || cons.skipLot == e.RefLot {
				continue
			}
			need := e.Quantity / unit
			rin, rout := net.recallIn[i], net.recallOut[i]
			// Eligible holder classes only: expiry gating excludes stale buckets.
			for c, nodes := range net.boundary {
				if c.team != e.Team || c.lot != e.RefLot || c.expiry <= e.AtTick {
					continue
				}
				if nodes[i] < 0 {
					continue // class not yet born at this event
				}
				ei := net.d.AddEdge(nodes[i], rin, 0, lotBlocks(e.RefLot),
					"recall-src:"+e.RefLot, "recall may only take live blocks of the named lot")
				net.recallSrc[i] = append(net.recallSrc[i], sourceEdgeRef{fromNode: nodes[i], edgeIdx: ei, class: c})
			}
			net.d.AddEdge(rin, rout, need, need, "recall-fixed", "exact recalled quantity")
			net.d.AddEdge(rout, net.t, need, need, "recall-drain", "recalled credit leaves the ledger")
		case KindMove:
			if e.MovePurpose != purpose {
				continue
			}
			need := e.Amount / unit
			mi, mo := net.moveIn[i], net.moveOut[i]
			dst := e.ToTeam
			if dst == "" {
				dst = e.Team
			}
			for c, nodes := range net.boundary {
				if c.team != e.Team || a.lots[c.lot].Purpose != purpose || c.expiry <= e.AtTick {
					continue
				}
				if cons.skipLot == c.lot || nodes[i] < 0 {
					continue
				}
				cap := lotBlocks(c.lot)
				reason := "source must be live, same purpose, same team"
				if cons.blockMove == i && cons.forbidClass && c == cons.blockClass {
					cap = 0 // non-uniqueness probe: forbid this contributor
					reason = "forbidden by perturbation probe"
				}
				ei := net.d.AddEdge(nodes[i], mi, 0, cap, "move-src", reason)
				if cap > 0 {
					net.moveSrc[i] = append(net.moveSrc[i], sourceEdgeRef{fromNode: nodes[i], edgeIdx: ei, class: c})
				}
			}
			net.d.AddEdge(mi, mo, need, need, "move-fixed", "exact moved quantity passes the task")
			caps := info.moveCap[i]
			for lotID, capExp := range caps {
				if cons.skipLot == lotID {
					continue
				}
				dc := class{team: dst, lot: lotID, expiry: capExp}
				nodes, ok := net.boundary[dc]
				if !ok || nodes[i+1] < 0 {
					continue
				}
				net.d.AddEdge(mo, nodes[i+1], 0, lotBlocks(lotID),
					"move-dst", "destination inherits source purpose and earliest expiry cap")
			}
		}
	}
	// Terminal drains: final balances (exact) and natural expiry before audit.
	balNeed := map[string]int64{} // team -> blocks
	for _, b := range a.ledger.Balances {
		if b.Purpose == purpose {
			balNeed[b.Team] = b.Quantity / unit
		}
	}
	for _, c := range classes {
		node := net.boundary[c][n]
		if c.expiry <= a.ledger.AuditTick {
			net.d.AddEdge(node, net.t, 0, lotBlocks(c.lot),
				"expiry-vanish", "dead authorization past its validity window")
			continue
		}
		net.terminal[c] = node
		z := zNode[c.team]
		net.d.AddEdge(node, z, 0, lotBlocks(c.lot),
			"balance-src", "surviving credit counts toward the team's final balance")
	}
	for team, need := range balNeed {
		z := zNode[team]
		net.d.AddEdge(z, net.t, need, need, "balance-drain", "recorded net balance (exact)")
	}
	return net
}

func (n *partitionNet) edgeCount() int {
	cnt := 0
	for _, adj := range n.d.g {
		for _, e := range adj {
			if len(e.label) < 4 || e.label[:4] != "rev:" {
				cnt++
			}
		}
	}
	return cnt
}
