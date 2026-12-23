package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/amemiya02/nimget/internal/client"
	"github.com/amemiya02/nimget/internal/download"
)

func TestBatchAnswersEveryRequest(t *testing.T) {
	server := newServer(t, &fakeDownloads{}, nil)
	body := `[{"url":"https://a.test/1"},{"url":""},{"url":"broken"},{"url":"https://a.test/2"}]`
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/downloads:batch", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var results []struct {
		Item  *download.Item
		Error *struct{ Code, Message string }
	}
	decodeJSON(t, resp.Body, &results)
	if resp.StatusCode != http.StatusOK || len(results) != 4 {
		t.Fatalf("batch = %s with %d results", resp.Status, len(results))
	}
	if results[0].Item == nil || results[0].Item.URL != "https://a.test/1" || results[3].Item == nil || results[3].Item.URL != "https://a.test/2" {
		t.Fatalf("accepted requests: %+v", results)
	}
	if e := results[1].Error; e == nil || e.Code != "INVALID_DOWNLOAD" || !strings.Contains(e.Message, "link is required") {
		t.Fatalf("invalid request: %+v", e)
	}
	if e := results[2].Error; e == nil || e.Code != "INTERNAL" || strings.Contains(e.Message, "secret") {
		t.Fatalf("internal failure: %+v", e)
	}

	items, err := client.New(server.URL, token, nil).AddAll(t.Context(), []download.Request{{URL: ""}, {URL: "https://a.test/3"}})
	if err != nil || len(items) != 2 || items[0].ID != "" || items[1].URL != "https://a.test/3" {
		t.Fatalf("client batch: %+v, %v", items, err)
	}
}
