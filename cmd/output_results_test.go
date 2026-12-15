package cmd

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/backtest"
)

func TestBacktestToWireResult(t *testing.T) {
	rep := backtest.Report{
		Start: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC),
		Lineup: []backtest.LineupDayResult{
			{Date: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC), ActualPts: 40, OptimalPts: 42, Gap: -2},
		},
		ProjectionSummary: &backtest.ProjectionSummary{MAE: 1.4, Bias: 0.3, RMSE: 2.1, TotalPlayerDays: 240,
			ByPosition: []backtest.PositionMAE{{Bucket: "OF", N: 50, MAE: 1.1, Bias: 0.2}}},
	}
	out := backtestToWireResult(rep)
	if out.Start != "2026-06-08" || out.End != "2026-06-14" || len(out.Days) != 1 {
		t.Fatalf("out: %+v", out)
	}
	if out.Days[0].Gap != -2 || out.Days[0].Actual != 40 {
		t.Fatalf("day0: %+v", out.Days[0])
	}
	if out.Accuracy == nil || out.Accuracy.MAE != 1.4 || out.Accuracy.N != 240 || len(out.Accuracy.ByPosition) != 1 {
		t.Fatalf("accuracy: %+v", out.Accuracy)
	}
}

// TestBacktestToWireResult_RoundsEveryFloat pins rounding as a property of the
// whole mapper rather than of whichever section a past commit last touched.
//
// It walks the result by reflection instead of naming fields, so a float added
// to the wire type later is covered the day it appears. That is the whole
// point: the rule was broken once already by adding two sections that rounded
// while their siblings, in the same response body, did not — an
// enumerate-the-fields test written at that moment would have been updated to
// match the new fields and stayed green.
//
// The inputs carry deliberate binary-float artifacts. Every value here is one
// a reader would write with at most one decimal, and none of them survives
// float64 arithmetic as such.
func TestBacktestToWireResult_RoundsEveryFloat(t *testing.T) {
	rep := backtest.Report{
		Start: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC),
		Lineup: []backtest.LineupDayResult{{
			Date:       time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC),
			ActualPts:  238.80000000000007,
			OptimalPts: 317.10000000000002,
			Gap:        -78.30000000000001,
		}},
		ProjectionSummary: &backtest.ProjectionSummary{
			MAE: 1.4000000000000004, Bias: 0.30000000000000004, RMSE: 2.1000000000000005,
			TotalPlayerDays: 240,
			ByPosition:      []backtest.PositionMAE{{Bucket: "OF", N: 50, MAE: 1.1000000000000003, Bias: 0.20000000000000004}},
		},
		Gate: &backtest.GateSummary{
			Days: 7, DaysWithSnapshot: 7,
			SuppressedPts: 12.300000000000004, ProtectedPts: 9.900000000000002,
			ByDate: []backtest.GateDay{{
				Date: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC),
				Pts:  12.300000000000004, ProtectedPts: 9.900000000000002,
			}},
		},
	}

	for path, v := range floatsOnTheWire(t, backtestToWireResult(rep)) {
		if v != math.Round(v*10)/10 {
			t.Errorf("%s = %v, want it rounded to one decimal — every float this mapper "+
				"emits must go through round1, see pctOf's doc comment", path, v)
		}
	}
}

// floatsOnTheWire collects every float64 reachable from v, keyed by a
// dotted path so a failure names the offending field rather than a value.
// It follows pointers, slices and structs, which is every shape the backtest
// wire types use.
func floatsOnTheWire(t *testing.T, v any) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	var walk func(rv reflect.Value, path string)
	walk = func(rv reflect.Value, path string) {
		switch rv.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !rv.IsNil() {
				walk(rv.Elem(), path)
			}
		case reflect.Slice, reflect.Array:
			for i := range rv.Len() {
				walk(rv.Index(i), fmt.Sprintf("%s[%d]", path, i))
			}
		case reflect.Struct:
			for i := range rv.NumField() {
				if f := rv.Type().Field(i); f.IsExported() {
					walk(rv.Field(i), path+"."+f.Name)
				}
			}
		case reflect.Float64, reflect.Float32:
			out[path] = rv.Float()
		}
	}
	walk(reflect.ValueOf(v), "BacktestResult")
	if len(out) == 0 {
		t.Fatal("walked the wire result and found no float at all; the walk is broken " +
			"and this guard would pass against anything")
	}
	return out
}

