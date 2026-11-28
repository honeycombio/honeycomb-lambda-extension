package telemetryapi

import (
	"hash/fnv"
	"math"
	"math/rand/v2"

	libhoney "github.com/honeycombio/libhoney-go"
)

// traceIDField is the field both Honeycomb's beelines and husky's OTLP
// translation use to carry the trace an event belongs to.
const traceIDField = "trace.trace_id"

// sampler thins the events the extension sends so a busy function can cut its
// event volume without running a collector or Refinery beside it.
//
// It keeps one event in every rate. A kept event has its sample rate multiplied
// by rate, on top of any rate the function already put on it, so Honeycomb
// still counts the events that were dropped.
type sampler struct {
	rate uint
	// pick returns a number in [0, n). It is a field so tests can steer it.
	pick func(n uint) uint
}

// newSampler returns a sampler keeping one event in rate. A rate below 2 keeps
// everything, which is what leaving sampling unset means.
func newSampler(rate int) *sampler {
	if rate < 1 {
		rate = 1
	}
	return &sampler{
		rate: uint(rate),
		pick: func(n uint) uint { return uint(rand.UintN(uint(n))) },
	}
}

// keep decides whether event is sent and, when it is, scales its sample rate to
// account for the events that were dropped with it.
//
// Events that belong to a trace are decided by a hash of the trace ID, so every
// span of a trace gets the same answer and a kept trace is whole. The hash is
// the same wherever it runs, which also keeps a trace whole across the
// concurrent function instances that each run their own copy of the extension.
// Everything else, platform messages and plain log lines, is decided at random.
func (s *sampler) keep(event *libhoney.Event) bool {
	if s == nil || s.rate <= 1 {
		return true
	}
	var draw uint
	if traceID, ok := event.Fields()[traceIDField].(string); ok && traceID != "" {
		h := fnv.New32a()
		h.Write([]byte(traceID))
		draw = uint(h.Sum32()) % s.rate
	} else {
		draw = s.pick(s.rate)
	}
	if draw != 0 {
		return false
	}

	existing := event.SampleRate
	if existing < 1 {
		existing = 1
	}
	if existing > math.MaxUint32/s.rate {
		event.SampleRate = math.MaxUint32
	} else {
		event.SampleRate = existing * s.rate
	}
	return true
}
