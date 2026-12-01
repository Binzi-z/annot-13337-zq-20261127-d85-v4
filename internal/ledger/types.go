// Package ledger implements an offline auditor for synthetic emergency-access
// credit ledgers. All quantities are non-negative integers measured in a
// lot-specific minimum unit; all time values are abstract integer ticks
// (validity is the half-open interval [ValidFrom, ValidUntil)).
package ledger

import (
	"errors"
	"fmt"
	"sort"
)

// EventKind enumerates the three ledger events.
type EventKind string

const (
	// KindAllot: the center creates a new entitlement lot and hands it to a team.
	KindAllot EventKind = "allot"
	// KindMove: a team moves (splits/forwards) credit, optionally to another team.
	KindMove EventKind = "move"
	// KindRecall: the center pulls credit back, naming a concrete lot.
	KindRecall EventKind = "recall"
)

// Event is one ledger entry. Only the fields matching Kind are meaningful.
type Event struct {
	Seq    int       `json:"seq"`
	AtTick int64     `json:"atTick"`
	Kind   EventKind `json:"kind"`
	Team   string    `json:"team"` // acting / holding team

	// allot
	LotID      string `json:"lotId,omitempty"`
	Purpose    string `json:"purpose,omitempty"`
	ValidFrom  int64  `json:"validFrom,omitempty"`
	ValidUntil int64  `json:"validUntil,omitempty"`
	Unit       int64  `json:"unit,omitempty"` // minimum integer unit; quantity is a multiple of it
	Quantity   int64  `json:"quantity,omitempty"`

	// move (optional destination; empty destination = internal split / earmark)
	ToTeam      string       `json:"toTeam,omitempty"`
	Amount      int64        `json:"amount,omitempty"`
	MovePurpose string       `json:"movePurpose,omitempty"` // purpose restriction of the move
	Sources     []SourceHint `json:"sources,omitempty"`     // optional; absent => disputed provenance

	// recall (references a concrete lot, never a balance total)
	RefLot   string `json:"refLot,omitempty"`
	RefBatch string `json:"refBatch,omitempty"` // optional recorded batch label
}

// SourceHint is a recorded (possibly incomplete) source allocation detail on a
// move. Hints are lower bounds: at least this much credit of the named lot must
// be consumed. An empty Sources slice on a move means provenance is missing and
// the auditor must discover every decomposition consistent with the constraints.
type SourceHint struct {
	LotID    string `json:"lotId"`
	Quantity int64  `json:"quantity"`
}

// FinalBalance is the recorded net balance per team per purpose at audit time.
// Equal net balances alone do not prove lineage: expired authorizations may
// have been reused behind a correct total.
type FinalBalance struct {
	Team     string `json:"team"`
	Purpose  string `json:"purpose"`
	Quantity int64  `json:"quantity"`
}

// Ledger is the full synthetic input document.
type Ledger struct {
	Synthetic bool           `json:"synthetic"`
	Events    []Event        `json:"events"`
	Balances  []FinalBalance `json:"balances"`
	AuditTick int64          `json:"auditTick"`
}

// LotInfo describes an originating entitlement lot.
type LotInfo struct {
	LotID      string
	Team       string // original receiving team
	Purpose    string
	ValidFrom  int64
	ValidUntil int64
	Unit       int64
	Quantity   int64 // in Unit multiples
	AllotSeq   int
	AllotTick  int64
	Blocks     int64 // Quantity / Unit
}

// lotOrder records allot order for deterministic output.
type parsedLedger struct {
	ledger *Ledger
	lots   map[string]*LotInfo
	order  []string
}

