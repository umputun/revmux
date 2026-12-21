// Package ui renders a live view of a review run in the terminal.
//
// It does no OS work: no subprocess, no file access, no network, and no writes to stdout. The
// pipeline runs headless and emits typed events; this package is one subscriber of them and the plain
// renderer in package main is the other. A review's model gets what it needs on ModelConfig; an
// attached one gets the roster, the events and the inputs as messages from package main.
package ui
