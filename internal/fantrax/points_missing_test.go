package fantrax

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nixon-commits/rosterbot/internal/playername"
)

// The backfill fails soft: a row whose game log cannot be read keeps its zero.
// PointsMissing is how a report tells that zero from a day with no points.
func TestDailyFantasyPoints_MarksRowsWithNoGameLog(t *testing.T) {
	dir, leagueID := t.TempDir(), "TESTLG"
	writeScoringCache(t, dir, leagueID, ScoringWeights{"1B": 1}, ScoringWeights{"K": 1})
	seasonStart := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	date := time.Date(2026, 5, 21, 0, 0, 0, 0, time.UTC)

	prevFetch := fetchPeriodSnapshotFn
	t.Cleanup(func() { fetchPeriodSnapshotFn = prevFetch })
	fetchPeriodSnapshotFn = func(_ *Client, _ string, period DailyPeriod) (periodSnapshot, error) {
		if period != PeriodForDate(seasonStart, date) {
			return periodSnapshot{Hitters: map[string]playerYTD{}, Pitchers: map[string]playerYTD{}}, nil
		}
		return periodSnapshot{
			Hitters:  map[string]playerYTD{"h": {PlayerID: "h", Name: "Read Hitter", FPts: 50, GP: 9, StatusID: "1"}},
			Pitchers: map[string]playerYTD{"p": {PlayerID: "p", Name: "Lost Pitcher", FPts: 50, GP: 9, StatusID: "1", IsPitcher: true}},
		}, nil
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("group") == "pitching" {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"stats":[{"splits":[]}]}`)) // read, and no game that day
	}))
	t.Cleanup(srv.Close)
	prevURL, prevResolver := mlbBackfillGameLogURL, resolveBackfillNames
	t.Cleanup(func() { mlbBackfillGameLogURL, resolveBackfillNames = prevURL, prevResolver })
	mlbBackfillGameLogURL = srv.URL + "/people/%d/stats?stats=gameLog&group=%s&season=%d&sportId=1"
	resolveBackfillNames = func([]string, string) (*playername.ResolvedPlayers, error) {
		return &playername.ResolvedPlayers{ByName: map[string]int{
			playername.Normalize("Read Hitter"): 1, playername.Normalize("Lost Pitcher"): 2}}, nil
	}

	c := newTestBackfillClient(t, dir, leagueID)
	c.periodMapMemo = map[string]DailyPeriod{} // keeps the lookup off the nil auth client
	days, err := c.DailyFantasyPoints("team", date, date, seasonStart, dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range days[0].Players {
		got[p.PlayerID] = p.PointsMissing
	}
	if len(got) != 2 || got["h"] || !got["p"] {
		t.Errorf("PointsMissing = %v, want it for the pitcher only", got)
	}
}
