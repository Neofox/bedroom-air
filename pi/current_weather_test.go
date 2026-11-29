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

func TestCurrentConditionsAndHourlyFallback(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(weatherSchema); err != nil {
		t.Fatal(err)
	}
	site, _ := parseWeatherSite("0", "0")
	feed := new(currentWeatherFeed)
	check := func(now int64, basis string, stamp int64) {
		t.Helper()
		got, b, err := feed.latest(ctx, db, site, time.Unix(now, 0))
		if err != nil || b != basis || (stamp == 0 && got != nil) || (stamp != 0 && (got == nil || got.Time != stamp)) {
			t.Fatalf("at %d: %s %+v %v", now, b, got, err)
		}
	}
	check(9000, "", 0)
	reply := `{"current":{"time":9000,"temperature_2m":0,"weather_code":0,"wind_speed_10m":0,"pressure_msl":1010}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("current") == "" || r.URL.Query().Get("wind_speed_unit") != "ms" {
			t.Error(r.URL)
		}
		_, _ = w.Write([]byte(reply))
	}))
	defer server.Close()
	update := func() error { return feed.update(ctx, site, server.Client(), server.URL, time.Unix(9010, 0)) }
	if err := update(); err != nil {
		t.Fatal(err)
	}
	c := feed.current.Load()
	if c.Code == nil || *c.Code != 0 || c.Temperature == nil || *c.Temperature != 0 || c.Direction != nil {
		t.Fatal(c)
	}
	check(9020, "current", 9000)
	if _, err = db.Exec("INSERT INTO outdoor_weather(site,t,temperature_c) VALUES(?,?,?),(?,?,?)", site.key, 10800, 2, "other", 14400, 3); err != nil {
		t.Fatal(err)
	}
	check(12500, "hourly", 10800)
	reply = `{"current":{"time":8800,"weather_code":3}}`
	if err := update(); err != nil {
		t.Fatal(err)
	}
	reply = `{"current":{"time":10000,"weather_code":3}}`
	if err := update(); err == nil {
		t.Fatal("accepted a future observation")
	}
	check(9015, "current", 9000)
	rec := httptest.NewRecorder()
	feed.handler(db, nil, "").ServeHTTP(rec, httptest.NewRequest("GET", "/api/weather/current", nil))
	var result liveWeatherReport
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != 200 || result.Enabled || result.Conditions != nil {
		t.Fatal(rec.Body.String())
	}
}
