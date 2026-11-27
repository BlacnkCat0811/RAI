package recovery

import "testing"

// The night after a source switch: night 1 was recorded by a sleep app only,
// night 2 by the Watch from 22:30. Bucketing sleep segments by their own end
// put the Watch's evening segment into day 1 with the app's night, where the
// higher-ranked Watch won and night 1 lost all its sleep. With episodes
// (v4), each night keeps its own source.
func TestPrioritizeKeepsEachNightsSleepAcrossASourceSwitch(t *testing.T) {
	const day = 24 * Hour
	base := int64(1_800_000_000) * 1_000_000 / day * day
	days := []Day{{Date: "d0", Start: base - day, End: base}, {Date: "d1", Start: base, End: base + day}, {Date: "d2", Start: base + day, End: base + 2*day}}
	asleep := 1
	seg := func(id, epoch string, rank int, start, end int64) Fact {
		return Fact{Type: Sleep, ID: id, Epoch: epoch, SourceRank: rank, Start: start, End: end, Category: &asleep}
	}
	fs := []Fact{
		// Night 1 (ends on d1), sleep app.
		seg("a1", "app", 2, base-1*Hour, base+3*Hour),
		seg("a2", "app", 2, base+3*Hour, base+7*Hour),
		// Night 2 (ends on d2), Watch, starting before midnight of d1.
		seg("w1", "watch", 0, base+day-90*60*1_000_000, base+day-1),
		seg("w2", "watch", 0, base+day, base+day+6*Hour),
	}
	kept := func(gap int64) map[string]bool {
		out, _ := prioritize(fs, days, gap)
		m := map[string]bool{}
		for _, f := range out {
			m[f.ID] = true
		}
		return m
	}
	if m := kept(DefaultV4Config("UTC").EpisodeGapUs); !m["a1"] || !m["a2"] || !m["w1"] || !m["w2"] {
		t.Fatalf("v4 dropped a night's sleep: %v", m)
	}
	// The retired v2/v3 per-segment buckets are unchanged (and lose night 1).
	if m := kept(0); m["a2"] || !m["w1"] {
		t.Fatalf("v2/v3 bucketing changed: %v", m)
	}
}
