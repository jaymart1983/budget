package domain

import "testing"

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
