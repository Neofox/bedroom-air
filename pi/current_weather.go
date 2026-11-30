package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

type outdoorConditions struct {
	Time        int64    `json:"time"`
	Temperature *float64 `json:"temperature_2m"`
	Code        *int     `json:"weather_code"`
	Wind        *float64 `json:"wind_speed_10m"`
	Direction   *float64 `json:"wind_direction_10m"`
	Pressure    *float64 `json:"pressure_msl"`
}

type currentWeatherFeed struct {
	current atomic.Pointer[outdoorConditions]
}

func (feed *currentWeatherFeed) update(ctx context.Context, site *weatherSite, client *http.Client, endpoint string, now time.Time) error {
	q := url.Values{"latitude": {site.latitude}, "longitude": {site.longitude},
		"current":         {"temperature_2m,weather_code,wind_speed_10m,wind_direction_10m,pressure_msl"},
		"wind_speed_unit": {"ms"}, "timezone": {"GMT"}, "timeformat": {"unixtime"}}
	var result struct {
		Current outdoorConditions `json:"current"`
	}
	if err := fetchWeather(ctx, client, endpoint, q, &result); err != nil {
		return err
	}
	c := &result.Current
	if c.Time <= 0 || c.Time > now.Unix() || (c.Temperature == nil && c.Code == nil && c.Wind == nil && c.Direction == nil && c.Pressure == nil) {
		return fmt.Errorf("invalid current weather")
	}
	if previous := feed.current.Load(); previous == nil || c.Time >= previous.Time {
		feed.current.Store(c)
	}
	return nil
}

func (feed *currentWeatherFeed) refresh(ctx context.Context, site *weatherSite) {
	client := &http.Client{Timeout: 12 * time.Second}
	defer client.CloseIdleConnections()
	for ctx.Err() == nil {
		now := time.Now()
		next := now.Truncate(15 * time.Minute).Add(15*time.Minute + 20*time.Second)
		if err := feed.update(ctx, site, client, weatherURL, now); err != nil {
			log.Printf("Current weather: %v", err)
			next = now.Add(2 * time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
}

type liveWeatherReport struct {
	Enabled    bool               `json:"enabled"`
	Place      string             `json:"place,omitempty"`
	Basis      string             `json:"basis,omitempty"`
	Conditions *outdoorConditions `json:"conditions"`
}

// Prefer the current feed. During an outage an archived hourly estimate may
// be newer. Preserve the original source time for either result.
func (feed *currentWeatherFeed) latest(ctx context.Context, db *sql.DB, site *weatherSite, now time.Time) (*outdoorConditions, string, error) {
	c := feed.current.Load()
	if c != nil && c.Time >= now.Add(-30*time.Minute).Unix() {
		return c, "current", nil
	}
	var h outdoorConditions
	err := db.QueryRowContext(ctx, `SELECT t,temperature_c,wind_ms,wind_from_deg,pressure_msl_hpa,weather_code FROM outdoor_weather
		WHERE site=? AND t<=? AND (temperature_c IS NOT NULL OR wind_ms IS NOT NULL OR wind_from_deg IS NOT NULL OR pressure_msl_hpa IS NOT NULL OR weather_code IS NOT NULL)
		ORDER BY t DESC LIMIT 1`, site.key, now.Unix()).Scan(&h.Time, &h.Temperature, &h.Wind, &h.Direction, &h.Pressure, &h.Code)
	if err == nil && (c == nil || h.Time > c.Time) {
		return &h, "hourly", nil
	}
	if c != nil {
		return c, "current", nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return nil, "", err
}

func (feed *currentWeatherFeed) handler(db *sql.DB, site *weatherSite, place string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		result := liveWeatherReport{Enabled: site != nil, Place: place}
		if site != nil {
			var err error
			result.Conditions, result.Basis, err = feed.latest(r.Context(), db, site, time.Now())
			if err != nil {
				http.Error(w, "Outdoor weather unavailable.", http.StatusServiceUnavailable)
				return
			}
		}
		writeReport(w, result)
	}
}
