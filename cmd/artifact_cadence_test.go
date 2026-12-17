package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/nixon-commits/rosterbot/internal/statestore/layout"
)

// layout.Artifact.Cadence restates a decision that the season gate already
// makes for the job that writes the artifact. This test reads the schedule
// table in infra/infra.go and compares the two, so that they cannot drift: a
// wrong InSeasonOnly hides a dead winter job on the Infra page.
func TestArtifactCadence_AgreesWithTheSeasonGate(t *testing.T) {
	// Written by a job that the gate stops, and nevertheless written all year.
	yearRoundAnyway := map[string]string{
		layout.RunLedger.S3Prefix:    "the entrypoint writes a row for each launch, also for a gated one",
		layout.RunOutput.S3Prefix:    "Claims writes it in the winter",
		layout.TenantRoster.S3Prefix: "the dispatcher writes it before the task and its gate run",
	}

	src, err := os.ReadFile(filepath.Join("..", "infra", "infra.go"))
	if err != nil {
		t.Fatal(err)
	}
	command := map[string]string{}
	for _, m := range regexp.MustCompile(`\{"([A-Za-z]+)",\s*"cron\([^"]*",\s*jsii\.Strings\("([a-z-]+)"`).FindAllStringSubmatch(string(src), -1) {
		command[m[1]] = m[2]
	}
	if len(command) < 15 {
		t.Fatalf("found only %d schedules in infra/infra.go; the pattern does not match the table", len(command))
	}

	for _, a := range layout.All() {
		if a.Producer == "" {
			if a.Cadence == layout.InSeasonOnly {
				t.Errorf("%s: InSeasonOnly with no producer; nothing supports that claim", a.Name)
			}
			continue
		}
		pol, ok := seasonPolicies[command[a.Producer]]
		if !ok {
			t.Errorf("%s: producer %q (command %q) has no season policy", a.Name, a.Producer, command[a.Producer])
			continue
		}
		want := layout.YearRound
		if _, except := yearRoundAnyway[a.S3Prefix]; pol.InSeasonOnly && !except {
			want = layout.InSeasonOnly
		}
		if a.Cadence != want {
			t.Errorf("%s: Cadence = %d, but the gate policy of %q gives %d", a.Name, a.Cadence, command[a.Producer], want)
		}
	}
}
