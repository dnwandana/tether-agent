//go:build race

package telegram

// raceSlowdown scales the time limits of the tests. The race detector makes the code much slower.
const raceSlowdown = 20
