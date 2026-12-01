package ledger

import (
	"sort"
)

// holderKey identifies credit of one lot held by one team in the optimistic
// (expiry-ignoring) replay used by the arithmetic gap analysis.
type holderKey struct {
	team string
	lot  string
}

// buildCertificate is used by the enumerator path: it first tries an arithmetic
// time-gap deficit window, which is independent of the solving engine.
func (a *auditor) buildCertificate() *Certificate {
	for _, p := range a.purposeOrder() {
		if gap := analyzeGap(a.ledger, a.lots, p); gap != nil {
			return gap
		}
	}
	return &Certificate{
		Kind:        "timeGap",
		Explanation: "no decomposition satisfies the recorded events and final balances",
	}
}

func (a *auditor) purposeOrder() []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range a.lots {
		if !seen[l.Purpose] {
			seen[l.Purpose] = true
			out = append(out, l.Purpose)
		}
	}
	sort.Strings(out)
	return out
}

// analyzeGap scans the ledger in event order with an optimistic, expiry-ignoring
// replay of holdings, and reports the shortest window in which the live,
// purpose-matched (and, for recalls, lot-matched) supply available to the
// acting team is strictly below the event's own demand. Every figure is
// recomputable directly from the input, so the certificate is independently
// checkable. A nil result means no single-event arithmetic deficit was found;
// subtler routing infeasibility is still captured by the min-cut certificate.
func analyzeGap(l *Ledger, lots map[string]*LotInfo, purpose string) *Certificate {
	hold := map[holderKey]int64{}
	var best *Certificate
	tryGap := func(startTick, endTick int64, team, lotFilter string, demand int64) {
		var supply int64
		for k, q := range hold {
			if k.team != team || q <= 0 {
				continue
			}
			lot := lots[k.lot]
			if lot.Purpose != purpose {
				continue
			}
			if lotFilter != "" && k.lot != lotFilter {
				continue
			}
			if lot.ValidUntil <= startTick { // credit already dead at the demand tick
				continue
			}
			supply += q
		}
		if supply >= demand {
			return
		}
		gap := &Certificate{
			Kind:        "timeGap",
			Purpose:     purpose,
			WindowStart: startTick,
			WindowEnd:   endTick,
			Supply:      supply,
			Demand:      demand,
			Explanation: "window [" + itoa(int(startTick)) + "," + itoa(int(endTick)) +
				"): live purpose-matched supply " + itoa(int(supply)) +
				" < demand " + itoa(int(demand)),
		}
		if best == nil || (endTick-startTick) < (best.WindowEnd-best.WindowStart) {
			best = gap
		}
	}
	for i, e := range l.Events {
		endTick := nextTick(l, i)
		switch e.Kind {
		case KindMove:
			if e.MovePurpose != purpose {
				continue
			}
			tryGap(e.AtTick, endTick, e.Team, "", e.Amount)
		case KindRecall:
			if lots[e.RefLot].Purpose != purpose {
				continue
			}
			tryGap(e.AtTick, endTick, e.Team, e.RefLot, e.Quantity)
		}
		applyReplay(e, hold, lots)
	}
	// Terminal window: recorded balances must be backed by still-live credit.
	balByTeam := map[string]int64{}
	for _, b := range l.Balances {
		if b.Purpose == purpose {
			balByTeam[b.Team] += b.Quantity
		}
	}
	teams := make([]string, 0, len(balByTeam))
	for tm := range balByTeam {
		teams = append(teams, tm)
	}
	sort.Strings(teams)
	for _, tm := range teams {
		tryGap(l.AuditTick, l.AuditTick, tm, "", balByTeam[tm])
	}
	return best
}

// nextTick returns the tick just after event i, used to name half-open windows.
func nextTick(l *Ledger, i int) int64 {
	if i+1 < len(l.Events) {
		return l.Events[i+1].AtTick
	}
	return l.AuditTick
}

// applyReplay updates the optimistic (expiry-ignoring) holder balances. Moves
// without source details spread consumption deterministically over the acting
// team's purpose-matched lots; this is only an upper-bound bookkeeping device.
func applyReplay(e Event, hold map[holderKey]int64, lots map[string]*LotInfo) {
	switch e.Kind {
	case KindAllot:
		hold[holderKey{e.Team, e.LotID}] += e.Quantity
	case KindRecall:
		k := holderKey{e.Team, e.RefLot}
		if hold[k] >= e.Quantity {
			hold[k] -= e.Quantity
		} else {
			hold[k] = 0
		}
	case KindMove:
		need := e.Amount
		var lotIDs []string
		for k := range hold {
			if k.team == e.Team && lots[k.lot].Purpose == e.MovePurpose {
				lotIDs = append(lotIDs, k.lot)
			}
		}
		sort.Strings(lotIDs)
		dst := e.ToTeam
		if dst == "" {
			dst = e.Team
		}
		for _, id := range lotIDs {
			if need <= 0 {
				break
			}
			k := holderKey{e.Team, id}
			take := hold[k]
			if take > need {
				take = need
			}
			hold[k] -= take
			hold[holderKey{dst, id}] += take
			need -= take
		}
	}
}

// cutCertificate turns the residual cut of the failed partition into a
// self-describing, independently re-checkable certificate.
func (a *auditor) cutCertificate(fr *flowResult) *Certificate {
	side := fr.cutSide
	cut := fr.net.d.CutEdges(side)
	var reachable []string
	for v := range side {
		if v < len(fr.net.d.labels) {
			reachable = append(reachable, fr.net.d.labels[v])
		}
	}
	sort.Strings(reachable)
	var capSum int64
	for _, ce := range cut {
		capSum += ce.Capacity
	}
	cert := &Certificate{
		Kind:           "cut",
		Purpose:        fr.purpose,
		ReachableNodes: reachable,
		CutEdges:       cut,
		CutCapacity:    capSum,
		RequiredFlow:   fr.cutNeed,
		Explanation: "lower-bound circulation infeasible for purpose " + fr.purpose +
			": cut capacity " + itoa(int(capSum)) + " cannot satisfy required flow " + itoa(int(fr.cutNeed)),
	}
	if gap := analyzeGap(a.ledger, a.lots, fr.purpose); gap != nil {
		cert.Explanation += " | arithmetic gap: " + gap.Explanation
		cert.WindowStart, cert.WindowEnd = gap.WindowStart, gap.WindowEnd
		cert.Supply, cert.Demand = gap.Supply, gap.Demand
	}
	return cert
}
