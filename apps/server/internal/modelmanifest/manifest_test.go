package modelmanifest

import (
	"strings"
	"testing"

	rd "rai/server/internal/readiness"
	rc "rai/server/internal/recovery"
	sr "rai/server/internal/sessionrecovery"
	te "rai/server/internal/trainingeffect"
	tl "rai/server/internal/trainingload"
)

func TestCurrentManifestIsCanonicalAndVersioned(t *testing.T) {
	m := Current()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	h1, err := Hash(m)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := Hash(Current())
	if err != nil || h1 != h2 || len(h1) != 64 {
		t.Fatalf("unstable hash %q %q %v", h1, h2, err)
	}
	if m.Features.Version != "v1" || m.Features.JobKind != StackJobKind || m.Load.Version != "v2" || m.VO2Max.ModelID != "rai.vo2max.submax" || m.VO2Max.Version != "v1" {
		t.Fatalf("identities %+v %+v", m.Features, m.VO2Max)
	}
	if m.Readiness.Version != "v4" || m.Readiness.Schema != "rai.readiness.training/4" || m.Recovery.Version != "v4" || m.ProductSchema != ProductSchema4 {
		t.Fatal("readiness v4 / schema4 boundary missing")
	}
	if m.RunningAbility.ModelID != "rai.running_fitness" || m.RunningAbility.ArtifactKey != "running_fitness" || m.AbilityEstimate != nil {
		t.Fatal("retired running ability still in the current manifest")
	}
	if m.TrainingEffect == nil || m.TrainingEffect.ModelID != "rai.training_effect" || m.TrainingEffect.ConfigHash != te.ConfigHash() {
		t.Fatal("training effect component missing from the current manifest")
	}
	if m.PaceReview == nil || m.PaceReview.Version != "v2" || m.PaceReview.Schema != "rai.workout_pace_reviews/2" || len(m.PaceReview.ConfigHash) != 64 {
		t.Fatalf("pace review v2 component missing or invalid: %+v", m.PaceReview)
	}
	t.Logf("current stack=%s manifest=%s paceReviewConfigHash=%s", StackID(), h1, m.PaceReview.ConfigHash)
	s3 := schema3Manifest()
	if h, _ := Hash(s3); h == h1 || s3.Validate() != nil {
		t.Fatal("schema3 manifest must remain valid and distinct")
	}
	for _, d := range m.Diagnostics {
		if !strings.HasPrefix(d.Schema, "rai.") || d.Version != "v1" {
			t.Fatalf("diagnostic %+v", d)
		}
	}
}

func TestManifestRejectsDuplicateAndUnvalidated(t *testing.T) {
	m := Current()
	m.Diagnostics = append(m.Diagnostics, m.Diagnostics[0])
	if err := m.Validate(); err == nil {
		t.Fatal("duplicate accepted")
	}
	m = Current()
	m.PhysiologicallyValidated = true
	if err := m.Validate(); err == nil {
		t.Fatal("unvalidated claim accepted")
	}
}

// Components whose packages keep parameters in a struct or named constants
// must take their identity from those packages, so a parameter edit cannot
// be published under the previous stack.
func TestConfigHashesDeriveFromModelParameters(t *testing.T) {
	m := Current()
	for name, pair := range map[string][2]string{
		"recovery":        {m.Recovery.ConfigHash, rc.ManifestHashV4()},
		"readiness":       {m.Readiness.ConfigHash, rd.DefaultV4Config("").Hash()},
		"sessionRecovery": {m.SessionRecovery.ConfigHash, sr.ConfigHash()},
		"loadFocus":       {m.LoadFocus.ConfigHash, tl.FocusConfigHash()},
		"trainingEffect":  {m.TrainingEffect.ConfigHash, te.ConfigHash()},
	} {
		if pair[0] != pair[1] {
			t.Fatalf("%s config hash is not the package identity", name)
		}
	}
	for name, c := range map[string]string{"features": m.Features.ConfigHash, "load": m.Load.ConfigHash, "loadState": m.LoadState.ConfigHash, "externalVO2": m.ExternalVO2.ConfigHash} {
		base := baselineManifest()
		if c == "" || c == base.Features.ConfigHash || c == base.Load.ConfigHash || c == base.LoadState.ConfigHash || c == base.ExternalVO2.ConfigHash {
			t.Fatalf("%s config hash is still a bare design string", name)
		}
	}
	// The recovery identity covers the numeric config, not just the policy text.
	cfg := rc.DefaultV4Config("")
	cfg.DominantWeight += .01
	if rc.Hash(cfg) == rc.Hash(rc.DefaultV4Config("")) || derived("x", "a") == derived("x", "b") || derived("x", "a") == digest("x") {
		t.Fatal("derived identity ignores its parameters")
	}
}
