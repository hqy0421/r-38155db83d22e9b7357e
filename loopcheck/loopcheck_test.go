// Package loopcheck contains an end-to-end regression test for loop-line runs
// that revisit the same physical station on one trip.
package loopcheck_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"fareweave/internal/events"
	"fareweave/internal/httpapi"
	"fareweave/internal/journey"
	"fareweave/internal/ledger"
)

func do(t *testing.T, h http.Handler, method, path string, body any, want int) map[string]any {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
	if rec.Body.Len() == 0 {
		return nil
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v: %s", err, rec.Body.String())
	}
	return payload
}

func fixedNow() time.Time { return time.Date(2026, 3, 2, 3, 0, 0, 0, time.UTC) }

// TestLoopLineRepeatedStationOrders verifies the four loop requirements:
// duplicate stops are publishable; explicit orders price distance by actual
// occurrence; order/code contradiction is pending verification; an
// unresolvable repeated stop keeps the record while adjacent legs still
// participate in the preview.
func TestLoopLineRepeatedStationOrders(t *testing.T) {
	store, err := ledger.Open(filepath.Join(t.TempDir(), "state.json"), "2026-03")
	if err != nil {
		t.Fatal(err)
	}
	h := httpapi.New(store, fixedNow)

	putAlias := func(code, stop string) {
		do(t, h, http.MethodPut, "/catalog/aliases", map[string]any{
			"code": code, "stop": stop, "from": "2025-01-01T00:00:00+08:00",
		}, http.StatusNoContent)
	}
	putAlias("dock-w", "west")
	putAlias("dock-c", "central")
	putAlias("dock-n", "north")

	// central is visited at 0-based positions 1 and 3 (orders 2 and 4).
	do(t, h, http.MethodPut, "/catalog/runs", map[string]any{
		"id": "L-LOOP", "route": "L1", "carrier": "loopco", "vehicle": "L1-1",
		"start": "2026-03-01T05:00:00+08:00", "end": "2026-03-01T06:00:00+08:00",
		"stops": []string{"west", "central", "north", "central", "east"},
	}, http.StatusNoContent)

	// Explicit orders distinguish the two central visits: weight is 3-1 = 2.
	board := do(t, h, http.MethodPost, "/taps", map[string]any{
		"id": "board", "card": "c1", "run_id": "L-LOOP", "vehicle": "L1-1",
		"reader": "r-front", "code": "dock-c", "at": "2026-03-01T05:10:00+08:00",
		"kind": "board", "paid_cents": 100, "stop_order": 2,
	}, http.StatusCreated)
	if board["stop"] != "central" || board["position"] != float64(1) || board["stop_order"] != float64(2) {
		t.Fatalf("board assignment = %v", board)
	}
	alight := do(t, h, http.MethodPost, "/taps", map[string]any{
		"id": "alight", "card": "c1", "run_id": "L-LOOP", "vehicle": "L1-1",
		"reader": "r-rear", "code": "dock-c", "at": "2026-03-01T05:40:00+08:00",
		"kind": "alight", "paid_cents": 0, "stop_order": 4,
	}, http.StatusCreated)
	if alight["position"] != float64(3) || alight["stop_order"] != float64(4) || alight["issue"] != nil {
		t.Fatalf("alight assignment = %v", alight)
	}
	journeys := do(t, h, http.MethodGet, "/journeys/c1", nil, http.StatusOK)
	js := journeys["journeys"].([]any)
	if len(js) != 1 {
		t.Fatalf("journeys = %v", journeys)
	}
	j := js[0].(map[string]any)
	legs := j["legs"].([]any)
	if len(legs) != 1 || legs[0].(map[string]any)["weight"] != float64(2) {
		t.Fatalf("legs = %v", legs)
	}
	if issues := journeys["issues"].([]any); len(issues) != 0 {
		t.Fatalf("expected no issues, got %v", issues)
	}

	// Voucher order 3 names "north" while the reader code resolves central:
	// the evidence is contradictory and stays pending verification.
	bad := do(t, h, http.MethodPost, "/taps", map[string]any{
		"id": "bad", "card": "c2", "run_id": "L-LOOP", "vehicle": "L1-1",
		"reader": "r-front", "code": "dock-c", "at": "2026-03-01T05:12:00+08:00",
		"kind": "board", "paid_cents": 50, "stop_order": 3,
	}, http.StatusCreated)
	if bad["issue"] != events.IssueStopOrderMismatch || bad["position"] != float64(-1) {
		t.Fatalf("mismatch assignment = %v", bad)
	}
	candidates := bad["candidates"].([]any)
	if len(candidates) != 2 || candidates[0] != float64(1) || candidates[1] != float64(3) {
		t.Fatalf("candidates = %v", candidates)
	}

	// No order on a repeated station: ambiguous, record retained, no position.
	amb := do(t, h, http.MethodPost, "/taps", map[string]any{
		"id": "amb", "card": "c3", "run_id": "L-LOOP", "vehicle": "L1-1",
		"reader": "r-rear", "code": "dock-c", "at": "2026-03-01T05:45:00+08:00",
		"kind": "alight", "paid_cents": 0,
	}, http.StatusCreated)
	if amb["issue"] != events.IssueAmbiguousStop || amb["position"] != float64(-1) {
		t.Fatalf("ambiguous assignment = %v", amb)
	}
	ambJourneys := do(t, h, http.MethodGet, "/journeys/c3", nil, http.StatusOK)
	if iss := ambJourneys["issues"].([]any); len(iss) != 1 || iss[0].(map[string]any)["code"] != events.IssueAmbiguousStop {
		t.Fatalf("ambiguous issues = %v", ambJourneys["issues"])
	}

	// A determinable adjacent ride (west -> north, weight 2) shares the preview
	// with the happy loop leg; the mismatched 50 cents never enters totals.
	preview := do(t, h, http.MethodGet, "/cycles/2026-03/preview", nil, http.StatusOK)
	totals := preview["totals"].(map[string]any)
	if totals["loopco"] != float64(100) {
		t.Fatalf("preview totals = %v", totals)
	}
	codes := map[string]bool{}
	for _, raw := range preview["issues"].([]any) {
		codes[raw.(map[string]any)["code"].(string)] = true
	}
	if !codes[events.IssueStopOrderMismatch] || !codes[events.IssueAmbiguousStop] {
		t.Fatalf("preview issue codes = %v", codes)
	}

	// The domain result type stays usable for callers that decode into it.
	var result journey.Result
	raw, _ := json.Marshal(preview)
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Issues) < 2 {
		t.Fatalf("decoded preview issues = %+v", result.Issues)
	}
}
