package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const weatherURL = "https://api.open-meteo.com/v1/forecast"
const weatherSchema = `CREATE TABLE IF NOT EXISTS outdoor_weather (
	site TEXT NOT NULL, t INTEGER NOT NULL, temperature_c REAL, wind_ms REAL,
	wind_from_deg REAL, pressure_msl_hpa REAL, weather_code INTEGER, PRIMARY KEY(site,t)) WITHOUT ROWID`

func initWeatherSchema(db *sql.DB) error {
	if _, err := db.Exec(weatherSchema); err != nil {
		return err
	}
	var present bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('outdoor_weather') WHERE name='weather_code')").Scan(&present); err != nil {
		return err
	}
	if present {
		return nil
	}
	_, err := db.Exec("ALTER TABLE outdoor_weather ADD COLUMN weather_code INTEGER")
	return err
}

type weatherSite struct {
	key                 string
	latitude, longitude string
}

func parseWeatherSite(lat, lon string) (*weatherSite, error) {
	if lat == "" && lon == "" {
		return nil, nil
	}
	a, e1 := strconv.ParseFloat(lat, 64)
	b, e2 := strconv.ParseFloat(lon, 64)
	if e1 != nil || e2 != nil || math.IsNaN(a) || math.IsNaN(b) || math.Abs(a) > 90 || math.Abs(b) > 180 {
		return nil, fmt.Errorf("set both weather coordinates to valid decimal degrees")
	}
	lat, lon = strconv.FormatFloat(a, 'f', -1, 64), strconv.FormatFloat(b, 'f', -1, 64)
	return &weatherSite{lat + "," + lon, lat, lon}, nil
}

func fetchWeather(ctx context.Context, client *http.Client, endpoint string, q url.Values, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Open-Meteo returned %s", res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(result)
}

type weatherSeries struct {
	Code        []*int     `json:"weather_code"`
	Time        []int64    `json:"time"`
	Temperature []*float64 `json:"temperature_2m"`
	Wind        []*float64 `json:"wind_speed_10m"`
	Direction   []*float64 `json:"wind_direction_10m"`
	Pressure    []*float64 `json:"pressure_msl"`
}

