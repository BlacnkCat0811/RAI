// Package fitimport turns running activities recorded as FIT files (Garmin,
// COROS and other watches) into the HealthKit-shaped raw Workout snapshot
// that workoutfeatures reads, so historical runs from another device can be
// replayed offline by the running-fitness backtest. It is pure: bytes in,
// values out, no filesystem, network, database or clock, and it is never
// imported by the API, the Worker or storage.
package fitimport

import (
	"encoding/binary"
	"errors"
	"math"
)

// fitEpoch is 1989-12-31T00:00:00Z in Unix seconds.
const fitEpoch = 631065600

var (
	ErrNotFIT      = errors.New("fitimport: not a FIT file")
	ErrTruncated   = errors.New("fitimport: truncated or malformed FIT data")
	ErrNotActivity = errors.New("fitimport: not a single running activity")
)

// Record is one sample of the activity. Times are Unix seconds; missing
// channels are nil.
type Record struct {
	At       float64
	HR       *float64 // bpm
	Speed    *float64 // m/s
	Lat, Lon *float64 // degrees
	Altitude *float64 // m
}

// TimerEvent is a FIT timer start (Start=true) or stop.
type TimerEvent struct {
	At    float64
	Start bool
}

// Activity is the decoded running session of one FIT activity file.
type Activity struct {
	Manufacturer int
	Product      int
	Start        float64 // Unix seconds
	Elapsed      float64 // s, including pauses
	Timer        float64 // s, excluding pauses
	Distance     *float64
	SubSport     *int
	Records      []Record
	Events       []TimerEvent
}

// FIT global message numbers and field numbers used here.
const (
	msgFileID        = 0
	msgSession       = 18
	msgRecord        = 20
	msgEvent         = 21
	sportRun         = 1
	fileTypeActivity = 4
	fieldTimestamp   = 253
)

type fieldDef struct {
	num, size, base byte
}

type definition struct {
	global uint16
	order  binary.ByteOrder
	fields []fieldDef
	dev    int // total developer field bytes
}

// value is one decoded scalar field; ok is false for the FIT invalid value.
type value struct {
	u  uint64
	i  int64
	ok bool
}