// Validate performs static checks and normalizes event order. It returns the
// parsed lot table. Semantic lineage feasibility is checked later by the engines.
func Validate(l *Ledger) (map[string]*LotInfo, []string, error) {
	if l == nil {
		return nil, nil, errors.New("nil ledger")
	}
	if !l.Synthetic {
		return nil, nil, errors.New("input must be marked synthetic (offline checker only accepts synthetic data)")
	}
	seenID := map[string]bool{}
	seenSeq := map[int]bool{}
	lots := map[string]*LotInfo{}
	var order []string
	teams := map[string]bool{}
	for i := range l.Events {
		e := &l.Events[i]
		if e.Seq == 0 {
			e.Seq = i + 1
		}
		if seenSeq[e.Seq] {
			return nil, nil, fmt.Errorf("duplicate event seq %d", e.Seq)
		}
		seenSeq[e.Seq] = true
		if e.Team == "" {
			return nil, nil, fmt.Errorf("event %d: missing team", e.Seq)
		}
		teams[e.Team] = true
		switch e.Kind {
		case KindAllot:
			if e.LotID == "" {
				return nil, nil, fmt.Errorf("event %d: allot missing lotId", e.Seq)
			}
			if seenID[e.LotID] {
				return nil, nil, fmt.Errorf("event %d: duplicate lotId %q", e.Seq, e.LotID)
			}
			seenID[e.LotID] = true
			if e.Purpose == "" {
				return nil, nil, fmt.Errorf("event %d: lot %q missing purpose", e.Seq, e.LotID)
			}
			if e.ValidUntil <= e.ValidFrom {
				return nil, nil, fmt.Errorf("event %d: lot %q empty validity window [%d,%d)", e.Seq, e.LotID, e.ValidFrom, e.ValidUntil)
			}
			if e.Unit <= 0 {
				return nil, nil, fmt.Errorf("event %d: lot %q unit must be positive", e.Seq, e.LotID)
			}
			if e.Quantity <= 0 || e.Quantity%e.Unit != 0 {
				return nil, nil, fmt.Errorf("event %d: lot %q quantity %d must be a positive multiple of unit %d", e.Seq, e.LotID, e.Quantity, e.Unit)
			}
			lots[e.LotID] = &LotInfo{
				LotID:      e.LotID,
				Team:       e.Team,
				Purpose:    e.Purpose,
				ValidFrom:  e.ValidFrom,
				ValidUntil: e.ValidUntil,
				Unit:       e.Unit,
				Quantity:   e.Quantity,
				AllotSeq:   e.Seq,
				AllotTick:  e.AtTick,
				Blocks:     e.Quantity / e.Unit,
			}
			order = append(order, e.LotID)
		case KindMove:
			if e.Amount <= 0 {
				return nil, nil, fmt.Errorf("event %d: move amount must be positive", e.Seq)
			}
			if e.MovePurpose == "" {
				return nil, nil, fmt.Errorf("event %d: move missing purpose", e.Seq)
			}
			if e.ToTeam != "" {
				teams[e.ToTeam] = true
			}
			// Every lot that could fund this purpose move shares a common unit; the
			// moved amount must be expressible in that minimum unit.
			moveUnit := int64(-1)
			for _, lot := range lots {
				if lot.Purpose == e.MovePurpose {
					if moveUnit < 0 {
						moveUnit = lot.Unit
					} else if lot.Unit != moveUnit {
						moveUnit = -2 // heterogeneous units: checked per hint below
					}
				}
			}
			if moveUnit > 0 && e.Amount%moveUnit != 0 {
				return nil, nil, fmt.Errorf("event %d: move amount %d not a multiple of the purpose minimum unit %d", e.Seq, e.Amount, moveUnit)
			}
			hintSum := int64(0)
			hintLots := map[string]bool{}
			for _, h := range e.Sources {
				if h.LotID == "" || h.Quantity <= 0 {
					return nil, nil, fmt.Errorf("event %d: invalid source hint", e.Seq)
				}
				if hintLots[h.LotID] {
					return nil, nil, fmt.Errorf("event %d: repeated hint lot %q", e.Seq, h.LotID)
				}
				hintLots[h.LotID] = true
				hintSum += h.Quantity
			}
			if hintSum > e.Amount {
				return nil, nil, fmt.Errorf("event %d: source hints %d exceed move amount %d", e.Seq, hintSum, e.Amount)
			}
		case KindRecall:
			if e.RefLot == "" {
				return nil, nil, fmt.Errorf("event %d: recall must reference a concrete lot", e.Seq)
			}
			if e.Quantity <= 0 {
				return nil, nil, fmt.Errorf("event %d: recall quantity must be positive", e.Seq)
			}
		default:
			return nil, nil, fmt.Errorf("event %d: unknown kind %q", e.Seq, e.Kind)
		}
	}
	// Hint/recall lots must exist and be allotted before the referencing event.
	for _, e := range l.Events {
		switch e.Kind {
		case KindMove:
			for _, h := range e.Sources {
				lot, ok := lots[h.LotID]
				if !ok {
					return nil, nil, fmt.Errorf("event %d: hint references unknown lot %q", e.Seq, h.LotID)
				}
				if lot.AllotSeq >= e.Seq {
					return nil, nil, fmt.Errorf("event %d: hint lot %q not yet allotted", e.Seq, h.LotID)
				}
				if h.Quantity%lot.Unit != 0 {
					return nil, nil, fmt.Errorf("event %d: hint quantity for %q not a multiple of unit %d", e.Seq, h.LotID, lot.Unit)
				}
			}
		case KindRecall:
			lot, ok := lots[e.RefLot]
			if !ok {
				return nil, nil, fmt.Errorf("event %d: recall references unknown lot %q", e.Seq, e.RefLot)
			}
			if lot.AllotSeq >= e.Seq {
				return nil, nil, fmt.Errorf("event %d: recalled lot %q not yet allotted", e.Seq, e.RefLot)
			}
			if e.Quantity%lot.Unit != 0 {
				return nil, nil, fmt.Errorf("event %d: recall quantity for %q not a multiple of unit %d", e.Seq, e.RefLot, lot.Unit)
			}
		}
	}
	for _, b := range l.Balances {
		if !teams[b.Team] {
			return nil, nil, fmt.Errorf("balance for unknown team %q", b.Team)
		}
		if b.Quantity < 0 {
			return nil, nil, fmt.Errorf("negative balance for %q/%q", b.Team, b.Purpose)
		}
		if _, ok := lotsByPurpose(lots)[b.Purpose]; !ok {
			return nil, nil, fmt.Errorf("balance purpose %q matches no lot", b.Purpose)
		}
	}
	// Deterministic order: tick, then seq. Same-tick events keep their relative
	// recorded order, which lets a same-tick allot precede a recall/move.
	sort.SliceStable(l.Events, func(i, j int) bool {
		if l.Events[i].AtTick != l.Events[j].AtTick {
			return l.Events[i].AtTick < l.Events[j].AtTick
		}
		return l.Events[i].Seq < l.Events[j].Seq
	})
	return lots, order, nil
}

func lotsByPurpose(lots map[string]*LotInfo) map[string]*LotInfo {
	out := map[string]*LotInfo{}
	for id, l := range lots {
		out[l.Purpose] = l
		_ = id
	}
	return out
}
