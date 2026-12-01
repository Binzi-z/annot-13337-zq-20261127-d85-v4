package ledger

import "time"

// PieceUse records how much of one originating lot an event consumed.
type PieceUse struct {
	LotID    string `json:"lotId"`
	Expiry   int64  `json:"expiry"` // expiry carried by the consumed pieces
	Unit     int64  `json:"unit"`
	Blocks   int64  `json:"blocks"`   // number of minimum-unit blocks
	Quantity int64  `json:"quantity"` // Blocks * Unit
}

// TraceStep is one auditable step of a concrete feasible decomposition.
type TraceStep struct {
	Seq      int        `json:"seq"`
	Kind     EventKind  `json:"kind"`
	AtTick   int64      `json:"atTick"`
	Team     string     `json:"team"`
	ToTeam   string     `json:"toTeam,omitempty"`
	Purpose  string     `json:"purpose,omitempty"`
	RefLot   string     `json:"refLot,omitempty"`
	RefBatch string     `json:"refBatch,omitempty"`
	Amount   int64      `json:"amount,omitempty"`
	Used     []PieceUse `json:"used,omitempty"`
}

// SurvivingBlock is credit still live at the audit tick in a witness solution.
type SurvivingBlock struct {
	Team       string `json:"team"`
	Purpose    string `json:"purpose"`
	LotID      string `json:"lotId"`
	ValidUntil int64  `json:"validUntil"`
	Unit       int64  `json:"unit"`
	Quantity   int64  `json:"quantity"`
}

// Certificate is a machine-verifiable proof of infeasibility.
type Certificate struct {
	// Kind is "cut" (supply/demand min-cut) or "timeGap" (shortest deficient window).
	Kind    string `json:"kind"`
	Purpose string `json:"purpose,omitempty"`
	// Cut fields.
	ReachableNodes []string  `json:"reachableNodes,omitempty"`
	CutEdges       []CutEdge `json:"cutEdges,omitempty"`
	CutCapacity    int64     `json:"cutCapacity,omitempty"`
	RequiredFlow   int64     `json:"requiredFlow,omitempty"`
	// Time-gap fields.
	WindowStart int64  `json:"windowStart,omitempty"`
	WindowEnd   int64  `json:"windowEnd,omitempty"`
	Supply      int64  `json:"supply,omitempty"`
	Demand      int64  `json:"demand,omitempty"`
	Explanation string `json:"explanation,omitempty"`
}

// CutEdge is one edge crossing a min-cut, with node labels for re-verification.
type CutEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Capacity int64  `json:"capacity"`
	Lower    int64  `json:"lower,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// LotVerdict summarizes the status of an originating lot.
type LotVerdict struct {
	LotID     string `json:"lotId"`
	Purpose   string `json:"purpose"`
	Mandatory bool   `json:"mandatory"` // infeasible once this lot is removed
	// UsedInWitness is true when the witness decomposition consumes (moves/recalls) it.
	UsedInWitness bool `json:"usedInWitness"`
	// HeldInWitness is true when some of the lot survives to the audit tick.
	HeldInWitness bool `json:"heldInWitness"`
}

// Stats carries the measured scale/performance figures required by the task.
type Stats struct {
	Events          int           `json:"events"`
	Allotments      int           `json:"allotments"`
	DisputedMoves   int           `json:"disputedMoves"` // moves with no source details
	Partitions      int           `json:"partitions"`    // recomputed independent solve partitions
	NetworkNodes    int           `json:"networkNodes,omitempty"`
	NetworkEdges    int           `json:"networkEdges,omitempty"`
	EnumStates      int           `json:"enumStates,omitempty"`
	SolutionsFound  int           `json:"solutionsFound"`
	SolutionsCapped bool          `json:"solutionsCapped"`
	Elapsed         time.Duration `json:"elapsed"`
	DisputedElapsed time.Duration `json:"disputedElapsed"` // time spent on disputed provenance only
}

// Report is the full offline audit result.
type Report struct {
	Feasible      bool         `json:"feasible"`
	Engine        string       `json:"engine"` // "enumerator" or "maxflow"
	LedgerNote    string       `json:"ledgerNote"`
	MandatoryLots []LotVerdict `json:"lotVerdicts"`
	Witness       *Witness     `json:"witness,omitempty"`
	Certificate   *Certificate `json:"certificate,omitempty"`
	Stats         Stats        `json:"stats"`
	NonUnique     bool         `json:"nonUnique"` // true when more than one decomposition exists
}

// Witness is one feasible decomposition with full provenance evidence. It is
// explicitly a witness, never a claim of unique history.
type Witness struct {
	Trace     []TraceStep      `json:"trace"`
	Surviving []SurvivingBlock `json:"surviving"`
	LotUsage  map[string]int64 `json:"lotUsage"` // raw quantity consumed per lot
}

// SolveOptions controls engine selection and enumeration depth.
type SolveOptions struct {
	// ForceEngine forces "enumerator" or "maxflow"; empty selects automatically.
	ForceEngine string
	// MaxSolutions bounds distinct decompositions materialized by the enumerator.
	MaxSolutions int
	// EnumStateCap aborts enumeration and falls back to the flow engine.
	EnumStateCap int
}

// DefaultSolveOptions returns the standard auditing options.
func DefaultSolveOptions() SolveOptions {
	return SolveOptions{MaxSolutions: 64, EnumStateCap: 200000}
}

// Solve validates and audits a ledger.
func Solve(l *Ledger, opts SolveOptions) (*Report, error) {
	lots, order, err := Validate(l)
	if err != nil {
		return nil, err
	}
	a := &auditor{ledger: l, lots: lots, lotOrder: order, opts: opts}
	return a.run()
}
