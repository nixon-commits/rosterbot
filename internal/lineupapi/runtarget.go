package lineupapi

import (
	"errors"
	"fmt"
)

// RunTarget is the one league that a run acts on: the league, the user's team
// in it, and whether the run may write the lineup (rosterbot-2d8z.1.2).
//
// The zero value names no league and permits no write.
type RunTarget struct {
	LeagueID  string
	TeamID    string
	AutoApply bool

	// Note says why AutoApply is off when the user's choice is not the reason.
	// Without it, a run that only proposes looks the same as a user who said no.
	Note string
}

// ErrLeagueNotAvailable reports a selected league that the run cannot act on:
// the profile could not be read, or it has no Fantrax team in that league.
var ErrLeagueNotAvailable = errors.New("lineupapi: the selected league is not available to this user")

// ResolveRunTarget decides the league, the team and the consent of one run.
//
// originalLeague is the league of the deployment. provenTeam is the user's team
// in it, from the verified connection. selected is the requested league, and ""
// means the original one. u is nil if the profile could not be read.
//
// THE ORIGINAL LEAGUE always gives a target, as it did before memberships
// existed: a run can propose without the profile. Consent is off unless the
// profile was read and agrees with the connection about the team. Consent to
// write to one roster is not consent to write to another one. A profile that
// names no team is an old record, not a disagreement.
//
// ANOTHER LEAGUE needs a stored membership, because nothing else says which
// team is the user's. Without one the run stops. It must never use the original
// league instead: it would then set a lineup that nobody asked for.
func ResolveRunTarget(u *User, provenTeam, originalLeague, selected string) (RunTarget, error) {
	if selected == "" || selected == originalLeague {
		t := RunTarget{LeagueID: originalLeague, TeamID: provenTeam}
		switch {
		case u == nil:
			t.Note = "could not read the auto-apply preference"
		case u.TeamID != "" && u.TeamID != provenTeam:
			t.Note = fmt.Sprintf("the profile names team %s and the connection proved team %s",
				u.TeamID, provenTeam)
		default:
			t.AutoApply = u.OriginalAutoApply()
		}
		return t, nil
	}

	if u == nil {
		return RunTarget{}, fmt.Errorf("%w: %s: could not read the profile", ErrLeagueNotAvailable, selected)
	}
	team := u.FantraxTeamIn(selected)
	if team == "" {
		return RunTarget{}, fmt.Errorf("%w: %s: no membership with a team", ErrLeagueNotAvailable, selected)
	}
	// PROPOSE ONLY, also when the stored consent of this league is on.
	//
	// The lineup of another league can be wrong today. fetchSlots
	// (internal/fantrax/client.go) skips a slot name that it does not know and
	// reports no error, and the IL and minors slot counts are the values of
	// the original league. So this does not read the membership's AutoApply.
	//
	// rosterbot-2d8z.2 reads those rules for each league, and it removes this
	// limit: set AutoApply from the membership (User.autoApplyIn) here.
	return RunTarget{
		LeagueID: selected,
		TeamID:   team,
		Note:     "a league other than the original one is propose-only until rosterbot-2d8z.2",
	}, nil
}