func TestGradeToWireResult(t *testing.T) {
	byDate := map[string]int{"2026-06-18": 10, "2026-06-19": 12}
	out := gradeToWireResult(byDate, nil)
	if out.RowsWritten != 22 {
		t.Fatalf("rows: %d", out.RowsWritten)
	}
	if len(out.Dates) != 2 || out.Dates[0] != "2026-06-18" || out.Dates[1] != "2026-06-19" {
		t.Fatalf("dates not sorted: %+v", out.Dates)
	}
}

// TestBacktestToWireResult_MapsRosterShape pins rosterbot-c21e: Report.Shape
// reached backtest --json from the day it was written but not the wire type, so
// the dashboard rendered a backtest run with no roster-shape section at all.
//
// It asserts against the marshalled JSON rather than the Go struct because the
// dashboard's run viewer is a generic JSON-to-DOM renderer that prints object
// keys verbatim as labels. The key names are therefore behaviour, not naming
// taste — and the one that matters most is that the two sides do NOT share a
// rate key: the pitcher rate measures probable-start compliance and reads ~100%
// at any roster depth, so presenting it beside a hitters `fielded_pct` under
// the same name is exactly the misreading rosterbot-8dl exists to close.
func TestBacktestToWireResult_MapsRosterShape(t *testing.T) {
	rep := backtest.Report{
		Start: time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 8, 9, 0, 0, 0, 0, time.UTC),
		Shape: &backtest.RosterShape{
			Days: 7, DaysWithSnapshot: 7,
			HitterSlots: 13, PitcherSlots: 6,
			GSCapMin: 12, GSCapMax: 12,
			// 1043.7 - 804.9 is 238.80000000000007 in float64: a subtraction
			// this mapper manufactures, on a surface that prints verbatim.
			Hitters: backtest.SideShape{
				OwnedPts: 1043.7, FieldedPts: 804.9,
				DeployableCount: 70, RosteredCount: 91,
			},
			// 2 of 13 is the real measured coverage CLAUDE.md cites: a rate on
			// that base is a near-single-player fact wearing a percentage, and
			// the counts are the only thing that lets a reader see it.
			Pitchers: backtest.SideShape{
				OwnedPts: 500, FieldedPts: 500,
				DeployableCount: 2, RosteredCount: 13,
			},
			SPRosterDaySum: 63,
		},
	}

	out := backtestToWireResult(rep)
	if out.Shape == nil {
		t.Fatalf("Shape not mapped onto the wire result")
	}

	doc := marshalToMap(t, out)
	shape := childObject(t, doc, "roster_shape")

	hitters := childObject(t, shape, "hitters")
	pitchers := childObject(t, shape, "pitchers")

	// The coverage counts must survive the slim wire shape on BOTH sides.
	if got := pitchers["deployable_player_days"]; got != float64(2) {
		t.Errorf("pitcher deployable_player_days = %v, want 2", got)
	}
	if got := pitchers["rostered_player_days"]; got != float64(13) {
		t.Errorf("pitcher rostered_player_days = %v, want 13", got)
	}
	if got := hitters["rostered_player_days"]; got != float64(91) {
		t.Errorf("hitter rostered_player_days = %v, want 91", got)
	}

	// The asymmetry itself, not a literal string: whatever the pitcher rate is
	// called, it must not be presented as the hitter rate's twin.
	for k := range pitchers {
		if strings.Contains(k, "fielded_pct") {
			t.Errorf("pitcher side carries %q: that rate measures probable-start compliance, "+
				"not the hitter side's fielded share (rosterbot-8dl)", k)
		}
	}
	if got := pitchers["probable_start_compliance_pct"]; got != float64(100) {
		t.Errorf("probable_start_compliance_pct = %v, want 100", got)
	}
	if got := hitters["fielded_pct_of_owned"]; got != 77.1 {
		t.Errorf("fielded_pct_of_owned = %v, want 77.1", got)
	}

	// Stranded rides along per side so the reader is not left subtracting, and
	// stays in separate objects so the two are not read as addends. The exact
	// 238.8 is the assertion: unrounded this is 238.80000000000007, which the
	// dashboard would print in full as precision the figure does not have.
	if got := hitters["stranded_pts"]; got != 238.8 {
		t.Errorf("hitter stranded_pts = %v, want 238.8", got)
	}

	// Rotation supply is the measure the pitcher rate structurally cannot be:
	// 63 SP-roster-days over 7 days is 9 starters, ~12.6 starts/wk on a
	// five-man rotation, 105% of a 12/wk cap.
	rot := childObject(t, shape, "rotation_supply")
	if got := rot["mean_sp_count"]; got != float64(9) {
		t.Errorf("mean_sp_count = %v, want 9", got)
	}
	if got := rot["supply_starts_per_week"]; got != 12.6 {
		t.Errorf("supply_starts_per_week = %v, want 12.6", got)
	}
	if got := rot["gs_cap_per_week"]; got != float64(12) {
		t.Errorf("gs_cap_per_week = %v, want 12", got)
	}
	if got := rot["supply_pct_of_cap"]; got != float64(105) {
		t.Errorf("supply_pct_of_cap = %v, want 105", got)
	}
	if v, ok := rot["gs_cap_status"]; ok {
		t.Errorf("gs_cap_status = %v present with a recorded cap", v)
	}
}

