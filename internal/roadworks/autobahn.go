// Package roadworks pulls roadworks from the Autobahn GmbH open API (no key)
// and keeps the ones close to routes we have actually driven/queried.
package roadworks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
)

type Item struct {
	Identifier  string
	Road        string
	Title       string
	Subtitle    string
	Description string
	StartTS     string
	Point       geo.Point
	Raw         []byte
}

type Client struct {
	BaseURL string
	HTTP    *http.Client
}

func NewClient() *Client {
	return &Client{
		BaseURL: "https://verkehr.autobahn.de/o/autobahn",
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

// Roads lists every Autobahn the API knows (A1, A2, …). The sweep checks all of them against
// the routes, so nobody has to know which Autobahns their commute uses.
func (c *Client) Roads(ctx context.Context) ([]string, error) {
	body, err := c.get(ctx, c.BaseURL+"/")
	if err != nil {
		return nil, fmt.Errorf("autobahn road list: %w", err)
	}
	var resp struct {
		Roads []string `json:"roads"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("autobahn road list: decode: %w", err)
	}
	var out []string
	for _, r := range resp.Roads {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out, nil
}

func (c *Client) Fetch(ctx context.Context, road string) ([]Item, error) {
	body, err := c.get(ctx, fmt.Sprintf("%s/%s/services/roadworks", c.BaseURL, url.PathEscape(road)))
	if err != nil {
		return nil, fmt.Errorf("autobahn %s: %w", road, err)
	}
	return Parse(road, body)
}

func (c *Client) get(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// coord tolerates the API's habit of sending numbers as strings.
type coord float64

func (c *coord) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*c = coord(f)
	return nil
}

func Parse(road string, body []byte) ([]Item, error) {
	var resp struct {
		Roadworks []json.RawMessage `json:"roadworks"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("autobahn %s: decode: %w", road, err)
	}
	var out []Item
	for _, raw := range resp.Roadworks {
		var x struct {
			Identifier  string   `json:"identifier"`
			Title       string   `json:"title"`
			Subtitle    string   `json:"subtitle"`
			Description []string `json:"description"`
			StartTS     string   `json:"startTimestamp"`
			Coordinate  struct {
				Lat  coord `json:"lat"`
				Long coord `json:"long"`
			} `json:"coordinate"`
		}
		if err := json.Unmarshal(raw, &x); err != nil || x.Identifier == "" {
			continue // skip malformed entries rather than failing the whole road
		}
		out = append(out, Item{
			Identifier:  x.Identifier,
			Road:        road,
			Title:       strings.TrimSpace(x.Title),
			Subtitle:    strings.TrimSpace(x.Subtitle),
			Description: strings.TrimSpace(strings.Join(x.Description, "\n")),
			StartTS:     x.StartTS,
			Point:       geo.Point{Lat: float64(x.Coordinate.Lat), Lon: float64(x.Coordinate.Long)},
			Raw:         raw,
		})
	}
	return out, nil
}
