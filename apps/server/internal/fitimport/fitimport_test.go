package fitimport

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	wf "rai/server/internal/workoutfeatures"
)

// encoder writes minimal synthetic FIT files: only the messages and fields
// Decode reads. Nothing here comes from a real recording.
type encoder struct {
	data  []byte
	order interface {
		binary.ByteOrder
		binary.AppendByteOrder
	}
}

type field struct {
	num, base byte
	value     uint64
}

func sizeOf(base byte) int {
	switch base & 0x1F {
	case 3, 4, 11:
		return 2
	case 5, 6, 12:
		return 4
	}
	return 1
}

// define writes a definition for local type lt; devBytes adds developer
// fields that data messages must skip.
func (e *encoder) define(lt byte, global uint16, fs []field, devBytes int) {
	h := 0x40 | lt
	if devBytes > 0 {
		h |= 0x20
	}
	arch := byte(0)
	if e.order == binary.BigEndian {
		arch = 1
	}
	e.data = append(e.data, h, 0, arch)
	e.data = e.order.AppendUint16(e.data, global)
	e.data = append(e.data, byte(len(fs)))
	for _, f := range fs {
		e.data = append(e.data, f.num, byte(sizeOf(f.base)), f.base)
	}
	if devBytes > 0 {
		e.data = append(e.data, 1, 0, byte(devBytes), 0)
	}
}

func (e *encoder) put(header byte, fs []field, devBytes int) {
	e.data = append(e.data, header)
	for _, f := range fs {
		switch sizeOf(f.base) {
		case 1:
			e.data = append(e.data, byte(f.value))
		case 2:
			e.data = e.order.AppendUint16(e.data, uint16(f.value))
		case 4:
			e.data = e.order.AppendUint32(e.data, uint32(f.value))
		}
	}
	e.data = append(e.data, make([]byte, devBytes)...)
}

func (e *encoder) bytes() []byte {
	h := []byte{14, 0x20, 0, 0, 0, 0, 0, 0, '.', 'F', 'I', 'T', 0, 0}
	binary.LittleEndian.PutUint32(h[4:8], uint32(len(e.data)))
	return append(append(h, e.data...), 0, 0) // CRC not checked
}

const (
	tStart   = uint32(1100000000) // FIT seconds
	semicirc = 1 << 31
)

// syntheticRun is a 30-minute outdoor run at 3 m/s and 150 bpm going east,
// with a 60-second pause at minute 10; every 4th record uses a compressed
// timestamp header and records carry two developer bytes.
func syntheticRun(order interface {
	binary.ByteOrder
	binary.AppendByteOrder
}) []byte {
	e := &encoder{order: order}
	e.define(0, msgFileID, []field{{0, 0, 0}, {1, 0x84, 0}, {2, 0x84, 0}}, 0)
	e.put(0, []field{{0, 0, fileTypeActivity}, {1, 0x84, manufacturerGarmin}, {2, 0x84, 3992}}, 0)
	ev := []field{{253, 0x86, 0}, {0, 0, 0}, {1, 0, 0}}
	e.define(1, msgEvent, ev, 0)
	rec := []field{{253, 0x86, 0}, {0, 0x85, 0}, {1, 0x85, 0}, {3, 2, 0}, {73, 0x86, 0}, {78, 0x86, 0}}
	e.define(2, msgRecord, rec, 2)
	recCompressed := rec[1:]
	e.define(3, msgRecord, recCompressed, 2)
	event := func(t uint32, typ uint64) {
		e.put(1, []field{{253, 0x86, uint64(t)}, {0, 0, 0}, {1, 0, typ}}, 0)
	}
	event(tStart, 0)
	dist := 0.0
	for s := uint32(0); s <= 1860; s++ {
		if s > 600 && s < 660 {
			continue // paused
		}
		if s == 600 {
			event(tStart+s, 1)
		}
		if s == 660 {
			event(tStart+s, 0)
		}
		if s != 600 {
			dist += 3
		}
		lon := dist / 6371008.8 * 180 / math.Pi
		vals := []field{{0, 0x85, 0}, {1, 0x85, uint64(uint32(int32(lon / 180 * semicirc)))}, {3, 2, 150}, {73, 0x86, 3000}, {78, 0x86, uint64((20 + 500) * 5)}}
		if s%4 == 1 && s != 661 {
			e.put(0x80|3<<5|byte((tStart+s)&0x1F), vals, 2)
			continue
		}
		e.put(2, append([]field{{253, 0x86, uint64(tStart + s)}}, vals...), 2)
	}
	event(tStart+1860, 4)
	e.define(4, msgSession, []field{{2, 0x86, 0}, {5, 0, 0}, {6, 0, 0}, {7, 0x86, 0}, {8, 0x86, 0}, {9, 0x86, 0}}, 0)
	e.put(4, []field{{2, 0x86, uint64(tStart)}, {5, 0, sportRun}, {6, 0, 0}, {7, 0x86, 1860000}, {8, 0x86, 1800000}, {9, 0x86, uint64(dist * 100)}}, 0)
	return e.bytes()
}

