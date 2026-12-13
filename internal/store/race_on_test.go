//go:build race

package store

// raceEnabled reports that this test binary runs under the race detector, which
// inflates CPU-bound query time by an order of magnitude. The stress audit keeps
// its result assertions exact and widens only the latency ceiling.
const raceEnabled = true
