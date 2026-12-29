package game

import (
	"encoding/binary"
	"math"
	"testing"

	"eldfari/levels"
	"eldfari/sim"
)

func TestClipsAreAudibleAndEndQuietly(t *testing.T) {
	for name, b := range makeClips() {
		if len(b) == 0 || len(b)%8 != 0 {
			t.Errorf("%s: %d bytes, want a whole number of stereo float samples", name, len(b))
			continue
		}
		peak := 0.0
		for i := 0; i < len(b); i += 4 {
			v := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i:])))
			if math.IsNaN(v) || math.Abs(v) > 1 {
				t.Fatalf("%s: sample %v out of range", name, v)
			}
			peak = math.Max(peak, math.Abs(v))
		}
		if peak < 0.5 {
			t.Errorf("%s: peak %.2f, too quiet", name, peak)
		}
		last := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[len(b)-8:])))
		if math.Abs(last) > 0.01 {
			t.Errorf("%s: ends at %.3f, would click", name, last)
		}
	}
}

func TestThrustLoopHasNoSeam(t *testing.T) {
	a := thrustLoop()
	jump := math.Abs(a[0] - a[len(a)-1])
	// Neighbouring samples of the rumble differ by much less than this.
	if jump > 0.05 {
		t.Errorf("loop jumps %.3f from its end to its start", jump)
	}
}

func newTestDuel(t *testing.T) *sim.Duel {
	ls, err := sim.LoadDir(levels.Duel, sim.ModeDuel)
	if err != nil {
		t.Fatal(err)
	}
	return sim.NewDuel(ls[0])
}

// Each bullet and blast must give exactly one sound, not one per frame.
func TestDuelEventsCountEachShotAndBlastOnce(t *testing.T) {
	d := newTestDuel(t)
	var shots, blasts int
	step := func(in sim.Input) {
		d.Step([2]sim.Input{in, {}})
		s, b, _ := duelEvents(d)
		shots, blasts = shots+s, blasts+b
	}
	for range 30 { // lift off: weapons only work in the air
		step(sim.Input{Thrust: true})
	}
	step(sim.Input{Fire: true})
	step(sim.Input{Bomb: true})
	for range 300 { // let the bullet run out and the bomb hit the ground
		step(sim.Input{})
	}
	if shots != 1 || blasts != 1 {
		t.Errorf("got %d shots and %d blasts, want 1 and 1", shots, blasts)
	}
}

func TestPowerUpTakenOnce(t *testing.T) {
	d := newTestDuel(t)
	p := &d.Players[0]
	for range 30 {
		d.Step([2]sim.Input{{Thrust: true}, {}})
	}
	d.PowerUp = &sim.PowerUp{X: p.Ship.X, Y: p.Ship.Y, Kind: sim.Shield, Life: sim.PowerUpLife}
	taken := 0
	for range 60 {
		d.Step([2]sim.Input{})
		if powerUpTaken(p) {
			taken++
		}
	}
	if taken != 1 {
		t.Errorf("power-up taken %d times, want 1", taken)
	}
}
