package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestWeatherToolPaginationAndPairing(t *testing.T) {
	start := time.Date(2025, 2, 8, 21, 30, 0, 0, time.FixedZone("KST", 9*3600))
	end := start.Add(60 * time.Hour)
	cut := start.Truncate(time.Hour).Add(48 * time.Hour)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/weather" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		q := r.URL.Query()
		from, _ := strconv.ParseInt(q.Get("from"), 10, 64)
		to, _ := strconv.ParseInt(q.Get("to"), 10, 64)
		if !(from == start.Unix() && to == cut.Unix() || from == cut.Unix() && to == end.Unix()) {
			t.Errorf("unexpected page %v", q)
		}
		fmt.Fprintf(w, `{"source":"weather model","hours":[{"hour_start_unix":%d,"weather_code":0,"co2_change_ppm":-11,"co2_span_seconds":100,"mean_co2_ppm":801,"co2_samples":2,"outdoor_c":0,"pressure_msl_hpa":null}]}`, from/3600*3600)
	}))
	defer server.Close()
	base, _ := url.Parse(server.URL)
	d := dashboard{base, server.Client()}
	args := weatherRange{start.Format(time.RFC3339), end.Format(time.RFC3339)}
	ctx := context.Background()
	_, r, err := d.historicalWeather(ctx, nil, args)
	if err != nil || len(r.Hours) != 1 || r.Next != cut.Format(time.RFC3339) || r.End != r.Next {
		t.Fatal(r, err)
	}
	h := r.Hours[0]
	if h.Timestamp != start.Truncate(time.Hour).Format(time.RFC3339) || h.CO2Samples != 2 || *h.Change != -11 || *h.Outdoor != 0 || *h.Code != 0 || h.Pressure != nil {
		t.Fatal(h)
	}
	args.Start = r.Next
	_, r, err = d.historicalWeather(ctx, nil, args)
	if err != nil || r.Next != "" || r.End != args.End {
		t.Fatal(r, err)
	}
	for _, args := range []weatherRange{{"no offset", end.Format(time.RFC3339)}, {end.Format(time.RFC3339), start.Format(time.RFC3339)}, {start.Format(time.RFC3339), start.AddDate(0, 0, 32).Format(time.RFC3339)}} {
		if _, _, err = d.historicalWeather(ctx, nil, args); err == nil {
			t.Fatal(args)
		}
	}
}

func TestCurrentWeatherToolFreshness(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		basis   string
		minutes int
		delayed bool
	}{{"current", 20, false}, {"current", 40, true}, {"hourly", 55, false}, {"hourly", 90, true}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/weather/current" {
				t.Error(r.URL.Path)
			}
			fmt.Fprintf(w, `{"enabled":true,"basis":%q,"conditions":{"time":%d,"weather_code":0,"temperature_2m":0}}`, tc.basis, now.Add(-time.Duration(tc.minutes)*time.Minute).Unix())
		}))
		base, _ := url.Parse(server.URL)
		d := dashboard{base, server.Client()}
		_, result, err := d.currentWeather(context.Background(), nil, struct{}{})
		server.Close()
		if err != nil || result.Delayed != tc.delayed || result.EstimatedAt == "" || *result.Conditions.Code != 0 || result.Conditions.Pressure != nil {
			t.Fatal(result, err)
		}
	}
}
