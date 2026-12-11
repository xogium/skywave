// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package observe

import "time"

// Names of the events that event webhooks receive.
const (
	EventSourceConnected = "source_connected"
	EventSourceEnded     = "source_ended"
	EventSourceDrift     = "source_drift"
	EventSourceUnpaced   = "source_unpaced"
	EventSourceSilent    = "source_silent"
	EventSourceAudible   = "source_silence_ended"
	EventFallbackStarted = "fallback_started"
	EventFallbackEnded   = "fallback_ended"
	EventReloadApplied   = "reload_applied"
	EventReloadRejected  = "reload_rejected"
	EventRelayFailed     = "relay_failed"
	EventRelayRecovered  = "relay_recovered"
)

// EventNames lists every event name, in the order the documentation
// describes them.
func EventNames() []string {
	return []string{
		EventSourceConnected, EventSourceEnded, EventSourceDrift, EventSourceUnpaced, EventSourceSilent, EventSourceAudible,
		EventFallbackStarted, EventFallbackEnded, EventReloadApplied, EventReloadRejected,
		EventRelayFailed, EventRelayRecovered,
	}
}

// Field is one named value of an event.
type Field struct {
	Name, Value string
}

// Event is something that happened that event webhooks are told about.
type Event struct {
	// Name is one of the Event constants.
	Name string
	// Time is when it happened.
	Time time.Time
	// Mount is the path of the mount it happened on, or empty.
	Mount string
	// Message says what happened in a sentence, as the log does.
	Message string
	// Fields holds the event's other values, in a fixed order.
	Fields []Field
}

// Emitter receives events. Emit must not block.
type Emitter interface {
	Emit(Event)
}

// NoEvents is an Emitter that drops every event.
type NoEvents struct{}

// Emit drops e.
func (NoEvents) Emit(Event) {}
