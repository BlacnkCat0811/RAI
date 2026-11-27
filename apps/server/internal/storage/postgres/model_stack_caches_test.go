package postgres

import (
	"strings"
	"testing"

	"rai/server/internal/modelmanifest"
	te "rai/server/internal/trainingeffect"
)

// The VO2 and effect caches are borrowed across stacks, so their keys must
// change whenever a constant the calculation reads changes: the effect key
// carries the constants-derived config hash, the VO2 key the component's
// manifest config hash (not only the hand-edited policy name or version).
func TestCrossStackCacheKeysCarryConfigHashes(t *testing.T) {
	if !strings.Contains(effectPolicy(), te.ConfigHash()) {
		t.Fatalf("effect cache key misses the training effect config hash: %s", effectPolicy())
	}
	if h := modelmanifest.Current().VO2Max.ConfigHash; h == "" || !strings.Contains(vo2EvidencePolicy(), h) {
		t.Fatalf("VO2 cache key misses the VO2 config hash: %s", vo2EvidencePolicy())
	}
	w := stackWorkout{id: "w", factHash: "f"}
	if stackEffectKey(w, te.Input{WorkoutID: "w"}) == "" {
		t.Fatal("empty effect key")
	}
}
