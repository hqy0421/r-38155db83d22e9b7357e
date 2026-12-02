// Package catalog resolves vehicle runs and reader station codes.
package catalog

import (
	"errors"
	"slices"
	"sort"
	"time"
)

var operatingZone = time.FixedZone("UTC+08", 8*60*60)

type Alias struct {
	Code string    `json:"code"`
	Stop string    `json:"stop"`
	From time.Time `json:"from"`
}

type Run struct {
	ID      string    `json:"id"`
	Route   string    `json:"route"`
	Carrier string    `json:"carrier"`
	Vehicle string    `json:"vehicle"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Stops   []string  `json:"stops"`
}

type Catalog struct {
	Aliases map[string][]Alias `json:"aliases"`
	Runs    map[string]Run     `json:"runs"`
}

func New() Catalog {
	return Catalog{Aliases: make(map[string][]Alias), Runs: make(map[string]Run)}
}

func ServiceDay(at time.Time) string {
	return at.In(operatingZone).Add(-4 * time.Hour).Format(time.DateOnly)
}

func (r Run) Position(stop string) int {
	return slices.Index(r.Stops, stop)
}

// Positions returns every 0-based index at which stop occurs in the run, in
// the order the train actually stops there. Loop routes revisit the same
// physical station, so the same station identity can appear several times;
// each index is one distinguishable stop occurrence and the index gap is the
// segment distance counted by actual stop order.
func (r Run) Positions(stop string) []int {
	positions := make([]int, 0)
	for i, candidate := range r.Stops {
		if candidate == stop {
			positions = append(positions, i)
		}
	}
	return positions
}

// StopAtOrder resolves a voucher's 1-based stop order (the ordinal of the
// actual stop within the run) to its station identity.
func (r Run) StopAtOrder(order int) (string, bool) {
	if order < 1 || order > len(r.Stops) {
		return "", false
	}
	return r.Stops[order-1], true
}

func (c *Catalog) PutAlias(a Alias) error {
	if a.Code == "" || a.Stop == "" || a.From.IsZero() {
		return errors.New("code, stop and effective time are required")
	}
	a.From = a.From.UTC()
	history := c.Aliases[a.Code]
	i := sort.Search(len(history), func(i int) bool { return !history[i].From.Before(a.From) })
	if i < len(history) && history[i].From.Equal(a.From) {
		history[i] = a
	} else {
		history = slices.Insert(history, i, a)
	}
	c.Aliases[a.Code] = history
	return nil
}

func (c Catalog) Resolve(code string, at time.Time) (string, bool) {
	history := c.Aliases[code]
	i := sort.Search(len(history), func(i int) bool { return history[i].From.After(at) })
	if i == 0 {
		return "", false
	}
	return history[i-1].Stop, true
}

func (c *Catalog) PutRun(r Run) error {
	if r.ID == "" || r.Route == "" || r.Carrier == "" || r.Vehicle == "" ||
		r.Start.IsZero() || !r.End.After(r.Start) || len(r.Stops) < 2 || len(r.Stops) > 500 {
		return errors.New("run requires identity, route, carrier, vehicle, increasing times and 2–500 stops")
	}
	// Loop lines intentionally repeat a physical station: every entry is one
	// actual stop occurrence and duplicates are allowed. Empty entries are the
	// only invalid stop values.
	for _, stop := range r.Stops {
		if stop == "" {
			return errors.New("run stops must not be empty")
		}
	}
	r.Start, r.End = r.Start.UTC(), r.End.UTC()
	r.Stops = slices.Clone(r.Stops)
	c.Runs[r.ID] = r
	return nil
}
