package main

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type weatherConditions struct {
	Time        int64    `json:"time" jsonschema:"Model estimate timestamp in Unix seconds."`
	Temperature *float64 `json:"temperature_2m" jsonschema:"Outdoor air temperature at two metres in degrees Celsius."`
	Code        *int     `json:"weather_code" jsonschema:"WMO weather interpretation code. Zero is clear sky."`
	Wind        *float64 `json:"wind_speed_10m" jsonschema:"Wind at ten metres in m/s."`
	Direction   *float64 `json:"wind_direction_10m" jsonschema:"Direction the wind comes from in degrees clockwise from north."`
	Pressure    *float64 `json:"pressure_msl" jsonschema:"Mean sea-level pressure in hPa."`
}

type currentWeatherResult struct {
	Place       string            `json:"place,omitempty"`
	Source      string            `json:"source"`
	Basis       string            `json:"basis" jsonschema:"current or hourly (saved fallback)."`
	EstimatedAt string            `json:"estimated_at"`
	Delayed     bool              `json:"delayed" jsonschema:"True when the current estimate is over 30 minutes old or the hourly fallback is over 65 minutes old."`
	Conditions  weatherConditions `json:"conditions"`
}

func (d dashboard) currentWeather(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, currentWeatherResult, error) {
	var data struct {
		Enabled    bool               `json:"enabled"`
		Place      string             `json:"place"`
		Basis      string             `json:"basis"`
		Conditions *weatherConditions `json:"conditions"`
	}
	var r currentWeatherResult
	if err := d.get(ctx, "weather/current", nil, &data); err != nil {
		return nil, r, err
	}
	if !data.Enabled {
		return nil, r, errors.New("outdoor weather is not configured on the Pi")
	}
	if data.Conditions == nil {
		return nil, r, errors.New("no outdoor estimate is available yet")
	}
	at := time.Unix(data.Conditions.Time, 0).UTC()
	maxAge := 30 * time.Minute
	if data.Basis == "hourly" {
		maxAge = 65 * time.Minute
	}
	r = currentWeatherResult{Place: data.Place, Source: "Open-Meteo neighborhood weather model", Basis: data.Basis, EstimatedAt: at.Format(time.RFC3339), Delayed: time.Since(at) > maxAge, Conditions: *data.Conditions}
	return nil, r, nil
}

type weatherRange struct {
	Start string `json:"start_time" jsonschema:"Inclusive RFC 3339 timestamp with offset or Z, to the nearest second."`
	End   string `json:"end_time" jsonschema:"Exclusive RFC 3339 timestamp with offset or Z, to the nearest second. Maximum 31 past days per range."`
}

type weatherHour struct {
	Hour               int64    `json:"hour_start_unix"`
	Timestamp          string   `json:"hour_start" jsonschema:"Start of the weather hour, expressed using the request's start offset."`
	Code               *int     `json:"weather_code" jsonschema:"WMO weather interpretation code; null if unavailable."`
	Outdoor            *float64 `json:"outdoor_c"`
	Wind               *float64 `json:"wind_ms"`
	Direction          *float64 `json:"wind_from_deg"`
	Pressure           *float64 `json:"pressure_msl_hpa"`
	Indoor             *float64 `json:"mean_indoor_c"`
	Delta              *float64 `json:"indoor_minus_outdoor_c"`
	CO2                *float64 `json:"mean_co2_ppm"`
	Change             *int     `json:"co2_change_ppm" jsonschema:"Last minus first available CO₂ sample in the requested part of the hour; null with fewer than two readings."`
	Span               *int64   `json:"co2_span_seconds" jsonschema:"Elapsed time between first and last CO₂ sample, including any intervening gaps."`
	CO2Samples         int      `json:"co2_samples"`
	TemperatureSamples int      `json:"temperature_samples"`
}

type weatherHistoryResult struct {
	Start  string        `json:"start_time"`
	End    string        `json:"end_time" jsonschema:"Exclusive end of this page."`
	Next   string        `json:"next_start_time,omitempty" jsonschema:"If present, request the next page with this start and the original end_time."`
	Source string        `json:"source"`
	Hours  []weatherHour `json:"hours" jsonschema:"Chronological clock hours. Bedroom samples are clipped to the requested range. Null means unavailable."`
}

func (d dashboard) historicalWeather(ctx context.Context, _ *mcp.CallToolRequest, args weatherRange) (*mcp.CallToolResult, weatherHistoryResult, error) {
	var r weatherHistoryResult
	start, e1 := time.Parse(time.RFC3339, args.Start)
	end, e2 := time.Parse(time.RFC3339, args.End)
	if e1 != nil || e2 != nil || start.Nanosecond() != 0 || end.Nanosecond() != 0 {
		return nil, r, errors.New("use whole-second RFC 3339 timestamps with a timezone offset or Z")
	}
	if start.Unix() < 0 || !end.After(start) || end.After(time.Now()) || end.Sub(start) > 31*24*time.Hour {
		return nil, r, errors.New("choose a past range after the Unix epoch with a later end, spanning up to 31 days")
	}
	// Bound tool payloads. Split at a clock hour so adjoining pages never
	// duplicate the outdoor estimate or split its paired indoor measurements.
	pageEnd := start.Truncate(time.Hour).Add(48 * time.Hour)
	if !pageEnd.Before(end) {
		pageEnd = end
	} else {
		r.Next = pageEnd.Format(time.RFC3339)
	}
	q := url.Values{"from": {strconv.FormatInt(start.Unix(), 10)}, "to": {strconv.FormatInt(pageEnd.Unix(), 10)}}
	if err := d.get(ctx, "weather", q, &r); err != nil {
		return nil, weatherHistoryResult{}, err
	}
	r.Start = start.Format(time.RFC3339)
	r.End = pageEnd.Format(time.RFC3339)
	for i := range r.Hours {
		r.Hours[i].Timestamp = time.Unix(r.Hours[i].Hour, 0).In(start.Location()).Format(time.RFC3339)
	}
	return nil, r, nil
}
