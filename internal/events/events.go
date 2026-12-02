// Package events retains source taps and assigns them to published runs.
package events

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"fareweave/internal/catalog"
)

type Kind string

const (
	Board  Kind = "board"
	Alight Kind = "alight"
)

// Issue codes returned by assignment and journey reconstruction.
const (
	// IssueStopOrderMismatch means the voucher's specified stop order points at
	// a run stop whose station identity differs from the reader code's station.
	IssueStopOrderMismatch = "stop_order_mismatch"
	// IssueAmbiguousStop means the reader resolved to a physical station that
	// the run visits more than once and the evidence does not identify which
	// actual stop occurrence was used. The raw record is retained unresolved.
	IssueAmbiguousStop = "ambiguous_stop"
)

type Tap struct {
	ID      string    `json:"id"`
	Card    string    `json:"card"`
	RunID   string    `json:"run_id"`
	Vehicle string    `json:"vehicle"`
	Reader  string    `json:"reader"`
	Code    string    `json:"code"`
	At      time.Time `json:"at"`
	Kind    Kind      `json:"kind"`
	Paid    int64     `json:"paid_cents"`

	// StopOrder is the voucher-reported ordinal of the actual stop within the
	// run, counted from 1 in visiting order. Zero means the evidence does not
	// specify a stop order. Loop runs may list the same station at several
	// ordinals; the order is what distinguishes those visits.
	StopOrder int `json:"stop_order,omitempty"`
}

// tapOrderAliases accepts the same stop-order evidence under the field names
// and conventions used by different voucher readers. The canonical field is
// stop_order (1-based ordinal). Names carrying "index"/"position" are 0-based
// run positions and are normalized to the canonical 1-based ordinal.
type tapOrderAliases struct {
	StopSeq      *int `json:"stop_seq"`
	StopOrdinal  *int `json:"stop_ordinal"`
	Ordinal      *int `json:"ordinal"`
	Order        *int `json:"order"`
	Seq          *int `json:"seq"`
	StopNo       *int `json:"stop_no"`
	StopNumber   *int `json:"stop_number"`
	StopIndex    *int `json:"stop_index"`
	StopPosition *int `json:"stop_position"`
	Position     *int `json:"position"`
}

