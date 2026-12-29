package game

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand/v2"

	"github.com/hajimehoshi/ebiten/v2/audio"

	"eldfari/sim"
)

// Sound effects, synthesized at start-up: there are no sound files. Like
// fx.go this is cosmetic only and never affects sim. Events are found by
// comparing the game state with the previous frame (see soundEvents).

const sampleRate = 44100

// Volumes, 0..1.
const (
	volThrust = 0.30
	volEffect = 0.55
	volQuiet  = 0.20 // refuel ticks and menu clicks
)

type sounds struct {
	ctx       *audio.Context
	thrust    *audio.Player // loops; its volume follows the ships' thrust
	thrustVol float64
	clips     map[string][]byte // 32-bit float stereo PCM
	muted     bool
}

func newSounds() *sounds {
	ctx := audio.NewContext(sampleRate)
	engine := pcm(thrustLoop(), 1)
	loop := audio.NewInfiniteLoopF32(bytes.NewReader(engine), int64(len(engine)))
	thrust, err := ctx.NewPlayerF32(loop)
	if err != nil {
		panic(err) // only fails for a bad reader, which would be a bug here
	}
	return &sounds{ctx: ctx, thrust: thrust, clips: makeClips()}
}

// play starts a one-shot clip. Every call gets its own player, so clips can
// overlap.
func (s *sounds) play(name string, vol float64) {
	if s.muted {
		return
	}
	p := s.ctx.NewPlayerF32FromBytes(s.clips[name])
	p.SetVolume(vol)
	p.Play()
}

// setThrust fades the engine loop towards on or off.
func (s *sounds) setThrust(on bool) {
	target := 0.0
	if on && !s.muted {
		target = volThrust
	}
	s.thrustVol += (target - s.thrustVol) * 0.3
	if s.thrustVol < 0.005 {
		s.thrustVol = 0
		s.thrust.Pause()
		return
	}
	s.thrust.SetVolume(s.thrustVol)
	if !s.thrust.IsPlaying() {
		s.thrust.Play()
	}
}

// soundState is what soundEvents compares between frames, per ship.
type soundState struct {
	state    sim.State
	crystals int
	hooked   bool
	won      bool
}

func snapshot(w *sim.World, crystals int) soundState {
	return soundState{w.Ship.State, crystals, w.Cargo.Attached, w.Won}
}

// shipSounds plays the sounds for one ship's changes since the last frame.
func (g *Game) shipSounds(prev *soundState, now soundState, refuelling bool) {
	switch {
	case now.state == sim.Crashed && prev.state != sim.Crashed:
		g.snd.play("crash", volEffect)
	case now.state == sim.Landed && prev.state == sim.Flying:
		g.snd.play("land", volEffect)
	}
	if now.crystals > prev.crystals {
		g.snd.play("crystal", volEffect)
	}
	if now.hooked && !prev.hooked {
		g.snd.play("hook", volEffect)
	}
	if now.won && !prev.won {
		g.snd.play("win", volEffect)
	}
	if refuelling && g.tick%12 == 0 {
		g.snd.play("refuel", volQuiet)
	}
	*prev = now
}

// updateSound runs once per Update, after the game has stepped.
func (g *Game) updateSound() {
	if g.inMenu {
		g.snd.setThrust(false)
		mode, level := g.menu.selected()
		if now := [2]int{int(mode), level}; now != g.sndMenu {
			g.snd.play("click", volQuiet)
			g.sndMenu = now
		}
		return
	}
	if g.entry != nil {
		g.snd.setThrust(false)
		return
	}
	ps := g.players()
	if ps == nil {
		g.snd.setThrust(g.world.Ship.Thrusting)
		g.shipSounds(&g.sndPrev[0], snapshot(g.world, g.world.NGot), g.world.Ship.Refuelling)
		return
	}
	thrust := false
	for i := range ps {
		p := &ps[i]
		thrust = thrust || p.Ship.Thrusting
		g.shipSounds(&g.sndPrev[i], g.playerSnapshot(p), p.Ship.Refuelling)
		if powerUpTaken(p) {
			g.snd.play("powerup", volEffect)
		}
	}
	g.snd.setThrust(thrust)
	if g.duel != nil {
		shots, blasts, hits := duelEvents(g.duel)
		for range shots {
			g.snd.play("shot", volEffect*0.6)
		}
		for range blasts {
			g.snd.play("bomb", volEffect)
		}
		for range hits {
			g.snd.play("hit", volEffect)
		}
	}
}

