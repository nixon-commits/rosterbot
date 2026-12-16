package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pmurley/go-fantrax/auth_client"

	"github.com/nixon-commits/rosterbot/internal/fantrax"
	"github.com/nixon-commits/rosterbot/internal/lineupapi"
)

// leagueListTimeout bounds the complete myLeagues call. The Fantrax client sets
// no timeout, and the league list is not worth a connect task that never ends.
const leagueListTimeout = 60 * time.Second

// myLeagues asks Fantrax for every league of the current session.
//
// It does NOT use auth_client.NewClient, for two reasons. NewClient sends its
// own login request with no context and no timeout, so ctx could not stop it.
// And that request is not necessary: Client.Do adds the installed cookie by
// itself, and ParseAccountLeagues refuses an answer with no logged-in user. So
// this sends one request, and ctx bounds it.
//
// The cookie check is part of the bound. With no installed cookie and no cache
// file, Client.Do starts a headless login that ctx cannot stop. fantraxLogin
// installs the cookie, so the check fails only if that order changes.
func myLeagues(ctx context.Context) ([]fantrax.AccountLeague, error) {
	if os.Getenv("FANTRAX_COOKIES") == "" {
		return nil, errors.New("no installed Fantrax session")
	}
	return fantrax.FetchAccountLeagues(ctx, &auth_client.Client{})
}

// leagueRulesTimeout bounds all the rule reads of one connect together.
const leagueRulesTimeout = 60 * time.Second

// leagueRules reads the rules of one league with the current session. It has
// the cookie check of myLeagues, for the same reason.
func leagueRules(ctx context.Context, leagueID string) (fantrax.LeagueRules, error) {
	if os.Getenv("FANTRAX_COOKIES") == "" {
		return fantrax.LeagueRules{}, errors.New("no installed Fantrax session")
	}
	return fantrax.FetchLeagueRules(ctx, &auth_client.Client{}, leagueID)
}

// checkSupport puts into each claim whether RosterBot supports that league.
//
// A league that is not supported is still recorded, so the user can see the
// reason. A league whose rules could not be read gets no answer: "not
// supported" would then be a guess.
func (p provenRun) checkSupport(claims []lineupapi.Membership) {
	c := p.run
	ctx, cancel := context.WithTimeout(c.ctx, leagueRulesTimeout)
	defer cancel()
	for i, m := range claims {
		r, err := c.rules(ctx, m.LeagueID)
		if err != nil {
			fmt.Fprintf(c.w(), "connect leagues: could not read the rules of %s (%q): %v\n",
				m.LeagueID, m.DisplayName, err)
			continue
		}
		s := &lineupapi.LeagueSupport{Supported: r.Err() == nil,
			Reason: strings.Join(r.Unsupported, "; "), CheckedAt: c.now().UTC()}
		if !s.Supported {
			fmt.Fprintf(c.w(), "connect leagues: %s (%q) is not supported: %s\n",
				m.LeagueID, m.DisplayName, s.Reason)
		}
		claims[i].Support = s
	}
}

// recordLeagues stores every baseball league of the account as a membership,
// the original league included (rosterbot-2d8z.1.1).
//
// IT RETURNS NOTHING, AND THAT IS THE RULE. The original league alone decides
// if a connection is verified, so no_team, ambiguous_team and team_claimed
// speak about that league only. A verified connection with no original team
// would make every scheduled job start and then fail in AuthorizeRun, because
// each schedule runs the original league only. rosterbot-2d8z.3 runs the other
// leagues, and it changes this rule at the same time. It runs after the
// verified write for the same reason.
//
// Every problem is printed. Only one is also told to the user: a team that
// another RosterBot account holds. It is the one problem that does not go away
// when the user connects again. The entry goes to the activity feed with no
// push, because the connection worked.
//
// The summary line is printed on every run. Without it, an account with one
// league and a league list that stopped working look the same.
//
// It does not remove a stored league that Fantrax no longer lists.
func (p provenRun) recordLeagues(original teamProof) {
	c := p.run
	ctx, cancel := context.WithTimeout(c.ctx, leagueListTimeout)
	defer cancel()
	all, err := c.leagues(ctx)
	if err != nil {
		fmt.Fprintf(c.w(), "connect leagues: could not list the leagues of %s (%v); the "+
			"connection is verified and no league was added\n", c.uid, err)
		return
	}
	baseball := fantrax.BaseballLeagues(all)
	claims, skipped := leagueClaims(baseball, c.leagueID, original)
	for _, s := range skipped {
		fmt.Fprintf(c.w(), "connect leagues: skipped %s\n", s)
	}

	p.checkSupport(claims)

	added := 0
	var taken []string
	for _, m := range claims {
		err := c.conns.ClaimFantraxMembership(c.ctx, c.uid, m)
		switch {
		case err == nil:
			added++
		case errors.Is(err, lineupapi.ErrTeamTaken):
			fmt.Fprintf(c.w(), "connect leagues: skipped %s (%q): another user holds team %s\n",
				m.LeagueID, m.DisplayName, m.TeamID)
			taken = append(taken, m.DisplayName)
		default:
			// Not a taken team, so the user is not told that it is one. The
			// next connect claims it again.
			fmt.Fprintf(c.w(), "connect leagues: could not add %s (%q): %v\n",
				m.LeagueID, m.DisplayName, err)
		}
	}
	fmt.Fprintf(c.w(), "connect leagues: %d on the account, %d baseball rows, %d recorded, "+
		"%d not recorded\n", len(all), len(baseball), added, len(skipped)+len(claims)-added)
	if len(taken) > 0 {
		recordTakenLeagues(c.ctx, c.feed, c.uid, taken)
	}
}

