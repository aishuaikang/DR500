package gnss

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func nmea(body string) string {
	var checksum byte
	for i := 0; i < len(body); i++ {
		checksum ^= body[i]
	}
	return fmt.Sprintf("$%s*%02X", body, checksum)
}

func TestBoardReports(t *testing.T) {
	r := new(Receiver)
	now := time.Now()
	if p := r.Position(now); p.Status != "disconnected" {
		t.Fatal(p)
	}
	r.connect(true)
	if p := r.Position(now); p.Status != "no_data" {
		t.Fatal(p)
	}
	// Captured at 115200 baud with the antenna reporting open circuit.
	r.ingest("$GNRMC,,V,,,,,,,,,,N,V*37", now)
	r.ingest("$GNGGA,,,,,,0,00,25.5,,,,,,*64", now)
	r.ingest("$GPTXT,01,01,01,ANTENNA OPEN*25", now)
	p := r.Position(now)
	if p.Fix != nil || p.Status != "searching" || p.Antenna != "ANTENNA OPEN" || p.Satellites == nil || *p.Satellites != 0 {
		t.Fatal(p)
	}
	now = now.Add(time.Second)
	r.ingest(nmea("GPTXT,01,01,01,ANTENNA OK"), now)
	r.ingest("partial$GPGGA,123519,4807.038,N,01131.000,E,1,08,0.9,545.4,M,46.9,M,,*47", now)
	p = r.Position(now.Add(100 * time.Millisecond))
	if p.Fix == nil || p.Status != "fixed" || p.AgeMS != 100 || p.Antenna != "ANTENNA OK" || *p.Satellites != 8 ||
		math.Abs(p.Fix.Latitude-48.1173) > 1e-6 || math.Abs(p.Fix.Longitude-11.51666667) > 1e-6 || *p.Fix.Altitude != 545.4 || *p.Fix.HDOP != 0.9 {
		t.Fatal(p, p.Fix)
	}
	r.ingest("$GNGGA,,,,,,0,00,25.5,,,,,,*00", now)
	if r.Position(now).Fix == nil {
		t.Fatal("bad checksum erased a valid fix")
	}
	later := now.Add(5 * time.Second)
	if p := r.Position(later); p.Fix != nil || p.Status != "no_data" {
		t.Fatal(p)
	}
	r.ingest("$GPTXT,01,01,01,ANTENNA OPEN*25", later)
	if p := r.Position(later); p.Fix != nil || p.Satellites != nil {
		t.Fatal("TXT refreshed stale fix", p)
	}
	r.ingest(nmea("GNRMC,013031,A,3351.000,S,15112.000,W,0,0,211226,,,A,V"), later)
	if f := r.Position(later).Fix; f == nil || f.Latitude != -33.85 || f.Longitude != -151.2 || f.Altitude != nil {
		t.Fatal(f)
	}
	r.ingest("$GNRMC,,V,,,,,,,,,,N,V*37", later)
	if r.Position(later).Fix != nil {
		t.Fatal("void RMC did not remove fix")
	}
	r.connect(false)
	r.connect(true)
	if p := r.Position(later); p.Status != "no_data" || p.Fix != nil || p.Antenna != "" {
		t.Fatal(p)
	}
}

func TestInvalidPosition(t *testing.T) {
	for _, body := range []string{
		"GNGGA,123519,4807.038,N,01131.000,E,0,08,0.9,545.4,M,46.9,M,,",
		"GNGGA,123519,4807.038,N,01131.000,E,8,08,0.9,545.4,M,46.9,M,,",
		"GNGGA,123519,4860.038,N,01131.000,E,1,08,0.9,545.4,M,46.9,M,,",
		"GNGGA,123519,9000.038,N,01131.000,E,1,08,0.9,545.4,M,46.9,M,,",
		"GNRMC,123519,A,4807.038,N,18131.000,E,,,,,,A",
		"GNRMC,123519,A,4807.038,N,01131.000,E,,,,,,S",
		"GNRMC,123519,A,4807.038,W,01131.000,E,,,,,,A",
		"GPRMC,123519,A,,N,01131.000,E,,,,,,A",
	} {
		r := new(Receiver)
		r.connect(true)
		now := time.Now()
		r.ingest(nmea(body), now)
		if p := r.Position(now); p.Fix != nil {
			t.Errorf("accepted %q: %+v", body, p.Fix)
		}
	}
}
