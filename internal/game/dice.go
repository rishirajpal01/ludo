package game

import (
	crand "crypto/rand"
	"math/rand/v2"
)

// SeededDice is a per-room ChaCha8 stream seeded from crypto/rand.
// Unpredictable to players (the seed is secret), reproducible for audits
// (store Seed with the match result and replay).
type SeededDice struct {
	r    *rand.Rand
	Seed [32]byte
}

func NewSeededDice() (*SeededDice, error) {
	var seed [32]byte
	if _, err := crand.Read(seed[:]); err != nil {
		return nil, err
	}
	return &SeededDice{r: rand.New(rand.NewChaCha8(seed)), Seed: seed}, nil
}

// Roll returns 1..6 without modulo bias (IntN does rejection sampling).
func (d *SeededDice) Roll() int { return d.r.IntN(6) + 1 }

// FixedDice replays a scripted sequence. For tests and replays.
type FixedDice struct {
	Seq []int
	i   int
}

func (d *FixedDice) Roll() int {
	v := d.Seq[d.i%len(d.Seq)]
	d.i++
	return v
}
