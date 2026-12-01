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
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, snippet)
	}
	return body, nil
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