// UnmarshalJSON keeps the strict core tap contract while accepting the
// stop-order spellings produced by loop-aware vouchers. Unknown fields are
// ignored here because the HTTP decoder's strict mode is bypassed for a type
// implementing json.Unmarshaler; core validation still rejects incomplete
// evidence.
func (t *Tap) UnmarshalJSON(data []byte) error {
	type plain Tap
	var decoded struct {
		plain
		tapOrderAliases
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*t = Tap(decoded.plain)
	if t.StopOrder != 0 {
		return nil
	}
	// 1-based ordinal spellings.
	for _, value := range []*int{
		decoded.StopSeq, decoded.StopOrdinal, decoded.Ordinal,
		decoded.Order, decoded.Seq, decoded.StopNo, decoded.StopNumber,
	} {
		if value != nil && *value != 0 {
			t.StopOrder = *value
			return nil
		}
	}
	// 0-based position spellings -> 1-based ordinal.
	for _, value := range []*int{decoded.StopIndex, decoded.StopPosition, decoded.Position} {
		if value != nil {
			t.StopOrder = *value + 1
			return nil
		}
	}
	return nil
}

type Assignment struct {
	Tap Tap `json:"tap"`
	// Stop is the physical station identity resolved from the reader code. It
	// stays stable across repeated visits so transfer matching still works.
	Stop string `json:"stop,omitempty"`
	// Position is the 0-based index of the resolved actual stop occurrence in
	// the run's ordered stops; segment distance is the difference of positions.
	// It is -1 when the assignment could not be resolved.
	Position int `json:"position"`
	// StopOrder is the resolved 1-based ordinal of the actual stop occurrence.
	StopOrder int `json:"stop_order,omitempty"`
	// Candidates lists every 0-based occurrence of the resolved station when
	// the evidence cannot pick one; empty for uniquely resolved stops.
	Candidates []int  `json:"candidates,omitempty"`
	ServiceDay string `json:"service_day,omitempty"`
	Route      string `json:"route,omitempty"`
	Carrier    string `json:"carrier,omitempty"`
	Issue      string `json:"issue,omitempty"`
}

func (t Tap) Validate() error {
	if t.ID == "" || t.Card == "" || t.RunID == "" || t.Vehicle == "" ||
		t.Reader == "" || t.Code == "" || t.At.IsZero() {
		return fmt.Errorf("tap identity, card, run, vehicle, reader, code and time are required")
	}
	if t.Kind != Board && t.Kind != Alight {
		return fmt.Errorf("invalid tap kind %q", t.Kind)
	}
	if t.Paid < 0 || t.Paid > 1_000_000 || (t.Kind == Alight && t.Paid != 0) {
		return fmt.Errorf("invalid payment for %s tap", t.Kind)
	}
	return nil
}

// Add normalizes the occurrence time before comparing a retransmission.
func Add(index map[string]Tap, t Tap) (bool, error) {
	if err := t.Validate(); err != nil {
		return false, err
	}
	t.At = t.At.UTC()
	if old, exists := index[t.ID]; exists {
		old.At = old.At.UTC()
		if old != t {
			return false, fmt.Errorf("tap %q conflicts with stored evidence", t.ID)
		}
		return false, nil
	}
	index[t.ID] = t
	return true, nil
}

func Assign(c catalog.Catalog, tap Tap) Assignment {
	a := Assignment{Tap: tap, Position: -1}
	run, found := c.Runs[tap.RunID]
	if !found {
		a.Issue = "unknown_run"
		return a
	}
	a.ServiceDay = catalog.ServiceDay(run.Start)
	a.Route, a.Carrier = run.Route, run.Carrier
	switch {
	case tap.Vehicle != run.Vehicle:
		a.Issue = "vehicle_mismatch"
	case tap.At.Before(run.Start) || tap.At.After(run.End):
		a.Issue = "outside_run"
	default:
		stop, ok := c.Resolve(tap.Code, tap.At)
		if !ok {
			a.Issue = "unknown_stop_code"
			return a
		}
		// The physical station identity is always retained for transfer
		// matching, even when the run visits it more than once.
		a.Stop = stop
		positions := run.Positions(stop)
		if len(positions) == 0 {
			a.Issue = "stop_not_on_run"
			return a
		}
		switch {
		case tap.StopOrder > 0:
			// The voucher names the actual stop order (1-based). Its station
			// code must agree with the reader-resolved station; otherwise the
			// evidence is contradictory and stays pending verification.
			index := tap.StopOrder - 1
			if index < 0 || index >= len(run.Stops) || run.Stops[index] != stop {
				a.Candidates = positions
				a.Issue = IssueStopOrderMismatch
				return a
			}
			a.Position = index
			a.StopOrder = tap.StopOrder
		case len(positions) == 1:
			a.Position = positions[0]
			a.StopOrder = positions[0] + 1
		default:
			// The same physical station occurs at several stop orders and the
			// voucher gives no distinguishing order: the visit cannot be pinned
			// down. Keep the raw record visible with its candidates instead of
			// guessing an occurrence; neighboring resolved legs still compute.
			a.Candidates = positions
			a.Issue = IssueAmbiguousStop
		}
	}
	return a
}

// Ordered provides the same event order for card inspection and settlement.
func Ordered(c catalog.Catalog, taps map[string]Tap, card string) []Assignment {
	rows := make([]Assignment, 0)
	for _, t := range taps {
		if card == "" || t.Card == card {
			rows = append(rows, Assign(c, t))
		}
	}
	slices.SortFunc(rows, func(a, b Assignment) int {
		if cmp := a.Tap.At.Compare(b.Tap.At); cmp != 0 {
			return cmp
		}
		if a.Tap.Kind != b.Tap.Kind {
			if a.Tap.Kind == Alight {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Tap.ID, b.Tap.ID)
	})
	return rows
}
