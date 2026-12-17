package fantrax

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/playername"
)

func TestHitterFPtsFromGame(t *testing.T) {
	// Standard league weights (from .cache/fantrax-hitter-scoring-*.json).
	w := ScoringWeights{
		"1B": 1, "2B": 2, "3B": 3, "HR": 4, "R": 1, "RBI": 1,
		"BB": 1, "SB": 4, "CS": -1, "HBP": 1, "SO": -1, "GIDP": -1,
		"XBH": 2, "TB": 1, "CYC": 50,
	}

	cases := []struct {
		name string
		game mlbGameLogDay
		want float64
	}{
		{
			name: "single",
			game: mlbGameLogDay{H: 1, R: 1, BB: 1, SB: 1, SO: 1}, // Moreno-style May 21
			// 1B=1 → +1, TB=1 → +1, R=1 → +1, BB=1 → +1, SB=1 → +4, SO=1 → -1
			want: 7,
		},
		{
			name: "double-with-rbi",
			game: mlbGameLogDay{H: 2, Doubles: 1, RBI: 1}, // Ruiz May 20
			// 1B = H - 2B - 3B - HR = 2 - 1 = 1
			// 2B = 1, XBH = 1, TB = 1*1 + 2*1 = 3
			// 1B*1 + 2B*2 + XBH*2 + TB*1 + RBI*1 = 1 + 2 + 2 + 3 + 1 = 9
			want: 9,
		},
		{
			name: "homer-with-rbi",
			game: mlbGameLogDay{H: 1, HR: 1, R: 1, RBI: 2}, // Ohtani May 20 hitting
			// 1B=0, HR=1, XBH=1, TB=4, R=1, RBI=2
			// HR*4 + XBH*2 + TB*1 + R*1 + RBI*1 = 4 + 2 + 4 + 1 + 2 = 13
			want: 13,
		},
		{
			name: "bad-game",
			game: mlbGameLogDay{AB: 3, SO: 2, GIDP: 1}, // Andujar May 20
			// SO*-1 + GIDP*-1 = -2 + -1 = -3
			want: -3,
		},
		{
			name: "zero-line",
			game: mlbGameLogDay{},
			want: 0,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := hitterFPtsFromGame(c.game, w)
			if got != c.want {
				t.Errorf("hitterFPtsFromGame() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestHitterFPtsFromGame_CycleBonus(t *testing.T) {
	w := ScoringWeights{"1B": 1, "2B": 2, "3B": 3, "HR": 4, "XBH": 2, "TB": 1, "CYC": 50}

	cycle := mlbGameLogDay{H: 4, Doubles: 1, Triples: 1, HR: 1}
	// 1B=1, 2B=1, 3B=1, HR=1, XBH=3, TB=1+2+3+4=10
	// base = 1 + 2 + 3 + 4 + 3*2 + 10 = 26, + CYC 50 = 76
	if got, want := hitterFPtsFromGame(cycle, w), 76.0; got != want {
		t.Errorf("hitterFPtsFromGame(cycle) = %v, want %v", got, want)
	}

	near := mlbGameLogDay{H: 3, Doubles: 1, HR: 1} // no triple
	// base = 1B(1) + 2B(2) + HR(4) + XBH(2*2=4) + TB(1+2+4=7*1=7) = 18
	if got, want := hitterFPtsFromGame(near, w), 18.0; got != want {
		t.Errorf("hitterFPtsFromGame(near-cycle, missing 3B) = %v, want %v (CYC must not fire)", got, want)
	}

	if got, want := hitterFPtsFromGame(cycle, ScoringWeights{}), 0.0; got != want {
		t.Errorf("hitterFPtsFromGame(cycle, no CYC weight configured) = %v, want %v (CYC absent must not synthesize points)", got, want)
	}
}

func TestPitcherFPtsFromGame(t *testing.T) {
	w := ScoringWeights{
		"IP": 3, "K": 1, "BB": -1, "H": -1, "ER": -2,
		"W": 5, "L": -3, "SV": 8, "HLD": 2, "QS": 8,
	}

	cases := []struct {
		name string
		game mlbGameLogDay
		want float64
	}{
		{
			name: "ohtani-may20-start",
			game: mlbGameLogDay{IP: 5, ER: 0, K: 4, BBA: 2, HA: 3, W: 1},
			// IP*3 + K*1 + BB*-1 + H*-1 + ER*-2 + W*5 = 15 + 4 - 2 - 3 + 0 + 5 = 19
			// QS gate: IP>=6 fails → no QS bonus
			want: 19,
		},
		{
			name: "quality-start",
			game: mlbGameLogDay{IP: 7, ER: 2, K: 8, BBA: 1, HA: 5, W: 1},
			// IP*3 + K*1 + BB*-1 + H*-1 + ER*-2 + W*5 + QS*8
			// = 21 + 8 - 1 - 5 - 4 + 5 + 8 = 32
			want: 32,
		},
		{
			name: "save",
			game: mlbGameLogDay{IP: 1, K: 2, SV: 1},
			// IP*3 + K*1 + SV*8 = 3 + 2 + 8 = 13
			want: 13,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pitcherFPtsFromGame(c.game, w)
			if got != c.want {
				t.Errorf("pitcherFPtsFromGame() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPitcherFPtsFromGame_NoHitterAndPerfectGameBonus(t *testing.T) {
	// Live league config: .cache/fantrax-pitcher-scoring-*.json (NH=25, PG=75).
	w := ScoringWeights{"IP": 3, "K": 1, "BB": -1, "H": -1, "ER": -2, "NH": 25, "PG": 75}

	cases := []struct {
		name string
		game mlbGameLogDay
		want float64
	}{
		{
			name: "perfect game — also qualifies as a no-hitter, both bonuses stack",
			game: mlbGameLogDay{IP: 9, K: 10, OutsP: 27, BattersFaced: 27, GroundOutsP: 17, AirOutsP: 0},
			// IP*3 + K*1 = 27 + 10 = 37, + NH 25 + PG 75 = 137
			want: 137,
		},
		{
			name: "no-hitter with a walk is not a perfect game",
			game: mlbGameLogDay{IP: 9, K: 8, BBA: 1, OutsP: 27, BattersFaced: 28, GroundOutsP: 19, AirOutsP: 0},
			// IP*3 + K*1 + BB*-1 = 27 + 8 - 1 = 34, + NH 25 (PG doesn't fire) = 59
			want: 59,
		},
		{
			name: "one hit allowed — neither bonus fires",
			game: mlbGameLogDay{IP: 9, K: 6, HA: 1, OutsP: 27, BattersFaced: 28, GroundOutsP: 21, AirOutsP: 0},
			// IP*3 + K*1 + H*-1 = 27 + 6 - 1 = 32
			want: 32,
		},
		{
			name: "8.2 complete-game shutout bid, pulled one out short of 9",
			game: mlbGameLogDay{IP: 8.667, K: 9, OutsP: 26, BattersFaced: 26, GroundOutsP: 17, AirOutsP: 0},
			// IP*3 + K*1 = 26 + 9 = 35 (8.667 rounds through float, not exact,
			// but IP isn't under test here — OutsP is what gates NH/PG, and
			// 26 < 27 keeps both bonuses off regardless of the IP value)
			want: 8.667*3 + 9,
		},
		{
			name: "reached on error — still a no-hitter, but not a perfect game",
			game: mlbGameLogDay{IP: 9, K: 11, OutsP: 27, BattersFaced: 28, GroundOutsP: 16, AirOutsP: 0},
			// IP*3 + K*1 = 27 + 11 = 38. H/BB/HBP are all zero so NH fires
			// (a no-hitter permits a runner reaching by error); PG does not,
			// since BattersFaced(28) != Outs(27) — this is exactly the case
			// the H/BB/HBP-only check would have wrongly called perfect.
			want: 38 + 25,
		},
		{
			name: "BattersFaced missing from the feed — perfect-game bonus withheld conservatively",
			game: mlbGameLogDay{IP: 9, K: 9, OutsP: 27},
			// IP*3 + K*1 = 27 + 9 = 36, + NH 25 (Hits=0 still holds); PG needs
			// BattersFaced>0 which isn't present here, so PG withheld.
			want: 61,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pitcherFPtsFromGame(c.game, w)
			if got != c.want {
				t.Errorf("pitcherFPtsFromGame() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestParseInningsPitched(t *testing.T) {
	cases := []struct {
		s    string
		outs int
		want float64
	}{
		{"6.1", 0, 6 + 1.0/3.0},
		{"7.2", 0, 7 + 2.0/3.0},
		{"5.0", 0, 5},
		{"", 16, 16.0 / 3.0},
	}
	for _, c := range cases {
		got := parseInningsPitched(c.s, c.outs)
		if got != c.want {
			t.Errorf("parseInningsPitched(%q, %d) = %v, want %v", c.s, c.outs, got, c.want)
		}
	}
}

func TestComputeFPtsFromGameLog_Doubleheader(t *testing.T) {
	w := ScoringWeights{"1B": 1, "TB": 1, "R": 1}
	log := []mlbGameLogDay{
		{Date: "2026-05-23", H: 1, R: 1},                          // 1B=1 → 3 pts
		{Date: "2026-05-23", H: 1, R: 0},                          // 1B=1 → 2 pts
		{Date: "2026-05-24", H: 5, Doubles: 1, Triples: 1, HR: 1}, // wrong day, ignored
	}
	date, _ := time.Parse("2006-01-02", "2026-05-23")
	got, had := computeFPtsFromGameLog(log, date, false, w, nil)
	if !had {
		t.Fatal("HadGame should be true")
	}
	if got != 5 {
		t.Errorf("doubleheader sum = %v, want 5", got)
	}
}

func TestComputeFPtsFromGameLog_OffDay(t *testing.T) {
	log := []mlbGameLogDay{
		{Date: "2026-05-22", H: 3},
	}
	date, _ := time.Parse("2006-01-02", "2026-05-23")
	got, had := computeFPtsFromGameLog(log, date, false, ScoringWeights{"1B": 1, "TB": 1}, nil)
	if had {
		t.Error("HadGame should be false when no game on target date")
	}
	if got != 0 {
		t.Errorf("FPts on off day = %v, want 0", got)
	}
}

// gameLogServer stubs the MLB statsapi gameLog endpoint with a static JSON
// response. Used by the backfillDailyFPts integration tests below.
func gameLogServer(t *testing.T, dateToStat map[string]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Build a stats response from the provided per-date stat lines.
		w.Header().Set("Content-Type", "application/json")
		var sb strings.Builder
		sb.WriteString(`{"stats":[{"splits":[`)
		first := true
		for date, stat := range dateToStat {
			if !first {
				sb.WriteString(",")
			}
			first = false
			sb.WriteString(`{"date":"`)
			sb.WriteString(date)
			sb.WriteString(`","stat":{`)
			fk := true
			for k, v := range stat {
				if !fk {
					sb.WriteString(",")
				}
				fk = false
				sb.WriteString(`"`)
				sb.WriteString(k)
				sb.WriteString(`":`)
				switch vv := v.(type) {
				case int:
					sb.WriteString(itoa(vv))
				case string:
					sb.WriteString(`"`)
					sb.WriteString(vv)
					sb.WriteString(`"`)
				default:
					t.Fatalf("unsupported stat type %T", v)
				}
			}
			sb.WriteString("}}")
		}
		sb.WriteString(`]}]}`)
		_, _ = w.Write([]byte(sb.String()))
	}))
	return srv
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// writeScoringCache pre-populates a Client's cache directory with hitter
// and pitcher scoring weights so GetScoringWeights / GetPitcherScoringWeights
// return immediately without hitting the network.
func writeScoringCache(t *testing.T, dir, leagueID string, hitter, pitcher ScoringWeights) {
	t.Helper()
	writeCacheFile := func(key string, data any) {
		path := filepath.Join(dir, key+".json")
		b, err := json.MarshalIndent(struct {
			FetchedAt time.Time `json:"fetched_at"`
			Data      any       `json:"data"`
		}{FetchedAt: time.Now(), Data: data}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	writeCacheFile("fantrax-hitter-scoring-"+leagueID, hitter)
	writeCacheFile("fantrax-pitcher-scoring-"+leagueID, pitcher)
}

// newTestBackfillClient constructs a Client with the bare minimum state the
// backfill needs: a cache dir and a league ID. Auth/public clients are not
// initialized — backfill doesn't call them.
func newTestBackfillClient(t *testing.T, dir, leagueID string) *Client {
	t.Helper()
	c := &Client{leagueID: leagueID}
	c.SetCache(dir)
	return c
}

func TestBackfillDailyFPts_NewPlayerHitter(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	hitterW := ScoringWeights{
		"1B": 1, "2B": 2, "TB": 1, "XBH": 2,
		"R": 1, "RBI": 1, "BB": 1, "SB": 4, "SO": -1, "GIDP": -1, "HBP": 1,
	}
	writeScoringCache(t, dir, leagueID, hitterW, ScoringWeights{"K": 1})

	// Stub MLB game log server returning Moreno's actual May 21 line.
	srv := gameLogServer(t, map[string]map[string]any{
		"2026-05-21": {"hits": 1, "runs": 1, "baseOnBalls": 1, "stolenBases": 1, "strikeOuts": 1},
	})
	defer srv.Close()

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(names []string, _ string) (*playername.ResolvedPlayers, error) {
		rp := &playername.ResolvedPlayers{
			ByName: map[string]int{playername.Normalize("Gabriel Moreno"): 672515},
			ByID:   map[int]string{672515: "Gabriel Moreno"},
		}
		return rp, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)

	date, _ := time.Parse("2006-01-02", "2026-05-21")
	days := []DayRoster{
		{Date: date, Players: []DayPlayerFP{
			{PlayerID: "p1", Name: "Gabriel Moreno", FPts: 0, Active: true, IsPitcher: false, needsBackfill: true},
		}},
	}

	if _, err := c.backfillDailyFPts(days); err != nil {
		t.Fatalf("backfillDailyFPts: %v", err)
	}

	got := days[0].Players[0]
	// 1B=1 → +1, TB=1 → +1, R=1 → +1, BB=1 → +1, SB=1 → +4, SO=1 → -1 = 7
	if got.FPts != 7 {
		t.Errorf("FPts = %v, want 7", got.FPts)
	}
	if !got.HadGame {
		t.Error("HadGame should be true after backfill")
	}
	if got.needsBackfill {
		t.Error("needsBackfill should be cleared after successful backfill")
	}
}

func TestBackfillDailyFPts_TwoWayPitchingCross(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	pitcherW := ScoringWeights{
		"IP": 3, "K": 1, "BB": -1, "H": -1, "ER": -2, "W": 5,
	}
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1}, pitcherW)

	// Ohtani's actual May 20 pitching: 5 IP, 0 ER, 4 K, 2 BB, 3 H, 1 W → 19 FPts.
	srv := gameLogServer(t, map[string]map[string]any{
		"2026-05-20": {"inningsPitched": "5.0", "earnedRuns": 0, "strikeOuts": 4, "baseOnBalls": 2, "hits": 3, "wins": 1},
	})
	defer srv.Close()

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(names []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{
			ByName: map[string]int{playername.Normalize("Shohei Ohtani"): 660271},
			ByID:   map[int]string{660271: "Shohei Ohtani"},
		}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)

	date, _ := time.Parse("2006-01-02", "2026-05-20")
	days := []DayRoster{
		{Date: date, Players: []DayPlayerFP{
			{PlayerID: "ohtani", Name: "Shohei Ohtani", FPts: 0, Active: true, IsPitcher: true, needsBackfill: true},
		}},
	}

	if _, err := c.backfillDailyFPts(days); err != nil {
		t.Fatalf("backfillDailyFPts: %v", err)
	}

	got := days[0].Players[0]
	if got.FPts != 19 {
		t.Errorf("FPts = %v, want 19 (Ohtani pitching May 20)", got.FPts)
	}
	if got.needsBackfill {
		t.Error("needsBackfill should be cleared")
	}
}

func TestBackfillDailyFPts_OffDay(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1, "TB": 1}, ScoringWeights{"K": 1})

	// Game log has a game on a DIFFERENT date — the target date is an off day.
	srv := gameLogServer(t, map[string]map[string]any{
		"2026-05-19": {"hits": 3},
	})
	defer srv.Close()
	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(names []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{
			ByName: map[string]int{playername.Normalize("OffDay Joe"): 1},
		}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	date, _ := time.Parse("2006-01-02", "2026-05-21")
	days := []DayRoster{
		{Date: date, Players: []DayPlayerFP{
			{PlayerID: "x", Name: "OffDay Joe", FPts: 0, Active: true, needsBackfill: true},
		}},
	}

	if _, err := c.backfillDailyFPts(days); err != nil {
		t.Fatalf("backfillDailyFPts: %v", err)
	}

	got := days[0].Players[0]
	if got.FPts != 0 {
		t.Errorf("FPts on off day = %v, want 0", got.FPts)
	}
	if got.HadGame {
		t.Error("HadGame should be false on a legitimate off day")
	}
	if got.needsBackfill {
		t.Error("needsBackfill should be cleared (backfill succeeded — answer is genuinely zero)")
	}
}

func TestBackfillDailyFPts_NameResolveMiss(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1}, ScoringWeights{"K": 1})

	prevResolver := resolveBackfillNames
	// Resolver returns empty map — no match.
	resolveBackfillNames = func(names []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{ByName: map[string]int{}, ByID: map[int]string{}}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	date, _ := time.Parse("2006-01-02", "2026-05-21")
	days := []DayRoster{
		{Date: date, Players: []DayPlayerFP{
			{PlayerID: "x", Name: "Unknown Player", FPts: 0, Active: true, needsBackfill: true},
		}},
	}

	if _, err := c.backfillDailyFPts(days); err != nil {
		t.Fatalf("backfillDailyFPts should soft-fail, got error: %v", err)
	}

	got := days[0].Players[0]
	if got.FPts != 0 {
		t.Errorf("unresolved row FPts should stay 0, got %v", got.FPts)
	}
	if !got.needsBackfill {
		t.Error("needsBackfill should remain true on hard failure (resolver miss)")
	}
}

// TestDailyFantasyPoints_ResolvesBackfillInternally exercises the folded-in
// backfill through the public DailyFantasyPoints entry point (not the unexported
// backfillDailyFPts). It injects two canned period snapshots via the
// fetchPeriodSnapshotFn seam so no live Fantrax auth client is needed:
//
//   - a mid-window first appearance (Moreno present on the window day, absent
//     from the baseline day) — diffYTD zeroes+flags it, and the fold-in must
//     resolve the real same-day FPts from the MLB game log; and
//   - a two-way role crossing (Ohtani a hitter on the baseline day, a pitcher on
//     the window day) — the prevOther fallback zeroes+flags it, and the fold-in
//     must resolve the pitching FPts.
//
// Before the fold-in, DailyFantasyPoints returned both rows as placeholder zeros.
func TestDailyFantasyPoints_ResolvesBackfillInternally(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	hitterW := ScoringWeights{
		"1B": 1, "2B": 2, "TB": 1, "XBH": 2,
		"R": 1, "RBI": 1, "BB": 1, "SB": 4, "SO": -1, "GIDP": -1, "HBP": 1,
	}
	pitcherW := ScoringWeights{"IP": 3, "K": 1, "BB": -1, "H": -1, "ER": -2, "W": 5}
	writeScoringCache(t, dir, leagueID, hitterW, pitcherW)

	seasonStart := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	baseDate := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC) // day before the window
	dayDate := time.Date(2026, 5, 21, 0, 0, 0, 0, time.UTC)  // the single window day
	basePeriod := PeriodForDate(seasonStart, baseDate)
	dayPeriod := PeriodForDate(seasonStart, dayDate)

	// Baseline day: Ohtani is a hitter; Moreno isn't on the roster yet.
	baselineSnap := periodSnapshot{
		Hitters: map[string]playerYTD{
			"ohtani": {PlayerID: "ohtani", Name: "Shohei Ohtani", FPts: 250, GP: 30, StatusID: "1"},
		},
		Pitchers: map[string]playerYTD{},
	}
	// Window day: Moreno first appears (big pre-team YTD); Ohtani has crossed to
	// the pitcher table (role-specific YTD can't be diffed against his hitter YTD).
	daySnap := periodSnapshot{
		Hitters: map[string]playerYTD{
			"moreno": {PlayerID: "moreno", Name: "Gabriel Moreno", FPts: 120, GP: 40, StatusID: "1"},
		},
		Pitchers: map[string]playerYTD{
			"ohtani": {PlayerID: "ohtani", Name: "Shohei Ohtani", FPts: 275, GP: 31, StatusID: "1", IsPitcher: true},
		},
	}
	prevFetch := fetchPeriodSnapshotFn
	fetchPeriodSnapshotFn = func(_ *Client, _ string, period DailyPeriod) (periodSnapshot, error) {
		switch period {
		case basePeriod:
			return baselineSnap, nil
		case dayPeriod:
			return daySnap, nil
		default:
			return periodSnapshot{}, fmt.Errorf("unexpected period %d", period)
		}
	}
	defer func() { fetchPeriodSnapshotFn = prevFetch }()

	// MLB game-log stub: branch on the `group` query param so the shared JSON
	// keys ("hits" = batter hits vs. hits allowed) never collide. Moreno is
	// fetched with group=hitting, Ohtani with group=pitching.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("group") {
		case "hitting": // Moreno's actual May 21 line → 7 FPts
			_, _ = w.Write([]byte(`{"stats":[{"splits":[{"date":"2026-05-21","stat":{"hits":1,"runs":1,"baseOnBalls":1,"stolenBases":1,"strikeOuts":1}}]}]}`))
		case "pitching": // Ohtani's actual May 20 pitching line, dated to the window day → 19 FPts
			_, _ = w.Write([]byte(`{"stats":[{"splits":[{"date":"2026-05-21","stat":{"inningsPitched":"5.0","earnedRuns":0,"strikeOuts":4,"baseOnBalls":2,"hits":3,"wins":1}}]}]}`))
		default:
			t.Errorf("unexpected group %q", r.URL.Query().Get("group"))
		}
	}))
	defer srv.Close()

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(_ []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{ByName: map[string]int{
			playername.Normalize("Gabriel Moreno"): 672515,
			playername.Normalize("Shohei Ohtani"):  660271,
		}}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	// Pre-seed an empty period-date map so periodDateMap never reaches the (nil)
	// auth client — DailyPeriodFor then falls back to naive PeriodForDate,
	// matching the periods our seam is keyed on.
	c.periodMapMemo = map[string]DailyPeriod{}

	// cacheTTL=0 bypasses the snapshot file cache so the seam is always consulted.
	days, err := c.DailyFantasyPoints("TEAM", dayDate, dayDate, seasonStart, dir, 0)
	if err != nil {
		t.Fatalf("DailyFantasyPoints: %v", err)
	}
	if len(days) != 1 {
		t.Fatalf("want 1 day, got %d", len(days))
	}

	byID := map[string]DayPlayerFP{}
	for _, p := range days[0].Players {
		byID[p.PlayerID] = p
	}
	moreno, ok := byID["moreno"]
	if !ok {
		t.Fatal("moreno row missing")
	}
	if moreno.FPts != 7 {
		t.Errorf("first-appearance hitter FPts = %v, want 7 (backfilled, not placeholder 0)", moreno.FPts)
	}
	if moreno.needsBackfill {
		t.Error("moreno needsBackfill should be cleared after the internal backfill")
	}
	if !moreno.HadGame {
		t.Error("moreno HadGame should be true after backfill")
	}
	ohtani, ok := byID["ohtani"]
	if !ok {
		t.Fatal("ohtani row missing")
	}
	if ohtani.FPts != 19 {
		t.Errorf("two-way-crossing pitcher FPts = %v, want 19 (backfilled, not placeholder 0)", ohtani.FPts)
	}
	if ohtani.needsBackfill {
		t.Error("ohtani needsBackfill should be cleared after the internal backfill")
	}
}

func TestBackfillDailyFPts_NoTargets(t *testing.T) {
	c := newTestBackfillClient(t, t.TempDir(), "TESTLG")
	date, _ := time.Parse("2006-01-02", "2026-05-21")
	days := []DayRoster{
		{Date: date, Players: []DayPlayerFP{
			{PlayerID: "x", Name: "Healthy", FPts: 10, Active: true, needsBackfill: false},
		}},
	}
	if _, err := c.backfillDailyFPts(days); err != nil {
		t.Fatalf("backfillDailyFPts with no targets should be a no-op, got: %v", err)
	}
	if days[0].Players[0].FPts != 10 {
		t.Error("non-flagged rows should be untouched")
	}
}

// MLBDailyFPts is the roster-independent sibling of DailyFantasyPoints: it
// reports what a player actually produced on each date, regardless of which
// fantasy team rostered them, so a mid-window acquisition's recency window can
// be built from real games instead of roster tenure (rosterbot-6tw).
func TestMLBDailyFPts_BuildsSeriesFromGameLog(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	hitterW := ScoringWeights{
		"1B": 1, "2B": 2, "TB": 1, "XBH": 2,
		"R": 1, "RBI": 1, "BB": 1, "SB": 4, "SO": -1, "GIDP": -1, "HBP": 1,
	}
	writeScoringCache(t, dir, leagueID, hitterW, ScoringWeights{"K": 1})

	srv := gameLogServer(t, map[string]map[string]any{
		"2026-05-20": {"hits": 1, "runs": 1},
		// 2026-05-21 absent → a real off day, must not appear in the series
		"2026-05-22": {"hits": 1, "runs": 1, "baseOnBalls": 1},
	})
	defer srv.Close()

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(_ []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{
			ByName: map[string]int{playername.Normalize("Gabriel Moreno"): 672515},
			ByID:   map[int]string{672515: "Gabriel Moreno"},
		}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	start, _ := time.Parse("2006-01-02", "2026-05-19")
	end, _ := time.Parse("2006-01-02", "2026-05-23")

	days, err := c.MLBDailyFPts([]MLBPlayerRef{{PlayerID: "p1", Name: "Gabriel Moreno"}}, start, end)
	if err != nil {
		t.Fatalf("MLBDailyFPts: %v", err)
	}
	if len(days) != 2 {
		t.Fatalf("got %d days, want 2 (only dates with a game)", len(days))
	}
	byDate := map[string]DayPlayerFP{}
	for _, d := range days {
		if len(d.Players) != 1 {
			t.Fatalf("day %s: got %d players, want 1", d.Date.Format("2006-01-02"), len(d.Players))
		}
		byDate[d.Date.Format("2006-01-02")] = d.Players[0]
	}

	// 05-20: 1B=1 → +1, TB=1 → +1, R=1 → +1 = 3
	if got := byDate["2026-05-20"].FPts; got != 3 {
		t.Errorf("2026-05-20 FPts = %v, want 3", got)
	}
	// 05-22: 1B=1, TB=1, R=1, BB=1 = 4
	if got := byDate["2026-05-22"].FPts; got != 4 {
		t.Errorf("2026-05-22 FPts = %v, want 4", got)
	}
	if _, ok := byDate["2026-05-21"]; ok {
		t.Error("2026-05-21 had no game and must not appear in the series")
	}
	if p := byDate["2026-05-20"]; p.PlayerID != "p1" || !p.HadGame || p.IsPitcher {
		t.Errorf("row = %+v, want PlayerID=p1 HadGame=true IsPitcher=false", p)
	}
}

// Games outside the requested range belong to a different window and must be
// dropped, so a caller's window bounds are honoured rather than the game log's.
func TestMLBDailyFPts_ExcludesGamesOutsideRange(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1, "TB": 1}, ScoringWeights{"K": 1})

	srv := gameLogServer(t, map[string]map[string]any{
		"2026-05-01": {"hits": 1}, // before range
		"2026-05-20": {"hits": 1}, // inside
		"2026-06-15": {"hits": 1}, // after range
	})
	defer srv.Close()

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(_ []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{
			ByName: map[string]int{playername.Normalize("Gabriel Moreno"): 672515},
		}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	start, _ := time.Parse("2006-01-02", "2026-05-10")
	end, _ := time.Parse("2006-01-02", "2026-05-25")

	days, err := c.MLBDailyFPts([]MLBPlayerRef{{PlayerID: "p1", Name: "Gabriel Moreno"}}, start, end)
	if err != nil {
		t.Fatalf("MLBDailyFPts: %v", err)
	}
	if len(days) != 1 || days[0].Date.Format("2006-01-02") != "2026-05-20" {
		var got []string
		for _, d := range days {
			got = append(got, d.Date.Format("2006-01-02"))
		}
		t.Errorf("dates = %v, want [2026-05-20]", got)
	}
}

// An unresolvable name is skipped rather than failing the batch — the caller
// falls back to the roster-derived signal for that player.
func TestMLBDailyFPts_SkipsUnresolvableNameWithoutFailing(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1, "TB": 1}, ScoringWeights{"K": 1})

	srv := gameLogServer(t, map[string]map[string]any{"2026-05-20": {"hits": 1}})
	defer srv.Close()
	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(_ []string, _ string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{ByName: map[string]int{}}, nil // resolves nothing
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	start, _ := time.Parse("2006-01-02", "2026-05-10")
	end, _ := time.Parse("2006-01-02", "2026-05-25")

	days, err := c.MLBDailyFPts([]MLBPlayerRef{{PlayerID: "p1", Name: "Nobody Known"}}, start, end)
	if err != nil {
		t.Fatalf("MLBDailyFPts should not fail on an unresolvable name: %v", err)
	}
	if len(days) != 0 {
		t.Errorf("got %d days, want 0", len(days))
	}
}

// The backfill counted "no MLBAM ID for this name" and "the game-log fetch
// failed" with the same failedCount, so the one operator-facing log line could
// not distinguish a poisoned name resolution from an upstream outage. That is
// why rosterbot-i52's throttling hypothesis looked supported for months — the
// evidence to refute it was never recorded (rosterbot-i52 defect 3).
func TestBackfillDailyFPts_SeparatesUnresolvedFromFetchFailure(t *testing.T) {
	dir := t.TempDir()
	leagueID := "TESTLG"
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1, "TB": 1}, ScoringWeights{"K": 1})

	// The game-log endpoint fails for every request, so the player who DOES
	// resolve still can't be backfilled.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevResolver := resolveBackfillNames
	resolveBackfillNames = func(_ []string, _ string) (*playername.ResolvedPlayers, error) {
		// "Known Player" resolves; "Ghost Player" does not.
		return &playername.ResolvedPlayers{
			ByName: map[string]int{playername.Normalize("Known Player"): 672515},
		}, nil
	}
	defer func() { resolveBackfillNames = prevResolver }()

	c := newTestBackfillClient(t, dir, leagueID)
	date, _ := time.Parse("2006-01-02", "2026-05-21")
	days := []DayRoster{{Date: date, Players: []DayPlayerFP{
		{PlayerID: "p1", Name: "Known Player", needsBackfill: true},
		{PlayerID: "p2", Name: "Ghost Player", needsBackfill: true},
	}}}

	stats, err := c.backfillDailyFPts(days)
	if err != nil {
		t.Fatalf("backfillDailyFPts: %v", err)
	}
	if stats.Unresolved != 1 {
		t.Errorf("Unresolved = %d, want 1 (Ghost Player had no MLBAM ID)", stats.Unresolved)
	}
	if stats.FetchFailed != 1 {
		t.Errorf("FetchFailed = %d, want 1 (Known Player resolved but the game log 503'd)", stats.FetchFailed)
	}
	if stats.Flagged != 2 {
		t.Errorf("Flagged = %d, want 2", stats.Flagged)
	}
}

// TestPitcherFPtsFromGame_ErasedRunnerIsANoHitterNotAPerfectGame is the
// end-to-end companion to scoring.TestIsPerfectGame_NoHitterWithARunnerErasedOnTheBases:
// it pins that BatterOuts is actually threaded from the decoded game log into
// the predicate, not merely present on the struct.
//
// 27 outs, no hits/walks/HBP, and battersFaced == outs — the shape that passes
// the BattersFaced identity — but only 26 of the outs were charged to a
// batter's plate appearance, because one runner reached on an error and was
// erased on a double play. NH must fire; PG must not.
func TestPitcherFPtsFromGame_ErasedRunnerIsANoHitterNotAPerfectGame(t *testing.T) {
	w := ScoringWeights{"NH": 25, "PG": 75}
	g := mlbGameLogDay{
		IP: 9, K: 10, OutsP: 27, BattersFaced: 27,
		GroundOutsP: 16, AirOutsP: 0, // 16 + 0 + 10 K = 26 batter outs, not 27
	}
	got := pitcherFPtsFromGame(g, w)
	if got != 25 {
		t.Errorf("FPts = %v, want 25 (no-hitter only) — a runner erased on the bases "+
			"satisfies BattersFaced==Outs but must not award the perfect-game bonus", got)
	}
}

// A stalled MLB statsapi response used to hang the entire render forever.
// fetchMLBGameLogUncached paired context.Background() with http.DefaultClient,
// and neither of those carries a deadline, so a server that accepts the
// connection and then never answers blocked recap-site indefinitely — observed
// in Fargate on 2026-09-30 (rosterbot-5zp1): 27 minutes of silence mid-render,
// no error, task stuck at RUNNING until it was killed. The fetch has to give up
// on its own, because nothing above it will.
func TestFetchMLBGameLogUncached_StalledServerFailsInsteadOfHanging(t *testing.T) {
	blocked := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-blocked // accept the connection, then never respond
	}))
	defer srv.Close()
	defer close(blocked)

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevTimeout := mlbBackfillHTTPTimeout
	mlbBackfillHTTPTimeout = 150 * time.Millisecond
	defer func() { mlbBackfillHTTPTimeout = prevTimeout }()

	// Shrunk so the whole attempt budget fits the deadline below. What is
	// under test is that the fetch gives up at all, not the pause schedule.
	prevBackoff := mlbBackfillBackoff
	mlbBackfillBackoff = []time.Duration{time.Millisecond}
	defer func() { mlbBackfillBackoff = prevBackoff }()

	done := make(chan error, 1)
	go func() {
		_, err := fetchMLBGameLogUncached(672515, "hitting", 2026)
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stalled server produced no error; the fetch must fail rather than return success")
		}
		if !errors.Is(err, errRetryExhausted) {
			t.Errorf("err = %v; a server that never answers should exhaust the retry budget", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fetchMLBGameLogUncached never returned against a server that never responds: the call is unbounded (rosterbot-5zp1)")
	}
}

