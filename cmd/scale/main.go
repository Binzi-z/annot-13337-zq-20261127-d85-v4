// Command scale runs the checker across increasing synthetic ledger sizes and
// reports measured item counts, recomputed partitions, and the time spent on
// disputed (missing-source) portions. Standard library only.
package main

import (
	"encoding/json"
	"flag"
	"fmt"

	"example.invalid/local-fixture/internal/ledger"
	"example.invalid/local-fixture/internal/synth"
)

type scaleRow struct {
	Label          string `json:"label"`
	Engine         string `json:"engine"`
	Events         int    `json:"events"`
	Allotments     int    `json:"allotments"`
	DisputedMoves  int    `json:"disputedMoves"`
	Partitions     int    `json:"partitions"`
	NetworkNodes   int    `json:"networkNodes"`
	NetworkEdges   int    `json:"networkEdges"`
	Feasible       bool   `json:"feasible"`
	ElapsedMicros  int64  `json:"elapsedMicros"`
	DisputedMicros int64  `json:"disputedMicros"`
	MandatoryLots  int    `json:"mandatoryLots"`
	NonUnique      bool   `json:"nonUnique"`
}

func main() {
	sizes := flag.Int("sizes", 6, "number of increasing flow-engine size points")
	flag.Parse()

	var rows []scaleRow
	// Flow-engine rows: every move omits source details (pure disputed provenance)
	// and each purpose has a single lot, so the time-expanded flow model is exact
	// and scales to large partitions.
	for k := 1; k <= *sizes; k++ {
		p := synth.Params{
			Teams:             4 + k,
			Purposes:          2 * k,
			LotsPerPurpose:    1,
			MovesPerLot:       4 + k,
			RecallsPerPurpose: 1,
			Unit:              1,
			AuditTick:         10000,
			DisputedFraction:  1.0,
		}
		l := synth.Generate(p)
		rep, err := ledger.Solve(l, ledger.DefaultSolveOptions())
		if err != nil {
			fmt.Println("scale: solve error:", err)
			continue
		}
		mandatory := 0
		for _, v := range rep.MandatoryLots {
			if v.Mandatory {
				mandatory++
			}
		}
		rows = append(rows, scaleRow{
			Label:          fmt.Sprintf("flow-n=%d", k),
			Engine:         rep.Engine,
			Events:         rep.Stats.Events,
			Allotments:     rep.Stats.Allotments,
			DisputedMoves:  rep.Stats.DisputedMoves,
			Partitions:     rep.Stats.Partitions,
			NetworkNodes:   rep.Stats.NetworkNodes,
			NetworkEdges:   rep.Stats.NetworkEdges,
			Feasible:       rep.Feasible,
			ElapsedMicros:  rep.Stats.Elapsed.Microseconds(),
			DisputedMicros: rep.Stats.DisputedElapsed.Microseconds(),
			MandatoryLots:  mandatory,
			NonUnique:      rep.NonUnique,
		})
	}
	// Enumerator rows: small multi-lot ledgers where provenance is genuinely
	// ambiguous; block-exact enumeration is authoritative and intentionally small.
	for _, lots := range []int{2, 3, 4} {
		p := synth.Params{
			Teams:             2,
			Purposes:          1,
			LotsPerPurpose:    lots,
			MovesPerLot:       2,
			RecallsPerPurpose: 1,
			Unit:              1,
			AuditTick:         10000,
			DisputedFraction:  1.0,
		}
		l := synth.Generate(p)
		rep, err := ledger.Solve(l, ledger.DefaultSolveOptions())
		if err != nil {
			fmt.Println("scale: enumerator solve error:", err)
			continue
		}
		mandatory := 0
		for _, v := range rep.MandatoryLots {
			if v.Mandatory {
				mandatory++
			}
		}
		rows = append(rows, scaleRow{
			Label:          fmt.Sprintf("enum-lots=%d", lots),
			Engine:         rep.Engine,
			Events:         rep.Stats.Events,
			Allotments:     rep.Stats.Allotments,
			DisputedMoves:  rep.Stats.DisputedMoves,
			Partitions:     rep.Stats.Partitions,
			NetworkNodes:   rep.Stats.NetworkNodes,
			NetworkEdges:   rep.Stats.NetworkEdges,
			Feasible:       rep.Feasible,
			ElapsedMicros:  rep.Stats.Elapsed.Microseconds(),
			DisputedMicros: rep.Stats.DisputedElapsed.Microseconds(),
			MandatoryLots:  mandatory,
			NonUnique:      rep.NonUnique,
		})
	}
	out, _ := json.MarshalIndent(rows, "", "  ")
	fmt.Println(string(out))
}