// TestBacktestJSONDoc_CarriesRotationSupply pins the --json surface, which
// encodes the full Report rather than the wire result: the Report holds only
// the raw sp_roster_day_sum, so the computed supply has to be added to it.
func TestBacktestJSONDoc_CarriesRotationSupply(t *testing.T) {
	doc := marshalToMap(t, backtestJSONDoc(backtest.Report{
		Shape: &backtest.RosterShape{DaysWithSnapshot: 7, SPRosterDaySum: 63},
	}))
	if _, ok := doc["roster_shape"]; !ok {
		t.Fatalf("the Report's own fields are gone from the document: %v", doc)
	}
	rot := childObject(t, doc, "rotation_supply")
	if rot["supply_starts_per_week"] != 12.6 || rot["gs_cap_status"] != backtest.NoGSCapRecorded {
		t.Errorf("rotation_supply without a cap = %v", rot)
	}

	doc = marshalToMap(t, backtestJSONDoc(backtest.Report{
		Shape: &backtest.RosterShape{DaysWithSnapshot: 7, SPRosterDaySum: 63, GSCapMin: 12, GSCapMax: 12},
	}))
	if rot := childObject(t, doc, "rotation_supply"); rot["supply_pct_of_cap"] != float64(105) {
		t.Errorf("rotation_supply with a cap = %v, want 105%%", rot)
	}

	// --skip-projections leaves Shape nil: nothing measured, nothing sent.
	if _, ok := marshalToMap(t, backtestJSONDoc(backtest.Report{}))["rotation_supply"]; ok {
		t.Error("rotation_supply present with no roster shape")
	}
}

// TestRotationSupply_StdoutAndWireAgree pins the rule rotationToWire documents:
// for one window, the two surfaces show the figure together or not at all, and
// name a missing cap together or not at all.
func TestRotationSupply_StdoutAndWireAgree(t *testing.T) {
	for _, tt := range []struct {
		name                string
		shape               backtest.RosterShape
		wantShown, wantNoGS bool
	}{
		{"cap", backtest.RosterShape{DaysWithSnapshot: 7, SPRosterDaySum: 63, GSCapMin: 12, GSCapMax: 12}, true, false},
		{"no cap", backtest.RosterShape{DaysWithSnapshot: 7, SPRosterDaySum: 63}, true, true},
		{"no starters", backtest.RosterShape{DaysWithSnapshot: 7, GSCapMax: 12}, false, false},
		{"no counted day", backtest.RosterShape{GSCapMax: 12}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text := backtest.FormatRosterShape(tt.shape)
			wire := rotationToWire(tt.shape.Rotation())
			if got := strings.Contains(text, "Rotation supply:"); got != tt.wantShown {
				t.Errorf("stdout shows rotation supply = %v, want %v", got, tt.wantShown)
			}
			if got := wire != nil; got != tt.wantShown {
				t.Errorf("wire carries rotation supply = %v, want %v", got, tt.wantShown)
			}
			if got := strings.Contains(text, backtest.NoGSCapRecorded); got != tt.wantNoGS {
				t.Errorf("stdout names the missing cap = %v, want %v", got, tt.wantNoGS)
			}
			if got := wire != nil && wire.GSCapStatus == backtest.NoGSCapRecorded; got != tt.wantNoGS {
				t.Errorf("wire names the missing cap = %v, want %v", got, tt.wantNoGS)
			}
		})
	}
}

