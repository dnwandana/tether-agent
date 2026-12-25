//go:build !race

package telegram

// raceSlowdown is 1 in a build with no race detector, so the time limits stay as they are.
const raceSlowdown = 1
