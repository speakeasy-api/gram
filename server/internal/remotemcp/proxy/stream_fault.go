package proxy

import "errors"

// StreamEnding is what a POST stream the server answered with a 2xx carried when it ended.
type StreamEnding struct {
	// Owed reports that the request is owed a reply that is judged.
	Owed bool

	// Relayed reports that the reply reached the app.
	Relayed bool

	// Resumable reports that the server sent event ids, so the app may resume the stream.
	Resumable bool

	// SlowApp reports that writes to the app filled part of the idle window.
	SlowApp bool
	// Err is the relay's error, nil for a clean end.
	Err error
}

// StreamEndFault is the failure a stream ending for reason records, nil for none.
func StreamEndFault(reason StreamEndReason, end StreamEnding) error {
	if !end.Owed || end.Relayed {
		return nil
	}
	switch reason {
	case StreamEndUpstreamClosed:
		// A stream with event ids may close for the app to resume it.
		if end.Resumable {
			return nil
		}
		return ErrUpstreamStreamClosed
	case StreamEndIdleTimeout:
		// The idle timer also runs while a slow app holds up a write.
		if _, app := errors.AsType[*appWriteError](end.Err); app || end.SlowApp {
			return nil
		}
		return ErrUpstreamStreamIdle
	case StreamEndError:
		return answerFault(end.Err)
	case StreamEndRequestCanceled, StreamEndShutdown, StreamEndShutdownInterrupted, StreamEndMaxAge:
		return nil
	}
	return nil
}