func TestDecodeSyntheticRun(t *testing.T) {
	for _, order := range []interface {
		binary.ByteOrder
		binary.AppendByteOrder
	}{binary.LittleEndian, binary.BigEndian} {
		a, err := Decode(syntheticRun(order))
		if err != nil {
			t.Fatal(err)
		}
		if a.Manufacturer != 1 || a.Product != 3992 || a.Device() != "garmin-3992" || a.Start != float64(tStart)+fitEpoch || a.Elapsed != 1860 || a.Timer != 1800 || a.Indoor() {
			t.Fatalf("session %+v", a)
		}
		if len(a.Records) != 1802 || len(a.Events) != 4 || !a.Events[0].Start || a.Events[1].Start || a.Events[1].At != float64(tStart+600)+fitEpoch {
			t.Fatalf("records %d events %+v", len(a.Records), a.Events)
		}
		for i, r := range a.Records {
			if i > 0 && r.At <= a.Records[i-1].At {
				t.Fatalf("compressed timestamps not increasing at %d", i)
			}
			if r.HR == nil || *r.HR != 150 || r.Speed == nil || *r.Speed != 3 || r.Altitude == nil || math.Abs(*r.Altitude-20) > 1e-9 || r.Lat == nil || *r.Lat != 0 {
				t.Fatalf("record %d %+v", i, r)
			}
		}
	}
}

func TestSnapshotComputesRunFitnessFeatures(t *testing.T) {
	a, err := Decode(syntheticRun(binary.LittleEndian))
	if err != nil {
		t.Fatal(err)
	}
	s, ok := Snapshot("synthetic.fit", a)
	if !ok || len(s.Events) != 2 || s.Events[0].Type != 1 || s.Events[1].Type != 2 || s.DurationUs != 1800e6 || len(s.Routes) != 1 {
		t.Fatalf("snapshot events %+v duration %d routes %d", s.Events, s.DurationUs, len(s.Routes))
	}
	f, err := wf.Compute(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	r := f.RunFitness
	if r == nil || r.DistanceCheck != "consistent" || len(r.Segments) < 8 || f.Timing.Active == nil || math.Abs(*f.Timing.Active-1800) > 1 {
		t.Fatalf("features %+v timing %+v", r, f.Timing)
	}
	for _, seg := range r.Segments {
		if seg.FlatSpeed == nil || math.Abs(*seg.FlatSpeed-3) > .05 || math.Abs(seg.HR-150) > 1e-6 {
			t.Fatalf("segment %+v", seg)
		}
	}
	// A trailing stop without a later start ends the Workout there.
	a.Events = append(a.Events[:3], TimerEvent{At: float64(tStart+1500) + fitEpoch})
	s, _ = Snapshot("synthetic.fit", a)
	if s.End != int64(tStart+1500+fitEpoch)*1e6 || len(s.Events) != 2 {
		t.Fatalf("trailing stop: end %d events %+v", s.End, s.Events)
	}
	if _, ok := Snapshot("short.fit", Activity{Records: a.Records[:MinRecords-1]}); ok {
		t.Fatal("too few records must not convert")
	}
}

func TestDecodeRejectsWithoutPanicking(t *testing.T) {
	good := syntheticRun(binary.LittleEndian)
	if _, err := Decode(good[:11]); !errors.Is(err, ErrNotFIT) {
		t.Fatalf("short header: %v", err)
	}
	bad := append([]byte{}, good...)
	copy(bad[8:12], "XFIT")
	if _, err := Decode(bad); !errors.Is(err, ErrNotFIT) {
		t.Fatalf("magic: %v", err)
	}
	for _, n := range []int{20, 200, 5000, len(good) - 40} {
		cut := append([]byte{}, good[:n]...)
		binary.LittleEndian.PutUint32(cut[4:8], uint32(n-14))
		if _, err := Decode(cut); err == nil {
			t.Fatalf("truncated at %d accepted", n)
		}
	}
	over := append([]byte{}, good...)
	binary.LittleEndian.PutUint32(over[4:8], uint32(len(good)))
	if _, err := Decode(over); !errors.Is(err, ErrTruncated) {
		t.Fatalf("size beyond file: %v", err)
	}
	// A cycling session is not a running activity.
	e := &encoder{order: binary.LittleEndian}
	e.define(0, msgFileID, []field{{0, 0, 0}}, 0)
	e.put(0, []field{{0, 0, fileTypeActivity}}, 0)
	e.define(1, msgSession, []field{{2, 0x86, 0}, {5, 0, 0}}, 0)
	e.put(1, []field{{2, 0x86, uint64(tStart)}, {5, 0, 2}}, 0)
	if _, err := Decode(e.bytes()); !errors.Is(err, ErrNotActivity) {
		t.Fatalf("cycling: %v", err)
	}
	// A data message before its definition is malformed.
	e = &encoder{order: binary.LittleEndian}
	e.put(5, nil, 0)
	if _, err := Decode(e.bytes()); !errors.Is(err, ErrTruncated) {
		t.Fatalf("undefined local type: %v", err)
	}
}

func TestSameRunAndInvalidValues(t *testing.T) {
	a, b := Activity{Start: 1000}, Activity{Start: 1090}
	if !SameRun(a, b) || SameRun(a, Activity{Start: 1200}) {
		t.Fatal("same-run window")
	}
	for _, c := range []struct {
		raw  []byte
		base byte
		ok   bool
	}{{[]byte{0xFF}, 2, false}, {[]byte{0}, 10, false}, {[]byte{0xFF, 0xFF}, 0x84, false}, {[]byte{0xFF, 0xFF, 0xFF, 0x7F}, 0x85, false}, {[]byte{1, 0, 0, 0}, 0x86, true}} {
		v, decoded := scalar(c.raw, c.base, binary.LittleEndian)
		if !decoded || v.ok != c.ok {
			t.Fatalf("%v base %x: %+v", c.raw, c.base, v)
		}
	}
	if _, decoded := scalar([]byte{1, 2, 3}, 0x86, binary.LittleEndian); decoded {
		t.Fatal("array fields are not scalars")
	}
}
