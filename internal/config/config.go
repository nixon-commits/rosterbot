package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	Username string
	Password string
	LeagueID string
	TeamID   string
	DryRun   bool

	// AutoApply decides whether the bot WRITES a lineup or only proposes one.
	// True for the single-tenant env path; set from the tenant's profile
	// otherwise, where it is false until a person turns it on.
	AutoApply bool

	// HitterProjection / PitcherProjection are the tenant's per-role projection
	// choices, copied from their profile by the tenant path (empty on the
	// single-tenant env path and whenever the tenant never chose — downstream
	// resolves empty to the deployment default). Base family names only; the
	// optimize resolver treats anything it can't validate as empty, with a
	// warning (rosterbot-5qvs).
	HitterProjection  string
	PitcherProjection string

	Dates []time.Time
	// ILSlots and MinorsSlots are used only if the rules of the league do not
	// give a count. 0 means not set.
	ILSlots           int
	MinorsSlots       int
	GSTrackingEnabled bool // enables GS-budget tracking (optimizer) and gs-check; the real min/max are always fetched live from Fantrax, never guessed
	BlendMinGP        int  // min games played before blending recent stats (default 2)

	// HitterRecencyBlend turns the hitter recency blend back on
	// (HITTER_RECENCY_BLEND, default false). Off since the 2026 season review
	// (rosterbot-jyt0.3): hitters are valued from the base projection alone.
	// The pitcher blend has no switch and is always on.
	HitterRecencyBlend bool

	// Prospect report settings (all optional, with defaults).
	ProspectRollingDays    int
	ProspectMinGames       int
	ProspectRankCacheHours int
	ProspectRankThreshold  int

	// GS-check settings (all optional; validated by the gs-check command).
	PushoverUserKey  string // Pushover user key for push notifications
	PushoverGroupKey string // Pushover group key for GS violation alerts
	PushoverAPIToken string // Pushover app API token
}

func Load(dryRun bool, dates []time.Time) (*Config, error) {
	// Load .env if present (local dev); ignore error if missing (GHA uses env directly)
	_ = godotenv.Load()

	cfg := &Config{
		Username: os.Getenv("FANTRAX_USERNAME"),
		Password: os.Getenv("FANTRAX_PASSWORD"),
		LeagueID: os.Getenv("FANTRAX_LEAGUE_ID"),
		TeamID:   os.Getenv("FANTRAX_TEAM_ID"),
		DryRun:   dryRun,
		// TRUE BY DEFAULT, and only the tenant path lowers it.
		//
		// This is the single-tenant contract: a deployment configured entirely
		// from FANTRAX_* env vars has exactly one operator, who by running the
		// bot at all has asked it to manage their team. Defaulting false there
		// would silently stop every existing deployment and local run from
		// applying anything.
		//
		// resolveTenantCredentials overwrites it from the tenant's own profile,
		// where it defaults FALSE — a manager who connects has consented to the
		// bot READING their team, and separately has to consent to it WRITING
		// (rosterbot-18wq, design decision 11).
		AutoApply:         true,
		Dates:             dates,
		ILSlots:           envInt("FANTRAX_IL_SLOTS", 0),
		MinorsSlots:       envInt("FANTRAX_MINORS_SLOTS", 0),
		GSTrackingEnabled: envBool("GS_TRACKING_ENABLED", false),
		BlendMinGP:        envInt("BLEND_MIN_GP", 2),

		HitterRecencyBlend: envBool("HITTER_RECENCY_BLEND", false),

		ProspectRollingDays:    envInt("PROSPECT_ROLLING_DAYS", 14),
		ProspectMinGames:       envInt("PROSPECT_MIN_GAMES", 8),
		ProspectRankCacheHours: envInt("PROSPECT_RANK_CACHE_HOURS", 168),
		ProspectRankThreshold:  envInt("PROSPECT_UPGRADE_RANK_THRESHOLD", 20),

		PushoverUserKey:  os.Getenv("PUSHOVER_USER_KEY"),
		PushoverGroupKey: os.Getenv("PUSHOVER_GROUP_KEY"),
		PushoverAPIToken: os.Getenv("PUSHOVER_API_TOKEN"),
	}

	var missing []string
	for name, val := range map[string]string{
		"FANTRAX_USERNAME":  cfg.Username,
		"FANTRAX_PASSWORD":  cfg.Password,
		"FANTRAX_LEAGUE_ID": cfg.LeagueID,
		"FANTRAX_TEAM_ID":   cfg.TeamID,
	} {
		if val == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required env vars: %v", missing)
	}

	return cfg, nil
}

func envInt(key string, fallback int) int {
	s := os.Getenv(key)
	if s == "" {
		return fallback
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return fallback
	}
	return v
}

func envBool(key string, fallback bool) bool {
	s := os.Getenv(key)
	if s == "" {
		return fallback
	}
	v, err := strconv.ParseBool(s)
	if err != nil {
		return fallback
	}
	return v
}
