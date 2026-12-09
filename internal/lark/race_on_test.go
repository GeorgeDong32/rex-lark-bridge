//go:build race

package lark

// The race detector's shadow memory moves the resident high-water mark by more than any real leak here.
const raceDetectorOn = true
