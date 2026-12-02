package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// Place is one address search hit.
type Place struct {
	Label    string  `json:"label"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	Provider string  `json:"provider"`
}

// Coords formats the place the way routing requests and settings store it.
func (p Place) Coords() string {
	return strconv.FormatFloat(p.Lat, 'f', 6, 64) + "," + strconv.FormatFloat(p.Lon, 'f', 6, 64)
}

// Searcher finds addresses (and named places) for a free-text query.
type Searcher interface {
	Name() string
	Search(ctx context.Context, q string, limit int) ([]Place, error)
}

// Search uses the TomTom Search API (fuzzy search, typeahead mode): addresses, streets and POIs.
func (t *TomTom) Search(ctx context.Context, q string, limit int) ([]Place, error) {
	v := url.Values{}
	v.Set("key", t.Key)
	v.Set("typeahead", "true")
	v.Set("limit", strconv.Itoa(limit))
	u := fmt.Sprintf("%s/search/2/search/%s.json?%s", t.BaseURL, url.PathEscape(q), v.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	raw, err := do(t.Client, req)
	if err != nil {
		return nil, fmt.Errorf("tomtom search: %w", err)
	}
	return parseTomTomSearch(raw)
}

func parseTomTomSearch(raw []byte) ([]Place, error) {
	var resp struct {
		Results []struct {
			Poi *struct {
				Name string `json:"name"`
			} `json:"poi"`
			Address struct {
				FreeformAddress string `json:"freeformAddress"`
			} `json:"address"`
			Position struct {
				Lat float64 `json:"lat"`
				Lon float64 `json:"lon"`
			} `json:"position"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("tomtom search: decode: %w", err)
	}
	out := []Place{}
	for _, r := range resp.Results {
		label := r.Address.FreeformAddress
		if r.Poi != nil && r.Poi.Name != "" {
			label = r.Poi.Name + ", " + label
		}
		out = append(out, Place{Label: label, Lat: r.Position.Lat, Lon: r.Position.Lon, Provider: "tomtom"})
	}
	return out, nil
}

// Search uses the Google Geocoding API (must be enabled for the key, separately from the Routes API).
func (g *Google) Search(ctx context.Context, q string, limit int) ([]Place, error) {
	v := url.Values{}
	v.Set("address", q)
	v.Set("key", g.Key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.GeocodeURL+"?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	raw, err := do(g.Client, req)
	if err != nil {
		return nil, fmt.Errorf("google geocode: %w", err)
	}
	return parseGoogleGeocode(raw, limit)
}

func parseGoogleGeocode(raw []byte, limit int) ([]Place, error) {
	var resp struct {
		Status       string `json:"status"`
		ErrorMessage string `json:"error_message"`
		Results      []struct {
			FormattedAddress string `json:"formatted_address"`
			Geometry         struct {
				Location struct {
					Lat float64 `json:"lat"`
					Lng float64 `json:"lng"`
				} `json:"location"`
			} `json:"geometry"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("google geocode: decode: %w", err)
	}
	out := []Place{}
	switch resp.Status {
	case "OK", "ZERO_RESULTS":
	default:
		return nil, fmt.Errorf("google geocode: %s %s", resp.Status, resp.ErrorMessage)
	}
	for _, r := range resp.Results {
		if len(out) == limit {
			break
		}
		out = append(out, Place{Label: r.FormattedAddress, Lat: r.Geometry.Location.Lat, Lon: r.Geometry.Location.Lng, Provider: "google"})
	}
	return out, nil
}
