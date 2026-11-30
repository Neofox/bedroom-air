package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWeatherSchemaAddsCodeToExistingArchive(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE outdoor_weather(site TEXT,t INTEGER,temperature_c REAL,wind_ms REAL,wind_from_deg REAL,pressure_msl_hpa REAL,PRIMARY KEY(site,t)) WITHOUT ROWID;
	INSERT INTO outdoor_weather VALUES ('test',3600,4,2,180,1020)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := initWeatherSchema(db); err != nil {
			t.Fatal(err)
		}
	}
	var temp float64
	var code *int
	if err := db.QueryRow("SELECT temperature_c,weather_code FROM outdoor_weather WHERE site='test' AND t=3600").Scan(&temp, &code); err != nil || temp != 4 || code != nil {
		t.Fatal(temp, code, err)
	}
}

func TestWeatherSiteCoordinates(t *testing.T) {
	for _, pair := range [][2]string{{"", "0"}, {"10", ""}, {"NaN", "2"}, {"91", "0"}, {"0", "181"}} {
		if _, err := parseWeatherSite(pair[0], pair[1]); err == nil {
			t.Fatalf("accepted invalid coordinates %q", pair)
		}
	}
	site, err := parseWeatherSite("0.0", "0")
	if err != nil || site.key != "0,0" {
		t.Fatal(site, err)
	}
	site, err = parseWeatherSite("", "")
	if err != nil || site != nil {
		t.Fatal(site, err)
	}
}

func TestHourlyWeatherBackfillAndPairing(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(weatherSchema + `; CREATE TABLE readings(t INTEGER PRIMARY KEY, co2 INTEGER, temperature REAL);
	INSERT INTO readings VALUES (3610,640,12),(3650,800,20),(3710,1000,22),(7250,900,NULL),(10870,NULL,1)`)
	if err != nil {
		t.Fatal(err)
	}
	site, _ := parseWeatherSite("1", "2")
	times := []int64{0, 3600, 7200, 14400}
	temp := []any{1, 4, nil, 18}
	directions := []int{10, 355, 5, 90}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("wind_speed_unit") != "ms" || q.Get("past_days") != "14" || q.Get("timeformat") != "unixtime" {
			t.Error(q)
		}
		json.NewEncoder(w).Encode(map[string]any{"hourly": map[string]any{
			"weather_code": []any{1, 0, nil, 3}, "time": times, "temperature_2m": temp, "wind_speed_10m": []float64{1, 2, 3, 4},
			"wind_direction_10m": directions, "pressure_msl": []float64{1000, 1002, 1005, 1003}}})
	}))
	defer server.Close()
	ctx := context.Background()
	sync := func() error { return site.sync(ctx, db, server.Client(), server.URL, time.Unix(12100, 0), true) }
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	temp[1], temp[2] = 5, -2
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM outdoor_weather").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	out, err := site.report(ctx, db, 3640, 10900)
	if err != nil || len(out.Hours) != 3 {
		t.Fatal(out, err)
	}
	a, b, c := out.Hours[0], out.Hours[1], out.Hours[2]
	if a.Code == nil || *a.Code != 0 || *a.CO2Change != 200 || *a.CO2Span != 60 || a.Hour != 3600 || a.CO2Samples != 2 || *a.CO2 != 900 || *a.Indoor != 21 || *a.Delta != 17 || *a.Wind != 2 || *a.Direction != 355 || *a.Pressure != 1002 {
		t.Fatal(a)
	}
	if b.Code != nil || b.CO2Change != nil || *b.CO2Span != 0 || b.Indoor != nil || b.Delta != nil || *b.Outdoor != -2 || *b.Direction != 5 {
		t.Fatal(b)
	}
	if c.CO2Span != nil || c.CO2Change != nil || c.CO2 != nil || c.IndoorSamples != 1 || c.Outdoor != nil || c.Delta != nil {
		t.Fatal(c)
	}
	other, _ := parseWeatherSite("2", "2")
	if result, err := other.report(ctx, db, 3600, 7200); err != nil || result.Hours[0].Outdoor != nil {
		t.Fatal(result, err)
	}
	times[2] = 7201
	if err := sync(); err == nil {
		t.Fatal("accepted unaligned timestamp")
	}
	times = times[:2]
	if err := sync(); err == nil {
		t.Fatal("accepted malformed series")
	}
}
