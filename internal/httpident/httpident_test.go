package httpident

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/httpapi"
)

func TestUserAgent(t *testing.T) {
	if ua := UserAgent(); !strings.HasPrefix(ua, "aimesh/") || len(ua) == len("aimesh/") {
		t.Errorf("UserAgent = %q", ua)
	}
}

// An adapter built with Options sends aimesh's User-Agent and, to a recipe that declares an
// attribution (OpenRouter), aimesh's attribution on the request itself. The service is a local
// httptest server; nothing leaves the machine.
func TestOptions_ReachTheRequest(t *testing.T) {
	var mu sync.Mutex
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"vendor/model","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	recipe := httpapi.OpenRouter()
	recipe.BaseURL = srv.URL
	opts := append(Options(), httpapi.WithKeySource(func(string) string { return "test-key" }))
	a := httpapi.New(recipe, 10*time.Second, opts...)
	_, _ = a.Invoke(context.Background(), modelcall.Call{Model: "vendor/model", Prompt: "hi"})

	mu.Lock()
	defer mu.Unlock()
	if got == nil {
		t.Fatal("the adapter sent no request")
	}
	if ua := got.Get("User-Agent"); ua != UserAgent() {
		t.Errorf("User-Agent = %q, want %q", ua, UserAgent())
	}
	if ref := got.Get("HTTP-Referer"); ref != Attribution.Referer {
		t.Errorf("HTTP-Referer = %q, want %q", ref, Attribution.Referer)
	}
	if title := got.Get("X-OpenRouter-Title"); title != Attribution.Title {
		t.Errorf("X-OpenRouter-Title = %q, want %q", title, Attribution.Title)
	}
}