// TestBacktestToWireResult_ShapeWithholdsUnmeasurableFigures pins the two
// omit-rather-than-zero rules, which a mapper using plain float64 fields would
// break silently and in the worst direction.
//
// A side with no deployable value renders as 0% — total failure — where the
// truth is that there was nothing to measure. And a rotation supply with no
// recorded game-start cap must omit the cap and the ratio and say why, never
// send either as 0.
func TestBacktestToWireResult_ShapeWithholdsUnmeasurableFigures(t *testing.T) {
	rep := backtest.Report{
		Shape: &backtest.RosterShape{
			Days: 7, DaysWithSnapshot: 7,
			HitterSlots: 13, PitcherSlots: 6,
			Hitters: backtest.SideShape{
				OwnedPts: 100, FieldedPts: 100,
				DeployableCount: 70, RosteredCount: 91,
			},
			// No pitcher was a probable start all window: nothing deployable,
			// so no rate exists to report.
			Pitchers:       backtest.SideShape{RosteredCount: 13},
			SPRosterDaySum: 63, // GS tracking off, so GSCapMax stays 0.
		},
	}

	doc := marshalToMap(t, backtestToWireResult(rep))
	shape := childObject(t, doc, "roster_shape")
	pitchers := childObject(t, shape, "pitchers")

	for k, v := range pitchers {
		if strings.HasSuffix(k, "_pct") {
			t.Errorf("pitcher side reports %q = %v with no deployable value; "+
				"absent and 0%% are opposite readings", k, v)
		}
	}
	// Coverage still prints: 0 of 13 deployable is the fact that explains the
	// missing rate, so dropping it would leave the absence unexplained.
	if got := pitchers["rostered_player_days"]; got != float64(13) {
		t.Errorf("pitcher rostered_player_days = %v, want 13", got)
	}
	// Rotation supply is sent without a cap (rosterbot-jyt0.7), and the missing
	// cap is stated in words. The dashboard prints keys and values verbatim, so
	// a 0 cap or a 0% ratio would read as a measurement, and a silent omission
	// would leave a bare supply figure with no explanation.
	rot := childObject(t, shape, "rotation_supply")
	if got := rot["supply_starts_per_week"]; got != 12.6 {
		t.Errorf("supply_starts_per_week = %v, want 12.6", got)
	}
	if got := rot["mean_sp_count"]; got != float64(9) {
		t.Errorf("mean_sp_count = %v, want 9", got)
	}
	if got := rot["gs_cap_status"]; got != backtest.NoGSCapRecorded {
		t.Errorf("gs_cap_status = %v, want %q", got, backtest.NoGSCapRecorded)
	}
	for _, k := range []string{"gs_cap_per_week", "supply_pct_of_cap"} {
		if v, ok := rot[k]; ok {
			t.Errorf("%s = %v present with no recorded GS cap", k, v)
		}
	}
	if _, ok := shape["gs_cap_max_per_week"]; ok {
		t.Errorf("gs_cap_max_per_week present with GS tracking off; 0 reads as a cap of none")
	}
}

func marshalToMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return m
}

func childObject(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t.Fatalf("key %q absent; have %v", key, keys)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("key %q is %T, want an object", key, v)
	}
	return obj
}

// A day withheld from lineup grading reaches the wire with its reason: the
// dashboard's run viewer prints keys verbatim, so a reader of the backtest
// run sees the window was thinned and why, not merely a shorter days list.
func TestBacktestToWireResult_MapsLineupExcluded(t *testing.T) {
	rep := backtest.Report{
		Start:  time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC),
		End:    time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC),
		Lineup: []backtest.LineupDayResult{{Date: time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC), ActualPts: 60, OptimalPts: 79, Gap: -19}},
		LineupExcluded: []backtest.ExcludedDay{{Date: time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC),
			Reason: "no scoring matchup for this team in Playoffs - Round 2 (2026-09-14 to 2026-09-20): bye or eliminated"}},
	}
	out := backtestToWireResult(rep)
	if len(out.LineupExcluded) != 1 || out.LineupExcluded[0].Date != "2026-09-14" ||
		!strings.Contains(out.LineupExcluded[0].Reason, "Playoffs - Round 2") {
		t.Fatalf("lineup_excluded: %+v", out.LineupExcluded)
	}
	if len(out.Days) != 1 {
		t.Fatalf("days must hold only the graded day, got %+v", out.Days)
	}
}
