package lineupapi

import (
	"errors"
	"time"

	"github.com/nixon-commits/rosterbot/internal/wiretime"
)

// Platform names a fantasy provider.
//
// A named string rather than a bool-per-platform because the set grows: the
// question a caller asks is "which provider", and every alternative encoding
// answers it by elimination.
type Platform string

const (
	PlatformFantrax Platform = "fantrax"
	PlatformSleeper Platform = "sleeper"
)

// Membership is one league a tenant belongs to, on any platform.
type Membership struct {
	Platform Platform `json:"platform"`

	// LeagueID is the league on the platform.
	//
	// It is empty on ONE entry only: the Fantrax membership that AllMemberships
	// projects from User.TeamID. That team is in the league of the deployment
	// (FANTRAX_LEAGUE_ID in internal/config), and this package does not read
	// that config. Every STORED Fantrax membership has a league id, because
	// UpsertFantraxMembership refuses one without it (rosterbot-2d8z.1).
	LeagueID string `json:"league_id,omitempty"`

	// TeamID is the Fantrax team id, or the Sleeper user id that owns a roster
	// in this league. On both platforms it answers "which team here is yours".
	TeamID      string `json:"team_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`

	// Writable is whether RosterBot can act on this league. Permanently false
	// for Sleeper, whose public API has no write endpoints.
	//
	// Stored rather than derived from Platform at each call site: a capability
	// check that is a field read cannot be got wrong by a third platform the
	// way a repeated string comparison can.
	//
	// Of the Fantrax leagues, only the ORIGINAL one is writable for now. A run
	// for another league only proposes (ResolveRunTarget), and no job starts
	// one (rosterbot-2d8z.3). AllMemberships decides this value. The stored
	// one is never read.
	Writable bool `json:"writable"`

	// AutoApply is the user's consent for the bot to WRITE the lineup of this
	// league. It is false until the user sets it. It has a meaning for Fantrax
	// only, because no other platform is writable.
	//
	// Do not read it directly. For the original team, it is the user's consent
	// only when ConsentRecorded is true. User.autoApplyIn reads both.
	AutoApply bool `json:"auto_apply,omitempty"`

	// ConsentRecorded says that AutoApply holds a decision of the user.
	//
	// It separates two meanings of a stored false for the ORIGINAL team: "the
	// user said no", and "connect stored false and nobody copied the user's
	// choice yet". Without it, User.AutoApply decides for that team.
	//
	// It is also what makes a deploy safe. Code from before this field loses it
	// on each write, and writes User.AutoApply only. The next read then uses
	// User.AutoApply, so a switch to off by that code is not lost.
	//
	// It is not on the wire: MembershipOut does not have it.
	ConsentRecorded bool `json:"consent_recorded,omitempty"`

	// Support is what connect found when it last read the rules of this league.
	// nil means that nobody read them, which is not the same as "no". Connect is
	// the only writer. A run does not read it: each run checks the rules itself.
	Support *LeagueSupport `json:"support,omitempty"`

	AddedAt time.Time `json:"added_at"`
}

