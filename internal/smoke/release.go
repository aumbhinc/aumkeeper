package smoke

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Release is the part of one entry of `flyctl releases --json` the
// rollback uses. flyctl prints fly-go's Release struct, which has no json
// tags, so the keys are the Go field names.
type Release struct {
	Version  int
	Status   string
	ImageRef string
}

// LiveImage returns the image of the newest completed release in the
// output of `flyctl releases --json`. Run before a deploy, that is the
// release to roll back to.
func LiveImage(releasesJSON []byte) (Release, error) {
	var releases []Release
	if err := json.Unmarshal(releasesJSON, &releases); err != nil {
		return Release{}, fmt.Errorf("reading flyctl releases: %w", err)
	}
	var best Release
	found := false
	for _, r := range releases {
		if !strings.EqualFold(r.Status, "complete") || strings.TrimSpace(r.ImageRef) == "" {
			continue
		}
		if !found || r.Version > best.Version {
			best, found = r, true
		}
	}
	if !found {
		return Release{}, fmt.Errorf("no completed release with an image")
	}
	return best, nil
}

// ImageLabelPrefix starts the image label the deploy workflow sets
// (flyctl deploy --image-label git-<commit>), so a later deploy knows
// which commit the live release runs.
const ImageLabelPrefix = "git-"

var labelCommit = regexp.MustCompile(`:` + ImageLabelPrefix + `([0-9a-f]{7,40})(?:@|$)`)

// CommitFromImage returns the git commit in an image reference such as
// "registry.fly.io/app:git-1d6ddac…@sha256:…", or "" when the image was
// not labelled by the deploy workflow.
func CommitFromImage(ref string) string {
	m := labelCommit.FindStringSubmatch(strings.TrimSpace(ref))
	if m == nil {
		return ""
	}
	return m[1]
}

// NewMigrations returns the migration files in changed (paths from
// `git diff --name-only --diff-filter=A`) that add a schema change.
func NewMigrations(changed []string) []string {
	var out []string
	for _, p := range changed {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "db/migrations/") && strings.HasSuffix(p, ".up.sql") {
			out = append(out, p)
		}
	}
	return out
}

// RollbackPlan decides whether a failed deploy may be rolled back
// automatically. Code is rolled back only when the live image is known, its
// commit is known, and the deploy added no migration: a migration that ran
// may not work with the older code, so that case is left to a person
// (docs/migrations.md, "Rolling back").
type RollbackPlan struct {
	Image      string
	Automatic  bool
	Reason     string
	Migrations []string
}

// PlanRollback builds the plan. previousCommit is the live release's
// commit ("" if unknown); added lists files the deploy added, or is nil
// when the diff could not be computed (diffOK false).
func PlanRollback(previousImage, previousCommit string, added []string, diffOK bool) RollbackPlan {
	p := RollbackPlan{Image: previousImage}
	switch {
	case previousImage == "":
		p.Reason = "the previous release's image is unknown"
	case previousCommit == "":
		p.Reason = "the previous release was not labelled with its commit, so new migrations cannot be ruled out"
	case !diffOK:
		p.Reason = "the changes since the previous release could not be listed, so new migrations cannot be ruled out"
	default:
		p.Migrations = NewMigrations(added)
		if len(p.Migrations) > 0 {
			p.Reason = "this deploy added migrations; rolling the code back by itself may not be safe"
		} else {
			p.Automatic = true
			p.Reason = "no migrations since the previous release"
		}
	}
	return p
}