// http.Client{Timeout: 0} means NO timeout, so zeroing this value silently
// restores the rosterbot-5zp1 hang rather than failing loudly. Nothing else
// bounds this fetch, so the non-zero default is the guarantee.
func TestMLBBackfillHTTPTimeoutIsNonZero(t *testing.T) {
	if mlbBackfillHTTPTimeout <= 0 {
		t.Fatalf("mlbBackfillHTTPTimeout = %v; a zero or negative http.Client.Timeout means UNBOUNDED, which is the rosterbot-5zp1 hang", mlbBackfillHTTPTimeout)
	}
}

// A single stalled statsapi request must not burn the whole render. The 15s
// ceiling added for rosterbot-5zp1 stops the hang, but on its own it converts
// one blip into a failed run -- and a run makes ~600 of these fetches, so at
// the observed rate (~1 stall in 650) a no-retry render would fail about as
// often as it succeeded. The first attempt here stalls past the timeout; the
// second answers, and the fetch must return that answer.
func TestFetchMLBGameLogUncached_RetriesPastAStalledAttempt(t *testing.T) {
	var attempts int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			<-release // first attempt: accept, never answer
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stats":[{"splits":[{"date":"2026-09-15","stat":{"hits":2,"homeRuns":1}}]}]}`))
	}))
	defer srv.Close()
	defer close(release)

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevTimeout := mlbBackfillHTTPTimeout
	mlbBackfillHTTPTimeout = 150 * time.Millisecond
	defer func() { mlbBackfillHTTPTimeout = prevTimeout }()

	prevBackoff := mlbBackfillBackoff
	mlbBackfillBackoff = []time.Duration{time.Millisecond}
	defer func() { mlbBackfillBackoff = prevBackoff }()

	days, err := fetchMLBGameLogUncached(672515, "hitting", 2026)
	if err != nil {
		t.Fatalf("fetch failed despite a healthy second attempt: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Errorf("attempts = %d, want 2 (one stall, one success)", got)
	}
	if len(days) != 1 {
		t.Fatalf("got %d game-log days, want 1", len(days))
	}
}

// A render makes ~600 game-log fetches. Retrying a durable 4xx — an unknown
// player, a malformed id — would add three attempts and two backoff pauses per
// call for an answer that cannot change, turning a cheap permanent failure
// into minutes of dead time. Only 429 and 5xx are worth another attempt.
func TestFetchMLBGameLogUncached_DoesNotRetryDurableStatus(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	prevURL := mlbBackfillGameLogURL
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	defer func() { mlbBackfillGameLogURL = prevURL }()

	prevBackoff := mlbBackfillBackoff
	mlbBackfillBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { mlbBackfillBackoff = prevBackoff }()

	if _, err := fetchMLBGameLogUncached(672515, "hitting", 2026); err == nil {
		t.Fatal("404 returned no error")
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Errorf("attempts = %d, want 1: a 404 is durable and must not be retried", got)
	}
}