func (site weatherSite) sync(ctx context.Context, db *sql.DB, client *http.Client, endpoint string, now time.Time, backfill bool) error {
	q := url.Values{"latitude": {site.latitude}, "longitude": {site.longitude}, "hourly": {"temperature_2m,wind_speed_10m,wind_direction_10m,pressure_msl,weather_code"}, "wind_speed_unit": {"ms"}, "timeformat": {"unixtime"}, "timezone": {"GMT"}}
	if backfill {
		q.Set("past_days", "14")
		q.Set("forecast_days", "1")
	} else {
		q.Set("past_hours", "3")
		q.Set("forecast_hours", "1")
	}
	var data struct {
		Hourly weatherSeries `json:"hourly"`
	}
	if err := fetchWeather(ctx, client, endpoint, q, &data); err != nil {
		return err
	}
	h := data.Hourly
	n := len(h.Time)
	if n == 0 || len(h.Temperature) != n || len(h.Wind) != n || len(h.Direction) != n || len(h.Pressure) != n || len(h.Code) != n {
		return fmt.Errorf("incomplete Open-Meteo hourly arrays")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var first int64
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(min(t),?) FROM readings", now.Unix()).Scan(&first); err != nil {
		return err
	}
	start := first / 3600 * 3600
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO outdoor_weather(site,t,temperature_c,wind_ms,wind_from_deg,pressure_msl_hpa,weather_code)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(site,t) DO UPDATE SET
		temperature_c=coalesce(temperature_c,excluded.temperature_c),wind_ms=coalesce(wind_ms,excluded.wind_ms),
		wind_from_deg=coalesce(wind_from_deg,excluded.wind_from_deg),pressure_msl_hpa=coalesce(pressure_msl_hpa,excluded.pressure_msl_hpa),
		weather_code=coalesce(weather_code,excluded.weather_code)
		WHERE temperature_c IS NULL OR wind_ms IS NULL OR wind_from_deg IS NULL OR pressure_msl_hpa IS NULL OR weather_code IS NULL`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, t := range h.Time {
		if t%3600 != 0 || (i > 0 && t <= h.Time[i-1]) {
			return fmt.Errorf("invalid Open-Meteo hourly timestamp")
		}
		if t < start || t > now.Unix() {
			continue
		}
		if _, err = stmt.ExecContext(ctx, site.key, t, h.Temperature[i], h.Wind[i], h.Direction[i], h.Pressure[i], h.Code[i]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (site weatherSite) record(ctx context.Context, db *sql.DB) {
	client := &http.Client{Timeout: 20 * time.Second}
	defer client.CloseIdleConnections()
	var lastBackfill string
	for ctx.Err() == nil {
		now := time.Now().UTC()
		day := now.Format(time.DateOnly)
		err := site.sync(ctx, db, client, weatherURL, now, day != lastBackfill)
		next := now.Truncate(time.Hour).Add(time.Hour + time.Minute)
		if err != nil {
			log.Printf("Outdoor weather: %v", err)
			next = now.Add(15 * time.Minute)
		} else {
			lastBackfill = day
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
}

// Outdoor estimates are instantaneous at the stated hour. Indoor means use
// observations within that hour clipped to the requested half-open time range.
type pairedHour struct {
	Code          *int     `json:"weather_code"`
	CO2Change     *int     `json:"co2_change_ppm"`
	CO2Span       *int64   `json:"co2_span_seconds"`
	Hour          int64    `json:"hour_start_unix"`
	CO2           *float64 `json:"mean_co2_ppm"`
	CO2Samples    int      `json:"co2_samples"`
	Indoor        *float64 `json:"mean_indoor_c"`
	IndoorSamples int      `json:"temperature_samples"`
	Outdoor       *float64 `json:"outdoor_c"`
	Delta         *float64 `json:"indoor_minus_outdoor_c"`
	Wind          *float64 `json:"wind_ms"`
	Direction     *float64 `json:"wind_from_deg"`
	Pressure      *float64 `json:"pressure_msl_hpa"`
}

type weatherReport struct {
	Source string       `json:"source"`
	Hours  []pairedHour `json:"hours"`
}

func (site weatherSite) report(ctx context.Context, db *sql.DB, from, to int64) (*weatherReport, error) {
	rows, err := db.QueryContext(ctx, `WITH RECURSIVE hours(t) AS (
		SELECT ?/3600*3600 UNION ALL SELECT t+3600 FROM hours WHERE t+3600<?
	), indoor AS (
		SELECT t/3600*3600 AS hour, avg(co2) AS co2, count(co2) AS nc,
		       avg(temperature) AS temp, count(temperature) AS nt,
		       min(t) FILTER (WHERE co2 IS NOT NULL) AS first_t, max(t) FILTER (WHERE co2 IS NOT NULL) AS last_t
		FROM readings WHERE t>=? AND t<? GROUP BY t/3600
	)
	SELECT h.t,round(i.co2,1),coalesce(i.nc,0),round(i.temp,2),coalesce(i.nt,0),w.temperature_c,
	       round(i.temp-w.temperature_c,2),w.wind_ms,w.wind_from_deg,w.pressure_msl_hpa,w.weather_code,
	       CASE WHEN i.nc>=2 THEN last.co2-first.co2 END, i.last_t-i.first_t
	FROM hours h LEFT JOIN indoor i ON i.hour=h.t
	LEFT JOIN readings first ON first.t=i.first_t LEFT JOIN readings last ON last.t=i.last_t
	LEFT JOIN outdoor_weather w ON w.site=? AND w.t=h.t ORDER BY h.t`, from, to, from, to, site.key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := weatherReport{Source: "Open-Meteo hourly neighbourhood weather model", Hours: []pairedHour{}}
	for rows.Next() {
		var h pairedHour
		if err := rows.Scan(&h.Hour, &h.CO2, &h.CO2Samples, &h.Indoor, &h.IndoorSamples, &h.Outdoor, &h.Delta, &h.Wind, &h.Direction, &h.Pressure, &h.Code, &h.CO2Change, &h.CO2Span); err != nil {
			return nil, err
		}
		result.Hours = append(result.Hours, h)
	}
	return &result, rows.Err()
}

func weatherHistory(db *sql.DB, site *weatherSite) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if site == nil {
			http.Error(w, "Outdoor weather is not configured.", 503)
			return
		}
		q := r.URL.Query()
		from, e1 := strconv.ParseInt(q.Get("from"), 10, 64)
		to, e2 := strconv.ParseInt(q.Get("to"), 10, 64)
		if e1 != nil || e2 != nil || from < 0 || to <= from || to-from > 31*86400 || to > time.Now().Unix()+1 {
			http.Error(w, "Choose a past time range of up to 31 days.", 400)
			return
		}
		out, err := site.report(r.Context(), db, from, to)
		if err != nil {
			http.Error(w, "Cannot read weather history.", 500)
			return
		}
		writeReport(w, out)
	}
}
