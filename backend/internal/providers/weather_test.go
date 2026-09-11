package providers

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestWeatherIcon(t *testing.T) {
	tests := []struct {
		code int
		want string
	}{
		{0, "☀️"},
		{1, "🌤️"},
		{2, "🌤️"},
		{3, "☁️"},
		{45, "🌫️"},
		{48, "🌫️"},
		{51, "🌧️"},
		{61, "🌧️"},
		{71, "❄️"},
		{77, "❄️"},
		{80, "🌦️"},
		{82, "🌦️"},
		{85, "🌨️"},
		{86, "🌨️"},
		{95, "⛈️"},
		{99, "⛈️"},
		{999, "🌡️"}, // unknown code
	}
	for _, tt := range tests {
		got := weatherIcon(tt.code)
		if got != tt.want {
			t.Errorf("weatherIcon(%d) = %q, want %q", tt.code, got, tt.want)
		}
	}
}

func TestWeatherDescription_KnownCodes(t *testing.T) {
	known := map[int]string{
		0: "Klarer Himmel", 1: "Überwiegend klar", 3: "Bedeckt",
		45: "Neblig", 63: "Regen", 95: "Gewitter",
	}
	for code, want := range known {
		got := weatherDescription(code)
		if got != want {
			t.Errorf("weatherDescription(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestWeatherDescription_UnknownCode(t *testing.T) {
	got := weatherDescription(999)
	if got != "Unbekannt" {
		t.Errorf("weatherDescription(999) = %q, want %q", got, "Unbekannt")
	}
}

func TestFormatTime(t *testing.T) {
	tests := []struct{ input, want string }{
		{"2024-01-15T07:30", "07:30"},
		{"2024-07-21T20:45", "20:45"},
		{"2024-01-15T07:30:00", "07:30"},
		{"short", "short"}, // too short, returned as-is
		{"", ""},
	}
	for _, tt := range tests {
		got := formatTime(tt.input)
		if got != tt.want {
			t.Errorf("formatTime(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

const weatherFixture = `{
 "current":{"temperature_2m":18.5,"relative_humidity_2m":72,"weather_code":3,"visibility":12000,"uv_index":2.5},
 "daily":{"time":["2026-09-11"],"weather_code":[3],"temperature_2m_max":[21],"temperature_2m_min":[12],"precipitation_probability_max":[30],"sunrise":["2026-09-11T06:30"]}
}`

type weatherTransport func(*http.Request) (*http.Response, error)

func (f weatherTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Keep provider tests offline and reset the shared client/cache between cases.
func mockWeather(t *testing.T, geoStatus int, geoBody string, forecastStatus int, forecastBody string, check func(*http.Request)) *int {
	t.Helper()
	oldClient := httpClient
	cache.Lock()
	oldEntries := cache.entries
	cache.entries = make(map[string]cacheEntry)
	cache.Unlock()
	calls := 0
	httpClient = &http.Client{Transport: weatherTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		status, body := forecastStatus, forecastBody
		switch r.URL.Host {
		case "geocoding-api.open-meteo.com":
			status, body = geoStatus, geoBody
		case "api.open-meteo.com":
			if check != nil {
				check(r)
			}
		default:
			return nil, fmt.Errorf("unexpected host: %s", r.URL.Host)
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	t.Cleanup(func() {
		httpClient = oldClient
		cache.Lock()
		cache.entries = oldEntries
		cache.Unlock()
	})
	return &calls
}

const geoFixture = `{"results":[{"name":"Berlin","country":"Deutschland","latitude":52.52,"longitude":13.41}]}`

func TestFetchWeather_SuccessAndCache(t *testing.T) {
	calls := mockWeather(t, 200, geoFixture, 200, weatherFixture, func(r *http.Request) {
		q := r.URL.Query()
		if q.Get("latitude") != "52.520000" || q.Get("temperature_unit") != "fahrenheit" || q.Get("forecast_days") != "7" {
			t.Errorf("unexpected forecast query: %s", r.URL.RawQuery)
		}
	})
	data, err := FetchWeather(" Berlin ", "fahrenheit", 7)
	if err != nil {
		t.Fatal(err)
	}
	if data.City != "Berlin" || data.Temperature != 18.5 || data.Visibility != 12 || data.UVIndex != 2.5 || data.Description != "Bedeckt" || data.Units != "fahrenheit" {
		t.Fatalf("unexpected current weather: %+v", data)
	}
	if len(data.Forecast) != 1 || data.Forecast[0].TempMax != 21 || data.Forecast[0].Sunrise != "06:30" {
		t.Fatalf("unexpected forecast: %+v", data.Forecast)
	}
	cached, err := FetchWeather("Berlin", "fahrenheit", 7)
	if err != nil || cached != data || *calls != 2 {
		t.Fatalf("cache miss: calls=%d, err=%v", *calls, err)
	}
}

func TestFetchWeather_ForecastDaysClamped(t *testing.T) {
	for _, tt := range []struct{ days, want int }{{-1, 7}, {0, 7}, {1, 1}, {16, 16}, {99, 16}} {
		t.Run(fmt.Sprint(tt.days), func(t *testing.T) {
			mockWeather(t, 200, geoFixture, 200, weatherFixture, func(r *http.Request) {
				if got := r.URL.Query().Get("forecast_days"); got != fmt.Sprint(tt.want) {
					t.Errorf("days=%s, want %d", got, tt.want)
				}
			})
			if _, err := FetchWeather("Berlin", "celsius", tt.days); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFetchWeather_UpstreamFailures(t *testing.T) {
	for _, tt := range []struct {
		name                     string
		geoStatus, weatherStatus int
		geo, weather, want       string
	}{
		{"geocoding rate limit", 429, 200, `{"error":true,"reason":"Daily API request limit exceeded"}`, weatherFixture, "geocoding: Open-Meteo HTTP 429: Daily API request limit exceeded"},
		{"geocoding invalid JSON", 200, 200, `not json`, weatherFixture, "geocoding: parse Open-Meteo response"},
		{"unknown city", 200, 200, `{"results":[]}`, weatherFixture, "city not found"},
		{"weather rate limit", 200, 429, geoFixture, `{"error":true,"reason":"Too many requests"}`, "weather fetch: Open-Meteo HTTP 429: Too many requests"},
		{"weather unavailable", 200, 503, geoFixture, `<html>Unavailable</html>`, "weather fetch: Open-Meteo HTTP 503"},
		{"API error with status OK", 200, 200, geoFixture, `{"error":true,"reason":"Invalid parameter"}`, "Invalid parameter"},
		{"invalid weather JSON", 200, 200, geoFixture, `not json`, "parse Open-Meteo response"},
		{"missing current", 200, 200, geoFixture, `{}`, "no current weather"},
		{"missing forecast", 200, 200, geoFixture, `{"current":{}}`, "incomplete forecast"},
		{"truncated forecast", 200, 200, geoFixture, strings.Replace(weatherFixture, `"weather_code":[3]`, `"weather_code":[]`, 1), "incomplete forecast"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := mockWeather(t, tt.geoStatus, tt.geo, tt.weatherStatus, tt.weather, nil)
			for attempt := 0; attempt < 2; attempt++ {
				data, err := FetchWeather("Berlin", "celsius", 7)
				if err == nil || !strings.Contains(err.Error(), tt.want) || data != nil {
					t.Fatalf("data=%+v, err=%v; want %q", data, err, tt.want)
				}
			}
			if *calls < 2 {
				t.Fatal("failure was cached")
			}
			cache.Lock()
			entries := len(cache.entries)
			cache.Unlock()
			if entries != 0 {
				t.Fatal("failure polluted weather cache")
			}
		})
	}
}