// leagueClaims decides which memberships to claim, one for each league, in the
// order that Fantrax gave. skipped says why each other league has none.
//
// THE ORIGINAL LEAGUE USES THE PROVEN TEAM, never the team in the list. That
// team came from MyTeamIDs or from the user's own choice, and a different
// answer here must not replace it.
//
// In any other league, two teams are never settled by taking the first, the
// same rule as proveTeam. There is no way to ask the user about that league
// yet, so it is skipped.
func leagueClaims(leagues []fantrax.AccountLeague, originalID string, original teamProof) (
	claims []lineupapi.Membership, skipped []string) {

	var order []string
	names := map[string]string{}
	teams := map[string][]string{}
	for _, l := range leagues {
		if !slices.Contains(order, l.LeagueID) {
			order = append(order, l.LeagueID)
			names[l.LeagueID] = l.LeagueName
		}
		if l.TeamID != "" && !slices.Contains(teams[l.LeagueID], l.TeamID) {
			teams[l.LeagueID] = append(teams[l.LeagueID], l.TeamID)
		}
	}
	for _, id := range order {
		owned := teams[id]
		if id == originalID {
			owned = []string{original.teamID}
		}
		switch len(owned) {
		case 1:
			claims = append(claims, lineupapi.Membership{
				Platform:    lineupapi.PlatformFantrax,
				LeagueID:    id,
				TeamID:      owned[0],
				DisplayName: names[id],
				// AutoApply stays false. Consent to write to a league comes
				// from the user, one league at a time. For the original team,
				// UpsertFantraxMembership puts the user's consent in.
			})
		case 0:
			skipped = append(skipped, fmt.Sprintf("%s (%q): the account has no team in it", id, names[id]))
		default:
			skipped = append(skipped, fmt.Sprintf("%s (%q): the account has %d teams in it and none is chosen",
				id, names[id], len(owned)))
		}
	}
	// The original league works without this list, but its membership is then
	// missing. Say so, because the two normally agree.
	if originalID != "" && !slices.Contains(order, originalID) {
		skipped = append(skipped, fmt.Sprintf("%s: the original league is not in the list "+
			"that Fantrax gave", originalID))
	}
	return claims, skipped
}

// recordTakenLeagues writes one activity feed entry that names the leagues
// connect did not add because another account holds the team.
//
// Feed only: no notify.Deliver, so no push. The connection worked, and nothing
// here needs the user at once.
func recordTakenLeagues(ctx context.Context, feed feedWriter, uid lineupapi.UserID, leagues []string) {
	if feed == nil {
		fmt.Fprintf(os.Stderr, "warning: no activity feed for %s; the leagues %q were not added "+
			"and the user is not told\n", uid, leagues)
		return
	}
	now := time.Now().UTC()
	n := lineupapi.Notification{
		ID:     lineupapi.NewNotificationID(now),
		Kind:   "alert",
		Status: "info",
		Title:  "Some Fantrax leagues were not added",
		Message: "Your Fantrax account is connected. These leagues were not added, because another " +
			"RosterBot account already has your team in them: " + strings.Join(leagues, ", ") + ".",
		UserID:    string(uid),
		CreatedAt: now.Format(time.RFC3339),
		RunID:     os.Getenv("RUN_ID"),
	}
	if err := feed.PutNotification(ctx, n); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write the skipped leagues to %s's feed: %v\n", uid, err)
	}
}
