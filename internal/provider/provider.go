// Package provider queries traffic-aware travel times from routing APIs.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Request is one A->B query. Departure zero means "leave now" (live traffic).
type Request struct {
	Origin, Destination string // address or "lat,lon"
	Departure           time.Time
}

// Result is what we keep from a response. Raw is the provider's body, stored verbatim.
type Result struct {
	DurationS       int
	StaticDurationS int // without traffic; 0 if unknown
	DistanceM       int
	Polyline        string // Google encoded polyline (precision 5)
	Raw             []byte
	// Traffic lists the slowdowns on the route; TrafficKnown is set when the provider reports them
	// (TomTom), so an empty list means a clear road rather than no information.
	Traffic      []Slowdown
	TrafficKnown bool
}

// Slowdown is one stretch of the route where traffic is slower than free flow.
type Slowdown struct {
	Category string // JAM | ROAD_WORK | ROAD_CLOSURE | OTHER
	DelayS   int
	SpeedKmh int
	Polyline string // the stretch, encoded like Result.Polyline
}

type Provider interface {
	Name() string
	Route(ctx context.Context, r Request) (*Result, error)
}

var ErrNoRoute = errors.New("no route in response")

// maxBody caps responses we read (a long route with polyline is far below this).
const maxBody = 8 << 20

func do(client *http.Client, req *http.Request) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, redact(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		snippet := body
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(snippet)}
	}
	return body, nil
}

// HTTPError is a non-200 answer from a provider. Status 429 means the provider's
// per-second rate limit was hit and the call can be retried a moment later.
type HTTPError struct {
	Status int
	Body   string // first 300 bytes
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body) }

// RateLimited reports whether err is a provider's "too many requests" answer.
func RateLimited(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == http.StatusTooManyRequests
}

// redact drops the URL (which may carry an API key) from transport errors.
func redact(err error) error {
	var ue interface{ Unwrap() error }
	if errors.As(err, &ue) {
		if inner := ue.Unwrap(); inner != nil {
			return fmt.Errorf("request failed: %w", inner)
		}
	}
	return errors.New("request failed")
}