// powerUpTaken reports whether p took a power-up in the last step. sim sets
// it to PowerUpTime after counting down, so it is exactly that then.
func powerUpTaken(p *sim.Player) bool {
	fresh := sim.PowerUpTime - sim.Dt/2
	return p.ShieldLeft > fresh || p.OneShotLeft > fresh
}

// duelEvents counts the bullets, blasts and hits that are new since the last
// step, from their age. Duel.Step makes bullets and hits before it ages them
// (first seen one Dt old) and blasts after (first seen at age 0).
func duelEvents(d *sim.Duel) (shots, blasts, hits int) {
	for _, b := range d.Bullets {
		if b.Life > sim.BulletLife-1.5*sim.Dt {
			shots++
		}
	}
	for _, b := range d.Blasts {
		if b.Age < sim.Dt/2 {
			blasts++
		}
	}
	for _, h := range d.Hits {
		if h.Age < 1.5*sim.Dt {
			hits++
		}
	}
	return shots, blasts, hits
}

// resetSoundState makes the next frame's comparison start from the current
// state, so a restart or a new level makes no sounds of its own.
func (g *Game) resetSoundState() {
	if ps := g.players(); ps != nil {
		for i := range ps {
			g.sndPrev[i] = g.playerSnapshot(&ps[i])
		}
		return
	}
	g.sndPrev[0] = snapshot(g.world, g.world.NGot)
}

// playerSnapshot is snapshot for a duel or race player. Race crystals are
// shared, so there the score counts the crystals a player took.
func (g *Game) playerSnapshot(p *sim.Player) soundState {
	if g.race != nil {
		return snapshot(p.World, p.Score)
	}
	return snapshot(p.World, p.NGot)
}

// --- Synthesis. Everything below works on mono float64 samples in -1..1.

func seconds(d float64) int { return int(d * sampleRate) }

// tone is a sine whose frequency glides from f0 to f1, with a short attack
// and an exponential decay (decay = seconds to fall to about 1/e).
func tone(f0, f1, dur, decay float64) []float64 {
	n := seconds(dur)
	out := make([]float64, n)
	phase := 0.0
	for i := range out {
		t := float64(i) / float64(n)
		f := f0 + (f1-f0)*t
		phase += 2 * math.Pi * f / sampleRate
		out[i] = math.Sin(phase) * envelope(i, n, decay)
	}
	return out
}

// noise is white noise through a one-pole low-pass filter (cut 0..1: lower
// is darker), with the same envelope as tone.
func noise(dur, decay, cut float64, rng *rand.Rand) []float64 {
	n := seconds(dur)
	out := make([]float64, n)
	y := 0.0
	for i := range out {
		y += cut * (rng.Float64()*2 - 1 - y)
		out[i] = y * envelope(i, n, decay)
	}
	return normalize(out, 0.9)
}

// envelope: 5 ms attack, exponential decay, and a 10 ms fade at the end so
// no clip ends with a click.
func envelope(i, n int, decay float64) float64 {
	t := float64(i) / sampleRate
	e := math.Exp(-t / decay)
	if a := seconds(0.005); i < a {
		e *= float64(i) / float64(a)
	}
	if f := seconds(0.01); n-i < f {
		e *= float64(n-i) / float64(f)
	}
	return e
}

