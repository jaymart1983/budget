package domain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestPlaidAESGCMRoundtrip(t *testing.T) {
	key := "test-secret-store-key-32-bytes-minimum"
	token := "access-sandbox-12345678-abcd-efgh-ijkl"

	enc, err := encryptAESGCM(token, key)
	if err != nil {
		t.Fatalf("encryptAESGCM failed: %v", err)
	}
	if enc == token || enc[:4] != "gcm:" {
		t.Fatalf("expected gcm:-prefixed ciphertext, got %q", enc)
	}
	dec, err := decryptAESGCM(enc, key)
	if err != nil {
		t.Fatalf("decryptAESGCM failed: %v", err)
	}
	if dec != token {
		t.Fatalf("expected decrypted token %q, got %q", token, dec)
	}
}

func TestMapPlaidAccountTypeAndAmountSign(t *testing.T) {
	if tp, asset := MapPlaidAccountType("depository", "checking"); tp != "checking" || !asset {
		t.Fatalf("expected checking/asset, got %s/%v", tp, asset)
	}
	if tp, asset := MapPlaidAccountType("credit", "credit card"); tp != "credit_card" || asset {
		t.Fatalf("expected credit_card/liability, got %s/%v", tp, asset)
	}
	if tp, asset := MapPlaidAccountType("loan", "mortgage"); tp != "mortgage" || asset {
		t.Fatalf("expected mortgage/liability, got %s/%v", tp, asset)
	}
	if tp, asset := MapPlaidAccountType("investment", "401k"); tp != "retirement" || !asset {
		t.Fatalf("expected retirement/asset, got %s/%v", tp, asset)
	}

	// Plaid positive amount (spend) -> negative ledger outflow; Plaid negative (deposit/refund) -> positive inflow
	if got := NormalizePlaidTxAmount(84.20); got != -84.20 {
		t.Fatalf("expected -84.20 for Plaid spend, got %.2f", got)
	}
	if got := NormalizePlaidTxAmount(-2500.00); got != 2500.00 {
		t.Fatalf("expected +2500.00 for Plaid inflow, got %.2f", got)
	}
}

func TestPlaidLoadConfigEnvVarFallback(t *testing.T) {
	t.Setenv("PLAID_ENV", "sandbox")
	t.Setenv("PLAID_CLIENT_ID", "demo-client-id-123")
	t.Setenv("PLAID_SANDBOX_SECRET", "demo-sandbox-secret")
	t.Setenv("PLAID_PRODUCTION_SECRET", "demo-production-secret")
	t.Setenv("PLAID_SECRET", "")

	dom := &Domain{}
	cfg := dom.loadPlaidConfig(context.Background())
	if cfg.Env != "sandbox" || !cfg.EnvFromEnv {
		t.Fatalf("expected sandbox from env, got %+v", cfg)
	}
	if cfg.ClientID != "demo-client-id-123" || !cfg.ClientIDFromEnv {
		t.Fatalf("expected ClientID from env, got %+v", cfg)
	}
	if cfg.SandboxSecret != "demo-sandbox-secret" || !cfg.SandboxSecretFromEnv {
		t.Fatalf("expected SandboxSecret from env, got %+v", cfg)
	}
	if cfg.ProductionSecret != "demo-production-secret" || !cfg.ProductionSecretFromEnv {
		t.Fatalf("expected ProductionSecret from env, got %+v", cfg)
	}
	if cfg.ActiveSecret() != "demo-sandbox-secret" {
		t.Fatalf("expected active sandbox secret, got %q", cfg.ActiveSecret())
	}

	// Switching env to production switches ActiveSecret cleanly without touching SandboxSecret
	t.Setenv("PLAID_ENV", "production")
	cfgProd := dom.loadPlaidConfig(context.Background())
	if cfgProd.Env != "production" || cfgProd.ActiveSecret() != "demo-production-secret" || cfgProd.SandboxSecret != "demo-sandbox-secret" {
		t.Fatalf("expected both secrets preserved independently when toggling env, got %+v", cfgProd)
	}

	// Legacy PLAID_SECRET fallback when mode-specific env var is unset
	t.Setenv("PLAID_SANDBOX_SECRET", "")
	t.Setenv("PLAID_PRODUCTION_SECRET", "")
	t.Setenv("PLAID_SECRET", "legacy-prod-secret")
	cfgLegacy := dom.loadPlaidConfig(context.Background())
	if cfgLegacy.ProductionSecret != "legacy-prod-secret" || !cfgLegacy.ProductionSecretFromEnv {
		t.Fatalf("expected legacy PLAID_SECRET fallback in production mode, got %+v", cfgLegacy)
	}
}

