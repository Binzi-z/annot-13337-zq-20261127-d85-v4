package ledger

import "sort"

// dinicEdge is one residual-network edge.
type dinicEdge struct {
	to     int
	rev    int
	cap    int64
	lower  int64 // original lower bound (kept for certificates)
	label  string
	reason string
}

// Dinic is a residual max-flow network over integer capacities.
type Dinic struct {
	n      int
	g      [][]dinicEdge
	labels []string
}

// NewDinic builds an empty network with n nodes.
func NewDinic(n int, labels []string) *Dinic {
	return &Dinic{n: n, g: make([][]dinicEdge, n), labels: labels}
}

// AddEdge adds a directed capacity edge with an optional lower bound and
// returns the edge's index in the from-node adjacency for later flow read-back.
// cap is the TOTAL upper bound (lower <= cap); the residual network stores only
// the slack cap-lower, while FlowOn adds the mandatory lower back.
func (d *Dinic) AddEdge(from, to int, lower, cap int64, label, reason string) int {
	if lower > cap {
		panic("lower bound exceeds capacity on edge " + label)
	}
	ei := len(d.g[from])
	d.g[from] = append(d.g[from], dinicEdge{to: to, rev: len(d.g[to]), cap: cap - lower, lower: lower, label: label, reason: reason})
	d.g[to] = append(d.g[to], dinicEdge{to: from, rev: ei, cap: 0, label: "rev:" + label})
	return ei
}

func (d *Dinic) bfs(s, t int, level []int) bool {
	for i := range level {
		level[i] = -1
	}
	level[s] = 0
	q := []int{s}
	for len(q) > 0 {
		v := q[0]
		q = q[1:]
		for _, e := range d.g[v] {
			if e.cap > 0 && level[e.to] < 0 {
				level[e.to] = level[v] + 1
				q = append(q, e.to)
			}
		}
	}
	return level[t] >= 0
}

func (d *Dinic) dfs(v, t int, pushed int64, level, it []int) int64 {
	if v == t || pushed == 0 {
		return pushed
	}
	for ; it[v] < len(d.g[v]); it[v]++ {
		e := &d.g[v][it[v]]
		if e.cap > 0 && level[e.to] == level[v]+1 {
			tr := d.dfs(e.to, t, minInt64(pushed, e.cap), level, it)
			if tr > 0 {
				e.cap -= tr
				d.g[e.to][e.rev].cap += tr
				return tr
			}
		}
	}
	return 0
}

// MaxFlow runs Dinic and returns the total pushed from s to t.
func (d *Dinic) MaxFlow(s, t int) int64 {
	level := make([]int, d.n)
	var flow int64
	for d.bfs(s, t, level) {
		it := make([]int, d.n)
		for {
			f := d.dfs(s, t, 1<<62, level, it)
			if f == 0 {
				break
			}
			flow += f
		}
	}
	return flow
}

// FlowOn returns the realized flow on edge index ei of node v (lower + used cap).
func (d *Dinic) FlowOn(v, ei int) int64 {
	e := d.g[v][ei]
	// Residual capacity of the reverse edge equals flow sent on this edge.
	rev := d.g[e.to][e.rev]
	return e.lower + rev.cap
}

// Reachable returns nodes reachable from s in the final residual graph, i.e.
// the source side of a minimum s-t cut.
func (d *Dinic) Reachable(s int) map[int]bool {
	seen := make(map[int]bool, d.n)
	seen[s] = true
	q := []int{s}
	for len(q) > 0 {
		v := q[0]
		q = q[1:]
		for _, e := range d.g[v] {
			if e.cap > 0 && !seen[e.to] {
				seen[e.to] = true
				q = append(q, e.to)
			}
		}
	}
	return seen
}

// CutEdges lists forward edges crossing the cut (reachable -> not reachable),
// ordered deterministically for reproducible certificates.
func (d *Dinic) CutEdges(side map[int]bool) []CutEdge {
	var out []CutEdge
	for v := 0; v < d.n; v++ {
		if !side[v] {
			continue
		}
		for _, e := range d.g[v] {
			if e.to < 0 || !side[e.to] {
				// Skip pure reverse edges (reverse edges carry empty labels).
				if len(e.label) > 3 && e.label[:4] == "rev:" {
					continue
				}
				out = append(out, CutEdge{
					From:     d.safeLabel(v),
					To:       d.safeLabel(e.to),
					Capacity: e.cap + e.lower,
					Lower:    e.lower,
					Reason:   e.reason,
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

func (d *Dinic) safeLabel(v int) string {
	if v >= 0 && v < len(d.labels) && d.labels[v] != "" {
		return d.labels[v]
	}
	return nodePlaceholder(v)
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// nodePlaceholder names auxiliary nodes without depending on caller labels.
func nodePlaceholder(v int) string {
	return "node#" + itoa(v)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	pos := len(buf)
	for v > 0 {
		pos--
		buf[pos] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}

// FeasibleCirculation solves a lower-bounded flow problem. It wraps the caller
// network with a super source SS and super sink TT, adds the standard demand
// balances plus a T->S infinity edge, and reports whether a feasible
// circulation exists. On success the realized flows on original edges already
// satisfy every lower bound.
type circulation struct {
	d            *Dinic
	ss, tt       int
	origS, origT int
	inf          int64
	required     int64
}

// BuildCirculation augments an existing Dinic network (whose nodes occupy
// indices 0..n-1) with lower-bound feasibility machinery.
func BuildCirculation(d *Dinic, s, t int, inf int64) *circulation {
	origN := d.n
	ss, tt := origN, origN+1
	d.n += 2
	d.g = append(d.g, nil, nil)
	d.labels = append(d.labels, "SUPER_SOURCE", "SUPER_SINK")
	balance := make([]int64, d.n)
	for v := 0; v < origN; v++ {
		for _, e := range d.g[v] {
			if len(e.label) > 3 && e.label[:4] == "rev:" {
				continue
			}
			balance[v] -= e.lower
			balance[e.to] += e.lower
		}
	}
	var required int64
	for v := 0; v < origN; v++ {
		switch {
		case balance[v] > 0:
			d.AddEdge(ss, v, 0, balance[v], "lb-supply", "lower-bound demand supply")
			required += balance[v]
		case balance[v] < 0:
			d.AddEdge(v, tt, 0, -balance[v], "lb-demand", "lower-bound demand drain")
		}
	}
	// T -> S lets the circulation reuse flow, turning the s-t problem into a
	// closed circulation while retaining feasibility equivalence.
	d.AddEdge(t, s, 0, inf, "T->S circulation", "circulation closure")
	return &circulation{d: d, ss: ss, tt: tt, origS: s, origT: t, inf: inf, required: required}
}

// Solve returns true when every lower bound can be met simultaneously, i.e.
// the max flow out of the super source saturates every required supply edge.
func (c *circulation) Solve() bool {
	got := c.d.MaxFlow(c.ss, c.tt)
	return got == c.required
}

// CutSide returns the residual reachable set used for infeasibility proofs.
func (c *circulation) CutSide() map[int]bool {
	return c.d.Reachable(c.ss)
}
