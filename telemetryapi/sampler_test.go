package telemetryapi

import (
	"fmt"
	"math"
	"testing"

	"github.com/honeycombio/honeycomb-lambda-extension/extension"
	libhoney "github.com/honeycombio/libhoney-go"
	"github.com/honeycombio/libhoney-go/transmission"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testEvent(t *testing.T, fields map[string]interface{}, rate uint) *libhoney.Event {
	t.Helper()
	client, err := libhoney.NewClient(libhoney.ClientConfig{
		Transmission: &transmission.MockSender{},
		APIKey:       "blah",
		Dataset:      "test",
	})
	require.NoError(t, err)
	event := client.NewEvent()
	require.NoError(t, event.Add(fields))
	event.SampleRate = rate
	return event
}

func TestSamplerKeepsEverythingWhenUnset(t *testing.T) {
	for _, rate := range []int{-5, 0, 1} {
		s := newSampler(rate)
		for i := 0; i < 50; i++ {
			assert.True(t, s.keep(testEvent(t, map[string]interface{}{"n": i}, 1)), "rate %d", rate)
		}
	}
	var nilSampler *sampler
	assert.True(t, nilSampler.keep(testEvent(t, nil, 1)))
}

func TestSamplerScalesTheSampleRateOfKeptEvents(t *testing.T) {
	s := newSampler(10)
	s.pick = func(uint) uint { return 0 }

	plain := testEvent(t, map[string]interface{}{"a": 1}, 0)
	require.True(t, s.keep(plain))
	assert.EqualValues(t, 10, plain.SampleRate)

	// a function that already samples at 4 is now standing in for 40 events
	weighted := testEvent(t, map[string]interface{}{"a": 1}, 4)
	require.True(t, s.keep(weighted))
	assert.EqualValues(t, 40, weighted.SampleRate)
}

func TestSamplerDropsWhenTheDrawMissesTheKeptSlot(t *testing.T) {
	s := newSampler(10)
	for draw := uint(1); draw < 10; draw++ {
		s.pick = func(uint) uint { return draw }
		event := testEvent(t, map[string]interface{}{"a": 1}, 1)
		assert.False(t, s.keep(event), "draw %d", draw)
		assert.EqualValues(t, 1, event.SampleRate, "a dropped event is left alone")
	}
}

func TestSamplerRateDoesNotOverflow(t *testing.T) {
	s := newSampler(1000)
	s.pick = func(uint) uint { return 0 }
	event := testEvent(t, map[string]interface{}{"a": 1}, math.MaxUint32/2)
	require.True(t, s.keep(event))
	assert.EqualValues(t, math.MaxUint32, event.SampleRate)
}

func TestSamplerKeepsOrDropsAWholeTrace(t *testing.T) {
	s := newSampler(4)
	s.pick = func(uint) uint { t.Fatal("a traced event must not be decided at random"); return 0 }

	kept := 0
	const traces = 2000
	for i := 0; i < traces; i++ {
		traceID := fmt.Sprintf("%032x", i*7919+13)
		first := s.keep(testEvent(t, map[string]interface{}{traceIDField: traceID, "name": "root"}, 1))
		for span := 0; span < 5; span++ {
			got := s.keep(testEvent(t, map[string]interface{}{traceIDField: traceID, "name": fmt.Sprint(span)}, 1))
			require.Equal(t, first, got, "trace %s was split", traceID)
		}
		if first {
			kept++
		}
	}
	// one in four, give or take the spread of the hash
	assert.InDelta(t, traces/4, kept, traces/4*0.2)
}

func TestSamplerSendsRoughlyOneInRateOfUntracedEvents(t *testing.T) {
	s := newSampler(5)
	kept := 0
	const total = 20000
	for i := 0; i < total; i++ {
		if s.keep(testEvent(t, map[string]interface{}{"i": i}, 1)) {
			kept++
		}
	}
	assert.InDelta(t, total/5, kept, total/5*0.1)
}

func TestHandlerWithoutSampleRateSendsEveryEvent(t *testing.T) {
	events := postMessagesWithConfig(t, logMessages, extension.Config{})
	assert.Len(t, events, len(logMessages))
	for _, event := range events {
		assert.LessOrEqual(t, event.SampleRate, uint(1))
	}
}

func TestHandlerSamplesPlainMessages(t *testing.T) {
	messages := make([]LogMessage, 0, 600)
	for i := 0; i < 600; i++ {
		messages = append(messages, LogMessage{
			Time:   "2020-11-03T21:10:25.150Z",
			Type:   "function",
			Record: recString(fmt.Sprintf(`{"foo": "bar", "n": %d, "samplerate": 2}`, i)),
		})
	}
	events := postMessagesWithConfig(t, messages, extension.Config{SampleRate: 3})

	assert.Less(t, len(events), 400, "roughly a third should survive")
	assert.Greater(t, len(events), 100)
	for _, event := range events {
		assert.EqualValues(t, 6, event.SampleRate, "the function's own rate of 2 is multiplied by 3")
	}
}

func TestHandlerKeepsAWholeOTLPTrace(t *testing.T) {
	const span = `{"traceId":"%s","spanId":"%016x","name":"s%d","kind":2,"startTimeUnixNano":"1753000000000000000","endTimeUnixNano":"1753000000001000000"}`
	const envelope = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"my-func"}}]},"scopeSpans":[{"spans":[%s]}]}]}`

	config := otlpConfig
	config.SampleRate = 3

	var messages []LogMessage
	const traces = 300
	const spansPerTrace = 4
	for i := 0; i < traces; i++ {
		traceID := fmt.Sprintf("%032x", i*104729+7)
		spans := ""
		for s := 0; s < spansPerTrace; s++ {
			if s > 0 {
				spans += ","
			}
			spans += fmt.Sprintf(span, traceID, s+1, s)
		}
		messages = append(messages, LogMessage{
			Time:   "2025-07-20T08:26:40.000Z",
			Type:   "function",
			Record: recString(fmt.Sprintf(envelope, spans)),
		})
	}
	events := postMessagesWithConfig(t, messages, config)

	perTrace := map[interface{}]int{}
	for _, event := range events {
		perTrace[event.Data[traceIDField]]++
		assert.EqualValues(t, 3, event.SampleRate)
	}
	require.NotEmpty(t, perTrace)
	assert.Less(t, len(perTrace), traces)
	for traceID, n := range perTrace {
		assert.Equal(t, spansPerTrace, n, "trace %v kept only some of its spans", traceID)
	}
}
