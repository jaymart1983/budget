package domain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jaymart1983/homelab-ops/platform/pkg/ai"
	"github.com/jaymart1983/homelab-ops/platform/pkg/auth"
	"github.com/jaymart1983/homelab-ops/platform/pkg/config"
)

func TestCallGeminiRaw_RoutesViaAgyBridgeWithMultiUserHeaders(t *testing.T) {
	var gotAuth, gotApp, gotUser, gotThread, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotApp = r.Header.Get(ai.HeaderApp)
		gotUser = r.Header.Get(ai.HeaderUserID)
		gotThread = r.Header.Get(ai.HeaderThreadID)
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"reply\":\"ok\"}"}]}}]}`))
	}))
	defer srv.Close()

	t.Setenv("AI_PROVIDER", "agy")
	t.Setenv("AI_BRIDGE_URL", srv.URL)
	t.Setenv("AI_BRIDGE_TOKEN", "bridge-test-token")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("BUDGET_GEMINI_API_KEY", "")

	if !ai.IsConfigured("") {
		t.Fatalf("expected ai.IsConfigured(\"\") to be true when AI_PROVIDER=agy and bridge is configured")
	}

	dom := &Domain{
		cfg: &config.Config{
			AppSlug:       "budget",
			AIProvider:    "agy",
			AIBridgeURL:   srv.URL,
			AIBridgeToken: "bridge-test-token",
		},
	}

	ctx := auth.WithUser(context.Background(), &auth.User{
		ID:    "user-uuid-42",
		Email: "member@example.com",
		Role:  "member",
	})
	ctx = withAIThreadID(ctx, "import-session-99")

	parsed, rawText, _, _, err := dom.callGeminiRaw(
		ctx,
		"Return JSON",
		[]map[string]any{{"text": "hello"}},
		false,
		true,
		10*time.Second,
	)
	if err != nil {
		t.Fatalf("callGeminiRaw via agy bridge failed: %v", err)
	}
	if gotAuth != "Bearer bridge-test-token" {
		t.Fatalf("expected Bearer token header, got %q", gotAuth)
	}
	if gotApp != "budget" || gotUser != "user-uuid-42" || gotThread != "import-session-99" {
		t.Fatalf("unexpected scope headers: app=%q user=%q thread=%q", gotApp, gotUser, gotThread)
	}
	if !strings.HasPrefix(gotPath, "/v1beta/models/") || !strings.HasSuffix(gotPath, ":generateContent") {
		t.Fatalf("unexpected bridge path: %q", gotPath)
	}
	if toString(parsed["reply"]) != "ok" || !strings.Contains(rawText, `"ok"`) {
		t.Fatalf("unexpected parsed output: parsed=%+v raw=%q", parsed, rawText)
	}
}