// LeagueSupport says if RosterBot can manage a league, from its own rules
// (fantrax.LeagueRules). Reason is empty for a league that is supported.
type LeagueSupport struct {
	Supported bool      `json:"supported"`
	Reason    string    `json:"reason,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// ErrInvalidMembership reports a Fantrax membership that cannot be stored: the
// platform is not Fantrax, or the league id or the team id is empty.
var ErrInvalidMembership = errors.New("lineupapi: invalid fantrax membership")

// AllMemberships returns the tenant's leagues across platforms, Fantrax first.
//
// The order is: the original Fantrax team, then the stored Fantrax leagues,
// then every other platform.
//
// The original team is PROJECTED from TeamID, not read from a stored
// membership. Callers get one uniform list, while the field that the connect
// flow proves against Fantrax's own MyTeamIDs stays singular and untouched.
// If a stored Fantrax membership has the same team, the projection is left
// out and the stored entry is the only one. Two entries for one team would
// make a client show the league two times, with two auto-apply values.
//
// AutoApply is the value that the run path reads (autoApplyIn), for each entry.
// A stored false that nobody decided would tell the user that the bot does not
// write to a team it writes to.
//
// A tenant with no proven team yields no projected entry. An empty TeamID is
// "not connected yet", and a membership claiming a league with no team in it
// would be a fact nobody established.
func (u *User) AllMemberships() []Membership {
	out := make([]Membership, 0, len(u.Memberships)+1)
	if u.TeamID != "" && !u.hasStoredFantraxTeam(u.TeamID) {
		out = append(out, Membership{
			Platform:  PlatformFantrax,
			TeamID:    u.TeamID,
			Writable:  true,
			AutoApply: u.AutoApply,
			AddedAt:   u.CreatedAt,
		})
	}
	// append onto a fresh slice, never returning u.Memberships itself — a
	// caller appending to the result would otherwise write into the record.
	//
	// Writable is set here and is never trusted from the store. It is true
	// for the original Fantrax team only, the one team the run path acts on. Clients read this field to decide whether to offer a write
	// action, so "every constructor sets it correctly" being a convention
	// rather than a guarantee is not good enough. A hand-edited record or a
	// constructor added later would otherwise put a wrong value in front of a
	// user. m is a copy, so the stored membership is untouched.
	for _, m := range u.Memberships {
		if m.Platform == PlatformFantrax {
			m.Writable = m.TeamID == u.TeamID
			m.AutoApply = u.autoApplyIn(m)
			out = append(out, m)
		}
	}
	for _, m := range u.Memberships {
		if m.Platform != PlatformFantrax {
			m.Writable = false
			m.AutoApply = false
			out = append(out, m)
		}
	}
	return out
}

func (u *User) hasStoredFantraxTeam(teamID string) bool {
	for _, m := range u.Memberships {
		if m.Platform == PlatformFantrax && m.TeamID == teamID {
			return true
		}
	}
	return false
}

// autoApplyIn is the consent for one stored Fantrax membership.
//
// For the original team with no recorded decision, it is User.AutoApply. That
// is the migration of rosterbot-2d8z.1.2, done at each read. It needs no
// script, and a scheduled run writes nothing to the profile. The copy is saved
// by the next connect (UpsertFantraxMembership) or the next choice of the user
// (SetOriginalAutoApply).
func (u *User) autoApplyIn(m Membership) bool {
	if m.TeamID == u.TeamID && !m.ConsentRecorded {
		return u.AutoApply
	}
	return m.AutoApply
}

// OriginalAutoApply is the user's consent for the original team. The run path
// and every route that shows the consent of a user read it here, so they
// cannot show different values.
//
// With no stored membership for that team, User.AutoApply decides. That is
// every user who did not connect since memberships were first stored.
func (u *User) OriginalAutoApply() bool {
	for _, m := range u.Memberships {
		if u.TeamID != "" && m.Platform == PlatformFantrax && m.TeamID == u.TeamID {
			return u.autoApplyIn(m)
		}
	}
	return u.AutoApply
}

// SetOriginalAutoApply records the user's choice for the original team, in
// memory. It is the one place that writes it. It changes no other league.
//
// It writes the membership and User.AutoApply. The second one is for a user
// with no stored membership, and for code from before memberships: if the
// deploy is reverted, that code reads the correct choice.
func (u *User) SetOriginalAutoApply(on bool) {
	u.AutoApply = on
	for i, m := range u.Memberships {
		if u.TeamID != "" && m.Platform == PlatformFantrax && m.TeamID == u.TeamID {
			u.Memberships[i].AutoApply = on
			u.Memberships[i].ConsentRecorded = true
		}
	}
}

// SetLeagueAutoApply records the user's choice for one stored Fantrax league, in
// memory. It gives false if the profile has no such league, and changes nothing.
func (u *User) SetLeagueAutoApply(league string, on bool) bool {
	for i, m := range u.Memberships {
		if league == "" || m.Platform != PlatformFantrax || m.LeagueID != league {
			continue
		}
		if u.TeamID != "" && m.TeamID == u.TeamID {
			u.SetOriginalAutoApply(on)
			return true
		}
		u.Memberships[i].AutoApply = on
		u.Memberships[i].ConsentRecorded = true
		return true
	}
	return false
}

// UpsertFantraxMembership records one Fantrax league on the profile, in
// memory. It is the one place that decides what a second write for the same
// league keeps, so the two stores cannot differ.
//
// It does NOT claim the team. UserStore.ClaimFantraxMembership claims the team
// first and then calls this. A caller that uses this alone skips the
// ErrTeamTaken rule.
//
// For a league that is already stored:
//   - the display name is replaced, because Fantrax is the authority for it;
//   - AddedAt is kept;
//   - Support is replaced, unless m has none: then the last answer is kept;
//   - AutoApply is kept if the team is the same. A connect that runs again
//     must not remove a consent that the user gave.
//   - AutoApply becomes false if the team is different. Consent to write to
//     one roster is not consent to write to another one.
//
// For a new league, AutoApply is the value in m. Callers pass false.
//
// The original team is the exception to the last two. With no recorded
// decision it takes User.AutoApply, the same value that a read gives. So a
// connect, or the new team after a year rollover, does not change the consent.
func (u *User) UpsertFantraxMembership(m Membership) error {
	if m.Platform != PlatformFantrax || m.LeagueID == "" || m.TeamID == "" {
		return ErrInvalidMembership
	}
	for i, have := range u.Memberships {
		if have.Platform != PlatformFantrax || have.LeagueID != m.LeagueID {
			continue
		}
		m.AddedAt = have.AddedAt
		if m.Support == nil {
			m.Support = have.Support
		}
		m.AutoApply, m.ConsentRecorded = false, false
		if have.TeamID == m.TeamID {
			m.AutoApply, m.ConsentRecorded = have.AutoApply, have.ConsentRecorded
		}
		u.Memberships[i] = u.withOriginalConsent(m)
		return nil
	}
	if m.AddedAt.IsZero() {
		m.AddedAt = time.Now().UTC()
	}
	u.Memberships = append(u.Memberships, u.withOriginalConsent(m))
	return nil
}

// withOriginalConsent saves the copy that autoApplyIn makes at a read. It
// changes the original team only.
func (u *User) withOriginalConsent(m Membership) Membership {
	if m.TeamID == u.TeamID {
		m.AutoApply, m.ConsentRecorded = u.autoApplyIn(m), true
	}
	return m
}

// DropFantraxTeam removes teamID from the profile, in memory: from TeamID, and
// from the stored Fantrax memberships. It reports whether anything changed. It
// is the one place that decides what a release removes, so the two stores
// cannot differ. It does NOT release the team claim; UserStore.ReleaseTeam does.
func (u *User) DropFantraxTeam(teamID string) bool {
	if teamID == "" {
		return false
	}
	changed := false
	if u.TeamID == teamID {
		// The membership that holds the choice is removed below. Keep the
		// choice on the profile, because the renewed league takes it from there.
		u.AutoApply = u.OriginalAutoApply()
		u.TeamID = ""
		changed = true
	}
	var kept []Membership
	for _, m := range u.Memberships {
		if m.Platform == PlatformFantrax && m.TeamID == teamID {
			changed = true
			continue
		}
		kept = append(kept, m)
	}
	u.Memberships = kept
	return changed
}

// FantraxTeamIn returns the team stored for one Fantrax league, or "" if the
// profile has no membership for it. A store reads it before an upsert to learn
// which team the upsert replaces.
func (u *User) FantraxTeamIn(leagueID string) string {
	for _, m := range u.Memberships {
		if m.Platform == PlatformFantrax && m.LeagueID == leagueID {
			return m.TeamID
		}
	}
	return ""
}

// FantraxTeamIDs returns every Fantrax team this user holds a claim for: the
// original team, then the team of each stored Fantrax membership, with no
// duplicates. DeleteUser releases a claim for each one.
func (u *User) FantraxTeamIDs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	add(u.TeamID)
	for _, m := range u.Memberships {
		if m.Platform == PlatformFantrax {
			add(m.TeamID)
		}
	}
	return out
}

// MembershipOut is one membership as a CLIENT sees it, and it exists solely so
// AddedAt can be a wiretime.Time.
//
// Membership itself must keep its time.Time: it is stored inside the user
// record, which FileUserStore writes as JSON and ddbuser writes through
// attributevalue — which ignores json tags entirely and encodes a struct as a
// time only when the type is ConvertibleTo(time.Time). wiretime.Time wraps its
// instant in an UNEXPORTED field, so it is not convertible, and attributevalue
// falls through to the generic struct path and emits an empty M. Measured: a
// time.Time field marshals to an S attribute, the wrapper to an M with no
// members — so converting the stored struct would silently persist no timestamp
// at all, which is worse than the durable-format churn rosterbot-4e1j rules out.
// This is the other half of that rule: where a durable record is also served on
// the wire, convert at the response boundary.
//
// Field order mirrors Membership exactly, because encoding/json emits struct
// order and these keys are an existing contract.
type MembershipOut struct {
	Platform    Platform      `json:"platform"`
	LeagueID    string        `json:"league_id,omitempty"`
	TeamID      string        `json:"team_id,omitempty"`
	DisplayName string        `json:"display_name,omitempty"`
	Writable    bool          `json:"writable"`
	AutoApply   bool          `json:"auto_apply"`
	AddedAt     wiretime.Time `json:"added_at"`

	// These three are absent if nobody read the rules of the league yet.
	// UnsupportedReason is present only if Supported is false.
	Supported         *bool          `json:"supported,omitempty"`
	UnsupportedReason string         `json:"unsupported_reason,omitempty"`
	RulesCheckedAt    *wiretime.Time `json:"rules_checked_at,omitempty"`
}

// MembershipsOut projects the stored memberships onto the wire type. Every
// /v1/memberships response goes through it; handing AllMemberships' result
// straight to writeJSON is the mistake it exists to remove.
//
// Non-nil for an empty input, so the JSON is [] rather than null — the three
// handlers all report the caller's whole list, and a client distinguishing
// "no leagues" from "field missing" would be reading a difference that means
// nothing.
func MembershipsOut(ms []Membership) []MembershipOut {
	out := make([]MembershipOut, 0, len(ms))
	for _, m := range ms {
		o := MembershipOut{
			Platform:    m.Platform,
			LeagueID:    m.LeagueID,
			TeamID:      m.TeamID,
			DisplayName: m.DisplayName,
			Writable:    m.Writable,
			AutoApply:   m.AutoApply,
			AddedAt:     wiretime.New(m.AddedAt),
		}
		if s := m.Support; s != nil {
			o.Supported, o.UnsupportedReason = new(s.Supported), s.Reason
			o.RulesCheckedAt = new(wiretime.New(s.CheckedAt))
		}
		out = append(out, o)
	}
	return out
}
