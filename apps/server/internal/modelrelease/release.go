// Package modelrelease preserves the read contracts of supported published
// releases. It never executes an old model or relabels it as the current one.
package modelrelease

import (
	_ "embed"
	"encoding/json"

	"rai/server/internal/modelmanifest"
	rd "rai/server/internal/readiness"
	rc "rai/server/internal/recovery"
)

type Release struct {
	Manifest          modelmanifest.Manifest `json:"manifest"`
	LoadConfigHash    string                 `json:"loadConfigHash"`
	AbilityConfigHash string                 `json:"abilityConfigHash"`
	RecoveryConfig    rc.Config              `json:"recoveryConfig"`
	ReadinessConfig   rd.Config              `json:"readinessConfig"`
}

// Holds the current release and the one before it (the rollback target).
// When the manifest changes, append the new release and drop the oldest; never
// rewrite an entry to match newer code. Older stacks are no longer readable:
// their datasets move to the current stack through auto-activation, which
// recomputes history instead of reading old artifacts.
//
//go:embed releases.json
var frozen []byte

var releases = func() []Release {
	var rs []Release
	if err := json.Unmarshal(frozen, &rs); err != nil {
		panic(err)
	}
	for _, r := range rs {
		if r.Manifest.Validate() != nil || len(r.LoadConfigHash) != 64 || len(r.AbilityConfigHash) != 64 {
			panic("invalid frozen model release")
		}
	}
	return rs
}()

// Lookup requires the complete assignment identity, not just its short stack
// name. Timezone is the dataset's calendar, also bound by artifact validation.
func Lookup(stack, manifest, timezone string) (Release, bool) {
	for _, r := range releases {
		h, err := modelmanifest.Hash(r.Manifest)
		if err == nil && h == manifest && stack == "rai-v2-"+h[:16] {
			r.Manifest.Diagnostics = append([]modelmanifest.Component(nil), r.Manifest.Diagnostics...)
			r.Manifest.ConsumerVersions = append([]string(nil), r.Manifest.ConsumerVersions...)
			r.RecoveryConfig.Timezone = timezone
			r.ReadinessConfig.Timezone = timezone
			return r, true
		}
	}
	return Release{}, false
}

// Manifests lists the full manifest hashes of the retained releases (the
// current one and its rollback target), oldest first.
func Manifests() []string {
	out := make([]string, 0, len(releases))
	for _, r := range releases {
		if h, err := modelmanifest.Hash(r.Manifest); err == nil {
			out = append(out, h)
		}
	}
	return out
}

var hrSettingsStacks = func() map[string]bool {
	out := make(map[string]bool)
	for _, r := range releases {
		if r.Manifest.ProductSchema == modelmanifest.ProductSchema4 {
			h, _ := modelmanifest.Hash(r.Manifest)
			out["rai-v2-"+h[:16]] = true
		}
	}
	return out
}()

// UsesHRSettings reports whether the retained release uses independent HR settings.
func UsesHRSettings(stack string) bool { return hrSettingsStacks[stack] }

// SupportsFiveZonePace reports whether this release enables five-zone pace
// review (pace-zones/4), runningFitness.paceProfile, and workout-focus
// training pace targets (training-pace/1).
func (r Release) SupportsFiveZonePace() bool {
	return r.Manifest.PaceReview != nil && r.Manifest.PaceReview.Version == "v2"
}
