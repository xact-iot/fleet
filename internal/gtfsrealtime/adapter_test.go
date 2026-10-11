package gtfsrealtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConfiguredEndpointsAndProviderAuthentication(t *testing.T) {
	for _, auth := range []string{"query", "header"} {
		t.Run(auth, func(t *testing.T) {
			called := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.URL.Path != "/custom/vehicles" || r.URL.Query().Get("existing") != "keep" {
					t.Error("configured endpoint/query lost")
				}
				if auth == "query" && r.URL.Query().Get("custom_key") != "private-secret" {
					t.Error("query authentication missing")
				}
				if auth == "header" && (r.Header.Get("X-Feed-Key") != "private-secret" || r.URL.Query().Get("custom_key") != "") {
					t.Error("header authentication incorrect")
				}
				w.Write([]byte("feed-bytes"))
			}))
			defer server.Close()
			client := Client{Key: "private-secret", Endpoints: map[string]string{"positions": server.URL + "/custom/vehicles?existing=keep"}}
			if auth == "query" {
				client.KeyParam = "custom_key"
			} else {
				client.KeyHeader = "X-Feed-Key"
			}
			raw, err := client.Fetch(context.Background(), "positions")
			if err != nil || string(raw) != "feed-bytes" || !called {
				t.Fatalf("fetch failed: %s, %v", raw, err)
			}
			if _, err := client.Fetch(context.Background(), "alerts"); err == nil {
				t.Fatal("unconfigured stream was fetched")
			}
		})
	}
}

func TestClientEnvironmentRequiresExplicitURLsAndAuthMode(t *testing.T) {
	for _, key := range []string{"GTFS_RT_API_KEY", "GTFS_RT_API_KEY_PARAM", "GTFS_RT_API_KEY_HEADER", "GTFS_RT_POSITIONS_URL", "GTFS_RT_TRIPS_URL", "GTFS_RT_ALERTS_URL"} {
		t.Setenv(key, "")
	}
	if _, err := ClientFromEnv(); err == nil {
		t.Fatal("missing endpoints accepted")
	}
	t.Setenv("GTFS_RT_POSITIONS_URL", "http://example.org/positions")
	if _, err := ClientFromEnv(); err == nil {
		t.Fatal("insecure endpoint accepted")
	}
	t.Setenv("GTFS_RT_POSITIONS_URL", "https://example.org/custom/positions")
	client, err := ClientFromEnv()
	if err != nil || len(client.Streams()) != 1 || client.Streams()[0] != "positions" {
		t.Fatalf("public configured feed failed: %v", err)
	}
	t.Setenv("GTFS_RT_API_KEY_PARAM", "token")
	if _, err := ClientFromEnv(); err == nil {
		t.Fatal("missing provider key accepted")
	}
	t.Setenv("GTFS_RT_API_KEY", "secret")
	if _, err := ClientFromEnv(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GTFS_RT_API_KEY_HEADER", "X-Key")
	if _, err := ClientFromEnv(); err == nil {
		t.Fatal("ambiguous authentication mode accepted")
	}
}

func TestProviderErrorsDoNotExposeCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "20")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("private-secret"))
	}))
	client := Client{Key: "private-secret", KeyParam: "token", Endpoints: map[string]string{"positions": server.URL}}
	_, err := client.Fetch(context.Background(), "positions")
	status, ok := err.(HTTPError)
	if !ok || status.Status != 403 || status.RetryAfter.Seconds() != 20 || strings.Contains(err.Error(), "private-secret") {
		t.Fatalf("unsafe provider error: %v", err)
	}
	server.Close()
	_, err = client.Fetch(context.Background(), "positions")
	if err == nil || strings.Contains(err.Error(), "private-secret") {
		t.Fatalf("unsafe network error: %v", err)
	}
}