// mix adds b into a, starting b at the given time.
func mix(a, b []float64, at float64) []float64 {
	start := seconds(at)
	if need := start + len(b); need > len(a) {
		a = append(a, make([]float64, need-len(a))...)
	}
	for i, v := range b {
		a[start+i] += v
	}
	return a
}

func scaled(a []float64, k float64) []float64 {
	for i := range a {
		a[i] *= k
	}
	return a
}

// normalize scales a so its loudest sample is peak.
func normalize(a []float64, peak float64) []float64 {
	m := 0.0
	for _, v := range a {
		m = math.Max(m, math.Abs(v))
	}
	if m == 0 {
		return a
	}
	return scaled(a, peak/m)
}

// thrustLoop is a dark rumble of noise. Its ends are faded into each other
// so the loop has no seam.
func thrustLoop() []float64 {
	rng := rand.New(rand.NewPCG(1, 2))
	n := seconds(1)
	fade := seconds(0.1)
	raw := make([]float64, n+fade)
	y, z := 0.0, 0.0
	for i := range raw {
		y += 0.06 * (rng.Float64()*2 - 1 - y)
		z += 0.3 * (y - z) // a second pole: less hiss
		raw[i] = z
	}
	out := raw[:n]
	for i := 0; i < fade; i++ {
		k := float64(i) / float64(fade)
		out[i] = out[i]*k + raw[n+i]*(1-k)
	}
	return normalize(out, 0.8)
}

func makeClips() map[string][]byte {
	rng := rand.New(rand.NewPCG(3, 4))
	clips := map[string][]float64{
		"crash":   mix(noise(1.0, 0.25, 0.08, rng), scaled(tone(90, 30, 0.5, 0.15), 0.8), 0),
		"bomb":    mix(noise(0.7, 0.15, 0.12, rng), scaled(tone(120, 40, 0.3, 0.1), 0.7), 0),
		"land":    mix(scaled(tone(110, 60, 0.18, 0.05), 0.9), scaled(noise(0.06, 0.02, 0.3, rng), 0.3), 0),
		"shot":    scaled(tone(1400, 400, 0.09, 0.04), 0.6),
		"hit":     mix(noise(0.12, 0.03, 0.5, rng), scaled(tone(300, 150, 0.1, 0.04), 0.5), 0),
		"hook":    mix(scaled(tone(500, 500, 0.06, 0.02), 0.6), scaled(tone(750, 750, 0.08, 0.03), 0.6), 0.05),
		"refuel":  scaled(tone(1000, 1000, 0.04, 0.012), 0.6),
		"click":   scaled(tone(800, 800, 0.03, 0.008), 0.6),
		"powerup": scaled(tone(400, 1300, 0.35, 0.2), 0.7),
	}
	// Crystal: two bell notes, a fifth apart (E6, B6).
	bell := func(f float64) []float64 {
		return mix(tone(f, f, 0.4, 0.12), scaled(tone(f*2, f*2, 0.4, 0.06), 0.3), 0)
	}
	clips["crystal"] = scaled(mix(bell(1318.5), bell(1975.5), 0.07), 0.5)
	// Win: a rising arpeggio, C5 E5 G5 C6.
	var win []float64
	for i, f := range []float64{523.3, 659.3, 784.0, 1046.5} {
		win = mix(win, scaled(bell(f), 0.6), 0.11*float64(i))
	}
	clips["win"] = win
	out := make(map[string][]byte, len(clips))
	for name, c := range clips {
		out[name] = pcm(normalize(c, 0.9), 1)
	}
	return out
}

// pcm turns mono samples into Ebitengine's format: 32-bit float, little
// endian, stereo (each sample twice).
func pcm(a []float64, gain float64) []byte {
	b := make([]byte, len(a)*8)
	for i, v := range a {
		bits := math.Float32bits(float32(math.Max(-1, math.Min(1, v*gain))))
		binary.LittleEndian.PutUint32(b[i*8:], bits)
		binary.LittleEndian.PutUint32(b[i*8+4:], bits)
	}
	return b
}