func TestPlaidRecoveryBundleExportParseAndIdempotentDedupe(t *testing.T) {
	isAsset := true
	orig := PlaidRecoveryBundle{
		Version:    1,
		ExportedAt: "2027-01-01T19:50:00Z",
		Items: []PlaidRecoveryItem{
			{
				Environment:     "production",
				ItemID:          "item-prod-slot-1",
				AccessToken:     "access-production-old-token",
				InstitutionID:   "ins_109508",
				InstitutionName: "First Platypus Bank",
				SyncCursor:      "cursor-abc-1",
				OwnerEmail:      "Owner@Example.com",
				Accounts: []PlaidRecoveryAccount{
					{
						PlaidAccountID: "acct-plaid-1",
						AccountName:    "Primary Checking",
						AccountType:    "checking",
						Visibility:     "obfuscated",
						OwnerEmail:     "Owner@Example.com",
						CurrentBalance: 4250.75,
						IsAsset:        &isAsset,
					},
					{
						PlaidAccountID: "acct-plaid-2",
						AccountName:    "Legacy Private Card",
						AccountType:    "credit_card",
						Visibility:     "private", // legacy value must normalize to balance_only
					},
				},
			},
			// Duplicate item_id simulates idempotent re-export/merge: newer entry wins
			{
				Environment:     "production",
				ItemID:          "item-prod-slot-1",
				AccessToken:     "access-production-latest-token",
				InstitutionID:   "ins_109508",
				InstitutionName: "First Platypus Bank",
				SyncCursor:      "cursor-abc-2",
				OwnerEmail:      "owner@example.com",
				Accounts: []PlaidRecoveryAccount{
					{
						PlaidAccountID: "acct-plaid-1",
						AccountName:    "Primary Checking",
						AccountType:    "checking",
						Visibility:     "obfuscated",
					},
					{
						PlaidAccountID: "acct-plaid-2",
						AccountName:    "Legacy Private Card",
						AccountType:    "credit_card",
						Visibility:     "private",
					},
				},
			},
		},
	}

	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}

	parsed, err := ParsePlaidRecoveryBundle(raw)
	if err != nil {
		t.Fatalf("ParsePlaidRecoveryBundle failed: %v", err)
	}
	if len(parsed.Items) != 1 {
		t.Fatalf("expected duplicate item_id deduplicated to 1 item, got %d", len(parsed.Items))
	}
	it := parsed.Items[0]
	if it.AccessToken != "access-production-latest-token" || it.SyncCursor != "cursor-abc-2" || it.Environment != "production" {
		t.Fatalf("unexpected parsed item: %+v", it)
	}
	if len(it.Accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(it.Accounts))
	}
	if it.Accounts[0].Visibility != "obfuscated" || it.Accounts[1].Visibility != "balance_only" {
		t.Fatalf("expected visibility normalization (obfuscated & private->balance_only), got %+v", it.Accounts)
	}

	// Reject malformed / empty token entries
	if _, err := ParsePlaidRecoveryBundle([]byte(`{"version":1,"items":[{"item_id":"x","access_token":""}]}`)); err == nil || !strings.Contains(err.Error(), "access_token") {
		t.Fatalf("expected error on missing access_token, got %v", err)
	}
}

func TestPlaidRedirectURI(t *testing.T) {
	// HTTPS APP_PUBLIC_ORIGIN -> <origin>/accounts
	t.Setenv("APP_PUBLIC_ORIGIN", "https://budget.example.com/")
	t.Setenv("PUBLIC_ORIGIN", "")
	dom := &Domain{}
	if got := dom.plaidRedirectURI(); got != "https://budget.example.com/accounts" {
		t.Fatalf("expected https://budget.example.com/accounts, got %q", got)
	}
	if got := dom.plaidWebhookURL(); got != "https://budget.example.com/webhooks/plaid" {
		t.Fatalf("expected https://budget.example.com/webhooks/plaid, got %q", got)
	}

	// PUBLIC_ORIGIN fallback when APP_PUBLIC_ORIGIN is unset
	t.Setenv("APP_PUBLIC_ORIGIN", "")
	t.Setenv("PUBLIC_ORIGIN", "https://finance.example.org")
	if got := dom.plaidRedirectURI(); got != "https://finance.example.org/accounts" {
		t.Fatalf("expected PUBLIC_ORIGIN fallback https://finance.example.org/accounts, got %q", got)
	}

	// HTTP localhost must return empty string (Plaid requires HTTPS redirect_uri)
	t.Setenv("PUBLIC_ORIGIN", "http://localhost:8080")
	if got := dom.plaidRedirectURI(); got != "" {
		t.Fatalf("expected empty redirect_uri for http:// origin, got %q", got)
	}
}
