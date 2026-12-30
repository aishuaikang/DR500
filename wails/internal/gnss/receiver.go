// Package gnss decodes positions reported by the board's NMEA receiver.
package gnss

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

const freshness = 4 * time.Second

type Fix struct {
	Latitude  float64  `json:"latitude"`
	Longitude float64  `json:"longitude"`
	Altitude  *float64 `json:"altitudeM,omitempty"`
	HDOP      *float64 `json:"hdop,omitempty"`
	Quality   int      `json:"quality,omitempty"`
}

type Position struct {
	Status     string `json:"status"`
	Antenna    string `json:"antenna,omitempty"`
	Satellites *int   `json:"satellitesUsed,omitempty"`
	AgeMS      int64  `json:"ageMs"`
	Fix        *Fix   `json:"fix"`
}

// One serial reader serves every browser. Published fixes are immutable.
type Receiver struct {
	mu           sync.RWMutex
	connected    bool
	lastReport   time.Time
	lastPosition time.Time
	lastGGA      time.Time
	lastAntenna  time.Time
	fix          *Fix
	satellites   *int
	antenna      string
}

func (r *Receiver) connect(online bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connected = online
	r.lastReport = time.Time{}
	r.lastGGA = time.Time{}
	r.fix, r.satellites, r.antenna = nil, nil, ""
}

func (r *Receiver) Position(now time.Time) Position {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p := Position{Status: "disconnected"}
	if !r.connected {
		return p
	}
	if r.lastReport.IsZero() || now.Sub(r.lastReport) > freshness {
		p.Status = "no_data"
		return p
	}
	p.Status, p.AgeMS = "searching", max(0, now.Sub(r.lastReport).Milliseconds())
	if now.Sub(r.lastGGA) <= freshness {
		p.Satellites = r.satellites
	}
	if now.Sub(r.lastAntenna) <= 10*time.Second {
		p.Antenna = r.antenna
	}
	if r.fix != nil && now.Sub(r.lastPosition) <= freshness {
		p.Status, p.Fix = "fixed", r.fix
		p.AgeMS = max(0, now.Sub(r.lastPosition).Milliseconds())
	}
	return p
}

func sentence(line string) []string {
	// The first read can start partway through a sentence.
	start := strings.LastIndexByte(line, '$')
	if start < 0 {
		return nil
	}
	body, checksum, ok := strings.Cut(line[start+1:], "*")
	if !ok || len(checksum) != 2 {
		return nil
	}
	want, err := strconv.ParseUint(checksum, 16, 8)
	var sum byte
	for i := 0; i < len(body); i++ {
		sum ^= body[i]
	}
	if err != nil || byte(want) != sum {
		return nil
	}
	fields := strings.Split(body, ",")
	if len(fields[0]) != 5 {
		return nil
	}
	return fields
}

func coordinate(raw, hemisphere string, degrees int) (float64, bool) {
	whole, fraction, decimal := strings.Cut(raw, ".")
	if len(whole) != degrees+2 || decimal && fraction == "" {
		return 0, false
	}
	for _, c := range whole + fraction {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	deg, _ := strconv.Atoi(whole[:degrees])
	minutes, err := strconv.ParseFloat(raw[degrees:], 64)
	if err != nil || minutes >= 60 {
		return 0, false
	}
	value := float64(deg) + minutes/60
	if degrees == 2 {
		if value > 90 || (hemisphere != "N" && hemisphere != "S") {
			return 0, false
		}
	} else if value > 180 || (hemisphere != "E" && hemisphere != "W") {
		return 0, false
	}
	if hemisphere == "S" || hemisphere == "W" {
		value = -value
	}
	return value, true
}

func coordinates(fields []string) *Fix {
	lat, okLat := coordinate(fields[0], fields[1], 2)
	lon, okLon := coordinate(fields[2], fields[3], 3)
	if !okLat || !okLon {
		return nil
	}
	return &Fix{Latitude: lat, Longitude: lon}
}

func number(s string) *float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func (r *Receiver) ingest(line string, now time.Time) {
	f := sentence(line)
	if f == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch f[0][2:] {
	case "TXT":
		if len(f) < 5 {
			return
		}
		switch f[4] {
		case "ANTENNA OPEN", "ANTENNA SHORT", "ANTENNA OK":
			r.antenna, r.lastAntenna = f[4], now
		default:
			return
		}
	case "GGA":
		if len(f) < 11 {
			return
		}
		r.lastGGA, r.lastPosition, r.satellites, r.fix = now, now, nil, nil
		if n, err := strconv.Atoi(f[7]); err == nil && n >= 0 && n <= 99 {
			r.satellites = &n
		}
		// Exclude no-fix, dead-reckoning, manual and simulation reports.
		quality, _ := strconv.Atoi(f[6])
		if quality >= 1 && quality <= 5 {
			if fix := coordinates(f[2:6]); fix != nil {
				fix.Quality, fix.HDOP = quality, number(f[8])
				if f[10] == "M" {
					fix.Altitude = number(f[9])
				}
				r.fix = fix
			}
		}
	case "RMC":
		if len(f) < 7 {
			return
		}
		// Prefer fresh GGA for its quality and altitude. A void RMC always
		// invalidates the point, even when TXT continues to arrive.
		valid := f[2] == "A" && (len(f) <= 12 || f[12] == "" || len(f[12]) == 1 && strings.Contains("ADFRP", f[12]))
		if !valid {
			r.fix = nil
		} else if now.Sub(r.lastGGA) > freshness {
			r.fix, r.lastPosition = coordinates(f[3:7]), now
		}
	default:
		return
	}
	r.lastReport = now
}
