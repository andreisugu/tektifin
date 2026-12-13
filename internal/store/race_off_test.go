//go:build !race

package store

// raceEnabled reports that this test binary runs without the race detector, so
// the stress audit's latency ceilings apply as written.
const raceEnabled = false