// Decode reads one FIT activity file and returns its running session. Files
// that are not activities, hold no running session or several sessions
// return ErrNotActivity; malformed data returns ErrNotFIT or ErrTruncated,
// never a panic.
func Decode(b []byte) (Activity, error) {
	if len(b) < 12 {
		return Activity{}, ErrNotFIT
	}
	hsize := int(b[0])
	if hsize < 12 || len(b) < hsize || string(b[8:12]) != ".FIT" {
		return Activity{}, ErrNotFIT
	}
	size := int(binary.LittleEndian.Uint32(b[4:8]))
	end := hsize + size
	if end > len(b) {
		return Activity{}, ErrTruncated
	}
	var (
		defs     [16]*definition
		a        Activity
		fileType = -1
		sessions int
		lastTS   uint32
		haveTS   bool
	)
	pos := hsize
	for pos < end {
		h := b[pos]
		pos++
		var d *definition
		compressed := h&0x80 != 0
		if compressed {
			d = defs[(h>>5)&0x3]
		} else if h&0x40 != 0 {
			if pos+5 > end {
				return Activity{}, ErrTruncated
			}
			nd := &definition{order: binary.LittleEndian}
			if b[pos+1] == 1 {
				nd.order = binary.BigEndian
			}
			nd.global = nd.order.Uint16(b[pos+2 : pos+4])
			n := int(b[pos+4])
			pos += 5
			if pos+3*n > end {
				return Activity{}, ErrTruncated
			}
			for k := 0; k < n; k++ {
				nd.fields = append(nd.fields, fieldDef{b[pos], b[pos+1], b[pos+2]})
				pos += 3
			}
			if h&0x20 != 0 {
				if pos+1 > end {
					return Activity{}, ErrTruncated
				}
				m := int(b[pos])
				pos++
				if pos+3*m > end {
					return Activity{}, ErrTruncated
				}
				for k := 0; k < m; k++ {
					nd.dev += int(b[pos+1])
					pos += 3
				}
			}
			defs[h&0x0F] = nd
			continue
		} else {
			d = defs[h&0x0F]
		}
		if d == nil {
			return Activity{}, ErrTruncated
		}
		vals := map[byte]value{}
		for _, f := range d.fields {
			if pos+int(f.size) > end {
				return Activity{}, ErrTruncated
			}
			if v, ok := scalar(b[pos:pos+int(f.size)], f.base, d.order); ok {
				vals[f.num] = v
			}
			pos += int(f.size)
		}
		if pos+d.dev > end {
			return Activity{}, ErrTruncated
		}
		pos += d.dev
		if compressed {
			if !haveTS {
				continue
			}
			off := uint32(h & 0x1F)
			ts := lastTS&^0x1F + off
			if off < lastTS&0x1F {
				ts += 0x20
			}
			lastTS = ts
			vals[fieldTimestamp] = value{u: uint64(ts), ok: true}
		} else if v, ok := vals[fieldTimestamp]; ok && v.ok {
			lastTS, haveTS = uint32(v.u), true
		}
		switch d.global {
		case msgFileID:
			if v := vals[0]; v.ok {
				fileType = int(v.u)
			}
			if v := vals[1]; v.ok {
				a.Manufacturer = int(v.u)
			}
			if v := vals[2]; v.ok {
				a.Product = int(v.u)
			}
		case msgSession:
			if v := vals[5]; !v.ok || v.u != sportRun {
				sessions += 2 // any non-running session disqualifies the file
				continue
			}
			sessions++
			if v := vals[2]; v.ok {
				a.Start = float64(v.u) + fitEpoch
			}
			if v := vals[6]; v.ok {
				s := int(v.u)
				a.SubSport = &s
			}
			if v := vals[7]; v.ok {
				a.Elapsed = float64(v.u) / 1000
			}
			if v := vals[8]; v.ok {
				a.Timer = float64(v.u) / 1000
			}
			if v := vals[9]; v.ok {
				x := float64(v.u) / 100
				a.Distance = &x
			}
		case msgRecord:
			t, ok := vals[fieldTimestamp]
			if !ok || !t.ok {
				continue
			}
			r := Record{At: float64(t.u) + fitEpoch}
			if v := vals[3]; v.ok {
				r.HR = ptr(float64(v.u))
			}
			if v := vals[73]; v.ok {
				r.Speed = ptr(float64(v.u) / 1000)
			} else if v := vals[6]; v.ok {
				r.Speed = ptr(float64(v.u) / 1000)
			}
			if la, lo := vals[0], vals[1]; la.ok && lo.ok {
				r.Lat, r.Lon = ptr(float64(la.i)*180/math.Exp2(31)), ptr(float64(lo.i)*180/math.Exp2(31))
			}
			if v := vals[78]; v.ok {
				r.Altitude = ptr(float64(v.u)/5 - 500)
			} else if v := vals[2]; v.ok {
				r.Altitude = ptr(float64(v.u)/5 - 500)
			}
			a.Records = append(a.Records, r)
		case msgEvent:
			t, ev, typ := vals[fieldTimestamp], vals[0], vals[1]
			if !t.ok || !ev.ok || ev.u != 0 || !typ.ok { // event 0 = timer
				continue
			}
			switch typ.u {
			case 0: // start
				a.Events = append(a.Events, TimerEvent{At: float64(t.u) + fitEpoch, Start: true})
			case 1, 4: // stop, stop_all
				a.Events = append(a.Events, TimerEvent{At: float64(t.u) + fitEpoch})
			}
		}
	}
	if fileType != fileTypeActivity || sessions != 1 || a.Start == 0 {
		return Activity{}, ErrNotActivity
	}
	return a, nil
}

// scalar decodes one single-value field of base type bt; arrays, strings
// and floats are not needed here and are skipped.
func scalar(raw []byte, bt byte, order binary.ByteOrder) (value, bool) {
	switch bt & 0x1F {
	case 0, 2, 10, 13: // enum, uint8, uint8z, byte
		if len(raw) != 1 {
			return value{}, false
		}
		u := uint64(raw[0])
		return value{u: u, i: int64(u), ok: !(bt&0x1F == 10 && u == 0 || bt&0x1F != 10 && u == 0xFF)}, true
	case 1: // sint8
		if len(raw) != 1 {
			return value{}, false
		}
		i := int64(int8(raw[0]))
		return value{u: uint64(i), i: i, ok: raw[0] != 0x7F}, true
	case 3: // sint16
		if len(raw) != 2 {
			return value{}, false
		}
		u := order.Uint16(raw)
		return value{u: uint64(u), i: int64(int16(u)), ok: u != 0x7FFF}, true
	case 4, 11: // uint16, uint16z
		if len(raw) != 2 {
			return value{}, false
		}
		u := order.Uint16(raw)
		return value{u: uint64(u), i: int64(u), ok: !(bt&0x1F == 11 && u == 0 || bt&0x1F == 4 && u == 0xFFFF)}, true
	case 5: // sint32
		if len(raw) != 4 {
			return value{}, false
		}
		u := order.Uint32(raw)
		return value{u: uint64(u), i: int64(int32(u)), ok: u != 0x7FFFFFFF}, true
	case 6, 12: // uint32, uint32z
		if len(raw) != 4 {
			return value{}, false
		}
		u := order.Uint32(raw)
		return value{u: uint64(u), i: int64(u), ok: !(bt&0x1F == 12 && u == 0 || bt&0x1F == 6 && u == 0xFFFFFFFF)}, true
	}
	return value{}, false
}

func ptr(v float64) *float64 { return &v }
